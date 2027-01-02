package systemd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

type sharedDataProtectedFixture struct {
	mu           sync.Mutex
	base         string
	dataDir      string
	instancesDir string
	identBase    string
	builtCount   int
	owners       []dataOwnership
	identDirs    []string
	mkdirAll     func(string, os.FileMode) error
	removeAll    func(string) error
}

func (f *sharedDataProtectedFixture) mkdir(path string, perm os.FileMode) error {
	if f.mkdirAll != nil {
		return f.mkdirAll(path, perm)
	}
	return os.MkdirAll(path, perm)
}

func (f *sharedDataProtectedFixture) remove(path string) error {
	if f.removeAll != nil {
		return f.removeAll(path)
	}
	return os.RemoveAll(path)
}

var (
	sharedFixturesMu sync.Mutex
	sharedFixtures   = map[bool]*sharedDataProtectedFixture{}
)

func removeDirParallel(base string) error {
	if base == "" {
		return nil
	}
	var targets []string
	for _, sub := range []string{filepath.Join(base, "data", "instances"), filepath.Join(base, "identity")} {
		entries, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, e := range entries {
			targets = append(targets, filepath.Join(sub, e.Name()))
		}
	}
	if len(targets) > 0 {
		workers := min(max(runtime.GOMAXPROCS(0), 1), 8, len(targets))
		ch := make(chan string, len(targets))
		for _, p := range targets {
			ch <- p
		}
		close(ch)
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for p := range ch {
					_ = os.RemoveAll(p)
				}
			}()
		}
		wg.Wait()
	}
	return os.RemoveAll(base)
}

func TestMain(m *testing.M) {
	code := m.Run()
	sharedFixturesMu.Lock()
	var cleanupErr error
	for _, f := range sharedFixtures {
		if err := removeDirParallel(f.base); err != nil && cleanupErr == nil {
			cleanupErr = err
		}
	}
	sharedFixturesMu.Unlock()
	if cleanupErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "systemd test fixture cleanup failed: %v\n", cleanupErr)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func (f *sharedDataProtectedFixture) ensureCount(n int, needsToken bool, injectFail func(i int) error) ([]dataOwnership, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.base == "" {
		base, err := os.MkdirTemp("", "og-systemd-fixture-*")
		if err != nil {
			return nil, nil, err
		}
		dataDir := filepath.Join(base, "data")
		instancesDir := filepath.Join(dataDir, "instances")
		identBase := filepath.Join(base, "identity")
		if err := f.mkdir(instancesDir, 0o700); err != nil {
			return nil, nil, errors.Join(err, f.remove(base))
		}
		if err := f.mkdir(identBase, 0o700); err != nil {
			return nil, nil, errors.Join(err, f.remove(base))
		}
		f.base = base
		f.dataDir = dataDir
		f.instancesDir = instancesDir
		f.identBase = identBase
	}

	if n > f.builtCount {
		start := f.builtCount
		addCount := n - start
		newOwners := make([]dataOwnership, addCount)
		newIdentDirs := make([]string, addCount)
		workers := min(max(runtime.GOMAXPROCS(0), 1), 8, addCount)
		jobs := make(chan int, addCount)
		for i := start; i < n; i++ {
			jobs <- i
		}
		close(jobs)

		var (
			errMu    sync.Mutex
			firstErr error
			wg       sync.WaitGroup
		)
		setErr := func(err error) {
			errMu.Lock()
			if firstErr == nil {
				firstErr = err
			}
			errMu.Unlock()
		}
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					if injectFail != nil {
						if err := injectFail(i); err != nil {
							setErr(err)
							return
						}
					}
					id := fmt.Sprintf("ins_%04d", i)
					dir := filepath.Join(f.instancesDir, id)
					identDir := filepath.Join(f.identBase, id)
					if err := f.remove(dir); err != nil {
						setErr(err)
						return
					}
					if err := f.remove(identDir); err != nil {
						setErr(err)
						return
					}
					for _, sub := range []string{dir, filepath.Join(dir, "home"), filepath.Join(dir, "workspace")} {
						if err := f.mkdir(sub, 0o700); err != nil {
							setErr(err)
							return
						}
					}
					owner, err := inspectData(dir, dataOwnership{
						Instance:   id,
						Tenant:     "tnt_bench",
						Slot:       i,
						Generation: 0,
						Owner:      "op_bench",
					})
					if err != nil {
						setErr(err)
						return
					}
					b, err := json.Marshal(owner)
					if err != nil {
						setErr(err)
						return
					}
					if err := os.WriteFile(filepath.Join(dir, dataOwnerFile), b, 0o600); err != nil {
						setErr(err)
						return
					}
					if err := f.mkdir(identDir, 0o700); err != nil {
						setErr(err)
						return
					}
					if needsToken {
						if err := os.WriteFile(filepath.Join(identDir, ".needs-token"), []byte("1"), 0o600); err != nil {
							setErr(err)
							return
						}
					}
					newOwners[i-start] = owner
					newIdentDirs[i-start] = identDir
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			errs := []error{firstErr}
			for i := start; i < n; i++ {
				id := fmt.Sprintf("ins_%04d", i)
				if rmErr := f.remove(filepath.Join(f.instancesDir, id)); rmErr != nil {
					errs = append(errs, rmErr)
				}
				if rmErr := f.remove(filepath.Join(f.identBase, id)); rmErr != nil {
					errs = append(errs, rmErr)
				}
			}
			return nil, nil, errors.Join(errs...)
		}
		f.owners = append(f.owners, newOwners...)
		f.identDirs = append(f.identDirs, newIdentDirs...)
		f.builtCount = n
	}

	ownersCopy := make([]dataOwnership, n)
	copy(ownersCopy, f.owners[:n])
	identCopy := make([]string, n)
	copy(identCopy, f.identDirs[:n])
	return ownersCopy, identCopy, nil
}

