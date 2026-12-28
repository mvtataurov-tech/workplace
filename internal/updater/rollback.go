package updater

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"
)

// markerSuffix — суффикс маркера незавершённого обновления рядом с бинарником.
const markerSuffix = ".update-pending"

// pendingUpdate — маркер обновления: фиксирует версии и число стартов новой
// версии без подтверждённой инициализации (Attempts).
type pendingUpdate struct {
	OldVersion string    `json:"old_version"`
	NewVersion string    `json:"new_version"`
	Attempts   int       `json:"attempts"`
	AppliedAt  time.Time `json:"applied_at"`
}

// StartupStatus — результат проверки отката при старте.
type StartupStatus struct {
	// PendingUpdate — это первый запуск новой версии после обновления.
	PendingUpdate bool
	// RolledBack — прошлый запуск новой версии не подтвердился, .old восстановлен.
	RolledBack bool
	OldVersion string
	NewVersion string
}

// CheckStartup вызывается в самом начале main, до чтения конфигурации.
// Маркера нет — обновления не было. Attempts == 0 — первый запуск новой
// версии: попытка фиксируется в маркере. Attempts >= 1 — прошлый запуск
// упал (panic или ошибка конфигурации) до ConfirmStartup: восстанавливается
// .old, маркер удаляется, ошибка пишется в лог. После отката вызывающий
// должен перезапустить восстановленный бинарник через Restart.
func (u *Updater) CheckStartup() (*StartupStatus, error) {
	target, err := u.target()
	if err != nil {
		return nil, err
	}
	markerPath := target + markerSuffix
	data, err := os.ReadFile(markerPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("чтение маркера обновления: %w", err)
	}
	var m pendingUpdate
	if err := json.Unmarshal(data, &m); err != nil {
		// Повреждённый маркер не должен блокировать старт.
		u.logger.Warn("маркер обновления повреждён и удалён", "path", markerPath, "error", err)
		_ = os.Remove(markerPath)
		return nil, nil
	}
	if m.Attempts >= 1 {
		if err := restoreOld(target); err != nil {
			u.logger.Error("откат обновления не удался",
				"old", target+".old", "new_version", m.NewVersion, "error", err)
			return nil, fmt.Errorf("откат на %s: %w", target+".old", err)
		}
		_ = os.Remove(markerPath)
		u.logger.Error("обновление не удалось: выполнен откат на предыдущую версию",
			"new_version", m.NewVersion, "old_version", m.OldVersion,
			"reason", "новая версия не завершила инициализацию при прошлом запуске")
		return &StartupStatus{RolledBack: true, OldVersion: m.OldVersion, NewVersion: m.NewVersion}, nil
	}
	m.Attempts++
	if err := writeMarker(markerPath, m); err != nil {
		return nil, fmt.Errorf("запись маркера обновления: %w", err)
	}
	return &StartupStatus{PendingUpdate: true, OldVersion: m.OldVersion, NewVersion: m.NewVersion}, nil
}

// ConfirmStartup вызывается после успешной инициализации (конфигурация
// прочитана, сервер создан): обновление считается удачным — маркер и
// резервный .old удаляются. Вызов без маркера безопасен.
func (u *Updater) ConfirmStartup() error {
	target, err := u.target()
	if err != nil {
		return err
	}
	if err := os.Remove(target + markerSuffix); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("удаление маркера обновления: %w", err)
	}
	if err := os.Remove(target + ".old"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("удаление резервного бинарника: %w", err)
	}
	return nil
}

// restoreOld возвращает .old на место бинарника. На Unix rename атомарно
// заменяет файл (работающий процесс не мешает). На Windows запущенный exe
// нельзя перезаписать: он отводится в <бинарник>.failed, затем .old
// переименовывается на его место.
func restoreOld(target string) error {
	old := target + ".old"
	if _, err := os.Stat(old); err != nil {
		return fmt.Errorf("резервный бинарник недоступен: %w", err)
	}
	if runtime.GOOS == "windows" {
		failed := target + ".failed"
		_ = os.Remove(failed)
		if err := os.Rename(target, failed); err != nil {
			return err
		}
		if err := os.Rename(old, target); err != nil {
			_ = os.Rename(failed, target) // возвращаем как было
			return err
		}
		// .failed может остаться занятым текущим процессом — это не критично.
		_ = os.Remove(failed)
		return nil
	}
	return os.Rename(old, target)
}

// Restart перезапускает бинарник по TargetPath — после отката это
// восстановленная старая версия. На Unix процесс замещается через exec,
// на Windows запускается новый процесс и текущий завершается.
func (u *Updater) Restart() error {
	target, err := u.target()
	if err != nil {
		return err
	}
	return u.restart(target)
}

// writeMarker атомарно (через временный файл) записывает маркер обновления.
func writeMarker(path string, m pendingUpdate) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
