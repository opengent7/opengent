package domain

import (
	"errors"
	"fmt"
	"testing"
)

func bp(v bool) *bool { return &v }

func TestMergeLifecycleAllLevelCombinations(t *testing.T) {
	values := map[PolicyLevel]int64{PolicyTenant: 60, PolicyProject: 240, PolicyTarget: 30, PolicyInstanceClass: 480, PolicyInstance: 90}
	for mask := 0; mask < 1<<len(PolicyLevels); mask++ {
		var layers []PolicyLayer
		want, wantSrc := int64(DefaultIdleTimeoutMin), PolicyPlatform
		for i, lv := range PolicyLevels {
			if mask&(1<<i) == 0 {
				continue
			}
			layers = append(layers, PolicyLayer{Level: lv, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(values[lv])}})
			v := values[lv]
			if lv == PolicyInstance {
				v = min(v, want)
				if v == want {
					continue
				}
			}
			want, wantSrc = v, lv
		}
		got := MergeLifecycle(layers)
		if got.IdleTimeoutMinutes != want || got.Sources["idle_timeout_minutes"] != wantSrc {
			t.Errorf("mask %05b: idle %d from %s, want %d from %s", mask, got.IdleTimeoutMinutes, got.Sources["idle_timeout_minutes"], want, wantSrc)
		}
	}
}

