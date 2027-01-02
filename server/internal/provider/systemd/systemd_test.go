package systemd

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

func TestDeletePreservesResourcesWhenStopFails(t *testing.T) {
	t.Parallel()
	for _, keepVolume := range []bool{false, true} {
		t.Run(map[bool]string{false: "delete_data", true: "keep_data"}[keepVolume], func(t *testing.T) {
			base := t.TempDir()
			rootfs := filepath.Join(base, "rootfs")
			for _, dir := range []string{filepath.Join(rootfs, "etc"), filepath.Join(base, "units")} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range []string{"passwd", "group"} {
				if err := os.WriteFile(filepath.Join(rootfs, "etc", file), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			host := &fakeHost{active: map[string]bool{}}
			ns := &fakeNetNS{created: map[string]bool{}}
			egress := &fakeEgress{started: map[string]netip.Addr{}}
			p, err := New(Options{
				DataDir: filepath.Join(base, "data"), UnitDir: filepath.Join(base, "units"), Run: host.run,
				Pull:  func(context.Context, string, string) (string, error) { return rootfs, nil },
				Chown: func(string, int, int) error { return nil }, NetNS: ns, Egress: egress,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			spec := docker.Spec{InstanceID: "ins_stop_failure", TenantID: "tnt_test", Image: "runtime"}
			if err := p.Ensure(ctx, spec); err != nil {
				t.Fatal(err)
			}
			before, _ := p.lookup(spec.InstanceID)
			stopErr := errors.New("systemd bus unavailable")
			p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if name == "systemctl" && len(args) > 0 && args[0] == "stop" {
					return nil, stopErr
				}
				return host.run(ctx, name, args...)
			}
			if err := p.Delete(ctx, spec.InstanceID, keepVolume); !errors.Is(err, stopErr) {
				t.Fatalf("delete: %v", err)
			}
			for _, path := range []string{p.instanceDir(spec.InstanceID), filepath.Join(p.o.UnitDir, UnitName(spec.InstanceID))} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("resource removed after failed stop: %s: %v", path, err)
				}
			}
			if after, ok := p.lookup(spec.InstanceID); !ok || !reflect.DeepEqual(after, before) {
				t.Fatal("instance allocation changed after failed stop")
			}
			if !ns.created[nsName(spec.InstanceID)] || !egress.started[spec.InstanceID].IsValid() || !host.active[UnitName(spec.InstanceID)] {
				t.Fatal("running instance lost its namespace or egress after failed stop")
			}
			p.o.Run = host.run
			if err := p.Delete(ctx, spec.InstanceID, keepVolume); err != nil {
				t.Fatalf("retry delete: %v", err)
			}
			if host.active[UnitName(spec.InstanceID)] {
				t.Fatal("retry did not stop the workload")
			}
			if _, ok := p.lookup(spec.InstanceID); ok != keepVolume {
				t.Fatalf("retry allocation kept=%v, want %v", ok, keepVolume)
			}
		})
	}
}

type fakeNetNS struct {
	mu      sync.Mutex
	created map[string]bool
}

func (n *fakeNetNS) Create(name string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.created[name] = true
	return nil
}

func (n *fakeNetNS) Delete(name string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.created, name)
	return nil
}
func (n *fakeNetNS) Do(string, func() error) error { return nil }
func (n *fakeNetNS) Path(name string) string       { return "/run/netns/" + name }

type fakeEgress struct {
	mu      sync.Mutex
	started map[string]netip.Addr
}

func (e *fakeEgress) Start(id, _ string, key netip.Addr) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.started[id] = key
	return nil
}

func (e *fakeEgress) Stop(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.started, id)
}

type fakeHost struct {
	mu     sync.Mutex
	calls  []string
	active map[string]bool
}

