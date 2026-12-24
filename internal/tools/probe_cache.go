package tools

import (
	"sync"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/probe"
)

// ProbeCache 记录单个规划会话内实际执行的只读探测结果与时间戳，供 plan.BuildFromIntent 回填 Basis。
type ProbeCache struct {
	mu      sync.RWMutex
	reports map[inventory.CellKey]probe.CellReport
}

// NewProbeCache 创建一个会话探测缓存。
func NewProbeCache() *ProbeCache {
	return &ProbeCache{reports: make(map[inventory.CellKey]probe.CellReport)}
}

// Put 写入一次真实探测报告。
func (c *ProbeCache) Put(reports ...probe.CellReport) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range reports {
		c.reports[r.Cell] = r
	}
}

// Snapshot 返回当前缓存的拷贝。
func (c *ProbeCache) Snapshot() map[inventory.CellKey]probe.CellReport {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make(map[inventory.CellKey]probe.CellReport, len(c.reports))
	for k, v := range c.reports {
		out[k] = v
	}
	return out
}
