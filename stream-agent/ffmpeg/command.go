package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"yt-livehub/protocol"
)

var (
	videoCodecRe = regexp.MustCompile(`Stream #\d+:\d+.*Video:\s*([a-zA-Z0-9_]+)`)
	audioCodecRe = regexp.MustCompile(`Stream #\d+:\d+.*Audio:\s*([a-zA-Z0-9_]+)`)
)

// ResolveBinary 按优先级定位 ffmpeg 可执行文件：显式配置 -> 同目录捆绑 -> 系统 PATH。
func ResolveBinary(configuredPath string) string {
	if p := strings.TrimSpace(configuredPath); p != "" {
		return p
	}
	if exe, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(exe), "ffmpeg")
		if info, statErr := os.Stat(sibling); statErr == nil && !info.IsDir() {
			return sibling
		}
	}
	return "ffmpeg"
}

// BuildArgs 根据片源类型构造安全的 FFmpeg 参数切片（不经过 shell 解析）。
func BuildArgs(spec protocol.TaskSpec) ([]string, error) {
	if !spec.SourceType.Valid() {
		return nil, fmt.Errorf("invalid source_type: %q", spec.SourceType)
	}
	src := strings.TrimSpace(spec.SourcePath)
	if src == "" {
		return nil, errors.New("source_path is required")
	}
	rtmpURL := strings.TrimRight(strings.TrimSpace(spec.RTMPURL), "/")
	if rtmpURL == "" {
		return nil, errors.New("rtmp_url is required")
	}
	streamKey := strings.TrimSpace(spec.StreamKey)
	if streamKey == "" {
		return nil, errors.New("stream_key is required")
	}

	args := []string{
		"-hide_banner",
		"-loglevel", "warning",
		"-nostats",
		"-progress", "pipe:1",
	}

	switch spec.SourceType {
	case protocol.SourceTypeLocalFile:
		if spec.ReadNativeRate {
			args = append(args, "-re")
		}
		if spec.LoopEnabled {
			args = append(args, "-stream_loop", "-1", "-fflags", "+genpts")
		}
		args = append(args, "-i", src)

	case protocol.SourceTypePlaylist:
		if spec.ReadNativeRate {
			args = append(args, "-re")
		}
		if spec.LoopEnabled {
			args = append(args, "-stream_loop", "-1", "-fflags", "+genpts")
		}
		args = append(args, "-f", "concat", "-safe", "0", "-i", src)

	case protocol.SourceTypeRemoteURL:
		// 远程流禁止 -stream_loop -1；直播源默认不加 -re，仅当显式开启 ReadNativeRate 才限速。
		if spec.ReadNativeRate {
			args = append(args, "-re")
		}
		lower := strings.ToLower(src)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			args = append(args, "-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "5")
		}
		args = append(args, "-i", src)
	}

	if spec.CopyCodec {
		args = append(args, "-c", "copy")
	}

	for _, extra := range spec.ExtraArgs {
		if trimmed := strings.TrimSpace(extra); trimmed != "" {
			args = append(args, trimmed)
		}
	}

	target := rtmpURL + "/" + streamKey
	args = append(args,
		"-rw_timeout", "15000000",
		"-flvflags", "no_duration_filesize",
		"-f", "flv",
		target,
	)

	return args, nil
}

// MaskArgs 返回脱敏后的参数列表副本，用于安全写入日志。
func MaskArgs(args []string, streamKey string) []string {
	masked := make([]string, len(args))
	for i, a := range args {
		masked[i] = protocol.MaskTextSecrets(a, streamKey)
	}
	return masked
}

// CheckVersion 读取 ffmpeg 版本摘要首行。
func CheckVersion(ctx context.Context, ffmpegPath string) (string, error) {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(c, ResolveBinary(ffmpegPath), "-version")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	firstLine, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(firstLine), nil
}

// CheckFile 检查本地片源存在性、可读性，并使用 3 秒超时的 ffmpeg -i 解析编码信息给出兼容提示。
func CheckFile(ctx context.Context, ffmpegPath, path string) protocol.FileCheckResponse {
	resp := protocol.FileCheckResponse{}
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		resp.Error = "path is required"
		return resp
	}

	info, err := os.Stat(cleanPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			resp.Error = "file does not exist"
			return resp
		}
		resp.Error = err.Error()
		return resp
	}
	if info.IsDir() {
		resp.Exists = true
		resp.Error = "path is a directory, expected a file"
		return resp
	}

	resp.Exists = true
	resp.SizeBytes = info.Size()

	f, err := os.Open(cleanPath)
	if err != nil {
		resp.Error = "file is not readable: " + err.Error()
		return resp
	}
	_ = f.Close()
	resp.Readable = true

	// 轻量调用 ffmpeg -i 探测音视频编码（3 秒超时），不因失败阻断主流程。
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(probeCtx, ResolveBinary(ffmpegPath), "-hide_banner", "-i", cleanPath)
	cmd.Stderr = &stderr
	_ = cmd.Run() // ffmpeg 无输出目标时固定退出码 1，正常忽略退出码仅解析 stderr

	probeOut := stderr.String()
	if m := videoCodecRe.FindStringSubmatch(probeOut); len(m) > 1 {
		resp.VideoCodec = strings.ToLower(m[1])
	}
	if m := audioCodecRe.FindStringSubmatch(probeOut); len(m) > 1 {
		resp.AudioCodec = strings.ToLower(m[1])
	}

	if resp.VideoCodec != "" && resp.VideoCodec != "h264" && resp.VideoCodec != "hevc" {
		resp.Warnings = append(resp.Warnings,
			fmt.Sprintf("视频编码为 %s，YouTube RTMP 推荐 H.264/HEVC，直接 -c copy 可能无法正常播放", resp.VideoCodec))
	}
	if resp.AudioCodec != "" && resp.AudioCodec != "aac" {
		resp.Warnings = append(resp.Warnings,
			fmt.Sprintf("音频编码为 %s，YouTube RTMP 推荐 AAC，直接 -c copy 可能无声或被拒绝", resp.AudioCodec))
	}
	return resp
}
