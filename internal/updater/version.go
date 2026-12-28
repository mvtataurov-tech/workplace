package updater

import (
	"strconv"
	"strings"
)

// semver — разобранная версия: major.minor.patch и идентификаторы prerelease.
// ok=false — строка не распознана (например "dev").
type semver struct {
	nums [3]int
	pre  []string
	ok   bool
}

// parseVersion разбирает semver-строку: необязательный префикс v, 1–3
// числовых компонента, prerelease после "-", build-метаданные после "+"
// игнорируются. Пустые и нечисловые компоненты делают строку нераспознанной.
func parseVersion(s string) semver {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	core, pre := s, ""
	if i := strings.IndexByte(s, '-'); i >= 0 {
		core, pre = s[:i], s[i+1:]
	}
	parts := strings.Split(core, ".")
	if len(parts) > 3 {
		return semver{}
	}
	var v semver
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return semver{}
		}
		v.nums[i] = n
	}
	if pre != "" {
		v.pre = strings.Split(pre, ".")
	}
	v.ok = true
	return v
}

// compareVersions сравнивает версии: -1 (a<b), 0 (a==b), 1 (a>b).
// Нераспознанная строка считается старее любой распознанной — dev-сборка
// всегда получает предложение обновиться; две нераспознанные равны.
func compareVersions(a, b string) int {
	va, vb := parseVersion(a), parseVersion(b)
	switch {
	case !va.ok && !vb.ok:
		return 0
	case !va.ok:
		return -1
	case !vb.ok:
		return 1
	}
	for i := range va.nums {
		if va.nums[i] != vb.nums[i] {
			if va.nums[i] < vb.nums[i] {
				return -1
			}
			return 1
		}
	}
	// Версия без prerelease новее той же версии с prerelease.
	if len(va.pre) == 0 || len(vb.pre) == 0 {
		switch {
		case len(va.pre) == len(vb.pre):
			return 0
		case len(va.pre) == 0:
			return 1
		default:
			return -1
		}
	}
	// Идентификаторы prerelease: числовые сравниваются как числа и всегда
	// младше буквенных; буквенные — лексикографически.
	for i := 0; i < len(va.pre) && i < len(vb.pre); i++ {
		na, errA := strconv.Atoi(va.pre[i])
		nb, errB := strconv.Atoi(vb.pre[i])
		switch {
		case errA == nil && errB == nil:
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
		case errA == nil:
			return -1
		case errB == nil:
			return 1
		default:
			if c := strings.Compare(va.pre[i], vb.pre[i]); c != 0 {
				return c
			}
		}
	}
	switch {
	case len(va.pre) < len(vb.pre):
		return -1
	case len(va.pre) > len(vb.pre):
		return 1
	default:
		return 0
	}
}