func (h *fakeHost) run(_ context.Context, name string, args ...string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, name+" "+strings.Join(args, " "))
	if name != "systemctl" || len(args) == 0 {
		return nil, nil
	}
	unit := args[len(args)-1]
	switch args[0] {
	case "start":
		h.active[unit] = true
	case "stop":
		h.active[unit] = false
	case "show":
		if len(args) > 1 && strings.HasPrefix(args[1], "--property=Id,ActiveState") {
			var sb strings.Builder
			for i, u := range args[2:] {
				if i > 0 {
					sb.WriteByte('\n')
				}
				state := "inactive"
				pid := "0"
				inv := ""
				if h.active[u] {
					state = "active"
					pid = "1234"
					inv = "stable"
				}
				sb.WriteString("Id=")
				sb.WriteString(u)
				sb.WriteString("\nActiveState=")
				sb.WriteString(state)
				if strings.Contains(args[1], "MainPID") {
					sb.WriteString("\nMainPID=")
					sb.WriteString(pid)
				}
				if strings.Contains(args[1], "InvocationID") {
					sb.WriteString("\nInvocationID=")
					sb.WriteString(inv)
				}
				sb.WriteByte('\n')
			}
			return []byte(sb.String()), nil
		}
		if h.active[unit] {
			return []byte("active\n"), nil
		}
		return []byte("inactive\n"), nil
	}
	return nil, nil
}

