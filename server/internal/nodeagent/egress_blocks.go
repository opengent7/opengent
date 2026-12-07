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

	"github.com/opengent7/opengent/server/internal/egress"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type EgressLogSource interface {
	EgressLogs(ctx context.Context, since time.Time) (io.ReadCloser, error)
}

type blockLine = egress.BlockLine

type BlockCollector struct {
	Source   EgressLogSource
	Firewall *HostFirewall
	Send     func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Interval time.Duration
	Logger   *slog.Logger
	// 返回错误时下轮健康检查重试隔离。
	OnFirewallFailure   func(ctx context.Context, cause error) error
	OnFirewallRecovered func(ctx context.Context)
	// 发送失败的状态按序保留并在下次检查重试。
	OnFirewallHealth func(ctx context.Context, health FirewallHealth) error

	batchOnce sync.Once
	batch     *egress.BlockBatcher
	healthMu  sync.Mutex
	healthSet bool
	healthy   bool
	incident  string
	contained bool
	reports   []FirewallHealth
	sequence  int64
}

// IncidentID 在同一次故障及恢复期间保持不变，供控制面去重告警。
type FirewallHealth struct {
	Healthy            bool
	IncidentID         string
	TransitionSequence int64
}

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

// Send 在 Run 前设置，故延迟创建。
func (c *BlockCollector) batcher() *egress.BlockBatcher {
	c.batchOnce.Do(func() {
		c.batch = &egress.BlockBatcher{
			Send:   func(ctx context.Context, msg *tunnelv1.AgentMessage) error { return c.Send(ctx, msg) },
			Logger: c.Logger,
		}
	})
	return c.batch
}

func (c *BlockCollector) add(l blockLine) { c.batcher().Add(l) }

func (c *BlockCollector) flush(ctx context.Context) { c.batcher().Flush(ctx) }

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
