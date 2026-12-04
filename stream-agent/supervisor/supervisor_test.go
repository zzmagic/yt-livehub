package supervisor

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"yt-livehub/protocol"
)

func writeMockScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mock-ffmpeg.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write mock script: %v", err)
	}
	return p
}

func writeDummySource(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "video.mp4")
	if err := os.WriteFile(p, []byte("dummy"), 0o600); err != nil {
		t.Fatalf("write dummy source: %v", err)
	}
	return p
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", desc)
}

func TestSupervisorStartStreamAndManualStopNoReconnect(t *testing.T) {
	mockFF := writeMockScript(t, `
i=1
while true; do
  echo "fps=30.0"
  echo "bitrate=2500.5kbits/s"
  echo "speed=1.00x"
  echo "out_time_us=$((i * 1000000))"
  echo "total_size=$((i * 10000))"
  echo "progress=continue"
  i=$((i + 1))
  sleep 0.1
done
`)
	src := writeDummySource(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sup := NewTaskSupervisor("t1", Options{
		FFmpegPath:       mockFF,
		StableThreshold:  200 * time.Millisecond,
		StallTimeout:     3 * time.Second,
		WatchdogInterval: 50 * time.Millisecond,
		StopGracePeriod:  500 * time.Millisecond,
	}, logger)

	spec := protocol.TaskSpec{
		TaskID:      "t1",
		SourceType:  protocol.SourceTypeLocalFile,
		SourcePath:  src,
		RTMPURL:     protocol.DefaultYouTubeRTMPURL,
		StreamKey:   "abcd-1234-5678-wxyz",
		LoopEnabled: true,
		CopyCodec:   true,
	}

	if _, err := sup.Start(spec); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		st := sup.Status()
		return st.State == protocol.TaskStateStreaming && st.BitrateKbps > 2000 && st.PID > 0
	}, "streaming state with bitrate")

	pid := sup.Status().PID
	st := sup.Stop()
	if st.State != protocol.TaskStateIdle {
		t.Fatalf("expected idle after Stop, got %s", st.State)
	}
	if st.ReconnectCount != 0 {
		t.Fatalf("manual stop must not trigger reconnect, got %d", st.ReconnectCount)
	}

	// 确认子进程已彻底退出无残留。
	time.Sleep(150 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("expected child process %d to be gone after Stop", pid)
	}
}

func TestSupervisorMissingSourceFailsImmediately(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sup := NewTaskSupervisor("t-missing", Options{FFmpegPath: "/bin/true"}, logger)

	st, err := sup.Start(protocol.TaskSpec{
		TaskID:     "t-missing",
		SourceType: protocol.SourceTypeLocalFile,
		SourcePath: "/nonexistent/path/video.mp4",
		RTMPURL:    protocol.DefaultYouTubeRTMPURL,
		StreamKey:  "abcd-1234-5678-wxyz",
	})
	if err == nil {
		t.Fatal("expected error for missing source file")
	}
	if st.State != protocol.TaskStateError {
		t.Fatalf("expected error state, got %s", st.State)
	}
}

