package ffmpeg

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"yt-livehub/protocol"
)

// Progress 表示从 FFmpeg -progress pipe:1 解析出的实时推流进度。
type Progress struct {
	BitrateKbps float64
	FPS         float64
	Speed       string
	OutTimeUS   int64
	TotalSize   int64
	UpdatedAt   time.Time
}

// Process 封装运行中的单个 FFmpeg 子进程及其独立进程组。
type Process struct {
	cmd       *exec.Cmd
	streamKey string
	stderrBuf *RingBuffer

	doneCh   chan struct{}
	waitErr  error
	stopOnce sync.Once
	ioWG     sync.WaitGroup
}

// Start 启动一个 FFmpeg 子进程（独立进程组），并异步解析 stdout 进度与 stderr 环形缓冲。
func Start(ctx context.Context, ffmpegPath string, spec protocol.TaskSpec, onProgress func(Progress)) (*Process, error) {
	args, err := BuildArgs(spec)
	if err != nil {
		return nil, err
	}
	return StartWithArgs(ctx, ffmpegPath, args, spec.StreamKey, onProgress)
}

// StartWithArgs 使用已构造好的参数切片启动 FFmpeg 子进程（供抖音 tee 边推边录等模式复用）。
func StartWithArgs(ctx context.Context, ffmpegPath string, args []string, streamKey string, onProgress func(Progress)) (*Process, error) {
	cmd := exec.CommandContext(ctx, ResolveBinary(ffmpegPath), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start ffmpeg: %w", err)
	}

	proc := &Process{
		cmd:       cmd,
		streamKey: streamKey,
		stderrBuf: NewRingBuffer(4096),
		doneCh:    make(chan struct{}),
	}

	proc.ioWG.Add(2)
	go func() {
		defer proc.ioWG.Done()
		parseProgressStream(stdout, onProgress)
	}()
	go func() {
		defer proc.ioWG.Done()
		_, _ = io.Copy(proc.stderrBuf, stderr)
	}()

	go func() {
		proc.ioWG.Wait()
		proc.waitErr = cmd.Wait()
		close(proc.doneCh)
	}()

	return proc, nil
}

// PID 返回子进程 PID。
func (p *Process) PID() int {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

// Done 在子进程完全退出且输出读取完成后关闭。
func (p *Process) Done() <-chan struct{} {
	return p.doneCh
}

// Wait 阻塞等待子进程结束并返回退出错误。
func (p *Process) Wait() error {
	<-p.doneCh
	return p.waitErr
}

// Stop 向整个进程组发送 SIGTERM，等待 gracePeriod 后若未退出则强制 SIGKILL。
func (p *Process) Stop(gracePeriod time.Duration) error {
	if p == nil {
		return nil
	}
	if gracePeriod <= 0 {
		gracePeriod = 5 * time.Second
	}

	p.stopOnce.Do(func() {
		pid := p.PID()
		if pid <= 0 {
			return
		}
		// 负 PID 表示发给整个进程组，确保不残留子进程。
		_ = syscall.Kill(-pid, syscall.SIGTERM)

		timer := time.NewTimer(gracePeriod)
		defer timer.Stop()
		select {
		case <-p.doneCh:
			return
		case <-timer.C:
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})

	<-p.doneCh
	return p.waitErr
}

// RecentLogs 返回脱敏后的 stderr 环形缓冲快照。
func (p *Process) RecentLogs() string {
	if p == nil {
		return ""
	}
	return protocol.MaskTextSecrets(strings.TrimSpace(p.stderrBuf.String()), p.streamKey)
}

// LastErrorLine 提取脱敏后的最近一条有效错误行。
func (p *Process) LastErrorLine() string {
	if p == nil {
		return ""
	}
	return protocol.MaskTextSecrets(p.stderrBuf.LastMeaningfulLine(), p.streamKey)
}

func parseProgressStream(r io.Reader, onProgress func(Progress)) {
	if onProgress == nil {
		_, _ = io.Copy(io.Discard, r)
		return
	}
	scanner := bufio.NewScanner(r)
	buf := make([]byte, 0, 16*1024)
	scanner.Buffer(buf, 64*1024)

	var cur Progress
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)

		switch k {
		case "fps":
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				cur.FPS = f
			}
		case "bitrate":
			cur.BitrateKbps = parseBitrateKbps(v)
		case "speed":
			cur.Speed = v
		case "out_time_us":
			if us, err := strconv.ParseInt(v, 10, 64); err == nil {
				cur.OutTimeUS = us
			}
		case "out_time_ms":
			// 部分 ffmpeg 版本将微秒输出在 out_time_ms 字段，若未收到 out_time_us 则兜底使用。
			if cur.OutTimeUS == 0 {
				if us, err := strconv.ParseInt(v, 10, 64); err == nil {
					cur.OutTimeUS = us
				}
			}
		case "total_size":
			if sz, err := strconv.ParseInt(v, 10, 64); err == nil {
				cur.TotalSize = sz
			}
		case "progress":
			cur.UpdatedAt = time.Now()
			onProgress(cur)
			if v == "end" {
				return
			}
			cur = Progress{}
		}
	}
}

func parseBitrateKbps(raw string) float64 {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || s == "n/a" {
		return 0
	}
	multiplier := 1.0
	switch {
	case strings.HasSuffix(s, "kbits/s"):
		s = strings.TrimSuffix(s, "kbits/s")
	case strings.HasSuffix(s, "mbits/s"):
		s = strings.TrimSuffix(s, "mbits/s")
		multiplier = 1000.0
	case strings.HasSuffix(s, "bits/s"):
		s = strings.TrimSuffix(s, "bits/s")
		multiplier = 0.001
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0
	}
	return v * multiplier
}

// ValidateLocalSource 在启动本地文件或播放列表推流前执行存在性与可读性预检。
func ValidateLocalSource(spec protocol.TaskSpec) error {
	if spec.SourceType != protocol.SourceTypeLocalFile && spec.SourceType != protocol.SourceTypePlaylist {
		return nil
	}
	info, err := os.Stat(spec.SourcePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("source file not found: %s", spec.SourcePath)
		}
		return fmt.Errorf("stat source file failed: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("source path is a directory: %s", spec.SourcePath)
	}
	f, err := os.Open(spec.SourcePath)
	if err != nil {
		return fmt.Errorf("source file not readable: %w", err)
	}
	_ = f.Close()
	return nil
}
