package nodeagent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
	Count      uint32    `json:"-"`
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
	Firewall *HostFirewall
	Send     func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Interval time.Duration
	Logger   *slog.Logger
	// OnFirewallFailure 隔离仍在路由网络中运行的实例。返回错误时下一轮健康检查会重试隔离。
	OnFirewallFailure func(ctx context.Context, cause error) error
	// OnFirewallRecovered 在同一故障事件恢复后调用一次。
	OnFirewallRecovered func(ctx context.Context)
	// OnFirewallHealth 立即上报健康状态；发送失败的状态按发生顺序保留并在下次检查重试。
	OnFirewallHealth func(ctx context.Context, health FirewallHealth) error

	flushMu   sync.Mutex
	mu        sync.Mutex
	pending   map[blockKey]*tunnelv1.EgressBlock
	healthMu  sync.Mutex
	healthSet bool
	healthy   bool
	incident  string
	contained bool
	reports   []FirewallHealth
	sequence  int64
}

// FirewallHealth 是宿主机防火墙的最近健康状态。IncidentID 在一次故障及其恢复期间保持不变，
// 下一次故障会生成新值，供控制面去重告警。
type FirewallHealth struct {
	Healthy            bool
	IncidentID         string
	TransitionSequence int64
}

// FirewallHealth 返回最近一次检查结果；第一次检查前视为健康（启动时 Apply 已成功）。
func (c *BlockCollector) FirewallHealth() FirewallHealth {
	c.healthMu.Lock()
	defer c.healthMu.Unlock()
	c.initializeSequenceLocked()
	if !c.healthSet {
		return FirewallHealth{Healthy: true, TransitionSequence: c.sequence}
	}
	return FirewallHealth{Healthy: c.healthy, IncidentID: c.incident, TransitionSequence: c.sequence}
}

func (c *BlockCollector) initializeSequenceLocked() {
	if c.sequence == 0 {
		c.sequence = 1
	}
}

func (c *BlockCollector) firewallFailed() (first, shouldContain bool) {
	c.healthMu.Lock()
	defer c.healthMu.Unlock()
	c.initializeSequenceLocked()
	first = !c.healthSet || c.healthy
	if first {
		c.sequence++
		c.incident = newFirewallIncidentID()
		c.contained = false
		c.reports = append(c.reports, FirewallHealth{
			Healthy: false, IncidentID: c.incident, TransitionSequence: c.sequence,
		})
	}
	c.healthSet = true
	c.healthy = false
	return first, !c.contained
}

func (c *BlockCollector) firewallContained() {
	c.healthMu.Lock()
	c.contained = true
	c.healthMu.Unlock()
}

func (c *BlockCollector) firewallRecovered() bool {
	c.healthMu.Lock()
	defer c.healthMu.Unlock()
	c.initializeSequenceLocked()
	recovered := c.healthSet && !c.healthy
	c.healthSet = true
	c.healthy = true
	c.contained = false
	if recovered {
		c.sequence++
		c.reports = append(c.reports, FirewallHealth{
			Healthy: true, IncidentID: c.incident, TransitionSequence: c.sequence,
		})
	}
	return recovered
}

func (c *BlockCollector) reportFirewallHealth(ctx context.Context) {
	if c.OnFirewallHealth == nil {
		return
	}
	for {
		c.healthMu.Lock()
		if len(c.reports) == 0 {
			c.healthMu.Unlock()
			return
		}
		health := c.reports[0]
		c.healthMu.Unlock()
		if err := c.OnFirewallHealth(ctx, health); err != nil {
			c.Logger.WarnContext(ctx, "report host firewall health", "error", err, "incident_id", health.IncidentID)
			return
		}
		c.healthMu.Lock()
		if len(c.reports) > 0 && c.reports[0] == health {
			c.reports = c.reports[1:]
		}
		c.healthMu.Unlock()
	}
}

func newFirewallIncidentID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("local-%d", time.Now().UTC().UnixNano())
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
			b.Count = addBlockCount(b.Count, max(l.Count, 1))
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

func addBlockCount(a, b uint32) uint32 {
	return uint32(min(uint64(a)+uint64(b), uint64(^uint32(0))))
}

func newEgressBlock(l blockLine, at int64) *tunnelv1.EgressBlock {
	return &tunnelv1.EgressBlock{
		InstanceId: l.InstanceID, TenantId: l.TenantID, Host: l.Host, Addr: l.Addr, Port: l.Port, Reason: l.Reason,
		Count: max(l.Count, 1), FirstAtUnix: at, LastAtUnix: at,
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
			current.Count = addBlockCount(current.Count, entry.block.Count)
			current.FirstAtUnix = min(current.FirstAtUnix, entry.block.FirstAtUnix)
			current.LastAtUnix = max(current.LastAtUnix, entry.block.LastAtUnix)
			continue
		}
		c.pending[entry.key] = entry.block
	}
}

func (c *BlockCollector) collectFirewall(ctx context.Context) {
	lines, err := c.Firewall.blocked(ctx)
	if err != nil {
		first, shouldContain := c.firewallFailed()
		health := c.FirewallHealth()
		if first {
			c.Logger.ErrorContext(ctx, "host firewall recovery failed", "error", err, "incident_id", health.IncidentID)
		} else {
			c.Logger.WarnContext(ctx, "host firewall remains unhealthy", "error", err, "incident_id", health.IncidentID)
		}
		if shouldContain && c.OnFirewallFailure != nil {
			if containErr := c.OnFirewallFailure(ctx, err); containErr != nil {
				c.Logger.ErrorContext(ctx, "stop routed instances after host firewall failure", "error", containErr,
					"incident_id", health.IncidentID)
			} else {
				c.firewallContained()
			}
		}
		c.reportFirewallHealth(ctx)
		return
	}
	if c.firewallRecovered() {
		health := c.FirewallHealth()
		c.Logger.InfoContext(ctx, "host firewall recovered", "incident_id", health.IncidentID)
		if c.OnFirewallRecovered != nil {
			c.OnFirewallRecovered(ctx)
		}
	}
	c.reportFirewallHealth(ctx)
	for _, line := range lines {
		c.add(line)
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
				if c.Firewall != nil {
					c.collectFirewall(ctx)
				}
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
