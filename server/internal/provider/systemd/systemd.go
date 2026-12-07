package systemd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/netns"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

// Options 是 Provider 配置。
type Options struct {
	// DataDir 存放展平的 rootfs（runtimes/）、实例数据（instances/）与分配记录，默认 /var/lib/opengent。
	DataDir string
	// UnitDir 是单元文件目录，默认 /etc/systemd/system。
	UnitDir string
	// UIDBase 是实例主机 UID 的起点（每个实例两个），默认 200000。
	UIDBase int
	// MaxInstances 是本节点的实例上限（UID 与端口区间的大小），默认 1000。
	MaxInstances int
	// InsecureRegistries 是经明文 HTTP 拉取的仓库（回环与私有地址总是明文）。
	InsecureRegistries []string
	// StopGrace 是优雅停止的等待时间，默认 10 秒。
	StopGrace time.Duration
	// TasksMax 是实例的进程数上限，默认 4096。
	TasksMax int64
	// CreateUsers 为真时为每个实例创建主机用户 og-<短 ID>（便于在 ps 等工具中识别）；UID 不依赖它。
	CreateUsers bool
	// Run 执行主机命令（systemctl、useradd 等），测试中替换。
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Pull 拉取镜像并返回 rootfs 路径，测试中替换。
	Pull func(ctx context.Context, image, registryToken string) (string, error)
	// Chown 修改属主，默认 os.Chown（测试中替换：非 root 不能把目录交给其他 UID）。
	Chown func(name string, uid, gid int) error
	// NetNS 管理实例的网络命名空间，默认 netns 包（测试中替换）。
	NetNS NetNS
	// Egress 在实例的命名空间中提供出站入口；为空时实例没有任何出站（测试）。
	Egress EgressEntries
	// AgentPackageDir 是 Agent 制品的节点缓存（PRD §9.7），由 Node Agent 准备；为空时不挂载制品。默认放在
	// <DataDir>/runtimes/.agent-packages：与展平的 rootfs 同在 SELinux bin_t 目录下（实例能执行其中的 CLI），rootfs 回收
	// 跳过以 . 开头的目录。
	AgentPackageDir string
}

// NetNS 创建、删除并进入命名网络命名空间（*netns 包的函数满足）。
type NetNS interface {
	// Create 创建命名空间，已存在时复用。
	Create(name string) error
	// Delete 删除命名空间的持久引用。
	Delete(name string) error
	// Do 在命名空间中执行回调，完成后恢复原命名空间。
	Do(name string, fn func() error) error
	// Path 返回可供 systemd 使用的命名空间路径。
	Path(name string) string
}

// EgressEntries 是实例命名空间中的出站入口（*HostEgress 满足）。
type EgressEntries interface {
	// Start 为实例创建出站入口，已启动时保持原入口。
	Start(instanceID, ns string, key netip.Addr) error
	// Stop 关闭实例的监听套接字与已有出站连接。
	Stop(instanceID string)
}

type realNetNS struct{}

// Create 创建命名网络命名空间，已有时复用。
func (realNetNS) Create(name string) error { return netns.Create(name) }

// Delete 删除命名空间的持久引用。
func (realNetNS) Delete(name string) error { return netns.Delete(name) }

// Do 在指定网络命名空间中执行回调后恢复调用线程。
func (realNetNS) Do(name string, fn func() error) error { return netns.Do(name, fn) }

// Path 返回供 systemd 单元使用的命名空间路径。
func (realNetNS) Path(name string) string { return netns.Path(name) }

// record 是一个实例的分配与规格（持久化在 DataDir/systemd-instances.json）。
type record struct {
	Slot        int    `json:"slot"`
	TenantID    string `json:"tenant_id"`
	Image       string `json:"image"`
	Rootfs      string `json:"rootfs"`
	CPUMillis   int64  `json:"cpu_millis"`
	MemoryBytes int64  `json:"memory_bytes"`
	// AgentPackages 是单元挂载的制品（SHA-256），节点缓存回收时跳过。
	AgentPackages []string `json:"agent_packages,omitempty"`
}

