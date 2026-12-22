package systemd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

type Options struct {
	DataDir            string
	RunDir             string
	UnitDir            string
	UIDBase            int
	MaxInstances       int
	InsecureRegistries []string
	StopGrace          time.Duration
	TasksMax           int64
	CreateUsers        bool
	Run                func(ctx context.Context, name string, args ...string) ([]byte, error)
	Pull               func(ctx context.Context, image, registryToken string) (string, error)
	Chown              func(name string, uid, gid int) error
	NetNS              NetNS
	Egress             EgressEntries
	AgentPackageDir    string
}

type NetNS interface {
	Create(name string) error
	Delete(name string) error
	Do(name string, fn func() error) error
	Path(name string) string
}

type EgressEntries interface {
	Start(instanceID, ns string, key netip.Addr) error
	Stop(instanceID string)
}

type realNetNS struct{}

func (realNetNS) Create(name string) error { return netns.Create(name) }

func (realNetNS) Delete(name string) error { return netns.Delete(name) }

func (realNetNS) Do(name string, fn func() error) error { return netns.Do(name, fn) }

func (realNetNS) Path(name string) string { return netns.Path(name) }

type record struct {
	Slot          int      `json:"slot"`
	TenantID      string   `json:"tenant_id"`
	Image         string   `json:"image"`
	Rootfs        string   `json:"rootfs"`
	CPUMillis     int64    `json:"cpu_millis"`
	MemoryBytes   int64    `json:"memory_bytes"`
	AgentPackages []string `json:"agent_packages,omitempty"`
}

type pullFlight struct {
	done chan struct{}
	root string
	err  error
}

const maxRootfsPullTimeout = 15 * time.Minute

func systemdImageFlightKey(image, registryToken string) string {
	if registryToken == "" {
		return image
	}
	sum := sha256.Sum256([]byte(registryToken))
	return image + "\x00" + hex.EncodeToString(sum[:])
}

type Provider struct {
	o             Options
	mu            sync.Mutex
	pullMu        sync.RWMutex
	pullFlightMu  sync.Mutex
	pullFlights   map[string]*pullFlight
	inFlightPulls atomic.Int32
	recs          map[string]record
	stateFile     string
	rootfsTTL     atomic.Int64
}

