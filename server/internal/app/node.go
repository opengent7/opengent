package app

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

// NodeRegistration 是 Node Agent 首次注册的参数（来自安装命令）。
type NodeRegistration struct {
	EnrollAddr    string
	HubAddr       string
	ServerName    string
	CAFingerprint string
	Token         string
	StateDir      string
	// Mode 是实例实现（docker / ssh），注册时上报对应的节点能力。
	Mode    string
	DataDir string
}

// RegisterNode 用注册令牌换取节点证书，并把身份写入状态目录（需求文档 §8.4.1）。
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

// NodeOptions 是 Node Agent 运行参数。
type NodeOptions struct {
	StateDir string
	// SubnetPool 是租户网络的地址池（例如 10.213.0.0/16）；为空时使用 Docker 默认地址池。
	SubnetPool netip.Prefix
	// Egress 是出站模式：proxy（默认，隔离网络 + 出站代理，需求文档 §8.6.7）或 open（本地开发，实例直接出站）。
	Egress string
	// EgressImage 是出站代理镜像；EgressDir 是宿主机上存放策略文件的目录（只读挂载进代理容器）。
	EgressImage string
	EgressDir   string
	// EgressVolume 非空时代理容器挂载该卷（Node Agent 运行在容器中、EgressDir 是同一个卷的挂载点）。
	EgressVolume string
	// HostFirewall 是路由实例网络的主隔离边界：nftables（出站代理模式下的默认值）或 off（改用 internal 网络）。
	HostFirewall string
	// Development 为真时才允许 open 模式。
	Development bool
	// Mode 是实例实现：docker（默认）或 ssh（D-065）。DataDir 与 InsecureRegistries 只用于 ssh 模式。
	Mode               string
	DataDir            string
	InsecureRegistries []string
	// BuildKitImage 覆盖构建机使用的 rootless BuildKit 镜像（自定义镜像 CI3）。
	BuildKitImage string
	// TrivyImage 覆盖构建机扫描使用的 Trivy 镜像（自定义镜像 CI4）。
	TrivyImage string
	// Scope 是 Docker 模式下本节点资源的作用域标签（docker.Options.Scope）。
	Scope string
	// AgentPackageDir 与 AgentPackageVolume 是 Agent 制品的节点缓存（PRD §9.7）；目录为空时为 <StateDir>/agent-packages。
	AgentPackageDir    string
	AgentPackageVolume string
	// AgentPackageConnectTimeout 与 AgentPackageHeaderTimeout 是节点下载制品的连接与响应头超时（第 272 项）；零值取默认值。
	AgentPackageConnectTimeout time.Duration
	AgentPackageHeaderTimeout  time.Duration
	// AgentPackageReverify 让节点每次复用缓存中的制品前重新校验目录摘要（第 266 项，默认关）。
	AgentPackageReverify bool
}

// newPackageCache 创建 Agent 制品的节点缓存。
func newPackageCache(dir string, opts NodeOptions, logger *slog.Logger) *nodeagent.PackageCache {
	return &nodeagent.PackageCache{
		Dir: dir, Logger: logger.With("component", "agent-packages"),
		ConnectTimeout: opts.AgentPackageConnectTimeout, HeaderTimeout: opts.AgentPackageHeaderTimeout,
		Reverify: opts.AgentPackageReverify,
	}
}

// agentPackageCacheIdle 是节点缓存中制品的回收期限：没有容器引用且这么久没有使用（待确认第 251 项）。
const agentPackageCacheIdle = 7 * 24 * time.Hour

// Node Agent 的实例实现。
const (
	// ModeDocker 选择以 Docker 容器运行实例的节点模式。
	ModeDocker = "docker"
	// ModeSSH 选择以 systemd 单元运行实例的节点模式。
	ModeSSH = "ssh"
)

// 出站模式。
const (
	// EgressProxy 要求实例经平台代理访问外部网络。
	EgressProxy = "proxy"
	// EgressOpen 仅在显式开发模式下允许实例直接出站。
	EgressOpen = "open"
)

// 宿主机防火墙模式。
const (
	// HostFirewallNftables 使用宿主机 nftables 隔离路由实例网络。
	HostFirewallNftables = "nftables"
	// HostFirewallOff 使用 Docker internal 网络而不配置宿主机防火墙。
	HostFirewallOff = "off"
)