func TestMergeLifecycleRules(t *testing.T) {
	d := MergeLifecycle(nil)
	if d.IdleTimeoutMinutes != 120 || !d.MemberAdjustable || d.KeepAwakeMaxHours != 49 || d.DeletionGraceHours != 0 ||
		d.Sources["reclaim_after_days"] != PolicyPlatform {
		t.Fatalf("platform defaults: %+v", d)
	}
	for _, tc := range []struct {
		name   string
		layers []PolicyLayer
		check  func(Lifecycle) error
	}{
		{
			"tenant can set never; member may then choose any duration",
			[]PolicyLayer{{Level: PolicyTenant, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(0)}}, {Level: PolicyInstance, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(30 * 24 * 60)}}},
			func(l Lifecycle) error { return expectIdle(l, 30*24*60, PolicyInstance) },
		},
		{
			"member cannot choose never under a finite upper value",
			[]PolicyLayer{{Level: PolicyTenant, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(60)}}, {Level: PolicyInstance, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(0)}}},
			func(l Lifecycle) error { return expectIdle(l, 60, PolicyTenant) },
		},
		{
			"member value ignored when not adjustable",
			[]PolicyLayer{{Level: PolicyProject, Settings: LifecycleSettings{MemberAdjustable: bp(false)}}, {Level: PolicyInstance, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(15)}}},
			func(l Lifecycle) error { return expectIdle(l, 120, PolicyPlatform) },
		},
		{
			"project admin layer is capped by the tenant; tenant-admin project layer is not",
			[]PolicyLayer{{Level: PolicyTenant, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(60), KeepAwakeMaxHours: i64(8)}}, {Level: PolicyProject, Bounded: true, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(600), KeepAwakeMaxHours: i64(24)}}},
			func(l Lifecycle) error {
				if l.KeepAwakeMaxHours != 8 || l.Sources["keep_awake_max_hours"] != PolicyTenant {
					return fmt.Errorf("keep awake %d from %s, want 8 from %s", l.KeepAwakeMaxHours, l.Sources["keep_awake_max_hours"], PolicyTenant)
				}
				return expectIdle(l, 60, PolicyTenant)
			},
		},
		{
			"bounded layer that lowers keep_awake_max_hours claims attribution",
			[]PolicyLayer{{Level: PolicyTenant, Settings: LifecycleSettings{KeepAwakeMaxHours: i64(8)}}, {Level: PolicyProject, Bounded: true, Settings: LifecycleSettings{KeepAwakeMaxHours: i64(4)}}},
			func(l Lifecycle) error {
				if l.KeepAwakeMaxHours != 4 || l.Sources["keep_awake_max_hours"] != PolicyProject {
					return fmt.Errorf("keep awake %d from %s, want 4 from %s", l.KeepAwakeMaxHours, l.Sources["keep_awake_max_hours"], PolicyProject)
				}
				return nil
			},
		},
		{
			"project admin cannot reopen member adjustments",
			[]PolicyLayer{{Level: PolicyTenant, Settings: LifecycleSettings{MemberAdjustable: bp(false)}}, {Level: PolicyProject, Bounded: true, Settings: LifecycleSettings{MemberAdjustable: bp(true)}}},
			func(l Lifecycle) error {
				if l.MemberAdjustable {
					return errors.New("member adjustments reopened")
				}
				return nil
			},
		},
		{
			"tenant admin may lengthen a project",
			[]PolicyLayer{{Level: PolicyTenant, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(60)}}, {Level: PolicyProject, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(24 * 60)}}},
			func(l Lifecycle) error { return expectIdle(l, 24*60, PolicyProject) },
		},
		{
			"bounded layers cannot set tenant-only fields",
			[]PolicyLayer{{Level: PolicyProject, Bounded: true, Settings: LifecycleSettings{DeletionGraceHours: i64(1), MemberPinAllowed: bp(true)}}},
			func(l Lifecycle) error {
				if l.DeletionGraceHours != 0 || l.MemberPinAllowed {
					return fmt.Errorf("bounded layer leaked: %+v", l)
				}
				return nil
			},
		},
		{
			"lower levels override other fields",
			[]PolicyLayer{{Level: PolicyTenant, Settings: LifecycleSettings{MemberPinAllowed: bp(true), DeletionGraceHours: i64(48)}}, {Level: PolicyInstanceClass, Settings: LifecycleSettings{DeletionGraceHours: i64(2), ReclaimNoticeDays: []int64{3}}}},
			func(l Lifecycle) error {
				if !l.MemberPinAllowed || l.DeletionGraceHours != 2 || l.Sources["deletion_grace_hours"] != PolicyInstanceClass || len(l.ReclaimNoticeDays) != 1 {
					return fmt.Errorf("override: %+v", l)
				}
				return nil
			},
		},
	} {
		if err := tc.check(MergeLifecycle(tc.layers)); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func expectIdle(l Lifecycle, v int64, src PolicyLevel) error {
	if l.IdleTimeoutMinutes != v || l.Sources["idle_timeout_minutes"] != src {
		return fmt.Errorf("idle %d from %s, want %d from %s", l.IdleTimeoutMinutes, l.Sources["idle_timeout_minutes"], v, src)
	}
	return nil
}

func TestCheckPolicyWrite(t *testing.T) {
	upper := MergeLifecycle([]PolicyLayer{{Level: PolicyTenant, Settings: LifecycleSettings{IdleTimeoutMinutes: i64(240), KeepAwakeMaxHours: i64(12)}}})
	fixed := upper
	fixed.MemberAdjustable = false
	for _, tc := range []struct {
		name  string
		w     PolicyWriter
		level PolicyLevel
		s     LifecycleSettings
		upper Lifecycle
		want  error
	}{
		{"tenant admin any tenant field", WriterTenantAdmin, PolicyTenant, LifecycleSettings{IdleTimeoutMinutes: i64(43200), DeletionGraceHours: i64(1)}, upper, nil},
		{"tenant admin lengthens project", WriterTenantAdmin, PolicyProject, LifecycleSettings{IdleTimeoutMinutes: i64(1440)}, upper, nil},
		{"out of range", WriterTenantAdmin, PolicyTenant, LifecycleSettings{IdleTimeoutMinutes: i64(5)}, upper, ErrPolicyIdleTimeout},
		{"keep awake above 49", WriterTenantAdmin, PolicyTenant, LifecycleSettings{KeepAwakeMaxHours: i64(50)}, upper, ErrPolicyKeepAwake},
		{"project admin within tenant", WriterProjectAdmin, PolicyProject, LifecycleSettings{IdleTimeoutMinutes: i64(60), KeepAwakeMaxHours: i64(12)}, upper, nil},
		{"project admin above tenant", WriterProjectAdmin, PolicyProject, LifecycleSettings{IdleTimeoutMinutes: i64(600)}, upper, ErrPolicyAboveUpper},
		{"project admin never above finite", WriterProjectAdmin, PolicyProject, LifecycleSettings{IdleTimeoutMinutes: i64(0)}, upper, ErrPolicyAboveUpper},
		{"project admin keep awake above", WriterProjectAdmin, PolicyProject, LifecycleSettings{KeepAwakeMaxHours: i64(24)}, upper, ErrPolicyAboveUpper},
		{"project admin reopens member adjustable", WriterProjectAdmin, PolicyProject, LifecycleSettings{MemberAdjustable: bp(true)}, fixed, ErrPolicyAboveUpper},
		{"project admin tenant-only field", WriterProjectAdmin, PolicyProject, LifecycleSettings{DeletionGraceHours: i64(1)}, upper, ErrPolicyFieldNotHere},
		{"project admin other level", WriterProjectAdmin, PolicyTarget, LifecycleSettings{IdleTimeoutMinutes: i64(60)}, upper, ErrPolicyFieldNotHere},
		{"member own instance", WriterMember, PolicyInstance, LifecycleSettings{IdleTimeoutMinutes: i64(30)}, upper, nil},
		{"member above upper", WriterMember, PolicyInstance, LifecycleSettings{IdleTimeoutMinutes: i64(300)}, upper, ErrPolicyAboveUpper},
		{"member other field", WriterMember, PolicyInstance, LifecycleSettings{KeepAwakeMaxHours: i64(1)}, upper, ErrPolicyFieldNotHere},
		{"member not adjustable", WriterMember, PolicyInstance, LifecycleSettings{IdleTimeoutMinutes: i64(30)}, fixed, ErrPolicyNotAdjustable},
		{"member project level", WriterMember, PolicyProject, LifecycleSettings{IdleTimeoutMinutes: i64(30)}, upper, ErrPolicyFieldNotHere},
		{"tenant admin instance level still bounded", WriterTenantAdmin, PolicyInstance, LifecycleSettings{IdleTimeoutMinutes: i64(600)}, upper, ErrPolicyAboveUpper},
		{"tenant admin instance level not adjustable", WriterTenantAdmin, PolicyInstance, LifecycleSettings{IdleTimeoutMinutes: i64(30)}, fixed, ErrPolicyNotAdjustable},
		{"clearing is always allowed", WriterMember, PolicyInstance, LifecycleSettings{}, fixed, nil},
	} {
		if err := CheckPolicyWrite(tc.w, tc.level, tc.s, tc.upper); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}
