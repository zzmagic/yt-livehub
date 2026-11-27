package ffmpeg

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"yt-livehub/protocol"
)

func TestRingBufferWrapAround(t *testing.T) {
	rb := NewRingBuffer(10)
	_, _ = rb.Write([]byte("123456"))
	if got := rb.String(); got != "123456" {
		t.Fatalf("got %q, want 123456", got)
	}
	_, _ = rb.Write([]byte("7890abcd"))
	if got := rb.String(); got != "567890abcd" {
		t.Fatalf("got %q, want 567890abcd", got)
	}
	_, _ = rb.Write([]byte("line1\nfinal error\n\n"))
	if got := rb.LastMeaningfulLine(); got != "al error" {
		t.Fatalf("got %q, want al error", got)
	}
}

func TestBuildArgsBySourceType(t *testing.T) {
	t.Run("local_file_loop_copy", func(t *testing.T) {
		args, err := BuildArgs(protocol.TaskSpec{
			SourceType:     protocol.SourceTypeLocalFile,
			SourcePath:     "/videos/a.mp4",
			RTMPURL:        "rtmp://a.rtmp.youtube.com/live2/",
			StreamKey:      "my-secret-key",
			LoopEnabled:    true,
			CopyCodec:      true,
			ReadNativeRate: true,
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		for _, want := range []string{"-re", "-stream_loop", "-1", "-fflags", "+genpts", "-i", "/videos/a.mp4", "-c", "copy", "-rw_timeout", "15000000", "rtmp://a.rtmp.youtube.com/live2/my-secret-key"} {
			if !slices.Contains(args, want) {
				t.Fatalf("missing arg %q in %v", want, args)
			}
		}
		masked := strings.Join(MaskArgs(args, "my-secret-key"), " ")
		if strings.Contains(masked, "my-secret-key") {
			t.Fatalf("MaskArgs leaked stream key: %s", masked)
		}
	})

	t.Run("playlist_concat", func(t *testing.T) {
		args, err := BuildArgs(protocol.TaskSpec{
			SourceType:     protocol.SourceTypePlaylist,
			SourcePath:     "/videos/list.txt",
			RTMPURL:        "rtmp://a.rtmp.youtube.com/live2",
			StreamKey:      "k12345678",
			LoopEnabled:    true,
			CopyCodec:      true,
			ReadNativeRate: true,
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "-f concat -safe 0 -i /videos/list.txt") {
			t.Fatalf("expected concat flags in %q", joined)
		}
	})

	t.Run("remote_url_forbids_loop_and_adds_http_reconnect", func(t *testing.T) {
		args, err := BuildArgs(protocol.TaskSpec{
			SourceType:     protocol.SourceTypeRemoteURL,
			SourcePath:     "https://example.com/live.m3u8",
			RTMPURL:        "rtmp://a.rtmp.youtube.com/live2",
			StreamKey:      "k12345678",
			LoopEnabled:    true, // 远程流必须忽略 loop
			CopyCodec:      true,
			ReadNativeRate: false,
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if slices.Contains(args, "-stream_loop") {
			t.Fatalf("remote_url must not include -stream_loop: %v", args)
		}
		if slices.Contains(args, "-re") {
			t.Fatalf("remote_url with ReadNativeRate=false must not include -re: %v", args)
		}
		if !slices.Contains(args, "-reconnect") {
			t.Fatalf("http remote_url should include -reconnect: %v", args)
		}
	})
}

// TestRealFFmpegSmoke 在宿主机已安装 ffmpeg 时，对 local_file 与 playlist 参数模板及 CheckFile 做真实冒烟验证。
func TestRealFFmpegSmoke(t *testing.T) {
	ffBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found on host, skipping real ffmpeg smoke test")
	}

	dir := t.TempDir()
	sample := filepath.Join(dir, "sample.mp4")

	// 生成 1 秒 H.264 + AAC 测试视频。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	gen := exec.CommandContext(ctx, ffBin,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=black:s=320x240:d=1",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo:d=1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
		sample,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate sample mp4 failed: %v, out=%s", err, string(out))
	}

	// 验证 CheckFile 正确解析 h264 + aac 且无兼容性告警。
	checkResp := CheckFile(ctx, ffBin, sample)
	if !checkResp.Exists || !checkResp.Readable || checkResp.SizeBytes <= 0 {
		t.Fatalf("unexpected checkResp: %+v", checkResp)
	}
	if checkResp.VideoCodec != "h264" || checkResp.AudioCodec != "aac" {
		t.Fatalf("expected h264/aac, got video=%q audio=%q", checkResp.VideoCodec, checkResp.AudioCodec)
	}
	if len(checkResp.Warnings) != 0 {
		t.Fatalf("expected no warnings for h264/aac, got %v", checkResp.Warnings)
	}

	// 验证 local_file 模板（将最终 RTMP 目标替换为本地 null/flv 输出做真实参数合法性校验）。
	for _, tc := range []struct {
		name string
		spec protocol.TaskSpec
	}{
		{
			name: "local_file",
			spec: protocol.TaskSpec{
				SourceType:     protocol.SourceTypeLocalFile,
				SourcePath:     sample,
				RTMPURL:        "rtmp://127.0.0.1/live",
				StreamKey:      "smoke",
				LoopEnabled:    true,
				CopyCodec:      true,
				ReadNativeRate: true,
			},
		},
		{
			name: "playlist",
			spec: func() protocol.TaskSpec {
				listPath := filepath.Join(dir, "list.txt")
				_ = os.WriteFile(listPath, []byte("file '"+sample+"'\n"), 0o600)
				return protocol.TaskSpec{
					SourceType:     protocol.SourceTypePlaylist,
					SourcePath:     listPath,
					RTMPURL:        "rtmp://127.0.0.1/live",
					StreamKey:      "smoke",
					LoopEnabled:    true,
					CopyCodec:      true,
					ReadNativeRate: true,
				}
			}(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, err := BuildArgs(tc.spec)
			if err != nil {
				t.Fatalf("BuildArgs failed: %v", err)
			}
			// 替换输出端：移除 -rw_timeout（仅网络协议支持），并将输出改为本地 flv 文件 + -t 1.5 验证循环边界 -c copy 可跑通。
			var smokeArgs []string
			for i := 0; i < len(args); i++ {
				if args[i] == "-rw_timeout" {
					i++
					continue
				}
				if i == len(args)-1 {
					smokeArgs = append(smokeArgs, "-t", "1.5", filepath.Join(dir, tc.name+".flv"))
					continue
				}
				smokeArgs = append(smokeArgs, args[i])
			}
			cmd := exec.CommandContext(ctx, ffBin, smokeArgs...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("real ffmpeg %s smoke failed: %v\nout=%s", tc.name, err, string(out))
			}
		})
	}
}
