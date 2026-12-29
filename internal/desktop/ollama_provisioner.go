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
	"math/rand/v2" — нет, исправим ниже
)
