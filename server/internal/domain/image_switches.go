package domain

import (
	"fmt"
	"time"
)

// 自定义镜像的管理开关（产品负责人 2026-10-24：待确认第 29–89 项中有合理替代做法的，做成管理员开关；已确认的行为是各开关的
// 默认值，已有部署的行为不变）。租户开关保存在租户镜像策略（tenants.image_policy），平台下限与平台开关保存在镜像构建设置
// （platform_settings.image_build）。与扫描策略相同：租户不能比平台下限宽松，平台下限后来提高时执行时取更严格的一方。
// 安全红线（AGENTS.md §3.6）不做开关。

// 在线验证频率（第 42 项），由宽松到严格。
const (
	// VerificationModeNever 表示构建完成后不做在线验证。
	VerificationModeNever = "never"
	// VerificationModeFirstBuild 表示每个镜像修订只要求首次构建在线验证。
	VerificationModeFirstBuild = "first_build_per_revision"
	// VerificationModeEveryBuild 表示每次构建都要求在线验证。
	VerificationModeEveryBuild = "every_build"
)

var verificationModeRank = map[string]int{VerificationModeNever: 0, VerificationModeFirstBuild: 1, VerificationModeEveryBuild: 2}

// ValidVerificationMode 报告 m 是否是合法的在线验证频率。
func ValidVerificationMode(m string) bool { _, ok := verificationModeRank[m]; return ok }

// 疑似密钥检测的范围（第 52 项）。files 总是检测（方案 2.2 的要求），env 值与 run 命令可以由租户关闭。
const (
	// SecretScanFilesEnvRun 表示扫描文件、环境变量与构建 RUN 指令中的密钥痕迹。
	SecretScanFilesEnvRun = "files_env_run" //nolint:gosec // 检测范围的取值，不是凭据
	// SecretScanFilesOnly 表示仅扫描文件中的密钥痕迹。
	SecretScanFilesOnly = "files_only"
)

// ValidSecretScanScope 报告 s 是否是合法的检测范围。
func ValidSecretScanScope(s string) bool {
	return s == SecretScanFilesEnvRun || s == SecretScanFilesOnly
}

// Runtime 被拉黑而自定义镜像在推荐版本上没有可用构建时的处理（第 41 项）。
const (
	// BlockedRuntimeFallback 表示基础 Runtime 被拉黑后回退到可用镜像。
	BlockedRuntimeFallback = "fallback"
	// BlockedRuntimeStay 表示基础 Runtime 被拉黑后暂时保留当前镜像。
	BlockedRuntimeStay = "stay"
)

// `:upgrade` 时镜像在目标版本上没有可用构建的处理（第 76 项）。
const (
	// UpgradeImageNotReadyError 表示升级所需镜像未就绪时返回错误。
	UpgradeImageNotReadyError = "error"
	// UpgradeImageNotReadyWait 表示升级所需镜像未就绪时等待其构建完成。
	UpgradeImageNotReadyWait = "wait"
)

// 修订发布后实例换到新构建的方式（第 78 项）。
const (
	// RevisionRolloutOnNextStart 表示镜像修订在实例下次启动时应用。
	RevisionRolloutOnNextStart = "on_next_start"
	// RevisionRolloutWhenIdle 表示镜像修订在实例空闲时应用。
	RevisionRolloutWhenIdle = "when_idle"
)

// ValidRevisionRollout 报告 r 是否是合法的修订生效方式。
func ValidRevisionRollout(r string) bool {
	return r == RevisionRolloutOnNextStart || r == RevisionRolloutWhenIdle
}

// 超级管理员在租户视图中对自定义镜像的权限（第 64 项）。
const (
	// SuperAdminImageAccessFull 表示超级管理员具备完整的镜像管理权限。
	SuperAdminImageAccessFull = "full"
	// SuperAdminImageAccessReadOnly 表示超级管理员只能读取镜像信息。
	SuperAdminImageAccessReadOnly = "read_only"
)

// 拉黑回退等待时长的取值范围（小时）。
const (
	// DefaultBlockedRuntimeGraceHours 是 Runtime 拉黑后回退宽限期的默认小时数。
	DefaultBlockedRuntimeGraceHours = 24
	// MaxBlockedRuntimeGraceHours 是 Runtime 拉黑后回退宽限期的最大小时数。
	MaxBlockedRuntimeGraceHours = 720
)

// NodeImageGC 是节点侧镜像回收的阈值（第 78 项，经隧道下发到 Docker / SSH 节点）。默认值与 CI5 的固定值相同。
type NodeImageGC struct {
	// MinIdleMinutes：Docker 节点上租户镜像最近使用后至少保留的分钟数（默认 60）。
	MinIdleMinutes int `json:"min_idle_minutes"`
	// MaxIdleHours：未使用超过该时间的租户镜像无论总量都删除（默认 168 = 7 天）。
	MaxIdleHours int `json:"max_idle_hours"`
	// MaxCacheGiB：未使用的租户镜像合计上限，超过时从最旧的删除（默认 20）。
	MaxCacheGiB int `json:"max_cache_gib"`
	// RootfsUnreferencedHours：SSH 节点上展平 rootfs 不再被引用后保留的时间（默认 24）。
	RootfsUnreferencedHours int `json:"rootfs_unreferenced_hours"`
}

