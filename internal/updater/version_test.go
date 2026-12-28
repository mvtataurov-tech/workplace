package updater

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v1.2.3", "1.2.3", 0},
		{"1.2.3", "v1.2.3", 0},
		{"1.2.4", "1.2.3", 1},
		{"1.2.3", "1.2.4", -1},
		{"v1.2.3", "v1.10.0", -1}, // числовое сравнение, не лексикографическое
		{"2.0.0", "v1.9.9", 1},
		{"1.2", "1.2.0", 0},
		{"1.2.3-rc.1", "1.2.3", -1}, // prerelease младше релиза
		{"1.2.3", "1.2.3-rc.1", 1},
		{"1.2.3-rc.2", "1.2.3-rc.10", -1}, // числовые идентификаторы
		{"1.2.3-rc.10", "1.2.3-rc.2", 1},
		{"1.2.3-alpha", "1.2.3-beta", -1},
		{"1.2.3-1", "1.2.3-alpha", -1},          // числовой идентификатор младше буквенного
		{"1.2.3-alpha.1", "1.2.3-alpha", 1},     // больше идентификаторов — новее
		{"1.2.3-rc.1+build.5", "1.2.3-rc.1", 0}, // build-метаданные игнорируются
		{"dev", "0.0.1", -1},                    // нерелизная версия старее любой
		{"0.0.1", "dev", 1},
		{"dev", "dev", 0},
		{"", "1.0.0", -1},
		{"1.0.0", "", 1},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, compareVersions(c.a, c.b), "compareVersions(%q, %q)", c.a, c.b)
	}
}

func TestParseVersionInvalid(t *testing.T) {
	for _, s := range []string{"dev", "", "1.x.3", "1..2", "-1.0.0", "1.2.3.4", "v"} {
		assert.False(t, parseVersion(s).ok, "parseVersion(%q)", s)
	}
}
