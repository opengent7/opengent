package docker

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
	"github.com/moby/moby/client/pkg/versions"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/provider"
)

const (
	LabelManaged  = "opengent.managed"
	LabelInstance = "opengent.instance_id"
	LabelTenant   = "opengent.tenant_id"
	LabelSpecHash = "opengent.spec_hash"
	LabelScope    = "opengent.scope"
)

const (
	StateRunning = "running"
	StateStopped = "stopped"
	StateMissing = "missing"
)

var ErrNotFound = errors.New("instance not found")

var errRoutedIPv6 = errors.New("routed instance network has IPv6 enabled")

const bridgeMasqueradeOption = "com.docker.network.bridge.enable_ip_masquerade"

// Docker Engine 首次支持 EndpointSettings.GwPriority 的版本；更低版本可能把实例网络误选为代理默认路由。
const gatewayPriorityAPIVersion = "1.48"

type Spec struct {
	InstanceID     string
	TenantID       string
	Image          string
	CPUMillis      int64
	MemoryBytes    int64
	SandboxRuntime string
	Env            map[string]string
	Cmd            []string
	DNS            []netip.Addr
	// 短期拉取令牌，仅用于本次 ImagePull，不得写日志或落盘。
	RegistryToken string
	AgentPackages []AgentPackageMount `json:",omitempty"`
	// 仅 SSH 节点使用：制品挂载点越出 rootfs 时令 Ensure 失败而非跳过。
	AgentPackagesStrict bool `json:"-"`
}

func withEgress(spec Spec, proxy netip.Addr) Spec {
	env := make(map[string]string, len(spec.Env)+1)
	for k, v := range spec.Env {
		env[k] = v
	}
	env["OPENGENT_EGRESS_PROXY"] = "http://" + proxy.String() + ":3128"
	spec.Env = env
	spec.DNS = []netip.Addr{proxy}
	return spec
}

// gVisor 看不到 Docker 内嵌 DNS（127.0.0.11）转发规则，须只读挂载指向出站代理的 resolv.conf。
func resolvPath(policyDir, instanceID string) string {
	return filepath.Join(policyDir, "resolv", instanceID+".conf")
}

func needsOwnResolvConf(spec Spec) bool { return spec.SandboxRuntime == "runsc" }

func (p *Provider) writeResolvConf(spec Spec, proxy netip.Addr) error {
	if !needsOwnResolvConf(spec) || p.opts.Egress == nil || p.opts.Egress.PolicyDir == "" {
		return nil
	}
	path := resolvPath(p.opts.Egress.PolicyDir, spec.InstanceID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // 代理与实例需要读取
		return fmt.Errorf("create resolv.conf dir: %w", err)
	}
	content := "nameserver " + proxy.String() + "\noptions ndots:0\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil { //nolint:gosec // 实例内的非 root 用户需要读取
		return fmt.Errorf("write resolv.conf of %s: %w", spec.InstanceID, err)
	}
	return nil
}

func (p *Provider) resolvMounts(spec Spec) []mount.Mount {
	if !needsOwnResolvConf(spec) || p.opts.Egress == nil || p.opts.Egress.PolicyDir == "" || len(spec.DNS) == 0 {
		return nil
	}
	if v := p.opts.Egress.PolicyVolume; v != "" {
		return []mount.Mount{{
			Type: mount.TypeVolume, Source: v, Target: "/etc/resolv.conf", ReadOnly: true,
			VolumeOptions: &mount.VolumeOptions{Subpath: "resolv/" + spec.InstanceID + ".conf", NoCopy: true},
		}}
	}
	return []mount.Mount{{Type: mount.TypeBind, Source: resolvPath(p.opts.Egress.PolicyDir, spec.InstanceID), Target: "/etc/resolv.conf", ReadOnly: true}}
}

type Status struct {
	InstanceID string
	State      string
	Detail     string
	// 取不可变 Container.ID（不含会随 unless-stopped 自重启变化的 StartedAt），用于识别容器重建代次。
	RuntimeToken string
}

type Options struct {
	PidsLimit      int64
	ReadOnlyRootfs bool
	StopGrace      time.Duration
	SubnetPool     netip.Prefix
	Egress         *EgressOptions
	// 隔离同主机多部署资源与代理接入，但宿主机防火墙与应急停止仍覆盖全部托管网络。
	Scope              string
	AgentPackageDir    string
	AgentPackageVolume string
}

type EgressOptions struct {
	Image        string
	PolicyDir    string
	PolicyVolume string
	// 必须配合先安装的宿主机默认拒绝防火墙使用；启用后禁用容器自动重启。
	Routed bool
}

const (
	// 不用 og- 前缀避免与实例资源混淆；仅管理带 LabelEgress 标签的容器。
	egressContainer  = "opengent-egress"
	egressOutNetwork = "opengent-egress-out"
	// 实例网络 /28 布局：网关 .1，实例占前半段 /29，代理固定 .14。
	instanceSubnetBits = 28
	egressHost         = 14
	tenantSubnetBits   = 24
	LabelEgress        = "opengent.egress"
)

var DefaultEgressSubnetPool = netip.MustParsePrefix("10.213.0.0/16")

type Provider struct {
	cli              *client.Client
	opts             Options
	egressMu         sync.Mutex
	egressReconciled bool
	startBarrier     func(context.Context, func() error) error
	// 宿主机内核无 IPv6 协议栈（如 ipv6.disable=1）时跳过 net.ipv6.* sysctl，否则容器创建失败。
	kernelWithoutIPv6 bool
	imageUse          imageUse
	imagePulls        singleflight.Group
	imagePolicy       atomic.Pointer[ImageCachePolicy]
	imageFilter       func(refs []string) bool
}

func New(opts Options) (*Provider, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("docker client: %w", err)
	}
	if opts.PidsLimit <= 0 {
		opts.PidsLimit = 4096
	}
	if opts.StopGrace <= 0 {
		opts.StopGrace = 30 * time.Second
	}
	if opts.Egress != nil {
		if opts.Egress.Image == "" || (opts.Egress.PolicyDir == "" && opts.Egress.PolicyVolume == "") {
			return nil, errors.New("egress image and policy directory (or volume) are required")
		}
		if !opts.SubnetPool.IsValid() {
			opts.SubnetPool = DefaultEgressSubnetPool
		}
	}
	return &Provider{cli: cli, opts: opts, kernelWithoutIPv6: kernelWithoutIPv6(ipv6ProcDir), imageUse: imageUse{started: time.Now()}}, nil
}

// 仅在内核加载 IPv6 协议栈时存在；sysctl 禁用时目录仍在。
const ipv6ProcDir = "/proc/sys/net/ipv6"

// 仅 Linux 本机可探测宿主机内核；非 Linux（如 Docker Desktop）保持设置 IPv6 sysctl。
func kernelWithoutIPv6(procDir string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	_, err := os.Stat(procDir)
	return errors.Is(err, fs.ErrNotExist)
}

