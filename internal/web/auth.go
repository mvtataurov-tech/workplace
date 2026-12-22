// Аутентификация веб-сервера: API key (заголовок X-API-Key или
// Authorization: Bearer) либо HTTP Basic Auth. Сравнение секретов —
// constant-time (sha256 + subtle.ConstantTimeCompare). Здесь же —
// MaskSecret для маскировки секретов в логах и ответах API.
package web

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// check возвращает true, если запрос аутентифицирован согласно конфигурации.
// При Enabled == false пропускает всё.
func (c WebAuthConfig) check(r *http.Request) bool {
	if !c.Enabled {
		return true
	}
	switch c.Type {
	case AuthBasic:
		user, pass, ok := r.BasicAuth()
		return ok && ctEqual(user, c.Username) && ctEqual(pass, c.Password)
	default: // api_key (и неизвестный тип — трактуем как api_key)
		if k := r.Header.Get("X-API-Key"); k != "" {
			return ctEqual(k, c.APIKey)
		}
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			return ctEqual(strings.TrimSpace(strings.TrimPrefix(h, "Bearer ")), c.APIKey)
		}
	}
	return false
}

// configured сообщает, заданы ли учётные данные. Если аутентификация
// включена, но секрет пуст — middleware пропускает запросы (иначе сервер
// с незаполненным конфигом стал бы неоткрываемым); main логирует предупреждение.
func (c WebAuthConfig) configured() bool {
	switch c.Type {
	case AuthBasic:
		return c.Username != "" || c.Password != ""
	default:
		return c.APIKey != ""
	}
}

// realm — значение заголовка WWW-Authenticate для 401.
func (c WebAuthConfig) realm() string {
	if c.Type == AuthBasic {
		return `Basic realm="workplace"`
	}
	return `Bearer realm="workplace"`
}

// ctEqual — constant-time сравнение строк (длина не раскрывается: сначала
// sha256 обоих значений).
func ctEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// MaskSecret маскирует секрет для логов и ответов API: видны только
// последние 4 символа (длина хвоста не превышает 8, чтобы сам размер
// сектора почти не выдавался).
func MaskSecret(s string) string {
	r := []rune(s)
	switch {
	case len(r) == 0:
		return ""
	case len(r) <= 4:
		return "****"
	default:
		stars := len(r) - 4
		if stars > 8 {
			stars = 8
		}
		return strings.Repeat("*", stars) + string(r[len(r)-4:])
	}
}
