package domain

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestSelectInstanceImage(t *testing.T) {
	ok := func(id string) *ImageOption {
		return &ImageOption{ID: id, Published: true, Active: true, Available: true}
	}
	deprecated := &ImageOption{ID: "cim_dep", Published: true, Available: true}
	unpublished := &ImageOption{ID: "cim_unpub", Active: true, Available: true}
	elsewhere := &ImageOption{ID: "cim_other", Published: true, Active: true}
	tests := []struct {
		name    string
		req     ImageRequest
		want    ImageSelection
		wantErr error
		reason  string
	}{
		{name: "nothing configured uses the standard image", want: ImageSelection{Source: ImageSourceStandard}},
		{
			name: "explicit choice wins over defaults",
			req:  ImageRequest{Explicit: ok("cim_a"), ChoiceAllowed: true, ProjectDefault: ok("cim_p"), TenantDefault: ok("cim_t")},
			want: ImageSelection{ImageID: "cim_a", Source: ImageSourceMember},
		},
		{
			name: "explicit choice when the project disallows member choice", wantErr: ErrImageChoiceDisabled,
			req: ImageRequest{Explicit: ok("cim_a"), ProjectDefault: ok("cim_p")},
		},
		{name: "explicit deprecated image", req: ImageRequest{Explicit: deprecated, ChoiceAllowed: true}, reason: ImageIsDeprecated},
		{name: "explicit unpublished image", req: ImageRequest{Explicit: unpublished, ChoiceAllowed: true}, reason: ImageNotPublished},
		{name: "explicit image of another project", req: ImageRequest{Explicit: elsewhere, ChoiceAllowed: true}, reason: ImageNotAvailable},
		{
			name: "project default before tenant default",
			req:  ImageRequest{ProjectDefault: ok("cim_p"), TenantDefault: ok("cim_t")},
			want: ImageSelection{ImageID: "cim_p", Source: ImageSourceProject},
		},
		{
			name: "tenant default when the project has none",
			req:  ImageRequest{TenantDefault: ok("cim_t")},
			want: ImageSelection{ImageID: "cim_t", Source: ImageSourceTenant},
		},
		{
			name: "deprecated project default falls back to the tenant default",
			req:  ImageRequest{ProjectDefault: deprecated, TenantDefault: ok("cim_t")},
			want: ImageSelection{ImageID: "cim_t", Source: ImageSourceTenant, Skipped: []SkippedImage{{ImageSourceProject, "cim_dep", ImageIsDeprecated}}},
		},
		{
			name: "unpublished project default and unavailable tenant default fall back to standard",
			req:  ImageRequest{ProjectDefault: unpublished, TenantDefault: elsewhere},
			want: ImageSelection{Source: ImageSourceStandard, Skipped: []SkippedImage{
				{ImageSourceProject, "cim_unpub", ImageNotPublished}, {ImageSourceTenant, "cim_other", ImageNotAvailable},
			}},
		},
		{
			name: "deprecated tenant default falls back to standard",
			req:  ImageRequest{TenantDefault: deprecated},
			want: ImageSelection{Source: ImageSourceStandard, Skipped: []SkippedImage{{ImageSourceTenant, "cim_dep", ImageIsDeprecated}}},
		},
		{
			name: "admins may choose even when member choice is off",
			req:  ImageRequest{Explicit: ok("cim_a"), ChoiceAllowed: true},
			want: ImageSelection{ImageID: "cim_a", Source: ImageSourceMember},
		},
		// 显式选择平台标准镜像（第 77 项）。
		{
			name: "standard image when a default exists and the choice is not allowed", wantErr: ErrStandardImageChoiceDisabled,
			req: ImageRequest{Standard: true, ProjectDefault: ok("cim_p")},
		},
		{
			name: "standard image when a default exists and the choice is allowed",
			req:  ImageRequest{Standard: true, StandardAllowed: true, ProjectDefault: ok("cim_p"), TenantDefault: ok("cim_t")},
			want: ImageSelection{Source: ImageSourceMemberStandard},
		},
		{
			name: "standard image without any default is always allowed",
			req:  ImageRequest{Standard: true},
			want: ImageSelection{Source: ImageSourceStandard},
		},
		{
			name: "standard image when the only default is unusable is always allowed",
			req:  ImageRequest{Standard: true, TenantDefault: deprecated},
			want: ImageSelection{Source: ImageSourceStandard, Skipped: []SkippedImage{{ImageSourceTenant, "cim_dep", ImageIsDeprecated}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SelectInstanceImage(tc.req)
			var nse *ImageNotSelectableError
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			case tc.reason != "":
				if !errors.As(err, &nse) || nse.Reason != tc.reason {
					t.Fatalf("err = %v, want reason %s", err, tc.reason)
				}
				return
			case err != nil:
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestPickNewInstanceBuild(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	b := func(id, rt, platform, status string, rtAge, finished int) ImageBuildCandidate {
		return ImageBuildCandidate{
			BuildID: id, RuntimeVersionID: rt, Platform: platform, ImageRef: "r@sha256:" + id, RuntimeStatus: status,
			RuntimeCreatedAt: t0.Add(time.Duration(rtAge) * time.Hour), FinishedAt: t0.Add(time.Duration(finished) * time.Hour),
		}
	}
	amd := []string{PlatformAMD64}
	tests := []struct {
		name      string
		cands     []ImageBuildCandidate
		def       string
		platforms []string
		want      string
	}{
		{name: "no builds", platforms: amd},
		{
			name: "default runtime build", def: "rtv_new", platforms: amd,
			cands: []ImageBuildCandidate{b("b1", "rtv_old", PlatformAMD64, RuntimePublished, 1, 1), b("b2", "rtv_new", PlatformAMD64, RuntimePublished, 2, 2)},
			want:  "b2",
		},
		{
			name: "latest build on the default runtime", def: "rtv_new", platforms: amd,
			cands: []ImageBuildCandidate{b("b1", "rtv_new", PlatformAMD64, RuntimePublished, 2, 3), b("b2", "rtv_new", PlatformAMD64, RuntimePublished, 2, 2)},
			want:  "b1",
		},
		{
			name: "default not built yet: newest published runtime with a build", def: "rtv_def", platforms: amd,
			cands: []ImageBuildCandidate{b("b1", "rtv_a", PlatformAMD64, RuntimePublished, 1, 9), b("b2", "rtv_b", PlatformAMD64, RuntimePublished, 5, 1)},
			want:  "b2",
		},
		{
			name: "deprecated runtimes are not used for new instances", def: "rtv_def", platforms: amd,
			cands: []ImageBuildCandidate{b("b1", "rtv_dep", PlatformAMD64, RuntimeDeprecated, 9, 9), b("b2", "rtv_old", PlatformAMD64, RuntimePublished, 1, 1)},
			want:  "b2",
		},
		{
			name: "only blocked or deprecated runtimes", def: "rtv_def", platforms: amd,
			cands: []ImageBuildCandidate{b("b1", "rtv_dep", PlatformAMD64, RuntimeDeprecated, 9, 9), b("b2", "rtv_blk", PlatformAMD64, RuntimeBlocked, 1, 1)},
		},
		{
			name: "architecture must match", def: "rtv_def", platforms: amd,
			cands: []ImageBuildCandidate{b("b1", "rtv_def", PlatformARM64, RuntimePublished, 1, 1)},
		},
		{
			name: "platform preference order", def: "rtv_def", platforms: []string{PlatformARM64, PlatformAMD64},
			cands: []ImageBuildCandidate{b("b1", "rtv_def", PlatformAMD64, RuntimePublished, 1, 5), b("b2", "rtv_def", PlatformARM64, RuntimePublished, 1, 1)},
			want:  "b2",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := PickNewInstanceBuild(tc.cands, tc.def, tc.platforms)
			if ok != (tc.want != "") || got.BuildID != tc.want {
				t.Fatalf("got %q (%v), want %q", got.BuildID, ok, tc.want)
			}
		})
	}
}

func TestPickImageBuildExistingInstance(t *testing.T) {
	cands := []ImageBuildCandidate{
		{BuildID: "b1", RuntimeVersionID: "rtv_a", Platform: PlatformAMD64, RuntimeStatus: RuntimeDeprecated},
		{BuildID: "b2", RuntimeVersionID: "rtv_b", Platform: PlatformAMD64, RuntimeStatus: RuntimeBlocked},
	}
	if got, ok := PickImageBuild(cands, "rtv_a", []string{PlatformAMD64}); !ok || got.BuildID != "b1" {
		t.Fatalf("deprecated runtime must stay usable for existing instances: %v %v", got, ok)
	}
	if _, ok := PickImageBuild(cands, "rtv_b", []string{PlatformAMD64}); ok {
		t.Fatal("blocked runtime must not be used")
	}
	if _, ok := PickImageBuild(cands, "rtv_c", []string{PlatformAMD64}); ok {
		t.Fatal("other runtime must not be used")
	}
}

func TestInstancePlatforms(t *testing.T) {
	tests := []struct {
		configured, arches, want []string
	}{
		{configured: []string{PlatformAMD64}, want: []string{PlatformAMD64}},
		{configured: []string{PlatformAMD64, PlatformARM64}, arches: []string{"arm64"}, want: []string{PlatformARM64}},
		{configured: []string{PlatformAMD64}, arches: []string{"arm64"}, want: []string{PlatformARM64}},
		{configured: []string{PlatformAMD64}, arches: []string{"riscv64"}, want: nil},
	}
	for _, tc := range tests {
		if got := InstancePlatforms(tc.configured, tc.arches); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("InstancePlatforms(%v, %v) = %v, want %v", tc.configured, tc.arches, got, tc.want)
		}
	}
}

func TestPendingImage(t *testing.T) {
	for _, raw := range []string{"", "null", " "} {
		if p, err := ParsePendingImage([]byte(raw)); err != nil || p != nil {
			t.Fatalf("%q: %v %v", raw, p, err)
		}
	}
	p, err := ParsePendingImage(MarshalPendingImage("cim_x"))
	if err != nil || p == nil || p.CustomImageID == nil || *p.CustomImageID != "cim_x" {
		t.Fatalf("round trip: %+v %v", p, err)
	}
	p, err = ParsePendingImage(MarshalPendingImage(""))
	if err != nil || p == nil || p.CustomImageID != nil {
		t.Fatalf("standard: %+v %v", p, err)
	}
	if string(MarshalPendingImage("")) != `{"custom_image_id":null}` {
		t.Fatalf("standard marshal: %s", MarshalPendingImage(""))
	}
	if _, err := ParsePendingImage([]byte("{")); err == nil {
		t.Fatal("invalid JSON must fail")
	}
}

func TestPlanPendingApply(t *testing.T) {
	img := "cim_new"
	tests := []struct {
		name          string
		curRT, pendRT string
		usable        bool
		curImg        string
		pending       *PendingImage
		want          PendingApply
	}{
		{name: "runtime only", curRT: "a", pendRT: "b", usable: true, curImg: "cim_x", want: PendingApply{RuntimeID: "b", ImageID: "cim_x", RuntimeChanged: true}},
		{name: "unusable pending runtime keeps current", curRT: "a", pendRT: "b", curImg: "cim_x", want: PendingApply{RuntimeID: "a", ImageID: "cim_x"}},
		{name: "image only", curRT: "a", curImg: "cim_x", pending: &PendingImage{CustomImageID: &img}, want: PendingApply{RuntimeID: "a", ImageID: img, ImageChanged: true}},
		{name: "back to standard", curRT: "a", pendRT: "b", usable: true, curImg: "cim_x", pending: &PendingImage{}, want: PendingApply{RuntimeID: "b", ImageID: "", RuntimeChanged: true, ImageChanged: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := PlanPendingApply(tc.curRT, tc.pendRT, tc.usable, tc.curImg, tc.pending); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDecideImageUpgrade(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	recent, old := now.Add(-time.Hour), now.Add(-BlockedImageFallbackAfter)
	tests := []struct {
		name           string
		st             ImageBuildState
		service, block bool
		since          time.Time
		action, reason string
	}{
		{name: "ready", st: ImageBuildState{Ready: true}, service: true, action: ImageActionReady},
		{name: "ready while blocked", st: ImageBuildState{Ready: true}, block: true, since: old, action: ImageActionReady},
		{name: "no build: queue", service: true, action: ImageActionQueue},
		{name: "pruned build: queue", st: ImageBuildState{LatestStatus: BuildPruned}, service: true, action: ImageActionQueue},
		{name: "no build and no build service: wait", action: ImageActionWait},
		{name: "blocked, no build service: fallback", block: true, since: recent, action: ImageActionFallback, reason: FallbackBuildUnavailable},
		{name: "in progress: wait", st: ImageBuildState{LatestStatus: BuildBuilding}, service: true, action: ImageActionWait},
		{name: "blocked, in progress within 24h: wait", st: ImageBuildState{LatestStatus: BuildQueued}, service: true, block: true, since: recent, action: ImageActionWait},
		{name: "blocked, in progress after 24h: fallback", st: ImageBuildState{LatestStatus: BuildVerifying}, service: true, block: true, since: old, action: ImageActionFallback, reason: FallbackBuildTimeout},
		{name: "blocked, no build after 24h: fallback", service: true, block: true, since: old, action: ImageActionFallback, reason: FallbackBuildTimeout},
		{name: "blocked, no build within 24h: queue", service: true, block: true, since: recent, action: ImageActionQueue},
		{name: "failed: rollout waits", st: ImageBuildState{LatestStatus: BuildFailed}, service: true, action: ImageActionWait},
		{name: "rejected: rollout waits", st: ImageBuildState{LatestStatus: BuildRejected}, service: true, action: ImageActionWait},
		{name: "blocked, failed: fallback", st: ImageBuildState{LatestStatus: BuildFailed}, service: true, block: true, since: recent, action: ImageActionFallback, reason: FallbackBuildFailed},
		{name: "blocked, rejected: fallback", st: ImageBuildState{LatestStatus: BuildRejected}, service: true, block: true, since: recent, action: ImageActionFallback, reason: FallbackBuildFailed},
		{name: "blocked, cancelled: fallback", st: ImageBuildState{LatestStatus: BuildCancelled}, service: true, block: true, since: recent, action: ImageActionFallback, reason: FallbackBuildFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			action, reason := DecideImageUpgrade(tc.st, tc.service, tc.block, BlockedImagePolicy{}, tc.since, now)
			if action != tc.action || reason != tc.reason {
				t.Fatalf("got %s/%s, want %s/%s", action, reason, tc.action, tc.reason)
			}
		})
	}
}

// TestDecideImageUpgradeBlockedPolicy 覆盖第 41 项开关的两个取值与等待时长：fallback（默认）按等待时长回退，stay 一律等待
// 到构建就绪；非拉黑的发布计划不受影响。
func TestDecideImageUpgradeBlockedPolicy(t *testing.T) {
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	stay := BlockedImagePolicy{Stay: true, Grace: 24 * time.Hour}
	short := BlockedImagePolicy{Grace: 2 * time.Hour}
	long := BlockedImagePolicy{Grace: 72 * time.Hour}
	tests := []struct {
		name           string
		st             ImageBuildState
		service, block bool
		policy         BlockedImagePolicy
		since          time.Time
		action, reason string
	}{
		{name: "fallback: 3h with 2h grace times out", service: true, block: true, policy: short, since: now.Add(-3 * time.Hour), action: ImageActionFallback, reason: FallbackBuildTimeout},
		{name: "fallback: 1h with 2h grace queues", service: true, block: true, policy: short, since: now.Add(-time.Hour), action: ImageActionQueue},
		{name: "fallback: 30h with 72h grace still waits", st: ImageBuildState{LatestStatus: BuildBuilding}, service: true, block: true, policy: long, since: now.Add(-30 * time.Hour), action: ImageActionWait},
		{name: "fallback: 73h with 72h grace times out", st: ImageBuildState{LatestStatus: BuildBuilding}, service: true, block: true, policy: long, since: now.Add(-73 * time.Hour), action: ImageActionFallback, reason: FallbackBuildTimeout},
		{name: "fallback: failed build falls back at once", st: ImageBuildState{LatestStatus: BuildFailed}, service: true, block: true, policy: long, since: now, action: ImageActionFallback, reason: FallbackBuildFailed},
		{name: "stay: failed build waits", st: ImageBuildState{LatestStatus: BuildFailed}, service: true, block: true, policy: stay, since: now.Add(-100 * time.Hour), action: ImageActionWait},
		{name: "stay: timeout waits", st: ImageBuildState{LatestStatus: BuildBuilding}, service: true, block: true, policy: stay, since: now.Add(-100 * time.Hour), action: ImageActionWait},
		{name: "stay: no build service waits", block: true, policy: stay, since: now, action: ImageActionWait},
		{name: "stay: no build queues", service: true, block: true, policy: stay, since: now, action: ImageActionQueue},
		{name: "stay: ready continues", st: ImageBuildState{Ready: true}, block: true, policy: stay, since: now, action: ImageActionReady},
		{name: "not blocked: stay irrelevant", st: ImageBuildState{LatestStatus: BuildFailed}, service: true, policy: stay, action: ImageActionWait},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			action, reason := DecideImageUpgrade(tc.st, tc.service, tc.block, tc.policy, tc.since, now)
			if action != tc.action || reason != tc.reason {
				t.Fatalf("got %s/%s, want %s/%s", action, reason, tc.action, tc.reason)
			}
		})
	}
}

func TestInstanceImageWarning(t *testing.T) {
	for _, raw := range []string{"", "null", " ", "{}"} {
		if w, err := ParseImageWarning([]byte(raw)); err != nil || w != nil {
			t.Fatalf("%q: %v %v", raw, w, err)
		}
	}
	at := time.Date(2026, 10, 24, 8, 0, 0, 0, time.FixedZone("CST", 8*3600))
	in := InstanceImageWarning{
		Code: WarningCustomImageUnavailable, CustomImageID: "cim_x", RuntimeVersionID: "rtv_y", Reason: FallbackBuildFailed, OccurredAt: at,
	}
	raw := MarshalImageWarning(in)
	w, err := ParseImageWarning(raw)
	if err != nil || w == nil {
		t.Fatalf("round trip: %v %v", w, err)
	}
	if w.Code != in.Code || w.CustomImageID != "cim_x" || w.RuntimeVersionID != "rtv_y" || w.Reason != FallbackBuildFailed ||
		!w.OccurredAt.Equal(at) || w.OccurredAt.Location() != time.UTC {
		t.Fatalf("round trip: %+v", w)
	}
	if string(raw) != `{"code":"custom_image_unavailable","custom_image_id":"cim_x","runtime_version_id":"rtv_y","reason":"build_failed","occurred_at":"2026-10-24T00:00:00Z"}` {
		t.Fatalf("marshal: %s", raw)
	}
	if _, err := ParseImageWarning([]byte("{")); err == nil {
		t.Fatal("invalid JSON must fail")
	}
}