func getSharedDataProtectedFixture(tb testing.TB, n int, needsToken bool) (*sharedDataProtectedFixture, []dataOwnership, []string) {
	tb.Helper()
	sharedFixturesMu.Lock()
	f, ok := sharedFixtures[needsToken]
	if !ok {
		f = &sharedDataProtectedFixture{}
		sharedFixtures[needsToken] = f
	}
	sharedFixturesMu.Unlock()

	ownersCopy, identCopy, err := f.ensureCount(n, needsToken, nil)
	if err != nil {
		tb.Fatal(err)
	}
	return f, ownersCopy, identCopy
}

func TestSharedDataProtectedFixtureRollsBackOnGrowthError(t *testing.T) {
	t.Parallel()
	f := &sharedDataProtectedFixture{}
	t.Cleanup(func() {
		if err := removeDirParallel(f.base); err != nil {
			t.Errorf("removeDirParallel(%s): %v", f.base, err)
		}
	})

	owners, idents, err := f.ensureCount(4, true, nil)
	if err != nil || len(owners) != 4 || len(idents) != 4 {
		t.Fatalf("initial ensureCount(4) = (%d, %d, %v)", len(owners), len(idents), err)
	}

	injected := errors.New("injected growth error")
	if _, _, err := f.ensureCount(12, true, func(i int) error {
		if i == 9 {
			return injected
		}
		return nil
	}); !errors.Is(err, injected) {
		t.Fatalf("expected injected error, got %v", err)
	}
	if f.builtCount != 4 {
		t.Fatalf("builtCount after rollback = %d, want 4", f.builtCount)
	}
	for i := 4; i < 12; i++ {
		id := fmt.Sprintf("ins_%04d", i)
		if _, err := os.Stat(filepath.Join(f.instancesDir, id)); !os.IsNotExist(err) {
			t.Fatalf("expected rolled-back instance dir %s to be removed, stat err=%v", id, err)
		}
		if _, err := os.Stat(filepath.Join(f.identBase, id)); !os.IsNotExist(err) {
			t.Fatalf("expected rolled-back identity dir %s to be removed, stat err=%v", id, err)
		}
	}

	owners2, idents2, err := f.ensureCount(12, true, nil)
	if err != nil || len(owners2) != 12 || len(idents2) != 12 {
		t.Fatalf("retry ensureCount(12) after rollback = (%d, %d, %v)", len(owners2), len(idents2), err)
	}
}