func (p *Provider) Close() error { return p.cli.Close() }

// 仅包裹 ContainerStart，将最终防火墙检查与启动同故障隔离串行化（不含拉镜像与建容器）。
func (p *Provider) SetStartBarrier(barrier func(context.Context, func() error) error) {
	p.startBarrier = barrier
}

func containerName(id string) string { return "og-" + id }
func homeVolume(id string) string    { return "og-" + id + "-home" }
func workVolume(id string) string    { return "og-" + id + "-workspace" }

// 出站代理模式下每实例独立网络：Docker 的 icc=false 会一并阻断实例到代理的流量。
func (p *Provider) instanceNetwork(instanceID, tenantID string) string {
	if p.opts.Egress != nil {
		return "og-" + instanceID + "-net"
	}
	return "og-" + tenantID
}

func managedBridgeNetworkOptions(labels map[string]string) client.NetworkCreateOptions {
	enableIPv4, enableIPv6 := true, false
	return client.NetworkCreateOptions{
		Driver: "bridge", Labels: labels, EnableIPv4: &enableIPv4, EnableIPv6: &enableIPv6,
	}
}

func disableBridgeMasquerade(opts *client.NetworkCreateOptions) {
	if opts.Options == nil {
		opts.Options = map[string]string{}
	}
	opts.Options[bridgeMasqueradeOption] = "false"
}

func bridgeMasqueradeDisabled(options map[string]string) bool {
	return strings.EqualFold(strings.TrimSpace(options[bridgeMasqueradeOption]), "false")
}

func routedIPv6Sysctls() map[string]string {
	return map[string]string{
		"net.ipv6.conf.all.disable_ipv6":     "1",
		"net.ipv6.conf.default.disable_ipv6": "1",
	}
}

func (p *Provider) Ensure(ctx context.Context, spec Spec) error {
	_, err := p.EnsureWithID(ctx, spec)
	return err
}

func (p *Provider) EnsureWithID(ctx context.Context, spec Spec) (string, error) {
	if spec.InstanceID == "" || spec.TenantID == "" || spec.Image == "" {
		return "", errors.New("instance id, tenant id and image are required")
	}
	egressIP, err := p.ensureNetwork(ctx, spec.InstanceID, spec.TenantID)
	if err != nil {
		return "", err
	}
	prep, prepCtx := errgroup.WithContext(ctx)
	for _, v := range []string{homeVolume(spec.InstanceID), workVolume(spec.InstanceID)} {
		vol := v
		prep.Go(func() error { return p.ensureVolume(prepCtx, vol, spec) })
	}
	prep.Go(func() error { return p.ensureImage(prepCtx, spec.Image, spec.RegistryToken) })
	if err := prep.Wait(); err != nil {
		return "", err
	}
	if egressIP.IsValid() {
		spec = withEgress(spec, egressIP)
		if err := p.writeResolvConf(spec, egressIP); err != nil {
			return "", err
		}
	}
	hash := specHash(spec)
	name := containerName(spec.InstanceID)
	insp, err := p.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	var containerID string
	switch {
	case errdefs.IsNotFound(err):
		cid, cerr := p.create(ctx, spec, hash)
		if cerr != nil {
			return "", cerr
		}
		containerID = cid
	case err != nil:
		return "", fmt.Errorf("inspect %s: %w", name, err)
	case insp.Container.Config.Labels[LabelSpecHash] != hash:
		if _, err := p.cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return "", fmt.Errorf("remove outdated %s: %w", name, err)
		}
		cid, cerr := p.create(ctx, spec, hash)
		if cerr != nil {
			return "", cerr
		}
		containerID = cid
	case insp.Container.State != nil && insp.Container.State.Running:
		return insp.Container.ID, nil
	default:
		containerID = insp.Container.ID
	}
	target := containerID
	if target == "" {
		target = name
	}
	if err := p.startContainer(ctx, target); err != nil {
		return "", fmt.Errorf("start %s: %w", name, err)
	}
	return containerID, nil
}

func (p *Provider) create(ctx context.Context, spec Spec, hash string) (string, error) {
	env := make([]string, 0, len(spec.Env))
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	labels := p.scoped(map[string]string{
		LabelManaged: "true", LabelInstance: spec.InstanceID, LabelTenant: spec.TenantID, LabelSpecHash: hash,
	})
	if l := agentPackagesLabel(spec); l != "" {
		labels[LabelAgentPackages] = l
	}
	pids := p.opts.PidsLimit
	restartPolicy := container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}
	var sysctls map[string]string
	if p.opts.Egress != nil && p.opts.Egress.Routed {
		// 禁止自动重启：宿主机重启时 nftables 可能未就绪，须由 Node Agent 确认防火墙后拉起。
		restartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
		if !p.kernelWithoutIPv6 {
			sysctls = routedIPv6Sysctls()
		}
	}
	host := &container.HostConfig{
		RestartPolicy:  restartPolicy,
		CapDrop:        []string{"ALL"},
		CapAdd:         []string{"SETUID", "SETGID"},
		SecurityOpt:    []string{"no-new-privileges"},
		Sysctls:        sysctls,
		ReadonlyRootfs: p.opts.ReadOnlyRootfs,
		Tmpfs: map[string]string{ //nolint:gosec // 挂载点路径，不是凭据
			"/tmp": "rw,nosuid,nodev,size=1g", "/run": "rw,nosuid,nodev,size=64m,mode=0755",
			"/var/lib/opengent-runtime": "rw,nosuid,nodev,noexec,size=16m,uid=10002,gid=10002,mode=0700",
			"/run/opengent/secrets":     "rw,nosuid,nodev,noexec,size=4m,uid=10001,gid=10001,mode=0700",
		},
		Mounts: append(append([]mount.Mount{
			{Type: mount.TypeVolume, Source: homeVolume(spec.InstanceID), Target: "/home/agent"},
			{Type: mount.TypeVolume, Source: workVolume(spec.InstanceID), Target: "/workspace"},
		}, p.resolvMounts(spec)...), p.agentPackageMounts(spec)...),
		Resources: container.Resources{
			NanoCPUs: spec.CPUMillis * 1_000_000, Memory: spec.MemoryBytes, PidsLimit: &pids,
		},
		Runtime:     spec.SandboxRuntime,
		NetworkMode: container.NetworkMode(p.instanceNetwork(spec.InstanceID, spec.TenantID)),
		DNS:         spec.DNS,
	}
	res, err := p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:       containerName(spec.InstanceID),
		Config:     &container.Config{Image: spec.Image, Cmd: spec.Cmd, Env: env, Labels: labels, Hostname: spec.InstanceID},
		HostConfig: host,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			p.instanceNetwork(spec.InstanceID, spec.TenantID): {},
		}},
	})
	if err != nil {
		return "", fmt.Errorf("create %s: %w", containerName(spec.InstanceID), err)
	}
	return res.ID, nil
}