// Provider 实现 nodeagent.Provider（SSH 目标）。
type Provider struct {
	o  Options
	mu sync.Mutex
	// pullMu：Ensure（拉取 rootfs 到记录引用）持读锁，rootfs 回收持写锁（rootfs_gc.go）。
	pullMu    sync.RWMutex
	recs      map[string]record
	stateFile string
	// rootfsTTL 是展平 rootfs 不再被引用后保留的时间（纳秒，0 表示 RootfsUnreferencedTTL）；可由控制面下发的节点设置随时
	// 替换（第 78 项）。
	rootfsTTL atomic.Int64
}

// New 创建 Provider，读取已有的分配记录。
func New(o Options) (*Provider, error) {
	if o.DataDir == "" {
		o.DataDir = "/var/lib/opengent"
	}
	if o.UnitDir == "" {
		o.UnitDir = "/etc/systemd/system"
	}
	if o.UIDBase == 0 {
		o.UIDBase = 200000
	}
	if o.MaxInstances == 0 {
		o.MaxInstances = 1000
	}
	if o.StopGrace == 0 {
		o.StopGrace = 10 * time.Second
	}
	if o.TasksMax == 0 {
		o.TasksMax = 4096
	}
	if o.Run == nil {
		o.Run = runCommand
	}
	if o.Chown == nil {
		o.Chown = os.Chown
	}
	if o.NetNS == nil {
		o.NetNS = realNetNS{}
	}
	p := &Provider{o: o, recs: map[string]record{}, stateFile: filepath.Join(o.DataDir, "systemd-instances.json")}
	if o.Pull == nil {
		p.o.Pull = func(ctx context.Context, image, registryToken string) (string, error) {
			return pullRootfs(ctx, filepath.Join(o.DataDir, "runtimes"), image, registryToken, o.InsecureRegistries)
		}
	}
	b, err := os.ReadFile(p.stateFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &p.recs); err != nil {
			return nil, fmt.Errorf("parse %s: %w", p.stateFile, err)
		}
	}
	return p, nil
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // 固定的系统命令
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// Close 实现与 docker.Provider 相同的接口。
func (p *Provider) Close() error { return nil }

func (p *Provider) identity(r record) Identity {
	return Identity{AgentUID: p.o.UIDBase + 2*r.Slot, RuntimeUID: p.o.UIDBase + 2*r.Slot + 1}
}

func (p *Provider) instanceDir(id string) string { return filepath.Join(p.o.DataDir, "instances", id) }

func (p *Provider) saveLocked() error {
	b, err := json.MarshalIndent(p.recs, "", "  ")
	if err != nil {
		return err
	}
	tmp := p.stateFile + ".tmp"
	if err := os.MkdirAll(p.o.DataDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.stateFile)
}

// allocate 返回实例的记录，没有时分配最小的空闲槽位。
func (p *Provider) allocate(spec docker.Spec) (record, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.recs[spec.InstanceID]
	if !ok {
		used := map[int]bool{}
		for _, x := range p.recs {
			used[x.Slot] = true
		}
		r.Slot = -1
		for i := 0; i < p.o.MaxInstances; i++ {
			if !used[i] {
				r.Slot = i
				break
			}
		}
		if r.Slot < 0 {
			return r, fmt.Errorf("the node has no free instance slot (max %d)", p.o.MaxInstances)
		}
	}
	r.TenantID, r.Image, r.CPUMillis, r.MemoryBytes = spec.TenantID, spec.Image, spec.CPUMillis, spec.MemoryBytes
	p.recs[spec.InstanceID] = r
	return r, p.saveLocked()
}

func (p *Provider) lookup(id string) (record, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.recs[id]
	return r, ok
}

// nsName 返回实例网络命名空间的名称。
func nsName(instanceID string) string {
	return "opengent-" + strings.TrimPrefix(shortName(instanceID), "og-")
}

func shortName(instanceID string) string {
	s := strings.ToLower(strings.TrimPrefix(instanceID, "ins_"))
	if len(s) > 12 {
		s = s[len(s)-12:]
	}
	return "og-" + s
}

