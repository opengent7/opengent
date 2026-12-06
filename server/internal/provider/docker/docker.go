// Package docker 是 Docker 执行目标的 Provider（需求文档 §8.4；资源映射见 docs/design/plan-execution-runtime.md 第 4 节）。
//
// 每个实例对应：容器 og-{实例 ID}、持久卷 og-{实例 ID}-home（/home/agent）与 og-{实例 ID}-workspace（/workspace）。
// 开放模式接入租户网络 og-{租户 ID}；出站代理模式接入每实例网络 og-{实例 ID}-net，默认使用由宿主机 nftables
// 保护的路由 bridge，关闭宿主机防火墙时使用 Docker internal 网络。所有资源带 opengent.* 标签，Node Agent 重启后按标签对账。
// 不发布端口，Node Agent 经相应实例网络访问 Runtime Agent 的转发端口；不对运行中的实例使用 docker cp。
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

	"github.com/opengent7/opengent/server/internal/provider"
)

// 标签（对账依据）。
const (
	// LabelManaged 标记可由 OpenGent 对账和清理的资源。
	LabelManaged = "opengent.managed"
	// LabelInstance 标记资源所属的实例，构建容器不带此标签。
	LabelInstance = "opengent.instance_id"
	LabelTenant   = "opengent.tenant_id"
	// LabelSpecHash 是生成容器时的规格摘要；规格变化时重建容器（保留卷）。
	LabelSpecHash = "opengent.spec_hash"
	// LabelScope 是 Options.Scope：同一台主机上先后运行的不同部署（例如本机开发环境与端到端测试的 Compose 项目）各自的
	// 资源。未设置 Scope 时不写这个标签，没有该标签的资源属于空 Scope（与引入它之前相同）。
	LabelScope = "opengent.scope"
)

// 实例状态（节点观测，与 proto InstanceStatus.state 一致）。
const (
	StateRunning = "running"
	StateStopped = "stopped"
	StateMissing = "missing"
)

// ErrNotFound 表示实例不存在。
var ErrNotFound = errors.New("instance not found")

var errRoutedIPv6 = errors.New("routed instance network has IPv6 enabled")

const bridgeMasqueradeOption = "com.docker.network.bridge.enable_ip_masquerade"

// gatewayPriorityAPIVersion 是 Docker Engine 首次支持 EndpointSettings.GwPriority 的 API 版本。
// 路由实例网络会给代理增加多个具有网关的 endpoint；低于此版本时 Docker 可能改选实例网络为默认路由。
const gatewayPriorityAPIVersion = "1.48"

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
	// RegistryToken 是镜像在平台仓库时控制面签发的短期拉取令牌（单个仓库的 pull）；为空时匿名拉取。
	// 只传给本次 ImagePull，不写日志、不落盘。
	RegistryToken string
	// AgentPackages 是只读挂载到 /opt/opengent/agents/{agent}/{version} 的 Agent 制品（Node Agent 已在节点缓存中准备好，
	// PRD §9.7）。计入规格摘要：版本变化时重建容器。
	AgentPackages []AgentPackageMount `json:",omitempty"`
	// AgentPackagesStrict 为真时镜像结构不合规（制品挂载点越出镜像 rootfs）让 Ensure 失败（默认跳过该制品）。
	// 只有 SSH 节点（systemd）使用：Docker 在容器 rootfs 内解析挂载点。不计入规格摘要。
	AgentPackagesStrict bool `json:"-"`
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

// gVisor（runsc）看不到 Docker 在容器网络命名空间中为内嵌 DNS（127.0.0.11）设置的转发规则，实例里的域名解析会全部失败。
// 这类实例改为只读挂载一份直接指向出站代理的 resolv.conf；文件写在策略目录的 resolv/ 下，随实例删除。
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

// resolvMounts 返回 gVisor 实例的 resolv.conf 挂载：Node Agent 运行在容器中时从共享卷按子路径挂载，否则绑定宿主机文件。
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

