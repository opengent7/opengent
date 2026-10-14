// Package docker 是 Docker 执行目标的 Provider（需求文档 §8.4；资源映射见 docs/design/plan-execution-runtime.md 第 4 节）。
//
// 每个实例对应：容器 og-{实例 ID}、持久卷 og-{实例 ID}-home（/home/agent）与 og-{实例 ID}-workspace（/workspace），
// 接入租户网络 og-{租户 ID}。所有资源带 opengent.* 标签，Node Agent 重启后按标签对账。
// 不发布端口，Node Agent 经租户网络访问容器内 Runtime Agent 的转发端口；不对运行中的实例使用 docker cp。
package docker

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// 标签（对账依据）。
const (
	LabelManaged  = "opengent.managed"
	LabelInstance = "opengent.instance_id"
	LabelTenant   = "opengent.tenant_id"
	// LabelSpecHash 是生成容器时的规格摘要；规格变化时重建容器（保留卷）。
	LabelSpecHash = "opengent.spec_hash"
)

// 实例状态（节点观测，与 proto InstanceStatus.state 一致）。
const (
	StateRunning = "running"
	StateStopped = "stopped"
	StateMissing = "missing"
)

// ErrNotFound 表示实例不存在。
var ErrNotFound = errors.New("instance not found")

// Spec 是实例在本节点上的期望规格。
type Spec struct {
	InstanceID     string
	TenantID       string
	Image          string
	CPUMillis      int64
	MemoryBytes    int64
	SandboxRuntime string
	Env            map[string]string
	// Cmd 覆盖镜像的默认命令；Runtime 镜像以 og-init 为入口，正常情况下为空（测试与诊断时使用）。
	Cmd []string
	// DNS 是实例使用的 DNS 服务器（出站代理模式下为代理地址，由 Provider 填写）。
	DNS []netip.Addr
}

// withEgress 让实例的 DNS 指向本租户网络中的出站代理，并告知代理的 CONNECT 端口（供 SSH 等显式代理使用，D-027）。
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

// Status 是实例的实际状态。
type Status struct {
	InstanceID string
	State      string
	Detail     string
}

// Options 是 Provider 配置。
type Options struct {
	// PidsLimit 是容器进程数上限，默认 4096。
	PidsLimit int64
	// ReadOnlyRootfs 为 true 时根文件系统只读，可写目录使用 tmpfs（需求文档 §8.4.2）。
	ReadOnlyRootfs bool
	// StopGrace 是默认的优雅停止等待时间。
	StopGrace time.Duration
	// SubnetPool 是实例网络的地址池（例如 10.213.0.0/16）：开放模式下每个租户网络分配其中一个 /24，出站代理模式下
	// 每个实例网络分配一个 /28。为空时（仅开放模式）由 Docker 默认地址池分配；Docker 默认池可能与宿主机所在局域网冲突，
	// 导致 Node Agent 访问不到实例。
	SubnetPool netip.Prefix
	// Egress 非空时启用出站代理（需求文档 §8.6.7；M1b N2）：每个实例一个内部网络，实例只能经本节点的出站代理访问外网。
	// 为空时为本地开发的开放模式（租户网络可以直接出站），生产模式下 Node Agent 拒绝以开放模式启动。
	Egress *EgressOptions
}

// EgressOptions 是出站代理的配置。
type EgressOptions struct {
	// Image 是出站代理镜像（opengent-egress）。
	Image string
	// PolicyDir 是宿主机上存放策略文件 policy.json 的目录，只读挂载进代理容器（Node Agent 写入）。
	PolicyDir string
	// PolicyVolume 非空时改为把该 Docker 卷只读挂载进代理容器（Node Agent 本身运行在容器中、与代理共用该卷时使用）。
	PolicyVolume string
}

// 出站代理的资源命名。
const (
	// 名称不用 og- 前缀，避免与实例资源或宿主机上手工创建的同名容器混淆；只管理带 LabelEgress 标签的容器。
	egressContainer  = "opengent-egress"
	egressOutNetwork = "opengent-egress-out"
	// instanceSubnetBits 是出站代理模式下实例网络的大小：网关 .1，实例从前半段（/29）分配，代理固定为 .14。
	instanceSubnetBits = 28
	egressHost         = 14
	// tenantSubnetBits 是开放模式下租户网络的大小。
	tenantSubnetBits = 24
	// LabelEgress 标记出站代理及其外网网络。
	LabelEgress = "opengent.egress"
)