func (p *Provider) ensureNetwork(ctx context.Context, instanceID, tenantID string) (netip.Addr, error) {
	name := p.instanceNetwork(instanceID, tenantID)
	if insp, err := p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{}); err == nil {
		if err := p.requireRoutedGatewayPriority(); err != nil {
			return netip.Addr{}, err
		}
		migrated, err := p.ensureNetworkMode(ctx, instanceID, tenantID, insp.Network.Internal, insp.Network.Labels, insp.Network.Options)
		if err != nil {
			return netip.Addr{}, err
		}
		if !migrated {
			return p.ensureEgressOn(ctx, name, insp.Network.IPAM.Config)
		}
	} else if !errdefs.IsNotFound(err) {
		return netip.Addr{}, fmt.Errorf("inspect network %s: %w", name, err)
	}
	// 依赖前置 NetworkInspect 完成 API 版本协商；须在建路由网络前拒绝不支持 GwPriority 的 daemon。
	if err := p.requireRoutedGatewayPriority(); err != nil {
		return netip.Addr{}, err
	}
	labels := p.scoped(map[string]string{LabelManaged: "true", LabelTenant: tenantID})
	opts := managedBridgeNetworkOptions(labels)
	key, bits := tenantID, tenantSubnetBits
	if p.opts.Egress != nil {
		// 网络里只有实例与代理，不能关闭 icc；不同实例仍由独立网络和宿主机默认拒绝规则隔离。
		opts.Internal = !p.opts.Egress.Routed
		if p.opts.Egress.Routed {
			// 禁用实例 bridge SNAT 作为 nftables 失效时的兜底防线（代理经独立 egress-out 出网不受影响）。
			disableBridgeMasquerade(&opts)
		}
		labels[LabelInstance] = instanceID
		key, bits = instanceID, instanceSubnetBits
	} else {
		opts.Options = map[string]string{"com.docker.network.bridge.enable_icc": "false"}
	}
	candidates := subnetCandidates(p.opts.SubnetPool, key, bits)
	if len(candidates) == 0 {
		_, err := p.cli.NetworkCreate(ctx, name, opts)
		if err != nil && !errdefs.IsConflict(err) {
			return netip.Addr{}, fmt.Errorf("create network %s: %w", name, err)
		}
		return netip.Addr{}, nil
	}
	var lastErr error
	for _, subnet := range candidates {
		cfg := network.IPAMConfig{Subnet: subnet}
		if p.opts.Egress != nil {
			cfg.IPRange = netip.PrefixFrom(subnet.Addr(), bits+1)
			cfg.Gateway = hostAddr(subnet, 1)
		}
		opts.IPAM = &network.IPAM{Config: []network.IPAMConfig{cfg}}
		_, err := p.cli.NetworkCreate(ctx, name, opts)
		created := err == nil
		if err == nil || errdefs.IsConflict(err) {
			insp, ierr := p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
			if ierr != nil {
				return netip.Addr{}, fmt.Errorf("inspect network %s: %w", name, ierr)
			}
			migrated, ierr := p.ensureNetworkMode(ctx, instanceID, tenantID, insp.Network.Internal, insp.Network.Labels, insp.Network.Options)
			if ierr != nil {
				return netip.Addr{}, ierr
			}
			if migrated {
				// 冲突时旧 internal 网络可能刚被 ensureNetworkMode 删除，立即用同候选子网补建一次。
				if _, err := p.cli.NetworkCreate(ctx, name, opts); err != nil {
					return netip.Addr{}, fmt.Errorf("create migrated network %s: %w", name, err)
				}
				created = true
				insp, ierr = p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
				if ierr != nil {
					return netip.Addr{}, fmt.Errorf("inspect migrated network %s: %w", name, ierr)
				}
				if migratedAgain, err := p.ensureNetworkMode(ctx, instanceID, tenantID, insp.Network.Internal, insp.Network.Labels, insp.Network.Options); err != nil {
					return netip.Addr{}, err
				} else if migratedAgain {
					return netip.Addr{}, fmt.Errorf("network %s changed mode while it was being created", name)
				}
			}
			addr, ensureErr := p.ensureEgressOn(ctx, name, insp.Network.IPAM.Config)
			if created && errors.Is(ensureErr, errRoutedIPv6) {
				if _, removeErr := p.cli.NetworkRemove(ctx, name, client.NetworkRemoveOptions{}); removeErr != nil && !errdefs.IsNotFound(removeErr) {
					return netip.Addr{}, fmt.Errorf("%w; remove unsafe network %s: %w", ensureErr, name, removeErr)
				}
			}
			return addr, ensureErr
		}
		if !strings.Contains(strings.ToLower(err.Error()), "overlap") {
			return netip.Addr{}, fmt.Errorf("create network %s: %w", name, err)
		}
		lastErr = err
	}
	return netip.Addr{}, fmt.Errorf("create network %s: no free /%d in %s: %w", name, bits, p.opts.SubnetPool, lastErr)
}

// 校验已有网络并在安全时将旧 internal 网络删后重建（返回 true）；不自动重建运行中实例。
func (p *Provider) ensureNetworkMode(
	ctx context.Context,
	instanceID, tenantID string,
	internal bool,
	labels, options map[string]string,
) (bool, error) {
	if p.opts.Egress == nil {
		return false, nil
	}
	name := p.instanceNetwork(instanceID, tenantID)
	if labels[LabelManaged] != "true" || labels[LabelInstance] != instanceID || labels[LabelTenant] != tenantID {
		return false, fmt.Errorf("network %s exists but is not the managed network for instance %s", name, instanceID)
	}
	wantInternal := !p.opts.Egress.Routed
	wantNoMasquerade := p.opts.Egress.Routed
	if internal == wantInternal && (!wantNoMasquerade || bridgeMasqueradeDisabled(options)) {
		return false, nil
	}
	if wantInternal {
		return false, fmt.Errorf("managed instance network %s has an external route; enable the nftables host firewall before starting the node", name)
	}

	nameOfContainer := containerName(instanceID)
	insp, err := p.cli.ContainerInspect(ctx, nameOfContainer, client.ContainerInspectOptions{})
	if err == nil {
		if insp.Container.Config.Labels[LabelManaged] != "true" || insp.Container.Config.Labels[LabelInstance] != instanceID ||
			insp.Container.Config.Labels[LabelTenant] != tenantID {
			return false, fmt.Errorf("container %s exists but is not the managed container for instance %s", nameOfContainer, instanceID)
		}
		if insp.Container.State != nil && insp.Container.State.Running {
			return false, fmt.Errorf("instance %s must be stopped before its egress network can be migrated", instanceID)
		}
		if _, err := p.cli.ContainerRemove(ctx, nameOfContainer, client.ContainerRemoveOptions{}); err != nil && !errdefs.IsNotFound(err) {
			return false, fmt.Errorf("remove stopped %s for network migration: %w", nameOfContainer, err)
		}
	} else if !errdefs.IsNotFound(err) {
		return false, fmt.Errorf("inspect %s for network migration: %w", nameOfContainer, err)
	}
	if err := p.removeInstanceNetwork(ctx, instanceID); err != nil {
		return false, err
	}
	p.egressMu.Lock()
	p.egressReconciled = false
	p.egressMu.Unlock()
	return true, nil
}

