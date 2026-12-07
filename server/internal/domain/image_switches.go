package domain

import (
	"fmt"
	"time"
)

const (
	VerificationModeNever      = "never"
	VerificationModeFirstBuild = "first_build_per_revision"
	VerificationModeEveryBuild = "every_build"
)

var verificationModeRank = map[string]int{VerificationModeNever: 0, VerificationModeFirstBuild: 1, VerificationModeEveryBuild: 2}

func ValidVerificationMode(m string) bool { _, ok := verificationModeRank[m]; return ok }

// 文件内容始终检测，仅 env/run 可由租户关闭。
const (
	SecretScanFilesEnvRun = "files_env_run" //nolint:gosec // 检测范围的取值，不是凭据
	SecretScanFilesOnly   = "files_only"
)

func ValidSecretScanScope(s string) bool {
	return s == SecretScanFilesEnvRun || s == SecretScanFilesOnly
}

const (
	BlockedRuntimeFallback = "fallback"
	BlockedRuntimeStay     = "stay"
)

const (
	UpgradeImageNotReadyError = "error"
	UpgradeImageNotReadyWait  = "wait"
)

const (
	RevisionRolloutOnNextStart = "on_next_start"
	RevisionRolloutWhenIdle    = "when_idle"
)

func ValidRevisionRollout(r string) bool {
	return r == RevisionRolloutOnNextStart || r == RevisionRolloutWhenIdle
}

const (
	SuperAdminImageAccessFull     = "full"
	SuperAdminImageAccessReadOnly = "read_only"
)

const (
	DefaultBlockedRuntimeGraceHours = 24
	MaxBlockedRuntimeGraceHours     = 720
)

type NodeImageGC struct {
	MinIdleMinutes          int `json:"min_idle_minutes"`
	MaxIdleHours            int `json:"max_idle_hours"`
	MaxCacheGiB             int `json:"max_cache_gib"`
	RootfsUnreferencedHours int `json:"rootfs_unreferenced_hours"`
}

func DefaultNodeImageGC() NodeImageGC {
	return NodeImageGC{MinIdleMinutes: 60, MaxIdleHours: 7 * 24, MaxCacheGiB: 20, RootfsUnreferencedHours: 24}
}

func (g NodeImageGC) Validate() error {
	for _, c := range []struct {
		name     string
		v, lo, h int
	}{
		{"node_image_gc.min_idle_minutes", g.MinIdleMinutes, 1, 7 * 24 * 60},
		{"node_image_gc.max_idle_hours", g.MaxIdleHours, 1, 365 * 24},
		{"node_image_gc.max_cache_gib", g.MaxCacheGiB, 1, 10240},
		{"node_image_gc.rootfs_unreferenced_hours", g.RootfsUnreferencedHours, 1, 365 * 24},
	} {
		if c.v < c.lo || c.v > c.h {
			return fmt.Errorf("%w: %s must be between %d and %d", ErrInvalidImageBuildSettings, c.name, c.lo, c.h)
		}
	}
	return nil
}

func (g NodeImageGC) MinIdle() time.Duration { return time.Duration(g.MinIdleMinutes) * time.Minute }

func (g NodeImageGC) MaxIdle() time.Duration { return time.Duration(g.MaxIdleHours) * time.Hour }

func (g NodeImageGC) MaxCacheBytes() int64 { return int64(g.MaxCacheGiB) << 30 }

func (g NodeImageGC) RootfsTTL() time.Duration {
	return time.Duration(g.RootfsUnreferencedHours) * time.Hour
}

