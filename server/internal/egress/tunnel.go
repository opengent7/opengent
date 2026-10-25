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
	// TunnelModeConnect 在主动隧道中用 HTTP CONNECT 指定目标（D-061）。
	TunnelModeConnect = "connect"
	// TunnelModeTransparent 在主动隧道中根据 TLS SNI 或 HTTP Host 判定目标（D-061）。
	TunnelModeTransparent = "transparent"
)

// blockFlushInterval 是隧道出站拦截记录的合并上报间隔（与节点上报一致）。
const blockFlushInterval = 10 * time.Second

// TunnelEgressConfig 是 TunnelEgress 的配置。
type TunnelEgressConfig struct {
	// Resolve 与 Dial 为空时使用系统解析器与 net.Dialer。
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, network, address string) (net.Conn, error)
	// SendBlocks 保存合并后的拦截记录（Gateway 中直接写入 egress_blocks）。
	SendBlocks func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Now        func() time.Time
	Logger     *slog.Logger
}

// TunnelEgress 在持有实例隧道会话的 Gateway 上执行实例的出站规则（D-061）：策略来自控制面经 Hub 送来的
// EgressPolicy，连接来自 TunnelService.Egress 流，判定与转发复用 Proxy（身份来自证书，不按来源地址）。
type TunnelEgress struct {
	proxy   *Proxy
	batcher *BlockBatcher
	now     func() time.Time

	mu       sync.Mutex
	policies map[string]tunnelPolicy
}

type tunnelPolicy struct {
	client Client
	policy Policy
}

// NewTunnelEgress 创建 TunnelEgress；Run 负责上报拦截记录。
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
		var d net.Dialer
		cfg.Dial = d.DialContext
	}
	t := &TunnelEgress{now: cfg.Now, policies: map[string]tunnelPolicy{}}
	t.batcher = &BlockBatcher{Send: cfg.SendBlocks, Logger: cfg.Logger}
	t.proxy = &Proxy{
		Resolve: cfg.Resolve, Dial: cfg.Dial, Report: t, Now: cfg.Now, Logger: cfg.Logger,
		SniffTimeout: 10 * time.Second, DialTimeout: 10 * time.Second,
	}
	return t
}

// Run 定期上报拦截记录，直到 ctx 结束（结束前再上报一次）。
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

// SetPolicy 保存控制面为实例生成的出站策略（只取本实例的条目；没有本实例的条目时清除，拒绝一切出站）。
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
			policy: pol,
			client: Client{InstanceID: instanceID, TenantID: in.GetTenantId(), ProjectID: in.GetProjectId(), Policy: in.GetPolicy()},
		}
		t.mu.Unlock()
		return nil
	}
	t.Forget(instanceID)
	return nil
}

// Forget 在实例的隧道会话结束时清除其策略。
func (t *TunnelEgress) Forget(instanceID string) {
	t.mu.Lock()
	delete(t.policies, instanceID)
	t.mu.Unlock()
}

// Serve 处理实例经隧道发起的一条出站连接，直到连接结束。还没有收到策略时拒绝。调用方负责关闭 conn。
func (t *TunnelEgress) Serve(ctx context.Context, instanceID, mode string, port uint16, conn net.Conn) {
	t.mu.Lock()
	p, ok := t.policies[instanceID]
	t.mu.Unlock()
	if !ok {
		// 拒绝一切，与节点型目标的空策略相同；记录不属于已知租户，不上报。
		if mode == TunnelModeConnect {
			_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
		}
		return
	}
	switch mode {
	case TunnelModeConnect:
		t.proxy.ConnectAs(ctx, conn, p.client, p.policy)
	case TunnelModeTransparent:
		t.proxy.TransparentAs(ctx, conn, port, p.client, p.policy)
	}
}

// Blocked 实现 Reporter：合并后由 Run 上报。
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