// Ensure 创建或启动实例（幂等）：拉取并展平镜像，准备身份、目录、账户文件、环境文件与单元，然后启动单元。已在运行的
// 实例只更新文件，不重启。
func (p *Provider) Ensure(ctx context.Context, spec docker.Spec) error {
	if len(spec.Cmd) > 0 {
		return errors.New("custom commands are not supported on SSH targets")
	}
	p.pullMu.RLock()
	defer p.pullMu.RUnlock()
	r, err := p.allocate(spec)
	if err != nil {
		return err
	}
	rootfs, err := p.o.Pull(ctx, spec.Image, spec.RegistryToken)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return fmt.Errorf("open runtime rootfs: %w", err)
	}
	defer func() { _ = root.Close() }()
	id := p.identity(r)
	dir := p.instanceDir(spec.InstanceID)
	home, ws := filepath.Join(dir, "home"), filepath.Join(dir, "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, d := range []string{home, ws} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := p.o.Chown(d, id.AgentUID, id.AgentUID); err != nil {
			return fmt.Errorf("chown %s: %w", d, err)
		}
		if err := os.Chmod(d, 0o700); err != nil { //nolint:gosec // 实例目录
			return err
		}
	}
	if p.o.CreateUsers {
		p.ensureUsers(ctx, spec.InstanceID, id)
	}
	for _, f := range []struct {
		name  string
		group bool
	}{{"passwd", false}, {"group", true}} {
		// 自定义镜像中的账户文件可能是符号链接，读取也必须受 rootfs 边界约束。
		src, err := root.ReadFile(filepath.Join("etc", f.name))
		if err != nil {
			return fmt.Errorf("read %s from the runtime image: %w", f.name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, f.name), RewriteAccounts(src, f.group, id), 0o644); err != nil { //nolint:gosec // 账户文件只读挂入
			return err
		}
	}
	for name, content := range map[string]string{
		"resolv.conf": "nameserver " + entryDNS.Addr().String() + "\noptions ndots:1\n",
		"hosts":       "127.0.0.1 localhost\n::1 localhost\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil { //nolint:gosec // 只读挂入
			return err
		}
	}
	ns := nsName(spec.InstanceID)
	if err := p.o.NetNS.Create(ns); err != nil {
		return fmt.Errorf("create network namespace %s: %w", ns, err)
	}
	if p.o.Egress != nil {
		if err := p.o.Egress.Start(spec.InstanceID, ns, clientKey(r.Slot)); err != nil {
			return fmt.Errorf("start egress entries: %w", err)
		}
	}
	envText, err := RenderEnv(spec.Env, id)
	if err != nil {
		return err
	}
	envFile := filepath.Join(dir, "env")
	if err := os.WriteFile(envFile, []byte(envText), 0o600); err != nil {
		return err
	}
	packages, err := p.agentPackageBinds(rootfs, spec.AgentPackages, spec.AgentPackagesStrict)
	if err != nil {
		return err
	}
	r.AgentPackages = nil
	for _, b := range packages {
		r.AgentPackages = append(r.AgentPackages, filepath.Base(b.Source))
	}
	unit := RenderUnit(UnitSpec{
		AgentPackages: packages,
		InstanceID:    spec.InstanceID, Rootfs: rootfs, Home: home, Workspace: ws,
		Passwd: filepath.Join(dir, "passwd"), Group: filepath.Join(dir, "group"), EnvFile: envFile,
		Resolv: filepath.Join(dir, "resolv.conf"), Hosts: filepath.Join(dir, "hosts"), NetNS: p.o.NetNS.Path(ns),
		CPUMillis: spec.CPUMillis, MemoryBytes: spec.MemoryBytes, TasksMax: p.o.TasksMax,
		StopGraceSec: int(p.o.StopGrace / time.Second), Identity: id,
	})
	r.Rootfs = rootfs
	p.mu.Lock()
	p.recs[spec.InstanceID] = r
	err = p.saveLocked()
	p.mu.Unlock()
	if err != nil {
		return err
	}
	name := UnitName(spec.InstanceID)
	path := filepath.Join(p.o.UnitDir, name)
	old, _ := os.ReadFile(path) //nolint:gosec // 单元目录中的本实例单元
	if !bytes.Equal(old, []byte(unit)) {
		if err := os.WriteFile(path, []byte(unit), 0o644); err != nil { //nolint:gosec // 单元文件
			return err
		}
		if _, err := p.o.Run(ctx, "systemctl", "daemon-reload"); err != nil {
			return err
		}
	}
	if st, _ := p.unitState(ctx, name); st == "active" || st == "activating" {
		return nil
	}
	_, err = p.o.Run(ctx, "systemctl", "start", name)
	return err
}

