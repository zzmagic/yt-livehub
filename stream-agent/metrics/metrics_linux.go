//go:build linux

package metrics

import (
	"bufio"
	"os"
	"strconv"
	"strings"

	"yt-livehub/protocol"
)

func (c *Collector) collectOS(m *protocol.HostMetrics) {
	c.readCPU(m)
	readMemInfo(m)
	readLoadAvg(m)
}

func (c *Collector) readCPU(m *protocol.HostMetrics) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return
	}
	firstLine, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(firstLine)
	if len(fields) < 5 || fields[0] != "cpu" {
		return
	}
	var total, idle uint64
	for i := 1; i < len(fields); i++ {
		v, err := strconv.ParseUint(fields[i], 10, 64)
		if err != nil {
			continue
		}
		total += v
		if i == 4 || i == 5 { // idle + iowait
			idle += v
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasPrevCPU && total > c.prevTotalCPU {
		deltaTotal := total - c.prevTotalCPU
		deltaIdle := idle - c.prevIdleCPU
		if deltaTotal > 0 {
			m.CPUPercent = round2(float64(deltaTotal-deltaIdle) * 100.0 / float64(deltaTotal))
		}
	}
	c.prevTotalCPU = total
	c.prevIdleCPU = idle
	c.hasPrevCPU = true
}

func readMemInfo(m *protocol.HostMetrics) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return
	}
	defer f.Close()

	var totalKB, availKB uint64
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "MemTotal:"):
			totalKB = parseMemKB(line)
		case strings.HasPrefix(line, "MemAvailable:"):
			availKB = parseMemKB(line)
		}
		if totalKB > 0 && availKB > 0 {
			break
		}
	}
	if totalKB == 0 {
		return
	}
	usedKB := totalKB - availKB
	m.MemTotalMB = totalKB / 1024
	m.MemUsedMB = usedKB / 1024
	m.MemPercent = round2(float64(usedKB) * 100.0 / float64(totalKB))
}

func parseMemKB(line string) uint64 {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	v, _ := strconv.ParseUint(fields[1], 10, 64)
	return v
}

func readLoadAvg(m *protocol.HostMetrics) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return
	}
	if v, err := strconv.ParseFloat(fields[0], 64); err == nil {
		m.Load1 = round2(v)
	}
}