func TestSharedDataProtectedFixturePropagatesCleanupErrorsAndRecovers(t *testing.T) {
	t.Parallel()

	t.Run("init_mkdir_and_cleanup_error", func(t *testing.T) {
		t.Parallel()
		initErr := errors.New("injected init mkdir failure")
		rmErr := errors.New("injected init remove failure")
		var createdBase string
		f := &sharedDataProtectedFixture{
			mkdirAll: func(path string, perm os.FileMode) error {
				if strings.HasSuffix(path, string(filepath.Separator)+"identity") {
					return initErr
				}
				return os.MkdirAll(path, perm)
			},
			removeAll: func(path string) error {
				createdBase = path
				return rmErr
			},
		}
		t.Cleanup(func() {
			if createdBase != "" {
				if err := os.RemoveAll(createdBase); err != nil {
					t.Errorf("cleanup %s: %v", createdBase, err)
				}
			}
		})

		_, _, err := f.ensureCount(2, true, nil)
		if !errors.Is(err, initErr) || !errors.Is(err, rmErr) {
			t.Fatalf("ensureCount err = %v, want both initErr and rmErr", err)
		}
		if f.base != "" {
			t.Fatalf("expected f.base empty after init failure, got %q", f.base)
		}
	})

	t.Run("growth_rollback_cleanup_error_and_retry_recovery", func(t *testing.T) {
		t.Parallel()
		f := &sharedDataProtectedFixture{}
		t.Cleanup(func() {
			f.mkdirAll = nil
			f.removeAll = nil
			if err := removeDirParallel(f.base); err != nil {
				t.Errorf("removeDirParallel(%s): %v", f.base, err)
			}
		})

		if _, _, err := f.ensureCount(2, true, nil); err != nil {
			t.Fatalf("initial ensureCount(2): %v", err)
		}

		targetIdentDir := filepath.Join(f.identBase, "ins_0002")
		ins2Created := make(chan struct{})
		var ins2Once sync.Once
		f.mkdirAll = func(path string, perm os.FileMode) error {
			err := os.MkdirAll(path, perm)
			if err == nil && path == targetIdentDir {
				ins2Once.Do(func() { close(ins2Created) })
			}
			return err
		}

		growthErr := errors.New("injected growth failure")
		rollbackErr := errors.New("injected rollback remove failure")
		f.removeAll = func(path string) error {
			if path == targetIdentDir {
				if _, statErr := os.Stat(path); statErr == nil {
					return rollbackErr
				}
			}
			return os.RemoveAll(path)
		}

		_, _, err := f.ensureCount(8, true, func(i int) error {
			if i == 7 {
				<-ins2Created
				return growthErr
			}
			return nil
		})
		if !errors.Is(err, growthErr) || !errors.Is(err, rollbackErr) {
			t.Fatalf("growth err = %v, want both growthErr and rollbackErr", err)
		}
		if f.builtCount != 2 {
			t.Fatalf("builtCount = %d, want 2", f.builtCount)
		}
		if _, statErr := os.Stat(targetIdentDir); statErr != nil {
			t.Fatalf("expected stale dir %s to remain after failed rollback, stat err = %v", targetIdentDir, statErr)
		}

		f.mkdirAll = nil
		f.removeAll = nil
		owners, idents, err := f.ensureCount(8, true, nil)
		if err != nil || len(owners) != 8 || len(idents) != 8 {
			t.Fatalf("retry after incomplete rollback = (%d, %d, %v)", len(owners), len(idents), err)
		}
	})
}

