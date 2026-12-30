// ollama_provisioner.go — подготовка локального LLM-движка «из коробки»:
// бинарник Ollama, сам сервер и лёгкая модель.
//
// EnsureOllamaReady выполняет полный цикл идемпотентно (повторный вызов
// ничего не переустанавливает):
//
//  1. Бинарник: .workplace/bin/ollama(.exe) отсутствует — определяются
//     runtime.GOOS/GOARCH, последний релиз скачивается с GitHub (API
//     releases/latest + fallback на conventional URL), распаковывается
//     (zip/tgz) в .workplace/{bin,lib} и проверяется запуском --version.
//  2. Сервер: если OllamaManager не запущен — стартует свой экземпляр
//     (или использует переданный через ProvisionOptions.Manager).
//  3. Модель: GET /api/tags; при отсутствии целевой модели — POST /api/pull
//     со стримингом NDJSON-прогресса в OnProgress.
//
// Сетевые операции обёрнуты в повторы с экспоненциальной задержкой и джиттером;
// pull модели возобновляем: Ollama кеширует скачанные слои, повтор продолжает
// с места обрыва.
package desktop

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultOllamaModel — лёгкая кодовая модель для сценариев приложения:
	// ~1 GB на диске, влезает в 4 GB RAM без дискретного GPU.
	DefaultOllamaModel = "qwen2.5-coder:1.5b"

	// defaultProvisionAPIURL — GitHub API последнего релиза Ollama.
	defaultProvisionAPIURL = "https://api.github.com/repos/ollama/ollama/releases/latest"

	// defaultProvisionDownloadBase — conventional URL прямого скачивания
	// ассета последнего релиза без знания тега версии.
	defaultProvisionDownloadBase = "https://github.com/ollama/ollama/releases/latest/download/"

	// provisionRetries — число попыток сетевых операций до ошибки.
	provisionRetries = 3

	// provisionBackoffBase/Max — экспоненциальная задержка между попытками
	// с ограничением сверху (первый ретраим через ~1s, дальше ×2).
	provisionBackoffBase = 1 * time.Second
	provisionBackoffMax  = 15 * time.Second

	// downloadChunkSize — размер буфера потокового скачивания.
	downloadChunkSize = 32 * 1024
)

// ProgressFunc — прогресс подготовки движка для UI: percent 0..100 и человекочитаемое
// сообщение. Мост на Wails Events из main:
//
//	OnProgress: func(pct float64, msg string) {
//	    runtime.EventsEmit(appCtx, "ollama:progress",
//	        map[string]any{"percent": pct, "message": msg})
//	}
//
// (или тот же payload через SSE-стрим локального сервера).
type ProgressFunc func(percent float64, message string)

// archiveKind — формат архива релиза Ollama.
type archiveKind int

const (
	kindZip archiveKind = iota + 1 // windows/darwin
	kindTgz                        // linux (.tgz с bin/ и lib/)
)

// inferArchiveKind — формат по расширению имени ассета.
func inferArchiveKind(name string) archiveKind {
	if strings.HasSuffix(name, ".tgz") || strings.HasSuffix(name, ".tar.gz") {
		return kindTgz
	}
	return kindZip
}

// ProvisionOptions — зависимости провижинера. Всё опционально: нулевая
// структура даёт дефолтный сценарий (последний релиз GitHub, qwen2.5-coder:1.5b,
// порт 11435, лог в stdout).
type ProvisionOptions struct {
	// Model — имя модели для /api/pull (0 — DefaultOllamaModel).
	Model string

	// Host — адрес движка без схемы (0 — DefaultOllamaHost). Используется,
	// если менеджер не передан и не запущен.
	Host string

	// OnProgress — прогресс скачивания/загрузки модели для UI (nil — пропускать).
	OnProgress ProgressFunc

	// Logf — логгер провижинера (nil — os.Stdout с префиксом [OLLAMA]).
	Logf func(format string, args ...any)

	// Retries — число попыток сетевых операций (0 — provisionRetries).
	Retries int

	// Manager — уже существующий менеджер движка: провижинер использует его
	// для проверки готовности и pull'а модели, а при необходимости запускает
	// сам. Без него создаётся собственный экземпляр.
	Manager *OllamaManager

	// APIURL/DownloadBase — переопределение источников релиза (тесты, зеркала).
	APIURL       string
	DownloadBase string
}

// OllamaProvisioner — состояние подготовки движка: опции, HTTP-клиент и
// запущенный/переданный менеджер.
type OllamaProvisioner struct {
	opts   ProvisionOptions
	client *http.Client // без Timeout: длительность ограничивает ctx запроса

	mu  sync.Mutex
	mgr *OllamaManager
}

