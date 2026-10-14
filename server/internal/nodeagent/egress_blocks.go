package nodeagent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// EgressLogSource 跟随出站代理的日志（*docker.Provider 满足）。
type EgressLogSource interface {
	EgressLogs(ctx context.Context, since time.Time) (io.ReadCloser, error)
}

const (
	// maxBlockKeys 是两次上报之间最多保留的不同记录数；超过时丢弃新的记录（只影响可观测，不影响拦截本身）。
	maxBlockKeys = 2000
	// maxBlocksPerReport 必须与控制面单次上报的接收上限一致；超过时分批发送，避免控制面截断后丢记录。
	maxBlocksPerReport = 500
)

// blockLine 是出站代理日志中拦截记录的字段（egress.LogReporter 的输出）。
type blockLine struct {
	Time       time.Time `json:"time"`
	Msg        string    `json:"msg"`
	Reason     string    `json:"reason"`
	InstanceID string    `json:"instance_id"`
	TenantID   string    `json:"tenant_id"`
	Host       string    `json:"host"`
	Addr       string    `json:"addr"`
	Port       uint32    `json:"port"`
}

type blockKey struct {
	instance, tenant, host, addr, reason string
	port                                 uint32
}

type blockBatchEntry struct {
	key   blockKey
	block *tunnelv1.EgressBlock
}

// BlockCollector 从出站代理的日志中收集拦截记录，合并相同的记录后定期经隧道上报（需求文档 §8.6.7；M1b N5）。
// 不属于任何实例的记录（未知来源）不上报。
type BlockCollector struct {
	Source   EgressLogSource
	Send     func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Interval time.Duration
	Logger   *slog.Logger

	flushMu sync.Mutex
	mu      sync.Mutex
	pending map[blockKey]*tunnelv1.EgressBlock
}

func (c *BlockCollector) add(l blockLine) {
	if l.Msg != "egress blocked" || l.InstanceID == "" {
		return
	}
	k := blockKey{l.InstanceID, l.TenantID, l.Host, l.Addr, l.Reason, l.Port}
	at := l.Time.Unix()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending == nil {
		c.pending = map[blockKey]*tunnelv1.EgressBlock{}
	}
	if b, ok := c.pending[k]; ok {
		if b != nil {
			b.Count++
			b.LastAtUnix = max(b.LastAtUnix, at)
		} else {
			// nil 表示该键的旧计数正在发送；新计数使用独立对象，避免与序列化并发读写。
			c.pending[k] = newEgressBlock(l, at)
		}
		return
	}
	if len(c.pending) >= maxBlockKeys {
		return
	}
	c.pending[k] = newEgressBlock(l, at)
}

func newEgressBlock(l blockLine, at int64) *tunnelv1.EgressBlock {
	return &tunnelv1.EgressBlock{
		InstanceId: l.InstanceID, TenantId: l.TenantID, Host: l.Host, Addr: l.Addr, Port: l.Port, Reason: l.Reason,
		Count: 1, FirstAtUnix: at, LastAtUnix: at,
	}
}

// flush 上报合并后的记录；每批使用从 pending 中摘下的独立记录，发送失败时与发送期间的新记录合并后重试。
func (c *BlockCollector) flush(ctx context.Context) {
	c.flushMu.Lock()
	defer c.flushMu.Unlock()
	c.mu.Lock()
	if len(c.pending) == 0 {
		c.mu.Unlock()
		return
	}
	entries := make([]blockBatchEntry, 0, len(c.pending))
	for k, b := range c.pending {
		if b == nil {
			continue
		}
		entries = append(entries, blockBatchEntry{key: k, block: b})
		// 保留键位，使发送期间的新键仍受 maxBlockKeys 约束；同键增量会替换此占位。
		c.pending[k] = nil
	}
	c.mu.Unlock()
	if len(entries) == 0 {
		return
	}

	for start := 0; start < len(entries); start += maxBlocksPerReport {
		end := min(start+maxBlocksPerReport, len(entries))
		blocks := make([]*tunnelv1.EgressBlock, 0, end-start)
		for _, entry := range entries[start:end] {
			blocks = append(blocks, entry.block)
		}
		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{EgressBlocks: &tunnelv1.EgressBlocks{Blocks: blocks}}}
		if err := c.Send(ctx, msg); err != nil {
			c.restore(entries[start:])
			c.Logger.DebugContext(ctx, "report egress blocks", "error", err)
			return
		}
		c.confirm(entries[start:end])
	}
}

func (c *BlockCollector) confirm(entries []blockBatchEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range entries {
		if current, ok := c.pending[entry.key]; ok && current == nil {
			delete(c.pending, entry.key)
		}
	}
}

func (c *BlockCollector) restore(entries []blockBatchEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending == nil {
		c.pending = make(map[blockKey]*tunnelv1.EgressBlock, len(entries))
	}
	for _, entry := range entries {
		current, ok := c.pending[entry.key]
		if ok && current != nil {
			current.Count += entry.block.Count
			current.FirstAtUnix = min(current.FirstAtUnix, entry.block.FirstAtUnix)
			current.LastAtUnix = max(current.LastAtUnix, entry.block.LastAtUnix)
			continue
		}
		c.pending[entry.key] = entry.block
	}
}

// Run 持续读取日志并定期上报，直到 ctx 结束。日志流中断（代理重建、尚未创建）时 5 秒后从中断处继续。
func (c *BlockCollector) Run(ctx context.Context) {
	if c.Interval <= 0 {
		c.Interval = 10 * time.Second
	}
	go func() {
		t := time.NewTicker(c.Interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.flush(ctx)
			}
		}
	}()
	since := time.Now()
	for ctx.Err() == nil {
		rc, err := c.Source.EgressLogs(ctx, since)
		if err == nil {
			sc := bufio.NewScanner(rc)
			sc.Buffer(make([]byte, 64<<10), 1<<20)
			for sc.Scan() {
				var l blockLine
				// 重连时日志按秒从 since 开始，跳过已经处理过的行。
				if json.Unmarshal(sc.Bytes(), &l) != nil || !l.Time.After(since) {
					continue
				}
				since = l.Time
				c.add(l)
			}
			_ = rc.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}
