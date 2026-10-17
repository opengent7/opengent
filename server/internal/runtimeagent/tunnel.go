package runtimeagent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// TunnelConfig 是实例主动隧道的引导配置（需求文档 §8.8.3；M2 U3），来自实例启动时注入的环境变量。
type TunnelConfig struct {
	InstanceID    string
	EnrollAddr    string
	HubAddr       string
	ServerName    string
	CAFingerprint string
	// Token 是一次性引导令牌：兑换后即失效，证书只保存在内存中（实例重新启动时控制面签发新令牌）。
	Token   string
	Version string
	// Targets 是允许经隧道访问的端口及其本机地址（Runtime Agent 的转发端口与控制端口，例如 7443 → 127.0.0.1:7443）。
	Targets map[uint32]string
	Logger  *slog.Logger
}

// enrollRetry 是注册失败（平台暂不可达）时的重试间隔。
const enrollRetry = 5 * time.Second

// RunInstanceTunnel 用引导令牌换取只对本实例有效的证书，然后保持到 Tunnel Hub 的连接直到 ctx 结束：平台经它打开到
// Runtime Agent 端口的数据流（沙箱平台等没有节点的目标）。令牌被拒绝（已用、过期、实例已删除）时返回错误，不再重试。
func RunInstanceTunnel(ctx context.Context, cfg TunnelConfig) error {
	e, err := enrollInstance(ctx, cfg)
	if err != nil {
		return err
	}
	if e.NodeID != cfg.InstanceID {
		return fmt.Errorf("enrolled as %s, want %s", e.NodeID, cfg.InstanceID)
	}
	cfg.Logger.InfoContext(ctx, "instance tunnel enrolled", "instance_id", cfg.InstanceID, "expires_at", e.Cert.Leaf.NotAfter)
	self := &tunnelv1.InstanceStatus{InstanceId: cfg.InstanceID, State: "running"}
	agent := tunnel.NewAgent(tunnel.AgentConfig{
		Address: cfg.HubAddr, ServerName: cfg.ServerName, CA: e.CA, Certs: tunnel.NewMemoryCertStore(e.Cert),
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
	return agent.Run(ctx)
}

func enrollInstance(ctx context.Context, cfg TunnelConfig) (*tunnel.Enrollment, error) {
	node := &tunnelv1.NodeInfo{Hostname: cfg.InstanceID, AgentVersion: cfg.Version}
	for {
		ectx, cancel := context.WithTimeout(ctx, 30*time.Second)
		e, err := tunnel.Enroll(ectx, cfg.EnrollAddr, cfg.ServerName, cfg.CAFingerprint, cfg.Token, node)
		cancel()
		if err == nil {
			return e, nil
		}
		if code := status.Code(errors.Unwrap(err)); code == codes.PermissionDenied || status.Code(err) == codes.PermissionDenied {
			return nil, fmt.Errorf("instance bootstrap token rejected: %w", err)
		}
		cfg.Logger.WarnContext(ctx, "instance tunnel enrollment failed; retrying", "error", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(enrollRetry):
		}
	}
}

// ignoreControl 处理实例主动隧道收到的控制消息：数据流由隧道 Agent 自己处理；出站策略在 U4 接入，此前只记录。
type ignoreControl struct{ logger *slog.Logger }

func (h ignoreControl) HandleControl(ctx context.Context, msg *tunnelv1.ControlMessage) {
	h.logger.DebugContext(ctx, "ignoring control message on the instance tunnel", "type", fmt.Sprintf("%T", msg.GetPayload()))
}