func benchSystemdProvider(b *testing.B, n int, spawnDelay time.Duration) (*Provider, *atomic.Int64) {
	b.Helper()
	var spawns atomic.Int64
	active := make(map[string]bool, n)
	recs := make(map[string]record, n)
	for i := range n {
		id := fmt.Sprintf("ins_%04d", i)
		recs[id] = record{Slot: i, TenantID: "tnt_bench", CPUMillis: 1000, MemoryBytes: 1 << 30}
		active[UnitName(id)] = i%5 != 0
	}
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		spawns.Add(1)
		if spawnDelay > 0 {
			time.Sleep(spawnDelay)
		}
		if name != "systemctl" || len(args) == 0 || args[0] != "show" {
			return nil, nil
		}
		batch := false
		var units []string
		for _, a := range args[1:] {
			if strings.HasPrefix(a, "--property=Id,ActiveState") {
				batch = true
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			units = append(units, a)
		}
		var sb strings.Builder
		if batch {
			for i, u := range units {
				if i > 0 {
					sb.WriteByte('\n')
				}
				state := "inactive"
				if active[u] {
					state = "active"
				}
				sb.WriteString("Id=")
				sb.WriteString(u)
				sb.WriteString("\nActiveState=")
				sb.WriteString(state)
				sb.WriteByte('\n')
			}
			return []byte(sb.String()), nil
		}
		u := units[len(units)-1]
		if active[u] {
			return []byte("active\n"), nil
		}
		return []byte("inactive\n"), nil
	}
	p, err := New(Options{DataDir: b.TempDir(), UnitDir: b.TempDir(), Run: run})
	if err != nil {
		b.Fatal(err)
	}
	p.recs = recs
	return p, &spawns
}

func BenchmarkSystemdRunningUsage200(b *testing.B) {
	p, spawns := benchSystemdProvider(b, 200, 100*time.Microsecond)
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		cpu, mem, running, err := p.RunningUsage(ctx)
		if err != nil || running != 160 || cpu != 160_000 || mem != 160*(1<<30) {
			b.Fatalf("RunningUsage = (%d, %d, %d, %v)", cpu, mem, running, err)
		}
	}
	b.ReportMetric(float64(spawns.Load())/float64(b.N), "spawns/op")
}

func BenchmarkSystemdList200(b *testing.B) {
	p, spawns := benchSystemdProvider(b, 200, 100*time.Microsecond)
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		list, err := p.List(ctx)
		if err != nil || len(list) != 200 {
			b.Fatalf("List = (%d, %v)", len(list), err)
		}
	}
	b.ReportMetric(float64(spawns.Load())/float64(b.N), "spawns/op")
}