func ProxyAddr(instance netip.Addr) netip.Addr {
	return hostAddr(netip.PrefixFrom(instance.Unmap(), instanceSubnetBits).Masked(), egressHost)
}

func hostAddr(subnet netip.Prefix, host byte) netip.Addr {
	b := subnet.Masked().Addr().As4()
	b[3] += host
	return netip.AddrFrom4(b)
}

func (p *Provider) ensureEgressOn(ctx context.Context, netName string, ipam []network.IPAMConfig) (netip.Addr, error) {
	if p.opts.Egress == nil {
		return netip.Addr{}, nil
	}
	subnet, hasIPv6, err := instanceIPv4Subnet(ipam)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("network %s must have a /%d subnet for the egress proxy", netName, instanceSubnetBits)
	}
	if p.opts.Egress.Routed && hasIPv6 {
		return netip.Addr{}, fmt.Errorf("%w: %s", errRoutedIPv6, netName)
	}
	addr := hostAddr(subnet, egressHost)
	p.egressMu.Lock()
	defer p.egressMu.Unlock()
	if err := p.ensureEgressContainer(ctx); err != nil {
		return netip.Addr{}, err
	}
	insp, err := p.cli.ContainerInspect(ctx, egressContainer, client.ContainerInspectOptions{})
	if err != nil {
		return netip.Addr{}, fmt.Errorf("inspect %s: %w", egressContainer, err)
	}
	if _, ok := insp.Container.NetworkSettings.Networks[netName]; ok {
		return addr, nil
	}
	if err := p.connectEgressNetwork(ctx, egressNetwork{name: netName, addr: addr}); err != nil {
		return netip.Addr{}, err
	}
	return addr, nil
}

func (p *Provider) ensureEgressContainer(ctx context.Context) error {
	if err := p.requireRoutedGatewayPriority(); err != nil {
		return err
	}
	e := p.opts.Egress
	insp, err := p.cli.ContainerInspect(ctx, egressContainer, client.ContainerInspectOptions{})
	containerExists := err == nil
	if err == nil && (insp.Container.Config.Labels[LabelManaged] != "true" || insp.Container.Config.Labels[LabelEgress] != "true") {
		return fmt.Errorf("container %s exists but is not managed by OpenGent; remove or rename it", egressContainer)
	}
	gatewayPriorityReady := true
	if err == nil && e.Routed {
		gatewayPriorityReady = egressGatewayPriorityReady(insp.Container.NetworkSettings.Networks)
	}
	switch {
	case err == nil && insp.Container.Config.Image == e.Image && gatewayPriorityReady && p.egressContainerCurrent(insp.Container):
		if !p.egressReconciled {
			networks, err := p.managedEgressNetworks(ctx)
			if err != nil {
				return err
			}
			if err := p.connectEgressNetworks(ctx, networks); err != nil {
				return err
			}
			p.egressReconciled = true
		}
		if insp.Container.State != nil && insp.Container.State.Running {
			return nil
		}
		if _, err := p.cli.ContainerStart(ctx, egressContainer, client.ContainerStartOptions{}); err != nil {
			return fmt.Errorf("start %s: %w", egressContainer, err)
		}
		return nil
	case err == nil:
	case !errdefs.IsNotFound(err):
		return fmt.Errorf("inspect %s: %w", egressContainer, err)
	}
	// 后续任一步失败时，下一次调用必须重新枚举并补齐全部实例网络。
	p.egressReconciled = false
	networks, err := p.managedEgressNetworks(ctx)
	if err != nil {
		return err
	}
	if err := p.ensureEgressOutNetwork(ctx); err != nil {
		return err
	}
	// 拉取可能失败或耗时；必须在删除仍服务现有实例的旧代理之前完成。
	if err := p.ensureImage(ctx, e.Image, ""); err != nil {
		return err
	}
	if containerExists {
		if _, err := p.cli.ContainerRemove(ctx, egressContainer, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("remove outdated %s: %w", egressContainer, err)
		}
	}
	policyMount := mount.Mount{Type: mount.TypeBind, Source: e.PolicyDir, Target: egressPolicyTarget, ReadOnly: true}
	if e.PolicyVolume != "" {
		policyMount = mount.Mount{Type: mount.TypeVolume, Source: e.PolicyVolume, Target: egressPolicyTarget, ReadOnly: true}
	}
	_, err = p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: egressContainer,
		Config: &container.Config{
			Image:  e.Image,
			Cmd:    []string{"run", "--proxy-ip", "auto", "--policy-file", "/etc/opengent-egress/policy.json"},
			Labels: p.scoped(map[string]string{LabelManaged: "true", LabelEgress: "true"}),
		},
		HostConfig: &container.HostConfig{
			RestartPolicy:  container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
			CapDrop:        []string{"ALL"},
			CapAdd:         []string{"NET_BIND_SERVICE"},
			SecurityOpt:    []string{"no-new-privileges"},
			ReadonlyRootfs: true,
			Mounts:         []mount.Mount{policyMount},
			NetworkMode:    container.NetworkMode(egressOutNetwork),
		},
		NetworkingConfig: egressNetworkingConfig(e),
	})
	if err != nil {
		if !errdefs.IsConflict(err) {
			return fmt.Errorf("create %s: %w", egressContainer, err)
		}
		conflict, inspectErr := p.cli.ContainerInspect(ctx, egressContainer, client.ContainerInspectOptions{})
		if inspectErr != nil {
			return fmt.Errorf("inspect conflicting %s: %w", egressContainer, inspectErr)
		}
		if conflict.Container.Config.Labels[LabelManaged] != "true" || conflict.Container.Config.Labels[LabelEgress] != "true" ||
			conflict.Container.Config.Image != e.Image || !p.egressContainerCurrent(conflict.Container) {
			return fmt.Errorf("container %s was replaced by an unexpected container", egressContainer)
		}
	}
	if err := p.connectEgressNetworks(ctx, networks); err != nil {
		return err
	}
	p.egressReconciled = true
	if _, err := p.cli.ContainerStart(ctx, egressContainer, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start %s: %w", egressContainer, err)
	}
	return nil
}

const egressPolicyTarget = "/etc/opengent-egress"

