package ffmpeg

import (
	"strings"
	"sync"
)

// RingBuffer 是线程安全的固定容量字节环形缓冲区，用于限制 FFmpeg stderr 内存占用。
type RingBuffer struct {
	mu   sync.Mutex
	buf  []byte
	cap  int
	pos  int
	full bool
}

// NewRingBuffer 创建指定容量的环形缓冲区（默认 4096 字节）。
func NewRingBuffer(capacity int) *RingBuffer {
	if capacity <= 0 {
		capacity = 4096
	}
	return &RingBuffer{
		buf: make([]byte, capacity),
		cap: capacity,
	}
}

// Write 实现 io.Writer，超长写入自动覆盖最旧内容。
func (r *RingBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := len(p)
	if n == 0 {
		return 0, nil
	}
	if n >= r.cap {
		copy(r.buf, p[n-r.cap:])
		r.pos = 0
		r.full = true
		return n, nil
	}

	first := r.cap - r.pos
	if n < first {
		copy(r.buf[r.pos:], p)
		r.pos += n
	} else {
		copy(r.buf[r.pos:], p[:first])
		copy(r.buf[0:], p[first:])
		r.pos = n - first
		r.full = true
	}
	return n, nil
}

// String 返回按时间顺序排列的缓冲区内容。
func (r *RingBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.full {
		return string(r.buf[:r.pos])
	}
	out := make([]byte, r.cap)
	copy(out, r.buf[r.pos:])
	copy(out[r.cap-r.pos:], r.buf[:r.pos])
	return string(out)
}

// LastMeaningfulLine 提取最后一条非空且有诊断意义的错误行。
func (r *RingBuffer) LastMeaningfulLine() string {
	raw := strings.ReplaceAll(r.String(), "\r", "\n")
	lines := strings.Split(raw, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			return line
		}
	}
	return ""
}
