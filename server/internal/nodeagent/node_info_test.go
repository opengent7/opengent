package nodeagent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

type dynamicNodeInfoProvider struct {
	*fakeProvider
	mu            sync.Mutex
	capacity      docker.Capacity
	externalCPU   int64
	externalMem   int64
	infoCalls     atomic.Int64
	externalCalls atomic.Int64
}

func newDynamicNodeInfoProvider(capacity docker.Capacity, extCPU, extMem int64) *dynamicNodeInfoProvider {
	return &dynamicNodeInfoProvider{
		fakeProvider: newFake(),
		capacity:     capacity,
		externalCPU:  extCPU,
		externalMem:  extMem,
	}
}

func (p *dynamicNodeInfoProvider) setMetrics(capacity docker.Capacity, extCPU, extMem int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.capacity = capacity
	p.externalCPU = extCPU
	p.externalMem = extMem
}

func (p *dynamicNodeInfoProvider) Info(context.Context) (docker.Capacity, error) {
	p.infoCalls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.capacity, nil
}

func (p *dynamicNodeInfoProvider) ExternalUsage(context.Context) (int64, int64, error) {
	p.externalCalls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.externalCPU, p.externalMem, nil
}

func TestNodeInfoCachesKnownFormFactor(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		detected string
		want     string
	}{
		{name: "kvm-vm", detected: formFactorKVMVM, want: formFactorKVMVM},
		{name: "bare-metal", detected: formFactorBareMetal, want: formFactorBareMetal},
		{name: "container-vps", detected: formFactorContainerVPS, want: formFactorContainerVPS},
		{name: "trimmed-whitespace", detected: "  kvm-vm \n", want: formFactorKVMVM},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a := New(newFake(), "test", quiet)
			var calls atomic.Int64
			a.detectFormFactor = func() string {
				calls.Add(1)
				return tc.detected
			}

			const iterations = 100
			for i := range iterations {
				info := a.NodeInfo()
				if got := info.GetFormFactor(); got != tc.want {
					t.Fatalf("call %d: FormFactor=%q, want %q", i, got, tc.want)
				}
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("detectFormFactor invocations = %d after %d NodeInfo calls, want 1", got, iterations)
			}
		})
	}
}

func TestNodeInfoFormFactorCacheIsolatedPerAgent(t *testing.T) {
	t.Parallel()

	a1 := New(newFake(), "test", quiet)
	a2 := New(newFake(), "test", quiet)
	var calls1, calls2 atomic.Int64
	a1.detectFormFactor = func() string {
		calls1.Add(1)
		return formFactorKVMVM
	}
	a2.detectFormFactor = func() string {
		calls2.Add(1)
		return formFactorBareMetal
	}

	if got := a1.NodeInfo().GetFormFactor(); got != formFactorKVMVM {
		t.Fatalf("agent1 FormFactor=%q, want %q", got, formFactorKVMVM)
	}
	if got := a2.NodeInfo().GetFormFactor(); got != formFactorBareMetal {
		t.Fatalf("agent2 FormFactor=%q, want %q", got, formFactorBareMetal)
	}
	if got := a1.NodeInfo().GetFormFactor(); got != formFactorKVMVM {
		t.Fatalf("agent1 cached FormFactor=%q, want %q", got, formFactorKVMVM)
	}
	if calls1.Load() != 1 || calls2.Load() != 1 {
		t.Fatalf("detector calls = (%d, %d), want (1, 1)", calls1.Load(), calls2.Load())
	}
}

