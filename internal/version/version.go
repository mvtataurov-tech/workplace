// Package version — версия приложения для автообновления и диагностики.
// Значение подставляется при сборке релиза:
//
//	go build -ldflags "-X github.com/mvtataurov-tech/workplace/internal/version.Version=v1.2.3"
//
// Без ldflags версия считается нерелизной ("dev"): автообновление
// предлагает любой опубликованный релиз.
package version

// Version — текущая версия бинарника (semver с префиксом v либо "dev").
var Version = "dev"
