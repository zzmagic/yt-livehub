package supervisor

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"yt-livehub/protocol"
	"yt-livehub/protocol/douyin"
	"yt-livehub/stream-agent/ffmpeg"
)

type mockDouyinParser struct {
	mu   sync.Mutex
	info douyin.LiveInfo
	err  error
}

func (m *mockDouyinParser) set(info douyin.LiveInfo, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.info = info
	m.err = err
}

func (m *mockDouyinParser) Parse(_ context.Context, _, _, _ string) (douyin.LiveInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info, m.err
}

func TestDouyinLiveRecordThenFallbackAndAutoSwitchBack(t *testing.T) {
	recDir := t.TempDir()
	// mock ffmpeg：当参数包含 tee（直播模式）时，向切片目录写一个假 flv 文件并运行 250ms 后退出（模拟主播下播）；
	// 当参数包含 -stream_loop（垫播模式）时，持续输出 progress 直到被切回杀掉。
	mockFF := writeMockScript(t, `
for arg in "$@"; do
  case "$arg" in
    *"seg_%03d.flv"*)
      segdir=$(dirname "$(echo "$arg" | sed 's/.*]//')")
      mkdir -p "$segdir"
      echo "recorded-flv-bytes" > "$segdir/seg_000.flv"
      echo "out_time_us=1000000"
      echo "total_size=4096"
      echo "bitrate=3000kbits/s"
      echo "progress=continue"
      sleep 0.25
      exit 0
      ;;
  esac
done
i=1
while true; do
  echo "out_time_us=$((i * 1000000))"
  echo "total_size=$((i * 2048))"
  echo "bitrate=2000kbits/s"
  echo "progress=continue"
  i=$((i + 1))
  sleep 0.08
done
`)

	mp := &mockDouyinParser{}
	mp.set(douyin.LiveInfo{
		RoomID:     "88888",
		AnchorName: "测试主播",
		RoomTitle:  "开播中",
		IsLive:     true,
		StreamURL:  "https://pull.example.com/live.flv",
		Quality:    "ORIGIN",
	}, nil)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sup := NewTaskSupervisor("dy-task-1", Options{
		FFmpegPath:          mockFF,
		DouyinParser:        mp,
		StableThreshold:     100 * time.Millisecond,
		StallTimeout:        5 * time.Second,
		DouyinCheckInterval: 150 * time.Millisecond,
		RecordPruneInterval: 100 * time.Millisecond,
		MinRecordSegmentAge: time.Second,
		WatchdogInterval:    50 * time.Millisecond,
		StopGracePeriod:     300 * time.Millisecond,
	}, logger)
	defer sup.Stop()

	spec := protocol.TaskSpec{
		TaskID:                 "dy-task-1",
		SourceType:             protocol.SourceTypeDouyin,
		SourcePath:             "https://live.douyin.com/88888",
		RTMPURL:                protocol.DefaultYouTubeRTMPURL,
		StreamKey:              "abcd-1234-5678-wxyz",
		CopyCodec:              true,
		DouyinQuality:          "ORIGIN",
		DouyinRecordEnabled:    true,
		DouyinOfflineAction:    protocol.OfflineActionReplay,
		DouyinAutoSwitchBack:   true,
		DouyinCheckIntervalSec: 0,
		RecordOutputDir:        recDir,
	}

	if _, err := sup.Start(spec); err != nil {
		t.Fatalf("Start douyin task: %v", err)
	}

	// 等进入实时推流后，模拟主播下播。
	waitUntil(t, 2*time.Second, func() bool {
		st := sup.Status()
		return st.State == protocol.TaskStateStreaming && st.Mode == "live"
	}, "douyin live streaming")

	mp.set(douyin.LiveInfo{RoomID: "88888", AnchorName: "测试主播", IsLive: false}, nil)

	// 主播下播后：应保存最新录播文件并自动切入 fallback_replay 垫播态！
	waitUntil(t, 3*time.Second, func() bool {
		st := sup.Status()
		return st.State == protocol.TaskStateFallback && st.Mode == "fallback_replay" && st.LatestRecordPath != ""
	}, "switched to fallback replay after offline")

	expectedReplay := ffmpeg.ReplayFilename(recDir, "dy-task-1")
	if _, err := os.Stat(expectedReplay); err != nil {
		t.Fatalf("expected replay file %s to exist: %v", expectedReplay, err)
	}

	// 模拟主播重新开播 -> 垫播应自动中断并无缝切回抖音实时转播！
	mp.set(douyin.LiveInfo{
		RoomID:     "88888",
		AnchorName: "测试主播",
		RoomTitle:  "重新开播",
		IsLive:     true,
		StreamURL:  "https://pull.example.com/live-new.flv",
		Quality:    "ORIGIN",
	}, nil)

	waitUntil(t, 3*time.Second, func() bool {
		st := sup.Status()
		return st.State == protocol.TaskStateStreaming && st.Mode == "live" && st.RoomTitle == "重新开播"
	}, "auto switch back to douyin live")
}

func TestDouyinOfflineActionStop(t *testing.T) {
	mp := &mockDouyinParser{}
	mp.set(douyin.LiveInfo{RoomID: "77777", IsLive: false}, nil)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sup := NewTaskSupervisor("dy-stop", Options{
		FFmpegPath:   "/bin/true",
		DouyinParser: mp,
	}, logger)
	defer sup.Stop()

	_, err := sup.Start(protocol.TaskSpec{
		TaskID:              "dy-stop",
		SourceType:          protocol.SourceTypeDouyin,
		SourcePath:          "https://live.douyin.com/77777",
		RTMPURL:             protocol.DefaultYouTubeRTMPURL,
		StreamKey:           "abcd-1234-5678-wxyz",
		DouyinOfflineAction: protocol.OfflineActionStop,
		RecordOutputDir:     filepath.Join(t.TempDir(), "videos"),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		st := sup.Status()
		return st.State == protocol.TaskStateIdle && st.Mode == "offline_stopped"
	}, "idle offline_stopped state")
}