// NewOllamaProvisioner готовит провижинер, подставляя дефолты.
func NewOllamaProvisioner(o ProvisionOptions) *OllamaProvisioner {
	if o.Model == "" {
		o.Model = DefaultOllamaModel
	}
	if o.Host == "" {
		o.Host = DefaultOllamaHost
	}
	if o.Retries <= 0 {
		o.Retries = provisionRetries
	}
	if o.APIURL == "" {
		o.APIURL = defaultProvisionAPIURL
	}
	if o.DownloadBase == "" {
		o.DownloadBase = defaultProvisionDownloadBase
	}
	if o.Logf == nil {
		o.Logf = func(format string, args ...any) {
			fmt.Fprintf(os.Stdout, "[OLLAMA] "+format+"\n", args...)
		}
	}
	return &OllamaProvisioner{opts: o, client: &http.Client{}, mgr: o.Manager}
}

// EnsureOllamaReady — полный цикл подготовки: бинарник → сервер → модель.
// Вызывается до первого использования LLM; идемпотентен на каждом шаге.
func (p *OllamaProvisioner) EnsureOllamaReady(ctx context.Context, workDir string) error {
	if err := p.EnsureBinary(ctx, workDir); err != nil {
		return fmt.Errorf("ollama: бинарник: %w", err)
	}

	mgr := p.Manager()
	if mgr == nil {
		mgr = NewOllamaManager(OllamaOptions{Host: p.opts.Host, Logf: p.opts.Logf})
	}
	if !mgr.Running() {
		p.report(0, "запуск сервера Ollama…")
		if err := mgr.Start(ctx, workDir); err != nil {
			return fmt.Errorf("ollama: старт сервера: %w", err)
		}
		p.mu.Lock()
		p.mgr = mgr
		p.mu.Unlock()
	}

	if err := p.EnsureModel(ctx); err != nil {
		return fmt.Errorf("ollama: модель %s: %w", p.opts.Model, err)
	}
	p.report(100, "движок готов")
	return nil
}

// EnsureOllamaReady — пакетная обёртка с дефолтами для тонкой точки входа.
// Метод на провижинере предпочтительнее: даёт доступ к Manager() для Stop().
func EnsureOllamaReady(ctx context.Context, workDir string) error {
	return NewOllamaProvisioner(ProvisionOptions{}).EnsureOllamaReady(ctx, workDir)
}

// Manager — менеджер движка (переданный через Options или запущенный
// провижинером); nil до первого EnsureOllamaReady.
func (p *OllamaProvisioner) Manager() *OllamaManager {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mgr
}

// baseURL — адрес API движка: от живого менеджера или из опций.
func (p *OllamaProvisioner) baseURL() string {
	if mgr := p.Manager(); mgr != nil {
		return mgr.BaseURL()
	}
	return "http://" + p.opts.Host
}

// EnsureBinary гарантирует бинарник .workplace/bin/ollama(.exe): существующий
// файл принимается как есть, иначе — скачивание с ретраями, распаковка и
// проверка запуска.
func (p *OllamaProvisioner) EnsureBinary(ctx context.Context, workDir string) error {
	if workDir == "" {
		return errors.New("ollama: пустой workDir")
	}

	root := filepath.Join(workDir, ".workplace")
	binPath := filepath.Join(root, "bin", ollamaExeName())

	if fi, err := os.Stat(binPath); err == nil && !fi.IsDir() {
		p.report(100, "Ollama уже установлена: "+binPath)
		return nil
	}

	p.report(0, "поиск последнего релиза Ollama…")
	if err := p.retry(ctx, "установка ollama", func(ctx context.Context) error {
		url, kind := p.resolveRelease(ctx)
		p.logf("скачивание %s", url)

		// Качаем во временный .part: недокачка не оставляет пол-бинарника.
		tmp := binPath + ".part"
		if err := p.downloadFile(ctx, url, tmp); err != nil {
			os.Remove(tmp)
			return fmt.Errorf("скачивание %s: %w", url, err)
		}
		if err := extractArchive(tmp, root, kind); err != nil {
			os.Remove(tmp)
			return fmt.Errorf("распаковка архива: %w", err)
		}
		os.Remove(tmp)

		// Бит исполнения: в zip его может не быть, у tar — зависит от упаковщика.
		if runtime.GOOS != "windows" {
			if err := os.Chmod(binPath, 0o755); err != nil {
				return fmt.Errorf("chmod %s: %w", binPath, err)
			}
		}
		return p.verifyBinary(ctx, binPath)
	}); err != nil {
		return err
	}

	p.report(100, "Ollama установлена: "+binPath)
	return nil
}

