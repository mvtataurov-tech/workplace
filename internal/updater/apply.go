package updater

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	update "github.com/inconshreveable/go-update"
)

const (
	// downloadTimeout — таймаут загрузки ассетов релиза.
	downloadTimeout = 10 * time.Minute
	// maxAssetBytes — предел размера ассета (защита от аномальных ответов).
	maxAssetBytes = 512 << 20
)

// ApplyUpdate скачивает бинарник и подпись .minisig, проверяет подпись
// встроенным публичным ключом и заменяет текущий бинарник. Старая версия
// сохраняется как <бинарник>.old, рядом пишется маркер отката
// <бинарник>.update-pending. После успеха требуется перезапуск приложения.
func (u *Updater) ApplyUpdate(release *ReleaseInfo) error {
	u.applyMu.Lock()
	defer u.applyMu.Unlock()

	if release == nil {
		return errors.New("релиз не передан")
	}
	if compareVersions(release.Version(), u.CurrentVersion()) <= 0 {
		return fmt.Errorf("релиз %s не новее текущей версии %s", release.TagName, u.CurrentVersion())
	}
	target, err := u.target()
	if err != nil {
		return err
	}
	binAsset, sigAsset, err := selectAssets(release, target)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
	defer cancel()
	bin, err := u.download(ctx, binAsset.URL)
	if err != nil {
		return fmt.Errorf("загрузка бинарника: %w", err)
	}
	sig, err := u.download(ctx, sigAsset.URL)
	if err != nil {
		return fmt.Errorf("загрузка подписи: %w", err)
	}
	if err := verifySignature(u.publicKey, bin, sig); err != nil {
		return err
	}

	mode := os.FileMode(0o755)
	if info, err := os.Stat(target); err == nil {
		mode = info.Mode().Perm()
	}
	// OldSavePath обязателен: по умолчанию go-update удаляет старый
	// бинарник, а он нужен для отката при неудачном старте новой версии.
	// Переименование target → target+".old" выполняется до установки нового.
	err = update.Apply(bytes.NewReader(bin), update.Options{
		TargetPath:  target,
		TargetMode:  mode,
		OldSavePath: target + ".old",
	})
	if err != nil {
		if rerr := update.RollbackError(err); rerr != nil {
			return fmt.Errorf("обновление сорвалось, автоматический откат не удался (%v): восстановите %s вручную: %w",
				rerr, target+".old", err)
		}
		return fmt.Errorf("применение обновления: %w", err)
	}

	marker := pendingUpdate{
		OldVersion: strings.TrimPrefix(u.CurrentVersion(), "v"),
		NewVersion: release.Version(),
		AppliedAt:  time.Now().UTC(),
	}
	if err := writeMarker(target+markerSuffix, marker); err != nil {
		return fmt.Errorf("обновление применено, но маркер отката не записан: %w", err)
	}
	u.versionMu.Lock()
	u.current = release.Version()
	u.versionMu.Unlock()
	u.logger.Info("обновление применено, требуется перезапуск",
		"version", release.Version(), "target", target)
	return nil
}

// selectAssets выбирает ассет бинарника для текущей ОС/архитектуры и парный
// файл подписи. Соглашение об именах ассетов релиза:
// <имя бинарника>-<os>-<arch>[.exe] и <имя ассета>.minisig. Бинарник может
// называться и коротко (workplace-web), и как скачанный ассет
// (workplace-web-linux-amd64): суффикс платформы не удваивается.
func selectAssets(release *ReleaseInfo, target string) (bin, sig *Asset, err error) {
	base := strings.TrimSuffix(filepath.Base(target), ".exe")
	platform := fmt.Sprintf("-%s-%s", runtime.GOOS, runtime.GOARCH)
	want := strings.TrimSuffix(base, platform) + platform
	if runtime.GOOS == "windows" {
		want += ".exe"
	}
	for i := range release.Assets {
		a := &release.Assets[i]
		switch a.Name {
		case want:
			bin = a
		case want + ".minisig":
			sig = a
		}
	}
	if bin == nil {
		return nil, nil, fmt.Errorf("в релизе %s нет ассета %s для %s/%s",
			release.TagName, want, runtime.GOOS, runtime.GOARCH)
	}
	if sig == nil {
		return nil, nil, fmt.Errorf("в релизе %s нет подписи %s.minisig", release.TagName, want)
	}
	return bin, sig, nil
}

// download загружает ассет с ограничением размера.
func (u *Updater) download(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "workplace-updater/"+u.CurrentVersion())
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("загрузка %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAssetBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAssetBytes {
		return nil, fmt.Errorf("ассет %s больше допустимого размера (%d байт)", url, maxAssetBytes)
	}
	return data, nil
}
