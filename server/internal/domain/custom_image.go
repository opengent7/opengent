package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// 自定义镜像（PRD §9.6，D-081，plan-custom-images.md）：结构化规范 → 平台确定性渲染 Dockerfile。
// 规范只能追加系统包、语言包、文件、环境变量与构建命令，不能改变 Runtime 的组成、用户与入口。

// 镜像状态。
const (
	// CustomImageActive 表示自定义镜像仍可使用。
	CustomImageActive = "active"
	// CustomImageDeprecated 表示自定义镜像已废弃。
	CustomImageDeprecated = "deprecated"
)

// 修订的审批状态（第 37 项）：租户公用镜像不需要审批；项目自用镜像的修订由租户管理员审批后才能发布。
const (
	// ApprovalNotRequired 表示镜像修订无需审批。
	ApprovalNotRequired = "not_required"
	// ApprovalPending 表示镜像修订正在等待审批。
	ApprovalPending = "pending"
	// ApprovalApproved 表示镜像修订已经批准。
	ApprovalApproved = "approved"
	// ApprovalRejected 表示镜像修订已被拒绝。
	ApprovalRejected = "rejected"
)

// 构建状态（plan 4.8）。
const (
	// BuildQueued 表示镜像构建等待调度。
	BuildQueued = "queued"
	// BuildPreparing 表示构建机正在准备构建环境。
	BuildPreparing = "preparing"
	// BuildBuilding 表示镜像构建正在执行。
	BuildBuilding = "building"
	// BuildScanning 表示构建产物正在接受安全扫描。
	BuildScanning = "scanning"
	// BuildPublishing 表示构建产物正在推送到镜像仓库。
	BuildPublishing = "publishing"
	// BuildVerifying 表示构建产物正在进行在线验证。
	BuildVerifying = "verifying"
	// BuildSucceeded 表示构建产物通过所需检查，可供实例使用。
	BuildSucceeded = "succeeded"
	// BuildFailed 表示镜像构建执行失败。
	BuildFailed = "failed"
	// BuildRejected 表示构建产物未通过策略检查。
	BuildRejected = "rejected"
	// BuildCancelled 表示镜像构建已被取消。
	BuildCancelled = "cancelled"
	// BuildPruned 表示构建产物已被清理。
	BuildPruned = "pruned"
)

// 构建触发方式。
const (
	// BuildTriggerManual 表示管理员手动触发构建。
	BuildTriggerManual = "manual"
	// BuildTriggerRevision 表示新的镜像修订触发构建。
	BuildTriggerRevision = "revision"
	// BuildTriggerRuntimePublished 表示 Runtime 发布触发自动构建。
	BuildTriggerRuntimePublished = "runtime_published"
	// BuildTriggerRuntimeBlocked 表示 Runtime 拉黑触发自动构建。
	BuildTriggerRuntimeBlocked = "runtime_blocked"
	// BuildTriggerRescan 表示重新执行安全扫描。
	BuildTriggerRescan = "rescan"
)

// 构建架构。v1 只构建 amd64（第 45 项），有 arm64 构建机时再加。
const (
	// PlatformAMD64 标记 Linux x86-64 镜像平台。
	PlatformAMD64 = "linux/amd64"
	// PlatformARM64 标记 Linux ARM64 镜像平台。
	PlatformARM64 = "linux/arm64"
)

// ValidBuildStatus 报告 status 是否是构建状态之一（列表筛选参数校验）。
func ValidBuildStatus(status string) bool {
	switch status {
	case BuildQueued, BuildPreparing, BuildBuilding, BuildScanning, BuildPublishing, BuildVerifying, BuildBuilt,
		BuildSucceeded, BuildFailed, BuildRejected, BuildCancelled, BuildPruned:
		return true
	}
	return false
}

// BuildInProgress 报告构建是否还在进行（与迁移中的部分唯一索引一致）。
func BuildInProgress(status string) bool {
	switch status {
	case BuildQueued, BuildPreparing, BuildBuilding, BuildScanning, BuildPublishing, BuildVerifying:
		return true
	}
	return false
}

var customImageKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidCustomImageKey 校验镜像 key：小写字母、数字与连字符，会成为仓库路径的一段。
func ValidCustomImageKey(key string) bool { return customImageKeyPattern.MatchString(key) }

// ---------- 审批状态机 ----------

// ErrRevisionNotPending 表示修订不在待审批状态，不能批准或驳回。
var ErrRevisionNotPending = errors.New("revision is not pending approval")

