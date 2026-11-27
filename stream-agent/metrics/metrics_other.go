//go:build !linux

package metrics

import "yt-livehub/protocol"

// collectOS 在非 Linux 平台（如 macOS 本地开发）平滑降级，仅返回进程与磁盘指标。
func (c *Collector) collectOS(_ *protocol.HostMetrics) {}
