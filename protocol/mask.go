package protocol

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
)

// MaskStreamKey 将推流码脱敏为前 4 位 + **** + 后 4 位。
func MaskStreamKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	runes := []rune(key)
	if len(runes) <= 4 {
		return "****"
	}
	if len(runes) <= 8 {
		return string(runes[:2]) + "****" + string(runes[len(runes)-2:])
	}
	return string(runes[:4]) + "****" + string(runes[len(runes)-4:])
}

// MaskRTMPTarget 将完整推流目标地址中的 Stream Key 脱敏，便于安全记录日志。
func MaskRTMPTarget(rtmpURL, streamKey string) string {
	base := strings.TrimRight(strings.TrimSpace(rtmpURL), "/")
	if streamKey == "" {
		return base
	}
	return base + "/" + MaskStreamKey(streamKey)
}

// MaskTextSecrets 替换文本中可能泄露的已知敏感字符串。
func MaskTextSecrets(text string, secrets ...string) string {
	res := text
	for _, s := range secrets {
		if len(s) >= 4 {
			res = strings.ReplaceAll(res, s, MaskStreamKey(s))
		}
	}
	return res
}

// NewLogger 创建简洁美观的控制台 slog.Logger，自动过滤并脱敏敏感字段；
// 当输出目标为终端 TTY 时自动启用柔和 ANSI 配色，重定向到文件/管道时自动输出纯文本。
func NewLogger(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(&prettyHandler{
		w:     w,
		level: level,
		color: isTerminalWriter(w),
		mu:    &sync.Mutex{},
	})
}

func isTerminalWriter(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

type prettyHandler struct {
	w      io.Writer
	level  slog.Level
	color  bool
	mu     *sync.Mutex
	attrs  []slog.Attr
	groups []string
}

func (h *prettyHandler) Enabled(_ context.Context, lvl slog.Level) bool {
	return lvl >= h.level
}

func (h *prettyHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := *h
	cp.attrs = append(append([]slog.Attr{}, h.attrs...), attrs...)
	return &cp
}

func (h *prettyHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	cp := *h
	cp.groups = append(append([]string{}, h.groups...), name)
	return &cp
}

const (
	ansiReset  = "\x1b[0m"
	ansiDim    = "\x1b[90m"
	ansiCyan   = "\x1b[36m"
	ansiYellow = "\x1b[33m"
	ansiRed    = "\x1b[31;1m"
	ansiBold   = "\x1b[1m"
)

func (h *prettyHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder

	ts := r.Time.Format("15:04:05")
	if h.color {
		b.WriteString(ansiDim)
		b.WriteString(ts)
		b.WriteString(ansiReset)
	} else {
		b.WriteString(ts)
	}
	b.WriteString("  ")

	lvlLabel, lvlColor := formatLevel(r.Level)
	if h.color {
		b.WriteString(lvlColor)
		b.WriteString(lvlLabel)
		b.WriteString(ansiReset)
	} else {
		b.WriteString(lvlLabel)
	}
	b.WriteString("  ")

	if h.color && r.Level >= slog.LevelError {
		b.WriteString(ansiBold)
		b.WriteString(r.Message)
		b.WriteString(ansiReset)
	} else {
		b.WriteString(r.Message)
	}

	writeAttr := func(a slog.Attr) {
		a.Value = a.Value.Resolve()
		if a.Equal(slog.Attr{}) {
			return
		}
		key := a.Key
		if len(h.groups) > 0 {
			key = strings.Join(h.groups, ".") + "." + key
		}
		valStr := sanitizeAndFormatAttr(key, a.Value)
		if valStr == "" {
			return
		}
		b.WriteString("  ")
		if h.color {
			b.WriteString(ansiDim)
			b.WriteString(key)
			b.WriteByte('=')
			b.WriteString(ansiReset)
		} else {
			b.WriteString(key)
			b.WriteByte('=')
		}
		b.WriteString(valStr)
	}

	for _, a := range h.attrs {
		writeAttr(a)
	}
	r.Attrs(func(a slog.Attr) bool {
		writeAttr(a)
		return true
	})

	b.WriteByte('\n')

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.w, b.String())
	return err
}

func formatLevel(lvl slog.Level) (label, color string) {
	switch {
	case lvl >= slog.LevelError:
		return "ERR ", ansiRed
	case lvl >= slog.LevelWarn:
		return "WARN", ansiYellow
	case lvl >= slog.LevelInfo:
		return "INFO", ansiCyan
	default:
		return "DBG ", ansiDim
	}
}

func sanitizeAndFormatAttr(key string, v slog.Value) string {
	lower := strings.ToLower(key)
	if isSensitiveKey(lower) {
		if v.Kind() == slog.KindString {
			s := v.String()
			if s == "" {
				return ""
			}
			if strings.Contains(lower, "stream_key") || strings.Contains(lower, "streamkey") {
				return MaskStreamKey(s)
			}
		}
		return "***REDACTED***"
	}

	var s string
	switch v.Kind() {
	case slog.KindString:
		s = v.String()
	default:
		s = fmt.Sprint(v.Any())
	}
	if s == "" {
		return ""
	}
	if strings.ContainsAny(s, " \t\n\r\"") {
		return strconv.Quote(s)
	}
	return s
}

func isSensitiveKey(lowerKey string) bool {
	sensitiveTokens := []string{
		"password",
		"passwd",
		"secret",
		"token",
		"cookie",
		"private_key",
		"privatekey",
		"stream_key",
		"streamkey",
		"authorization",
	}
	for _, tok := range sensitiveTokens {
		if strings.Contains(lowerKey, tok) {
			return true
		}
	}
	return false
}