func TestSupervisorReconnectsOnCrashAndRecovers(t *testing.T) {
	counterFile := filepath.Join(t.TempDir(), "count")
	mockFF := writeMockScript(t, fmt.Sprintf(`
n=0
if [ -f %q ]; then n=$(cat %q); fi
n=$((n + 1))
echo "$n" > %q
if [ "$n" -eq 1 ]; then
  echo "Connection reset by peer" >&2
  exit 1
fi
i=1
while true; do
  echo "out_time_us=$((i * 1000000))"
  echo "total_size=$((i * 5000))"
  echo "bitrate=1800kbits/s"
  echo "progress=continue"
  i=$((i + 1))
  sleep 0.1
done
`, counterFile, counterFile, counterFile))

	src := writeDummySource(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sup := NewTaskSupervisor("t-recon", Options{
		FFmpegPath:       mockFF,
		StableThreshold:  150 * time.Millisecond,
		StallTimeout:     3 * time.Second,
		FastFailWindow:   2 * time.Second,
		MaxFastFails:     5,
		BaseBackoff:      80 * time.Millisecond,
		MaxBackoff:       300 * time.Millisecond,
		WatchdogInterval: 50 * time.Millisecond,
		StopGracePeriod:  500 * time.Millisecond,
	}, logger)
	defer sup.Stop()

	_, err := sup.Start(protocol.TaskSpec{
		TaskID:     "t-recon",
		SourceType: protocol.SourceTypeLocalFile,
		SourcePath: src,
		RTMPURL:    protocol.DefaultYouTubeRTMPURL,
		StreamKey:  "abcd-1234-5678-wxyz",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	waitUntil(t, 4*time.Second, func() bool {
		st := sup.Status()
		return st.State == protocol.TaskStateStreaming && st.ReconnectCount >= 1
	}, "recovered to streaming after reconnect")
}

func TestSupervisorWatchdogKillsStalledStream(t *testing.T) {
	// 首次运行输出一次进度后僵死不退出，模拟网络半断；看门狗应强杀并触发重连。
	mockFF := writeMockScript(t, `
echo "out_time_us=1000000"
echo "total_size=1024"
echo "progress=continue"
sleep 30
`)
	src := writeDummySource(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sup := NewTaskSupervisor("t-stall", Options{
		FFmpegPath:       mockFF,
		StableThreshold:  100 * time.Millisecond,
		StallTimeout:     350 * time.Millisecond,
		BaseBackoff:      150 * time.Millisecond,
		MaxBackoff:       300 * time.Millisecond,
		WatchdogInterval: 50 * time.Millisecond,
		StopGracePeriod:  300 * time.Millisecond,
	}, logger)
	defer sup.Stop()

	_, err := sup.Start(protocol.TaskSpec{
		TaskID:     "t-stall",
		SourceType: protocol.SourceTypeLocalFile,
		SourcePath: src,
		RTMPURL:    protocol.DefaultYouTubeRTMPURL,
		StreamKey:  "abcd-1234-5678-wxyz",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		st := sup.Status()
		return st.ReconnectCount >= 1 && strings.Contains(st.LastError, "stream stalled")
	}, "watchdog triggered reconnect with stalled error")
}

func TestSupervisorFastFailCircuitBreaker(t *testing.T) {
	// 模拟 Stream Key 错误被远端秒拒，连续快速失败达到阈值后进入 error 停止空转。
	mockFF := writeMockScript(t, `
echo "RTMP_Connect0: rejected key abcd-1234-5678-wxyz" >&2
exit 1
`)
	src := writeDummySource(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sup := NewTaskSupervisor("t-fastfail", Options{
		FFmpegPath:       mockFF,
		FastFailWindow:   3 * time.Second,
		MaxFastFails:     3,
		BaseBackoff:      40 * time.Millisecond,
		MaxBackoff:       80 * time.Millisecond,
		WatchdogInterval: 30 * time.Millisecond,
	}, logger)
	defer sup.Stop()

	_, err := sup.Start(protocol.TaskSpec{
		TaskID:     "t-fastfail",
		SourceType: protocol.SourceTypeLocalFile,
		SourcePath: src,
		RTMPURL:    protocol.DefaultYouTubeRTMPURL,
		StreamKey:  "abcd-1234-5678-wxyz",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		return sup.Status().State == protocol.TaskStateError
	}, "circuit breaker error state")

	st := sup.Status()
	if strings.Contains(st.LastError, "abcd-1234-5678-wxyz") || strings.Contains(st.RecentLogs, "abcd-1234-5678-wxyz") {
		t.Fatalf("secret leaked in error/logs: err=%q logs=%q", st.LastError, st.RecentLogs)
	}
	if !strings.Contains(st.LastError, "consecutive fast failures") {
		t.Fatalf("unexpected last error: %q", st.LastError)
	}
}

func TestSupervisorMaxDurationStopsCleanly(t *testing.T) {
	// 持续推流任务设置 1 秒最大时长，到期后应自动停播并进入 max_duration_stopped，绝不重连。
	mockFF := writeMockScript(t, `
i=0
while true; do
  echo "out_time_us=$((i * 100000))"
  echo "total_size=$((i * 1024))"
  echo "bitrate=1800kbits/s"
  echo "progress=continue"
  i=$((i + 1))
  sleep 0.1
done
`)
	src := writeDummySource(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sup := NewTaskSupervisor("t-maxdur", Options{
		FFmpegPath:       mockFF,
		StableThreshold:  100 * time.Millisecond,
		StallTimeout:     5 * time.Second,
		WatchdogInterval: 50 * time.Millisecond,
		StopGracePeriod:  500 * time.Millisecond,
	}, logger)
	defer sup.Stop()

	_, err := sup.Start(protocol.TaskSpec{
		TaskID:         "t-maxdur",
		SourceType:     protocol.SourceTypeLocalFile,
		SourcePath:     src,
		RTMPURL:        protocol.DefaultYouTubeRTMPURL,
		StreamKey:      "abcd-1234-5678-wxyz",
		LoopEnabled:    true,
		MaxDurationSec: 1,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		st := sup.Status()
		return st.State == protocol.TaskStateIdle && st.Mode == "max_duration_stopped"
	}, "task stopped automatically on max duration")

	st := sup.Status()
	if st.ReconnectCount != 0 {
		t.Fatalf("expected 0 reconnects on max duration stop, got %d", st.ReconnectCount)
	}
	if !strings.Contains(st.LastError, "最大播放时长") {
		t.Fatalf("unexpected last_error: %q", st.LastError)
	}
}