func (p *Provider) egressContainerCurrent(c container.InspectResponse) bool {
	if c.Config == nil || !p.inScope(c.Config.Labels) || p.opts.Egress == nil {
		return false
	}
	e := p.opts.Egress
	want := mount.Mount{Type: mount.TypeBind, Source: e.PolicyDir}
	if e.PolicyVolume != "" {
		want = mount.Mount{Type: mount.TypeVolume, Source: e.PolicyVolume}
	}
	// 优先比对创建期 HostConfig（避免 Docker Desktop 等改写运行时 Mounts 路径导致反复重建）。
	if c.HostConfig != nil {
		for _, m := range c.HostConfig.Mounts {
			if m.Target == egressPolicyTarget {
				return m.Type == want.Type && m.Source == want.Source
			}
		}
	}
	for _, m := range c.Mounts {
		if m.Destination != egressPolicyTarget {
			continue
		}
		if want.Type == mount.TypeVolume {
			return m.Type == mount.TypeVolume && m.Name == want.Source
		}
		return m.Type == mount.TypeBind && m.Source == want.Source
	}
	return false
}

type egressNetwork struct {
	name string
	addr netip.Addr
}

type managedInstanceNetwork struct {
	name       string
	instanceID string
	tenantID   string
	subnet     netip.Prefix
	internal   bool
	hasIPv6    bool
	scope      string
}

func instanceIPv4Subnet(configs []network.IPAMConfig) (netip.Prefix, bool, error) {
	var ipv4 netip.Prefix
	hasIPv6 := false
	for _, cfg := range configs {
		subnet := cfg.Subnet
		if !subnet.IsValid() || subnet != subnet.Masked() {
			return netip.Prefix{}, false, errors.New("invalid IPAM subnet")
		}
		if subnet.Addr().Is6() {
			if subnet.Bits() != 64 || hasIPv6 {
				return netip.Prefix{}, false, errors.New("expected at most one IPv6 /64 subnet")
			}
			hasIPv6 = true
			continue
		}
		if !subnet.Addr().Is4() || subnet.Bits() != instanceSubnetBits || ipv4.IsValid() {
			return netip.Prefix{}, false, fmt.Errorf("expected exactly one IPv4 /%d subnet", instanceSubnetBits)
		}
		ipv4 = subnet
	}
	if !ipv4.IsValid() {
		return netip.Prefix{}, false, fmt.Errorf("expected exactly one IPv4 /%d subnet", instanceSubnetBits)
	}
	return ipv4, hasIPv6, nil
}

func (p *Provider) managedInstanceNetworks(ctx context.Context) ([]managedInstanceNetwork, error) {
	res, err := p.cli.NetworkList(ctx, client.NetworkListOptions{
		Filters: client.Filters{}.Add("label", LabelManaged+"=true"),
	})
	if err != nil {
		return nil, fmt.Errorf("list managed networks: %w", err)
	}
	networks := make([]managedInstanceNetwork, 0, len(res.Items))
	for _, item := range res.Items {
		instanceID := item.Labels[LabelInstance]
		if instanceID == "" {
			continue
		}
		tenantID := item.Labels[LabelTenant]
		if tenantID == "" || item.Name != "og-"+instanceID+"-net" {
			return nil, fmt.Errorf("managed instance network %s has invalid labels or name", item.Name)
		}
		insp, err := p.cli.NetworkInspect(ctx, item.ID, client.NetworkInspectOptions{})
		if err != nil {
			return nil, fmt.Errorf("inspect managed network %s: %w", item.Name, err)
		}
		if insp.Network.Name != item.Name || insp.Network.Labels[LabelManaged] != "true" ||
			insp.Network.Labels[LabelInstance] != instanceID || insp.Network.Labels[LabelTenant] != tenantID ||
			len(insp.Network.IPAM.Config) == 0 {
			return nil, fmt.Errorf("managed instance network %s has invalid labels or IPAM", item.Name)
		}
		subnet, hasIPv6, err := instanceIPv4Subnet(insp.Network.IPAM.Config)
		if err != nil {
			return nil, fmt.Errorf("managed instance network %s has invalid labels or IPAM", item.Name)
		}
		networks = append(networks, managedInstanceNetwork{
			name: item.Name, instanceID: instanceID, tenantID: tenantID, subnet: subnet, internal: insp.Network.Internal, hasIPv6: hasIPv6,
			scope: insp.Network.Labels[LabelScope],
		})
	}
	sort.Slice(networks, func(i, j int) bool { return networks[i].name < networks[j].name })
	return networks, nil
}

// 返回已有托管路由网络子网，供启动前恢复防火墙默认拒绝，防止改地址池留下无保护窗口。
func (p *Provider) RoutedEgressSubnets(ctx context.Context) ([]netip.Prefix, error) {
	networks, err := p.managedInstanceNetworks(ctx)
	if err != nil {
		return nil, err
	}
	subnets := make([]netip.Prefix, 0, len(networks))
	for _, network := range networks {
		if !network.internal {
			if network.hasIPv6 {
				return nil, fmt.Errorf("managed routed instance network %s has IPv6 enabled; stop the instance and recreate its network", network.name)
			}
			subnets = append(subnets, network.subnet)
		}
	}
	sort.Slice(subnets, func(i, j int) bool {
		if cmp := subnets[i].Addr().Compare(subnets[j].Addr()); cmp != 0 {
			return cmp < 0
		}
		return subnets[i].Bits() < subnets[j].Bits()
	})
	return slices.Compact(subnets), nil
}

func (p *Provider) inScope(labels map[string]string) bool {
	return labels[LabelScope] == p.opts.Scope
}

func (p *Provider) scoped(labels map[string]string) map[string]string {
	if p.opts.Scope != "" {
		labels[LabelScope] = p.opts.Scope
	}
	return labels
}

// 严格校验标签、名称与 IPAM，防止代理重建时误接入非 OpenGent 同名网络。
func (p *Provider) managedEgressNetworks(ctx context.Context) ([]egressNetwork, error) {
	managed, err := p.managedInstanceNetworks(ctx)
	if err != nil {
		return nil, err
	}
	networks := make([]egressNetwork, 0, len(managed))
	for _, network := range managed {
		// 安全检查覆盖全部托管网络（不按 Scope 缩小）
		if (p.opts.Egress == nil || !p.opts.Egress.Routed) && !network.internal {
			return nil, fmt.Errorf("managed instance network %s has an external route; enable the nftables host firewall before starting the node", network.name)
		}
		if !network.internal && network.hasIPv6 {
			return nil, fmt.Errorf("managed routed instance network %s has IPv6 enabled; stop the instance and recreate its network", network.name)
		}
		if network.scope != p.opts.Scope {
			continue
		}
		networks = append(networks, egressNetwork{
			name: network.name,
			addr: hostAddr(network.subnet, egressHost),
		})
	}
	return networks, nil
}

// 关闭宿主机防火墙时若发现已有托管路由网络则拒绝启动，防止配置切换意外放开现有实例。
func (p *Provider) ValidateEgressNetworkMode(ctx context.Context) error {
	if p.opts.Egress == nil {
		return nil
	}
	if _, err := p.managedEgressNetworks(ctx); err != nil {
		return err
	}
	return p.requireRoutedGatewayPriority()
}

