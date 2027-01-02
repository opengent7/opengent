package systemd

import (
	"context"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

type wakeBenchHost struct {
	mu                sync.Mutex
	active            map[string]bool
	loaded            map[string]bool
	users             map[int]string
	daemonReloadDelay time.Duration
	useraddDelay      time.Duration
	daemonReloads     atomic.Int64
	useradds          atomic.Int64
	systemctlShows    atomic.Int64
	systemctlStarts   atomic.Int64
}

func (h *wakeBenchHost) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch name {
	case "useradd":
		h.useradds.Add(1)
		if h.useraddDelay > 0 {
			time.Sleep(h.useraddDelay)
		}
		h.mu.Lock()
		var uid int
		var okUID bool
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--uid" {
				if parsed, err := strconv.Atoi(args[i+1]); err == nil {
					uid = parsed
					okUID = true
				}
			}
		}
		if okUID && len(args) > 0 {
			h.users[uid] = args[len(args)-1]
		}
		h.mu.Unlock()
		return nil, nil
	case "systemctl":
		if len(args) == 0 {
			return nil, nil
		}
		switch args[0] {
		case "daemon-reload":
			h.daemonReloads.Add(1)
			if h.daemonReloadDelay > 0 {
				time.Sleep(h.daemonReloadDelay)
			}
			h.mu.Lock()
			for u := range h.loaded {
				h.loaded[u] = true
			}
			h.mu.Unlock()
			return nil, nil
		case "start":
			h.systemctlStarts.Add(1)
			h.mu.Lock()
			unit := args[len(args)-1]
			h.active[unit] = true
			h.loaded[unit] = true
			h.mu.Unlock()
			return nil, nil
		case "stop":
			h.mu.Lock()
			unit := args[len(args)-1]
			h.active[unit] = false
			h.mu.Unlock()
			return nil, nil
		case "show":
			h.systemctlShows.Add(1)
			unit := args[len(args)-1]
			h.mu.Lock()
			act := h.active[unit]
			loaded := h.loaded[unit]
			h.mu.Unlock()
			activeStr := "inactive"
			if act {
				activeStr = "active"
			}
			if len(args) > 1 && strings.Contains(args[1], "LoadState") {
				loadStr := "not-found"
				if loaded {
					loadStr = "loaded"
				}
				return []byte("LoadState=" + loadStr + "\nActiveState=" + activeStr + "\nNeedDaemonReload=no\n"), nil
			}
			return []byte(activeStr + "\n"), nil
		}
	}
	return nil, nil
}

func setupWakeBench(b *testing.B, count int, daemonReloadDelay, useraddDelay time.Duration) (*Provider, *wakeBenchHost, []docker.Spec, []string) {
	b.Helper()
	base := b.TempDir()
	rootfs := filepath.Join(base, "rootfs")
	unitsDir := filepath.Join(base, "units")
	dataDir := filepath.Join(base, "data")
	runDir := filepath.Join(base, "run")
	for _, dir := range []string{filepath.Join(rootfs, "etc"), unitsDir, dataDir, runDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(rootfs, "etc", "passwd"), []byte("agent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"), 0o600); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootfs, "etc", "group"), []byte("agent:x:10001:\nog-runtime:x:10002:\n"), 0o600); err != nil {
		b.Fatal(err)
	}
	host := &wakeBenchHost{
		active: make(map[string]bool, count),
		loaded: make(map[string]bool, count),
		users:  make(map[int]string, count*2),
	}
	p, err := New(Options{
		DataDir:     dataDir,
		RunDir:      runDir,
		UnitDir:     unitsDir,
		CreateUsers: true,
		Run:         host.run,
		Pull:        func(context.Context, string, string) (string, error) { return rootfs, nil },
		Chown:       func(string, int, int) error { return nil },
		NetNS:       &fakeNetNS{created: map[string]bool{}},
		Egress:      &fakeEgress{started: map[string]netip.Addr{}},
	})
	if err != nil {
		b.Fatal(err)
	}
	p.lookupUser = func(uidStr string) (*user.User, error) {
		uid, err := strconv.Atoi(uidStr)
		if err != nil {
			return nil, user.UnknownUserIdError(0)
		}
		host.mu.Lock()
		uname, ok := host.users[uid]
		host.mu.Unlock()
		if !ok {
			return nil, user.UnknownUserIdError(uid)
		}
		return &user.User{Uid: uidStr, Gid: uidStr, Username: uname}, nil
	}
	ctx := context.Background()
	specs := make([]docker.Spec, count)
	trackedCap := count*5 + 1
	trackedFiles := make([]string, 0, trackedCap)
	for i := range count {
		id := fmt.Sprintf("ins_%04d", i)
		specs[i] = docker.Spec{
			InstanceID:  id,
			TenantID:    "tnt_bench",
			Image:       "reg/runtime@sha256:bench",
			CPUMillis:   1000,
			MemoryBytes: 1 << 30,
			Env: map[string]string{
				"OPENGENT_INSTANCE_ID": id,
				"OPENGENT_TENANT_ID":   "tnt_bench",
			},
		}
		if err := p.Ensure(ctx, specs[i]); err != nil {
			b.Fatal(err)
		}
		if err := p.Stop(ctx, id, 0); err != nil {
			b.Fatal(err)
		}
		dir := p.instanceDir(id)
		trackedFiles = append(trackedFiles,
			filepath.Join(dir, "passwd"),
			filepath.Join(dir, "group"),
			filepath.Join(dir, "resolv.conf"),
			filepath.Join(dir, "hosts"),
			filepath.Join(dir, "env"),
		)
	}
	trackedFiles = append(trackedFiles, p.stateFile)
	host.daemonReloadDelay = daemonReloadDelay
	host.useraddDelay = useraddDelay
	host.daemonReloads.Store(0)
	host.useradds.Store(0)
	host.systemctlShows.Store(0)
	host.systemctlStarts.Store(0)
	return p, host, specs, trackedFiles
}