// Status 是实例的实际状态。
type Status struct {
	InstanceID string
	State      string
	Detail     string
	// RuntimeToken 标识当前容器实体（Container.ID，不含易随 unless-stopped 自重启变化的 StartedAt），
	// 用于节点回滚 N-1 重建容器后再升级时识别容器实体代次变化，且不被 Docker 引擎自重启误判（D-126）。
	RuntimeToken string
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
	// Egress 非空时启用出站代理（需求文档 §8.6.7；M1b N2）：每个实例一个隔离网络，实例只能经本节点的出站代理访问外网。
	// 为空时为本地开发的开放模式（租户网络可以直接出站），生产模式下 Node Agent 拒绝以开放模式启动。
	Egress *EgressOptions
	// Scope 非空时写在本 Provider 创建的实例容器、卷、网络与出站代理上（LabelScope）；出站代理只接入同一 Scope 的实例网络，
	// 实例列表与已分配量也只算同一 Scope 的实例。用于同一主机上先后运行的不同部署（例如端到端测试的 Compose 项目）互不
	// 接管对方遗留的资源。宿主机防火墙的默认拒绝与应急停止仍覆盖全部托管网络（安全兜底不按 Scope 缩小）。
	Scope string
	// AgentPackageDir 是 Agent 制品的节点缓存目录（宿主机路径）；AgentPackageVolume 非空时改为从该 Docker 卷按子路径挂载
	// （Node Agent 运行在容器中、缓存目录是同一个卷的挂载点）。两者都为空时不挂载制品。
	AgentPackageDir    string
	AgentPackageVolume string
}

// EgressOptions 是出站代理的配置。
type EgressOptions struct {
	// Image 是出站代理镜像（opengent-egress）。
	Image string
	// PolicyDir 是宿主机上存放策略文件 policy.json 的目录，只读挂载进代理容器（Node Agent 写入）。
	PolicyDir string
	// PolicyVolume 非空时改为把该 Docker 卷只读挂载进代理容器（Node Agent 本身运行在容器中、与代理共用该卷时使用）。
	PolicyVolume string
	// Routed 让实例网络具有宿主机默认路由。它只允许与先于 Docker Provider 安装的宿主机默认拒绝防火墙一起使用，
	// 使绕过代理的直连请求到达宿主机并被记录；实例容器不会由 Docker 自动重启。
	Routed bool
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
	startBarrier     func(context.Context, func() error) error
	// kernelWithoutIPv6 表示宿主机内核没有 IPv6 协议栈（例如 ipv6.disable=1）。此时容器里不存在
	// net.ipv6.* sysctl，Docker 设置它们会让容器创建失败；内核没有 IPv6 也就不存在 IPv6 绕行。
	kernelWithoutIPv6 bool
	// imageUse 与 imagePolicy 用于租户镜像的 LRU 回收（自定义镜像 CI5，image_cache.go）。
	imageUse imageUse
	// imagePolicy 可由控制面下发的节点设置随时替换（第 78 项），与回收并发读取。
	imagePolicy atomic.Pointer[ImageCachePolicy]
	// imageFilter 进一步限定回收的镜像（测试只回收自己创建的镜像）。
	imageFilter func(refs []string) bool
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
	return &Provider{cli: cli, opts: opts, kernelWithoutIPv6: kernelWithoutIPv6(ipv6ProcDir), imageUse: imageUse{started: time.Now()}}, nil
}

// ipv6ProcDir 只在内核加载了 IPv6 协议栈时存在；用 sysctl 关闭 IPv6 时目录仍在。
const ipv6ProcDir = "/proc/sys/net/ipv6"

// kernelWithoutIPv6 假定 Docker 与 Node Agent 共用同一个 Linux 内核（Node Agent 管理本机 Docker）。
// 非 Linux（如开发机上的 Docker Desktop）无法从本机判断，保持设置 sysctl。
func kernelWithoutIPv6(procDir string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	_, err := os.Stat(procDir)
	return errors.Is(err, fs.ErrNotExist)
}

// Close 释放 Docker 客户端。
func (p *Provider) Close() error { return p.cli.Close() }

// SetStartBarrier 设置 ContainerStart 前的安全门。Node Agent 用它把最终防火墙检查和容器启动
// 与故障隔离串行化；镜像拉取、卷和停止态容器创建不在安全门内。
func (p *Provider) SetStartBarrier(barrier func(context.Context, func() error) error) {
	p.startBarrier = barrier
}

func containerName(id string) string { return "og-" + id }
func homeVolume(id string) string    { return "og-" + id + "-home" }
func workVolume(id string) string    { return "og-" + id + "-workspace" }

