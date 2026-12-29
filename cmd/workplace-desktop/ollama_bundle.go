// ollama_bundle.go — встроенный бинарник Ollama в десктопной сборке.
//
// Схема сборки (см. Makefile, цели ollama-linux / ollama-darwin /
// ollama-windows):
//
//  1. make <цель>-desktop-wails-<ос> перед wails build скачивает бинарник
//     ollama целевой платформы с GitHub Releases и кладёт его в
//     assets/ollama/ollama — внутри Go-пакета wails-приложения.
//  2. //go:embed впекает файл в исполняемый файл приложения — именно так
//     Wails «включает папку в сборку»: wails.json сторонние файлы не копирует,
//     единственный носитель — сам Go-бинарник (embedded assets).
//  3. На старте extractBundledOllama распаковывает бинарник в
//     <workDir>/.workplace/bin/ollama(.exe), после чего
//     OllamaProvisioner.EnsureBinary видит установленным и пропускает
//     скачивание ~1 GB с GitHub.
//
// Префикс all: в go:embed нужен, чтобы директива компилировалась и когда
// каталог содержит только placeholder .gitkeep (клон репозитория без
// выполненного make): тогда ReadFile возвращает ошибку и распаковка — no-op,
// бинарник скачивается провижинером как раньше.
package main

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// ollamaAssets — assets wails-приложения: frontend/dist (заглушка) и
// assets/ollama/ollama (бинарник движка, если его скачал Makefile).
//
//go:embed all:assets/ollama
var ollamaAssets embed.FS

// bundledOllamaPath — путь бинарника внутри embed.FS. Makefile переименовывает
// ollama.exe в «ollama», поэтому имя единое для всех платформ.
const bundledOllamaPath = "assets/ollama/ollama"

// extractBundledOllama распаковывает встроенный бинарник Ollama в
// <workDir>/.workplace/bin/ и возвращает его путь (пустая строка — во встроенных
// ассетах бинарника нет: сборка без цели make ollama-*).
//
// Идемпотентна: существующий файл назначения (прошлая распаковка или
// скачивание провижинером) не перезаписывается. Запись идёт через .part +
// rename: обрыв посередине не оставляет пол-бинарника, который EnsureBinary
// принял бы за установленный.
func extractBundledOllama(workDir string) (string, error) {
	data, err := ollamaAssets.ReadFile(bundledOllamaPath)
	if err != nil || len(data) == 0 {
		// Бинарника во встроенных ассетах нет — это штатный вариант: бинарник
		// скачает OllamaProvisioner.EnsureBinary с GitHub Releases.
		return "", nil
	}

	name := "ollama"
	if runtime.GOOS == "windows" {
		name = "ollama.exe"
	}
	binDir := filepath.Join(workDir, ".workplace", "bin")
	dest := filepath.Join(binDir, name)

	// Уже установлена (прошлая распаковка или скачивание провижинером).
	if fi, serr := os.Stat(dest); serr == nil && !fi.IsDir() {
		return dest, nil
	}

	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", fmt.Errorf("каталог %s: %w", binDir, err)
	}

	tmp := dest + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return "", fmt.Errorf("создание %s: %w", tmp, err)
	}
	keep := false // при успехе файл переименовывается, иначе удаляем .part
	defer func() {
		_ = f.Close()
		if !keep {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return "", fmt.Errorf("запись %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("закрытие %s: %w", tmp, err)
	}
	keep = true

	// Бит исполнения: на Windows неиспользуется, но ставим явно — копия
	// могла унаследовать режим .part.
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmp, 0o755); err != nil {
			return "", fmt.Errorf("chmod %s: %w", tmp, err)
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		return "", fmt.Errorf("переименование %s → %s: %w", tmp, dest, err)
	}

	fmt.Fprintf(os.Stderr,
		"[OLLAMA] встроенный бинарник распакован: %s (%.1f MB)\n",
		dest, float64(len(data))/(1024*1024))
	return dest, nil
}
