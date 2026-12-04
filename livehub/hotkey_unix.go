//go:build !windows

package main

import (
	"os"
	"os/exec"
	"strings"
	"sync"
)

// enableSingleKeyMode 在 Unix 终端启用 cbreak -echo 模式：
// 无需回车即可读取单个按键，同时保留 Ctrl+C 信号与日志正常换行（ONLCR）。
func enableSingleKeyMode() (func(), error) {
	saveCmd := exec.Command("stty", "-g")
	saveCmd.Stdin = os.Stdin
	savedBytes, err := saveCmd.Output()
	if err != nil {
		return func() {}, err
	}
	saved := strings.TrimSpace(string(savedBytes))

	setCmd := exec.Command("stty", "cbreak", "-echo")
	setCmd.Stdin = os.Stdin
	if err := setCmd.Run(); err != nil {
		return func() {}, err
	}

	var once sync.Once
	restore := func() {
		once.Do(func() {
			if saved == "" {
				return
			}
			cmd := exec.Command("stty", saved)
			cmd.Stdin = os.Stdin
			_ = cmd.Run()
		})
	}
	return restore, nil
}
