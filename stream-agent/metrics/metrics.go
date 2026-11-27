package metrics

import (
	"runtime"
	"sync"
	"syscall"
	"time"

	"yt-livehub/protocol"
)

// Collector 采集轻量化主机与 Agent 自身资源指标。
type Collector struct {
	mu           sync.Mutex
	prevTotalCPU uint64
	prevIdleCPU  uint64
	hasPrevCPU   bool
}

// NewCollector 创建资源指标采集器。
func NewCollector() *Collector {
	return &Collector{}
}

// Collect 采集一次实时系统指标。
func (c *Collector) Collect() protocol.HostMetrics {
	var memStats runtime.MemStats
	runtime.ReadMemStats(&memStats)

	m := protocol.HostMetrics{
		Goroutines:  runtime.NumGoroutine(),
		AgentMemMB:  round2(float64(memStats.Alloc) / 1024.0 / 1024.0),
		CollectedAt: time.Now(),
	}

	c.collectOS(&m)
	collectRootDisk(&m)
	return m
}

func collectRootDisk(m *protocol.HostMetrics) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		return
	}
	total := uint64(st.Blocks) * uint64(st.Bsize)
	avail := uint64(st.Bavail) * uint64(st.Bsize)
	if total == 0 {
		return
	}
	used := total - avail
	m.DiskTotalGB = round2(float64(total) / (1024 * 1024 * 1024))
	m.DiskUsedGB = round2(float64(used) / (1024 * 1024 * 1024))
	m.DiskPercent = round2(float64(used) * 100.0 / float64(total))
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100.0
}
