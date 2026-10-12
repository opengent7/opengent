package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"

	"github.com/opengent7/opengent/server/internal/nodeagent"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/tunnel"
	"github.com/opengent7/opengent/server/internal/version"
)

// NodeRegistration 是 Node Agent 首次注册的参数（来自安装命令）。
type NodeRegistration struct {
	EnrollAddr    string
	HubAddr       string
	ServerName    string
	CAFingerprint string
	Token         string
	StateDir      string
}

// RegisterNode 用注册令牌换取节点证书，并把身份写入状态目录（需求文档 §8.4.1）。
func RegisterNode(ctx context.Context, r NodeRegistration, logger *slog.Logger) (string, error) {
	prov, err := docker.New(docker.Options{})
	if err != nil {
		return "", err
	}
	defer func() { _ = prov.Close() }()
	agent := nodeagent.New(prov, version.Version, logger)
	e, err := tunnel.Enroll(ctx, r.EnrollAddr, r.ServerName, r.CAFingerprint, r.Token, agent.NodeInfo())
	if err != nil {
		return "", err
	}
	st := nodeagent.State{NodeID: e.NodeID, TargetID: e.TargetID, HubAddr: r.HubAddr, ServerName: r.ServerName}
	if err := nodeagent.Save(r.StateDir, st, e); err != nil {
		return "", fmt.Errorf("save node state: %w", err)
	}
	return e.NodeID, nil
}

// NodeOptions 是 Node Agent 运行参数。
type NodeOptions struct {
	StateDir string
	// SubnetPool 是租户网络的地址池（例如 10.213.0.0/16）；为空时使用 Docker 默认地址池。
	SubnetPool netip.Prefix
}

// RunNode 运行 Node Agent：连接 Tunnel Hub 并保持连接，执行实例操作，直到 ctx 取消。
// Node Agent 退出或重启不影响运行中的实例（容器由 Docker 管理，重连后按标签对账）。
func RunNode(ctx context.Context, opts NodeOptions, logger *slog.Logger) error {
	st, ca, certs, err := nodeagent.Load(opts.StateDir)
	if err != nil {
		return err
	}
	prov, err := docker.New(docker.Options{ReadOnlyRootfs: true, SubnetPool: opts.SubnetPool})
	if err != nil {
		return err
	}
	defer func() { _ = prov.Close() }()
	agent := nodeagent.New(prov, version.Version, logger.With("node_id", st.NodeID))
	tun := tunnel.NewAgent(tunnel.AgentConfig{
		Address: st.HubAddr, ServerName: st.ServerName, CA: ca, Certs: certs,
		Node: agent.NodeInfo, Reconcile: agent.Reconcile, Heartbeat: agent.Heartbeat,
		Handler: agent, Dial: agent.Dial, Logger: logger,
	})
	agent.SetSender(tun)
	logger.Info("node agent started", "node_id", st.NodeID, "target_id", st.TargetID, "hub", st.HubAddr)
	err = tun.Run(ctx)
	agent.Wait()
	return err
}