func TestNodeInfoDoesNotCacheUnknownOrEmptyFormFactor(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		sequence  []string
		wantSeq   []string
		wantCalls int64
	}{
		{
			name:      "unknown-retries-until-known-then-caches",
			sequence:  []string{formFactorUnknown, formFactorUnknown, formFactorUnknown, formFactorKVMVM, formFactorBareMetal},
			wantSeq:   []string{formFactorUnknown, formFactorUnknown, formFactorUnknown, formFactorKVMVM, formFactorKVMVM, formFactorKVMVM, formFactorKVMVM},
			wantCalls: 4,
		},
		{
			name:      "empty-retries-until-known-then-caches",
			sequence:  []string{"", "", formFactorBareMetal, formFactorKVMVM},
			wantSeq:   []string{"", "", formFactorBareMetal, formFactorBareMetal, formFactorBareMetal},
			wantCalls: 3,
		},
		{
			name:      "whitespace-and-case-variants-not-cached",
			sequence:  []string{"   \t\n", "UNKNOWN", " Unknown ", formFactorContainerVPS, formFactorKVMVM},
			wantSeq:   []string{"", "UNKNOWN", "Unknown", formFactorContainerVPS, formFactorContainerVPS, formFactorContainerVPS},
			wantCalls: 4,
		},
		{
			name:      "persistent-unknown-never-cached",
			sequence:  []string{formFactorUnknown, formFactorUnknown, formFactorUnknown, formFactorUnknown, formFactorUnknown},
			wantSeq:   []string{formFactorUnknown, formFactorUnknown, formFactorUnknown, formFactorUnknown, formFactorUnknown},
			wantCalls: 5,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a := New(newFake(), "test", quiet)
			var calls atomic.Int64
			a.detectFormFactor = func() string {
				idx := int(calls.Add(1) - 1)
				if idx < len(tc.sequence) {
					return tc.sequence[idx]
				}
				return tc.sequence[len(tc.sequence)-1]
			}

			for i, want := range tc.wantSeq {
				if got := a.NodeInfo().GetFormFactor(); got != want {
					t.Fatalf("call %d: FormFactor=%q, want %q", i, got, want)
				}
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Fatalf("detectFormFactor invocations = %d, want %d", got, tc.wantCalls)
			}
		})
	}
}

func TestNodeInfoFormFactorCacheConcurrent(t *testing.T) {
	t.Parallel()

	t.Run("first-detection-singleflight", func(t *testing.T) {
		t.Parallel()

		a := New(newFake(), "test", quiet)
		var calls atomic.Int64
		a.detectFormFactor = func() string {
			calls.Add(1)
			time.Sleep(5 * time.Millisecond)
			return formFactorKVMVM
		}

		const workers = 32
		start := make(chan struct{})
		results := make([]string, workers)
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := range workers {
			go func(idx int) {
				defer wg.Done()
				<-start
				results[idx] = a.NodeInfo().GetFormFactor()
			}(i)
		}
		close(start)
		wg.Wait()

		for i, got := range results {
			if got != formFactorKVMVM {
				t.Fatalf("worker %d: FormFactor=%q, want %q", i, got, formFactorKVMVM)
			}
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("concurrent initial detectFormFactor invocations = %d, want 1", got)
		}
	})

	t.Run("transient-failures-then-known-under-concurrency", func(t *testing.T) {
		t.Parallel()

		a := New(newFake(), "test", quiet)
		var calls atomic.Int64
		a.detectFormFactor = func() string {
			n := calls.Add(1)
			switch n {
			case 1, 2:
				return formFactorUnknown
			case 3:
				return ""
			default:
				return formFactorBareMetal
			}
		}

		const workers = 24
		const perWorker = 10
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(workers)
		errCh := make(chan string, workers*perWorker)
		for range workers {
			go func() {
				defer wg.Done()
				<-start
				for range perWorker {
					got := a.NodeInfo().GetFormFactor()
					if got != formFactorUnknown && got != "" && got != formFactorBareMetal {
						errCh <- got
					}
				}
			}()
		}
		close(start)
		wg.Wait()
		close(errCh)

		for bad := range errCh {
			t.Fatalf("unexpected FormFactor=%q", bad)
		}
		if got := calls.Load(); got != 4 {
			t.Fatalf("detectFormFactor invocations = %d, want 4", got)
		}
		if got := a.NodeInfo().GetFormFactor(); got != formFactorBareMetal {
			t.Fatalf("post-recovery FormFactor=%q, want %q", got, formFactorBareMetal)
		}
		if got := calls.Load(); got != 4 {
			t.Fatalf("detectFormFactor invocations after cache populated = %d, want 4", got)
		}
	})
}