// ensureUsers 创建实例的主机用户（已存在时忽略），失败只影响可读性，不影响隔离（UID 由单元决定）。
func (p *Provider) ensureUsers(ctx context.Context, instanceID string, id Identity) {
	n := shortName(instanceID)
	for _, u := range []struct {
		name string
		uid  int
	}{{n, id.AgentUID}, {n + "-rt", id.RuntimeUID}} {
		_, _ = p.o.Run(ctx, "useradd", "--system", "--no-create-home", "--shell", "/usr/sbin/nologin",
			"--uid", strconv.Itoa(u.uid), "--user-group", u.name)
	}
}

func (p *Provider) unitState(ctx context.Context, name string) (string, error) {
	out, err := p.o.Run(ctx, "systemctl", "show", "--property=ActiveState", "--value", name)
	return strings.TrimSpace(string(out)), err
}

// Stop 停止单元（数据保留）。没有记录时视为已停止。
func (p *Provider) Stop(ctx context.Context, instanceID string, _ time.Duration) error {
	if _, ok := p.lookup(instanceID); !ok {
		return nil
	}
	name := UnitName(instanceID)
	if _, err := os.Stat(filepath.Join(p.o.UnitDir, name)); errors.Is(err, fs.ErrNotExist) {
		return nil // 单元尚未写入（创建中途失败）：没有在运行的进程
	}
	_, err := p.o.Run(ctx, "systemctl", "stop", name)
	return err
}

