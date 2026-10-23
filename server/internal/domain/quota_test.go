package domain

import (
	"errors"
	"math"
	"testing"
	"time"
)

func i64(v int64) *int64 { return &v }

func TestParseQuotas(t *testing.T) {
	q, err := ParseQuotas([]byte(`{"member_instances": 3, "member_running_instances": 2}`))
	if err != nil || *q.MemberInstances != 3 || *q.MemberRunningInstances != 2 || q.Instances != nil {
		t.Fatalf("got %+v, %v", q, err)
	}
	for _, raw := range []string{`{"instances": -1}`, `{"instances": "x"}`, `[1]`, `{"instances": 1} {}`} {
		if _, err := ParseQuotas([]byte(raw)); !errors.Is(err, ErrInvalidQuotas) {
			t.Errorf("%s must be rejected, got %v", raw, err)
		}
	}
	if q, err := ParseQuotas(nil); err != nil || q.Instances != nil {
		t.Fatalf("empty input: %+v %v", q, err)
	}
}

// 已保存的配额中出现较新版本增加的键（滚动升级窗口、回退后）时照常读取，只忽略该键（待确认第 94 项）。
func TestStoredQuotasIgnoreUnknownKeys(t *testing.T) {
	const stored = `{"instances": 5, "custom_images": 10, "future_quota": 7, "future_nested": {"a": [1, 2]}}`
	q, err := ParseQuotas([]byte(stored))
	if err != nil || *q.Instances != 5 || *q.CustomImages != 10 {
		t.Fatalf("plan / tenant quotas with a future key: %+v %v", q, err)
	}
	if got := string(q.JSON()); got != `{"instances":5,"custom_images":10}` {
		t.Fatalf("re-encoded quotas keep only known keys: %s", got)
	}
	l, err := ParseLimits([]byte(stored))
	if err != nil || *l.Instances != 5 || *l.CustomImages != 10 {
		t.Fatalf("project / member limits with a future key: %+v %v", l, err)
	}
	if _, err := ParseLimits([]byte(`{"future_quota": -1, "cpu_cores": -1}`)); !errors.Is(err, ErrInvalidQuotas) {
		t.Fatalf("negative known values must still be rejected: %v", err)
	}
}

func TestPlanQuotaColumns(t *testing.T) {
	q := Quotas{Instances: i64(100), MemberInstances: i64(3), CustomImages: i64(10), ImageStorageGiB: i64(20), ImageBuildMinutes: i64(600)}
	defaults, images := q.PlanColumns()
	if string(defaults) != `{"instances":100,"member_instances":3}` {
		t.Fatalf("default_quotas: %s", defaults)
	}
	if string(images) != `{"custom_images":10,"image_storage_gib":20,"image_build_minutes":600}` {
		t.Fatalf("image_quotas: %s", images)
	}
	if *q.CustomImages != 10 {
		t.Fatal("PlanColumns must not modify the receiver")
	}
	back, err := ParsePlanQuotas(defaults, images)
	if err != nil || string(back.JSON()) != string(q.JSON()) {
		t.Fatalf("round trip: %s %v", back.JSON(), err)
	}
	// 不限制的镜像配额：image_quotas 为空对象。
	if d, i := (Quotas{Instances: i64(1)}).PlanColumns(); string(d) != `{"instances":1}` || string(i) != `{}` {
		t.Fatalf("no image quotas: %s %s", d, i)
	}
	// image_quotas 中已设置的项优先；只有镜像三项从 image_quotas 读取。
	got, err := ParsePlanQuotas([]byte(`{"custom_images": 1, "image_storage_gib": 2}`), []byte(`{"custom_images": 5, "instances": 9}`))
	if err != nil || *got.CustomImages != 5 || *got.ImageStorageGiB != 2 || got.Instances != nil {
		t.Fatalf("overlay: %s %v", got.JSON(), err)
	}
	if got, err := ParsePlanQuotas(nil, nil); err != nil || string(got.JSON()) != `{}` {
		t.Fatalf("empty: %s %v", got.JSON(), err)
	}
	if _, err := ParsePlanQuotas([]byte(`{}`), []byte(`{"custom_images": -1}`)); !errors.Is(err, ErrInvalidQuotas) {
		t.Fatalf("negative image quota: %v", err)
	}
}