// DefaultEgressSubnetPool 是出站代理模式下未配置地址池时使用的地址池（需要固定子网以预留代理地址）。
var DefaultEgressSubnetPool = netip.MustParsePrefix("10.213.0.0/16")

// Provider 管理本节点上的 Docker 实例。
type Provider struct {
	cli              *client.Client
	opts             Options
	egressMu         sync.Mutex
	egressReconciled bool
}

// New 用本机 Docker（DOCKER_HOST 等环境变量）创建 Provider。
func New(opts Options) (*Provider, error) {
	cli, err := client.New(client.FromEnv) // 新版客户端默认协商 API 版本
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
	return &Provider{cli: cli, opts: opts}, nil
}

// Close 释放 Docker 客户端。
func (p *Provider) Close() error { return p.cli.Close() }

func containerName(id string) string { return "og-" + id }
func homeVolume(id string) string    { return "og-" + id + "-home" }
func workVolume(id string) string    { return "og-" + id + "-workspace" }

// instanceNetwork 返回实例所在的网络名。开放模式下同一租户的实例共用租户网络 og-{租户}（icc=false，实例之间不能互访）。
// 出站代理模式下每个实例一个内部网络 og-{实例}-net（D-031）：Docker 的 icc=false 会同时挡住实例到代理的流量，
// 无法只放行代理，因此用"一个实例一个网络"隔离实例，代理接入每个实例网络。
func (p *Provider) instanceNetwork(instanceID, tenantID string) string {
	if p.opts.Egress != nil {
		return "og-" + instanceID + "-net"
	}
	return "og-" + tenantID
}

// Ensure 幂等地把实例调和到"已创建并运行"：确保网络、卷、镜像与容器存在；规格变化时重建容器（卷保留）。
func (p *Provider) Ensure(ctx context.Context, spec Spec) error {
	if spec.InstanceID == "" || spec.TenantID == "" || spec.Image == "" {
		return errors.New("instance id, tenant id and image are required")
	}
	egressIP, err := p.ensureNetwork(ctx, spec.InstanceID, spec.TenantID)
	if err != nil {
		return err
	}
	for _, v := range []string{homeVolume(spec.InstanceID), workVolume(spec.InstanceID)} {
		if err := p.ensureVolume(ctx, v, spec); err != nil {
			return err
		}
	}
	if err := p.ensureImage(ctx, spec.Image); err != nil {
		return err
	}
	if egressIP.IsValid() {
		spec = withEgress(spec, egressIP)
	}
	hash := specHash(spec)
	name := containerName(spec.InstanceID)
	insp, err := p.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	switch {
	case errdefs.IsNotFound(err):
		if err := p.create(ctx, spec, hash); err != nil {
			return err
		}
	case err != nil:
		return fmt.Errorf("inspect %s: %w", name, err)
	case insp.Container.Config.Labels[LabelSpecHash] != hash:
		// 规格变化（镜像、资源、运行时）：重建容器，卷不动。
		if _, err := p.cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("remove outdated %s: %w", name, err)
		}
		if err := p.create(ctx, spec, hash); err != nil {
			return err
		}
	case insp.Container.State != nil && insp.Container.State.Running:
		return nil
	}
	if _, err := p.cli.ContainerStart(ctx, name, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	return nil
}

