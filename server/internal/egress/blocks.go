package egress

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	// MaxBlockKeys 是两次上报之间最多保留的不同记录数；超过时丢弃新的记录（只影响可观测，不影响拦截本身）。
	MaxBlockKeys = 2000
	// MaxBlocksPerReport 必须与控制面单次上报的接收上限一致；超过时分批发送，避免控制面截断后丢记录。
	MaxBlocksPerReport = 500
)

// blockedMessage 是 LogReporter 写出的拦截记录的日志消息。
const blockedMessage = "egress blocked"

// BlockLine 是出站代理日志中拦截记录的字段（LogReporter 的输出）。
type BlockLine struct {
	Time       time.Time `json:"time"`
	Msg        string    `json:"msg"`
	Reason     string    `json:"reason"`
	InstanceID string    `json:"instance_id"`
	TenantID   string    `json:"tenant_id"`
	Host       string    `json:"host"`
	Addr       string    `json:"addr"`
	Port       uint32    `json:"port"`
	Count      uint32    `json:"-"`
}

// ParseBlockLine 解析代理的一行 JSON 日志；不是 JSON 时 ok 为 false（其他日志也要用它取时间，因此不过滤消息类型）。
func ParseBlockLine(raw []byte) (BlockLine, bool) {
	var l BlockLine
	if json.Unmarshal(raw, &l) != nil {
		return BlockLine{}, false
	}
	return l, true
}

type blockKey struct {
	instance, tenant, host, addr, reason string
	port                                 uint32
}

type blockBatchEntry struct {
	key   blockKey
	block *tunnelv1.EgressBlock
}

// BlockBatcher 合并相同的拦截记录并分批经隧道上报（需求文档 §8.6.7；M1b N5）。Node Agent 从本机代理容器的日志收集，
// K8s Operator 从各代理 Pod 的日志收集（M2 N1），都经它合并与上报。不属于任何实例的记录（未知来源）不上报。
type BlockBatcher struct {
	Send   func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Logger *slog.Logger

	flushMu sync.Mutex
	mu      sync.Mutex
	pending map[blockKey]*tunnelv1.EgressBlock
}

// Add 记录一条拦截；同一实例、目标与原因的记录合并计数。
func (c *BlockBatcher) Add(l BlockLine) {
	if l.Msg != blockedMessage || l.InstanceID == "" {
		return
	}
	k := blockKey{
		instance: l.InstanceID, tenant: l.TenantID, host: l.Host,
		addr: l.Addr, reason: l.Reason, port: l.Port,
	}
	at := l.Time.Unix()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending == nil {
		c.pending = map[blockKey]*tunnelv1.EgressBlock{}
	}
	if b, ok := c.pending[k]; ok {
		if b != nil {
			b.Count = addBlockCount(b.Count, max(l.Count, 1))
			b.LastAtUnix = max(b.LastAtUnix, at)
		} else {
			// nil 表示该键的旧计数正在发送；新计数使用独立对象，避免与序列化并发读写。
			c.pending[k] = newEgressBlock(l, at)
		}
		return
	}
	if len(c.pending) >= MaxBlockKeys {
		return
	}
	c.pending[k] = newEgressBlock(l, at)
}

func addBlockCount(a, b uint32) uint32 {
	return uint32(min(uint64(a)+uint64(b), uint64(^uint32(0))))
}

func newEgressBlock(l BlockLine, at int64) *tunnelv1.EgressBlock {
	return &tunnelv1.EgressBlock{
		InstanceId: l.InstanceID, TenantId: l.TenantID, Host: l.Host, Addr: l.Addr, Port: l.Port, Reason: l.Reason,
		Count: max(l.Count, 1), FirstAtUnix: at, LastAtUnix: at,
	}
}

// Flush 上报合并后的记录；每批使用从 pending 中摘下的独立记录，发送失败时与发送期间的新记录合并后重试。
func (c *BlockBatcher) Flush(ctx context.Context) {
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
		// 保留键位，使发送期间的新键仍受 MaxBlockKeys 约束；同键增量会替换此占位。
		c.pending[k] = nil
	}
	c.mu.Unlock()
	if len(entries) == 0 {
		return
	}

	for start := 0; start < len(entries); start += MaxBlocksPerReport {
		end := min(start+MaxBlocksPerReport, len(entries))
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

func (c *BlockBatcher) confirm(entries []blockBatchEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range entries {
		if current, ok := c.pending[entry.key]; ok && current == nil {
			delete(c.pending, entry.key)
		}
	}
}

func (c *BlockBatcher) restore(entries []blockBatchEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending == nil {
		c.pending = make(map[blockKey]*tunnelv1.EgressBlock, len(entries))
	}
	for _, entry := range entries {
		current, ok := c.pending[entry.key]
		if ok && current != nil {
			current.Count = addBlockCount(current.Count, entry.block.Count)
			current.FirstAtUnix = min(current.FirstAtUnix, entry.block.FirstAtUnix)
			current.LastAtUnix = max(current.LastAtUnix, entry.block.LastAtUnix)
			continue
		}
		c.pending[entry.key] = entry.block
	}
}
