package memlimit

import (
	"bytes"
	"encoding/json"
	"fmt"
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
		explicitEnv     bool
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
			name:           "already configured via explicit env off",
			initialLimit:   math.MaxInt64,
			explicitEnv:    true,
			ratio:          DefaultRatio,
			procCgroup:     "0::/\n",
			files:          map[string]string{"memory.max": "268435456\n"},
			wantApplied:    false,
			wantLimitBytes: math.MaxInt64,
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
			name:            "cgroup v2 flat 256MiB fallback without mountinfo",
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
			name:            "cgroup v2 host path with bind-mounted root fallback",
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
				explicitEnv: tc.explicitEnv,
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

func TestApplyMountInfoMatrix(t *testing.T) {
	t.Parallel()

	const (
		mib128       int64 = 128 << 20
		mib256       int64 = 256 << 20
		mib128Target int64 = 114085068
		mib256Target int64 = 228170137
	)

	cases := []struct {
		name            string
		procCgroup      string
		mountInfo       func(baseDir string) string
		missingMount    bool
		files           map[string]string
		wantApplied     bool
		wantCgroupBytes int64
		wantLimitBytes  int64
		wantSource      string
		wantReason      string
	}{
		{
			name:       "v2 intermediate ancestor mount resolves tighter child limit",
			procCgroup: "0::/pod/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup"))
				return fmt.Sprintf("36 25 0:28 /pod %s rw,nosuid shared:1 - cgroup2 cgroup2 rw\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory.max":     "536870912\n",
				"sys-cgroup/ctr/memory.max": "134217728\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib128,
			wantLimitBytes:  mib128Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:       "v2 intermediate ancestor mount inherits parent when child is max",
			procCgroup: "0::/pod/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup"))
				return fmt.Sprintf("36 25 0:28 /pod %s rw shared:1 - cgroup2 cgroup2 rw\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory.max":     "268435456\n",
				"sys-cgroup/ctr/memory.max": "max\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:       "v2 leaf mount reads mount root directly",
			procCgroup: "0::/pod/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup"))
				return fmt.Sprintf("36 25 0:28 /pod/ctr %s rw - cgroup2 cgroup2 rw\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory.max": "134217728\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib128,
			wantLimitBytes:  mib128Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:       "v2 root mount walks full hierarchy",
			procCgroup: "0::/pod/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup"))
				return fmt.Sprintf("36 25 0:28 / %s rw - cgroup2 cgroup2 rw\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/pod/memory.max":     "268435456\n",
				"sys-cgroup/pod/ctr/memory.max": "536870912\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:       "v2 custom mount point from mountinfo",
			procCgroup: "0::/app/worker\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "custom", "cgroup2"))
				return fmt.Sprintf("40 25 0:30 /app %s rw - cgroup2 cgroup2 rw\n", mnt)
			},
			files: map[string]string{
				"custom/cgroup2/worker/memory.max": "134217728\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib128,
			wantLimitBytes:  mib128Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:       "v2 escaped spaces and tabs in mountinfo root and mount point",
			procCgroup: "0::/my pod/sub\tctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "mnt dir", "cg\tv2"))
				return fmt.Sprintf("41 25 0:31 /my\\040pod %s rw - cgroup2 cgroup2 rw\n", mnt)
			},
			files: map[string]string{
				"mnt dir/cg\tv2/memory.max":          "536870912\n",
				"mnt dir/cg\tv2/sub\tctr/memory.max": "134217728\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib128,
			wantLimitBytes:  mib128Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:       "v2 path not under mount root does not apply unrelated mount limit",
			procCgroup: "0::/pod/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup"))
				return fmt.Sprintf("42 25 0:32 /other %s rw - cgroup2 cgroup2 rw\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory.max": "134217728\n",
			},
			wantApplied: false,
			wantReason:  "no_cgroup_limit",
		},
		{
			name:       "v2 mount root prefix boundary prevents /pod matching /pod2",
			procCgroup: "0::/pod2/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup"))
				return fmt.Sprintf("42 25 0:32 /pod %s rw - cgroup2 cgroup2 rw\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory.max": "134217728\n",
			},
			wantApplied: false,
			wantReason:  "no_cgroup_limit",
		},
		{
			name:       "v1 intermediate ancestor mount resolves tighter child limit",
			procCgroup: "8:memory:/pod/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup", "memory"))
				return fmt.Sprintf("32 25 0:27 /pod %s rw,nosuid shared:12 - cgroup cgroup rw,memory\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory/memory.limit_in_bytes":     "536870912\n",
				"sys-cgroup/memory/ctr/memory.limit_in_bytes": "134217728\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib128,
			wantLimitBytes:  mib128Target,
			wantSource:      "cgroupv1",
			wantReason:      "applied",
		},
		{
			name:       "v1 leaf mount reads mount root directly",
			procCgroup: "8:memory:/pod/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup", "memory"))
				return fmt.Sprintf("32 25 0:27 /pod/ctr %s rw - cgroup cgroup rw,cpu,memory\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n",
				"sys-cgroup/memory/memory.stat":           "hierarchical_memory_limit 268435456\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv1",
			wantReason:      "applied",
		},
		{
			name:       "v1 custom mount point ignores non-memory v1 mounts",
			procCgroup: "8:memory:/app/svc\n",
			mountInfo: func(base string) string {
				cpuMnt := escapeMountInfoPath(filepath.Join(base, "custom", "cpu"))
				memMnt := escapeMountInfoPath(filepath.Join(base, "custom", "mem-only"))
				return fmt.Sprintf("31 25 0:26 / %s rw - cgroup cgroup rw,cpu\n32 25 0:27 /app %s rw - cgroup cgroup rw,memory\n", cpuMnt, memMnt)
			},
			files: map[string]string{
				"custom/cpu/app/svc/memory.limit_in_bytes":  "67108864\n",
				"custom/mem-only/svc/memory.limit_in_bytes": "134217728\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib128,
			wantLimitBytes:  mib128Target,
			wantSource:      "cgroupv1",
			wantReason:      "applied",
		},
		{
			name:       "v1 root mount walks full hierarchy",
			procCgroup: "8:memory:/pod/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup", "memory"))
				return fmt.Sprintf("32 25 0:27 / %s rw - cgroup cgroup rw,memory\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory/pod/memory.limit_in_bytes":     "268435456\n",
				"sys-cgroup/memory/pod/ctr/memory.limit_in_bytes": "536870912\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv1",
			wantReason:      "applied",
		},
		{
			name:       "v1 path not under mount root does not apply unrelated mount limit",
			procCgroup: "8:memory:/pod/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup", "memory"))
				return fmt.Sprintf("32 25 0:27 /other %s rw - cgroup cgroup rw,memory\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory/memory.limit_in_bytes": "134217728\n",
			},
			wantApplied: false,
			wantReason:  "no_cgroup_limit",
		},
		{
			name:       "malformed mountinfo falls back to default cgroup root",
			procCgroup: "0::/\n",
			mountInfo: func(string) string {
				return "corrupt-line-without-separator\nstill broken\n"
			},
			files: map[string]string{
				"fallback-root/memory.max": "268435456\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:         "missing mountinfo falls back to default cgroup root",
			procCgroup:   "0::/\n",
			missingMount: true,
			files: map[string]string{
				"fallback-root/memory.max": "268435456\n",
			},
			wantApplied:     true,
			wantCgroupBytes: mib256,
			wantLimitBytes:  mib256Target,
			wantSource:      "cgroupv2",
			wantReason:      "applied",
		},
		{
			name:       "mountinfo traversal mountRoot rejected safely",
			procCgroup: "0::/pod/ctr\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup"))
				return fmt.Sprintf("42 25 0:32 /../pod %s rw - cgroup2 cgroup2 rw\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory.max": "268435456\n",
			},
			wantApplied: false,
			wantReason:  "no_cgroup_limit",
		},
		{
			name:       "mountinfo traversal mountPoint rejected safely",
			procCgroup: "0::/\n",
			mountInfo: func(base string) string {
				mnt := escapeMountInfoPath(filepath.Join(base, "sys-cgroup")) + "/../sys-cgroup"
				return fmt.Sprintf("42 25 0:32 / %s rw - cgroup2 cgroup2 rw\n", mnt)
			},
			files: map[string]string{
				"sys-cgroup/memory.max": "268435456\n",
			},
			wantApplied: false,
			wantReason:  "no_cgroup_limit",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			base := t.TempDir()
			for rel, content := range tc.files {
				full := filepath.Join(base, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
					t.Fatalf("mkdir %s: %v", rel, err)
				}
				if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
					t.Fatalf("write %s: %v", rel, err)
				}
			}

			procPath := filepath.Join(base, "proc-self-cgroup")
			if err := os.WriteFile(procPath, []byte(tc.procCgroup), 0o600); err != nil {
				t.Fatalf("write proc cgroup: %v", err)
			}

			mountPath := filepath.Join(base, "proc-self-mountinfo")
			if !tc.missingMount && tc.mountInfo != nil {
				if err := os.WriteFile(mountPath, []byte(tc.mountInfo(base)), 0o600); err != nil {
					t.Fatalf("write mountinfo: %v", err)
				}
			}

			cur := int64(math.MaxInt64)
			got := apply(options{
				ratio:         DefaultRatio,
				procCgroup:    procPath,
				procMountInfo: mountPath,
				cgroupRoot:    filepath.Join(base, "fallback-root"),
				ignoreOS:      true,
				setMemLimit: func(limit int64) int64 {
					prev := cur
					if limit >= 0 {
						cur = limit
					}
					return prev
				},
			})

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
		})
	}
}

