package protocol

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestMaskStreamKey(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"abc", "****"},
		{"abcd", "****"},
		{"12345678", "12****78"},
		{"abcd-efgh-ijkl-wxyz", "abcd****wxyz"},
	}
	for _, tc := range tests {
		if got := MaskStreamKey(tc.in); got != tc.want {
			t.Errorf("MaskStreamKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMaskRTMPTarget(t *testing.T) {
	got := MaskRTMPTarget("rtmp://a.rtmp.youtube.com/live2/", "abcd-1234-5678-wxyz")
	want := "rtmp://a.rtmp.youtube.com/live2/abcd****wxyz"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestNewLoggerRedactsSensitiveAttrs(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(&buf, slog.LevelInfo)
	logger.Info("connect node",
		"host", "1.2.3.4",
		"ssh_password", "super-secret-root-pw",
		"agent_token", "tok_1234567890",
		"stream_key", "aaaa-bbbb-cccc-dddd",
	)

	out := buf.String()
	for _, leaked := range []string{"super-secret-root-pw", "tok_1234567890", "aaaa-bbbb-cccc-dddd"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("log leaked secret %q: %s", leaked, out)
		}
	}
	if !strings.Contains(out, "aaaa****dddd") {
		t.Fatalf("expected masked stream_key in log, got: %s", out)
	}
	if !strings.Contains(out, "***REDACTED***") {
		t.Fatalf("expected redacted marker in log, got: %s", out)
	}
}