// 读取已存策略时未知枚举回退默认值以兼容滚动升级（API 写入仍严格校验）。
func (p *ImagePolicy) normalizeSwitches() {
	def := DefaultImagePolicy()
	if !ValidSecretScanScope(p.SecretScanScope) {
		p.SecretScanScope = def.SecretScanScope
	}
	if !ValidVerificationMode(p.VerificationMode) {
		p.VerificationMode = def.VerificationMode
	}
	if p.BlockedRuntimeAction != BlockedRuntimeFallback && p.BlockedRuntimeAction != BlockedRuntimeStay {
		p.BlockedRuntimeAction = def.BlockedRuntimeAction
	}
	if p.BlockedRuntimeGraceHours < 1 || p.BlockedRuntimeGraceHours > MaxBlockedRuntimeGraceHours {
		p.BlockedRuntimeGraceHours = def.BlockedRuntimeGraceHours
	}
	if p.UpgradeWhenImageNotReady != UpgradeImageNotReadyError && p.UpgradeWhenImageNotReady != UpgradeImageNotReadyWait {
		p.UpgradeWhenImageNotReady = def.UpgradeWhenImageNotReady
	}
	if !ValidRevisionRollout(p.RevisionRollout) {
		p.RevisionRollout = def.RevisionRollout
	}
}

func (p ImagePolicy) ValidateSwitches() (field string, err error) {
	switch {
	case !ValidSecretScanScope(p.SecretScanScope):
		return "secret_scan_scope", fmt.Errorf("must be %s or %s", SecretScanFilesEnvRun, SecretScanFilesOnly)
	case !ValidVerificationMode(p.VerificationMode):
		return "verification_mode", fmt.Errorf("must be %s, %s or %s", VerificationModeFirstBuild, VerificationModeEveryBuild, VerificationModeNever)
	case p.BlockedRuntimeAction != BlockedRuntimeFallback && p.BlockedRuntimeAction != BlockedRuntimeStay:
		return "blocked_runtime_action", fmt.Errorf("must be %s or %s", BlockedRuntimeFallback, BlockedRuntimeStay)
	case p.BlockedRuntimeGraceHours < 1 || p.BlockedRuntimeGraceHours > MaxBlockedRuntimeGraceHours:
		return "blocked_runtime_grace_hours", fmt.Errorf("must be between 1 and %d", MaxBlockedRuntimeGraceHours)
	case p.UpgradeWhenImageNotReady != UpgradeImageNotReadyError && p.UpgradeWhenImageNotReady != UpgradeImageNotReadyWait:
		return "upgrade_when_image_not_ready", fmt.Errorf("must be %s or %s", UpgradeImageNotReadyError, UpgradeImageNotReadyWait)
	case !ValidRevisionRollout(p.RevisionRollout):
		return "revision_rollout", fmt.Errorf("must be %s or %s", RevisionRolloutOnNextStart, RevisionRolloutWhenIdle)
	}
	return "", nil
}

// 读取已存设置时未知枚举回退默认值以兼容滚动升级，越界数值仍由 Validate 拒绝。
func (s *ImageBuildSettings) normalizeSwitches() {
	def := DefaultImageBuildSettings()
	if !ValidVerificationMode(s.VerificationMinMode) {
		s.VerificationMinMode = def.VerificationMinMode
	}
	if s.SuperAdminTenantImageAccess != SuperAdminImageAccessFull && s.SuperAdminTenantImageAccess != SuperAdminImageAccessReadOnly {
		s.SuperAdminTenantImageAccess = def.SuperAdminTenantImageAccess
	}
}

func (s ImageBuildSettings) validateSwitches() error {
	if !ValidVerificationMode(s.VerificationMinMode) {
		return fmt.Errorf("%w: invalid verification_min_mode %q", ErrInvalidImageBuildSettings, s.VerificationMinMode)
	}
	if s.BlockedRuntimeMaxGraceHours < 1 || s.BlockedRuntimeMaxGraceHours > MaxBlockedRuntimeGraceHours {
		return fmt.Errorf("%w: blocked_runtime_max_grace_hours must be between 1 and %d", ErrInvalidImageBuildSettings, MaxBlockedRuntimeGraceHours)
	}
	if s.SuperAdminTenantImageAccess != SuperAdminImageAccessFull && s.SuperAdminTenantImageAccess != SuperAdminImageAccessReadOnly {
		return fmt.Errorf("%w: invalid super_admin_tenant_image_access %q", ErrInvalidImageBuildSettings, s.SuperAdminTenantImageAccess)
	}
	return s.NodeImageGC.Validate()
}

