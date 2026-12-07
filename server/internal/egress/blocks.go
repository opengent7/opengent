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
	// 两次上报间最多保留的不同键数，超限丢弃新键（不影响拦截）。
	MaxBlockKeys = 2000
	// 须与控制面单次上报上限一致，超限分批发送以防截断丢记录。
	MaxBlocksPerReport = 500
)

const blockedMessage = "egress blocked"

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

// 非 JSON 返回 false；调用方亦借此提取其他日志时间，故不过滤消息类型。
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

type BlockBatcher struct {
	Send   func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Logger *slog.Logger

	flushMu sync.Mutex
	mu      sync.Mutex
	pending map[blockKey]*tunnelv1.EgressBlock
}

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
			// nil 表示该键旧计数正在发送；新计数独立分配以防并发读写序列化对象。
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
		// 保留 nil 键位占位，使发送期间新键仍受 MaxBlockKeys 上限约束。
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
