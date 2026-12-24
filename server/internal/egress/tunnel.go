package egress

import (
	"context"
	"fmt"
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
	policies map[string]*flowPolicy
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
	t := &TunnelEgress{now: cfg.Now, policies: map[string]*flowPolicy{}}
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

func (t *TunnelEgress) SetPolicy(instanceID string, p *tunnelv1.EgressPolicy) error {
	until := t.now().Add(tunnelPolicyLifetime)
	var client Client
	var matcher *Matcher
	for _, in := range p.GetInstances() {
		if in.GetInstanceId() != instanceID {
			continue
		}
		rules := p.GetPolicies()[in.GetPolicy()]
		if rules == nil || matcher != nil {
			t.Forget(instanceID)
			return fmt.Errorf("invalid egress policy of %s", instanceID)
		}
		pol, err := PolicyFromProto(rules)
		if err == nil {
			err = pol.Validate()
		}
		if err != nil {
			t.Forget(instanceID)
			return fmt.Errorf("egress policy of %s: %w", instanceID, err)
		}
		client = Client{InstanceID: instanceID, TenantID: in.GetTenantId(), ProjectID: in.GetProjectId(), Policy: in.GetPolicy()}
		matcher = pol.Compile()
	}
	if matcher == nil {
		t.Forget(instanceID)
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if previous := t.policies[instanceID]; previous != nil {
		if previous.matches(client) {
			previous.replace(matcher, until)
			return nil
		}
		previous.replace(nil, time.Time{})
	}
	t.policies[instanceID] = &flowPolicy{client: client, matcher: matcher, until: until}
	return nil
}

func (t *TunnelEgress) Forget(instanceID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.policies[instanceID]; p != nil {
		p.replace(nil, time.Time{})
		delete(t.policies, instanceID)
	}
}

func (t *TunnelEgress) Serve(ctx context.Context, instanceID, mode string, port uint16, conn net.Conn) {
	t.mu.Lock()
	p := t.policies[instanceID]
	t.mu.Unlock()
	switch mode {
	case TunnelModeConnect:
		t.proxy.connectWithMatcher(ctx, conn, p)
	case TunnelModeTransparent:
		t.proxy.transparentWithMatcher(ctx, conn, port, p)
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
