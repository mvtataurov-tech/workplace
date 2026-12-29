//go:build windows

// Портативной отправки сигнала самому себе на Windows нет
// (GenerateConsoleCtrlEvent требует ctrl-обработчика консоли и не
// доставляется process-scoped signal.Notify), поэтому приёмочный тест
// graceful shutdown на этой ОС пропускается; логика отмены всё равно
// проверяется тестами internal/web, internal/infrastructure/shell и
// internal/desktop.
package main

import (
	"errors"
	"syscall"
)

// selfSignalSupported — реализована ли sendSelfSignal на этой ОС.
const selfSignalSupported = false

var errSelfSignalUnsupported = errors.New("windows: отправка сигнала себе не реализована")

func sendSelfSignal(syscall.Signal) error { return errSelfSignalUnsupported }
