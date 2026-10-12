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
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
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
	// SubnetPool 是租户网络的地址池（例如 10.213.0.0/16），每个租户网络分配其中一个 /24。
	// 为空时由 Docker 默认地址池分配；Docker 默认池可能与宿主机所在局域网冲突，导致 Node Agent 访问不到实例。
	SubnetPool netip.Prefix
}

// Provider 管理本节点上的 Docker 实例。
type Provider struct {
	cli  *client.Client
	opts Options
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
	return &Provider{cli: cli, opts: opts}, nil
}

// Close 释放 Docker 客户端。
func (p *Provider) Close() error { return p.cli.Close() }

func containerName(id string) string { return "og-" + id }
func homeVolume(id string) string    { return "og-" + id + "-home" }
func workVolume(id string) string    { return "og-" + id + "-workspace" }
func tenantNetwork(t string) string  { return "og-" + t }

// Ensure 幂等地把实例调和到"已创建并运行"：确保网络、卷、镜像与容器存在；规格变化时重建容器（卷保留）。
func (p *Provider) Ensure(ctx context.Context, spec Spec) error {
	if spec.InstanceID == "" || spec.TenantID == "" || spec.Image == "" {
		return errors.New("instance id, tenant id and image are required")
	}
	if err := p.ensureNetwork(ctx, spec.TenantID); err != nil {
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
		Tmpfs: map[string]string{
			"/tmp": "rw,nosuid,nodev,size=1g", "/run": "rw,nosuid,nodev,size=64m",
			"/var/lib/opengent-runtime": "rw,nosuid,nodev,noexec,size=16m",
		},
		Mounts: []mount.Mount{
			{Type: mount.TypeVolume, Source: homeVolume(spec.InstanceID), Target: "/home/agent"},
			{Type: mount.TypeVolume, Source: workVolume(spec.InstanceID), Target: "/workspace"},
		},
		Resources: container.Resources{
			NanoCPUs: spec.CPUMillis * 1_000_000, Memory: spec.MemoryBytes, PidsLimit: &pids,
		},
		Runtime:     spec.SandboxRuntime,
		NetworkMode: container.NetworkMode(tenantNetwork(spec.TenantID)),
	}
	_, err := p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:       containerName(spec.InstanceID),
		Config:     &container.Config{Image: spec.Image, Cmd: spec.Cmd, Env: env, Labels: labels, Hostname: spec.InstanceID},
		HostConfig: host,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			tenantNetwork(spec.TenantID): {},
		}},
	})
	if err != nil {
		return fmt.Errorf("create %s: %w", containerName(spec.InstanceID), err)
	}
	return nil
}

// ensureNetwork 确保租户网络存在。容器之间禁止互访（icc=false）；M1a 不限制出站，
// M1b 改为内部网络 + 出站代理（D-012）。
func (p *Provider) ensureNetwork(ctx context.Context, tenantID string) error {
	name := tenantNetwork(tenantID)
	if _, err := p.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{}); err == nil {
		return nil
	} else if !errdefs.IsNotFound(err) {
		return fmt.Errorf("inspect network %s: %w", name, err)
	}
	opts := client.NetworkCreateOptions{
		Driver:  "bridge",
		Options: map[string]string{"com.docker.network.bridge.enable_icc": "false"},
		Labels:  map[string]string{LabelManaged: "true", LabelTenant: tenantID},
	}
	candidates := subnetCandidates(p.opts.SubnetPool, tenantID)
	if len(candidates) == 0 {
		_, err := p.cli.NetworkCreate(ctx, name, opts)
		if err != nil && !errdefs.IsConflict(err) {
			return fmt.Errorf("create network %s: %w", name, err)
		}
		return nil
	}
	var lastErr error
	for _, subnet := range candidates {
		opts.IPAM = &network.IPAM{Config: []network.IPAMConfig{{Subnet: subnet}}}
		_, err := p.cli.NetworkCreate(ctx, name, opts)
		if err == nil || errdefs.IsConflict(err) {
			return nil
		}
		// 子网与已有网络重叠时换下一个；其他错误直接返回。
		if !strings.Contains(strings.ToLower(err.Error()), "overlap") {
			return fmt.Errorf("create network %s: %w", name, err)
		}
		lastErr = err
	}
	return fmt.Errorf("create network %s: no free /24 in %s: %w", name, p.opts.SubnetPool, lastErr)
}

// subnetCandidates 返回从地址池中为租户挑选 /24 的候选顺序：起点由租户 ID 的哈希决定（同一租户在各节点上倾向于
// 相同子网，便于排查），依次向后尝试，最多 64 个。地址池为空或小于 /24 时返回 nil。
func subnetCandidates(pool netip.Prefix, tenantID string) []netip.Prefix {
	if !pool.IsValid() || !pool.Addr().Is4() || pool.Bits() > 24 {
		return nil
	}
	count := 1 << (24 - pool.Bits())
	h := fnv.New32a()
	_, _ = h.Write([]byte(tenantID))
	start := int(h.Sum32() % uint32(count)) //nolint:gosec // count <= 2^24
	base := pool.Masked().Addr().As4()
	baseN := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8
	out := make([]netip.Prefix, 0, min(count, 64))
	for i := 0; i < min(count, 64); i++ {
		n := baseN + uint32((start+i)%count)<<8 //nolint:gosec // 同上
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], n)
		out = append(out, netip.PrefixFrom(netip.AddrFrom4(b), 24))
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

// Dial 经租户网络连到实例容器的端口（Runtime Agent 的 mTLS 转发端口，D-011）。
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
	tenant := insp.Container.Config.Labels[LabelTenant]
	ep := insp.Container.NetworkSettings.Networks[tenantNetwork(tenant)]
	if ep == nil || !ep.IPAddress.IsValid() {
		return nil, fmt.Errorf("instance %s has no address on its tenant network", instanceID)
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