// githubRelease — подмножество ответа GitHub API releases/latest.
type githubRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// resolveRelease подбирает URL архива релиза под текущую платформу.
// Основной путь — GitHub API (устойчив к переименованиям ассетов); при его
// недоступности/лимитах и если подходящего ассета нет — conventional URL
// releases/latest/download/<имя> без знания тега.
func (p *OllamaProvisioner) resolveRelease(ctx context.Context) (string, archiveKind) {
	want, kind := fallbackAssetName(runtime.GOOS, runtime.GOARCH)
	fallback := p.opts.DownloadBase + want

	rel, err := p.fetchLatestRelease(ctx)
	if err != nil {
		p.logf("github api недоступен (%v) — пробую conventional URL %s", err, fallback)
		return fallback, kind
	}
	// Точное совпадение с conventional именем — самый предсказуемый ассет.
	for _, a := range rel.Assets {
		if a.Name == want {
			return a.BrowserDownloadURL, inferArchiveKind(a.Name)
		}
	}
	// Затем любой платформенный (имена с версией внутри).
	for _, a := range rel.Assets {
		if assetMatchesPlatform(a.Name, runtime.GOOS, runtime.GOARCH) {
			return a.BrowserDownloadURL, inferArchiveKind(a.Name)
		}
	}
	p.logf("в релизе %s нет ассета для %s/%s — пробую %s",
		rel.TagName, runtime.GOOS, runtime.GOARCH, fallback)
	return fallback, kind
}

// fetchLatestRelease — GET releases/latest с обязательными заголовками API.
func (p *OllamaProvisioner) fetchLatestRelease(ctx context.Context) (*githubRelease, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.opts.APIURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "workplace-desktop") // api.github.com требует UA

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github api: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github api: HTTP %d (лимит или недоступен)", resp.StatusCode)
	}

	var rel githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("github api: разбор ответа: %w", err)
	}
	return &rel, nil
}

// fallbackAssetName — conventional имя ассета последнего релиза для платформы.
func fallbackAssetName(goos, goarch string) (string, archiveKind) {
	switch goos {
	case "windows":
		return fmt.Sprintf("ollama-windows-%s.zip", goarch), kindZip
	case "linux":
		// .tgz содержит bin/ и lib/ (cuda/rocm); rocm-вариант отбрасываем.
		return fmt.Sprintf("ollama-linux-%s.tgz", goarch), kindTgz
	default: // darwin — universal-сборка
		return "ollama-darwin.zip", kindZip
	}
}

// assetMatchesPlatform — подходит ли имя ассета платформе (второй эшелон
// после точного совпадения).
func assetMatchesPlatform(name, goos, goarch string) bool {
	switch goos {
	case "windows":
		return strings.HasPrefix(name, "ollama-windows-") && strings.HasSuffix(name, ".zip")
	case "linux":
		return strings.HasPrefix(name, "ollama-linux-"+goarch) &&
			strings.HasSuffix(name, ".tgz") && !strings.Contains(name, "rocm")
	case "darwin":
		return strings.HasPrefix(name, "ollama-darwin") && strings.HasSuffix(name, ".zip")
	}
	return false
}

// downloadFile скачивает url в dst потоково, репортя прогресс раз в процент.
func (p *OllamaProvisioner) downloadFile(ctx context.Context, url, dst string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("запрос %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}

	// Создаём родительскую директорию: .workplace/bin/ может не существовать.
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("создание директории %s: %w", filepath.Dir(dst), err)
	}

	f, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("создание %s: %w", dst, err)
	}
	keep := false // при успехе файл остаётся, иначе удаляем недокачку
	defer func() {
		_ = f.Close()
		if !keep {
			os.Remove(dst)
		}
	}()

	total := resp.ContentLength
	buf := make([]byte, downloadChunkSize)
	var written int64
	lastPct := -1.0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return fmt.Errorf("запись %s: %w", dst, werr)
			}
			written += int64(n)

			pct := -1.0 // неизвестный размер — репортим только сообщение
			if total > 0 {
				pct = float64(written) / float64(total) * 100
			}
			// Троттлинг: не чаще раза в процент, чтобы не топить UI события.
			if pct < 0 || pct-lastPct >= 1 {
				p.report(pct, fmt.Sprintf("скачивание %s из %s",
					humanBytes(written), humanBytes(total)))
				lastPct = pct
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("чтение потока %s: %w", url, rerr)
		}
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("закрытие %s: %w", dst, err)
	}
	keep = true
	return nil
}