// InitialRevisionApproval 返回新修订的审批状态：租户公用镜像不需要审批；项目自用镜像在租户策略要求审批时为待审批，
// 由租户管理员本人创建的修订视为已批准（创建者就是审批人）。
func InitialRevisionApproval(projectImage, requireApproval, authorIsTenantAdmin bool) string {
	switch {
	case !projectImage, !requireApproval:
		return ApprovalNotRequired
	case authorIsTenantAdmin:
		return ApprovalApproved
	default:
		return ApprovalPending
	}
}

// ReviewRevision 计算审批后的状态：只有待审批的修订可以批准或驳回，结果不可再改（再改规范需要新修订）。
func ReviewRevision(current string, approve bool) (string, error) {
	if current != ApprovalPending {
		return current, ErrRevisionNotPending
	}
	if approve {
		return ApprovalApproved, nil
	}
	return ApprovalRejected, nil
}

// RevisionPublishable 报告修订能否发布：不需要审批或已批准。
func RevisionPublishable(approval string) bool {
	return approval == ApprovalNotRequired || approval == ApprovalApproved
}

// RevisionBuildable 报告修订能否构建：被驳回的修订不再构建；待审批的修订可以构建，供审批人查看构建与扫描结果。
func RevisionBuildable(approval string) bool { return approval != ApprovalRejected }

// ---------- 租户镜像策略与平台构建设置 ----------

// ImagePolicy 是租户的镜像策略（tenants.image_policy）。缺省键取默认值。
type ImagePolicy struct {
	// RequireProjectApproval 表示项目自用镜像的修订需要租户管理员审批（默认 true，第 37 项）。
	RequireProjectApproval bool `json:"require_project_approval"`
	// ScanBlockSeverity 是漏洞扫描的阻断阈值：新增层中达到该严重级别的漏洞阻断（默认 CRITICAL，第 43 项；NONE 表示不阻断，
	// 只有平台下限允许时才能设置）。
	ScanBlockSeverity string `json:"scan_block_severity"`
	// ScanBlockUnfixed 表示没有修复版本的漏洞也阻断（默认 false：只阻断有修复版本的）。
	ScanBlockUnfixed bool `json:"scan_block_unfixed"`
	// AllowScanWaiver 表示租户管理员可以带原因豁免扫描阻断（默认 true；平台下限可以禁止）。
	AllowScanWaiver bool `json:"allow_scan_waiver"`

	// ---- 镜像开关（2026-10-24，image_switches.go）：默认值是已确认的行为 ----

	// BuildBeforeApproval：待审批的项目自用镜像修订能否先构建（默认 true，第 50 项）。
	BuildBeforeApproval bool `json:"build_before_approval"`
	// SecretScanScope：疑似密钥检测的范围（默认 files_env_run，第 52 项）。
	SecretScanScope string `json:"secret_scan_scope"`
	// VerificationMode：在线验证频率（默认 first_build_per_revision，第 42 项；不能比平台下限宽松）。
	VerificationMode string `json:"verification_mode"`
	// RequireTenantImageVerification：租户公用镜像没有验证项目时拒绝需要验证的构建（默认 false：跳过，第 65 项）。
	RequireTenantImageVerification bool `json:"require_tenant_image_verification"`
	// BlockedRuntimeAction / BlockedRuntimeGraceHours：Runtime 被拉黑时的处理与等待时长（默认 fallback / 24，第 41 项）。
	BlockedRuntimeAction     string `json:"blocked_runtime_action"`
	BlockedRuntimeGraceHours int    `json:"blocked_runtime_grace_hours"`
	// UpgradeWhenImageNotReady：:upgrade 时镜像未就绪的处理（默认 error，第 76 项）。
	UpgradeWhenImageNotReady string `json:"upgrade_when_image_not_ready"`
	// RevisionRollout：修订发布后实例换到新构建的方式（默认 on_next_start，第 78 项）。
	RevisionRollout string `json:"revision_rollout"`
}

// DefaultImagePolicy 返回租户镜像策略的默认值。
func DefaultImagePolicy() ImagePolicy {
	return ImagePolicy{
		RequireProjectApproval: true, ScanBlockSeverity: SeverityCritical, AllowScanWaiver: true,
		BuildBeforeApproval: true, SecretScanScope: SecretScanFilesEnvRun, VerificationMode: VerificationModeFirstBuild,
		BlockedRuntimeAction: BlockedRuntimeFallback, BlockedRuntimeGraceHours: DefaultBlockedRuntimeGraceHours,
		UpgradeWhenImageNotReady: UpgradeImageNotReadyError, RevisionRollout: RevisionRolloutOnNextStart,
	}
}

// ErrInvalidImagePolicy 表示镜像策略 JSON 无效。
var ErrInvalidImagePolicy = errors.New("invalid image policy")