// instanceNetwork 返回实例所在的网络名。开放模式下同一租户的实例共用租户网络 og-{租户}（icc=false，实例之间不能互访）。
// 出站代理模式下每个实例一个隔离网络 og-{实例}-net（D-031）：Docker 的 icc=false 会同时挡住实例到代理的流量，
// 无法只放行代理，因此用"一个实例一个网络"隔离实例，代理接入每个实例网络。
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

// Ensure 幂等地把实例调和到"已创建并运行"：确保网络、卷、镜像与容器存在；规格变化时重建容器（卷保留）。
func (p *Provider) Ensure(ctx context.Context, spec Spec) error {
	_, err := p.EnsureWithID(ctx, spec)
	return err
}

// EnsureWithID 调和实例容器并返回当前实例对应的不可变 Docker Container.ID（无需额外 Inspect），
// 供 Node Agent 在 WAL 中绑定当前 Ensure 代次的容器实体并在受保护 Stop 时按不可变 ID 停机（D-126）。
func (p *Provider) EnsureWithID(ctx context.Context, spec Spec) (string, error) {
	if spec.InstanceID == "" || spec.TenantID == "" || spec.Image == "" {
		return "", errors.New("instance id, tenant id and image are required")
	}
	egressIP, err := p.ensureNetwork(ctx, spec.InstanceID, spec.TenantID)
	if err != nil {
		return "", err
	}
	for _, v := range []string{homeVolume(spec.InstanceID), workVolume(spec.InstanceID)} {
		if err := p.ensureVolume(ctx, v, spec); err != nil {
			return "", err
		}
	}
	if err := p.ensureImage(ctx, spec.Image, spec.RegistryToken); err != nil {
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
		// 规格变化（镜像、资源、运行时）：重建容器，卷不动。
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
		// 宿主机重启时 nftables 规则可能尚未恢复。由 Node Agent 在默认拒绝规则就绪后按平台期望状态重新 Ensure，
		// 不能让 Docker 抢先启动具有默认路由的实例。
		restartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
		if !p.kernelWithoutIPv6 {
			sysctls = routedIPv6Sysctls()
		}
	}
	host := &container.HostConfig{
		// 内部网络可由 Docker 自动恢复；具有默认路由的网络必须等 Node Agent 先恢复宿主机防火墙。
		RestartPolicy: restartPolicy,
		// 去掉全部 capabilities，只保留 og-init 切换用户所需的两项（plan-execution-runtime 第 2 节）。
		CapDrop:        []string{"ALL"},
		CapAdd:         []string{"SETUID", "SETGID"},
		SecurityOpt:    []string{"no-new-privileges"},
		Sysctls:        sysctls,
		ReadonlyRootfs: p.opts.ReadOnlyRootfs,
		Tmpfs: map[string]string{ //nolint:gosec // 挂载点路径，不是凭据
			"/tmp": "rw,nosuid,nodev,size=1g", "/run": "rw,nosuid,nodev,size=64m",
			"/var/lib/opengent-runtime": "rw,nosuid,nodev,noexec,size=16m",
			// 实例绑定的密钥（G4，D-032）：只在内存中，归 agent（Runtime 镜像约定的 uid 10001）所有。
			"/run/opengent/secrets": "rw,nosuid,nodev,noexec,size=4m,uid=10001,gid=10001,mode=0700",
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

// ensureNetwork 确保实例所在的网络存在，返回出站代理在该网络中的地址（开放模式下为无效地址）。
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
	// NetworkInspect 是只读调用，并已让 Docker client 完成 API 协商；必须在创建路由网络前拒绝
	// 不支持网关优先级的 daemon，避免代理随后把实例 bridge 误选为默认出口。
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
			// 禁用实例 bridge 的 SNAT，作为 nftables 规则短暂丢失时的额外公网出站防线。
			// 代理容器通过独立的 egress-out 网络访问外网，因此这里不会影响代理出站。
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
				// NetworkCreate 与另一个调和发生冲突时，旧 internal 网络可能刚被上面的校验安全删除；
				// 使用同一候选地址立即补建一次，不让未校验的冲突网络进入代理。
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
		// 子网与已有网络重叠时换下一个；其他错误直接返回。
		if !strings.Contains(strings.ToLower(err.Error()), "overlap") {
			return netip.Addr{}, fmt.Errorf("create network %s: %w", name, err)
		}
		lastErr = err
	}
	return netip.Addr{}, fmt.Errorf("create network %s: no free /%d in %s: %w", name, bits, p.opts.SubnetPool, lastErr)
}

// ensureNetworkMode 校验已有实例网络，并在安全时把旧内部网络迁移为受宿主机防火墙保护的路由网络。
// 返回 true 表示旧网络已删除，调用方需要重新创建。运行中的实例不会被自动重建。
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

// ensureEgressContainer 确保本节点的出站代理容器存在并运行：接入外网网络 opengent-egress-out，只读挂载策略目录，
// 非 root、只保留绑定低端口的能力、根文件系统只读。镜像变化时先准备新镜像，再重建并恢复全部托管实例网络。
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
		// 镜像、策略挂载或 Scope 不同（例如同一主机上另一个部署留下的代理），下面在所有前置资源准备完成后替换。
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

// egressPolicyTarget 是出站代理容器内策略目录的挂载点。
const egressPolicyTarget = "/etc/opengent-egress"

// egressContainerCurrent 报告已有的出站代理是否按本 Provider 的配置创建：同一 Scope、同一策略来源（卷名或宿主机目录）。
// 同一主机上另一个部署留下的代理（例如端到端测试与本机开发环境各用自己的策略卷）读的是别的策略文件，必须替换。
func (p *Provider) egressContainerCurrent(c container.InspectResponse) bool {
	if c.Config == nil || !p.inScope(c.Config.Labels) || p.opts.Egress == nil {
		return false
	}
	e := p.opts.Egress
	want := mount.Mount{Type: mount.TypeBind, Source: e.PolicyDir}
	if e.PolicyVolume != "" {
		want = mount.Mount{Type: mount.TypeVolume, Source: e.PolicyVolume}
	}
	// 先看创建时的配置（原样返回，本 Provider 创建的代理总能匹配，不会反复重建），再看运行时的挂载（其他方式创建的代理）。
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
	// scope 是网络的 LabelScope（没有时为空）。
	scope string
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

// RoutedEgressSubnets 返回已有托管路由实例网络的子网。Node Agent 在创建或启动任何网络、实例前，
// 用这些子网恢复默认拒绝；因此修改地址池配置不会让旧网络出现无保护窗口。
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

// inScope 报告带 labels 的资源是否属于本 Provider 的 Scope（没有 LabelScope 的资源属于空 Scope）。
func (p *Provider) inScope(labels map[string]string) bool {
	return labels[LabelScope] == p.opts.Scope
}

// scoped 在 labels 上写入 Scope（未设置 Scope 时不写），返回 labels。
func (p *Provider) scoped(labels map[string]string) map[string]string {
	if p.opts.Scope != "" {
		labels[LabelScope] = p.opts.Scope
	}
	return labels
}

// managedEgressNetworks 返回由当前 Provider 创建的实例网络及代理固定地址。严格检查标签、名称与 IPAM，
// 避免在代理重建时接入同名但不属于 OpenGent 的网络。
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
			// 另一个部署（Scope）的实例网络：不接入本节点的代理（宿主机防火墙仍按全部托管网络默认拒绝）
			continue
		}
		networks = append(networks, egressNetwork{
			name: network.name,
			addr: hostAddr(network.subnet, egressHost),
		})
	}
	return networks, nil
}