// Delete 停止并删除单元；keepVolume 为假时同时删除实例目录、主机用户与分配。
func (p *Provider) Delete(ctx context.Context, instanceID string, keepVolume bool) error {
	if _, ok := p.lookup(instanceID); !ok {
		return nil
	}
	name := UnitName(instanceID)
	if err := p.Stop(ctx, instanceID, 0); err != nil {
		return fmt.Errorf("stop instance %s before deletion: %w", instanceID, err)
	}
	if err := os.Remove(filepath.Join(p.o.UnitDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := p.o.Run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	_, _ = p.o.Run(ctx, "systemctl", "reset-failed", name)
	if p.o.Egress != nil {
		p.o.Egress.Stop(instanceID)
	}
	if err := p.o.NetNS.Delete(nsName(instanceID)); err != nil {
		return err
	}
	if keepVolume {
		return nil
	}
	if err := os.RemoveAll(p.instanceDir(instanceID)); err != nil {
		return err
	}
	if p.o.CreateUsers {
		n := shortName(instanceID)
		_, _ = p.o.Run(ctx, "userdel", n)
		_, _ = p.o.Run(ctx, "userdel", n+"-rt")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.recs, instanceID)
	return p.saveLocked()
}

func statusOf(id, active string) docker.Status {
	switch active {
	case "active", "activating", "reloading":
		return docker.Status{InstanceID: id, State: docker.StateRunning, Detail: active}
	case "":
		return docker.Status{InstanceID: id, State: docker.StateStopped, Detail: "unknown"}
	}
	return docker.Status{InstanceID: id, State: docker.StateStopped, Detail: active}
}

// Status 返回实例的实际状态。
func (p *Provider) Status(ctx context.Context, instanceID string) (docker.Status, error) {
	if _, ok := p.lookup(instanceID); !ok {
		return docker.Status{InstanceID: instanceID, State: docker.StateMissing}, nil
	}
	st, err := p.unitState(ctx, UnitName(instanceID))
	if err != nil {
		return docker.Status{}, err
	}
	return statusOf(instanceID, st), nil
}

// List 返回本节点上全部实例。
func (p *Provider) List(ctx context.Context) ([]docker.Status, error) {
	p.mu.Lock()
	ids := make([]string, 0, len(p.recs))
	for id := range p.recs {
		ids = append(ids, id)
	}
	p.mu.Unlock()
	sort.Strings(ids)
	out := make([]docker.Status, 0, len(ids))
	for _, id := range ids {
		st, err := p.Status(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// Dial 在实例的网络命名空间中连接 Runtime Agent 的端口（转发 / 控制端口使用默认值）。
func (p *Provider) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
	if _, ok := p.lookup(instanceID); !ok {
		return nil, docker.ErrNotFound
	}
	if port != runtimeagent.ForwardPort && port != runtimeagent.ControlPort {
		return nil, fmt.Errorf("port %d is not exposed by SSH instances", port)
	}
	var conn net.Conn
	err := p.o.NetNS.Do(nsName(instanceID), func() error {
		var d net.Dialer
		var err error
		conn, err = d.DialContext(ctx, "tcp", "127.0.0.1:"+strconv.FormatUint(uint64(port), 10))
		return err
	})
	return conn, err
}

// InstanceAddr 返回实例在出站策略中的标识地址（nodeagent.AddrResolver）。
func (p *Provider) InstanceAddr(_ context.Context, instanceID, _ string) (netip.Addr, error) {
	r, ok := p.lookup(instanceID)
	if !ok {
		return netip.Addr{}, docker.ErrNotFound
	}
	return clientKey(r.Slot), nil
}

// RestoreEgress 在 Node Agent 启动后为已有的实例重新创建命名空间与出站入口（入口随上一个进程退出而关闭；主机重启后
// 命名空间也不存在）。此方法不重启单元；运行中的单元仍使用原来的网络命名空间。
func (p *Provider) RestoreEgress() error {
	p.mu.Lock()
	recs := make(map[string]record, len(p.recs))
	for k, v := range p.recs {
		recs[k] = v
	}
	p.mu.Unlock()
	var errs []error
	for id, r := range recs {
		ns := nsName(id)
		if err := p.o.NetNS.Create(ns); err != nil {
			errs = append(errs, err)
			continue
		}
		if p.o.Egress != nil {
			if err := p.o.Egress.Start(id, ns, clientKey(r.Slot)); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// Info 读取节点资源与能力。
func (p *Provider) Info(ctx context.Context) (docker.Capacity, error) {
	c := docker.Capacity{CPUMillis: int64(runtime.NumCPU()) * 1000, Arch: runtime.GOARCH, OS: "linux", DockerRootDir: p.o.DataDir}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(b))
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) >= 2 && f[0] == "MemTotal:" {
				kb, _ := strconv.ParseInt(f[1], 10, 64)
				c.MemoryBytes = kb * 1024
			}
		}
	}
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err == nil {
		c.CgroupVersion = "2"
	} else {
		c.CgroupVersion = "1"
	}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		c.Kernel = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				c.OS = strings.Trim(v, `"`)
			}
		}
	}
	if out, err := p.o.Run(ctx, "systemctl", "--version"); err == nil {
		c.ServerVersion, _, _ = strings.Cut(strings.TrimSpace(string(out)), "\n")
	}
	return c, nil
}

// ExternalUsage 对 SSH 主机始终为 0：宿主机上的其他进程没有可读取的资源上限。
func (p *Provider) ExternalUsage(context.Context) (cpuMillis, memoryBytes int64, err error) {
	return 0, 0, nil
}

