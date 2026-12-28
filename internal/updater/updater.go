// Package updater — безопасное автообновление единого бинарника:
//
//   - CheckForUpdate сравнивает текущую версию с последним релизом GitHub
//     (repos/mvtataurov-tech/workplace/releases/latest);
//   - ApplyUpdate скачивает ассет для текущей ОС/архитектуры и файл подписи
//     .minisig, проверяет подпись minisign встроенным публичным ключом и
//     атомарно заменяет бинарник через go-update, сохраняя старую версию
//     как <бинарник>.old;
//   - CheckStartup/ConfirmStartup реализуют откат: маркер
//     <бинарник>.update-pending фиксирует запуск новой версии; если она не
//     подтвердила инициализацию (panic, ошибка конфигурации), следующий
//     запуск восстанавливает .old и перезапускает старую версию (Restart).
//
// Ограничение: откат срабатывает, когда новая версия хотя бы запускается и
// доходит до CheckStartup. Бинарник, который ОС не может исполнить вовсе
// (не та архитектура, отсутствующие библиотеки), требует ручного восстановления
// из .old.
package updater

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/version"
)

// Options — параметры Updater. Zero value пригоден для продакшена:
// GitHub API по умолчанию, текущий исполняемый файл, встроенный ключ.
type Options struct {
	// APIBaseURL — базовый URL GitHub API; пусто — DefaultAPIBaseURL.
	// В тестах подменяется httptest-сервером.
	APIBaseURL string
	// HTTPClient — клиент для API и загрузки ассетов; nil — http.Client
	// без глобального таймаута (таймауты задаются контекстом запроса).
	HTTPClient *http.Client
	// PublicKey — публичный ключ minisign (base64, вторая строка .pub-файла);
	// пусто — встроенный DefaultPublicKey.
	PublicKey string
	// TargetPath — обновляемый бинарник; пусто — текущий исполняемый файл.
	TargetPath string
	// CurrentVersion — версия бинарника на диске; пусто — version.Version.
	CurrentVersion string
	// Logger — журнал операций и отката; nil — slog.Default().
	Logger *slog.Logger
}

// Updater — сервис автообновления одного бинарника.
type Updater struct {
	apiBaseURL string
	client     *http.Client
	publicKey  string
	targetPath string
	targetErr  error
	logger     *slog.Logger

	applyMu   sync.Mutex // одновременно применяется одно обновление
	versionMu sync.RWMutex
	current   string // версия бинарника на диске (после ApplyUpdate — новая)
}

// New создаёт Updater; путь текущего исполняемого файла определяется
// сразу, чтобы после замены бинарника не зависеть от os.Executable.
func New(opts Options) *Updater {
	u := &Updater{
		apiBaseURL: strings.TrimRight(opts.APIBaseURL, "/"),
		client:     opts.HTTPClient,
		publicKey:  opts.PublicKey,
		targetPath: opts.TargetPath,
		logger:     opts.Logger,
		current:    opts.CurrentVersion,
	}
	if u.apiBaseURL == "" {
		u.apiBaseURL = DefaultAPIBaseURL
	}
	if u.client == nil {
		u.client = &http.Client{}
	}
	if u.publicKey == "" {
		u.publicKey = DefaultPublicKey
	}
	if u.logger == nil {
		u.logger = slog.Default()
	}
	if u.current == "" {
		u.current = version.Version
	}
	if u.targetPath == "" {
		p, err := os.Executable()
		u.targetPath, u.targetErr = p, err
	}
	return u
}

// CurrentVersion — версия бинарника на диске. После успешного ApplyUpdate
// это новая версия, хотя работающий процесс остаётся старым до перезапуска.
func (u *Updater) CurrentVersion() string {
	u.versionMu.RLock()
	defer u.versionMu.RUnlock()
	return u.current
}

// target — путь обновляемого бинарника.
func (u *Updater) target() (string, error) {
	if u.targetErr != nil {
		return "", fmt.Errorf("не удалось определить путь бинарника: %w", u.targetErr)
	}
	return u.targetPath, nil
}

// defaultUpdater — экземпляр для функций пакета: текущий бинарник,
// встроенный публичный ключ, GitHub API по умолчанию.
var defaultUpdater = New(Options{})

// CheckForUpdate возвращает последний релиз, если он новее currentVersion,
// иначе nil (обновлений нет). Нерелизная currentVersion ("dev") считается
// старее любого релиза.
func CheckForUpdate(currentVersion string) (*ReleaseInfo, error) {
	return defaultUpdater.CheckForUpdate(currentVersion)
}

// ApplyUpdate скачивает, проверяет и применяет релиз к текущему бинарнику.
func ApplyUpdate(release *ReleaseInfo) error {
	return defaultUpdater.ApplyUpdate(release)
}

// CheckStartup — проверка отката при старте (вызывать до чтения конфигурации).
func CheckStartup() (*StartupStatus, error) {
	return defaultUpdater.CheckStartup()
}

// ConfirmStartup — подтверждение успешной инициализации новой версии.
func ConfirmStartup() error {
	return defaultUpdater.ConfirmStartup()
}