func (p *Provider) requireRoutedGatewayPriority() error {
	if p.opts.Egress == nil || !p.opts.Egress.Routed {
		return nil
	}
	return p.CheckRoutedEgressSupport()
}

// 须在已有一次 Docker 请求协商版本后、安装宿主机防火墙前调用，避免版本不足退出时残留默认拒绝 nftables 表。
func (p *Provider) CheckRoutedEgressSupport() error {
	if version := p.cli.ClientVersion(); versions.LessThan(version, gatewayPriorityAPIVersion) {
		return fmt.Errorf(
			"routed egress requires Docker API %s or newer for stable proxy gateway selection (negotiated %s); upgrade Docker or use host-firewall=off with internal instance networks",
			gatewayPriorityAPIVersion,
			version,
		)
	}
	return nil
}

func egressNetworkingConfig(e *EgressOptions) *network.NetworkingConfig {
	endpoint := &network.EndpointSettings{}
	if e.Routed {
		// 外网 endpoint 优先级固定为 1（高于实例 endpoint 的 0），避免接入实例网络后改选默认路由。
		endpoint.GwPriority = 1
	}
	return &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{egressOutNetwork: endpoint}}
}

func egressGatewayPriorityReady(networks map[string]*network.EndpointSettings) bool {
	out := networks[egressOutNetwork]
	if out == nil || out.GwPriority != 1 {
		return false
	}
	for name, endpoint := range networks {
		if name != egressOutNetwork && endpoint != nil && endpoint.GwPriority >= out.GwPriority {
			return false
		}
	}
	return true
}

func (p *Provider) ensureEgressOutNetwork(ctx context.Context) error {
	insp, err := p.cli.NetworkInspect(ctx, egressOutNetwork, client.NetworkInspectOptions{})
	if errdefs.IsNotFound(err) {
		opts := managedBridgeNetworkOptions(map[string]string{LabelManaged: "true", LabelEgress: "true"})
		if _, err := p.cli.NetworkCreate(ctx, egressOutNetwork, opts); err != nil && !errdefs.IsConflict(err) {
			return fmt.Errorf("create network %s: %w", egressOutNetwork, err)
		}
		insp, err = p.cli.NetworkInspect(ctx, egressOutNetwork, client.NetworkInspectOptions{})
	}
	if err != nil {
		return fmt.Errorf("inspect network %s: %w", egressOutNetwork, err)
	}
	if insp.Network.Labels[LabelManaged] != "true" || insp.Network.Labels[LabelEgress] != "true" {
		return fmt.Errorf("network %s exists but is not managed by OpenGent; remove or rename it", egressOutNetwork)
	}
	return nil
}

func (p *Provider) connectEgressNetwork(ctx context.Context, net egressNetwork) error {
	_, err := p.cli.NetworkConnect(ctx, net.name, client.NetworkConnectOptions{
		Container: egressContainer,
		EndpointConfig: &network.EndpointSettings{
			IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: net.addr},
			// 低于外网 endpoint（1），防止成为代理默认出口。
			GwPriority: 0,
		},
	})
	if err != nil && !errdefs.IsConflict(err) && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("connect %s to %s: %w", egressContainer, net.name, err)
	}
	return nil
}

func (p *Provider) connectEgressNetworks(ctx context.Context, networks []egressNetwork) error {
	for _, net := range networks {
		if err := p.connectEgressNetwork(ctx, net); err != nil {
			return err
		}
	}
	return nil
}

func (p *Provider) InstanceAddr(ctx context.Context, instanceID, tenantID string) (netip.Addr, error) {
	insp, err := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return netip.Addr{}, ErrNotFound
	}
	if err != nil {
		return netip.Addr{}, fmt.Errorf("inspect %s: %w", containerName(instanceID), err)
	}
	ep := p.endpoint(insp.Container.NetworkSettings.Networks, instanceID, tenantID)
	if ep == nil || !ep.IPAddress.IsValid() {
		return netip.Addr{}, ErrNotFound
	}
	return ep.IPAddress.Unmap(), nil
}

// 优先当前模式网络，回退另一模式网络（兼容切换模式后尚未重建的运行中实例）。
func (p *Provider) endpoint(nets map[string]*network.EndpointSettings, instanceID, tenantID string) *network.EndpointSettings {
	for _, name := range []string{p.instanceNetwork(instanceID, tenantID), "og-" + tenantID, "og-" + instanceID + "-net"} {
		if ep := nets[name]; ep != nil {
			return ep
		}
	}
	return nil
}

func subnetCandidates(pool netip.Prefix, key string, bits int) []netip.Prefix {
	if !pool.IsValid() || !pool.Addr().Is4() || pool.Bits() > bits || bits > 30 {
		return nil
	}
	count := 1 << (bits - pool.Bits())
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	start := int(h.Sum32() % uint32(count)) //nolint:gosec // count <= 2^30
	base := binary.BigEndian.Uint32(pool.Masked().Addr().AsSlice())
	out := make([]netip.Prefix, 0, min(count, 256))
	for i := 0; i < min(count, 256); i++ {
		n := base + uint32((start+i)%count)<<(32-bits) //nolint:gosec // 同上
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], n)
		out = append(out, netip.PrefixFrom(netip.AddrFrom4(b), bits))
	}
	return out
}

func (p *Provider) ensureVolume(ctx context.Context, name string, spec Spec) error {
	if _, err := p.cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{}); err == nil {
		return nil
	} else if !errdefs.IsNotFound(err) {
		return fmt.Errorf("inspect volume %s: %w", name, err)
	}
	_, err := p.cli.VolumeCreate(ctx, client.VolumeCreateOptions{
		Name: name, Labels: p.scoped(map[string]string{LabelManaged: "true", LabelInstance: spec.InstanceID, LabelTenant: spec.TenantID}),
	})
	if err != nil {
		return fmt.Errorf("create volume %s: %w", name, err)
	}
	return nil
}

const maxImagePullTimeout = 15 * time.Minute

func dockerImageFlightKey(ref, registryToken string) string {
	if registryToken == "" {
		return ref
	}
	sum := sha256.Sum256([]byte(registryToken))
	return ref + "\x00" + hex.EncodeToString(sum[:])
}

func (p *Provider) ensureImage(ctx context.Context, ref, registryToken string) error {
	if IsTenantImageRef(ref) {
		p.imageUse.touch(ref, time.Now())
	}
	ch := p.imagePulls.DoChan(dockerImageFlightKey(ref, registryToken), func() (any, error) {
		pullCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxImagePullTimeout)
		defer cancel()
		if _, err := p.cli.ImageInspect(pullCtx, ref); err == nil {
			return nil, nil
		} else if !errdefs.IsNotFound(err) {
			return nil, fmt.Errorf("inspect image: %w", err)
		}
		opts := client.ImagePullOptions{}
		if registryToken != "" {
			auth, err := RegistryAuthHeader(registryToken)
			if err != nil {
				return nil, err
			}
			opts.RegistryAuth = auth
		}
		resp, err := p.cli.ImagePull(pullCtx, ref, opts)
		if err != nil {
			return nil, fmt.Errorf("pull %s: %w", ref, err)
		}
		defer func() { _ = resp.Close() }()
		if err := resp.Wait(pullCtx); err != nil {
			return nil, fmt.Errorf("pull %s: %w", ref, err)
		}
		return nil, nil
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case res := <-ch:
		return res.Err
	}
}

