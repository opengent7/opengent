package domain

import (
	"errors"
	"math"
	"testing"
	"time"
)

func TestNextBuildStatus(t *testing.T) {
	cases := []struct {
		current, reported, want string
		ok                      bool
	}{
		{BuildPreparing, BuildBuilding, BuildBuilding, true},
		{BuildPreparing, BuildPublishing, BuildPublishing, true},
		{BuildBuilding, BuildPublishing, BuildPublishing, true},
		{BuildPublishing, BuildBuilt, BuildBuilt, true},
		{BuildBuilding, BuildFailed, BuildFailed, true},
		{BuildPreparing, BuildCancelled, BuildCancelled, true},
		{BuildPublishing, BuildRejected, BuildRejected, true},
		// CI4：scanning 在 building 与 publishing 之间；重新扫描从 preparing 直接到 scanning 再到 built。
		{BuildBuilding, BuildScanning, BuildScanning, true},
		{BuildScanning, BuildPublishing, BuildPublishing, true},
		{BuildPreparing, BuildScanning, BuildScanning, true},
		{BuildScanning, BuildBuilt, BuildBuilt, true},
		{BuildPublishing, BuildScanning, BuildPublishing, false},
		// 不能倒退或重复。
		{BuildBuilding, BuildPreparing, BuildBuilding, false},
		{BuildPublishing, BuildBuilding, BuildPublishing, false},
		{BuildBuilding, BuildBuilding, BuildBuilding, false},
		// 排队中与已结束的构建不接受构建机回报。
		{BuildQueued, BuildBuilding, BuildQueued, false},
		{BuildQueued, BuildBuilt, BuildQueued, false},
		{BuildBuilt, BuildFailed, BuildBuilt, false},
		{BuildFailed, BuildBuilt, BuildFailed, false},
		{BuildCancelled, BuildBuilding, BuildCancelled, false},
		// 未知阶段与控制面专属的状态。
		{BuildBuilding, BuildSucceeded, BuildBuilding, false},
		{BuildBuilding, "bogus", BuildBuilding, false},
	}
	for _, c := range cases {
		got, err := NextBuildStatus(c.current, c.reported)
		if got != c.want || (err == nil) != c.ok {
			t.Errorf("NextBuildStatus(%s, %s) = %s, %v; want %s ok=%v", c.current, c.reported, got, err, c.want, c.ok)
		}
		if err != nil && !errors.Is(err, ErrInvalidBuildTransition) {
			t.Errorf("unexpected error type %v", err)
		}
	}
}

func TestBuildStatusClasses(t *testing.T) {
	for _, s := range []string{BuildPreparing, BuildBuilding, BuildScanning, BuildPublishing} {
		if !BuildDispatched(s) || !BuildInProgress(s) || BuildFinished(s) {
			t.Errorf("%s should be dispatched and in progress", s)
		}
	}
	if BuildDispatched(BuildQueued) || !BuildInProgress(BuildQueued) {
		t.Error("queued is in progress but not dispatched")
	}
	// built 不占用进行中的唯一索引：扫描与验证（CI4）之前同一修订可以再次构建。
	if BuildInProgress(BuildBuilt) || !BuildFinished(BuildBuilt) {
		t.Error("built is a finished build-machine phase")
	}
}

func TestBuilderSandboxRuntime(t *testing.T) {
	cases := []struct {
		target   string
		runtimes []string
		require  bool
		want     string
		ok       bool
	}{
		{"kubernetes", []string{"runc", "runsc"}, true, "runsc", true},
		{"kubernetes", []string{"runc", "kata-runtime"}, true, "kata-runtime", true},
		{"kubernetes", []string{"io.containerd.kata.v2", "runsc"}, true, "runsc", true},
		{"kubernetes", []string{"runc"}, true, "", false},
		{"kubernetes", nil, true, "", false},
		{"kubernetes", []string{"runc"}, false, "", true},
		{"docker", []string{"runc", "runsc"}, true, "runsc", true},
		{"docker", []string{"runc", "kata", "runsc"}, true, "runsc", true},
		// Docker 构建机不用 Kata：卷与根文件系统经 virtio-fs 共享，rootless BuildKit 读不了子 UID 所有的文件（2026-10-26 验收）。
		{"docker", []string{"runc", "kata"}, true, "", false},
		{"docker", []string{"io.containerd.kata.v2", "kata-runtime"}, true, "", false},
		{"docker", []string{"runc", "kata"}, false, "", true},
	}
	for _, c := range cases {
		got, ok := BuilderSandboxRuntime(c.target, c.runtimes, c.require)
		if got != c.want || ok != c.ok {
			t.Errorf("BuilderSandboxRuntime(%s, %v, %v) = %q, %v", c.target, c.runtimes, c.require, got, ok)
		}
	}
}

