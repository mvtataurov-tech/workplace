// Тестовый бинарник для интеграционного теста автообновления
// (tests/integration/updater_test.go). Повторяет порядок старта
// cmd/workplace-web: CheckStartup до чтения конфигурации, ConfirmStartup
// после успешной инициализации.
//
// Режим и версия задаются при сборке:
//
//	-ldflags "-X main.mode=ok|panic|config -X ...internal/version.Version=v1.0.0"
//
// ok     — успешная инициализация;
// panic  — падение после CheckStartup (симуляция сбоя новой версии);
// config — ошибка чтения конфигурации (файл app.conf в рабочей директории).
package main

import (
	"fmt"
	"os"

	"github.com/mvtataurov-tech/workplace/internal/updater"
	"github.com/mvtataurov-tech/workplace/internal/version"
)

var mode = "ok"

func main() {
	u := updater.New(updater.Options{})
	st, err := u.CheckStartup()
	if err != nil {
		fmt.Fprintln(os.Stderr, "startup check:", err)
		os.Exit(1)
	}
	if st != nil && st.RolledBack {
		fmt.Println("ROLLED_BACK", st.OldVersion)
		if err := u.Restart(); err != nil {
			fmt.Fprintln(os.Stderr, "restart:", err)
			os.Exit(1)
		}
		return
	}

	switch mode {
	case "panic":
		panic("симуляция сбоя новой версии")
	case "config":
		if _, err := os.ReadFile("app.conf"); err != nil {
			fmt.Fprintln(os.Stderr, "config:", err)
			os.Exit(1)
		}
	}

	if err := u.ConfirmStartup(); err != nil {
		fmt.Fprintln(os.Stderr, "confirm:", err)
		os.Exit(1)
	}
	fmt.Println("STARTED", version.Version)
}
