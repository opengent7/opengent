package app

import (
	"context"
	"errors"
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
	// Egress 是出站模式：proxy（默认，内部网络 + 出站代理，需求文档 §8.6.7）或 open（本地开发，实例直接出站）。
	Egress string
	// EgressImage 是出站代理镜像；EgressDir 是宿主机上存放策略文件的目录（只读挂载进代理容器）。
	EgressImage string
	EgressDir   string
	// EgressVolume 非空时代理容器挂载该卷（Node Agent 运行在容器中、EgressDir 是同一个卷的挂载点）。
	EgressVolume string
	// HostFirewall 是宿主机侧的补充防线：nftables（出站代理模式下的默认值）或 off。
	HostFirewall string
	// Development 为真时才允许 open 模式。
	Development bool
}

// 出站模式。
const (
	EgressProxy = "proxy"
	EgressOpen  = "open"
)

// 宿主机防火墙模式。
const (
	HostFirewallNftables = "nftables"
	HostFirewallOff      = "off"
)

// RunNode 运行 Node Agent：连接 Tunnel Hub 并保持连接，执行实例操作，直到 ctx 取消。
// Node Agent 退出或重启不影响运行中的实例（容器由 Docker 管理，重连后按标签对账）。
func RunNode(ctx context.Context, opts NodeOptions, logger *slog.Logger) error {
	st, ca, certs, err := nodeagent.Load(opts.StateDir)
	if err != nil {
		return err
	}
	dopts := docker.Options{ReadOnlyRootfs: true, SubnetPool: opts.SubnetPool}
	switch opts.Egress {
	case "", EgressProxy:
		dopts.Egress = &docker.EgressOptions{Image: opts.EgressImage, PolicyDir: opts.EgressDir, PolicyVolume: opts.EgressVolume}
	case EgressOpen:
		if !opts.Development {
			return errors.New("the open egress mode is only for local development (set OPENGENT_NODE_DEV=1); production nodes must use the egress proxy")
		}
		logger.Warn("egress is open: instances can reach any address (development only)")
	default:
		return fmt.Errorf("unknown egress mode %q", opts.Egress)
	}
	prov, err := docker.New(dopts)
	if err != nil {
		return err
	}
	defer func() { _ = prov.Close() }()
	agent := nodeagent.New(prov, version.Version, logger.With("node_id", st.NodeID))
	if dopts.Egress != nil {
		writer := &nodeagent.EgressWriter{Dir: opts.EgressDir, Addr: prov}
		switch opts.HostFirewall {
		case "", HostFirewallNftables:
			pool := opts.SubnetPool
			if !pool.IsValid() {
				pool = docker.DefaultEgressSubnetPool
			}
			writer.Firewall = &nodeagent.HostFirewall{Pool: pool}
			// 启动时先装上默认拒绝（还没有实例与代理的放行对），失败时拒绝启动：缺少补充防线时不应静默运行。
			if err := writer.Firewall.Apply(ctx, nil); err != nil {
				return fmt.Errorf("%w (the node agent needs nft and CAP_NET_ADMIN in the host network namespace; use --host-firewall=off to skip)", err)
			}
		case HostFirewallOff:
			logger.Warn("host firewall is off: only Docker's internal networks isolate instances")
		default:
			return fmt.Errorf("unknown host firewall mode %q", opts.HostFirewall)
		}
		agent.SetEgress(writer)
	}
	tun := tunnel.NewAgent(tunnel.AgentConfig{
		Address: st.HubAddr, ServerName: st.ServerName, CA: ca, Certs: certs,
		Node: agent.NodeInfo, Reconcile: agent.Reconcile, Heartbeat: agent.Heartbeat,
		Handler: agent, Dial: agent.Dial, Logger: logger,
	})
	agent.SetSender(tun)
	if dopts.Egress != nil {
		collector := &nodeagent.BlockCollector{Source: prov, Send: tun.Send, Logger: logger.With("component", "egress-blocks")}
		go collector.Run(ctx)
	}
	usage := &nodeagent.UsageReporter{Source: prov, Send: tun.Send, Logger: logger.With("component", "volume-usage")}
	go usage.Run(ctx)
	logger.Info("node agent started", "node_id", st.NodeID, "target_id", st.TargetID, "hub", st.HubAddr)
	err = tun.Run(ctx)
	agent.Wait()
	return err
}