// ParseImagePolicy 解析已保存的租户镜像策略（tenants.image_policy），校验已知字段；空输入取默认值。
// 未知键被忽略：它们是较新版本增加的策略项，滚动升级窗口或回退后本版本仍要能读取（与 ParseQuotas 相同）。API 输入由
// 生成的请求类型解析，不经过这里。
func ParseImagePolicy(raw []byte) (ImagePolicy, error) {
	p := DefaultImagePolicy()
	if len(bytes.TrimSpace(raw)) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return ImagePolicy{}, fmt.Errorf("%w: %w", ErrInvalidImagePolicy, err)
	}
	if !ValidBlockSeverity(p.ScanBlockSeverity) {
		return ImagePolicy{}, fmt.Errorf("%w: invalid scan_block_severity %q", ErrInvalidImagePolicy, p.ScanBlockSeverity)
	}
	p.normalizeSwitches()
	return p, nil
}

// ImageBuildSettings 是平台的镜像构建设置（platform_settings.image_build，plan 4.5），租户不能提高。缺省键取默认值。
// 总开关是部署配置 image_build.enabled（构建机与仓库属于部署），不在这里。
type ImageBuildSettings struct {
	// MaxConcurrentPerTenant 是每个租户同时进行的构建数（其余排队），默认 1。
	MaxConcurrentPerTenant int `json:"max_concurrent_per_tenant"`
	// BuildTimeoutMinutes 是构建步骤的时长上限，默认 30；TotalTimeoutMinutes 是整次构建，默认 45。
	BuildTimeoutMinutes int `json:"build_timeout_minutes"`
	TotalTimeoutMinutes int `json:"total_timeout_minutes"`
	// CPUCores / MemoryGiB / DiskGiB 是构建容器的资源上限（默认 2 vCPU / 4 GiB / 20 GiB）。
	CPUCores  int `json:"cpu_cores"`
	MemoryGiB int `json:"memory_gib"`
	DiskGiB   int `json:"disk_gib"`
	// MaxAddedGiB 是新增层合计（压缩后）的上限，默认 4。
	MaxAddedGiB int `json:"max_added_gib"`
	// LogMiB 是单次构建日志上限（超出截断），默认 10；LogRetentionDays 是日志保留天数，默认 30。
	LogMiB           int `json:"log_mib"`
	LogRetentionDays int `json:"log_retention_days"`
	// Platforms 是要构建的架构，默认只有 linux/amd64。
	Platforms []string `json:"platforms"`
	// AllowScanWaiver 表示租户管理员可以豁免扫描阻断（平台下限，默认 true）。
	AllowScanWaiver bool `json:"allow_scan_waiver"`
	// ScanMinBlockSeverity 是租户阻断阈值的上限（平台下限，默认 CRITICAL：租户至少阻断 CRITICAL；NONE 允许租户不阻断）。
	ScanMinBlockSeverity string `json:"scan_min_block_severity"`
	// ScanBlockUnfixed 为真时所有租户都阻断没有修复版本的漏洞（平台下限，默认 false）。
	ScanBlockUnfixed bool `json:"scan_block_unfixed"`

	// ---- 镜像开关（2026-10-24，image_switches.go）：默认值是已确认的行为 ----

	// VerificationMinMode：租户在线验证频率的下限（默认 first_build_per_revision，第 42 项）。
	VerificationMinMode string `json:"verification_min_mode"`
	// AllowBlockedRuntimeStay / BlockedRuntimeMaxGraceHours：租户能否选择拉黑时保留原版本、等待时长上限（默认 false / 24，第 41 项）。
	AllowBlockedRuntimeStay     bool `json:"allow_blocked_runtime_stay"`
	BlockedRuntimeMaxGraceHours int  `json:"blocked_runtime_max_grace_hours"`
	// SuperAdminTenantImageAccess：超级管理员在租户视图中对自定义镜像的权限（默认 full，第 64 项）。
	SuperAdminTenantImageAccess string `json:"super_admin_tenant_image_access"`
	// AuditRegistryTokens：逐次审计仓库令牌签发（默认 false，第 57 项）。
	AuditRegistryTokens bool `json:"audit_registry_tokens"`
	// NotifyExistingK8sWarnings：构建服务开启后对已存在的 K8s 凭据告警补发一次通知（默认 false，第 88 项）。
	NotifyExistingK8sWarnings bool `json:"notify_existing_k8s_warnings"`
	// NodeImageGC：节点侧镜像回收阈值（第 78 项）。
	NodeImageGC NodeImageGC `json:"node_image_gc"`
}