func BenchmarkSystemdVolumeUsageCancel10k(b *testing.B) {
	dataDir := b.TempDir()
	p, err := New(Options{DataDir: dataDir, UnitDir: b.TempDir()})
	if err != nil {
		b.Fatal(err)
	}
	id := "ins_walk10k"
	p.recs[id] = record{Slot: 0, TenantID: "tnt_bench"}
	root := p.instanceDir(id)
	for d := range 100 {
		sub := filepath.Join(root, fmt.Sprintf("dir-%02d", d))
		if err := os.MkdirAll(sub, 0o700); err != nil {
			b.Fatal(err)
		}
		for f := range 100 {
			if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("f-%02d", f)), []byte("x"), 0o600); err != nil {
				b.Fatal(err)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b.ResetTimer()
	for range b.N {
		_, _ = p.VolumeUsage(ctx)
	}
}

func TestSystemdBatch200UnitsMixedAndChunking(t *testing.T) {
	t.Parallel()
	var spawns atomic.Int64
	active := make(map[string]bool)
	missing := make(map[string]bool)
	recs := make(map[string]record)
	for i := range 200 {
		id := fmt.Sprintf("ins_%04d", i)
		recs[id] = record{Slot: i, TenantID: "tnt_a", CPUMillis: 1000, MemoryBytes: 1 << 30}
		u := UnitName(id)
		switch {
		case i < 20:
			missing[u] = true
		case i < 60:
			active[u] = false
		default:
			active[u] = true
		}
	}
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		spawns.Add(1)
		if name != "systemctl" || len(args) < 2 || args[0] != "show" || args[1] != systemctlShowUnitProps {
			return nil, fmt.Errorf("unexpected cmd: %s %v", name, args)
		}
		var sb strings.Builder
		first := true
		for _, u := range args[2:] {
			if missing[u] {
				continue
			}
			if !first {
				sb.WriteByte('\n')
			}
			first = false
			state := "inactive"
			pid := "0"
			inv := ""
			if active[u] {
				state = "active"
				pid = "1234"
				inv = "inv-" + u
			}
			sb.WriteString("Id=")
			sb.WriteString(u)
			sb.WriteString("\nActiveState=")
			sb.WriteString(state)
			sb.WriteString("\nMainPID=")
			sb.WriteString(pid)
			sb.WriteString("\nInvocationID=")
			sb.WriteString(inv)
			sb.WriteByte('\n')
		}
		return []byte(sb.String()), nil
	}
	p, err := New(Options{DataDir: t.TempDir(), UnitDir: t.TempDir(), Run: run})
	if err != nil {
		t.Fatal(err)
	}
	p.recs = recs

	ctx := context.Background()
	cpu, mem, running, err := p.RunningUsage(ctx)
	if err != nil {
		t.Fatalf("RunningUsage: %v", err)
	}
	if running != 140 || cpu != 140_000 || mem != 140*(1<<30) {
		t.Fatalf("RunningUsage = (%d, %d, %d), want (140000, %d, 140)", cpu, mem, running, 140*(1<<30))
	}
	if spawns.Load() != 1 {
		t.Fatalf("RunningUsage spawns = %d, want 1", spawns.Load())
	}

	spawns.Store(0)
	list, err := p.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 200 || spawns.Load() != 1 {
		t.Fatalf("List len=%d spawns=%d, want 200 and 1", len(list), spawns.Load())
	}
	runningCount, unknownCount, inactiveCount := 0, 0, 0
	for _, st := range list {
		switch {
		case st.State == docker.StateRunning:
			runningCount++
		case st.Detail == "unknown":
			unknownCount++
		case st.Detail == "inactive":
			inactiveCount++
		}
	}
	if runningCount != 140 || unknownCount != 20 || inactiveCount != 40 {
		t.Fatalf("List states = running:%d unknown:%d inactive:%d, want 140/20/40", runningCount, unknownCount, inactiveCount)
	}

	for i := 200; i < 600; i++ {
		id := fmt.Sprintf("ins_%04d", i)
		recs[id] = record{Slot: i, TenantID: "tnt_a", CPUMillis: 500, MemoryBytes: 512 << 20}
		active[UnitName(id)] = true
	}
	p.recs = recs
	spawns.Store(0)
	_, _, running600, err := p.RunningUsage(ctx)
	if err != nil || running600 != 540 || spawns.Load() != 3 {
		t.Fatalf("600-unit RunningUsage = (running=%d, spawns=%d, err=%v), want (540, 3, nil)", running600, spawns.Load(), err)
	}
}

