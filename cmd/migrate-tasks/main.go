// Command migrate-tasks мигрирует метаданные задач таск-трекера из Markdown
// front-matter в SQLite:
//
//	.workplace/features/<id>.md  →  tasks (type='feature')
//	.workplace/stories/<id>.md   →  tasks (type='story')
//
// Как читается файл: только голова (~2KB, как head-scan FileStore.ListByStage) —
// тело задачи в БД не нужно. Если закрывающий разделитель front-matter не нашёлся
// в окне (аномально большой шапка), делаем fallback на полное чтение.
//
// Как пишется: через SQLiteTaskStore.SaveFeature/SaveStory, которые используют
// INSERT ... ON CONFLICT(id) DO UPDATE — семантика INSERT OR REPLACE
// (идемпотентность): повторный запуск миграции только обновляет метаданные
// и не трогает created_at. Тело задачи остаётся в .md-файле.
//
// Запуск:
//
//	go run ./cmd/migrate-tasks [-dir <корень проекта>] [-dry-run]
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	sqlitestore "github.com/mvtataurov-tech/workplace/internal/infrastructure/storage/sqlite"
)

// headLimit — размер головы файла, читаемой для извлечения front-matter.
// Запас до 2KB покрывает любой реальный front-matter с запасом.
const headLimit = 2048

// Имена подпапок хранилища задач (зеркалит storage.FeaturesDir/StoriesDir —
// дублируем литералы, чтобы не тянуть в скрипт весь пакет storage).
const (
	featuresDir = "features"
	storiesDir  = "stories"
)

func main() {
	var (
		dir    string
		dryRun bool
	)
	flag.StringVar(&dir, "dir", ".", `корень проекта (папка с .workplace/)`)
	flag.BoolVar(&dryRun, "dry-run", false, "показать план миграции без записи в БД")
	flag.Parse()

	root := filepath.Join(dir, ".workplace")
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		fatalf(`папка %q не найдена (укажите -dir <корень проекта>)`, root)
	}

	var store *sqlitestore.SQLiteTaskStore
	if dryRun {
		fmt.Println("=== DRY RUN: БД не открывается, записи не выполняются ===")
	} else {
		var err error
		store, err = sqlitestore.New(root) // .workplace/tasks.db + InitSchema
		if err != nil {
			fatalf("открытие БД: %v", err)
		}
		defer store.Close()
		fmt.Printf("БД: %s\n", store.Path())
	}

	files, err := collectTaskFiles(root)
	if err != nil {
		fatalf("%v", err)
	}
	if len(files) == 0 {
		fmt.Println("Задач не найдено — нечего мигрировать.")
		return
	}
	fmt.Printf("Найдено задач: %d\n\n", len(files))

	var migrated, failed int
	for i, tf := range files {
		desc, err := migrateFile(store, tf, dryRun)
		mark := "ok"
		if err != nil {
			mark = "ERR"
			failed++
		} else {
			migrated++
		}
		fmt.Printf("[%3d/%d] %-3s  %-18s %s\n", i+1, len(files), mark, desc, tf.rel)
		if err != nil {
			fmt.Printf("        └─ %v\n", err)
		}
	}

	fmt.Printf("\nГотово: %d ok, %d ошибок (всего %d)%s\n",
		migrated, failed, len(files),
		map[bool]string{true: "  [dry-run — ничего не записано]", false: ""}[dryRun])
	if failed > 0 {
		os.Exit(1)
	}
}

// taskFile — один .md-файл задачи: путь, путь относительно root (для вывода)
// и тип по расположению в дереве (fallback, если type нет во front-matter).
type taskFile struct {
	path string // абсолютный/полный путь к файлу
	rel  string // путь относительно .workplace/ — для прогресса
	typ  sqlitestore.TaskType
}