func (p *Provider) Start(ctx context.Context, instanceID string) error {
	if err := p.startContainer(ctx, containerName(instanceID)); err != nil {
		if errdefs.IsNotFound(err) {
			return ErrNotFound
		}
		return fmt.Errorf("start %s: %w", instanceID, err)
	}
	return nil
}

func (p *Provider) startContainer(ctx context.Context, name string) error {
	start := func() error {
		_, err := p.cli.ContainerStart(ctx, name, client.ContainerStartOptions{})
		return err
	}
	if p.startBarrier != nil {
		return p.startBarrier(ctx, start)
	}
	return start()
}

func (p *Provider) Stop(ctx context.Context, instanceID string, grace time.Duration) error {
	return p.StopContainer(ctx, instanceID, "", grace)
}

// expectedContainerID 非空时按不可变 ID 停机以消除 TOCTOU；原容器消失但同名新容器已接管时返回 ErrStaleStop。
func (p *Provider) StopContainer(ctx context.Context, instanceID, expectedContainerID string, grace time.Duration) error {
	if grace <= 0 {
		grace = p.opts.StopGrace
	}
	secs := int(grace.Seconds())
	target := containerName(instanceID)
	if expectedContainerID != "" {
		target = expectedContainerID
	}
	if _, err := p.cli.ContainerStop(ctx, target, client.ContainerStopOptions{Timeout: &secs}); err != nil {
		if errdefs.IsNotFound(err) {
			if expectedContainerID == "" {
				return nil
			}
			insp, ierr := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{})
			if errdefs.IsNotFound(ierr) {
				return nil
			}
			if ierr != nil {
				return fmt.Errorf("inspect %s after missing container %s: %w", instanceID, expectedContainerID, ierr)
			}
			if insp.Container.ID != "" && insp.Container.ID != expectedContainerID {
				return fmt.Errorf("%w: container %s replaced by %s", provider.ErrStaleStop, expectedContainerID, insp.Container.ID)
			}
			return nil
		}
		return fmt.Errorf("stop %s: %w", instanceID, err)
	}
	return nil
}

func (p *Provider) StopRoutedInstances(ctx context.Context) (int, error) {
	networks, err := p.managedInstanceNetworks(ctx)
	if err != nil {
		return 0, err
	}
	stopped := 0
	var errs []error
	for _, network := range networks {
		if network.internal {
			continue
		}
		name := containerName(network.instanceID)
		insp, err := p.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if errdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("inspect %s: %w", name, err))
			continue
		}
		labels := insp.Container.Config.Labels
		if labels[LabelManaged] != "true" || labels[LabelInstance] != network.instanceID || labels[LabelTenant] != network.tenantID {
			errs = append(errs, fmt.Errorf("container %s does not match its managed routed network", name))
			continue
		}
		if insp.Container.State == nil || !insp.Container.State.Running {
			continue
		}
		// 应急隔离优先：timeout=0 立即终止并保留卷与网络，避免逐实例优雅等待放大暴露窗口。
		zero := 0
		if _, err := p.cli.ContainerStop(ctx, name, client.ContainerStopOptions{Timeout: &zero}); err != nil {
			errs = append(errs, fmt.Errorf("emergency stop %s: %w", network.instanceID, err))
			continue
		}
		stopped++
	}
	return stopped, errors.Join(errs...)
}

func (p *Provider) Delete(ctx context.Context, instanceID string, keepVolume bool) error {
	if _, err := p.cli.ContainerRemove(ctx, containerName(instanceID), client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove %s: %w", instanceID, err)
	}
	if p.opts.Egress != nil && p.opts.Egress.PolicyDir != "" {
		if err := os.Remove(resolvPath(p.opts.Egress.PolicyDir, instanceID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove resolv.conf of %s: %w", instanceID, err)
		}
	}
	if err := p.removeInstanceNetwork(ctx, instanceID); err != nil {
		return err
	}
	if keepVolume {
		return nil
	}
	for _, v := range []string{homeVolume(instanceID), workVolume(instanceID)} {
		if _, err := p.cli.VolumeRemove(ctx, v, client.VolumeRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("remove volume %s: %w", v, err)
		}
	}
	return nil
}

func (p *Provider) removeInstanceNetwork(ctx context.Context, instanceID string) error {
	if p.opts.Egress == nil {
		return nil
	}
	p.egressMu.Lock()
	defer p.egressMu.Unlock()
	name := p.instanceNetwork(instanceID, "")
	_, err := p.cli.NetworkDisconnect(ctx, name, client.NetworkDisconnectOptions{Container: egressContainer, Force: true})
	if err != nil && !errdefs.IsNotFound(err) && !strings.Contains(err.Error(), "is not connected") {
		return fmt.Errorf("disconnect %s from %s: %w", egressContainer, name, err)
	}
	if _, err := p.cli.NetworkRemove(ctx, name, client.NetworkRemoveOptions{}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove network %s: %w", name, err)
	}
	return nil
}

type VolumeUsage struct {
	InstanceID, TenantID string
	Bytes                int64
}

// 调用 docker system df 遍历卷文件，开销较大，调用方应低频调用。
func (p *Provider) VolumeUsage(ctx context.Context) ([]VolumeUsage, error) {
	res, err := p.cli.DiskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
	if err != nil {
		return nil, fmt.Errorf("docker disk usage: %w", err)
	}
	byInstance := map[string]*VolumeUsage{}
	for _, v := range res.Volumes.Items {
		id, tenant := v.Labels[LabelInstance], v.Labels[LabelTenant]
		if v.Labels[LabelManaged] != "true" || id == "" || tenant == "" || v.UsageData == nil || v.UsageData.Size < 0 {
			continue
		}
		u := byInstance[id]
		if u == nil {
			u = &VolumeUsage{InstanceID: id, TenantID: tenant}
			byInstance[id] = u
		}
		u.Bytes += v.UsageData.Size
	}
	out := make([]VolumeUsage, 0, len(byInstance))
	for _, u := range byInstance {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].InstanceID < out[j].InstanceID })
	return out, nil
}

func (p *Provider) Status(ctx context.Context, instanceID string) (Status, error) {
	insp, err := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return Status{InstanceID: instanceID, State: StateMissing}, nil
	}
	if err != nil {
		return Status{}, fmt.Errorf("inspect %s: %w", instanceID, err)
	}
	st := statusOf(instanceID, insp.Container.State)
	if insp.Container.ID != "" {
		st.RuntimeToken = insp.Container.ID
	}
	return st, nil
}

