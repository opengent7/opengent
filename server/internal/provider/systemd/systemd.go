package systemd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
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
	Slot          int            `json:"slot"`
	TenantID      string         `json:"tenant_id"`
	Image         string         `json:"image"`
	Rootfs        string         `json:"rootfs"`
	CPUMillis     int64          `json:"cpu_millis"`
	MemoryBytes   int64          `json:"memory_bytes"`
	AgentPackages []string       `json:"agent_packages,omitempty"`
	Data          *dataOwnership `json:"data,omitempty"`
	Staged        string         `json:"staged,omitempty"`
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
	o                     Options
	mu                    sync.Mutex
	pullMu                sync.RWMutex
	pullFlightMu          sync.Mutex
	pullFlights           map[string]*pullFlight
	openIdentity          func(string, string, record, int) (*os.Root, error)
	lookupUser            func(uid string) (*user.User, error)
	identityVerifyTimeout time.Duration
	inFlightPulls         atomic.Int32
	recs                  map[string]record
	stateFile             string
	rootfsTTL             atomic.Int64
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
		o.Chown = os.Lchown
	}
	if o.NetNS == nil {
		o.NetNS = realNetNS{}
	}
	p := &Provider{
		o: o, recs: map[string]record{}, pullFlights: map[string]*pullFlight{},
		stateFile:             filepath.Join(o.DataDir, "systemd-instances.json"),
		openIdentity:          openProcessIdentity,
		lookupUser:            user.LookupId,
		identityVerifyTimeout: defaultIdentityVerifyTimeout,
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
	if err := p.loadRecords(); err != nil {
		return nil, err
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

func (p *Provider) WipeBootstrapEnv(id string) error {
	if !safeID.MatchString(id) {
		return errors.New("invalid instance identifier")
	}
	base, err := os.OpenRoot(p.o.RunDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = base.Close() }()
	instances, err := privateSubdir(base, "instances")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = instances.Close() }()
	dir, err := privateSubdir(instances, id)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	const name = "bootstrap.env"
	f, info, err := openPrivateFile(dir, name, os.O_WRONLY, 256<<10, os.Geteuid())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil {
		_, writeErr := f.WriteAt(make([]byte, info.Size()), 0)
		if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
			return err
		}
		if err := dir.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	_ = instances.Remove(id)
	return nil
}

func privateSubdir(parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode() != os.ModeDir|0o700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return nil, errors.New("unsafe bootstrap directory")
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	actual, err := dir.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		_ = dir.Close()
		return nil, errors.New("bootstrap directory changed while opening")
	}
	return dir, nil
}

func (p *Provider) allocate(spec docker.Spec) (record, error) {
	used := map[int]bool{}
	for _, x := range p.recs {
		used[x.Slot] = true
	}
	for slot := 0; slot < p.o.MaxInstances; slot++ {
		if !used[slot] {
			return record{Slot: slot, TenantID: spec.TenantID}, nil
		}
	}
	return record{}, fmt.Errorf("the node has no free instance slot (max %d)", p.o.MaxInstances)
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
	return p.ensure(ctx, spec, nil)
}