// ValidateEgressNetworkMode 在 Node Agent 进行任何代理调和前检查已有实例网络。关闭宿主机防火墙时，
// 只要发现一个具有外网路由的托管网络就拒绝启动，避免配置切换意外放开现有实例。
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

// CheckRoutedEgressSupport 检查 Docker Engine 是否支持路由出站模式（EndpointSettings.GwPriority）。
// 版本在第一次请求时协商，调用前应已经向 Docker 发过请求（例如 RoutedEgressSubnets）。Node Agent 在安装
// 宿主机防火墙之前调用它：版本不够时不能先留下一张默认拒绝的 nftables 表再退出。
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
		// 实例 endpoint 使用默认优先级 0；固定外网 endpoint 为 1，后续接入任意实例网络都不会改选默认路由。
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
			// 路由模式的外网 endpoint 优先级为 1；实例 endpoint 保持 0，不能成为代理默认出口。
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
		Name: name, Labels: p.scoped(map[string]string{LabelManaged: "true", LabelInstance: spec.InstanceID, LabelTenant: spec.TenantID}),
	})
	if err != nil {
		return fmt.Errorf("create volume %s: %w", name, err)
	}
	return nil
}

func (p *Provider) ensureImage(ctx context.Context, ref, registryToken string) error {
	if IsTenantImageRef(ref) {
		p.imageUse.touch(ref, time.Now())
	}
	if _, err := p.cli.ImageInspect(ctx, ref); err == nil {
		return nil
	} else if !errdefs.IsNotFound(err) {
		return fmt.Errorf("inspect image: %w", err)
	}
	opts := client.ImagePullOptions{}
	if registryToken != "" {
		auth, err := RegistryAuthHeader(registryToken)
		if err != nil {
			return err
		}
		opts.RegistryAuth = auth
	}
	resp, err := p.cli.ImagePull(ctx, ref, opts)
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

// Stop 优雅停止实例（休眠与停止共用）；grace 为 0 时使用默认值。实例不存在视为已停止。
func (p *Provider) Stop(ctx context.Context, instanceID string, grace time.Duration) error {
	return p.StopContainer(ctx, instanceID, "", grace)
}

// StopContainer 当 expectedContainerID 非空时按不可变 Docker Container.ID 执行 ContainerStop，
// 彻底消除核验容器身份与按可变容器名停机之间的 TOCTOU 窗口；若原容器已消失但同名新容器已接管，返回 provider.ErrStaleStop（D-126）。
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
			// 原容器 ID 已不存在：确认同名替换容器是否已接管；已接管则回报 STALE_STOP（绝不把旧停止记为成功）。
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

// StopRoutedInstances 停止本 Provider 严格识别出的路由网络实例。宿主机防火墙无法恢复时调用它，
// 以可逆方式关闭仍可能直连宿主机或其他私网的工作负载；卷与网络均保留，防火墙恢复后由控制面对账重启。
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
		// 安全隔离优先：逐实例优雅等待会把暴露窗口放大到 N×grace。timeout=0 会立即终止进程，
		// 但容器、卷和网络均保留，防火墙恢复后由控制面对账重新启动。
		zero := 0
		if _, err := p.cli.ContainerStop(ctx, name, client.ContainerStopOptions{Timeout: &zero}); err != nil {
			errs = append(errs, fmt.Errorf("emergency stop %s: %w", network.instanceID, err))
			continue
		}
		stopped++
	}
	return stopped, errors.Join(errs...)
}

