package ffmpeg

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yt-livehub/protocol"
)

func TestPruneAndFinalizeRecording(t *testing.T) {
	base := t.TempDir()
	segDir := filepath.Join(base, ".rec_t1")
	_ = os.MkdirAll(segDir, 0o755)

	// 写入 3 个不同时间的切片，Prune 应保留最新的 2 个并删除最旧的 seg_000。
	t0 := time.Now().Add(-2 * time.Hour)
	t1 := time.Now().Add(-1 * time.Hour)
	t2 := time.Now().Add(-2 * time.Minute) // 仅录了 2 分钟（< 10 分钟阈值）

	writeSeg := func(name, content string, mt time.Time) string {
		p := filepath.Join(segDir, name)
		_ = os.WriteFile(p, []byte(content), 0o644)
		_ = os.Chtimes(p, mt, mt)
		return p
	}
	writeSeg("seg_000.flv", "oldest-hour", t0)
	writeSeg("seg_001.flv", "full-latest-hour", t1)
	writeSeg("seg_002.flv", "short-2min-tail", t2)

	removed := PruneOldSegments(segDir, 2)
	if removed != 1 {
		t.Fatalf("expected 1 pruned segment, got %d", removed)
	}
	if _, err := os.Stat(filepath.Join(segDir, "seg_000.flv")); !os.IsNotExist(err) {
		t.Fatal("expected seg_000.flv to be pruned")
	}

	// 因为 seg_002 与 seg_001 仅相差不到 10 分钟？这里 t2 - t1 = 58 分钟（>= 10 分钟），所以会选 seg_002；
	// 改把 seg_002 设为 t1 + 2 分钟模拟“刚过整点 2 分钟下播”的场景 -> 应选完整 1 小时的 seg_001！
	_ = os.Chtimes(filepath.Join(segDir, "seg_002.flv"), t1.Add(2*time.Minute), t1.Add(2*time.Minute))

	finalPath := filepath.Join(base, "douyin_replay_t1.flv")
	saved, err := FinalizeRecording(segDir, finalPath, 10*time.Minute)
	if err != nil || saved != finalPath {
		t.Fatalf("FinalizeRecording failed: saved=%q err=%v", saved, err)
	}
	data, err := os.ReadFile(finalPath)
	if err != nil || string(data) != "full-latest-hour" {
		t.Fatalf("expected full-latest-hour to be kept, got %q err=%v", string(data), err)
	}
	if _, err := os.Stat(segDir); !os.IsNotExist(err) {
		t.Fatal("expected temp segment dir to be cleaned up")
	}
}

func TestRealFFmpegTeeSmoke(t *testing.T) {
	ffBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found on host")
	}
	dir := t.TempDir()
	sample := filepath.Join(dir, "in.flv")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	gen := exec.CommandContext(ctx, ffBin,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=blue:s=320x240:d=2",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo:d=2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
		"-f", "flv", sample,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("gen flv failed: %v %s", err, string(out))
	}

	segDir := filepath.Join(dir, "segs")
	_ = os.MkdirAll(segDir, 0o755)
	args, err := BuildDouyinLiveArgs(protocol.TaskSpec{
		TaskID:              "tee-test",
		SourceType:          protocol.SourceTypeDouyin,
		SourcePath:          "https://live.douyin.com/123456",
		RTMPURL:             "rtmp://127.0.0.1/live",
		StreamKey:           "smoke",
		CopyCodec:           true,
		DouyinRecordEnabled: true,
	}, sample, filepath.Join(segDir, "seg_%03d.flv"), 1)
	if err != nil {
		t.Fatalf("BuildDouyinLiveArgs failed: %v", err)
	}

	// 将 tee 的第一路 RTMP 替换为本地 flv 文件，真实验证本机 ffmpeg 支持 tee + segment 双路输出！
	outStream := filepath.Join(dir, "out_rtmp.flv")
	var smokeArgs []string
	for i := 0; i < len(args); i++ {
		if args[i] == "-rw_timeout" {
			i++
			continue
		}
		if i == len(args)-1 {
			smokeArgs = append(smokeArgs, strings.Replace(args[i], "rtmp://127.0.0.1/live/smoke", outStream, 1))
			continue
		}
		smokeArgs = append(smokeArgs, args[i])
	}
	cmd := exec.CommandContext(ctx, ffBin, smokeArgs...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("real ffmpeg tee smoke failed: %v\nargs=%v\nout=%s", err, smokeArgs, string(out))
	}
	if info, err := os.Stat(outStream); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty out_rtmp.flv, err=%v", err)
	}
	segs, _ := listSegmentsSorted(segDir)
	if len(segs) == 0 {
		t.Fatalf("expected recorded flv segments in %s", segDir)
	}
}