func New(o Options) (*Provider, error) {
	if o.DataDir == "" {
		o.DataDir = "/var/lib/opengent"
	}
	if o.RunDir == "" {
		o.RunDir = "/run/opengent-node"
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
	p := &Provider{
		o: o, recs: map[string]record{}, pullFlights: map[string]*pullFlight{},
		stateFile: filepath.Join(o.DataDir, "systemd-instances.json"),
	}
	if o.Pull == nil {
		p.o.Pull = func(ctx context.Context, image, registryToken string) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			key := systemdImageFlightKey(image, registryToken)
			p.pullFlightMu.Lock()
			f, ok := p.pullFlights[key]
			if !ok {
				f = &pullFlight{done: make(chan struct{})}
				p.pullFlights[key] = f
				p.inFlightPulls.Add(1)
				go func() {
					defer func() {
						p.pullFlightMu.Lock()
						delete(p.pullFlights, key)
						p.pullFlightMu.Unlock()
						p.inFlightPulls.Add(-1)
						close(f.done)
					}()
					pullCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxRootfsPullTimeout)
					defer cancel()
					f.root, f.err = pullRootfs(pullCtx, filepath.Join(o.DataDir, "runtimes"), image, registryToken, o.InsecureRegistries)
				}()
			}
			p.pullFlightMu.Unlock()
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-f.done:
				return f.root, f.err
			}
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

func (p *Provider) Close() error { return nil }

func (p *Provider) identity(r record) Identity {
	return Identity{AgentUID: p.o.UIDBase + 2*r.Slot, RuntimeUID: p.o.UIDBase + 2*r.Slot + 1}
}

func (p *Provider) instanceDir(id string) string { return filepath.Join(p.o.DataDir, "instances", id) }

func (p *Provider) bootstrapEnvDir(id string) string {
	return filepath.Join(p.o.RunDir, "instances", id)
}

func (p *Provider) bootstrapEnvPath(id string) string {
	return filepath.Join(p.bootstrapEnvDir(id), "bootstrap.env")
}

func (p *Provider) writeBootstrapEnv(id, token string) error {
	if token == "" {
		return p.WipeBootstrapEnv(id)
	}
	content, err := RenderBootstrapEnv(token)
	if err != nil {
		return err
	}
	dir := p.bootstrapEnvDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create bootstrap env dir %s: %w", dir, err)
	}
	dst := p.bootstrapEnvPath(id)
	tmp, err := os.CreateTemp(dir, ".bootstrap-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp bootstrap env: %w", err)
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func (p *Provider) WipeBootstrapEnv(id string) error {
	dst := p.bootstrapEnvPath(id)
	if info, err := os.Lstat(dst); err == nil && info.Mode().IsRegular() {
		if f, oerr := os.OpenFile(dst, os.O_WRONLY, 0o600); oerr == nil { //nolint:gosec // controlled runtime bootstrap path
			if info.Size() > 0 {
				_, _ = f.WriteAt(make([]byte, min(info.Size(), 64<<10)), 0)
			}
			_ = f.Close()
		}
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Remove(p.bootstrapEnvDir(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return nil
}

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
	token := strings.TrimSpace(spec.BootstrapToken)
	if token == "" && spec.Env != nil {
		token = strings.TrimSpace(spec.Env[envTunnelToken])
	}
	envText, err := RenderEnv(spec.Env, id)
	if err != nil {
		return err
	}
	envFile := filepath.Join(dir, "env")
	if err := os.WriteFile(envFile, []byte(envText), 0o600); err != nil {
		return err
	}
	if err := p.writeBootstrapEnv(spec.InstanceID, token); err != nil {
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
		BootstrapEnvFile: p.bootstrapEnvPath(spec.InstanceID),
		Resolv:           filepath.Join(dir, "resolv.conf"), Hosts: filepath.Join(dir, "hosts"), NetNS: p.o.NetNS.Path(ns),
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

func (p *Provider) Stop(ctx context.Context, instanceID string, _ time.Duration) error {
	name := UnitName(instanceID)
	unitPath := filepath.Join(p.o.UnitDir, name)
	if _, err := os.Stat(unitPath); err == nil {
		if _, err := p.o.Run(ctx, "systemctl", "stop", name); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return p.WipeBootstrapEnv(instanceID)
}

func (p *Provider) Delete(ctx context.Context, instanceID string, keepVolume bool) error {
	_, tracked := p.lookup(instanceID)
	name := UnitName(instanceID)
	unitPath := filepath.Join(p.o.UnitDir, name)
	_, unitErr := os.Lstat(unitPath)
	unitExists := unitErr == nil
	if unitErr != nil && !errors.Is(unitErr, fs.ErrNotExist) {
		return unitErr
	}
	if unitExists || tracked {
		if err := p.Stop(ctx, instanceID, 0); err != nil {
			return fmt.Errorf("stop instance %s before deletion: %w", instanceID, err)
		}
	} else {
		if err := p.WipeBootstrapEnv(instanceID); err != nil {
			return err
		}
	}
	if err := os.Remove(unitPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if unitExists || tracked {
		if _, err := p.o.Run(ctx, "systemctl", "daemon-reload"); err != nil {
			return err
		}
		_, _ = p.o.Run(ctx, "systemctl", "reset-failed", name)
	}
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
	if err := p.WipeBootstrapEnv(instanceID); err != nil {
		return err
	}
	if p.o.CreateUsers && tracked {
		n := shortName(instanceID)
		_, _ = p.o.Run(ctx, "userdel", n)
		_, _ = p.o.Run(ctx, "userdel", n+"-rt")
	}
	if tracked {
		p.mu.Lock()
		delete(p.recs, instanceID)
		saveErr := p.saveLocked()
		p.mu.Unlock()
		if saveErr != nil {
			return saveErr
		}
	}
	absent, err := p.VerifyStorageAbsent(ctx, instanceID)
	if err != nil {
		return err
	}
	if !absent {
		return fmt.Errorf("instance %s unit or directory still present after deletion", instanceID)
	}
	return nil
}

func isInactiveUnitState(active string) bool {
	switch strings.TrimSpace(active) {
	case "", "inactive", "dead", "failed":
		return true
	default:
		return false
	}
}

func (p *Provider) VerifyStorageAbsent(ctx context.Context, instanceID string) (bool, error) {
	unitPath := filepath.Join(p.o.UnitDir, UnitName(instanceID))
	if _, err := os.Lstat(unitPath); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("stat unit %s: %w", unitPath, err)
	}
	dir := p.instanceDir(instanceID)
	if _, err := os.Lstat(dir); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("stat instance dir %s: %w", dir, err)
	}
	bs := p.bootstrapEnvPath(instanceID)
	if _, err := os.Lstat(bs); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("stat bootstrap env %s: %w", bs, err)
	}
	active, err := p.unitState(ctx, UnitName(instanceID))
	if err != nil {
		return false, fmt.Errorf("verify unit %s inactive: %w", UnitName(instanceID), err)
	}
	if !isInactiveUnitState(active) {
		return false, nil
	}
	return true, nil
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
	if err == nil {
		_ = p.WipeBootstrapEnv(instanceID)
	}
	return conn, err
}

func (p *Provider) InstanceAddr(_ context.Context, instanceID, _ string) (netip.Addr, error) {
	r, ok := p.lookup(instanceID)
	if !ok {
		return netip.Addr{}, docker.ErrNotFound
	}
	return clientKey(r.Slot), nil
}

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

func (p *Provider) ExternalUsage(context.Context) (cpuMillis, memoryBytes int64, err error) {
	return 0, 0, nil
}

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

var ErrNoncompliantImage = errors.New("image structure is not compliant: the agent package mount point escapes the image rootfs")

// external: Under SELinux bin_t, systemd cannot create mount points inside the shared rootfs.
func (p *Provider) agentPackageBinds(rootfs string, mounts []docker.AgentPackageMount, strict bool) ([]ReadOnlyBind, error) {
	if p.o.AgentPackageDir == "" || len(mounts) == 0 {
		return nil, nil
	}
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