// RunningUsage 返回运行中实例的资源之和。
func (p *Provider) RunningUsage(ctx context.Context) (cpuMillis, memoryBytes int64, running int, err error) {
	p.mu.Lock()
	recs := make(map[string]record, len(p.recs))
	for k, v := range p.recs {
		recs[k] = v
	}
	p.mu.Unlock()
	for id, r := range recs {
		st, err := p.unitState(ctx, UnitName(id))
		if err != nil {
			return 0, 0, 0, err
		}
		if statusOf(id, st).State == docker.StateRunning {
			cpuMillis += r.CPUMillis
			memoryBytes += r.MemoryBytes
			running++
		}
	}
	return cpuMillis, memoryBytes, running, nil
}

// VolumeUsage 统计各实例目录的大小（用量计量）。
func (p *Provider) VolumeUsage(ctx context.Context) ([]docker.VolumeUsage, error) {
	p.mu.Lock()
	recs := make(map[string]record, len(p.recs))
	for k, v := range p.recs {
		recs[k] = v
	}
	p.mu.Unlock()
	out := make([]docker.VolumeUsage, 0, len(recs))
	for id, r := range recs {
		var size int64
		_ = filepath.WalkDir(p.instanceDir(id), func(_ string, d fs.DirEntry, err error) error {
			if err != nil || ctx.Err() != nil {
				return nil //nolint:nilerr // 统计尽力而为
			}
			if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
				size += info.Size()
			}
			return nil
		})
		out = append(out, docker.VolumeUsage{InstanceID: id, TenantID: r.TenantID, Bytes: size})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].InstanceID < out[j].InstanceID })
	return out, nil
}

// ErrNoncompliantImage 表示镜像结构不合规：制品挂载点经镜像中的符号链接越出 rootfs（待确认第 262 项，只在平台开关
// fail_on_noncompliant_image 打开时让启动失败）。
var ErrNoncompliantImage = errors.New("image structure is not compliant: the agent package mount point escapes the image rootfs")

// agentPackageBinds 返回制品的只读挂载（PRD §9.7）：节点缓存中的目录挂到 /opt/opengent/agents/{agent}/{version}。挂载点在
// 共享的 rootfs 中预先创建（SELinux 主机上 systemd 不能在 bin_t 目录中创建挂载点），空目录对其他实例无影响。strict 时挂载点
// 不能在 rootfs 内创建就返回 ErrNoncompliantImage，否则跳过该制品。
func (p *Provider) agentPackageBinds(rootfs string, mounts []docker.AgentPackageMount, strict bool) ([]ReadOnlyBind, error) {
	if p.o.AgentPackageDir == "" || len(mounts) == 0 {
		return nil, nil
	}
	// rootfs 来自镜像（可能是自定义镜像）：经 os.Root 创建挂载点，镜像中指向 rootfs 之外的符号链接（例如 /opt -> /etc）
	// 不会让 Node Agent 在宿主机上创建目录。挂载点不能创建时跳过该制品（实例使用镜像中的 CLI，Runtime Agent 报告未挂载）。
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return nil, fmt.Errorf("open rootfs: %w", err)
	}
	defer func() { _ = root.Close() }()
	var out []ReadOnlyBind
	for _, m := range mounts {
		if !agentPackageKey.MatchString(m.Agent) || !agentPackageVersion.MatchString(m.Version) || !agentPackageSHA.MatchString(m.SHA256) {
			continue
		}
		target := path.Join(docker.AgentPackagesTarget, m.Agent, m.Version)
		if err := root.MkdirAll(strings.TrimPrefix(target, "/"), 0o755); err != nil {
			if strict {
				return nil, fmt.Errorf("%w (%s): %w", ErrNoncompliantImage, target, err)
			}
			continue
		}
		out = append(out, ReadOnlyBind{Source: filepath.Join(p.o.AgentPackageDir, m.SHA256), Target: target})
	}
	return out, nil
}

var (
	agentPackageKey     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	agentPackageVersion = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
	agentPackageSHA     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// AgentPackagesInUse 返回本节点实例的单元挂载的制品，节点缓存回收时跳过它们。
func (p *Provider) AgentPackagesInUse(context.Context) (map[string]bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]bool{}
	for _, r := range p.recs {
		for _, sha := range r.AgentPackages {
			out[sha] = true
		}
	}
	return out, nil
}