func TestBuilderSlots(t *testing.T) {
	n := BuilderNode{CPUMillis: 8000, MemoryBytes: 16 << 30}
	if got := BuilderSlots(n, 2000, 4<<30); got != 4 {
		t.Fatalf("slots = %d", got)
	}
	if got := BuilderSlots(BuilderNode{CPUMillis: 8000, MemoryBytes: 6 << 30}, 2000, 4<<30); got != 1 {
		t.Fatalf("memory bound slots = %d", got)
	}
	if got := BuilderSlots(BuilderNode{}, 2000, 4<<30); got != 1 {
		t.Fatalf("unknown capacity slots = %d", got)
	}
	if got := BuilderSlots(BuilderNode{CPUMillis: 1000, MemoryBytes: 1 << 30}, 2000, 4<<30); got != 1 {
		t.Fatalf("small node slots = %d", got)
	}
}

func TestSelectBuilder(t *testing.T) {
	const pool, tenant, other = "tnt_pool", "tnt_a", "tnt_b"
	req := BuilderRequirements{TenantID: tenant, PoolTenantID: pool, Platform: PlatformAMD64, CPUMillis: 2000, MemoryBytes: 4 << 30, RequireSandbox: true}
	gv := []string{"runc", "runsc"}
	big := func(n BuilderNode) BuilderNode { n.CPUMillis, n.MemoryBytes = 4000, 8<<30; return n }
	cases := []struct {
		name  string
		nodes []BuilderNode
		req   func(BuilderRequirements) BuilderRequirements
		want  string
		rt    string
	}{
		{"pool builder", []BuilderNode{big(BuilderNode{ID: "n1", TenantID: pool, Role: "builder", Arch: "amd64", SandboxRuntimes: gv})}, nil, "n1", "runsc"},
		{"builder role outside the pool is ignored", []BuilderNode{big(BuilderNode{ID: "n1", TenantID: other, Role: "builder", Arch: "amd64", SandboxRuntimes: gv})}, nil, "", ""},
		{"no sandbox runtime in multi-tenant mode", []BuilderNode{big(BuilderNode{ID: "n1", TenantID: pool, Role: "builder", Arch: "amd64", SandboxRuntimes: []string{"runc"}})}, nil, "", ""},
		{
			"pool builder needs a sandbox even when not required",
			[]BuilderNode{big(BuilderNode{ID: "n1", TenantID: pool, Role: "builder", Arch: "amd64", SandboxRuntimes: []string{"runc"}})},
			func(r BuilderRequirements) BuilderRequirements {
				r.RequireSandbox, r.AllowTenantBuilders = false, true
				return r
			}, "", "",
		},
		{
			"tenant builder runs runc when not required",
			[]BuilderNode{big(BuilderNode{ID: "n1", TenantID: tenant, Role: "instances", BuildEnabled: true, Arch: "amd64", SandboxRuntimes: []string{"runc"}})},
			func(r BuilderRequirements) BuilderRequirements {
				r.RequireSandbox, r.AllowTenantBuilders = false, true
				return r
			}, "n1", "",
		},
		{"arch mismatch", []BuilderNode{big(BuilderNode{ID: "n1", TenantID: pool, Role: "builder", Arch: "arm64", SandboxRuntimes: gv})}, nil, "", ""},
		{
			"arm64 build",
			[]BuilderNode{big(BuilderNode{ID: "n1", TenantID: pool, Role: "builder", Arch: "arm64", SandboxRuntimes: gv})},
			func(r BuilderRequirements) BuilderRequirements { r.Platform = PlatformARM64; return r }, "n1", "runsc",
		},
		{"full node skipped", []BuilderNode{
			big(BuilderNode{ID: "n1", TenantID: pool, Role: "builder", Arch: "amd64", SandboxRuntimes: gv, ActiveBuilds: 2}),
			big(BuilderNode{ID: "n2", TenantID: pool, Role: "builder", Arch: "amd64", SandboxRuntimes: gv, ActiveBuilds: 1}),
		}, nil, "n2", "runsc"},
		{"least loaded wins", []BuilderNode{
			big(BuilderNode{ID: "n1", TenantID: pool, Role: "builder", Arch: "amd64", SandboxRuntimes: gv, ActiveBuilds: 1}),
			big(BuilderNode{ID: "n2", TenantID: pool, Role: "builder", Arch: "amd64", SandboxRuntimes: gv}),
		}, nil, "n2", "runsc"},
		{"tenant builder disabled by deployment", []BuilderNode{big(BuilderNode{ID: "n1", TenantID: tenant, Role: "instances", BuildEnabled: true, Arch: "amd64", SandboxRuntimes: gv})}, nil, "", ""},
		{
			"tenant builder for its own tenant",
			[]BuilderNode{big(BuilderNode{ID: "n1", TenantID: tenant, Role: "instances", BuildEnabled: true, Arch: "amd64", SandboxRuntimes: gv})},
			func(r BuilderRequirements) BuilderRequirements { r.AllowTenantBuilders = true; return r }, "n1", "runsc",
		},
		{
			"kata cluster builder",
			[]BuilderNode{big(BuilderNode{ID: "n1", TenantID: pool, TargetType: "kubernetes", Role: "builder", Arch: "amd64", SandboxRuntimes: []string{"runc", "kata-qemu", "kata-runtime"}})},
			nil, "n1", "kata-runtime",
		},
		{
			"docker builder with only kata is not sandboxed for builds",
			[]BuilderNode{big(BuilderNode{ID: "n1", TenantID: pool, TargetType: "docker", Role: "builder", Arch: "amd64", SandboxRuntimes: []string{"kata", "runc"}})},
			nil, "", "",
		},
		{
			"docker tenant builder with only kata runs runc when sandboxes are not required",
			[]BuilderNode{big(BuilderNode{ID: "n1", TenantID: tenant, TargetType: "docker", BuildEnabled: true, Arch: "amd64", SandboxRuntimes: []string{"kata", "runc"}})},
			func(r BuilderRequirements) BuilderRequirements {
				r.RequireSandbox, r.AllowTenantBuilders = false, true
				return r
			}, "n1", "",
		},
		{
			"tenant builder never builds for another tenant",
			[]BuilderNode{big(BuilderNode{ID: "n1", TenantID: other, Role: "instances", BuildEnabled: true, Arch: "amd64", SandboxRuntimes: gv})},
			func(r BuilderRequirements) BuilderRequirements { r.AllowTenantBuilders = true; return r }, "", "",
		},
	}
	for _, c := range cases {
		r := req
		if c.req != nil {
			r = c.req(r)
		}
		got, rt, ok := SelectBuilder(c.nodes, r)
		if (c.want == "") == ok || got.ID != c.want || rt != c.rt {
			t.Errorf("%s: got %q runtime %q ok=%v; want %q runtime %q", c.name, got.ID, rt, ok, c.want, c.rt)
		}
	}
}

