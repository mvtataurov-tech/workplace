//go:build !windows

// Отправка сигнала самому себе для приёмочного теста graceful shutdown
// (TestMain_GracefulShutdown_CancelsBackgroundTasks): на Unix — kill(2)
// через os.Process.Signal.
package main

import (
	"os"
	"syscall"
)

// selfSignalSupported — реализована ли sendSelfSignal на этой ОС.
const selfSignalSupported = true

// sendSelfSignal отправляет сигнал процессу теста (os.Getpid).
func sendSelfSignal(sig syscall.Signal) error {
	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		return err
	}
	return p.Signal(sig)
}
