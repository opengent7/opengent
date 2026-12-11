package nodeapp

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"path/filepath"
	"time"

	"github.com/opengent7/opengent/server/internal/nodeagent"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/provider/systemd"
	"github.com/opengent7/opengent/server/internal/tunnel"
	"github.com/opengent7/opengent/server/internal/version"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type NodeRegistration struct {
	EnrollAddr    string
	HubAddr       string
	ServerName    string
	CAFingerprint string
	Token         string
	StateDir      string
	Mode          string
	DataDir       string
}

func RegisterNode(ctx context.Context, r NodeRegistration, logger *slog.Logger) (string, error) {
	var prov interface {
		nodeagent.Provider
		Close() error
	}
	var err error
	switch r.Mode {
	case "", ModeDocker:
		prov, err = docker.New(docker.Options{})
	case ModeSSH:
		prov, err = systemd.New(systemd.Options{DataDir: r.DataDir})
	default:
		err = fmt.Errorf("unknown node mode %q", r.Mode)
	}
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

type NodeOptions struct {
	StateDir                   string
	SubnetPool                 netip.Prefix
	Egress                     string
	EgressImage                string
	EgressDir                  string
	EgressVolume               string
	HostFirewall               string
	Development                bool
	Mode                       string
	DataDir                    string
	InsecureRegistries         []string
	BuildKitImage              string
	TrivyImage                 string
	Scope                      string
	AgentPackageDir            string
	AgentPackageVolume         string
	AgentPackageConnectTimeout time.Duration
	AgentPackageHeaderTimeout  time.Duration
	AgentPackageReverify       bool
}

func newPackageCache(dir string, opts NodeOptions, logger *slog.Logger) *nodeagent.PackageCache {
	return &nodeagent.PackageCache{
		Dir: dir, Logger: logger.With("component", "agent-packages"),
		ConnectTimeout: opts.AgentPackageConnectTimeout, HeaderTimeout: opts.AgentPackageHeaderTimeout,
		Reverify: opts.AgentPackageReverify,
	}
}

const agentPackageCacheIdle = 7 * 24 * time.Hour

const (
	ModeDocker = "docker"
	ModeSSH    = "ssh"
)

const (
	EgressProxy = "proxy"
	EgressOpen  = "open"
)

const (
	HostFirewallNftables = "nftables"
	HostFirewallOff      = "off"
)

// 路由实例网络模式下先恢复宿主机防火墙，再连接控制面对账恢复实例。
func RunNode(ctx context.Context, opts NodeOptions, logger *slog.Logger) error {
	st, ca, certs, err := nodeagent.Load(opts.StateDir)
	if err != nil {
		return err
	}
	switch opts.Mode {
	case "", ModeDocker:
	case ModeSSH:
		return runSSHNode(ctx, opts, st, ca, certs, logger)
	default:
		return fmt.Errorf("unknown node mode %q", opts.Mode)
	}
	pkgDir := opts.AgentPackageDir
	if pkgDir == "" {
		pkgDir = filepath.Join(opts.StateDir, "agent-packages")
	}
	dopts := docker.Options{
		ReadOnlyRootfs: true, SubnetPool: opts.SubnetPool, Scope: opts.Scope,
		AgentPackageDir: pkgDir, AgentPackageVolume: opts.AgentPackageVolume,
	}
	var firewall *nodeagent.HostFirewall
	switch opts.Egress {
	case "", EgressProxy:
		dopts.Egress = &docker.EgressOptions{Image: opts.EgressImage, PolicyDir: opts.EgressDir, PolicyVolume: opts.EgressVolume}
		switch opts.HostFirewall {
		case "", HostFirewallNftables:
			pool := opts.SubnetPool
			if !pool.IsValid() {
				pool = docker.DefaultEgressSubnetPool
			}
			firewall = &nodeagent.HostFirewall{Pool: pool}
			dopts.Egress.Routed = true
		case HostFirewallOff:
			logger.Warn("host firewall is off: only Docker's internal networks isolate instances")
		default:
			return fmt.Errorf("unknown host firewall mode %q", opts.HostFirewall)
		}
	case EgressOpen:
		if !opts.Development {
			return errors.New("the open egress mode is only for local development (set OPENGENT_NODE_DEV=1); production nodes must use the egress proxy")
		}
		logger.Warn("egress is open: instances can reach any address (development only)")
	default:
		return fmt.Errorf("unknown egress mode %q", opts.Egress)
	}
	// 须在初始化 Provider 或建网前于同一 nft 事务内对旧池路由网络恢复默认拒绝。
	inspector, err := docker.New(docker.Options{})
	if err != nil {
		return err
	}
	routedSubnets, err := inspector.RoutedEgressSubnets(ctx)
	if err != nil {
		logger.ErrorContext(ctx, "enumerate routed instance networks; refusing to guess emergency-stop targets", "error", err)
		_ = inspector.Close()
		return fmt.Errorf("enumerate routed instance networks: %w", err)
	}
	if firewall != nil {
		// Docker 不支持路由模式时先退出，避免残留默认拒绝表阻断后续改用 host-firewall=off 的 internal 网络。
		if err := inspector.CheckRoutedEgressSupport(); err != nil {
			_ = inspector.Close()
			return err
		}
		firewall.Pools = routedSubnets
		if err := firewall.Apply(ctx, nil); err != nil {
			logger.ErrorContext(ctx, "initialize host firewall", "error", err)
			containErr := containRoutedInstances(ctx, inspector, logger)
			_ = inspector.Close()
			return errors.Join(
				fmt.Errorf("%w (the node agent needs nft and CAP_NET_ADMIN in the host network namespace)", err),
				containErr,
			)
		}
	} else if len(routedSubnets) > 0 {
		// 禁止在残留路由实例网络时切到 off/open：先恢复默认拒绝再拒绝启动，不改动任何 Docker 资源。
		emergency := &nodeagent.HostFirewall{Pools: routedSubnets}
		if err := emergency.Apply(ctx, nil); err != nil {
			logger.ErrorContext(ctx, "protect existing routed instance networks", "error", err)
			containErr := containRoutedInstances(ctx, inspector, logger)
			_ = inspector.Close()
			return errors.Join(fmt.Errorf("protect existing routed instance networks: %w", err), containErr)
		}
		_ = inspector.Close()
		return errors.New("existing routed instance networks require the nftables host firewall; stop and migrate those instances before disabling it")
	} else {
		// 无路由网络时移除残留 nft 表，否则其整池默认拒绝会阻断 internal 网络中实例访问出站代理。
		if err := (&nodeagent.HostFirewall{}).Remove(ctx); err != nil {
			logger.WarnContext(ctx, "remove leftover host firewall table", "error", err)
		} else {
			logger.InfoContext(ctx, "no routed instance networks; host firewall table removed if present")
		}
	}
	_ = inspector.Close()
	prov, err := docker.New(dopts)
	if err != nil {
		return err
	}
	defer func() { _ = prov.Close() }()
	if err := prov.ValidateEgressNetworkMode(ctx); err != nil {
		return err
	}
	agent := nodeagent.New(prov, version.Version, logger.With("node_id", st.NodeID))
	var ensureGate *nodeagent.EnsureGate
	if firewall != nil {
		ensureGate = nodeagent.NewEnsureGate(firewall.Ensure)
		agent.SetEnsureGate(ensureGate)
		prov.SetStartBarrier(ensureGate.Run)
	}
	var collector *nodeagent.BlockCollector
	if dopts.Egress != nil {
		writer := &nodeagent.EgressWriter{Dir: opts.EgressDir, Addr: prov, Firewall: firewall}
		agent.SetEgress(writer)
		collector = &nodeagent.BlockCollector{
			Source: prov, Firewall: firewall, Logger: logger.With("component", "egress-blocks"),
			OnFirewallHealth: agent.ReportFirewallHealth,
			OnFirewallFailure: func(ctx context.Context, _ error) error {
				if ensureGate != nil {
					return ensureGate.Exclusive(func() error { return containRoutedInstances(ctx, prov, logger) })
				}
				return containRoutedInstances(ctx, prov, logger)
			},
		}
		if firewall != nil {
			agent.SetFirewallHealth(collector.FirewallHealth)
		} else {
			// internal 网络无宿主机路由需防护；仅在网络校验通过后显式上报，旧版未上报回调仍为 unknown。
			agent.SetFirewallHealth(hostFirewallNotRequiredHealth)
		}
	} else if firewall == nil {
		// open 模式已过开发开关与无路由网络校验，标记调度门禁满足（不表示装有 nftables）。
		agent.SetFirewallHealth(hostFirewallNotRequiredHealth)
	}
	agent.SetBuilder(nodeagent.BuildOptions{
		Builder: prov, WorkDir: filepath.Join(opts.StateDir, "image-builds"), BuildKitImage: opts.BuildKitImage,
		Scanner: prov, TrivyImage: opts.TrivyImage,
	})
	agent.CleanupOrphanBuilds(ctx)
	agent.SetStateDir(opts.StateDir)
	tun := tunnel.NewAgent(tunnel.AgentConfig{
		Address: st.HubAddr, ServerName: st.ServerName, CA: ca, Certs: certs,
		Node: agent.NodeInfo, NodeRefresh: tunnel.DefaultNodeRefresh, Reconcile: agent.Reconcile, ReconcileGuard: agent.ReconcileGuard(), Heartbeat: agent.Heartbeat,
		Handler: agent, Dial: agent.Dial, OnConnected: agent.OnConnected, Logger: logger,
	})
	agent.SetSender(tun)
	if collector != nil {
		collector.Send = tun.Send
		go collector.Run(ctx)
	}
	usage := &nodeagent.UsageReporter{Source: prov, Send: tun.Send, Logger: logger.With("component", "volume-usage")}
	go usage.Run(ctx)
	agent.SetImageGC(func(p nodeagent.ImageGCPolicy) {
		prov.SetImageCachePolicy(docker.ImageCachePolicy{MaxBytes: p.MaxCacheBytes, MinIdle: p.MinIdle, MaxIdle: p.MaxIdle})
	})
	images := &nodeagent.ImageReclaimer{Source: prov, Logger: logger.With("component", "image-gc")}
	go images.Run(ctx)
	packages := newPackageCache(pkgDir, opts, logger)
	agent.SetPackageCache(packages)
	go runPackageCacheSweep(ctx, packages, prov, logger)
	logger.Info("node agent started", "node_id", st.NodeID, "target_id", st.TargetID, "hub", st.HubAddr)
	err = tun.Run(ctx)
	agent.Wait()
	return err
}

func hostFirewallNotRequiredHealth() nodeagent.FirewallHealth {
	return nodeagent.FirewallHealth{Healthy: true, TransitionSequence: 1}
}

type routedInstanceStopper interface {
	StopRoutedInstances(ctx context.Context) (int, error)
}

func containRoutedInstances(ctx context.Context, stopper routedInstanceStopper, logger *slog.Logger) error {
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	stopped, err := stopper.StopRoutedInstances(stopCtx)
	if stopped > 0 {
		logger.ErrorContext(ctx, "stopped routed instances after host firewall failure", "instances", stopped)
	}
	return err
}

func runSSHNode(ctx context.Context, opts NodeOptions, st nodeagent.State, ca *x509.Certificate, certs tunnel.CertStore, logger *slog.Logger) error {
	if opts.Egress == EgressOpen {
		return errors.New("ssh mode always enforces egress rules (instances run in isolated network namespaces); --egress=open is not supported")
	}
	hostEgress := systemd.NewHostEgress(logger.With("component", "egress"))
	// 默认与展平 rootfs 同放 runtimes/ 下，复用 SELinux bin_t 上下文以允许实例执行其中 CLI。
	pkgDir := opts.AgentPackageDir
	if pkgDir == "" {
		dataDir := opts.DataDir
		if dataDir == "" {
			dataDir = "/var/lib/opengent"
		}
		pkgDir = filepath.Join(dataDir, "runtimes", ".agent-packages")
	}
	prov, err := systemd.New(systemd.Options{
		DataDir: opts.DataDir, InsecureRegistries: opts.InsecureRegistries, CreateUsers: true, Egress: hostEgress,
		AgentPackageDir: pkgDir,
	})
	if err != nil {
		return err
	}
	if err := prov.RestoreEgress(); err != nil {
		logger.WarnContext(ctx, "restore egress entries of existing instances", "error", err)
	}
	writer := &nodeagent.EgressWriter{Dir: opts.EgressDir, Addr: prov}
	// 控制面下发首份策略前先写空策略（全拒绝），避免代理反复报文件不存在。
	if _, err := writer.Render(ctx, &tunnelv1.EgressPolicy{}); err != nil {
		return fmt.Errorf("write the initial egress policy: %w", err)
	}
	go hostEgress.Watch(ctx, filepath.Join(opts.EgressDir, "policy.json"))
	agent := nodeagent.New(prov, version.Version, logger.With("node_id", st.NodeID))
	agent.SetStateDir(opts.StateDir)
	agent.SetEgress(writer)
	agent.SetFirewallHealth(hostFirewallNotRequiredHealth)
	tun := tunnel.NewAgent(tunnel.AgentConfig{
		Address: st.HubAddr, ServerName: st.ServerName, CA: ca, Certs: certs,
		Node: agent.NodeInfo, NodeRefresh: tunnel.DefaultNodeRefresh, Reconcile: agent.Reconcile, ReconcileGuard: agent.ReconcileGuard(), Heartbeat: agent.Heartbeat,
		Handler: agent, Dial: agent.Dial, OnConnected: agent.OnConnected, Logger: logger,
	})
	agent.SetSender(tun)
	collector := &nodeagent.BlockCollector{Source: hostEgress, Send: tun.Send, Logger: logger.With("component", "egress-blocks")}
	go collector.Run(ctx)
	usage := &nodeagent.UsageReporter{Source: prov, Send: tun.Send, Logger: logger.With("component", "volume-usage")}
	go usage.Run(ctx)
	agent.SetImageGC(func(p nodeagent.ImageGCPolicy) { prov.SetRootfsUnreferencedTTL(p.RootfsTTL) })
	images := &nodeagent.ImageReclaimer{Source: prov, Logger: logger.With("component", "image-gc")}
	go images.Run(ctx)
	packages := newPackageCache(pkgDir, opts, logger)
	agent.SetPackageCache(packages)
	go runPackageCacheSweep(ctx, packages, prov, logger)
	logger.Info("node agent started", "mode", ModeSSH, "node_id", st.NodeID, "target_id", st.TargetID, "hub", st.HubAddr)
	err = tun.Run(ctx)
	agent.Wait()
	return err
}

type packagesInUse interface {
	AgentPackagesInUse(ctx context.Context) (map[string]bool, error)
}

func runPackageCacheSweep(ctx context.Context, cache *nodeagent.PackageCache, prov packagesInUse, logger *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		lctx, cancel := context.WithTimeout(ctx, reconcileListTimeout)
		inUse, err := prov.AgentPackagesInUse(lctx)
		cancel()
		if err != nil {
			logger.WarnContext(ctx, "list agent packages in use", "error", err)
			continue
		}
		if removed := cache.Sweep(inUse, agentPackageCacheIdle, time.Now()); len(removed) > 0 {
			logger.InfoContext(ctx, "removed unused agent packages from the node cache", "count", len(removed))
		}
	}
}

const reconcileListTimeout = 30 * time.Second