// DefaultImageBuildSettings 返回平台默认的构建设置（plan 4.5、第 45 项）。
func DefaultImageBuildSettings() ImageBuildSettings {
	return ImageBuildSettings{
		MaxConcurrentPerTenant: 1, BuildTimeoutMinutes: 30, TotalTimeoutMinutes: 45,
		CPUCores: 2, MemoryGiB: 4, DiskGiB: 20, MaxAddedGiB: 4, LogMiB: 10, LogRetentionDays: 30,
		Platforms: []string{PlatformAMD64}, AllowScanWaiver: true, ScanMinBlockSeverity: SeverityCritical,
		VerificationMinMode: VerificationModeFirstBuild, BlockedRuntimeMaxGraceHours: DefaultBlockedRuntimeGraceHours,
		SuperAdminTenantImageAccess: SuperAdminImageAccessFull, NodeImageGC: DefaultNodeImageGC(),
	}
}

// ErrInvalidImageBuildSettings 表示构建设置无效。
var ErrInvalidImageBuildSettings = errors.New("invalid image build settings")

// ParseImageBuildSettings 在默认值上叠加已保存的设置（platform_settings.image_build），拒绝不合法的值。
// 未知键被忽略：它们是较新版本增加的设置项，滚动升级窗口或回退后本版本仍要能读取（与 ParseQuotas 相同）。API 输入由
// 生成的请求类型解析，不经过这里。
func ParseImageBuildSettings(raw []byte) (ImageBuildSettings, error) {
	s := DefaultImageBuildSettings()
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &s); err != nil {
			return ImageBuildSettings{}, fmt.Errorf("%w: %w", ErrInvalidImageBuildSettings, err)
		}
	}
	s.normalizeSwitches()
	return s, s.Validate()
}

// Validate 检查限额为正、整次构建不短于构建步骤、架构合法且不重复。
func (s ImageBuildSettings) Validate() error {
	for name, v := range map[string]int{
		"max_concurrent_per_tenant": s.MaxConcurrentPerTenant, "build_timeout_minutes": s.BuildTimeoutMinutes,
		"total_timeout_minutes": s.TotalTimeoutMinutes, "cpu_cores": s.CPUCores, "memory_gib": s.MemoryGiB,
		"disk_gib": s.DiskGiB, "max_added_gib": s.MaxAddedGiB, "log_mib": s.LogMiB, "log_retention_days": s.LogRetentionDays,
	} {
		if v <= 0 {
			return fmt.Errorf("%w: %s must be positive", ErrInvalidImageBuildSettings, name)
		}
	}
	if s.TotalTimeoutMinutes < s.BuildTimeoutMinutes {
		return fmt.Errorf("%w: total_timeout_minutes must not be shorter than build_timeout_minutes", ErrInvalidImageBuildSettings)
	}
	if len(s.Platforms) == 0 {
		return fmt.Errorf("%w: platforms must not be empty", ErrInvalidImageBuildSettings)
	}
	if !ValidBlockSeverity(s.ScanMinBlockSeverity) {
		return fmt.Errorf("%w: invalid scan_min_block_severity %q", ErrInvalidImageBuildSettings, s.ScanMinBlockSeverity)
	}
	seen := map[string]bool{}
	for _, p := range s.Platforms {
		if (p != PlatformAMD64 && p != PlatformARM64) || seen[p] {
			return fmt.Errorf("%w: invalid or duplicate platform %q", ErrInvalidImageBuildSettings, p)
		}
		seen[p] = true
	}
	return s.validateSwitches()
}

// ---------- 规范 v1 ----------

// CustomImageSpecVersion 是当前的规范版本。
const CustomImageSpecVersion = 1