func (p *Provider) create(ctx context.Context, spec Spec, hash string) error {
	env := make([]string, 0, len(spec.Env))
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	labels := map[string]string{
		LabelManaged: "true", LabelInstance: spec.InstanceID, LabelTenant: spec.TenantID, LabelSpecHash: hash,
	}
	pids := p.opts.PidsLimit
	host := &container.HostConfig{
		// 主机重启后，状态为 Running 的实例自动恢复运行（需求文档 §8.4.3）；被显式停止的不恢复。
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		// 去掉全部 capabilities，只保留 og-init 切换用户所需的两项（plan-execution-runtime 第 2 节）。
		CapDrop:        []string{"ALL"},
		CapAdd:         []string{"SETUID", "SETGID"},
		SecurityOpt:    []string{"no-new-privileges"},
		ReadonlyRootfs: p.opts.ReadOnlyRootfs,
		Tmpfs: map[string]string{ //nolint:gosec // 挂载点路径，不是凭据
			"/tmp": "rw,nosuid,nodev,size=1g", "/run": "rw,nosuid,nodev,size=64m",
			"/var/lib/opengent-runtime": "rw,nosuid,nodev,noexec,size=16m",
			// 实例绑定的密钥（G4，D-032）：只在内存中，归 agent（Runtime 镜像约定的 uid 10001）所有。
			"/run/opengent/secrets": "rw,nosuid,nodev,noexec,size=4m,uid=10001,gid=10001,mode=0700",
		},
		Mounts: []mount.Mount{
			{Type: mount.TypeVolume, Source: homeVolume(spec.InstanceID), Target: "/home/agent"},
			{Type: mount.TypeVolume, Source: workVolume(spec.InstanceID), Target: "/workspace"},
		},
		Resources: container.Resources{
			NanoCPUs: spec.CPUMillis * 1_000_000, Memory: spec.MemoryBytes, PidsLimit: &pids,
		},
		Runtime:     spec.SandboxRuntime,
		NetworkMode: container.NetworkMode(p.instanceNetwork(spec.InstanceID, spec.TenantID)),
		DNS:         spec.DNS,
	}
	_, err := p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:       containerName(spec.InstanceID),
		Config:     &container.Config{Image: spec.Image, Cmd: spec.Cmd, Env: env, Labels: labels, Hostname: spec.InstanceID},
		HostConfig: host,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			p.instanceNetwork(spec.InstanceID, spec.TenantID): {},
		}},
	})
	if err != nil {
		return fmt.Errorf("create %s: %w", containerName(spec.InstanceID), err)
	}
	return nil
}

// ensureNetwork 确保实例所在的网络存在，返回出站代理在该网络中的地址（开放模式下为无效地址）。
func (p *Provider) ensureNetwork(ctx context.Context, instanceID, tenantID string) (netip.Addr, error) {
	name := p.instanceNetwork(instanceID, tenantID)
	if insp, err := p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{}); err == nil {
		return p.ensureEgressOn(ctx, name, insp.Network.IPAM.Config)
	} else if !errdefs.IsNotFound(err) {
		return netip.Addr{}, fmt.Errorf("inspect network %s: %w", name, err)
	}
	labels := map[string]string{LabelManaged: "true", LabelTenant: tenantID}
	opts := client.NetworkCreateOptions{Driver: "bridge", Labels: labels}
	key, bits := tenantID, tenantSubnetBits
	if p.opts.Egress != nil {
		// 网络里只有实例与代理，不能关闭 icc；内部网络没有外网路由，不同网络之间由 Docker 隔离。
		opts.Internal = true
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
		if err == nil || errdefs.IsConflict(err) {
			insp, ierr := p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
			if ierr != nil {
				return netip.Addr{}, fmt.Errorf("inspect network %s: %w", name, ierr)
			}
			return p.ensureEgressOn(ctx, name, insp.Network.IPAM.Config)
		}
		// 子网与已有网络重叠时换下一个；其他错误直接返回。
		if !strings.Contains(strings.ToLower(err.Error()), "overlap") {
			return netip.Addr{}, fmt.Errorf("create network %s: %w", name, err)
		}
		lastErr = err
	}
	return netip.Addr{}, fmt.Errorf("create network %s: no free /%d in %s: %w", name, bits, p.opts.SubnetPool, lastErr)
}

// ProxyAddr 返回出站代理模式下与实例地址同一实例网络中的代理地址。
func ProxyAddr(instance netip.Addr) netip.Addr {
	return hostAddr(netip.PrefixFrom(instance.Unmap(), instanceSubnetBits).Masked(), egressHost)
}