func TestNodeInfoKeepsLiveKVMAndDynamicMetrics(t *testing.T) {
	t.Parallel()

	dirA := t.TempDir()
	dirB := t.TempDir()
	kvmFile := filepath.Join(t.TempDir(), "kvm")

	prov := newDynamicNodeInfoProvider(
		docker.Capacity{
			CPUMillis:       4000,
			MemoryBytes:     8 << 30,
			SandboxRuntimes: []string{"runc"},
			CgroupVersion:   "2",
			Kernel:          "6.8",
			DockerRootDir:   dirA,
		},
		500,
		512<<20,
	)

	a := New(prov, "1.2.3", quiet)
	a.kvmDevicePath = kvmFile
	var ffCalls atomic.Int64
	a.detectFormFactor = func() string {
		ffCalls.Add(1)
		return formFactorKVMVM
	}

	info1 := a.NodeInfo()
	if info1.GetFormFactor() != formFactorKVMVM {
		t.Fatalf("call 1 FormFactor=%q, want %q", info1.GetFormFactor(), formFactorKVMVM)
	}
	if info1.GetKvm() {
		t.Fatal("call 1 Kvm=true before kvm device exists, want false")
	}
	if info1.GetCapacity().GetCpuMillis() != 4000 || info1.GetCapacity().GetMemoryBytes() != 8<<30 || info1.GetCapacity().GetDiskBytes() <= 0 {
		t.Fatalf("call 1 Capacity=%+v, want cpu=4000 mem=%d disk>0", info1.GetCapacity(), int64(8<<30))
	}
	if info1.GetExternal().GetCpuMillis() != 500 || info1.GetExternal().GetMemoryBytes() != 512<<20 {
		t.Fatalf("call 1 External=%+v, want cpu=500 mem=%d", info1.GetExternal(), int64(512<<20))
	}
	if info1.GetKernel() != "6.8" || !slices.Equal(info1.GetSandboxRuntimes(), []string{"runc"}) {
		t.Fatalf("call 1 kernel=%q runtimes=%v", info1.GetKernel(), info1.GetSandboxRuntimes())
	}

	if err := os.WriteFile(kvmFile, nil, 0o600); err != nil {
		t.Fatalf("create fake kvm device: %v", err)
	}
	prov.setMetrics(
		docker.Capacity{
			CPUMillis:       8000,
			MemoryBytes:     16 << 30,
			SandboxRuntimes: []string{"runc", "kata"},
			CgroupVersion:   "2",
			Kernel:          "6.12",
			DockerRootDir:   dirB,
		},
		1200,
		1<<30,
	)

	info2 := a.NodeInfo()
	if info2.GetFormFactor() != formFactorKVMVM {
		t.Fatalf("call 2 FormFactor=%q, want %q", info2.GetFormFactor(), formFactorKVMVM)
	}
	if !info2.GetKvm() {
		t.Fatal("call 2 Kvm=false after kvm device created, want true")
	}
	if info2.GetCapacity().GetCpuMillis() != 8000 || info2.GetCapacity().GetMemoryBytes() != 16<<30 || info2.GetCapacity().GetDiskBytes() <= 0 {
		t.Fatalf("call 2 Capacity=%+v, want cpu=8000 mem=%d disk>0", info2.GetCapacity(), int64(16<<30))
	}
	if info2.GetExternal().GetCpuMillis() != 1200 || info2.GetExternal().GetMemoryBytes() != 1<<30 {
		t.Fatalf("call 2 External=%+v, want cpu=1200 mem=%d", info2.GetExternal(), int64(1<<30))
	}
	if info2.GetKernel() != "6.12" || !slices.Equal(info2.GetSandboxRuntimes(), []string{"runc", "kata"}) {
		t.Fatalf("call 2 kernel=%q runtimes=%v", info2.GetKernel(), info2.GetSandboxRuntimes())
	}

	if err := os.Remove(kvmFile); err != nil {
		t.Fatalf("remove fake kvm device: %v", err)
	}
	prov.setMetrics(
		docker.Capacity{
			CPUMillis:       12000,
			MemoryBytes:     32 << 30,
			SandboxRuntimes: []string{"runc", "runsc"},
			CgroupVersion:   "2",
			Kernel:          "6.12",
			DockerRootDir:   dirA,
		},
		2500,
		2<<30,
	)

	info3 := a.NodeInfo()
	if info3.GetFormFactor() != formFactorKVMVM {
		t.Fatalf("call 3 FormFactor=%q, want %q", info3.GetFormFactor(), formFactorKVMVM)
	}
	if info3.GetKvm() {
		t.Fatal("call 3 Kvm=true after kvm device removed, want false")
	}
	if info3.GetCapacity().GetCpuMillis() != 12000 || info3.GetCapacity().GetMemoryBytes() != 32<<30 {
		t.Fatalf("call 3 Capacity=%+v, want cpu=12000 mem=%d", info3.GetCapacity(), int64(32<<30))
	}
	if info3.GetExternal().GetCpuMillis() != 2500 || info3.GetExternal().GetMemoryBytes() != 2<<30 {
		t.Fatalf("call 3 External=%+v, want cpu=2500 mem=%d", info3.GetExternal(), int64(2<<30))
	}

	if got := ffCalls.Load(); got != 1 {
		t.Fatalf("detectFormFactor invocations = %d after 3 NodeInfo calls, want 1", got)
	}
	if got := prov.infoCalls.Load(); got != 3 {
		t.Fatalf("prov.Info invocations = %d, want 3", got)
	}
	if got := prov.externalCalls.Load(); got != 3 {
		t.Fatalf("prov.ExternalUsage invocations = %d, want 3", got)
	}
}

