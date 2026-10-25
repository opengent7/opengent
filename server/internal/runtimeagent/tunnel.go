package runtimeagent

import (
	"context"
	"fmt"
	"log/slog"
	"net"

	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// TunnelConfig 是实例主动隧道的配置（需求文档 §8.8.3；M2 U3）：只用于没有节点的目标（沙箱平台），证书来自
// LoadOrEnrollIdentity。
type TunnelConfig struct {
	InstanceID string
	HubAddr    string
	ServerName string
	Identity   *Identity
	Version    string
	// Targets 是允许经隧道访问的端口及其本机地址（Runtime Agent 的转发端口与控制端口，例如 7443 → 127.0.0.1:7443）。
	Targets map[uint32]string
	// Egress 非空时在实例内运行出站入口，连接经本隧道交给 Gateway（D-061）；Open 由隧道填写。
	Egress *EgressEntryConfig
	Logger *slog.Logger
}

// RunInstanceTunnel 以实例证书保持到 Tunnel Hub 的连接直到 ctx 结束：平台经它打开到 Runtime Agent 端口的数据流
// （沙箱平台等没有节点的目标）。证书在连接期间由 Hub 续期并保存。
func RunInstanceTunnel(ctx context.Context, cfg TunnelConfig) error {
	self := &tunnelv1.InstanceStatus{InstanceId: cfg.InstanceID, State: "running"}
	agent := tunnel.NewAgent(tunnel.AgentConfig{
		Address: cfg.HubAddr, ServerName: cfg.ServerName, CA: cfg.Identity.CA, Certs: cfg.Identity,
		Node: func() *tunnelv1.NodeInfo {
			return &tunnelv1.NodeInfo{Hostname: cfg.InstanceID, AgentVersion: cfg.Version, Os: "linux", FormFactor: "instance"}
		},
		Reconcile: func(context.Context) *tunnelv1.ReconcileReport {
			return &tunnelv1.ReconcileReport{Instances: []*tunnelv1.InstanceStatus{self}}
		},
		Handler: ignoreControl{cfg.Logger},
		Dial: func(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
			addr, ok := cfg.Targets[port]
			if instanceID != cfg.InstanceID || !ok {
				return nil, fmt.Errorf("stream to %s:%d is not allowed", instanceID, port)
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
		Logger: cfg.Logger,
	})
	if cfg.Egress != nil {
		ec := *cfg.Egress
		ec.Open, ec.Logger = agent.OpenEgress, cfg.Logger.With("component", "egress-entry")
		go func() {
			if err := RunEgressEntry(ctx, ec); err != nil {
				ec.Logger.ErrorContext(ctx, "egress entry unavailable", "error", err)
			}
		}()
	}
	return agent.Run(ctx)
}

// ignoreControl 处理实例主动隧道收到的控制消息：数据流由隧道 Agent 自己处理；出站策略在 Gateway 上执行（D-061），
// 不会发到实例。
type ignoreControl struct{ logger *slog.Logger }

// HandleControl 记录被忽略的消息类型，不记录消息内容。
func (h ignoreControl) HandleControl(ctx context.Context, msg *tunnelv1.ControlMessage) {
	h.logger.DebugContext(ctx, "ignoring control message on the instance tunnel", "type", fmt.Sprintf("%T", msg.GetPayload()))
}