// DefaultNodeImageGC 返回节点回收阈值的默认值（1 小时 / 7 天 / 20 GiB；SSH rootfs 24 小时）。
func DefaultNodeImageGC() NodeImageGC {
	return NodeImageGC{MinIdleMinutes: 60, MaxIdleHours: 7 * 24, MaxCacheGiB: 20, RootfsUnreferencedHours: 24}
}

// Validate 检查阈值在接口允许的范围内。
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

// MinIdle 返回下发给 Docker 节点的最短保留时间。
func (g NodeImageGC) MinIdle() time.Duration { return time.Duration(g.MinIdleMinutes) * time.Minute }

// MaxIdle 返回未使用镜像的最长保留时间。
func (g NodeImageGC) MaxIdle() time.Duration { return time.Duration(g.MaxIdleHours) * time.Hour }

// MaxCacheBytes 返回未使用镜像的合计上限（字节）。
func (g NodeImageGC) MaxCacheBytes() int64 { return int64(g.MaxCacheGiB) << 30 }

// RootfsTTL 返回 SSH 节点上未引用 rootfs 的保留时间。
func (g NodeImageGC) RootfsTTL() time.Duration {
	return time.Duration(g.RootfsUnreferencedHours) * time.Hour
}

// normalizeSwitches 把已保存的租户策略中不认识的开关取值换成默认值：较新版本可能增加取值，回退或滚动升级窗口内本版本仍要能
// 读取（与忽略未知键相同的理由）；接口输入由生成的请求类型按枚举校验，不经过这里。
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

// ValidateSwitches 校验接口输入中的租户开关（取值与范围；平台下限由 CheckImagePolicyFloor 检查）。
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

// normalizeSwitches 把已保存的平台设置中不认识的开关取值换成默认值（理由同租户策略）；范围外的数值仍由 Validate 拒绝。
func (s *ImageBuildSettings) normalizeSwitches() {
	def := DefaultImageBuildSettings()
	if !ValidVerificationMode(s.VerificationMinMode) {
		s.VerificationMinMode = def.VerificationMinMode
	}
	if s.SuperAdminTenantImageAccess != SuperAdminImageAccessFull && s.SuperAdminTenantImageAccess != SuperAdminImageAccessReadOnly {
		s.SuperAdminTenantImageAccess = def.SuperAdminTenantImageAccess
	}
}

// validateSwitches 校验平台开关。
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

// ImageSwitchFloor 是平台对租户开关的限制。
type ImageSwitchFloor struct {
	VerificationMinMode         string `json:"verification_min_mode"`
	AllowBlockedRuntimeStay     bool   `json:"allow_blocked_runtime_stay"`
	BlockedRuntimeMaxGraceHours int    `json:"blocked_runtime_max_grace_hours"`
}

// SwitchFloor 返回平台对租户开关的限制。
func (s ImageBuildSettings) SwitchFloor() ImageSwitchFloor {
	return ImageSwitchFloor{
		VerificationMinMode: s.VerificationMinMode, AllowBlockedRuntimeStay: s.AllowBlockedRuntimeStay,
		BlockedRuntimeMaxGraceHours: s.BlockedRuntimeMaxGraceHours,
	}
}

// ImageSwitches 是叠加平台限制后实际执行的租户开关。
type ImageSwitches struct {
	VerificationMode         string `json:"verification_mode"`
	BlockedRuntimeAction     string `json:"blocked_runtime_action"`
	BlockedRuntimeGraceHours int    `json:"blocked_runtime_grace_hours"`
}

// EffectiveImageSwitches 叠加租户开关与平台限制：在线验证取更严格的频率；平台不允许时 stay 按 fallback 处理；等待时长不超过
// 平台上限。平台限制在租户设置之后收紧时，执行时同样按更严格的一方。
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

// checkSwitchFloor 返回租户开关中比平台限制宽松的项。未设置（零值）的开关按默认值比较。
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

// BlockedImagePolicy 是 Runtime 被拉黑时对自定义镜像的处理（第 41 项，来自 EffectiveImageSwitches）。零值等同默认：回退，
// 等待 BlockedImageFallbackAfter。
type BlockedImagePolicy struct {
	// Stay 为真时不回退到标准镜像：保留在被拉黑的版本上，直到镜像在推荐版本上有可用构建。
	Stay bool
	// Grace 是回退前等待构建就绪的时长；零值取 BlockedImageFallbackAfter。
	Grace time.Duration
}

// BlockedPolicy 返回执行时的拉黑处理。
func (s ImageSwitches) BlockedPolicy() BlockedImagePolicy {
	return BlockedImagePolicy{
		Stay:  s.BlockedRuntimeAction == BlockedRuntimeStay,
		Grace: time.Duration(s.BlockedRuntimeGraceHours) * time.Hour,
	}
}

// RevisionBuildBlockedByApproval 报告修订是否因为尚未批准而不能构建（第 50 项）：租户关闭"审批前可构建"时，待审批的修订
// 要等批准后才能构建或重新扫描。被驳回的修订另由 RevisionBuildable 拒绝。
func RevisionBuildBlockedByApproval(approval string, buildBeforeApproval bool) bool {
	return approval == ApprovalPending && !buildBeforeApproval
}

// StandardImageChoiceBlocked 是不允许显式选择标准镜像时 PERMISSION_DENIED 的 details.reason。
const StandardImageChoiceBlocked = "standard_image_choice_disabled"