// CustomImageSpec 是自定义镜像的结构化规范 v1（plan 2.2）。
type CustomImageSpec struct {
	Version     int               `json:"version"`
	Apt         []string          `json:"apt,omitempty"`
	Npm         []string          `json:"npm,omitempty"`
	Pip         []string          `json:"pip,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	PathPrepend []string          `json:"path_prepend,omitempty"`
	Files       []CustomImageFile `json:"files,omitempty"`
	Run         []string          `json:"run,omitempty"`
}

// CustomImageFile 是写入镜像的文本文件。Mode 为八进制字符串（缺省 0644），不允许 setuid / setgid / sticky 位。
type CustomImageFile struct {
	Path    string `json:"path"`
	Mode    string `json:"mode,omitempty"`
	Content string `json:"content"`
}

// 规范的数量与大小上限（plan 2.2）。
const (
	maxAptPackages    = 100
	maxNpmPackages    = 50
	maxPipPackages    = 50
	maxEnvVars        = 50
	maxEnvValueBytes  = 4 << 10
	maxPathPrepend    = 20
	maxFiles          = 100
	maxFilesBytes     = 1 << 20
	maxRunCommands    = 30
	maxRunBytes       = 4 << 10
	maxPackageLength  = 256
	maxImagePathBytes = 255
	defaultFileMode   = "0644"
	// ImageProfilePath 是渲染出的环境变量脚本在镜像中的位置（规范的 files 不能写它）。
	ImageProfilePath = "/etc/profile.d/50-opengent-image.sh"
	// imageEntrypoint 与 runtime/Dockerfile 的 ENTRYPOINT 一致；渲染结果最后重新设置，保证规范无法改变入口。
	imageEntrypoint = `["tini", "--", "/opt/opengent/runtime/og-init"]`
)

var (
	aptPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*(=[A-Za-z0-9.+~:-]+)?$`)
	// npm：name@version 或 @scope/name@version；版本是精确版本或标签，不接受范围、git、URL 与本地路径。
	npmPattern = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*@[A-Za-z0-9][A-Za-z0-9.+_-]*$`)
	// pip：name、name[extra,…] 或带 ==version；不接受 URL、路径与 -- 参数。
	pipPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?(\[[A-Za-z0-9._-]+(,[A-Za-z0-9._-]+)*\])?(==[A-Za-z0-9.+!_-]+)?$`)
	// envName 与 og-init 的规则相同，但只允许大写，便于与保留名比较。
	imageEnvNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	// 镜像内路径：绝对路径，只含安全字符（不含 $、空格、引号与冒号，Dockerfile 与 shell 中都不需要转义）。
	imagePathPattern = regexp.MustCompile(`^(/[A-Za-z0-9._@+=,-]+)+$`)
	fileModePattern  = regexp.MustCompile(`^0?[0-7]{3}$`)
)

// imageReservedEnv 是规范不能设置的环境变量：进程身份与路径、动态链接与解释器加载（og-init deniedEnv）、出站代理与证书、
// 以及 Agent / 模型供应商相关变量（凭据代换依赖它们，D-057）。
var imageReservedEnv = map[string]bool{
	"PATH": true, "HOME": true, "PWD": true, "USER": true, "LOGNAME": true, "SHELL": true, "T3CODE_HOME": true,
	"NODE_OPTIONS": true, "NODE_PATH": true, "PYTHONPATH": true, "PYTHONSTARTUP": true, "BASH_ENV": true, "ENV": true,
	"PROMPT_COMMAND": true, "IFS": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true, "FTP_PROXY": true,
	"NODE_EXTRA_CA_CERTS": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "REQUESTS_CA_BUNDLE": true,
	"CURL_CA_BUNDLE": true, "GIT_SSL_CAINFO": true,
	"GOOGLE_API_KEY": true,
}

var imageReservedEnvPrefixes = []string{
	"LD_", "DYLD_", "OPENGENT_", "OG_", "T3_", "T3CODE_",
	"ANTHROPIC_", "OPENAI_", "AZURE_OPENAI_", "CLAUDE_", "CODEX_", "GEMINI_", "GOOGLE_GENAI_", "OPENROUTER_",
	"DEEPSEEK_", "DASHSCOPE_", "MOONSHOT_", "QWEN_", "KIMI_", "OPENCODE_", "CURSOR_",
}

// protectedPaths 是 files 不能写入的位置（及其下的全部路径）：平台组件与用户条目（plan 2.3）、实例的挂载点与运行时
// 管理的文件。
var protectedPaths = []string{
	"/opt/opengent", "/opt/t3", "/opt/code-server", "/usr/local/bin", "/usr/local/lib/node_modules",
	"/usr/bin/tini", "/usr/bin/envd", "/etc/qwen-code", "/etc/ld.so.preload",
	"/etc/passwd", "/etc/group", "/etc/shadow", "/etc/gshadow", "/etc/sudoers", "/etc/sudoers.d",
	"/etc/hosts", "/etc/hostname", "/etc/resolv.conf", ImageProfilePath,
	"/home", "/workspace", "/tmp", "/run", "/var/lib/opengent-runtime", "/proc", "/sys", "/dev",
}

// pathPrependDenied 是 path_prepend 不能使用的位置：家目录、工作区与临时目录（成员可写，放进 PATH 会被劫持）。
var pathPrependDenied = []string{"/home", "/root", "/workspace", "/tmp", "/var/tmp", "/run", "/dev"}

