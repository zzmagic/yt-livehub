//go:build windows

package main

import (
	"os"
	"sync"
	"syscall"
	"unsafe"
)

const (
	winEnableProcessedInput = 0x0001
	winEnableLineInput      = 0x0002
	winEnableEchoInput      = 0x0004
)

var (
	kernel32DLL        = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode = kernel32DLL.NewProc("GetConsoleMode")
	procSetConsoleMode = kernel32DLL.NewProc("SetConsoleMode")
)

// enableSingleKeyMode 在 Windows 控制台禁用行缓冲与回显，保留 Ctrl+C 中断处理。
func enableSingleKeyMode() (func(), error) {
	handle := syscall.Handle(os.Stdin.Fd())
	var origMode uint32
	r1, _, err := procGetConsoleMode.Call(uintptr(handle), uintptr(unsafe.Pointer(&origMode)))
	if r1 == 0 {
		return func() {}, err
	}

	newMode := (origMode &^ (winEnableLineInput | winEnableEchoInput)) | winEnableProcessedInput
	r1, _, err = procSetConsoleMode.Call(uintptr(handle), uintptr(newMode))
	if r1 == 0 {
		return func() {}, err
	}

	var once sync.Once
	restore := func() {
		once.Do(func() {
			_, _, _ = procSetConsoleMode.Call(uintptr(handle), uintptr(origMode))
		})
	}
	return restore, nil
}