// collectTaskFiles собирает и сортирует все .md из features/ и stories/.
func collectTaskFiles(root string) ([]taskFile, error) {
	sources := []struct {
		sub string
		typ sqlitestore.TaskType
	}{
		{featuresDir, sqlitestore.TaskFeature},
		{storiesDir, sqlitestore.TaskStory},
	}
	var out []taskFile
	for _, src := range sources {
		dirPath := filepath.Join(root, src.sub)
		entries, err := os.ReadDir(dirPath)
		if errors.Is(err, os.ErrNotExist) {
			continue // папка ещё не создана — просто пропускаем
		}
		if err != nil {
			return nil, fmt.Errorf("чтение %q: %w", dirPath, err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names) // детерминированный порядок миграции
		for _, name := range names {
			out = append(out, taskFile{
				path: filepath.Join(dirPath, name),
				rel:  src.sub + "/" + name,
				typ:  src.typ,
			})
		}
	}
	return out, nil
}

// fileDesc — человекочитаемое описание строки миграции для прогресса.
type fileDesc struct {
	kind string // feature / story / epic
	id   string
}

func (d fileDesc) String() string { return d.kind + " " + d.id }

// migrateFile мигрирует один файл: head-read → YAML → SaveFeature/SaveStory.
// В dry-run только парсит и возвращает описание, не трогая БД.
func migrateFile(store *sqlitestore.SQLiteTaskStore, tf taskFile, dryRun bool) (fileDesc, error) {
	fields, err := readFrontMatter(tf.path)
	if err != nil {
		return fileDesc{}, fmt.Errorf("front-matter: %w", err)
	}

	// ID: из front-matter; если поля нет — имя файла без .md.
	id := fields["id"]
	if id == "" {
		id = strings.TrimSuffix(filepath.Base(tf.path), ".md")
	}
	// Тип: из front-matter; fallback — по папке, где лежит файл.
	typ := sqlitestore.TaskType(fields["type"])
	if typ == "" {
		typ = tf.typ
	}

	status := domain.TaskDraft
	if v := fields["status"]; v != "" {
		st, err := domain.ParseTaskStatus(v)
		if err != nil {
			return fileDesc{}, err // «неизвестный статус» — ошибка файла
		}
		status = st
	}

	desc := fileDesc{kind: string(typ), id: id}

	switch typ {
	case sqlitestore.TaskFeature:
		f := &domain.Feature{
			ID:       id,
			ParentID: fields["parent_id"],
			Title:    fields["title"],
			Status:   status,
			Priority: domain.Priority(fields["priority"]),
		}
		if dryRun {
			return desc, nil
		}
		if err := store.SaveFeature(f); err != nil {
			return desc, err
		}

	case sqlitestore.TaskStory:
		pr := 0
		if v := fields["pr"]; v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return desc, fmt.Errorf("неверный pr %q", v)
			}
			pr = n
		}
		st := &domain.Story{
			ID:          id,
			ParentID:    fields["parent_id"],
			Title:       fields["title"],
			Status:      status,
			Priority:    domain.Priority(fields["priority"]),
			Branch:      fields["branch"],
			PRNumber:    pr,
			ExternalID:  fields["external_id"],
			ExternalURL: fields["external_url"],
		}
		if dryRun {
			return desc, nil
		}
		if err := store.SaveStory(st); err != nil {
			return desc, err
		}

	case sqlitestore.TaskEpic:
		// Эпики живут в .workplace/ как артефакты; если тип 'epic' вдруг
		// попал во front-matter задачи — кладём через универсальный Upsert.
		meta := &sqlitestore.TaskMeta{
			ID:       id,
			Type:     sqlitestore.TaskEpic,
			ParentID: fields["parent_id"],
			Title:    fields["title"],
			Status:   status,
			Priority: domain.Priority(fields["priority"]),
		}
		if dryRun {
			return desc, nil
		}
		if err := store.Upsert(meta); err != nil {
			return desc, err
		}

	default:
		return desc, fmt.Errorf("неизвестный тип задачи %q", typ)
	}
	return desc, nil
}

// --- чтение head + YAML --------------------------------------------------------

// readFrontMatter читает только голову файла (headLimit байт) и вырезает блок
// YAML front-matter. Если закрывающий разделитель в окно не поместился —
// fallback на полное чтение файла (редкий случай аномально большой шапки).
func readFrontMatter(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("открытие: %w", err)
	}
	head, err := io.ReadAll(io.LimitReader(f, headLimit))
	closeErr := f.Close()
	if err != nil {
		return nil, fmt.Errorf("чтение головы: %w", err)
	}
	if fm, ok := splitFrontMatter(head); ok {
		return parseYAMLFields(fm)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("закрытие файла: %w", closeErr)
	}

	// Головы не хватило — читаем файл целиком.
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("полное чтение: %w", err)
	}
	fm, ok := splitFrontMatter(data)
	if !ok {
		return nil, errors.New("нет YAML front-matter (ожидался --- в начале файла)")
	}
	return parseYAMLFields(fm)
}

// splitFrontMatter вырезает блок между открывающим и закрывающим разделителями.
// CRLF нормализуется в LF (файлы из git autocrlf).
func splitFrontMatter(data []byte) (string, bool) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	const delim = "---\n"
	if !strings.HasPrefix(text, delim) && text != delim {
		return "", false
	}
	rest := strings.TrimPrefix(text, delim)
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", false // закрытый разделитель не найден (мог обрезаться на голове)
	}
	return rest[:end], true
}

// parseYAMLFields разбирает блок front-matter в плоские строковые поля.
// yaml.v3 используется вместо неэкспортированного storage.parseFrontMatter:
// значения приводятся к строкам (pr: 42 → "42").
func parseYAMLFields(fm string) (map[string]string, error) {
	var raw map[string]any
	if err := yaml.Unmarshal([]byte(fm), &raw); err != nil {
		return nil, fmt.Errorf("разбор YAML: %w", err)
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		switch x := v.(type) {
		case nil:
			out[k] = ""
		case string:
			out[k] = strings.TrimSpace(x)
		default:
			out[k] = fmt.Sprint(x) // числа, bool — приводим к строке
		}
	}
	return out, nil
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "migrate-tasks: "+format+"\n", args...)
	os.Exit(1)
}