// RunNode 运行 Node Agent：连接 Tunnel Hub 并保持连接，执行实例操作，直到 ctx 取消。
// 使用路由实例网络时，Node Agent 会先恢复宿主机防火墙，再由控制面对账恢复期望运行的实例。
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
	// 这里只创建 Docker client 并只读枚举网络。旧版地址池中的路由网络也必须在同一次 nft 事务中
	// 恢复默认拒绝，之后才能初始化实际 Provider 或执行任何网络/实例创建、启动操作。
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
		// Docker 版本不支持路由模式时先退出，不能装好默认拒绝的表再退出：留下的表会挡住随后改用
		// host-firewall=off 的 internal 网络。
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
		// host-firewall=off 或开放模式不能继承仍有默认路由的旧实例。先恢复默认拒绝再拒绝启动；
		// 原有成功规则在 Apply 失败时保持不变，不修改任何 Docker 资源。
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
		// 没有路由实例网络时不需要宿主机防火墙。之前 nftables 模式或上面的应急保护留下的表对整个地址池
		// 默认拒绝，会挡住 internal 网络中实例与出站代理的通信，因此删除它；没有 nft 时只记录。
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
			// Internal-only instance networks have no host route to protect. This
			// explicit snapshot is installed only after network validation above;
			// a missing callback from an old or misconfigured Agent remains unknown.
			agent.SetFirewallHealth(hostFirewallNotRequiredHealth)
		}
	} else if firewall == nil {
		// EgressOpen reaches here only after the explicit Development check and
		// the routed-network safety check above. Report that the scheduling gate
		// is satisfied; this does not claim that nftables is installed.
		agent.SetFirewallHealth(hostFirewallNotRequiredHealth)
	}
	// Docker 节点都能执行自定义镜像构建（CI3）；控制面只把构建派发给构建机角色（或兼作构建机）的目标上的节点。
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
	// 不再使用的租户镜像（自定义镜像构建产物）按 LRU 回收（CI5）；阈值由控制面的节点设置下发（第 78 项）。
	agent.SetImageGC(func(p nodeagent.ImageGCPolicy) {
		prov.SetImageCachePolicy(docker.ImageCachePolicy{MaxBytes: p.MaxCacheBytes, MinIdle: p.MinIdle, MaxIdle: p.MaxIdle})
	})
	images := &nodeagent.ImageReclaimer{Source: prov, Logger: logger.With("component", "image-gc")}
	go images.Run(ctx)
	// Agent 制品的节点缓存（PRD §9.7）：每小时回收没有容器引用、7 天未使用的制品。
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

// runSSHNode 运行 ssh 模式的 Node Agent（M4 S2、S3，D-065）：实例是 systemd 单元，各自在只有回环接口的网络命名空间中；
// 出站只经 Node Agent 在其中提供的入口，按控制面下发的规则转发（与 Docker 目标的出站代理同一份代码）。
func runSSHNode(ctx context.Context, opts NodeOptions, st nodeagent.State, ca *x509.Certificate, certs tunnel.CertStore, logger *slog.Logger) error {
	if opts.Egress == EgressOpen {
		return errors.New("ssh mode always enforces egress rules (instances run in isolated network namespaces); --egress=open is not supported")
	}
	hostEgress := systemd.NewHostEgress(logger.With("component", "egress"))
	// Agent 制品的节点缓存（PRD §9.7）：默认与展平的 rootfs 同在 runtimes/ 下（SELinux bin_t，实例能执行其中的 CLI）。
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
	// 控制面下发第一份策略之前没有策略文件：先写入空策略（全部拒绝），避免反复记录找不到文件。
	if _, err := writer.Render(ctx, &tunnelv1.EgressPolicy{}); err != nil {
		return fmt.Errorf("write the initial egress policy: %w", err)
	}
	go hostEgress.Watch(ctx, filepath.Join(opts.EgressDir, "policy.json"))
	agent := nodeagent.New(prov, version.Version, logger.With("node_id", st.NodeID))
	agent.SetStateDir(opts.StateDir)
	agent.SetEgress(writer)
	// 隔离边界是每个实例的网络命名空间，不依赖宿主机防火墙。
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
	// 不再被实例单元引用的展平 rootfs 满 24 小时（平台设置可修改，第 78 项）后删除（CI5）。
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

// packagesInUse 列出实例仍在使用的 Agent 制品（*docker.Provider、*systemd.Provider 满足）。
type packagesInUse interface {
	AgentPackagesInUse(ctx context.Context) (map[string]bool, error)
}

// runPackageCacheSweep 每小时回收节点缓存中不再使用的 Agent 制品，直到 ctx 取消。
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

// reconcileListTimeout 限制列出实例的时间。
const reconcileListTimeout = 30 * time.Second
