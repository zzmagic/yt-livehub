package protocol

import (
	"io"
	"log/slog"
	"strings"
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

// NewLogger 创建自动过滤敏感字段的结构化 slog.Logger。
func NewLogger(w io.Writer, level slog.Level) *slog.Logger {
	opts := &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			key := strings.ToLower(a.Key)
			if isSensitiveKey(key) {
				if a.Value.Kind() == slog.KindString {
					v := a.Value.String()
					if v == "" {
						return a
					}
					if strings.Contains(key, "stream_key") || strings.Contains(key, "streamkey") {
						return slog.String(a.Key, MaskStreamKey(v))
					}
				}
				return slog.String(a.Key, "***REDACTED***")
			}
			return a
		},
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

func isSensitiveKey(lowerKey string) bool {
	sensitiveTokens := []string{
		"password",
		"passwd",
		"secret",
		"token",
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