func TestQuotasOverlay(t *testing.T) {
	plan := Quotas{Instances: i64(100), MemberInstances: i64(3), MemberRunningInstances: i64(2)}
	override := Quotas{Instances: i64(500), CPUCores: i64(64)}
	got := plan.Overlay(override)
	if *got.Instances != 500 || *got.CPUCores != 64 || *got.MemberInstances != 3 || got.MemoryGiB != nil {
		t.Fatalf("overlay: %+v", got)
	}
	if *plan.Instances != 100 {
		t.Fatal("overlay must not modify the base")
	}
	back, err := ParseQuotas(got.JSON())
	if err != nil || *back.Instances != 500 || back.StorageGiB != nil {
		t.Fatalf("round trip: %+v %v", back, err)
	}
}

func TestNextTenantStatus(t *testing.T) {
	cases := []struct {
		current, op, want string
		ok                bool
	}{
		{TenantActive, "suspend", TenantSuspended, true},
		{TenantSuspended, "resume", TenantActive, true},
		{TenantSuspended, "suspend", "", false},
		{TenantActive, "resume", "", false},
		{TenantDeleting, "suspend", "", false},
		{TenantDeleting, "resume", "", false},
	}
	for _, tc := range cases {
		got, err := NextTenantStatus(tc.current, tc.op)
		if got != tc.want || (err == nil) != tc.ok {
			t.Errorf("%s %s: got %q, %v", tc.current, tc.op, got, err)
		}
	}
}