func TestBuildQuota(t *testing.T) {
	limit := int64(600)
	if BuildMinutesExceeded(600*60-1, &limit) || !BuildMinutesExceeded(600*60, &limit) || BuildMinutesExceeded(1<<40, nil) {
		t.Fatal("BuildMinutesExceeded")
	}
	for trigger, counts := range map[string]bool{
		BuildTriggerManual: true, BuildTriggerRevision: true, BuildTriggerRuntimePublished: false,
		BuildTriggerRuntimeBlocked: false, BuildTriggerRescan: false,
	} {
		if BuildCountsTowardQuota(trigger) != counts {
			t.Errorf("BuildCountsTowardQuota(%s)", trigger)
		}
	}
	got := QuotaMonthStart(time.Date(2026, 10, 23, 18, 0, 0, 0, time.FixedZone("CST", 8*3600)))
	if !got.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("month start %v", got)
	}
}

func TestImageBuildLimits(t *testing.T) {
	s := DefaultImageBuildSettings()
	now := time.Date(2026, 10, 23, 8, 0, 0, 0, time.UTC)
	if s.BuildStepTimeout() != 30*time.Minute || !s.BuildDeadline(now).Equal(now.Add(45*time.Minute)) {
		t.Fatal("timeouts")
	}
	if s.LogLimitBytes() != 10<<20 || !s.LogRetentionCutoff(now).Equal(now.AddDate(0, 0, -30)) {
		t.Fatal("log limits")
	}
	if s.CPUCores != 2 || s.MemoryGiB != 4 || s.MaxConcurrentPerTenant != 1 {
		t.Fatal("resource defaults")
	}
	if StagingTag("cib_01J9Z3K6X8Q2W5E7R9T1Y3U5I7") != "staging-cib_01j9z3k6x8q2w5e7r9t1y3u5i7" {
		t.Fatal("staging tag")
	}
}

func TestCheckBaseLayers(t *testing.T) {
	base := []string{"sha256:a", "sha256:b"}
	if n, err := CheckBaseLayers(base, []string{"sha256:a", "sha256:b", "sha256:c"}); err != nil || n != 2 {
		t.Fatalf("append: %d %v", n, err)
	}
	if n, err := CheckBaseLayers(base, base); err != nil || n != 2 {
		t.Fatalf("no new layers: %d %v", n, err)
	}
	for _, built := range [][]string{{"sha256:a"}, {"sha256:x", "sha256:b", "sha256:c"}, {"sha256:b", "sha256:a"}} {
		if _, err := CheckBaseLayers(base, built); !errors.Is(err, ErrBaseLayersModified) {
			t.Errorf("CheckBaseLayers(%v) should fail", built)
		}
	}
}

func TestBuildMinutesExceededLargeLimit(t *testing.T) {
	cases := []struct {
		name        string
		limit, used int64
		want        bool
	}{
		{"largest whole seconds below limit", math.MaxInt64 / 60, (math.MaxInt64/60)*60 - 1, false},
		{"largest whole seconds at limit", math.MaxInt64 / 60, (math.MaxInt64 / 60) * 60, true},
		{"seconds exceed int64", math.MaxInt64/60 + 1, math.MaxInt64, false},
		{"maximum quota with no usage", math.MaxInt64, 0, false},
		{"maximum quota with maximum usage", math.MaxInt64, math.MaxInt64, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := BuildMinutesExceeded(tc.used, &tc.limit); got != tc.want {
				t.Errorf("BuildMinutesExceeded(%d, %d) = %v, want %v", tc.used, tc.limit, got, tc.want)
			}
		})
	}
}
