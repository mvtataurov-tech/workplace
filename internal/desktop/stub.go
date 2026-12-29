// stub.go — цвета фона страницы-заглушки (cmd/workplace-desktop/frontend/dist).
//
// Заглушка живёт отдельным документом до переадресации на локальный сервер, а
// цвет интерфейса задан в internal/web/static/style.css (--bg). Значения
// продублированы в двух местах, поэтому здесь они объявлены одним источником
// истины: main.go берёт из них BackgroundColour окна, а stub_test.go сверяет
// их с CSS. Без этого смена темы даёт вспышку при старте молча.
package desktop

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	// StubBackgroundLight — фон заглушки в светлой теме (--bg из :root).
	StubBackgroundLight = "#f6f7f9"
	// StubBackgroundDark — фон заглушки в тёмной теме.
	StubBackgroundDark = "#1f2124"
)

// ParseHexColor разбирает "#rrggbb" в компоненты для options.RGBA.
func ParseHexColor(s string) (r, g, b uint8, err error) {
	hex := strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(hex) != 6 {
		return 0, 0, 0, fmt.Errorf("desktop: цвет %q — ожидается #rrggbb", s)
	}
	v, err := strconv.ParseUint(hex, 16, 32)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("desktop: цвет %q: %w", s, err)
	}
	return uint8(v >> 16), uint8(v >> 8), uint8(v), nil
}