// Delete 删除实例容器；keepVolume 为 false 时同时删除持久卷。幂等。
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
	st := statusOf(instanceID, insp.Container.State)
	if insp.Container.ID != "" {
		st.RuntimeToken = insp.Container.ID
	}
	return st, nil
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

// Dial 经实例网络连到实例容器的端口（Runtime Agent 的 mTLS 转发端口，D-011）。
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

// ExternalUsage 汇总运行中、没有 OpenGent 管理标签的容器的资源上限（调度时从节点容量中扣除）。未设上限的容器无法估算，
// 不计入；CPU 上限取 --cpus，未设时取 --cpu-quota / --cpu-period。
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

// defaultCFSPeriodUs 是 Linux CFS 未显式指定 --cpu-period 时的默认周期（100ms）。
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

// RunningUsage 汇总运行中实例的资源上限（调度用的已分配量，不是实时用量）。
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
			continue // 列出之后被删除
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
	return &egressLogReader{PipeReader: pr, source: rc}, nil
}

type egressLogReader struct {
	*io.PipeReader
	source io.Closer
}

// Close 同时关闭解复用管道与 Docker 日志流，避免无新日志时读取 goroutine 悬挂。
func (r *egressLogReader) Close() error {
	return errors.Join(r.PipeReader.Close(), r.source.Close())
}

// RegistryAuthHeader 把仓库令牌编码为 ImagePullOptions.RegistryAuth（X-Registry-Auth：base64url 的 AuthConfig JSON）。
// registrytoken 让 Docker 直接以 Bearer 发送该令牌，不经仓库的 token 接口换取。
func RegistryAuthHeader(token string) (string, error) {
	b, err := json.Marshal(registry.AuthConfig{RegistryToken: token}) //nolint:gosec // X-Registry-Auth 本身就是要发给 Docker 的凭据
	if err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(b), nil
}