// secretPatterns 是疑似密钥的特征（私钥、云厂商与代码托管令牌、模型供应商 Key、包管理器令牌、URL 中的密码）。
// 命中时拒绝：v1 不支持构建期密钥（第 44 项），运行时需要的密钥用平台密钥注入。
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}`),
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`\bsk-(proj-)?[A-Za-z0-9_-]{32,}`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
	regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`),
	regexp.MustCompile(`_authToken\s*=\s*[^\s$]`),
	regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]+:[^/\s@]+@`),
}

// LooksLikeSecret 报告文本是否疑似包含密钥。
func LooksLikeSecret(s string) bool {
	for _, p := range secretPatterns {
		if p.MatchString(s) {
			return true
		}
	}
	return false
}

// SpecViolation 是规范中的一处校验错误。Field 指向出错的位置（例如 apt[2]、env.FOO、files[0].path）。
type SpecViolation struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ErrInvalidCustomImageSpec 表示规范无法解析。
var ErrInvalidCustomImageSpec = errors.New("invalid custom image spec")

// ParseCustomImageSpec 严格解析规范 JSON（拒绝未知键与尾随内容）。解析只检查结构，规则校验见 Validate。
// 与已保存的策略、设置不同，读取已保存的修订时也保持严格：规范决定镜像内容，忽略不认识的指令会构建出缺少内容的镜像，
// 或让审批人看不到完整内容；规范格式的演进靠 version 字段。
func ParseCustomImageSpec(raw []byte) (CustomImageSpec, error) {
	var s CustomImageSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return CustomImageSpec{}, fmt.Errorf("%w: %w", ErrInvalidCustomImageSpec, err)
	}
	if dec.More() {
		return CustomImageSpec{}, fmt.Errorf("%w: trailing data", ErrInvalidCustomImageSpec)
	}
	return s, nil
}

// Normalize 返回规范化后的副本：文件模式补齐为四位八进制（缺省 0644）。其余内容保持作者的顺序。
func (s CustomImageSpec) Normalize() CustomImageSpec {
	out := s
	out.Apt, out.Npm, out.Pip = slices.Clone(s.Apt), slices.Clone(s.Npm), slices.Clone(s.Pip)
	out.PathPrepend, out.Run = slices.Clone(s.PathPrepend), slices.Clone(s.Run)
	out.Files = slices.Clone(s.Files)
	for i := range out.Files {
		switch m := out.Files[i].Mode; {
		case m == "":
			out.Files[i].Mode = defaultFileMode
		case len(m) == 3:
			out.Files[i].Mode = "0" + m
		}
	}
	if len(s.Env) > 0 {
		out.Env = make(map[string]string, len(s.Env))
		for k, v := range s.Env {
			out.Env[k] = v
		}
	}
	return out
}

// CanonicalJSON 返回规范化后的 JSON（键有序、空列表省略），用于存储与计算摘要。
func (s CustomImageSpec) CanonicalJSON() []byte {
	b, _ := json.Marshal(s.Normalize()) // 只含字符串、整数与有序映射，不会失败
	return b
}

// Hash 返回规范的 SHA-256（十六进制），相同的规范得到相同的摘要。
func (s CustomImageSpec) Hash() string {
	sum := sha256.Sum256(s.CanonicalJSON())
	return hex.EncodeToString(sum[:])
}

// Validate 按 plan 2.2 的规则逐项校验，返回全部违规（顺序固定）；为空表示通过。疑似密钥检测覆盖文件内容、环境变量值与
// 构建命令（默认范围）。
func (s CustomImageSpec) Validate() []SpecViolation { return s.ValidateScope(SecretScanFilesEnvRun) }

// ValidateScope 与 Validate 相同，secretScope 为 files_only 时疑似密钥只检测文件内容（租户镜像策略 secret_scan_scope，第 52 项）。
func (s CustomImageSpec) ValidateScope(secretScope string) []SpecViolation {
	envAndRun := secretScope != SecretScanFilesOnly
	var v []SpecViolation
	add := func(field, format string, args ...any) {
		v = append(v, SpecViolation{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	if s.Version != CustomImageSpecVersion {
		add("version", "must be %d", CustomImageSpecVersion)
	}
	checkPackages := func(field string, list []string, limit int, pattern *regexp.Regexp, rule string) {
		if len(list) > limit {
			add(field, "at most %d entries", limit)
		}
		seen := map[string]bool{}
		for i, p := range list {
			f := fmt.Sprintf("%s[%d]", field, i)
			switch {
			case len(p) > maxPackageLength || !pattern.MatchString(p):
				add(f, "%s", rule)
			case seen[p]:
				add(f, "duplicate entry")
			}
			seen[p] = true
		}
	}
	checkPackages("apt", s.Apt, maxAptPackages, aptPattern, "must be a Debian package name, optionally with =version")
	checkPackages("npm", s.Npm, maxNpmPackages, npmPattern, "must be name@version or @scope/name@version")
	checkPackages("pip", s.Pip, maxPipPackages, pipPattern, "must be a package name, optionally with [extras] and ==version")

	if len(s.Env) > maxEnvVars {
		add("env", "at most %d variables", maxEnvVars)
	}
	for _, k := range sortedKeys(s.Env) {
		f, val := "env."+k, s.Env[k]
		switch {
		case !imageEnvNamePattern.MatchString(k):
			add(f, "name must match [A-Z_][A-Z0-9_]*")
		case envReserved(k):
			add(f, "variable is reserved by the platform")
		case len(val) > maxEnvValueBytes:
			add(f, "value must be at most %d bytes", maxEnvValueBytes)
		case !utf8.ValidString(val) || strings.ContainsRune(val, 0):
			add(f, "value must be valid UTF-8 without NUL")
		case envAndRun && LooksLikeSecret(val):
			add(f, "value looks like a secret; inject secrets at runtime with platform secrets")
		}
	}

	if len(s.PathPrepend) > maxPathPrepend {
		add("path_prepend", "at most %d entries", maxPathPrepend)
	}
	for i, p := range s.PathPrepend {
		f := fmt.Sprintf("path_prepend[%d]", i)
		switch {
		case !validImagePath(p):
			add(f, "must be a clean absolute path")
		case under(p, pathPrependDenied):
			add(f, "must not be in a home, workspace or temporary directory")
		case slices.Contains(s.PathPrepend[:i], p):
			add(f, "duplicate entry")
		}
	}

	if len(s.Files) > maxFiles {
		add("files", "at most %d files", maxFiles)
	}
	total := 0
	for i, file := range s.Files {
		f := fmt.Sprintf("files[%d]", i)
		total += len(file.Content)
		switch {
		case !validImagePath(file.Path):
			add(f+".path", "must be a clean absolute path")
		case under(file.Path, protectedPaths):
			add(f+".path", "must not write a platform component, user entry or mount point")
		case slices.ContainsFunc(s.Files[:i], func(o CustomImageFile) bool { return o.Path == file.Path }):
			add(f+".path", "duplicate path")
		}
		if file.Mode != "" && !fileModePattern.MatchString(file.Mode) {
			add(f+".mode", "must be an octal mode such as 0644 without setuid, setgid or sticky bits")
		}
		switch {
		case !utf8.ValidString(file.Content) || strings.ContainsRune(file.Content, 0):
			add(f+".content", "must be valid UTF-8 text without NUL")
		case LooksLikeSecret(file.Content):
			add(f+".content", "content looks like a secret; inject secrets at runtime with platform secrets")
		}
	}
	if total > maxFilesBytes {
		add("files", "total content must be at most %d bytes", maxFilesBytes)
	}

	if len(s.Run) > maxRunCommands {
		add("run", "at most %d commands", maxRunCommands)
	}
	for i, cmd := range s.Run {
		f := fmt.Sprintf("run[%d]", i)
		switch {
		case strings.TrimSpace(cmd) == "":
			add(f, "must not be empty")
		case len(cmd) > maxRunBytes:
			add(f, "must be at most %d bytes", maxRunBytes)
		case !utf8.ValidString(cmd) || strings.ContainsRune(cmd, 0):
			add(f, "must be valid UTF-8 without NUL")
		case envAndRun && LooksLikeSecret(cmd):
			add(f, "command looks like it contains a secret; private registries are not supported in v1")
		}
	}
	return v
}

func envReserved(name string) bool {
	if imageReservedEnv[name] {
		return true
	}
	for _, p := range imageReservedEnvPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func validImagePath(p string) bool {
	if len(p) > maxImagePathBytes || !imagePathPattern.MatchString(p) || path.Clean(p) != p {
		return false
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// under 报告 p 是否等于 roots 中的某一项或位于其下。
func under(p string, roots []string) bool {
	for _, r := range roots {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// ---------- 渲染 ----------

// ContextFile 是构建上下文中的文件（相对上下文根的路径与八进制模式），由构建的 prepare 步骤写出。
type ContextFile struct {
	Path    string
	Mode    string
	Content string
}

// RenderedImage 是渲染结果：Dockerfile 与构建上下文中的其余文件（files/ 下的规范文件与环境变量脚本）。
type RenderedImage struct {
	Dockerfile string
	// ProfileScript 是写入 ImageProfilePath 的脚本；没有 env 与 path_prepend 时为空。
	ProfileScript string
	Files         []ContextFile
}

// ErrSpecViolations 表示规范没有通过校验，不能渲染。
var ErrSpecViolations = errors.New("custom image spec has violations")

// RenderCustomImage 校验规范并确定性地渲染 Dockerfile（plan 2.2）：相同的规范总是得到逐字节相同的结果。
//
// 顺序：文件与环境变量脚本在前（换源、pip.conf 等配置要先于包安装生效）→ apt → npm → pip → run → 平台封口。
// 平台生成的命令中的包名都经过校验并加单引号；run 以 exec 形式交给 bash（JSON 转义，不经 Dockerfile 变量替换）。
// 封口重新设置 USER 与 ENTRYPOINT：规范没有对应的指令，封口是纵深防御；不设置 WORKDIR / CMD，使镜像配置与
// Runtime 镜像保持一致（重新设置 ENTRYPOINT 会清空继承的 CMD，与 Runtime 镜像相同）。
func RenderCustomImage(spec CustomImageSpec) (RenderedImage, []SpecViolation, error) {
	return RenderCustomImageWith(spec, SecretScanFilesEnvRun)
}

// RenderCustomImageWith 与 RenderCustomImage 相同，按 secretScope 检测疑似密钥（第 52 项）。构建机重新渲染以核对 Dockerfile
// 摘要时使用 files_only（总要检测的范围）：规范已由控制面按租户策略校验，构建机不能因为租户放宽的检测拒绝构建。
func RenderCustomImageWith(spec CustomImageSpec, secretScope string) (RenderedImage, []SpecViolation, error) {
	if v := spec.ValidateScope(secretScope); len(v) > 0 {
		return RenderedImage{}, v, ErrSpecViolations
	}
	s := spec.Normalize()
	var out RenderedImage
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("# Rendered by OpenGent from custom image spec v%d (sha256:%s). Do not edit.", s.Version, s.Hash())
	line("# FROM base is bound to the pinned Runtime image digest at build time.")
	line("FROM base")
	line("USER root")
	if len(s.Files) > 0 {
		for _, f := range s.Files {
			out.Files = append(out.Files, ContextFile{Path: "files" + f.Path, Mode: f.Mode, Content: f.Content})
		}
		line("COPY files/ /")
	}
	if script := profileScript(s); script != "" {
		out.ProfileScript = script
		out.Files = append(out.Files, ContextFile{Path: "opengent-image.sh", Mode: defaultFileMode, Content: script})
		line("COPY opengent-image.sh %s", ImageProfilePath)
	}
	const aptInstall = "apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends"
	const aptClean = "rm -rf /var/lib/apt/lists/*"
	if len(s.Apt) > 0 {
		line("RUN %s %s && %s", aptInstall, quoteAll(s.Apt), aptClean)
	}
	if len(s.Npm) > 0 {
		line("RUN npm install -g %s && npm cache clean --force", quoteAll(s.Npm))
	}
	if len(s.Pip) > 0 {
		// Debian 13 的系统 Python 受 PEP 668 保护，需要 --break-system-packages。
		line("RUN %s python3-pip && %s && pip install --break-system-packages --no-cache-dir %s", aptInstall, aptClean, quoteAll(s.Pip))
	}
	for _, cmd := range s.Run {
		line("RUN %s", execForm("/bin/bash", "-eo", "pipefail", "-c", cmd))
	}
	line("# OpenGent platform seal (not editable).")
	line("USER root")
	line("ENTRYPOINT %s", imageEntrypoint)
	out.Dockerfile = b.String()
	return out, nil, nil
}

// profileScript 生成登录 shell 读取的环境变量脚本：og-init 以固定环境启动进程，镜像 ENV 不会传给 Agent 与终端，
// T3 从登录 shell 取 PATH（plan 2.2）。平台的包装脚本目录始终在 PATH 最前面，规范的目录不能覆盖它们（R8）。
func profileScript(s CustomImageSpec) string {
	if len(s.Env) == 0 && len(s.PathPrepend) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Generated by OpenGent from the custom image spec. Do not edit.\n")
	for _, k := range sortedKeys(s.Env) {
		fmt.Fprintf(&b, "export %s=%s\n", k, shellQuote(s.Env[k]))
	}
	if len(s.PathPrepend) > 0 {
		fmt.Fprintf(&b, "export PATH=\"/opt/opengent/bin:%s:$PATH\"\n", strings.Join(s.PathPrepend, ":"))
	}
	return b.String()
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func quoteAll(list []string) string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = shellQuote(s)
	}
	return strings.Join(out, " ")
}

// execForm 返回 Dockerfile exec 形式的 JSON 数组（不做 HTML 转义，便于阅读）。
func execForm(args ...string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(a) // 字符串，不会失败
		parts[i] = strings.TrimSuffix(buf.String(), "\n")
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
