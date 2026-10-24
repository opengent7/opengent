package domain

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestImagePolicySwitchDefaults(t *testing.T) {
	// 旧数据（没有开关键）与空输入都取已确认的默认值，已有部署的行为不变。
	for _, raw := range []string{"", "{}", `{"require_project_approval":false,"scan_block_severity":"HIGH"}`} {
		p, err := ParseImagePolicy([]byte(raw))
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		want := ImageSwitches{VerificationMode: VerificationModeFirstBuild, BlockedRuntimeAction: BlockedRuntimeFallback, BlockedRuntimeGraceHours: 24}
		if !p.BuildBeforeApproval || p.SecretScanScope != SecretScanFilesEnvRun || p.RequireTenantImageVerification ||
			p.UpgradeWhenImageNotReady != UpgradeImageNotReadyError || p.RevisionRollout != RevisionRolloutOnNextStart ||
			(ImageSwitches{p.VerificationMode, p.BlockedRuntimeAction, p.BlockedRuntimeGraceHours}) != want {
			t.Fatalf("%q: defaults = %+v", raw, p)
		}
	}
}

func TestImagePolicySwitchParseLenient(t *testing.T) {
	// 未知键忽略；已知开关的未知取值（较新版本增加的取值）与超出范围的等待时长取默认值，不让读取失败。
	raw := `{"build_before_approval":false,"secret_scan_scope":"files_only","verification_mode":"sampled",
		"require_tenant_image_verification":true,"blocked_runtime_action":"pause","blocked_runtime_grace_hours":99999,
		"upgrade_when_image_not_ready":"wait","revision_rollout":"canary","future_switch":{"x":1}}`
	p, err := ParseImagePolicy([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if p.BuildBeforeApproval || p.SecretScanScope != SecretScanFilesOnly || !p.RequireTenantImageVerification ||
		p.UpgradeWhenImageNotReady != UpgradeImageNotReadyWait {
		t.Fatalf("known values lost: %+v", p)
	}
	if p.VerificationMode != VerificationModeFirstBuild || p.BlockedRuntimeAction != BlockedRuntimeFallback ||
		p.BlockedRuntimeGraceHours != 24 || p.RevisionRollout != RevisionRolloutOnNextStart {
		t.Fatalf("unknown values not defaulted: %+v", p)
	}
	// 往返：保存的 JSON 再读出相同。
	b, _ := json.Marshal(p)
	q, err := ParseImagePolicy(b)
	if err != nil || q != p {
		t.Fatalf("round trip: %+v %v", q, err)
	}
}

func TestImagePolicyValidateSwitches(t *testing.T) {
	ok := DefaultImagePolicy()
	if f, err := ok.ValidateSwitches(); err != nil {
		t.Fatalf("defaults invalid: %s %v", f, err)
	}
	alt := ok
	alt.SecretScanScope, alt.VerificationMode, alt.BlockedRuntimeAction = SecretScanFilesOnly, VerificationModeNever, BlockedRuntimeStay
	alt.BlockedRuntimeGraceHours, alt.UpgradeWhenImageNotReady, alt.RevisionRollout = 720, UpgradeImageNotReadyWait, RevisionRolloutWhenIdle
	if f, err := alt.ValidateSwitches(); err != nil {
		t.Fatalf("alternatives invalid: %s %v", f, err)
	}
	for field, mut := range map[string]func(*ImagePolicy){
		"secret_scan_scope":            func(p *ImagePolicy) { p.SecretScanScope = "all" },
		"verification_mode":            func(p *ImagePolicy) { p.VerificationMode = "" },
		"blocked_runtime_action":       func(p *ImagePolicy) { p.BlockedRuntimeAction = "ignore" },
		"blocked_runtime_grace_hours":  func(p *ImagePolicy) { p.BlockedRuntimeGraceHours = 0 },
		"upgrade_when_image_not_ready": func(p *ImagePolicy) { p.UpgradeWhenImageNotReady = "retry" },
		"revision_rollout":             func(p *ImagePolicy) { p.RevisionRollout = "now" },
	} {
		p := ok
		mut(&p)
		if f, err := p.ValidateSwitches(); err == nil || f != field {
			t.Errorf("%s: got %q %v", field, f, err)
		}
	}
	p := ok
	p.BlockedRuntimeGraceHours = 721
	if f, _ := p.ValidateSwitches(); f != "blocked_runtime_grace_hours" {
		t.Errorf("grace 721: %q", f)
	}
}

func TestImageSwitchFloorAndEffective(t *testing.T) {
	platform := DefaultImageBuildSettings()
	tenant := DefaultImagePolicy()
	if v := CheckImagePolicyFloor(platform, tenant); len(v) != 0 {
		t.Fatalf("defaults violate the floor: %+v", v)
	}
	if e := EffectiveImageSwitches(platform, tenant); e != (ImageSwitches{VerificationModeFirstBuild, BlockedRuntimeFallback, 24}) {
		t.Fatalf("default effective: %+v", e)
	}

	fields := func(v []PolicyFloorViolation) []string {
		var out []string
		for _, x := range v {
			out = append(out, x.Field)
		}
		return out
	}
	// 默认平台下限：不允许 never、不允许 stay、等待不超过 24 小时；更严格的取值都允许。
	loose := tenant
	loose.VerificationMode, loose.BlockedRuntimeAction, loose.BlockedRuntimeGraceHours = VerificationModeNever, BlockedRuntimeStay, 48
	if got := fields(CheckImagePolicyFloor(platform, loose)); !slices.Equal(got, []string{"verification_mode", "blocked_runtime_action", "blocked_runtime_grace_hours"}) {
		t.Fatalf("violations = %v", got)
	}
	strict := tenant
	strict.VerificationMode, strict.BlockedRuntimeGraceHours = VerificationModeEveryBuild, 2
	if v := CheckImagePolicyFloor(platform, strict); len(v) != 0 {
		t.Fatalf("stricter tenant rejected: %+v", v)
	}
	if e := EffectiveImageSwitches(platform, strict); e.VerificationMode != VerificationModeEveryBuild || e.BlockedRuntimeGraceHours != 2 {
		t.Fatalf("strict effective: %+v", e)
	}
	// 平台放宽后允许；平台之后再收紧时，已保存的宽松值在执行时按下限处理。
	open := platform
	open.VerificationMinMode, open.AllowBlockedRuntimeStay, open.BlockedRuntimeMaxGraceHours = VerificationModeNever, true, 168
	if v := CheckImagePolicyFloor(open, loose); len(v) != 0 {
		t.Fatalf("open platform rejected: %+v", v)
	}
	if e := EffectiveImageSwitches(open, loose); e != (ImageSwitches{VerificationModeNever, BlockedRuntimeStay, 48}) {
		t.Fatalf("open effective: %+v", e)
	}
	if e := EffectiveImageSwitches(platform, loose); e != (ImageSwitches{VerificationModeFirstBuild, BlockedRuntimeFallback, 24}) {
		t.Fatalf("tightened effective: %+v", e)
	}
	everyFloor := platform
	everyFloor.VerificationMinMode = VerificationModeEveryBuild
	if got := fields(CheckImagePolicyFloor(everyFloor, tenant)); !slices.Equal(got, []string{"verification_mode"}) {
		t.Fatalf("every_build floor: %v", got)
	}
	if e := EffectiveImageSwitches(everyFloor, tenant); e.VerificationMode != VerificationModeEveryBuild {
		t.Fatalf("every_build floor effective: %+v", e)
	}
	if bp := (ImageSwitches{BlockedRuntimeAction: BlockedRuntimeStay, BlockedRuntimeGraceHours: 5}).BlockedPolicy(); !bp.Stay || bp.Grace != 5*time.Hour {
		t.Fatalf("blocked policy: %+v", bp)
	}
}

func TestImageBuildSettingsSwitches(t *testing.T) {
	s, err := ParseImageBuildSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.SuperAdminTenantImageAccess != SuperAdminImageAccessFull || s.AuditRegistryTokens || s.NotifyExistingK8sWarnings ||
		s.AllowBlockedRuntimeStay || s.BlockedRuntimeMaxGraceHours != 24 || s.VerificationMinMode != VerificationModeFirstBuild ||
		s.NodeImageGC != DefaultNodeImageGC() {
		t.Fatalf("defaults = %+v", s)
	}
	gc := s.NodeImageGC
	if gc.MinIdle() != time.Hour || gc.MaxIdle() != 7*24*time.Hour || gc.MaxCacheBytes() != 20<<30 || gc.RootfsTTL() != 24*time.Hour {
		t.Fatalf("gc durations: %v %v %v %v", gc.MinIdle(), gc.MaxIdle(), gc.MaxCacheBytes(), gc.RootfsTTL())
	}
	// 部分保存的回收阈值与未知键：缺少的项取默认值，未知取值的枚举取默认值。
	s, err = ParseImageBuildSettings([]byte(`{"node_image_gc":{"max_cache_gib":50},"super_admin_tenant_image_access":"deny_all",
		"verification_min_mode":"sometimes","audit_registry_tokens":true,"unknown":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.NodeImageGC.MaxCacheGiB != 50 || s.NodeImageGC.MinIdleMinutes != 60 || s.NodeImageGC.RootfsUnreferencedHours != 24 ||
		s.SuperAdminTenantImageAccess != SuperAdminImageAccessFull || s.VerificationMinMode != VerificationModeFirstBuild || !s.AuditRegistryTokens {
		t.Fatalf("lenient parse = %+v", s)
	}
	for name, mut := range map[string]func(*ImageBuildSettings){
		"grace 0":        func(s *ImageBuildSettings) { s.BlockedRuntimeMaxGraceHours = 0 },
		"grace 721":      func(s *ImageBuildSettings) { s.BlockedRuntimeMaxGraceHours = 721 },
		"access":         func(s *ImageBuildSettings) { s.SuperAdminTenantImageAccess = "none" },
		"mode":           func(s *ImageBuildSettings) { s.VerificationMinMode = "x" },
		"gc min idle":    func(s *ImageBuildSettings) { s.NodeImageGC.MinIdleMinutes = 0 },
		"gc cache":       func(s *ImageBuildSettings) { s.NodeImageGC.MaxCacheGiB = 0 },
		"gc rootfs":      func(s *ImageBuildSettings) { s.NodeImageGC.RootfsUnreferencedHours = 365*24 + 1 },
		"gc max idle 0":  func(s *ImageBuildSettings) { s.NodeImageGC.MaxIdleHours = 0 },
		"gc cache large": func(s *ImageBuildSettings) { s.NodeImageGC.MaxCacheGiB = 10241 },
	} {
		v := DefaultImageBuildSettings()
		mut(&v)
		if err := v.Validate(); !errors.Is(err, ErrInvalidImageBuildSettings) {
			t.Errorf("%s: %v", name, err)
		}
	}
	alt := DefaultImageBuildSettings()
	alt.SuperAdminTenantImageAccess, alt.VerificationMinMode, alt.AllowBlockedRuntimeStay = SuperAdminImageAccessReadOnly, VerificationModeNever, true
	alt.BlockedRuntimeMaxGraceHours, alt.NodeImageGC = 720, NodeImageGC{MinIdleMinutes: 1, MaxIdleHours: 1, MaxCacheGiB: 1, RootfsUnreferencedHours: 1}
	if err := alt.Validate(); err != nil {
		t.Fatalf("alternatives invalid: %v", err)
	}
}

func TestRevisionBuildBlockedByApproval(t *testing.T) {
	for _, c := range []struct {
		approval string
		before   bool
		want     bool
	}{
		{ApprovalPending, true, false}, // 默认：审批前可构建（第 50 项）
		{ApprovalPending, false, true},
		{ApprovalApproved, false, false},
		{ApprovalNotRequired, false, false},
		{ApprovalRejected, true, false}, // 由 RevisionBuildable 拒绝
	} {
		if got := RevisionBuildBlockedByApproval(c.approval, c.before); got != c.want {
			t.Errorf("%s/%v = %v", c.approval, c.before, got)
		}
	}
}

func TestSpecSecretScanScope(t *testing.T) {
	spec := validSpec()
	spec.Env = map[string]string{"MIRROR_URL": "https://user:pass@mirror.example.com/simple"} //nolint:gosec // 测试疑似密钥检测的样例
	spec.Run = []string{"curl -fsSL https://deploy:hunter2@example.com/tool.tgz -o /tmp/t.tgz"}
	full := spec.Validate()
	if len(full) != 2 || full[0].Field != "env.MIRROR_URL" || full[1].Field != "run[0]" {
		t.Fatalf("files_env_run: %+v", full)
	}
	if v := spec.ValidateScope(SecretScanFilesEnvRun); len(v) != 2 {
		t.Fatalf("explicit files_env_run: %+v", v)
	}
	if v := spec.ValidateScope(SecretScanFilesOnly); len(v) != 0 {
		t.Fatalf("files_only must accept env/run: %+v", v)
	}
	// 文件内容在两种范围下都检测。
	spec.Files = []CustomImageFile{{Path: "/etc/npmrc", Content: "//registry.npmjs.org/:_authToken=abc"}}
	if v := spec.ValidateScope(SecretScanFilesOnly); len(v) != 1 || v[0].Field != "files[0].content" {
		t.Fatalf("files_only must still check files: %+v", v)
	}
	if _, _, err := RenderCustomImageWith(spec, SecretScanFilesOnly); !errors.Is(err, ErrSpecViolations) {
		t.Fatalf("render with secret file: %v", err)
	}
	spec.Files = nil
	r1, _, err := RenderCustomImageWith(spec, SecretScanFilesOnly)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := RenderCustomImage(spec); !errors.Is(err, ErrSpecViolations) {
		t.Fatalf("default render must reject env/run secrets: %v", err)
	}
	// 渲染结果与检测范围无关（构建机按 files_only 重新渲染得到相同的 Dockerfile）。
	r2, _, _ := RenderCustomImageWith(spec, SecretScanFilesOnly)
	if r1.Dockerfile != r2.Dockerfile || r1.Dockerfile == "" {
		t.Fatal("render not deterministic")
	}
}

func TestPendingImageWhenIdle(t *testing.T) {
	p, err := ParsePendingImage([]byte(`{"custom_image_id":"cim_x","when_idle":true}`))
	if err != nil || p == nil || !p.WhenIdle || *p.CustomImageID != "cim_x" {
		t.Fatalf("when_idle: %+v %v", p, err)
	}
	p, err = ParsePendingImage(MarshalPendingImage("cim_x"))
	if err != nil || p.WhenIdle {
		t.Fatalf("default on_next_start: %+v %v", p, err)
	}
	if string(MarshalPendingImage("")) != `{"custom_image_id":null}` {
		t.Fatalf("marshal standard: %s", MarshalPendingImage(""))
	}
}