func (p *Provider) ensure(ctx context.Context, spec docker.Spec, grant *dataGrant) error {
	if len(spec.Cmd) > 0 {
		return errors.New("custom commands are not supported on SSH targets")
	}
	if !safeID.MatchString(spec.InstanceID) || !safeID.MatchString(spec.TenantID) || spec.Image == "" {
		return errors.New("valid instance, tenant and image are required on SSH targets")
	}
	lock, err := p.lock(ctx, "unit-"+spec.InstanceID)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	token := strings.TrimSpace(spec.BootstrapToken)
	if token == "" {
		token = strings.TrimSpace(spec.Env[envTunnelToken])
	}
	if len(token) > 64<<10 || strings.ContainsAny(token, "\x00\r\n") {
		return errors.New("invalid SSH bootstrap token")
	}
	var r record
	if err := p.withRecords(ctx, func() error {
		var err error
		r, err = p.prepareData(ctx, spec, grant)
		return err
	}); err != nil {
		return err
	}
	persistedRecord := r
	if spec.InPlaceIdentityRepair {
		if token == "" || r.Image != spec.Image || r.Rootfs == "" {
			return errors.New("identity repair requires the existing SSH runtime and a bootstrap token")
		}
		return p.deliverIdentity(ctx, spec.InstanceID, r, token, spec.Env["OPENGENT_TUNNEL_CA_FINGERPRINT"])
	}
	p.pullMu.RLock()
	defer p.pullMu.RUnlock()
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.Data != nil {
		if err := verifyData(dir, *r.Data); err != nil {
			return err
		}
	} else if _, err := inspectData(dir, dataOwnership{}); err != nil {
		return err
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
		if err := replaceFileIfChanged(filepath.Join(dir, f.name), RewriteAccounts(src, f.group, id), 0o644); err != nil { //nolint:gosec // 账户文件只读挂入
			return err
		}
	}
	for name, content := range map[string]string{
		"resolv.conf": "nameserver " + entryDNS.Addr().String() + "\noptions ndots:1\n",
		"hosts":       "127.0.0.1 localhost\n::1 localhost\n",
	} {
		if err := replaceFileIfChanged(filepath.Join(dir, name), []byte(content), 0o644); err != nil { //nolint:gosec // 只读挂入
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
	if err := replaceFileIfChanged(envFile, []byte(envText), 0o600); err != nil {
		return err
	}
	if err := p.WipeBootstrapEnv(spec.InstanceID); err != nil {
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
	r.Rootfs, r.Image, r.CPUMillis, r.MemoryBytes = rootfs, spec.Image, spec.CPUMillis, spec.MemoryBytes
	if !recordEqual(persistedRecord, r) {
		if err := p.withRecords(ctx, func() error {
			if existing, ok := p.recs[spec.InstanceID]; ok && recordEqual(existing, r) {
				return nil
			}
			p.recs[spec.InstanceID] = r
			return p.saveLocked()
		}); err != nil {
			return err
		}
	}
	name := UnitName(spec.InstanceID)
	unitPath := filepath.Join(p.o.UnitDir, name)
	unitBytes := []byte(unit)
	changed := !fileMatches(unitPath, unitBytes, 0o644)
	if changed {
		if err := replaceFile(unitPath, unitBytes, 0o644); err != nil { //nolint:gosec // 单元文件
			return err
		}
	}
	var state ensureUnitState
	if !changed {
		state, err = p.unitEnsureState(ctx, name)
	}
	if needsDaemonReload(changed, err, state) {
		if _, err := p.o.Run(ctx, "systemctl", "daemon-reload"); err != nil {
			return err
		}
		st, err := p.unitState(ctx, name)
		if err != nil {
			return err
		}
		state.activeState = st
	}
	if r.Data != nil {
		if err := verifyData(dir, *r.Data); err != nil {
			return err
		}
	}
	if state.activeState != "active" && state.activeState != "activating" {
		if _, err := p.o.Run(ctx, "systemctl", "start", name); err != nil {
			return err
		}
	}
	if token != "" {
		return p.deliverIdentity(ctx, spec.InstanceID, r, token, spec.Env["OPENGENT_TUNNEL_CA_FINGERPRINT"])
	}
	return nil
}

func recordEqual(a, b record) bool {
	if a.Slot != b.Slot ||
		a.TenantID != b.TenantID ||
		a.Image != b.Image ||
		a.Rootfs != b.Rootfs ||
		a.CPUMillis != b.CPUMillis ||
		a.MemoryBytes != b.MemoryBytes ||
		a.Staged != b.Staged ||
		!slices.Equal(a.AgentPackages, b.AgentPackages) {
		return false
	}
	if (a.Data == nil) != (b.Data == nil) {
		return false
	}
	return a.Data == nil || *a.Data == *b.Data
}

func (p *Provider) ensureUsers(ctx context.Context, instanceID string, id Identity) {
	lookup := p.lookupUser
	if lookup == nil {
		lookup = user.LookupId
	}
	n := shortName(instanceID)
	for _, u := range []struct {
		name string
		uid  int
	}{{n, id.AgentUID}, {n + "-rt", id.RuntimeUID}} {
		uidStr := strconv.Itoa(u.uid)
		if existing, err := lookup(uidStr); err == nil && existing != nil && existing.Uid == uidStr && existing.Username == u.name {
			continue
		}
		_, _ = p.o.Run(ctx, "useradd", "--system", "--no-create-home", "--shell", "/usr/sbin/nologin",
			"--uid", uidStr, "--user-group", u.name)
	}
}

const (
	systemctlShowBatchSize = 256
	systemctlShowUnitProps = "--property=Id,ActiveState,MainPID,InvocationID"
)

type unitState struct {
	activeState  string
	mainPID      string
	invocationID string
}

func (u unitState) invocation() (invocation, bool) {
	return parseInvocation(u.activeState, u.mainPID, u.invocationID)
}

func internActiveState(v []byte) string {
	switch string(v) {
	case "active":
		return "active"
	case "inactive":
		return "inactive"
	case "activating":
		return "activating"
	case "deactivating":
		return "deactivating"
	case "reloading":
		return "reloading"
	case "failed":
		return "failed"
	case "dead":
		return "dead"
	case "maintenance":
		return "maintenance"
	case "refreshing":
		return "refreshing"
	default:
		return string(v)
	}
}

func isRecognizedActiveState(s string) bool {
	switch s {
	case "active", "inactive", "activating", "deactivating", "reloading", "failed", "dead", "maintenance", "refreshing":
		return true
	default:
		return false
	}
}

type ensureUnitState struct {
	structured          bool
	loadState           string
	hasLoadState        bool
	activeState         string
	hasActiveState      bool
	needDaemonReload    string
	hasNeedDaemonReload bool
	malformed           bool
}

func parseEnsureUnitState(out []byte) ensureUnitState {
	var state ensureUnitState
	var single string
	nonEmptyLines := 0
	for raw := range bytes.Lines(out) {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		nonEmptyLines++
		if idx := bytes.IndexByte(line, '='); idx >= 0 {
			state.structured = true
			k, v := line[:idx], line[idx+1:]
			switch string(k) {
			case "LoadState":
				state.loadState = string(v)
				state.hasLoadState = true
			case "ActiveState":
				state.activeState = internActiveState(v)
				state.hasActiveState = true
			case "NeedDaemonReload":
				state.needDaemonReload = string(v)
				state.hasNeedDaemonReload = true
			}
			continue
		}
		if state.structured || nonEmptyLines > 1 {
			state.malformed = true
			continue
		}
		single = internActiveState(line)
	}
	if state.structured {
		if single != "" {
			state.malformed = true
		}
		return state
	}
	if nonEmptyLines == 1 {
		state.activeState = single
		return state
	}
	state.malformed = true
	return state
}

func needsDaemonReload(changed bool, queryErr error, state ensureUnitState) bool {
	if changed || queryErr != nil || state.malformed {
		return true
	}
	if state.structured {
		return !state.hasLoadState || state.loadState != "loaded" ||
			!state.hasActiveState || !isRecognizedActiveState(state.activeState) ||
			!state.hasNeedDaemonReload || state.needDaemonReload != "no"
	}
	return state.activeState != "active" && state.activeState != "activating"
}

func (p *Provider) unitEnsureState(ctx context.Context, name string) (ensureUnitState, error) {
	out, err := p.o.Run(ctx, "systemctl", "show", "--property=LoadState,ActiveState,NeedDaemonReload", name)
	if err != nil {
		return ensureUnitState{}, err
	}
	return parseEnsureUnitState(out), nil
}

func (p *Provider) unitState(ctx context.Context, name string) (string, error) {
	out, err := p.o.Run(ctx, "systemctl", "show", "--property=ActiveState", "--value", name)
	return strings.TrimSpace(string(out)), err
}

func parseUnitStates(out []byte) map[string]unitState {
	states := map[string]unitState{}
	parseUnitStatesInto(states, out)
	return states
}

func parseUnitStatesInto(states map[string]unitState, out []byte) {
	var curID string
	var cur unitState
	flush := func() {
		if curID != "" {
			states[curID] = cur
		}
		curID = ""
		cur = unitState{}
	}
	for raw := range bytes.Lines(out) {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			flush()
			continue
		}
		idx := bytes.IndexByte(line, '=')
		if idx < 0 {
			continue
		}
		k, v := line[:idx], line[idx+1:]
		switch string(k) {
		case "Id":
			if curID != "" {
				flush()
			}
			curID = string(v)
		case "ActiveState":
			cur.activeState = internActiveState(v)
		case "MainPID":
			cur.mainPID = string(v)
		case "InvocationID":
			cur.invocationID = string(v)
		}
	}
	flush()
}

func (p *Provider) unitStatesChunk(ctx context.Context, units []string, dst map[string]unitState) error {
	args := make([]string, 0, 2+len(units))
	args = append(args, "show", systemctlShowUnitProps)
	args = append(args, units...)
	out, err := p.o.Run(ctx, "systemctl", args...)
	if err != nil {
		return err
	}
	parseUnitStatesInto(dst, out)
	return nil
}

func (p *Provider) unitStates(ctx context.Context, units []string) (map[string]unitState, error) {
	if len(units) == 0 {
		return map[string]unitState{}, nil
	}
	states := make(map[string]unitState, len(units))
	for start := 0; start < len(units); start += systemctlShowBatchSize {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := min(start+systemctlShowBatchSize, len(units))
		if err := p.unitStatesChunk(ctx, units[start:end], states); err != nil {
			return nil, err
		}
	}
	return states, nil
}

func (p *Provider) Stop(ctx context.Context, instanceID string, _ time.Duration) error {
	if !safeID.MatchString(instanceID) {
		return dataError("invalid instance identifier")
	}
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
	if !safeID.MatchString(instanceID) {
		return dataError("invalid instance identifier")
	}
	lock, err := p.lock(ctx, "unit-"+instanceID)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := p.withRecords(ctx, func() error { return nil }); err != nil {
		return err
	}
	r, tracked := p.lookup(instanceID)
	if err := checkDir(filepath.Dir(p.instanceDir(instanceID))); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return dataError("refusing to delete through an unsafe instance data parent")
	}
	name := UnitName(instanceID)
	unitPath := filepath.Join(p.o.UnitDir, name)
	_, unitErr := os.Lstat(unitPath)
	unitExists := unitErr == nil
	if unitErr != nil && !errors.Is(unitErr, fs.ErrNotExist) {
		return unitErr
	}
	if !tracked && unitExists {
		return dataError("refusing to manage an untracked instance unit")
	}
	if !tracked {
		if _, err := os.Lstat(p.instanceDir(instanceID)); !errors.Is(err, fs.ErrNotExist) {
			return dataError("refusing to manage an untracked instance directory")
		}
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
	dir := p.instanceDir(instanceID)
	if tracked && r.Staged != "" {
		if r.Data == nil || filepath.Base(r.Staged) != r.Staged || !strings.HasPrefix(r.Staged, ".new-"+instanceID+"-") {
			return dataError("refusing to remove an invalid staged data allocation")
		}
		staged := filepath.Join(filepath.Dir(dir), r.Staged)
		if _, err := os.Lstat(staged); !errors.Is(err, fs.ErrNotExist) {
			if err := verifyData(staged, *r.Data); err != nil {
				return err
			}
			if err := os.RemoveAll(staged); err != nil {
				return err
			}
		}
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		if !tracked {
			return dataError("refusing to remove an untracked directory")
		}
		if r.Data != nil {
			if r.Data.Instance != instanceID || r.Data.Tenant != r.TenantID || r.Data.Slot != r.Slot {
				return dataError("refusing to delete a mismatched allocation")
			}
			if err := verifyData(dir, *r.Data); err != nil {
				return err
			}
		}
	}
	if err := os.RemoveAll(dir); err != nil {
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
		if err := p.withRecords(ctx, func() error {
			delete(p.recs, instanceID)
			return p.saveLocked()
		}); err != nil {
			return err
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
	if !safeID.MatchString(instanceID) {
		return false, dataError("invalid instance identifier")
	}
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
	r, ok := p.lookup(instanceID)
	if !ok {
		return docker.Status{InstanceID: instanceID, State: docker.StateMissing}, nil
	}
	st, err := p.unitState(ctx, UnitName(instanceID))
	if err != nil {
		return docker.Status{}, err
	}
	status := statusOf(instanceID, st)
	if st == "active" && r.Data != nil && p.identityMissing(ctx, instanceID, r) {
		status.Detail = docker.DetailIdentityMissing
	}
	return status, nil
}

type identityVerifyCandidate struct {
	index int
	unit  string
	run   invocation
}

func (p *Provider) verifyIdentityCandidates(ctx context.Context, candidates []identityVerifyCandidate, out []docker.Status) error {
	batchCap := min(len(candidates), systemctlShowBatchSize)
	verifyUnits := make([]string, 0, batchCap)
	current := make(map[string]unitState, batchCap)
	for start := 0; start < len(candidates); start += systemctlShowBatchSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(start+systemctlShowBatchSize, len(candidates))
		chunk := candidates[start:end]
		verifyUnits = verifyUnits[:0]
		for _, c := range chunk {
			verifyUnits = append(verifyUnits, c.unit)
		}
		clear(current)
		chunkCtx, cancel := context.WithTimeout(ctx, p.verifyTimeout())
		err := p.unitStatesChunk(chunkCtx, verifyUnits, current)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, c := range chunk {
			if cur, ok := current[c.unit].invocation(); ok && cur == c.run {
				out[c.index].Detail = docker.DetailIdentityMissing
			}
		}
	}
	return nil
}

func (p *Provider) List(ctx context.Context) ([]docker.Status, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	ids := make([]string, 0, len(p.recs))
	recs := make(map[string]record, len(p.recs))
	for id, r := range p.recs {
		ids = append(ids, id)
		recs[id] = r
	}
	p.mu.Unlock()
	sort.Strings(ids)
	units := make([]string, len(ids))
	for i, id := range ids {
		units[i] = UnitName(id)
	}
	states, err := p.unitStates(ctx, units)
	if err != nil {
		return nil, err
	}
	out := make([]docker.Status, len(ids))
	var candidates []identityVerifyCandidate
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		unit := units[i]
		st := states[unit]
		out[i] = statusOf(id, st.activeState)
		r := recs[id]
		if st.activeState != "active" || r.Data == nil {
			continue
		}
		run, ok := st.invocation()
		if !ok {
			continue
		}
		missing := p.identityCandidateMissing(id, r, run)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if missing {
			candidates = append(candidates, identityVerifyCandidate{
				index: i,
				unit:  unit,
				run:   run,
			})
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return out, nil
	}
	if err := p.verifyIdentityCandidates(ctx, candidates, out); err != nil {
		return nil, err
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
	ids := make([]string, 0, len(p.recs))
	recs := make(map[string]record, len(p.recs))
	for k, v := range p.recs {
		ids = append(ids, k)
		recs[k] = v
	}
	p.mu.Unlock()
	sort.Strings(ids)
	units := make([]string, len(ids))
	for i, id := range ids {
		units[i] = UnitName(id)
	}
	states, err := p.unitStates(ctx, units)
	if err != nil {
		return 0, 0, 0, err
	}
	for i, id := range ids {
		if statusOf(id, states[units[i]].activeState).State == docker.StateRunning {
			r := recs[id]
			cpuMillis += r.CPUMillis
			memoryBytes += r.MemoryBytes
			running++
		}
	}
	return cpuMillis, memoryBytes, running, nil
}

func (p *Provider) VolumeUsage(ctx context.Context) ([]docker.VolumeUsage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	recs := make(map[string]record, len(p.recs))
	for k, v := range p.recs {
		recs[k] = v
	}
	p.mu.Unlock()
	out := make([]docker.VolumeUsage, 0, len(recs))
	for id, r := range recs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var size int64
		walkErr := filepath.WalkDir(p.instanceDir(id), func(_ string, d fs.DirEntry, err error) error {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			if err != nil {
				return nil //nolint:nilerr // 统计尽力而为
			}
			if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
				size += info.Size()
			}
			return nil
		})
		if walkErr != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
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