func (h *fakeHost) count(prefix string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func TestProviderLifecycle(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	rootfs := filepath.Join(base, "rootfs")
	if err := os.MkdirAll(filepath.Join(rootfs, "etc"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(rootfs, "etc", "passwd"), []byte("agent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"), 0o600)
	_ = os.WriteFile(filepath.Join(rootfs, "etc", "group"), []byte("agent:x:10001:\nog-runtime:x:10002:\n"), 0o600)
	host := &fakeHost{active: map[string]bool{}}
	nsf := &fakeNetNS{created: map[string]bool{}}
	eg := &fakeEgress{started: map[string]netip.Addr{}}
	var chowned []int
	o := Options{
		DataDir: filepath.Join(base, "data"), UnitDir: filepath.Join(base, "units"), Run: host.run, CreateUsers: true,
		Pull:  func(context.Context, string, string) (string, error) { return rootfs, nil },
		Chown: func(_ string, uid, _ int) error { chowned = append(chowned, uid); return nil },
		NetNS: nsf, Egress: eg,
	}
	_ = os.MkdirAll(o.UnitDir, 0o700)
	p, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	spec := docker.Spec{
		InstanceID: "ins_01AAA", TenantID: "tnt_1", Image: "reg/runtime@sha256:x", CPUMillis: 1000, MemoryBytes: 1 << 30,
		Env: map[string]string{"OPENGENT_INSTANCE_ID": "ins_01AAA"},
	}
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	second := spec
	second.InstanceID = "ins_01BBB"
	if err := p.Ensure(ctx, second); err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(filepath.Join(o.UnitDir, UnitName("ins_01BBB")))
	if err != nil || !strings.Contains(string(unit), "uid=200003,gid=200003") {
		t.Fatalf("second instance gets the next slot: %v\n%s", err, unit)
	}
	env, _ := os.ReadFile(filepath.Join(o.DataDir, "instances", "ins_01BBB", "env"))
	if !strings.Contains(string(env), `OPENGENT_EGRESS_PROXY="http://127.0.0.1:3128"`) || !strings.Contains(string(env), `OPENGENT_AGENT_UID="200002"`) {
		t.Fatalf("env: %s", env)
	}
	if !strings.Contains(string(unit), "NetworkNamespacePath=/run/netns/opengent-01bbb") || !nsf.created["opengent-01bbb"] {
		t.Fatalf("network namespace: %v\n%s", nsf.created, unit)
	}
	if eg.started["ins_01BBB"] != netip.MustParseAddr("127.77.0.1") {
		t.Fatalf("egress entries: %v", eg.started)
	}
	if a, _ := p.InstanceAddr(ctx, "ins_01BBB", ""); a != netip.MustParseAddr("127.77.0.1") {
		t.Fatalf("instance key: %v", a)
	}
	if st, _ := os.Stat(filepath.Join(o.DataDir, "instances", "ins_01BBB", "env")); st.Mode().Perm() != 0o600 {
		t.Fatalf("env file mode %v", st.Mode())
	}
	passwd, _ := os.ReadFile(filepath.Join(o.DataDir, "instances", "ins_01AAA", "passwd"))
	if !strings.Contains(string(passwd), "agent:x:200000:200000") {
		t.Fatalf("passwd: %s", passwd)
	}
	if chowned[0] != 200000 || host.count("useradd") != 4 {
		t.Fatalf("chown %v, useradd %d", chowned, host.count("useradd"))
	}
	starts := host.count("systemctl start")
	if err := p.Ensure(ctx, spec); err != nil || host.count("systemctl start") != starts {
		t.Fatalf("ensure on a running instance must not restart: %v", err)
	}
	if err := p.Stop(ctx, "ins_01AAA", 0); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Status(ctx, "ins_01AAA"); st.State != docker.StateStopped {
		t.Fatalf("status after stop: %+v", st)
	}
	if err := p.Ensure(ctx, spec); err != nil || host.count("systemctl start") != starts+1 {
		t.Fatalf("ensure after stop starts the unit: %v", err)
	}
	cpu, mem, n, err := p.RunningUsage(ctx)
	if err != nil || n != 2 || cpu != 2000 || mem != 2<<30 {
		t.Fatalf("usage %d %d %d %v", cpu, mem, n, err)
	}
	o.NetNS, o.Egress = nsf, eg
	p2, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := p2.List(ctx); len(list) != 2 {
		t.Fatalf("list after reload: %v", list)
	}
	if err := p2.Delete(ctx, "ins_01AAA", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(o.UnitDir, UnitName("ins_01AAA"))); !os.IsNotExist(err) {
		t.Fatal("unit file must be removed")
	}
	if _, err := os.Stat(filepath.Join(o.DataDir, "instances", "ins_01AAA")); !os.IsNotExist(err) {
		t.Fatal("instance directory must be removed")
	}
	if nsf.created["opengent-01aaa"] || eg.started["ins_01AAA"].IsValid() {
		t.Fatal("namespace and egress entries must be removed")
	}
	if st, _ := p2.Status(ctx, "ins_01AAA"); st.State != docker.StateMissing {
		t.Fatalf("status after delete: %+v", st)
	}
	third := spec
	third.InstanceID = "ins_01CCC"
	if err := p2.Ensure(ctx, third); err != nil {
		t.Fatal(err)
	}
	if u, _ := os.ReadFile(filepath.Join(o.UnitDir, UnitName("ins_01CCC"))); !strings.Contains(string(u), "uid=200001,gid=200001") {
		t.Fatalf("freed slot is reused:\n%s", u)
	}
	if _, err := p2.Dial(ctx, "ins_01ZZZ", 7444); !errors.Is(err, docker.ErrNotFound) {
		t.Fatalf("dial unknown instance: %v", err)
	}
}

func TestEnsureRejectsAccountsOutsideRootfs(t *testing.T) {
	t.Parallel()
	for _, account := range []string{"passwd", "group"} {
		t.Run(account, func(t *testing.T) {
			base := t.TempDir()
			rootfs := filepath.Join(base, "rootfs")
			if err := os.MkdirAll(filepath.Join(rootfs, "etc"), 0o700); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(base, "host-file")
			if err := os.WriteFile(outside, []byte("host-only-content\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(rootfs, "etc", account)); err != nil {
				t.Fatal(err)
			}
			if err := ensureMountPoints(rootfs); err != nil {
				t.Fatal(err)
			}
			p, err := New(Options{
				DataDir: filepath.Join(base, "data"),
				Pull:    func(context.Context, string, string) (string, error) { return rootfs, nil },
				Chown:   func(string, int, int) error { return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			err = p.Ensure(context.Background(), docker.Spec{InstanceID: "ins_test", TenantID: "tnt_test", Image: "test"})
			if err == nil || !strings.Contains(err.Error(), "read "+account+" from the runtime image") {
				t.Fatalf("expected refusal to read account outside rootfs, got %v", err)
			}
			if _, err := os.Stat(filepath.Join(p.instanceDir("ins_test"), account)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("host account file must not be copied into the instance: %v", err)
			}
		})
	}
}
