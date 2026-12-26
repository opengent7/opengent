package memlimit

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

func TestApplyBoundaryMatrix(t *testing.T) {
	t.Parallel()

	const (
		mib32        int64 = 32 << 20
		mib128       int64 = 128 << 20
		mib256       int64 = 256 << 20
		mib512       int64 = 512 << 20
		mib32Target  int64 = 28521267
		mib128Target int64 = 114085068
		mib256Target int64 = 228170137
		mib512Target int64 = 456340275
	)

	deepPath := "/" + strings.Repeat("a/", maxAncestorDepth+1) + "leaf"

	cases := []struct {
		name            string
		initialLimit    int64
		ratio           float64
		procCgroup      string
		missingProc     bool
		files           map[string]string
		wantApplied     bool
		wantCgroupBytes int64
		wantLimitBytes  int64
		wantSource      string
		wantReason      string
	}{
		{
			name:           "already configured via explicit limit",
			initialLimit:   100 << 20,
			ratio:          DefaultRatio,
			procCgroup:     "0::/\n",
			files:          map[string]string{"memory.max": "268435456\n"},
			wantApplied:    false,
			wantLimitBytes: 100 << 20,
			wantReason:     "already_configured",
		},
		{
			name:           "already configured zero limit",
			initialLimit:   0,
			ratio:          DefaultRatio,
			procCgroup:     "0::/\n",
			files:          map[string]string{"memory.max": "268435456\n"},
			wantApplied:    false,
			wantLimitBytes: 0,
			wantReason:     "already_configured",
		},
		{
			name:            "cgroup v2 flat 256MiB",
			initialLimit:    math.MaxInt64,
			ratio:           DefaultRatio,
			procCgroup:      "0::/\n",
			files:           map[string]string{"memory.max": "268435456\n"},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:         "cgroup v2 nested parent tighter than child",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/kubepods.slice/kubepods-burstable.slice/pod1/ctr1\n",
			files: map[string]string{
				"kubepods.slice/memory.max":                                    "max\n",
				"kubepods.slice/kubepods-burstable.slice/memory.max":           "1073741824\n",
				"kubepods.slice/kubepods-burstable.slice/pod1/memory.max":      "268435456\n",
				"kubepods.slice/kubepods-burstable.slice/pod1/ctr1/memory.max": "536870912\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:         "cgroup v2 nested child max inherits parent",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/kubepods/pod1/ctr1\n",
			files: map[string]string{
				"kubepods/pod1/memory.max":      "268435456\n",
				"kubepods/pod1/ctr1/memory.max": "max\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:         "cgroup v2 nested child tighter than parent",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/kubepods/pod1/ctr1\n",
			files: map[string]string{
				"kubepods/pod1/memory.max":      "536870912\n",
				"kubepods/pod1/ctr1/memory.max": "134217728\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib128,
			wantLimitBytes:  mib128Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:            "cgroup v2 host path with bind-mounted root",
			initialLimit:    math.MaxInt64,
			ratio:           DefaultRatio,
			procCgroup:      "0::/kubepods/burstable/pod1/ctr1\n",
			files:           map[string]string{"memory.max": "268435456\n"},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:            "cgroup v2 path containing colon",
			initialLimit:    math.MaxInt64,
			ratio:           DefaultRatio,
			procCgroup:      "0::/system.slice/unit:1.scope\n",
			files:           map[string]string{"system.slice/unit:1.scope/memory.max": "268435456\n"},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:         "cgroup v2 unlimited max",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/\n",
			files:        map[string]string{"memory.max": "max\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:            "cgroup v1 finite limit_in_bytes",
			initialLimit:    math.MaxInt64,
			ratio:           DefaultRatio,
			procCgroup:      "8:memory:/kubepods/pod1/ctr1\n",
			files:           map[string]string{"memory/kubepods/pod1/ctr1/memory.limit_in_bytes": "268435456\n"},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv1",
			wantReason:      "applied",
		},
		{
			name:            "cgroup v1 multi-controller line",
			initialLimit:    math.MaxInt64,
			ratio:           DefaultRatio,
			procCgroup:      "4:cpu,memory,cpuacct:/mygroup\n",
			files:           map[string]string{"memory/mygroup/memory.limit_in_bytes": "536870912\n"},
			wantApplied:     true,
			wantCgroupBytes: mib512,
			wantLimitBytes:  mib512Target,
			wantSource:      "cgroupv1",
			wantReason:      "applied",
		},
		{
			name:         "cgroup v1 controller prefix does not false match",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "4:memory_extra:/mygroup\n",
			files:        map[string]string{"memory/mygroup/memory.limit_in_bytes": "268435456\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "cgroup v1 unlimited x86_64 sentinel",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "8:memory:/\n",
			files:        map[string]string{"memory/memory.limit_in_bytes": "9223372036854771712\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "cgroup v1 unlimited arm64 64k sentinel",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "8:memory:/\n",
			files:        map[string]string{"memory/memory.limit_in_bytes": "9223372036854710272\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "cgroup v1 hierarchical_memory_limit from memory.stat",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "8:memory:/\n",
			files: map[string]string{
				"memory/memory.limit_in_bytes": "9223372036854771712\n",
				"memory/memory.stat":           "cache 12345\nhierarchical_memory_limit 268435456\nrss 67890\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv1",
			wantReason:      "applied",
		},
		{
			name:         "cgroup v1 nested parent tighter than child",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "8:memory:/kubepods/pod1/ctr1\n",
			files: map[string]string{
				"memory/kubepods/pod1/memory.limit_in_bytes":      "268435456\n",
				"memory/kubepods/pod1/ctr1/memory.limit_in_bytes": "536870912\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv1",
			wantReason:      "applied",
		},
		{
			name:         "hybrid v1 and v2 falls back to v1 when v2 has no memory.max",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/user.slice\n8:memory:/kubepods/pod1\n",
			files: map[string]string{
				"memory/kubepods/pod1/memory.limit_in_bytes": "268435456\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv1",
			wantReason:      "applied",
		},
		{
			name:            "exact minimum 32MiB accepted",
			initialLimit:    math.MaxInt64,
			ratio:           DefaultRatio,
			procCgroup:      "0::/\n",
			files:           map[string]string{"memory.max": "33554432\n"},
			wantApplied:     true,
			wantCgroupBytes: mib32,
			wantLimitBytes:  mib32Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:            "below 32MiB minimum ignored",
			initialLimit:    math.MaxInt64,
			ratio:           DefaultRatio,
			procCgroup:      "0::/\n",
			files:           map[string]string{"memory.max": "33554431\n"},
			wantApplied:     false,
			wantCgroupBytes: mib32 - 1,
			wantSource:      "cgroupv2",
			wantReason:      "limit_too_small",
		},
		{
			name:         "tiny child does not fall back to larger parent",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/pod/ctr\n",
			files: map[string]string{
				"pod/memory.max":     "268435456\n",
				"pod/ctr/memory.max": "16777216\n",
			},
			wantApplied:     false,
			wantCgroupBytes: 16 << 20,
			wantSource:      "cgroupv2",
			wantReason:      "limit_too_small",
		},
		{
			name:         "negative value ignored",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/\n",
			files:        map[string]string{"memory.max": "-1\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "zero value ignored",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/\n",
			files:        map[string]string{"memory.max": "0\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "malformed numeric value ignored",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/\n",
			files:        map[string]string{"memory.max": "not-a-number\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "int64 overflow value ignored",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/\n",
			files:        map[string]string{"memory.max": "99999999999999999999999999999\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "path traversal dot-dot rejected without falling back to root",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/../../etc\n",
			files:        map[string]string{"memory.max": "268435456\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "path traversal embedded dot-dot rejected",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/kubepods/../other\n",
			files:        map[string]string{"memory.max": "268435456\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "path with dot segment rejected",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/./kubepods\n",
			files:        map[string]string{"memory.max": "268435456\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "relative cgroup path rejected",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::relative/path\n",
			files:        map[string]string{"memory.max": "268435456\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "backslash in cgroup path rejected",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/foo\\bar\n",
			files:        map[string]string{"memory.max": "268435456\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "nul byte in cgroup path rejected",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::/foo\x00bar\n",
			files:        map[string]string{"memory.max": "268435456\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "excessive ancestor depth rejected",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "0::" + deepPath + "\n",
			files:        map[string]string{"memory.max": "268435456\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "malformed proc cgroup lines ignored",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			procCgroup:   "garbage-without-colons\n\nstill:broken\n",
			files:        map[string]string{"memory.max": "268435456\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "missing proc cgroup file is no-op",
			initialLimit: math.MaxInt64,
			ratio:        DefaultRatio,
			missingProc:  true,
			files:        map[string]string{"memory.max": "268435456\n"},
			wantApplied:  false,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:            "ratio clamped to minimum target floor",
			initialLimit:    math.MaxInt64,
			ratio:           0.10,
			procCgroup:      "0::/\n",
			files:           map[string]string{"memory.max": "33554432\n"},
			wantApplied:     true,
			wantCgroupBytes: mib32,
			wantLimitBytes:  minTargetBytes,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:            "ratio clamped to preserve 4MiB headroom",
			initialLimit:    math.MaxInt64,
			ratio:           0.99,
			procCgroup:      "0::/\n",
			files:           map[string]string{"memory.max": "33554432\n"},
			wantApplied:     true,
			wantCgroupBytes: mib32,
			wantLimitBytes:  mib32 - minHeadroomBytes,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:            "invalid ratio falls back to default",
			initialLimit:    math.MaxInt64,
			ratio:           1.5,
			procCgroup:      "0::/\n",
			files:           map[string]string{"memory.max": "268435456\n"},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			cgRoot := filepath.Join(root, "cgroup")
			if err := os.MkdirAll(cgRoot, 0o750); err != nil {
				t.Fatalf("mkdir cgroup root: %v", err)
			}
			for rel, content := range tc.files {
				full := filepath.Join(cgRoot, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
					t.Fatalf("mkdir %s: %v", rel, err)
				}
				if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
					t.Fatalf("write %s: %v", rel, err)
				}
			}

			procPath := filepath.Join(root, "proc-self-cgroup")
			if !tc.missingProc {
				if err := os.WriteFile(procPath, []byte(tc.procCgroup), 0o600); err != nil {
					t.Fatalf("write proc cgroup: %v", err)
				}
			}

			currentLimit := tc.initialLimit
			setCalls := 0
			fakeSet := func(limit int64) int64 {
				prev := currentLimit
				if limit >= 0 {
					currentLimit = limit
					setCalls++
				}
				return prev
			}

			var logBuf bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

			got := applyWithLogger(options{
				ratio:       tc.ratio,
				procCgroup:  procPath,
				cgroupRoot:  cgRoot,
				ignoreOS:    true,
				setMemLimit: fakeSet,
			}, logger)

			if got.Applied != tc.wantApplied {
				t.Errorf("Applied = %v, want %v (result=%+v)", got.Applied, tc.wantApplied, got)
			}
			if got.CgroupBytes != tc.wantCgroupBytes {
				t.Errorf("CgroupBytes = %d, want %d", got.CgroupBytes, tc.wantCgroupBytes)
			}
			if got.LimitBytes != tc.wantLimitBytes {
				t.Errorf("LimitBytes = %d, want %d", got.LimitBytes, tc.wantLimitBytes)
			}
			if got.Source != tc.wantSource {
				t.Errorf("Source = %q, want %q", got.Source, tc.wantSource)
			}
			if got.Reason != tc.wantReason {
				t.Errorf("Reason = %q, want %q", got.Reason, tc.wantReason)
			}
			if tc.wantApplied && setCalls != 1 {
				t.Errorf("setMemLimit called %d times, want 1", setCalls)
			}
			if !tc.wantApplied && setCalls != 0 {
				t.Errorf("setMemLimit called %d times, want 0", setCalls)
			}
			if tc.wantApplied && currentLimit != tc.wantLimitBytes {
				t.Errorf("final limit = %d, want %d", currentLimit, tc.wantLimitBytes)
			}
			if !tc.wantApplied && currentLimit != tc.initialLimit {
				t.Errorf("initial limit mutated from %d to %d", tc.initialLimit, currentLimit)
			}
		})
	}
}

func TestApplySymlinkEscapeBlocked(t *testing.T) {
	t.Parallel()

	outer := t.TempDir()
	outsideFile := filepath.Join(outer, "outside.max")
	if err := os.WriteFile(outsideFile, []byte("268435456\n"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	cgRoot := filepath.Join(outer, "cgroup")
	if err := os.MkdirAll(cgRoot, 0o750); err != nil {
		t.Fatalf("mkdir cgroup root: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(cgRoot, "memory.max")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	procPath := filepath.Join(outer, "proc-self-cgroup")
	if err := os.WriteFile(procPath, []byte("0::/\n"), 0o600); err != nil {
		t.Fatalf("write proc cgroup: %v", err)
	}

	cur := int64(math.MaxInt64)
	res := apply(options{
		ratio:      DefaultRatio,
		procCgroup: procPath,
		cgroupRoot: cgRoot,
		ignoreOS:   true,
		setMemLimit: func(limit int64) int64 {
			prev := cur
			if limit >= 0 {
				cur = limit
			}
			return prev
		},
	})
	if res.Applied || res.Reason != "no_cgroup_limit" {
		t.Fatalf("expected symlink escape to be blocked, got %+v", res)
	}
}

func TestApplyRespectsGOMEMLIMITEnv(t *testing.T) {
	t.Parallel()

	const wantLimit int64 = 100 << 20

	cmd := exec.Command(os.Args[0], "-test.run=^TestApplyRespectsGOMEMLIMITEnvHelper$")
	cmd.Env = append(filteredEnv("GOMEMLIMIT", "OPENGENT_MEMLIMIT_HELPER"),
		"GOMEMLIMIT=100MiB",
		"OPENGENT_MEMLIMIT_HELPER=1",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("subprocess failed: %v\noutput:\n%s", err, out)
	}

	var payload struct {
		Before int64  `json:"before"`
		After  int64  `json:"after"`
		Result Result `json:"result"`
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 0 {
		t.Fatalf("empty subprocess output")
	}
	if err := json.Unmarshal([]byte(lines[0]), &payload); err != nil {
		t.Fatalf("decode subprocess output %q: %v", string(out), err)
	}
	if payload.Before != wantLimit {
		t.Errorf("debug.SetMemoryLimit(-1) before Apply = %d, want %d", payload.Before, wantLimit)
	}
	if payload.After != wantLimit {
		t.Errorf("debug.SetMemoryLimit(-1) after Apply = %d, want %d", payload.After, wantLimit)
	}
	if payload.Result.Applied {
		t.Errorf("Result.Applied = true, want false")
	}
	if payload.Result.Reason != "already_configured" {
		t.Errorf("Result.Reason = %q, want already_configured", payload.Result.Reason)
	}
	if payload.Result.LimitBytes != wantLimit {
		t.Errorf("Result.LimitBytes = %d, want %d", payload.Result.LimitBytes, wantLimit)
	}
}

func TestApplyRespectsGOMEMLIMITEnvHelper(t *testing.T) {
	if os.Getenv("OPENGENT_MEMLIMIT_HELPER") != "1" {
		t.Skip("subprocess helper")
	}
	before := debug.SetMemoryLimit(-1)
	res := Apply(nil)
	after := debug.SetMemoryLimit(-1)
	b, err := json.Marshal(struct {
		Before int64  `json:"before"`
		After  int64  `json:"after"`
		Result Result `json:"result"`
	}{
		Before: before,
		After:  after,
		Result: res,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	_, _ = os.Stdout.Write(append(b, '\n'))
}

type heapMetrics struct {
	LimitBytes    int64  `json:"limit_bytes"`
	PeakHeapAlloc uint64 `json:"peak_heap_alloc"`
	PeakHeapInuse uint64 `json:"peak_heap_inuse"`
	PeakHeapSys   uint64 `json:"peak_heap_sys"`
	NumGC         uint32 `json:"num_gc"`
}

func TestMemoryLimitBoundsPeakHeap(t *testing.T) {
	t.Parallel()

	const simulatedCgroup int64 = 64 << 20
	targetLimit := computeTarget(simulatedCgroup, DefaultRatio)

	root := t.TempDir()
	cgRoot := filepath.Join(root, "cgroup")
	if err := os.MkdirAll(cgRoot, 0o750); err != nil {
		t.Fatalf("mkdir cgroup root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cgRoot, "memory.max"), []byte("67108864\n"), 0o600); err != nil {
		t.Fatalf("write memory.max: %v", err)
	}
	procPath := filepath.Join(root, "proc-self-cgroup")
	if err := os.WriteFile(procPath, []byte("0::/\n"), 0o600); err != nil {
		t.Fatalf("write proc cgroup: %v", err)
	}

	before := runBurstSubprocess(t, "", "")
	after := runBurstSubprocess(t, procPath, cgRoot)

	t.Logf("simulated cgroup=64MiB target=%dB (%.1f MiB)", targetLimit, float64(targetLimit)/(1<<20))
	t.Logf("BEFORE (GOMEMLIMIT unset, GOGC=100): peak_heap_alloc=%.2f MiB peak_heap_inuse=%.2f MiB peak_heap_sys=%.2f MiB num_gc=%d",
		float64(before.PeakHeapAlloc)/(1<<20),
		float64(before.PeakHeapInuse)/(1<<20),
		float64(before.PeakHeapSys)/(1<<20),
		before.NumGC,
	)
	t.Logf("AFTER  (memlimit applied=%dB, GOGC=100): peak_heap_alloc=%.2f MiB peak_heap_inuse=%.2f MiB peak_heap_sys=%.2f MiB num_gc=%d",
		after.LimitBytes,
		float64(after.PeakHeapAlloc)/(1<<20),
		float64(after.PeakHeapInuse)/(1<<20),
		float64(after.PeakHeapSys)/(1<<20),
		after.NumGC,
	)

	if after.LimitBytes != targetLimit {
		t.Errorf("after.LimitBytes = %d, want %d", after.LimitBytes, targetLimit)
	}
	if after.PeakHeapAlloc >= before.PeakHeapAlloc {
		t.Errorf("expected bounded peak HeapAlloc with memlimit: after=%d >= before=%d", after.PeakHeapAlloc, before.PeakHeapAlloc)
	}
	if after.PeakHeapInuse >= before.PeakHeapInuse {
		t.Errorf("expected bounded peak HeapInuse with memlimit: after=%d >= before=%d", after.PeakHeapInuse, before.PeakHeapInuse)
	}
}

func TestMemoryLimitBurstHelper(t *testing.T) {
	if os.Getenv("OPENGENT_MEMLIMIT_BURST") != "1" {
		t.Skip("subprocess helper")
	}

	if procPath, cgRoot := os.Getenv("OPENGENT_MEMLIMIT_PROC_CGROUP"), os.Getenv("OPENGENT_MEMLIMIT_CGROUP_ROOT"); procPath != "" && cgRoot != "" {
		res := apply(options{
			ratio:       DefaultRatio,
			procCgroup:  procPath,
			cgroupRoot:  cgRoot,
			ignoreOS:    true,
			setMemLimit: debug.SetMemoryLimit,
		})
		if !res.Applied {
			t.Fatalf("expected memlimit to apply in burst helper, got %+v", res)
		}
	}

	const (
		liveHoldBytes = 36 << 20
		chunkBytes    = 1 << 20
		burstChunks   = 160
	)

	live := make([][]byte, liveHoldBytes/chunkBytes)
	for i := range live {
		buf := make([]byte, chunkBytes)
		buf[0] = byte(i)
		buf[len(buf)-1] = byte(i)
		live[i] = buf
	}
	runtime.GC()

	var (
		ms            runtime.MemStats
		peakHeapAlloc uint64
		peakHeapInuse uint64
		peakHeapSys   uint64
		sink          byte
	)
	for i := range burstChunks {
		tmp := make([]byte, chunkBytes)
		tmp[0] = byte(i)
		tmp[len(tmp)-1] = byte(i)
		sink ^= tmp[0] ^ tmp[len(tmp)-1]
		runtime.ReadMemStats(&ms)
		if ms.HeapAlloc > peakHeapAlloc {
			peakHeapAlloc = ms.HeapAlloc
		}
		if ms.HeapInuse > peakHeapInuse {
			peakHeapInuse = ms.HeapInuse
		}
		if ms.HeapSys > peakHeapSys {
			peakHeapSys = ms.HeapSys
		}
	}
	runtime.KeepAlive(live)
	runtime.KeepAlive(sink)

	runtime.ReadMemStats(&ms)
	b, err := json.Marshal(heapMetrics{
		LimitBytes:    debug.SetMemoryLimit(-1),
		PeakHeapAlloc: peakHeapAlloc,
		PeakHeapInuse: peakHeapInuse,
		PeakHeapSys:   peakHeapSys,
		NumGC:         ms.NumGC,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	_, _ = os.Stdout.Write(append(b, '\n'))
}

func runBurstSubprocess(t *testing.T, procPath, cgRoot string) heapMetrics {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMemoryLimitBurstHelper$")
	env := filteredEnv("GOMEMLIMIT", "GOGC", "OPENGENT_MEMLIMIT_BURST", "OPENGENT_MEMLIMIT_PROC_CGROUP", "OPENGENT_MEMLIMIT_CGROUP_ROOT")
	env = append(env, "GOGC=100", "OPENGENT_MEMLIMIT_BURST=1")
	if procPath != "" && cgRoot != "" {
		env = append(env,
			"OPENGENT_MEMLIMIT_PROC_CGROUP="+procPath,
			"OPENGENT_MEMLIMIT_CGROUP_ROOT="+cgRoot,
		)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("burst subprocess failed: %v\noutput:\n%s", err, out)
	}
	var m heapMetrics
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 0 {
		t.Fatalf("empty burst subprocess output")
	}
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatalf("decode burst metrics %q: %v", string(out), err)
	}
	return m
}

func filteredEnv(drop ...string) []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, kv := range env {
		skip := false
		for _, key := range drop {
			if strings.HasPrefix(kv, key+"=") {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	return out
}

func BenchmarkBurstyAllocWithAndWithoutMemLimit(b *testing.B) {
	const (
		liveHoldBytes = 36 << 20
		chunkBytes    = 1 << 20
		burstChunks   = 48
		limitBytes    = 57042534
	)

	cases := []struct {
		name  string
		limit int64
	}{
		{name: "unset_gogc100", limit: math.MaxInt64},
		{name: "cgroup64MiB_85pct", limit: limitBytes},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			prev := debug.SetMemoryLimit(tc.limit)
			defer debug.SetMemoryLimit(prev)

			live := make([][]byte, liveHoldBytes/chunkBytes)
			for i := range live {
				buf := make([]byte, chunkBytes)
				buf[0] = byte(i)
				live[i] = buf
			}
			runtime.GC()

			var (
				ms            runtime.MemStats
				peakHeapAlloc uint64
				peakHeapInuse uint64
				sink          byte
			)
			b.ResetTimer()
			for range b.N {
				for j := range burstChunks {
					tmp := make([]byte, chunkBytes)
					tmp[0] = byte(j)
					sink ^= tmp[0]
					runtime.ReadMemStats(&ms)
					if ms.HeapAlloc > peakHeapAlloc {
						peakHeapAlloc = ms.HeapAlloc
					}
					if ms.HeapInuse > peakHeapInuse {
						peakHeapInuse = ms.HeapInuse
					}
				}
			}
			b.StopTimer()
			runtime.KeepAlive(live)
			runtime.KeepAlive(sink)
			b.ReportMetric(float64(peakHeapAlloc)/(1<<20), "peak_heap_alloc_MiB")
			b.ReportMetric(float64(peakHeapInuse)/(1<<20), "peak_heap_inuse_MiB")
		})
	}
}