func snapshotFiles(tb testing.TB, paths []string) []fs.FileInfo {
	tb.Helper()
	infos := make([]fs.FileInfo, len(paths))
	for i, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			tb.Fatal(err)
		}
		infos[i] = info
	}
	return infos
}

func countFileRewrites(tb testing.TB, paths []string, prev []fs.FileInfo) int64 {
	tb.Helper()
	var rewrites int64
	for i, path := range paths {
		cur, err := os.Lstat(path)
		if err != nil {
			tb.Fatal(err)
		}
		if !os.SameFile(prev[i], cur) {
			rewrites++
			prev[i] = cur
		}
	}
	return rewrites
}

func runWake50Benchmark(b *testing.B, daemonReloadDelay, useraddDelay time.Duration) {
	p, host, specs, trackedFiles := setupWakeBench(b, 50, daemonReloadDelay, useraddDelay)
	instanceFiles := trackedFiles[:len(trackedFiles)-1]
	prevInfos := snapshotFiles(b, instanceFiles)
	prevStateInfo, err := os.Lstat(p.stateFile)
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	var totalInstanceRewrites int64
	var totalStateRewrites int64
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		host.mu.Lock()
		for _, s := range specs {
			host.active[UnitName(s.InstanceID)] = false
		}
		host.mu.Unlock()
		b.StartTimer()
		for _, s := range specs {
			if err := p.Ensure(ctx, s); err != nil {
				b.Fatal(err)
			}
			b.StopTimer()
			curStateInfo, err := os.Lstat(p.stateFile)
			if err != nil {
				b.Fatal(err)
			}
			if !os.SameFile(prevStateInfo, curStateInfo) {
				totalStateRewrites++
				prevStateInfo = curStateInfo
			}
			b.StartTimer()
		}
		b.StopTimer()
		totalInstanceRewrites += countFileRewrites(b, instanceFiles, prevInfos)
		b.StartTimer()
	}
	b.ReportMetric(float64(host.daemonReloads.Load())/float64(b.N), "daemon-reloads/op")
	b.ReportMetric(float64(host.useradds.Load())/float64(b.N), "useradds/op")
	b.ReportMetric(float64(totalInstanceRewrites+totalStateRewrites)/float64(b.N), "file-rewrites/op")
	b.ReportMetric(float64(totalStateRewrites)/float64(b.N), "state-rewrites/op")
	b.ReportMetric(float64(host.systemctlShows.Load())/float64(b.N), "shows/op")
	b.ReportMetric(float64(host.systemctlStarts.Load())/float64(b.N), "starts/op")
}

func BenchmarkPerf10WHSystemdWake50Stopped(b *testing.B) {
	runWake50Benchmark(b, 0, 0)
}

func BenchmarkPerf10WHSystemdWake50StoppedRealisticLatency(b *testing.B) {
	runWake50Benchmark(b, 500*time.Millisecond, 20*time.Millisecond)
}