func TestSystemdVolumeUsageCancel10kTree(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	p, err := New(Options{DataDir: dataDir, UnitDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	id := "ins_cancel10k"
	p.recs[id] = record{Slot: 0, TenantID: "tnt_a"}
	root := p.instanceDir(id)
	for d := range 10 {
		sub := filepath.Join(root, fmt.Sprintf("dir-%02d", d))
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		for f := range 10 {
			if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("f-%02d", f)), []byte("0123456789"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	usage, err := p.VolumeUsage(context.Background())
	if err != nil || len(usage) != 1 || usage[0].Bytes != 1_000 {
		t.Fatalf("VolumeUsage(uncancelled) = (%+v, %v), want 1000 bytes", usage, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_, err = p.VolumeUsage(ctx)
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("VolumeUsage(cancelled) err = %v, want context.Canceled", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("VolumeUsage(cancelled) took %v, expected prompt exit", elapsed)
	}
}

type benchUnitMeta struct {
	state string
	pid   string
	inv   string
}

func formatSystemctlShowProps(units []string, props []string, meta map[string]benchUnitMeta) []byte {
	var sb strings.Builder
	for i, u := range units {
		if i > 0 {
			sb.WriteByte('\n')
		}
		m, ok := meta[u]
		if !ok {
			m = benchUnitMeta{state: "inactive", pid: "0"}
		}
		for _, prop := range props {
			switch prop {
			case "Id":
				sb.WriteString("Id=")
				sb.WriteString(u)
				sb.WriteByte('\n')
			case "ActiveState":
				sb.WriteString("ActiveState=")
				sb.WriteString(m.state)
				sb.WriteByte('\n')
			case "MainPID":
				sb.WriteString("MainPID=")
				sb.WriteString(m.pid)
				sb.WriteByte('\n')
			case "InvocationID":
				sb.WriteString("InvocationID=")
				sb.WriteString(m.inv)
				sb.WriteByte('\n')
			}
		}
	}
	return []byte(sb.String())
}

func benchDataProtectedProvider(tb testing.TB, n int, needsToken bool, realSpawn bool, spawnDelay time.Duration) (*Provider, *atomic.Int64) {
	tb.Helper()
	var trueBin string
	if realSpawn {
		var err error
		trueBin, err = exec.LookPath("true")
		if err != nil {
			tb.Skipf("true binary not found for real OS spawn benchmark: %v", err)
		}
	}
	fixture, owners, identList := getSharedDataProtectedFixture(tb, n, needsToken)

	var spawns atomic.Int64
	meta := make(map[string]benchUnitMeta, n)
	recs := make(map[string]record, n)
	identDirs := make(map[string]string, n)

	for i := range n {
		id := fmt.Sprintf("ins_%04d", i)
		dir := filepath.Join(fixture.instancesDir, id)
		identDirs[dir] = identList[i]
		owner := owners[i]

		recs[id] = record{
			Slot:        i,
			TenantID:    "tnt_bench",
			CPUMillis:   1000,
			MemoryBytes: 1 << 30,
			Data:        &owner,
		}
		meta[UnitName(id)] = benchUnitMeta{
			state: "active",
			pid:   strconv.Itoa(10000 + i),
			inv:   fmt.Sprintf("inv-%04d", i),
		}
	}

	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		spawns.Add(1)
		if realSpawn {
			if err := exec.CommandContext(ctx, trueBin).Run(); err != nil {
				return nil, err
			}
		} else if spawnDelay > 0 {
			timer := time.NewTimer(spawnDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		} else if err := ctx.Err(); err != nil {
			return nil, err
		}
		if name != "systemctl" || len(args) == 0 || args[0] != "show" {
			return nil, nil
		}
		var props []string
		var units []string
		for _, a := range args[1:] {
			if p, ok := strings.CutPrefix(a, "--property="); ok {
				props = strings.Split(p, ",")
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			units = append(units, a)
		}
		return formatSystemctlShowProps(units, props, meta), nil
	}

	p, err := New(Options{DataDir: fixture.dataDir, UnitDir: tb.TempDir(), Run: run})
	if err != nil {
		tb.Fatal(err)
	}
	p.recs = recs
	p.openIdentity = func(_ string, dir string, _ record, _ int) (*os.Root, error) {
		return os.OpenRoot(identDirs[dir])
	}
	return p, &spawns
}

func BenchmarkSystemdListDataProtectedHealthy500RealSpawn(b *testing.B) {
	p, spawns := benchDataProtectedProvider(b, 500, false, true, 0)
	ctx := context.Background()
	spawns.Store(0)
	b.ResetTimer()
	for range b.N {
		list, err := p.List(ctx)
		if err != nil || len(list) != 500 {
			b.Fatalf("List = (%d, %v)", len(list), err)
		}
		for _, st := range list {
			if st.State != docker.StateRunning || st.Detail != "active" {
				b.Fatalf("unexpected status %+v, want running/active", st)
			}
		}
	}
	b.ReportMetric(float64(spawns.Load())/float64(b.N), "spawns/op")
}

func BenchmarkSystemdListDataProtectedNeedsToken1000RealSpawn(b *testing.B) {
	p, spawns := benchDataProtectedProvider(b, 1000, true, true, 0)
	ctx := context.Background()
	spawns.Store(0)
	b.ResetTimer()
	for range b.N {
		list, err := p.List(ctx)
		if err != nil || len(list) != 1000 {
			b.Fatalf("List = (%d, %v)", len(list), err)
		}
		for _, st := range list {
			if st.State != docker.StateRunning || st.Detail != docker.DetailIdentityMissing {
				b.Fatalf("unexpected status %+v, want running/%s", st, docker.DetailIdentityMissing)
			}
		}
	}
	b.ReportMetric(float64(spawns.Load())/float64(b.N), "spawns/op")
}

func BenchmarkSystemdListDataProtectedHealthy500InMemory(b *testing.B) {
	p, spawns := benchDataProtectedProvider(b, 500, false, false, 0)
	ctx := context.Background()
	spawns.Store(0)
	b.ResetTimer()
	for range b.N {
		list, err := p.List(ctx)
		if err != nil || len(list) != 500 {
			b.Fatalf("List = (%d, %v)", len(list), err)
		}
		for _, st := range list {
			if st.State != docker.StateRunning || st.Detail != "active" {
				b.Fatalf("unexpected status %+v, want running/active", st)
			}
		}
	}
	b.ReportMetric(float64(spawns.Load())/float64(b.N), "spawns/op")
}

func BenchmarkSystemdListDataProtectedNeedsToken1000InMemory(b *testing.B) {
	p, spawns := benchDataProtectedProvider(b, 1000, true, false, 0)
	ctx := context.Background()
	spawns.Store(0)
	b.ResetTimer()
	for range b.N {
		list, err := p.List(ctx)
		if err != nil || len(list) != 1000 {
			b.Fatalf("List = (%d, %v)", len(list), err)
		}
		for _, st := range list {
			if st.State != docker.StateRunning || st.Detail != docker.DetailIdentityMissing {
				b.Fatalf("unexpected status %+v, want running/%s", st, docker.DetailIdentityMissing)
			}
		}
	}
	b.ReportMetric(float64(spawns.Load())/float64(b.N), "spawns/op")
}

func BenchmarkSystemdListDataProtectedSlowSystemctl500(b *testing.B) {
	p, spawns := benchDataProtectedProvider(b, 500, false, false, 2*time.Millisecond)
	ctx := context.Background()
	spawns.Store(0)
	b.ResetTimer()
	for range b.N {
		list, err := p.List(ctx)
		if err != nil || len(list) != 500 {
			b.Fatalf("List = (%d, %v)", len(list), err)
		}
		for _, st := range list {
			if st.State != docker.StateRunning || st.Detail != "active" {
				b.Fatalf("unexpected status %+v, want running/active", st)
			}
		}
	}
	b.ReportMetric(float64(spawns.Load())/float64(b.N), "spawns/op")
}

func BenchmarkSystemdListDataProtectedCancelMidBatch1000(b *testing.B) {
	p, spawns := benchDataProtectedProvider(b, 1000, true, false, 0)
	baseRun := p.o.Run
	var iterSpawns atomic.Int64
	var cancelFunc context.CancelFunc
	p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		n := iterSpawns.Add(1)
		out, err := baseRun(ctx, name, args...)
		if n == 4 && cancelFunc != nil {
			cancelFunc()
		}
		return out, err
	}
	spawns.Store(0)
	b.ResetTimer()
	for range b.N {
		iterSpawns.Store(0)
		ctx, cancel := context.WithCancel(context.Background())
		cancelFunc = cancel
		_, err := p.List(ctx)
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			b.Fatalf("List unexpected err = %v", err)
		}
	}
	b.ReportMetric(float64(spawns.Load())/float64(b.N), "spawns/op")
}