func TestTenantDeletionCancellable(t *testing.T) {
	now := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	deadline := now.Add(30 * 24 * time.Hour)
	for name, tc := range map[string]struct {
		status   string
		deadline time.Time
		at       time.Time
		want     bool
	}{
		"deleting within grace": {TenantDeleting, deadline, now, true},
		"at deadline":           {TenantDeleting, deadline, deadline, false},
		"after deadline":        {TenantDeleting, deadline, deadline.Add(time.Nanosecond), false},
		"active":                {TenantActive, deadline, now, false},
		"missing deadline":      {TenantDeleting, time.Time{}, now, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := TenantDeletionCancellable(tc.status, tc.deadline, tc.at); got != tc.want {
				t.Fatalf("TenantDeletionCancellable() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestValidateTenantSlug(t *testing.T) {
	for slug, want := range map[string]error{
		"acme": nil, "a1": nil, "acme-corp": nil, "9lives": nil,
		"a": ErrInvalidSlug, "-acme": ErrInvalidSlug, "Acme": ErrInvalidSlug, "ac_me": ErrInvalidSlug,
		"acme corp": ErrInvalidSlug, string(make([]byte, 64)): ErrInvalidSlug, "admin": ErrReservedSlug, "platform": ErrReservedSlug,
	} {
		if err := ValidateTenantSlug(slug); !errors.Is(err, want) {
			t.Errorf("%q: got %v, want %v", slug, err, want)
		}
	}
}

func TestCheckInstanceQuota(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	class := InstanceClass{Key: DefaultInstanceClass, CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30}
	tenant := Limits{Instances: n(10), RunningInstances: n(4), CPUCores: n(8), MemoryGiB: n(16), StorageGiB: n(100)}
	project := Limits{Instances: n(5), RunningInstances: n(3), CPUCores: n(6)}
	member := Limits{Instances: n(3), RunningInstances: n(2), StorageGiB: n(50)}
	cases := []struct {
		name     string
		u        InstanceUsage
		creating bool
		scope    string
		quota    string
	}{
		{"within limits", InstanceUsage{Member: ScopeUsage{Instances: 2, Running: 1}}, true, "", ""},
		{"member instances", InstanceUsage{Member: ScopeUsage{Instances: 3}}, true, "member", "instances"},
		{"member running", InstanceUsage{Member: ScopeUsage{Running: 2}}, true, "member", "running_instances"},
		{"member storage", InstanceUsage{Member: ScopeUsage{DiskBytes: 40 << 30}}, true, "member", "storage_gib"},
		{"start ignores instance count", InstanceUsage{Member: ScopeUsage{Instances: 3, Running: 1}}, false, "", ""},
		{"project instances", InstanceUsage{Project: ScopeUsage{Instances: 5}}, true, "project", "instances"},
		{"project running", InstanceUsage{Project: ScopeUsage{Running: 3}}, false, "project", "running_instances"},
		{"project cpu", InstanceUsage{Project: ScopeUsage{CPUMillis: 5000}}, false, "project", "cpu_cores"},
		{"tenant running", InstanceUsage{Tenant: ScopeUsage{Running: 4}}, false, "tenant", "running_instances"},
		{"tenant cpu", InstanceUsage{Tenant: ScopeUsage{CPUMillis: 7000}}, false, "tenant", "cpu_cores"},
		{"tenant memory", InstanceUsage{Tenant: ScopeUsage{MemoryBytes: 13 << 30}}, false, "tenant", "memory_gib"},
		{"tenant storage", InstanceUsage{Tenant: ScopeUsage{DiskBytes: 90 << 30}}, true, "tenant", "storage_gib"},
		{"storage not checked on start", InstanceUsage{Tenant: ScopeUsage{DiskBytes: 90 << 30}}, false, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckInstanceQuota(tenant, project, member, tc.u, class, tc.creating)
			if tc.scope == "" {
				if err != nil {
					t.Fatalf("unexpected %v", err)
				}
				return
			}
			var qe *QuotaExceededError
			if !errors.As(err, &qe) || qe.Scope != tc.scope || qe.Quota != tc.quota {
				t.Fatalf("got %v, want %s/%s", err, tc.scope, tc.quota)
			}
		})
	}
	if err := CheckInstanceQuota(Limits{}, Limits{}, Limits{}, InstanceUsage{Member: ScopeUsage{Instances: 1000}}, class, true); err != nil {
		t.Fatal(err)
	}
	var qe *QuotaExceededError
	if err := CheckInstanceQuota(tenant, project, member, InstanceUsage{Tenant: ScopeUsage{CPUMillis: 7000}}, class, false); !errors.As(err, &qe) || qe.Limit != 8 {
		t.Fatalf("limits are reported in their own unit: %v", err)
	}
}

func TestCheckInstanceQuotaDoesNotOverflow(t *testing.T) {
	class := InstanceClass{}
	if err := CheckInstanceQuota(
		Limits{CPUCores: i64(1 << 62)},
		Limits{},
		Limits{},
		InstanceUsage{Tenant: ScopeUsage{CPUMillis: 1}},
		class,
		false,
	); err != nil {
		t.Fatalf("large limit must not wrap and reject a small usage: %v", err)
	}

	var qe *QuotaExceededError
	if err := CheckInstanceQuota(
		Limits{RunningInstances: i64(1)},
		Limits{},
		Limits{},
		InstanceUsage{Tenant: ScopeUsage{Running: math.MaxInt64}},
		class,
		false,
	); !errors.As(err, &qe) || qe.Quota != "running_instances" {
		t.Fatalf("usage increment overflow must still exceed the limit: %v", err)
	}

	gibBoundary := int64(math.MaxInt64/(1<<30) + 1)
	for _, tc := range []struct {
		name     string
		limits   Limits
		usage    ScopeUsage
		creating bool
	}{
		{"memory GiB", Limits{MemoryGiB: i64(gibBoundary)}, ScopeUsage{MemoryBytes: math.MaxInt64}, false},
		{"storage GiB", Limits{StorageGiB: i64(gibBoundary)}, ScopeUsage{DiskBytes: math.MaxInt64}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckInstanceQuota(tc.limits, Limits{}, Limits{}, InstanceUsage{Tenant: tc.usage}, class, tc.creating); err != nil {
				t.Fatalf("GiB limit multiplication must not wrap: %v", err)
			}
		})
	}
}

func TestLimitsParsingAndOverlay(t *testing.T) {
	if l, err := ParseLimits([]byte(`{"instances": 1, "member_instances": 2}`)); err != nil || *l.Instances != 1 {
		t.Fatalf("stored limits ignore keys they do not know: %+v %v", l, err)
	}
	if _, err := ParseLimits([]byte(`{"cpu_cores": -1}`)); !errors.Is(err, ErrInvalidQuotas) {
		t.Fatalf("negative values must be rejected: %v", err)
	}
	l, err := ParseLimits(nil)
	if err != nil || l.Instances != nil {
		t.Fatalf("empty: %+v %v", l, err)
	}
	tenant := Quotas{MemberInstances: i64(3), MemberRunningInstances: i64(2)}
	got := EffectiveMemberLimits(tenant, Limits{RunningInstances: i64(4)}, Limits{Instances: i64(10)})
	if *got.Instances != 10 || *got.RunningInstances != 4 || got.CPUCores != nil {
		t.Fatalf("member limits: %+v", got)
	}
	if got := EffectiveMemberLimits(tenant, Limits{}, Limits{}); *got.Instances != 3 || *got.RunningInstances != 2 {
		t.Fatalf("plan defaults: %+v", got)
	}
}

func TestCheckSnapshotQuota(t *testing.T) {
	ten := Limits{StorageGiB: i64(100)}
	cases := []struct {
		name      string
		tenant    Limits
		project   Limits
		member    Limits
		usage     InstanceUsage
		wantScope string
	}{
		{"no limits", Limits{}, Limits{}, Limits{}, InstanceUsage{Tenant: ScopeUsage{DiskBytes: 1 << 50}}, ""},
		{"room left", ten, Limits{}, Limits{}, InstanceUsage{Tenant: ScopeUsage{DiskBytes: 100<<30 - 1}}, ""},
		{"tenant storage reached", ten, Limits{}, Limits{}, InstanceUsage{Tenant: ScopeUsage{DiskBytes: 100 << 30}}, "tenant"},
		{"project storage exceeded", Limits{}, Limits{StorageGiB: i64(10)}, Limits{}, InstanceUsage{Project: ScopeUsage{DiskBytes: 11 << 30}}, "project"},
		{"member storage reached", Limits{}, Limits{}, Limits{StorageGiB: i64(0)}, InstanceUsage{}, "member"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckSnapshotQuota(c.tenant, c.project, c.member, c.usage)
			var qe *QuotaExceededError
			switch {
			case c.wantScope == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case c.wantScope != "" && (!errors.As(err, &qe) || qe.Scope != c.wantScope || qe.Quota != "storage_gib"):
				t.Fatalf("got %v, want %s storage_gib", err, c.wantScope)
			}
		})
	}
}

// TestCustomImageQuotaLimits：custom_images 是租户与项目的配额（plan-custom-images.md 5.3），成员配额不接受。
func TestCustomImageQuotaLimits(t *testing.T) {
	l, err := ParseLimits([]byte(`{"custom_images": 3, "instances": 5}`))
	if err != nil || l.CustomImages == nil || *l.CustomImages != 3 {
		t.Fatalf("project limits: %+v %v", l, err)
	}
	if _, err := ParseLimits([]byte(`{"custom_images": -1}`)); !errors.Is(err, ErrInvalidQuotas) {
		t.Fatalf("negative custom_images must be rejected: %v", err)
	}
	for _, tc := range []struct {
		name    string
		limits  Limits
		wantErr bool
	}{
		{"empty", Limits{}, false},
		{"instances only", Limits{Instances: i64(2)}, false},
		{"custom images", Limits{CustomImages: i64(1)}, true},
		{"custom images zero", Limits{CustomImages: i64(0)}, true},
		{"negative", Limits{Instances: i64(-1)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.limits.ValidateMember()
			if (err != nil) != tc.wantErr || (err != nil && !errors.Is(err, ErrInvalidQuotas)) {
				t.Fatalf("ValidateMember = %v, want error %v", err, tc.wantErr)
			}
		})
	}
	if !errors.Is(Limits{CustomImages: i64(1)}.ValidateMember(), ErrMemberCustomImages) {
		t.Fatal("member custom_images must report ErrMemberCustomImages")
	}
	if got := (Quotas{CustomImages: i64(10), Instances: i64(4)}).TenantLimits(); got.CustomImages == nil || *got.CustomImages != 10 {
		t.Fatalf("tenant limits must carry custom_images: %+v", got)
	}
	// 项目配额覆盖租户上限之外的项；Overlay 保留 custom_images。
	if got := (Limits{Instances: i64(1)}).Overlay(Limits{CustomImages: i64(2)}); got.CustomImages == nil || *got.CustomImages != 2 {
		t.Fatalf("overlay: %+v", got)
	}
	for _, tc := range []struct {
		count int64
		limit *int64
		want  bool
	}{
		{0, nil, false}, {100, nil, false}, {0, i64(0), true}, {1, i64(2), false}, {2, i64(2), true}, {3, i64(2), true},
	} {
		if got := CustomImageLimitExceeded(tc.count, tc.limit); got != tc.want {
			t.Fatalf("CustomImageLimitExceeded(%d, %v) = %v, want %v", tc.count, tc.limit, got, tc.want)
		}
	}
}