// hostAddr 返回子网中主机号为 host 的地址。
func hostAddr(subnet netip.Prefix, host byte) netip.Addr {
	b := subnet.Masked().Addr().As4()
	b[3] += host
	return netip.AddrFrom4(b)
}

// ensureEgressOn 确保出站代理容器运行并以固定地址接入实例网络，返回该地址。开放模式下什么也不做。
func (p *Provider) ensureEgressOn(ctx context.Context, netName string, ipam []network.IPAMConfig) (netip.Addr, error) {
	if p.opts.Egress == nil {
		return netip.Addr{}, nil
	}
	if len(ipam) == 0 || !ipam[0].Subnet.Addr().Is4() || ipam[0].Subnet.Bits() != instanceSubnetBits {
		return netip.Addr{}, fmt.Errorf("network %s must have a /%d subnet for the egress proxy", netName, instanceSubnetBits)
	}
	addr := hostAddr(ipam[0].Subnet, egressHost)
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

// ensureEgressContainer 确保本节点的出站代理容器存在并运行：接入外网网络 opengent-egress-out，只读挂载策略目录，
// 非 root、只保留绑定低端口的能力、根文件系统只读。镜像变化时先准备新镜像，再重建并恢复全部托管实例网络。
func (p *Provider) ensureEgressContainer(ctx context.Context) error {
	e := p.opts.Egress
	insp, err := p.cli.ContainerInspect(ctx, egressContainer, client.ContainerInspectOptions{})
	containerExists := err == nil
	if err == nil && (insp.Container.Config.Labels[LabelManaged] != "true" || insp.Container.Config.Labels[LabelEgress] != "true") {
		return fmt.Errorf("container %s exists but is not managed by OpenGent; remove or rename it", egressContainer)
	}
	switch {
	case err == nil && insp.Container.Config.Image == e.Image:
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
		// 镜像不同，下面在所有前置资源准备完成后替换。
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
	if err := p.ensureImage(ctx, e.Image); err != nil {
		return err
	}
	if containerExists {
		if _, err := p.cli.ContainerRemove(ctx, egressContainer, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("remove outdated %s: %w", egressContainer, err)
		}
	}
	policyMount := mount.Mount{Type: mount.TypeBind, Source: e.PolicyDir, Target: "/etc/opengent-egress", ReadOnly: true}
	if e.PolicyVolume != "" {
		policyMount = mount.Mount{Type: mount.TypeVolume, Source: e.PolicyVolume, Target: "/etc/opengent-egress", ReadOnly: true}
	}
	_, err = p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: egressContainer,
		Config: &container.Config{
			Image:  e.Image,
			Cmd:    []string{"run", "--proxy-ip", "auto", "--policy-file", "/etc/opengent-egress/policy.json"},
			Labels: map[string]string{LabelManaged: "true", LabelEgress: "true"},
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
			conflict.Container.Config.Image != e.Image {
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

type egressNetwork struct {
	name string
	addr netip.Addr
}

// managedEgressNetworks 返回由当前 Provider 创建的实例网络及代理固定地址。严格检查标签、名称与 IPAM，
// 避免在代理重建时接入同名但不属于 OpenGent 的网络。
func (p *Provider) managedEgressNetworks(ctx context.Context) ([]egressNetwork, error) {
	res, err := p.cli.NetworkList(ctx, client.NetworkListOptions{
		Filters: client.Filters{}.Add("label", LabelManaged+"=true"),
	})
	if err != nil {
		return nil, fmt.Errorf("list managed networks: %w", err)
	}
	networks := make([]egressNetwork, 0, len(res.Items))
	for _, item := range res.Items {
		instanceID := item.Labels[LabelInstance]
		if instanceID == "" || item.Labels[LabelTenant] == "" || item.Name != p.instanceNetwork(instanceID, "") {
			continue
		}
		insp, err := p.cli.NetworkInspect(ctx, item.ID, client.NetworkInspectOptions{})
		if err != nil {
			return nil, fmt.Errorf("inspect managed network %s: %w", item.Name, err)
		}
		if insp.Network.Labels[LabelManaged] != "true" || insp.Network.Labels[LabelInstance] != instanceID ||
			insp.Network.Labels[LabelTenant] == "" || !insp.Network.Internal || len(insp.Network.IPAM.Config) == 0 ||
			!insp.Network.IPAM.Config[0].Subnet.Addr().Is4() || insp.Network.IPAM.Config[0].Subnet.Bits() != instanceSubnetBits {
			return nil, fmt.Errorf("managed instance network %s has invalid labels or IPAM", item.Name)
		}
		networks = append(networks, egressNetwork{
			name: item.Name,
			addr: hostAddr(insp.Network.IPAM.Config[0].Subnet, egressHost),
		})
	}
	sort.Slice(networks, func(i, j int) bool { return networks[i].name < networks[j].name })
	return networks, nil
}

func (p *Provider) ensureEgressOutNetwork(ctx context.Context) error {
	insp, err := p.cli.NetworkInspect(ctx, egressOutNetwork, client.NetworkInspectOptions{})
	if errdefs.IsNotFound(err) {
		if _, err := p.cli.NetworkCreate(ctx, egressOutNetwork, client.NetworkCreateOptions{
			Driver: "bridge", Labels: map[string]string{LabelManaged: "true", LabelEgress: "true"},
		}); err != nil && !errdefs.IsConflict(err) {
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
		Container:      egressContainer,
		EndpointConfig: &network.EndpointSettings{IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: net.addr}},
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

// InstanceAddr 返回实例容器在其网络中的地址（Node Agent 生成出站代理的策略文件时使用）。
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

// endpoint 返回容器在其网络上的端点：优先当前模式的网络，其次另一模式的网络（切换模式后、实例重建前仍在旧网络上运行）。
func (p *Provider) endpoint(nets map[string]*network.EndpointSettings, instanceID, tenantID string) *network.EndpointSettings {
	for _, name := range []string{p.instanceNetwork(instanceID, tenantID), "og-" + tenantID, "og-" + instanceID + "-net"} {
		if ep := nets[name]; ep != nil {
			return ep
		}
	}
	return nil
}

// subnetCandidates 返回从地址池中挑选 /bits 子网的候选顺序：起点由 key（租户或实例 ID）的哈希决定（同一租户在各节点上
// 倾向于相同子网，便于排查），依次向后尝试，最多 256 个。地址池为空或小于 /bits 时返回 nil。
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
		Name: name, Labels: map[string]string{LabelManaged: "true", LabelInstance: spec.InstanceID, LabelTenant: spec.TenantID},
	})
	if err != nil {
		return fmt.Errorf("create volume %s: %w", name, err)
	}
	return nil
}

func (p *Provider) ensureImage(ctx context.Context, ref string) error {
	if _, err := p.cli.ImageInspect(ctx, ref); err == nil {
		return nil
	} else if !errdefs.IsNotFound(err) {
		return fmt.Errorf("inspect image: %w", err)
	}
	resp, err := p.cli.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	defer func() { _ = resp.Close() }()
	if err := resp.Wait(ctx); err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	return nil
}

// Start 启动已创建的实例。
func (p *Provider) Start(ctx context.Context, instanceID string) error {
	if _, err := p.cli.ContainerStart(ctx, containerName(instanceID), client.ContainerStartOptions{}); err != nil {
		if errdefs.IsNotFound(err) {
			return ErrNotFound
		}
		return fmt.Errorf("start %s: %w", instanceID, err)
	}
	return nil
}

// Stop 优雅停止实例（休眠与停止共用）；grace 为 0 时使用默认值。实例不存在视为已停止。
func (p *Provider) Stop(ctx context.Context, instanceID string, grace time.Duration) error {
	if grace <= 0 {
		grace = p.opts.StopGrace
	}
	secs := int(grace.Seconds())
	if _, err := p.cli.ContainerStop(ctx, containerName(instanceID), client.ContainerStopOptions{Timeout: &secs}); err != nil {
		if errdefs.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("stop %s: %w", instanceID, err)
	}
	return nil
}

// Delete 删除实例容器；keepVolume 为 false 时同时删除持久卷。幂等。
func (p *Provider) Delete(ctx context.Context, instanceID string, keepVolume bool) error {
	if _, err := p.cli.ContainerRemove(ctx, containerName(instanceID), client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove %s: %w", instanceID, err)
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

// removeInstanceNetwork 删除出站代理模式下的实例网络（先断开代理）。开放模式下租户网络保留。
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

// VolumeUsage 是一个实例全部持久卷占用的字节数。
type VolumeUsage struct {
	InstanceID, TenantID string
	Bytes                int64
}

// VolumeUsage 统计本节点上各实例的卷用量（docker system df，按卷标签归属实例；用量计量 G7）。
// 统计会遍历卷中的文件，开销较大，调用方应低频调用。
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

// Status 返回实例的实际状态。
func (p *Provider) Status(ctx context.Context, instanceID string) (Status, error) {
	insp, err := p.cli.ContainerInspect(ctx, containerName(instanceID), client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return Status{InstanceID: instanceID, State: StateMissing}, nil
	}
	if err != nil {
		return Status{}, fmt.Errorf("inspect %s: %w", instanceID, err)
	}
	return statusOf(instanceID, insp.Container.State), nil
}

// List 返回本节点上全部由 OpenGent 管理的实例（按标签），用于启动或重连后的全量对账。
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
		if id == "" {
			continue
		}
		st := StateStopped
		if c.State == container.StateRunning {
			st = StateRunning
		}
		out = append(out, Status{InstanceID: id, State: st, Detail: string(c.State)})
	}
	return out, nil
}

// Dial 经实例网络连到实例容器的端口（Runtime Agent 的 mTLS 转发端口，D-011）。
func (p *Provider) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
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
	return d.DialContext(ctx, "tcp", netip.AddrPortFrom(ep.IPAddress, uint16(port)).String()) //nolint:gosec // 端口来自 uint32 协议字段，超出范围时连接失败
}

// Capacity 是节点资源与能力（来自 docker info）。
type Capacity struct {
	CPUMillis       int64
	MemoryBytes     int64
	SandboxRuntimes []string
	CgroupVersion   string
	Kernel          string
	OS              string
	Arch            string
	ServerVersion   string
	// DockerRootDir 是 Docker 数据目录，实例卷所在的文件系统，用于统计磁盘容量。
	DockerRootDir string
}

// Info 读取节点资源与 Docker 能力（需求文档 §8.7"能力上报"）。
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

// RunningUsage 汇总运行中实例的资源上限（调度用的已分配量，不是实时用量）。
func (p *Provider) RunningUsage(ctx context.Context) (cpuMillis, memoryBytes int64, running int, err error) {
	res, err := p.cli.ContainerList(ctx, client.ContainerListOptions{
		Filters: client.Filters{}.Add("label", LabelManaged+"=true"),
	})
	if err != nil {
		return 0, 0, 0, fmt.Errorf("list containers: %w", err)
	}
	for _, c := range res.Items {
		insp, err := p.cli.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			continue
		}
		cpuMillis += insp.Container.HostConfig.NanoCPUs / 1_000_000
		memoryBytes += insp.Container.HostConfig.Memory
		running++
	}
	return cpuMillis, memoryBytes, running, nil
}

func statusOf(instanceID string, st *container.State) Status {
	if st == nil {
		return Status{InstanceID: instanceID, State: StateStopped}
	}
	if st.Running {
		return Status{InstanceID: instanceID, State: StateRunning, Detail: string(st.Status)}
	}
	detail := string(st.Status)
	if st.ExitCode != 0 {
		detail += " (exit " + strconv.Itoa(st.ExitCode) + ")"
	}
	return Status{InstanceID: instanceID, State: StateStopped, Detail: detail}
}

// specHash 是决定容器配置的规格摘要。
func specHash(s Spec) string {
	b, _ := json.Marshal(s) // Spec 只含可序列化字段；map 键在 JSON 中按序输出
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// EgressLogs 跟随出站代理容器的日志（标准输出与标准错误合并），从 since 开始；容器不存在时返回 ErrNotFound。
// Node Agent 从中读取拦截记录（N5）。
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
	return pr, nil
}