// extractArchive распаковывает архив релиза в корень .workplace:
// бинарник — в bin/, библиотеки (linux tgz) — с сохранением структуры lib/.
func extractArchive(src, root string, kind archiveKind) error {
	switch kind {
	case kindZip:
		return extractZip(src, root)
	case kindTgz:
		return extractTgz(src, root)
	default:
		return fmt.Errorf("неизвестный формат архива %d", kind)
	}
}

// installTarget — куда класть запись архива относительно корня .workplace.
// Понятны только бинарник и lib/: README/licenses/etc. в .workplace не нужны.
func installTarget(entryName string) (rel string, isBin bool, ok bool) {
	clean := filepath.ToSlash(filepath.Clean(strings.TrimPrefix(entryName, "."+string(filepath.Separator))))
	switch {
	case clean == "ollama" || clean == "ollama.exe": // zip: бинарник в корне архива
		return "bin/" + clean, true, true
	case strings.HasPrefix(clean, "bin/"):
		return clean, true, true
	case strings.HasPrefix(clean, "lib/"):
		return clean, false, true
	}
	return "", false, false
}

// writeExtracted — файл по пути rel от корня с указанным режимом.
func writeExtracted(root, rel string, r io.Reader, mode os.FileMode) error {
	dest := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("каталог %s: %w", filepath.Dir(dest), err)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return fmt.Errorf("создание %s: %w", dest, err)
	}
	_, cerr := io.Copy(f, r)
	cloerr := f.Close()
	if cerr != nil {
		return fmt.Errorf("запись %s: %w", dest, cerr)
	}
	if cloerr != nil {
		return fmt.Errorf("закрытие %s: %w", dest, cloerr)
	}
	// Режим применяется явно: OpenFile не меняет perms у существующего файла.
	return os.Chmod(dest, mode)
}

func extractZip(src, root string) error {
	f, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("открытие архива: %w", err)
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		return fmt.Errorf("статус архива: %w", err)
	}
	zr, err := zip.NewReader(f, stat.Size())
	if err != nil {
		return fmt.Errorf("чтение zip: %w", err)
	}
	for _, zf := range zr.File {
		rel, isBin, ok := installTarget(zf.Name)
		if !ok || zf.FileInfo().IsDir() {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			return fmt.Errorf("чтение %s: %w", zf.Name, err)
		}
		cerr := writeExtracted(root, rel, rc, modeFor(isBin))
		rc.Close()
		if cerr != nil {
			return cerr
		}
	}
	return nil
}

func extractTgz(src, root string) error {
	f, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("открытие архива: %w", err)
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("чтение gzip: %w", err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("чтение tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg { // симлинки/каталоги не интересуют
			continue
		}
		rel, isBin, ok := installTarget(hdr.Name)
		if !ok {
			continue
		}
		if cerr := writeExtracted(root, rel, tr, modeFor(isBin)); cerr != nil {
			return cerr
		}
	}
}

// modeFor — режим распакованного файла: исполняемый для bin/, обычный для lib/.
func modeFor(isBin bool) os.FileMode {
	if isBin {
		return 0o755
	}
	return 0o644
}

// verifyBinary — контроль целостности: бинарник должен запускаться и отвечать
// на --version (иначе архив побит или платформа не та).
func (p *OllamaProvisioner) verifyBinary(ctx context.Context, binPath string) error {
	cmd := exec.CommandContext(ctx, binPath, "--version")
	setPlatformProcAttr(cmd) // CREATE_NO_WINDOW на Windows
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s --version: %w (вывод: %q)",
			filepath.Base(binPath), err, strings.TrimSpace(string(out)))
	}
	p.logf("бинарник проверен: %s", strings.TrimSpace(string(out)))
	return nil
}