func (p *Provider) List(ctx context.Context) ([]Status, error) {
	res, err := p.cli.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: client.Filters{}.Add("label", LabelManaged+"=true"),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	out := make([]Status, 0, len(res.Items))
	for _, c := range res.Items {
		id := c.Labels[LabelInstance]
		if id == "" || !p.inScope(c.Labels) {
			continue
		}
		st := StateStopped
		switch c.State {
		case container.StateRunning, container.StatePaused, container.StateRestarting:
			st = StateRunning
		}
		detail := string(c.State)
		if detail == "" {
			detail = "unknown"
		}
		out = append(out, Status{InstanceID: id, State: st, Detail: detail, RuntimeToken: c.ID})
	}
	return out, nil
}

func (p *Provider) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
	if port > 65535 {
		return nil, fmt.Errorf("instance port %d exceeds 65535", port)
	}
	insp, err := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", instanceID, err)
	}
	if insp.Container.State == nil || !insp.Container.State.Running {
		return nil, fmt.Errorf("instance %s is not running", instanceID)
	}
	ep := p.endpoint(insp.Container.NetworkSettings.Networks, instanceID, insp.Container.Config.Labels[LabelTenant])
	if ep == nil || !ep.IPAddress.IsValid() {
		return nil, fmt.Errorf("instance %s has no address on its network", instanceID)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", netip.AddrPortFrom(ep.IPAddress, uint16(port)).String()) //nolint:gosec // 转换前已校验端口范围
}

type Capacity struct {
	CPUMillis       int64
	MemoryBytes     int64
	SandboxRuntimes []string
	CgroupVersion   string
	Kernel          string
	OS              string
	Arch            string
	ServerVersion   string
	DockerRootDir   string
}

func (p *Provider) Info(ctx context.Context) (Capacity, error) {
	res, err := p.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return Capacity{}, fmt.Errorf("docker info: %w", err)
	}
	i := res.Info
	runtimes := make([]string, 0, len(i.Runtimes))
	for name := range i.Runtimes {
		runtimes = append(runtimes, name)
	}
	sort.Strings(runtimes)
	return Capacity{
		CPUMillis: int64(i.NCPU) * 1000, MemoryBytes: i.MemTotal, SandboxRuntimes: runtimes,
		CgroupVersion: i.CgroupVersion, Kernel: i.KernelVersion, OS: i.OSType, Arch: i.Architecture, ServerVersion: i.ServerVersion,
		DockerRootDir: i.DockerRootDir,
	}, nil
}

func (p *Provider) ExternalUsage(ctx context.Context) (cpuMillis, memoryBytes int64, err error) {
	res, err := p.cli.ContainerList(ctx, client.ContainerListOptions{})
	if err != nil {
		return 0, 0, fmt.Errorf("list containers: %w", err)
	}
	for _, c := range res.Items {
		if c.Labels[LabelManaged] == "true" {
			continue
		}
		insp, err := p.cli.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if errdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return 0, 0, fmt.Errorf("inspect container %s: %w", c.ID, err)
		}
		hc := insp.Container.HostConfig
		cpuMillis += containerCPUMillis(hc)
		memoryBytes += hc.Memory
	}
	return cpuMillis, memoryBytes, nil
}

const defaultCFSPeriodUs = 100_000

func containerCPUMillis(hc *container.HostConfig) int64 {
	if hc == nil {
		return 0
	}
	if cpu := hc.NanoCPUs / 1_000_000; cpu > 0 {
		return cpu
	}
	if hc.CPUQuota > 0 {
		period := hc.CPUPeriod
		if period <= 0 {
			period = defaultCFSPeriodUs
		}
		return hc.CPUQuota * 1000 / period
	}
	return 0
}

func (p *Provider) RunningUsage(ctx context.Context) (cpuMillis, memoryBytes int64, running int, err error) {
	filters := client.Filters{}.
		Add("label", LabelManaged+"=true").
		Add("label", LabelInstance)
	res, err := p.cli.ContainerList(ctx, client.ContainerListOptions{
		Filters: filters,
	})
	if err != nil {
		return 0, 0, 0, fmt.Errorf("list containers: %w", err)
	}
	for _, c := range res.Items {
		if c.Labels[LabelManaged] != "true" || c.Labels[LabelInstance] == "" || !p.inScope(c.Labels) {
			continue
		}
		insp, err := p.cli.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if errdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return 0, 0, 0, fmt.Errorf("inspect container %s: %w", c.ID, err)
		}
		cpuMillis += insp.Container.HostConfig.NanoCPUs / 1_000_000
		memoryBytes += insp.Container.HostConfig.Memory
		running++
	}
	return cpuMillis, memoryBytes, running, nil
}

func statusOf(instanceID string, st *container.State) Status {
	if st == nil {
		return Status{InstanceID: instanceID, State: StateStopped, Detail: "unknown"}
	}
	if st.Running || st.Paused || st.Restarting ||
		st.Status == container.StateRunning || st.Status == container.StatePaused || st.Status == container.StateRestarting {
		return Status{InstanceID: instanceID, State: StateRunning, Detail: string(st.Status)}
	}
	detail := string(st.Status)
	if detail == "" {
		detail = "unknown"
	}
	if st.ExitCode != 0 {
		detail += " (exit " + strconv.Itoa(st.ExitCode) + ")"
	}
	return Status{InstanceID: instanceID, State: StateStopped, Detail: detail}
}

func specHash(s Spec) string {
	b, _ := json.Marshal(s)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (p *Provider) EgressLogs(ctx context.Context, since time.Time) (io.ReadCloser, error) {
	rc, err := p.cli.ContainerLogs(ctx, egressContainer, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Follow: true, Since: strconv.FormatInt(since.Unix(), 10),
	})
	if errdefs.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("follow %s logs: %w", egressContainer, err)
	}
	pr, pw := io.Pipe()
	go func() {
		_, err := stdcopy.StdCopy(pw, pw, rc)
		_ = rc.Close()
		_ = pw.CloseWithError(err)
	}()
	return &egressLogReader{PipeReader: pr, source: rc}, nil
}

type egressLogReader struct {
	*io.PipeReader
	source io.Closer
}

// 同时关闭管道与 Docker 日志流，防止无新日志时拷贝 goroutine 泄漏。
func (r *egressLogReader) Close() error {
	return errors.Join(r.PipeReader.Close(), r.source.Close())
}

// 使用 AuthConfig.registrytoken 让 Docker 直接发送 Bearer，不经仓库 token 接口换取。
func RegistryAuthHeader(token string) (string, error) {
	b, err := json.Marshal(registry.AuthConfig{RegistryToken: token}) //nolint:gosec // X-Registry-Auth 本身就是要发给 Docker 的凭据
	if err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(b), nil
}