func benchSubprocessFormFactorDetector(calls *atomic.Int64) func() string {
	return func() string {
		calls.Add(1)
		out, err := exec.Command("echo", "kvm").Output()
		v := strings.TrimSpace(string(out))
		switch {
		case v == "none":
			return formFactorBareMetal
		case v != "":
			return formFactorKVMVM
		case err != nil:
			return formFactorUnknown
		}
		return formFactorUnknown
	}
}

func BenchmarkNodeInfoFormFactorCache(b *testing.B) {
	b.Run("Uncached_FormFactor_Subprocess", func(b *testing.B) {
		a := New(newFake(), "bench", quiet)
		var calls atomic.Int64
		a.detectFormFactor = benchSubprocessFormFactorDetector(&calls)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			a.cachedFormFactor.Store(nil)
			if got := a.formFactor(); got != formFactorKVMVM {
				b.Fatalf("FormFactor=%q, want %q", got, formFactorKVMVM)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(calls.Load())/float64(b.N), "detects/op")
	})

	b.Run("Cached_FormFactor_Hit", func(b *testing.B) {
		a := New(newFake(), "bench", quiet)
		var calls atomic.Int64
		a.detectFormFactor = benchSubprocessFormFactorDetector(&calls)
		if got := a.formFactor(); got != formFactorKVMVM {
			b.Fatalf("warmup FormFactor=%q, want %q", got, formFactorKVMVM)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if got := a.formFactor(); got != formFactorKVMVM {
				b.Fatalf("FormFactor=%q, want %q", got, formFactorKVMVM)
			}
		}
		b.StopTimer()
		if got := calls.Load(); got != 1 {
			b.Fatalf("cached benchmark detectFormFactor invocations = %d, want 1", got)
		}
		b.ReportMetric(float64(calls.Load()-1)/float64(b.N), "detects/op")
	})

	b.Run("Uncached_NodeInfo_Subprocess", func(b *testing.B) {
		a := New(newFake(), "bench", quiet)
		var calls atomic.Int64
		a.detectFormFactor = benchSubprocessFormFactorDetector(&calls)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			a.cachedFormFactor.Store(nil)
			if got := a.NodeInfo().GetFormFactor(); got != formFactorKVMVM {
				b.Fatalf("FormFactor=%q, want %q", got, formFactorKVMVM)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(calls.Load())/float64(b.N), "detects/op")
	})

	b.Run("Cached_NodeInfo_Subprocess", func(b *testing.B) {
		a := New(newFake(), "bench", quiet)
		var calls atomic.Int64
		a.detectFormFactor = benchSubprocessFormFactorDetector(&calls)
		if got := a.NodeInfo().GetFormFactor(); got != formFactorKVMVM {
			b.Fatalf("warmup FormFactor=%q, want %q", got, formFactorKVMVM)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if got := a.NodeInfo().GetFormFactor(); got != formFactorKVMVM {
				b.Fatalf("FormFactor=%q, want %q", got, formFactorKVMVM)
			}
		}
		b.StopTimer()
		if got := calls.Load(); got != 1 {
			b.Fatalf("cached benchmark detectFormFactor invocations = %d, want 1", got)
		}
		b.ReportMetric(float64(calls.Load()-1)/float64(b.N), "detects/op")
	})
}
