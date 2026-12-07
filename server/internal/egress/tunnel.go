package egress

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	TunnelModeConnect     = "connect"
	TunnelModeTransparent = "transparent"
)

const blockFlushInterval = 10 * time.Second

type TunnelEgressConfig struct {
	Resolve      func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial         func(ctx context.Context, network, address string) (net.Conn, error)
	SendBlocks   func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Now          func() time.Time
	Logger       *slog.Logger
	BlockPrivate bool
}

type TunnelEgress struct {
	proxy   *Proxy
	batcher *BlockBatcher
	now     func() time.Time

	mu       sync.Mutex
	policies map[string]tunnelPolicy
}

type tunnelPolicy struct {
	client  Client
	matcher *Matcher
}

func NewTunnelEgress(cfg TunnelEgressConfig) *TunnelEgress {
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	if cfg.Resolve == nil {
		cfg.Resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		}
	}
	if cfg.Dial == nil {
		d := net.Dialer{Control: DialControlNoLoopback}
		cfg.Dial = d.DialContext
	}
	t := &TunnelEgress{now: cfg.Now, policies: map[string]tunnelPolicy{}}
	t.batcher = &BlockBatcher{Send: cfg.SendBlocks, Logger: cfg.Logger}
	t.proxy = &Proxy{
		Resolve: cfg.Resolve, Dial: cfg.Dial, Report: t, Now: cfg.Now, Logger: cfg.Logger,
		SniffTimeout: 10 * time.Second, DialTimeout: 10 * time.Second, BlockPrivate: cfg.BlockPrivate,
	}
	return t
}

func (t *TunnelEgress) Run(ctx context.Context) {
	tick := time.NewTicker(blockFlushInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			t.batcher.Flush(fctx)
			cancel()
			return
		case <-tick.C:
			t.batcher.Flush(ctx)
		}
	}
}

// 无本实例条目时清除策略（默认拒绝一切）。
func (t *TunnelEgress) SetPolicy(instanceID string, p *tunnelv1.EgressPolicy) error {
	for _, in := range p.GetInstances() {
		if in.GetInstanceId() != instanceID {
			continue
		}
		rules, ok := p.GetPolicies()[in.GetPolicy()]
		if !ok {
			break
		}
		pol, err := PolicyFromProto(rules)
		if err != nil {
			return fmt.Errorf("egress policy of %s: %w", instanceID, err)
		}
		t.mu.Lock()
		t.policies[instanceID] = tunnelPolicy{
			matcher: pol.Compile(),
			client:  Client{InstanceID: instanceID, TenantID: in.GetTenantId(), ProjectID: in.GetProjectId(), Policy: in.GetPolicy()},
		}
		t.mu.Unlock()
		return nil
	}
	t.Forget(instanceID)
	return nil
}

func (t *TunnelEgress) Forget(instanceID string) {
	t.mu.Lock()
	delete(t.policies, instanceID)
	t.mu.Unlock()
}

// 尚未收到策略时拒绝；调用方负责关闭 conn。
func (t *TunnelEgress) Serve(ctx context.Context, instanceID, mode string, port uint16, conn net.Conn) {
	t.mu.Lock()
	p, ok := t.policies[instanceID]
	t.mu.Unlock()
	if !ok {
		// 无策略拒绝与节点型一致；未知租户记录不上报。
		if mode == TunnelModeConnect {
			_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
		}
		return
	}
	switch mode {
	case TunnelModeConnect:
		t.proxy.connectWithMatcher(ctx, conn, p.client, p.matcher)
	case TunnelModeTransparent:
		t.proxy.transparentWithMatcher(ctx, conn, port, p.client, p.matcher)
	}
}

func (t *TunnelEgress) Blocked(e BlockEvent) {
	l := BlockLine{
		Time: t.now(), Msg: blockedMessage, Reason: e.Reason, InstanceID: e.Client.InstanceID, TenantID: e.Client.TenantID,
		Host: e.Host, Port: uint32(e.Port),
	}
	if e.Addr.IsValid() {
		l.Addr = e.Addr.String()
	}
	t.batcher.Add(l)
}
