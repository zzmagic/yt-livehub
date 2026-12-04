package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

const (
	ttyReset = "\x1b[0m"
	ttyBold  = "\x1b[1m"
	ttyDim   = "\x1b[90m"
	ttyCyan  = "\x1b[36m"
)

func isInteractiveTTY(f *os.File) bool {
	if f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

func useBannerColor() bool {
	return os.Getenv("NO_COLOR") == "" && isInteractiveTTY(os.Stdout)
}

// printStartupBanner 在服务监听成功后输出清晰的多行启动信息，避免单行冗余字段。
func printStartupBanner(accessURL, version string, hotkeyEnabled bool) {
	color := useBannerColor()
	var b strings.Builder
	b.WriteByte('\n')
	if color {
		fmt.Fprintf(&b, "  %syt-livehub%s %s%s%s\n", ttyBold, ttyReset, ttyDim, version, ttyReset)
		fmt.Fprintf(&b, "  %s访问地址%s  %s%s%s\n", ttyDim, ttyReset, ttyCyan, accessURL, ttyReset)
		if hotkeyEnabled {
			fmt.Fprintf(&b, "  %s快捷键%s    按 %so%s 在默认浏览器打开，按 %sCtrl+C%s 退出\n", ttyDim, ttyReset, ttyBold, ttyReset, ttyBold, ttyReset)
		}
	} else {
		fmt.Fprintf(&b, "  yt-livehub %s\n", version)
		fmt.Fprintf(&b, "  访问地址  %s\n", accessURL)
		if hotkeyEnabled {
			fmt.Fprintf(&b, "  快捷键    按 o 在默认浏览器打开，按 Ctrl+C 退出\n")
		}
	}
	b.WriteByte('\n')
	_, _ = os.Stdout.WriteString(b.String())
}

// startOpenShortcut 在交互式终端中监听单键 `o` / `O`，按下后直接用系统默认浏览器打开工作台。
func startOpenShortcut(ctx context.Context, accessURL string, logger *slog.Logger) (restore func(), enabled bool) {
	noop := func() {}
	if !isInteractiveTTY(os.Stdin) || !isInteractiveTTY(os.Stdout) {
		return noop, false
	}
	restoreFn, err := enableSingleKeyMode()
	if err != nil {
		return noop, false
	}

	go func() {
		buf := make([]byte, 1)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil || ctx.Err() != nil {
				return
			}
			if n == 1 && (buf[0] == 'o' || buf[0] == 'O') {
				if openErr := openBrowser(accessURL); openErr != nil {
					logger.Warn("打开默认浏览器失败", "url", accessURL, "error", openErr)
				} else {
					logger.Info("已在默认浏览器打开", "url", accessURL)
				}
			}
		}
	}()

	return restoreFn, true
}

func openBrowser(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	return cmd.Start()
}