// EnsureModel гарантирует наличие целевой модели у запущенного сервера:
// /api/tags → при отсутствии POST /api/pull со стриминговым прогрессом.
func (p *OllamaProvisioner) EnsureModel(ctx context.Context) error {
	base := p.baseURL()
	target := p.opts.Model

	var names []string
	if err := p.retry(ctx, "чтение /api/tags", func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/tags", nil)
		if err != nil {
			return fmt.Errorf("/api/tags: запрос: %w", err)
		}
		resp, err := p.client.Do(req)
		if err != nil {
			return fmt.Errorf("%s/api/tags: %w", base, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("/api/tags: HTTP %d", resp.StatusCode)
		}

		var tags struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&tags); err != nil {
			return fmt.Errorf("/api/tags: разбор: %w", err)
		}
		names = names[:0]
		for _, m := range tags.Models {
			names = append(names, m.Name)
		}
		return nil
	}); err != nil {
		return err
	}

	for _, n := range names {
		if modelMatches(n, target) {
			p.report(100, fmt.Sprintf("модель %s уже загружена", target))
			return nil
		}
	}

	p.report(0, fmt.Sprintf("загрузка модели %s…", target))
	// Ретраи безопасны: Ollama возобновляет pull со скачанных слоёв.
	return p.retry(ctx, "загрузка модели "+target, func(ctx context.Context) error {
		return p.pullModel(ctx, base, target)
	})
}

// pullEvent — строка NDJSON-стрима /api/pull.
type pullEvent struct {
	Status    string `json:"status"`
	Total     int64  `json:"total"`
	Completed int64  `json:"completed"`
	Error     string `json:"error"`
}

// pullModel тянет модель, репортя прогресс при смене статуса или на каждом
// целом проценте.
func (p *OllamaProvisioner) pullModel(ctx context.Context, base, model string) error {
	body, err := json.Marshal(map[string]any{"model": model, "stream": true})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/pull", strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s/api/pull: %w", base, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("/api/pull: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 4096), 1<<20) // строки со слоями бывают длинными

	lastPct, lastStatus := -1.0, ""
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev pullEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue // не JSON — служебная строка, не роняем стрим
		}
		if ev.Error != "" {
			return fmt.Errorf("/api/pull: %s", ev.Error)
		}

		pct := lastPct // события верификации приходят без total
		if ev.Total > 0 {
			pct = float64(ev.Completed) / float64(ev.Total) * 100
		}
		if ev.Status != lastStatus || pct-lastPct >= 1 {
			p.report(pct, ev.Status)
			lastPct, lastStatus = pct, ev.Status
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("/api/pull: чтение потока: %w", err)
	}

	p.report(100, "модель "+model+" загружена")
	return nil
}

// modelMatches — совпадение имени модели с учётом суффиксов :latest и -latest.
func modelMatches(have, want string) bool {
	if have == want {
		return true
	}
	have = strings.TrimSuffix(have, ":latest")
	have = strings.TrimSuffix(have, "-latest")
	want = strings.TrimSuffix(want, ":latest")
	want = strings.TrimSuffix(want, "-latest")
	return have == want
}

// retry выполняет fn до Retries попыток с экспоненциальной задержкой и джиттером.
// Отмена ctx прерывает и паузы: ретраить после отмены бессмысленно.
func (p *OllamaProvisioner) retry(ctx context.Context, what string, fn func(context.Context) error) error {
	attempts := p.opts.Retries
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		lastErr = fn(ctx)
		if lastErr == nil {
			return nil
		}
		if ctx.Err() != nil {
			break // отменён — не ретраим
		}
		p.logf("%s: попытка %d/%d не удалась: %v", what, attempt, attempts, lastErr)
		if attempt < attempts {
			if err := sleepCtx(ctx, backoffDelay(attempt)); err != nil {
				break
			}
		}
	}
	return fmt.Errorf("%s (попыток: %d): %w", what, attempts, lastErr)
}

// backoffDelay — задержка попытки: base × 2^(attempt-1) с потолком и джиттером
// до половины, чтобы разойтись с параллельными клиентами.
func backoffDelay(attempt int) time.Duration {
	d := provisionBackoffBase * (1 << uint(attempt-1))
	if d > provisionBackoffMax {
		d = provisionBackoffMax
	}
	return d - d/2 + time.Duration(rand.Int64N(int64(d/2)+1))
}

// sleepCtx — пауза с отменой по ctx.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// report — прогресс в UI с зажимом 0..100.
func (p *OllamaProvisioner) report(percent float64, message string) {
	if p.opts.OnProgress == nil {
		return
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	p.opts.OnProgress(percent, message)
}

// logf — вывод в логгер провижинера.
func (p *OllamaProvisioner) logf(format string, args ...any) {
	p.opts.Logf(format, args...)
}

// humanBytes — человекочитаемый размер для сообщений прогресса.
func humanBytes(n int64) string {
	if n <= 0 {
		return "?"
	}
	const unit = 1024
	units := []string{"B", "KB", "MB", "GB"}
	v := float64(n)
	var i int
	for i = 1; i < len(units) && v >= unit; i++ {
		v /= unit
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}