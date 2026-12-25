package systemd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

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
		if name != "systemctl" || len(args) < 2 || args[0] != "show" || args[1] != "--property=Id,ActiveState" {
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
	dataDir := t.TempDir()
	p, err := New(Options{DataDir: dataDir, UnitDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	id := "ins_cancel10k"
	p.recs[id] = record{Slot: 0, TenantID: "tnt_a"}
	root := p.instanceDir(id)
	for d := range 100 {
		sub := filepath.Join(root, fmt.Sprintf("dir-%02d", d))
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		for f := range 100 {
			if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("f-%02d", f)), []byte("0123456789"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	usage, err := p.VolumeUsage(context.Background())
	if err != nil || len(usage) != 1 || usage[0].Bytes != 100_000 {
		t.Fatalf("VolumeUsage(uncancelled) = (%+v, %v), want 100000 bytes", usage, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_, err = p.VolumeUsage(ctx)
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("VolumeUsage(cancelled) err = %v, want context.Canceled", err)
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("VolumeUsage(cancelled) took %v, expected immediate exit", elapsed)
	}
}