func TestUnescapeMountInfoPath(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		raw    string
		want   string
		wantOK bool
	}{
		{name: "plain", raw: "/sys/fs/cgroup", want: "/sys/fs/cgroup", wantOK: true},
		{name: "space", raw: "/mnt/my\\040dir", want: "/mnt/my dir", wantOK: true},
		{name: "tab", raw: "/mnt/a\\011b", want: "/mnt/a\tb", wantOK: true},
		{name: "newline", raw: "/mnt/a\\012b", want: "/mnt/a\nb", wantOK: true},
		{name: "backslash", raw: "/mnt/a\\134b", want: "/mnt/a\\b", wantOK: true},
		{name: "truncated escape", raw: "/mnt/a\\04", wantOK: false},
		{name: "non-octal escape", raw: "/mnt/a\\089", wantOK: false},
		{name: "overflow octal", raw: "/mnt/a\\777", wantOK: false},
		{name: "nul escape rejected", raw: "/mnt/a\\000b", wantOK: false},
		{name: "raw nul rejected", raw: "/mnt/a\x00b", wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := unescapeMountInfoPath(tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Errorf("unescapeMountInfoPath(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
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

	mountPath := filepath.Join(outer, "proc-self-mountinfo")
	mountLine := fmt.Sprintf("36 25 0:28 / %s rw - cgroup2 cgroup2 rw\n", escapeMountInfoPath(cgRoot))
	if err := os.WriteFile(mountPath, []byte(mountLine), 0o600); err != nil {
		t.Fatalf("write mountinfo: %v", err)
	}

	cur := int64(math.MaxInt64)
	res := apply(options{
		ratio:         DefaultRatio,
		procCgroup:    procPath,
		procMountInfo: mountPath,
		cgroupRoot:    cgRoot,
		ignoreOS:      true,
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

func TestApplyV1FallbackMemoryDirSymlinkEscapeBlocked(t *testing.T) {
	t.Parallel()

	outer := t.TempDir()
	outsideMem := filepath.Join(outer, "outside-mem")
	if err := os.MkdirAll(outsideMem, 0o750); err != nil {
		t.Fatalf("mkdir outside memory dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outsideMem, "memory.limit_in_bytes"), []byte("268435456\n"), 0o600); err != nil {
		t.Fatalf("write outside limit: %v", err)
	}

	cgRoot := filepath.Join(outer, "cgroup")
	if err := os.MkdirAll(cgRoot, 0o750); err != nil {
		t.Fatalf("mkdir cgroup root: %v", err)
	}
	if err := os.Symlink(outsideMem, filepath.Join(cgRoot, "memory")); err != nil {
		t.Fatalf("symlink memory dir: %v", err)
	}

	procPath := filepath.Join(outer, "proc-self-cgroup")
	if err := os.WriteFile(procPath, []byte("8:memory:/\n"), 0o600); err != nil {
		t.Fatalf("write proc cgroup: %v", err)
	}

	cur := int64(math.MaxInt64)
	res := apply(options{
		ratio:         DefaultRatio,
		procCgroup:    procPath,
		procMountInfo: filepath.Join(outer, "missing-mountinfo"),
		cgroupRoot:    cgRoot,
		ignoreOS:      true,
		setMemLimit: func(limit int64) int64 {
			prev := cur
			if limit >= 0 {
				cur = limit
			}
			return prev
		},
	})
	if res.Applied || res.Reason != "no_cgroup_limit" {
		t.Fatalf("expected v1 fallback memory symlink escape to be blocked, got %+v", res)
	}
}

func TestApplyEndToEndDeterministicSubprocess(t *testing.T) {
	t.Parallel()

	const (
		simulatedCgroup int64 = 64 << 20
		wantTarget      int64 = 57042534
	)

	root := t.TempDir()
	cgRoot := filepath.Join(root, "cgroup")
	if err := os.MkdirAll(filepath.Join(cgRoot, "ctr"), 0o750); err != nil {
		t.Fatalf("mkdir cgroup root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cgRoot, "memory.max"), []byte("268435456\n"), 0o600); err != nil {
		t.Fatalf("write parent memory.max: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cgRoot, "ctr", "memory.max"), []byte("67108864\n"), 0o600); err != nil {
		t.Fatalf("write child memory.max: %v", err)
	}
	procPath := filepath.Join(root, "proc-self-cgroup")
	if err := os.WriteFile(procPath, []byte("0::/pod/ctr\n"), 0o600); err != nil {
		t.Fatalf("write proc cgroup: %v", err)
	}
	mountPath := filepath.Join(root, "proc-self-mountinfo")
	mountLine := fmt.Sprintf("36 25 0:28 /pod %s rw - cgroup2 cgroup2 rw\n", escapeMountInfoPath(cgRoot))
	if err := os.WriteFile(mountPath, []byte(mountLine), 0o600); err != nil {
		t.Fatalf("write mountinfo: %v", err)
	}

	cases := []struct {
		name            string
		setEnv          bool
		envVal          string
		wantApplied     bool
		wantCgroupBytes int64
		wantLimitBytes  int64
		wantRuntime     int64
		wantReason      string
	}{
		{
			name:            "unset GOMEMLIMIT applies cgroup limit",
			setEnv:          false,
			wantApplied:     true,
			wantCgroupBytes: simulatedCgroup,
			wantLimitBytes:  wantTarget,
			wantRuntime:     wantTarget,
			wantReason:      "applied",
		},
		{
			name:            "empty GOMEMLIMIT applies cgroup limit",
			setEnv:          true,
			envVal:          "",
			wantApplied:     true,
			wantCgroupBytes: simulatedCgroup,
			wantLimitBytes:  wantTarget,
			wantRuntime:     wantTarget,
			wantReason:      "applied",
		},
		{
			name:           "GOMEMLIMIT=off disables auto-tuning",
			setEnv:         true,
			envVal:         "off",
			wantApplied:    false,
			wantLimitBytes: math.MaxInt64,
			wantRuntime:    math.MaxInt64,
			wantReason:     "already_configured",
		},
		{
			name:           "GOMEMLIMIT=max_int64 disables auto-tuning",
			setEnv:         true,
			envVal:         "9223372036854775807",
			wantApplied:    false,
			wantLimitBytes: math.MaxInt64,
			wantRuntime:    math.MaxInt64,
			wantReason:     "already_configured",
		},
		{
			name:           "GOMEMLIMIT=100MiB is preserved",
			setEnv:         true,
			envVal:         "100MiB",
			wantApplied:    false,
			wantLimitBytes: 100 << 20,
			wantRuntime:    100 << 20,
			wantReason:     "already_configured",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cmd := exec.Command(os.Args[0], "-test.run=^TestApplyEndToEndDeterministicHelper$")
			env := filteredEnv(
				"GOMEMLIMIT",
				"OPENGENT_MEMLIMIT_E2E",
				"OPENGENT_MEMLIMIT_PROC_CGROUP",
				"OPENGENT_MEMLIMIT_PROC_MOUNTINFO",
				"OPENGENT_MEMLIMIT_CGROUP_ROOT",
			)
			env = append(env,
				"OPENGENT_MEMLIMIT_E2E=1",
				"OPENGENT_MEMLIMIT_PROC_CGROUP="+procPath,
				"OPENGENT_MEMLIMIT_PROC_MOUNTINFO="+mountPath,
				"OPENGENT_MEMLIMIT_CGROUP_ROOT="+cgRoot,
			)
			if tc.setEnv {
				env = append(env, "GOMEMLIMIT="+tc.envVal)
			}
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("subprocess failed: %v\noutput:\n%s", err, out)
			}

			var payload struct {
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
			if payload.Result.Applied != tc.wantApplied {
				t.Errorf("Result.Applied = %v, want %v (result=%+v)", payload.Result.Applied, tc.wantApplied, payload.Result)
			}
			if payload.Result.CgroupBytes != tc.wantCgroupBytes {
				t.Errorf("Result.CgroupBytes = %d, want %d", payload.Result.CgroupBytes, tc.wantCgroupBytes)
			}
			if payload.Result.LimitBytes != tc.wantLimitBytes {
				t.Errorf("Result.LimitBytes = %d, want %d", payload.Result.LimitBytes, tc.wantLimitBytes)
			}
			if payload.Result.Reason != tc.wantReason {
				t.Errorf("Result.Reason = %q, want %q", payload.Result.Reason, tc.wantReason)
			}
			if payload.After != tc.wantRuntime {
				t.Errorf("debug.SetMemoryLimit(-1) after apply = %d, want %d", payload.After, tc.wantRuntime)
			}
		})
	}
}

func TestApplyEndToEndDeterministicHelper(t *testing.T) {
	if os.Getenv("OPENGENT_MEMLIMIT_E2E") != "1" {
		t.Skip("subprocess helper")
	}
	v, ok := os.LookupEnv("GOMEMLIMIT")
	explicitEnv := ok && v != ""

	res := apply(options{
		ratio:         DefaultRatio,
		explicitEnv:   explicitEnv,
		procCgroup:    os.Getenv("OPENGENT_MEMLIMIT_PROC_CGROUP"),
		procMountInfo: os.Getenv("OPENGENT_MEMLIMIT_PROC_MOUNTINFO"),
		cgroupRoot:    os.Getenv("OPENGENT_MEMLIMIT_CGROUP_ROOT"),
		ignoreOS:      true,
		setMemLimit:   debug.SetMemoryLimit,
	})
	after := debug.SetMemoryLimit(-1)
	b, err := json.Marshal(struct {
		After  int64  `json:"after"`
		Result Result `json:"result"`
	}{
		After:  after,
		Result: res,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	_, _ = os.Stdout.Write(append(b, '\n'))
}

func escapeMountInfoPath(p string) string {
	var b strings.Builder
	for i := range len(p) {
		switch p[i] {
		case ' ':
			b.WriteString(`\040`)
		case '\t':
			b.WriteString(`\011`)
		case '\n':
			b.WriteString(`\012`)
		case '\\':
			b.WriteString(`\134`)
		default:
			b.WriteByte(p[i])
		}
	}
	return b.String()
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