type ImageSwitchFloor struct {
	VerificationMinMode         string `json:"verification_min_mode"`
	AllowBlockedRuntimeStay     bool   `json:"allow_blocked_runtime_stay"`
	BlockedRuntimeMaxGraceHours int    `json:"blocked_runtime_max_grace_hours"`
}

func (s ImageBuildSettings) SwitchFloor() ImageSwitchFloor {
	return ImageSwitchFloor{
		VerificationMinMode: s.VerificationMinMode, AllowBlockedRuntimeStay: s.AllowBlockedRuntimeStay,
		BlockedRuntimeMaxGraceHours: s.BlockedRuntimeMaxGraceHours,
	}
}

type ImageSwitches struct {
	VerificationMode         string `json:"verification_mode"`
	BlockedRuntimeAction     string `json:"blocked_runtime_action"`
	BlockedRuntimeGraceHours int    `json:"blocked_runtime_grace_hours"`
}

func EffectiveImageSwitches(platform ImageBuildSettings, tenant ImagePolicy) ImageSwitches {
	floor := platform.SwitchFloor()
	out := ImageSwitches{
		VerificationMode: tenant.VerificationMode, BlockedRuntimeAction: tenant.BlockedRuntimeAction,
		BlockedRuntimeGraceHours: tenant.BlockedRuntimeGraceHours,
	}
	if !ValidVerificationMode(out.VerificationMode) || verificationModeRank[out.VerificationMode] < verificationModeRank[floor.VerificationMinMode] {
		out.VerificationMode = floor.VerificationMinMode
	}
	if out.BlockedRuntimeAction != BlockedRuntimeStay || !floor.AllowBlockedRuntimeStay {
		out.BlockedRuntimeAction = BlockedRuntimeFallback
	}
	if out.BlockedRuntimeGraceHours < 1 {
		out.BlockedRuntimeGraceHours = DefaultBlockedRuntimeGraceHours
	}
	if floor.BlockedRuntimeMaxGraceHours > 0 && out.BlockedRuntimeGraceHours > floor.BlockedRuntimeMaxGraceHours {
		out.BlockedRuntimeGraceHours = floor.BlockedRuntimeMaxGraceHours
	}
	return out
}

func checkSwitchFloor(platform ImageBuildSettings, tenant ImagePolicy) []PolicyFloorViolation {
	tenant.normalizeSwitches()
	floor := platform.SwitchFloor()
	var out []PolicyFloorViolation
	if verificationModeRank[tenant.VerificationMode] < verificationModeRank[floor.VerificationMinMode] {
		out = append(out, PolicyFloorViolation{Field: "verification_mode", Floor: floor.VerificationMinMode})
	}
	if tenant.BlockedRuntimeAction == BlockedRuntimeStay && !floor.AllowBlockedRuntimeStay {
		out = append(out, PolicyFloorViolation{Field: "blocked_runtime_action", Floor: BlockedRuntimeFallback})
	}
	if tenant.BlockedRuntimeGraceHours > floor.BlockedRuntimeMaxGraceHours {
		out = append(out, PolicyFloorViolation{Field: "blocked_runtime_grace_hours", Floor: floor.BlockedRuntimeMaxGraceHours})
	}
	return out
}

type BlockedImagePolicy struct {
	Stay  bool
	Grace time.Duration
}

func (s ImageSwitches) BlockedPolicy() BlockedImagePolicy {
	return BlockedImagePolicy{
		Stay:  s.BlockedRuntimeAction == BlockedRuntimeStay,
		Grace: time.Duration(s.BlockedRuntimeGraceHours) * time.Hour,
	}
}

func RevisionBuildBlockedByApproval(approval string, buildBeforeApproval bool) bool {
	return approval == ApprovalPending && !buildBeforeApproval
}

const StandardImageChoiceBlocked = "standard_image_choice_disabled"
