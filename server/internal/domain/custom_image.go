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

const CustomImageActive = "active"

// 租户公用镜像免审批；项目自用镜像修订须租户管理员审批后发布。
const (
	ApprovalNotRequired = "not_required"
	ApprovalPending     = "pending"
	ApprovalApproved    = "approved"
	ApprovalRejected    = "rejected"
)

const (
	BuildQueued     = "queued"
	BuildPreparing  = "preparing"
	BuildBuilding   = "building"
	BuildScanning   = "scanning"
	BuildPublishing = "publishing"
	BuildVerifying  = "verifying"
	BuildSucceeded  = "succeeded"
	BuildFailed     = "failed"
	BuildRejected   = "rejected"
	BuildCancelled  = "cancelled"
	BuildPruned     = "pruned"
)

const (
	BuildTriggerManual           = "manual"
	BuildTriggerRevision         = "revision"
	BuildTriggerRuntimePublished = "runtime_published"
	BuildTriggerRuntimeBlocked   = "runtime_blocked"
	BuildTriggerRescan           = "rescan"
)

const (
	PlatformAMD64 = "linux/amd64"
	PlatformARM64 = "linux/arm64"
)

func ValidBuildStatus(status string) bool {
	switch status {
	case BuildQueued, BuildPreparing, BuildBuilding, BuildScanning, BuildPublishing, BuildVerifying, BuildBuilt,
		BuildSucceeded, BuildFailed, BuildRejected, BuildCancelled, BuildPruned:
		return true
	}
	return false
}

// 状态集合须与迁移中的部分唯一索引保持一致。
func BuildInProgress(status string) bool {
	switch status {
	case BuildQueued, BuildPreparing, BuildBuilding, BuildScanning, BuildPublishing, BuildVerifying:
		return true
	}
	return false
}

var customImageKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// 约束 key 可安全用作仓库路径段。
func ValidCustomImageKey(key string) bool { return customImageKeyPattern.MatchString(key) }

var ErrRevisionNotPending = errors.New("revision is not pending approval")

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

func ReviewRevision(current string, approve bool) (string, error) {
	if current != ApprovalPending {
		return current, ErrRevisionNotPending
	}
	if approve {
		return ApprovalApproved, nil
	}
	return ApprovalRejected, nil
}

func RevisionPublishable(approval string) bool {
	return approval == ApprovalNotRequired || approval == ApprovalApproved
}

// 待审批修订可提前构建，供审批人查看扫描结果。
func RevisionBuildable(approval string) bool { return approval != ApprovalRejected }

type ImagePolicy struct {
	RequireProjectApproval bool `json:"require_project_approval"`
	// 仅阻断新增层漏洞；受平台下限约束。
	ScanBlockSeverity string `json:"scan_block_severity"`
	ScanBlockUnfixed  bool   `json:"scan_block_unfixed"`
	AllowScanWaiver   bool   `json:"allow_scan_waiver"`

	BuildBeforeApproval            bool   `json:"build_before_approval"`
	SecretScanScope                string `json:"secret_scan_scope"`
	VerificationMode               string `json:"verification_mode"`
	RequireTenantImageVerification bool   `json:"require_tenant_image_verification"`
	BlockedRuntimeAction           string `json:"blocked_runtime_action"`
	BlockedRuntimeGraceHours       int    `json:"blocked_runtime_grace_hours"`
	UpgradeWhenImageNotReady       string `json:"upgrade_when_image_not_ready"`
	RevisionRollout                string `json:"revision_rollout"`
}

func DefaultImagePolicy() ImagePolicy {
	return ImagePolicy{
		RequireProjectApproval: true, ScanBlockSeverity: SeverityCritical, AllowScanWaiver: true,
		BuildBeforeApproval: true, SecretScanScope: SecretScanFilesEnvRun, VerificationMode: VerificationModeFirstBuild,
		BlockedRuntimeAction: BlockedRuntimeFallback, BlockedRuntimeGraceHours: DefaultBlockedRuntimeGraceHours,
		UpgradeWhenImageNotReady: UpgradeImageNotReadyError, RevisionRollout: RevisionRolloutOnNextStart,
	}
}

var ErrInvalidImagePolicy = errors.New("invalid image policy")

// 忽略未知键以兼容滚动升级与回退，切勿改为严格解码。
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

type ImageBuildSettings struct {
	MaxConcurrentPerTenant int      `json:"max_concurrent_per_tenant"`
	BuildTimeoutMinutes    int      `json:"build_timeout_minutes"`
	TotalTimeoutMinutes    int      `json:"total_timeout_minutes"`
	CPUCores               int      `json:"cpu_cores"`
	MemoryGiB              int      `json:"memory_gib"`
	DiskGiB                int      `json:"disk_gib"`
	MaxAddedGiB            int      `json:"max_added_gib"`
	LogMiB                 int      `json:"log_mib"`
	LogRetentionDays       int      `json:"log_retention_days"`
	Platforms              []string `json:"platforms"`
	AllowScanWaiver        bool     `json:"allow_scan_waiver"`
	ScanMinBlockSeverity   string   `json:"scan_min_block_severity"`
	ScanBlockUnfixed       bool     `json:"scan_block_unfixed"`

	VerificationMinMode         string      `json:"verification_min_mode"`
	AllowBlockedRuntimeStay     bool        `json:"allow_blocked_runtime_stay"`
	BlockedRuntimeMaxGraceHours int         `json:"blocked_runtime_max_grace_hours"`
	SuperAdminTenantImageAccess string      `json:"super_admin_tenant_image_access"`
	AuditRegistryTokens         bool        `json:"audit_registry_tokens"`
	NotifyExistingK8sWarnings   bool        `json:"notify_existing_k8s_warnings"`
	NodeImageGC                 NodeImageGC `json:"node_image_gc"`
}

func DefaultImageBuildSettings() ImageBuildSettings {
	return ImageBuildSettings{
		MaxConcurrentPerTenant: 1, BuildTimeoutMinutes: 30, TotalTimeoutMinutes: 45,
		CPUCores: 2, MemoryGiB: 4, DiskGiB: 20, MaxAddedGiB: 4, LogMiB: 10, LogRetentionDays: 30,
		Platforms: []string{PlatformAMD64}, AllowScanWaiver: true, ScanMinBlockSeverity: SeverityCritical,
		VerificationMinMode: VerificationModeFirstBuild, BlockedRuntimeMaxGraceHours: DefaultBlockedRuntimeGraceHours,
		SuperAdminTenantImageAccess: SuperAdminImageAccessFull, NodeImageGC: DefaultNodeImageGC(),
	}
}

var ErrInvalidImageBuildSettings = errors.New("invalid image build settings")

// 在默认值上叠加并忽略未知键，保证滚动升级与回退兼容。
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

const (
	CustomImageSpecVersion   = 1
	CustomImageSpecVersionV2 = 2
)

type CustomImageSpec struct {
	Version int `json:"version"`
	// 仅 version=2 允许设置；nil 表示默认完整版 Runtime，非 nil 空切片表示 0 Provider 最小底座 base（D-143）。
	Providers   *[]string         `json:"providers,omitempty"`
	Apt         []string          `json:"apt,omitempty"`
	Npm         []string          `json:"npm,omitempty"`
	Pip         []string          `json:"pip,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	PathPrepend []string          `json:"path_prepend,omitempty"`
	Files       []CustomImageFile `json:"files,omitempty"`
	Run         []string          `json:"run,omitempty"`
}

// SelectedProviders 返回规范化后的内置 Provider CLI 集合；ok=false 表示未自定义（使用默认完整版）。
// 若持久化规范中的 providers 含非法条目则返回错误，避免静默降级为 0-Provider 底座（D-143）。
func (s CustomImageSpec) SelectedProviders() ([]string, bool, error) {
	if s.Providers == nil {
		return nil, false, nil
	}
	norm, err := NormalizeSelectedRuntimeCLIs(*s.Providers)
	if err != nil {
		return nil, true, err
	}
	return norm, true, nil
}

// VariantKey 返回该规范对应的 Runtime 变体键；未自定义 providers 或非法时返回空串。
func (s CustomImageSpec) VariantKey() string {
	sel, ok, err := s.SelectedProviders()
	if !ok || err != nil {
		return ""
	}
	return RuntimeVariantKey(sel)
}

type CustomImageFile struct {
	Path    string `json:"path"`
	Mode    string `json:"mode,omitempty"`
	Content string `json:"content"`
}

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
	ImageProfilePath  = "/etc/profile.d/50-opengent-image.sh"
	// 须与 runtime/Dockerfile 的 ENTRYPOINT 一致；末尾重设以防被规范覆盖。
	imageEntrypoint = `["tini", "--", "/opt/opengent/runtime/og-init"]`
)

var (
	aptPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*(=[A-Za-z0-9.+~:-]+)?$`)
	// 仅接受精确版本或标签，拒绝范围、git、URL 与本地路径。
	npmPattern = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*@[A-Za-z0-9][A-Za-z0-9.+_-]*$`)
	// 仅接受包名/extra/==version，拒绝 URL、路径与 -- 参数。
	pipPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?(\[[A-Za-z0-9._-]+(,[A-Za-z0-9._-]+)*\])?(==[A-Za-z0-9.+!_-]+)?$`)
	// 仅限大写以匹配保留名比较，其余规则与 og-init 一致。
	imageEnvNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	// 仅允许无需 Dockerfile/shell 转义的安全字符（禁 $、空格、引号、冒号）。
	imagePathPattern = regexp.MustCompile(`^(/[A-Za-z0-9._@+=,-]+)+$`)
	fileModePattern  = regexp.MustCompile(`^0?[0-7]{3}$`)
)

// 禁止覆盖进程/链接加载（同 og-init deniedEnv）、出站代理证书及模型凭据代换依赖变量。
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

var protectedPaths = []string{
	"/opt/opengent", "/opt/t3", "/opt/code-server", "/usr/local/bin", "/usr/local/lib/node_modules",
	"/usr/bin/tini", "/usr/bin/envd", "/etc/qwen-code", "/etc/t3code", "/etc/ld.so.preload",
	"/etc/passwd", "/etc/group", "/etc/shadow", "/etc/gshadow", "/etc/sudoers", "/etc/sudoers.d",
	"/etc/hosts", "/etc/hostname", "/etc/resolv.conf", ImageProfilePath,
	"/home", "/workspace", "/tmp", "/run", "/var/lib/opengent-runtime", "/proc", "/sys", "/dev",
}

// 禁止将成员可写目录前置到 PATH，防止命令劫持。
var pathPrependDenied = []string{"/home", "/root", "/workspace", "/tmp", "/var/tmp", "/run", "/dev"}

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

func LooksLikeSecret(s string) bool {
	for _, p := range secretPatterns {
		if p.MatchString(s) {
			return true
		}
	}
	return false
}

type SpecViolation struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

var ErrInvalidCustomImageSpec = errors.New("invalid custom image spec")

// 读取已存修订也必须严格拒绝未知键（演进靠 version），防止构建缺项或审批漏看指令。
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

func (s CustomImageSpec) Normalize() CustomImageSpec {
	out := s
	if s.Providers != nil {
		if norm, err := NormalizeSelectedRuntimeCLIs(*s.Providers); err == nil {
			out.Providers = &norm
		} else {
			cp := slices.Clone(*s.Providers)
			if cp == nil {
				cp = []string{}
			}
			out.Providers = &cp
		}
	}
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

func (s CustomImageSpec) CanonicalJSON() []byte {
	b, _ := json.Marshal(s.Normalize())
	return b
}

func (s CustomImageSpec) Hash() string {
	sum := sha256.Sum256(s.CanonicalJSON())
	return hex.EncodeToString(sum[:])
}

func (s CustomImageSpec) Validate() []SpecViolation { return s.ValidateScope(SecretScanFilesEnvRun) }

func (s CustomImageSpec) ValidateScope(secretScope string) []SpecViolation {
	envAndRun := secretScope != SecretScanFilesOnly
	var v []SpecViolation
	add := func(field, format string, args ...any) {
		v = append(v, SpecViolation{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	if s.Version != CustomImageSpecVersion && s.Version != CustomImageSpecVersionV2 {
		add("version", "must be %d or %d", CustomImageSpecVersion, CustomImageSpecVersionV2)
	}
	if s.Providers != nil {
		if s.Version == CustomImageSpecVersion {
			add("providers", "providers selection requires spec version %d", CustomImageSpecVersionV2)
		} else {
			allowed := SelectableRuntimeCLIs()
			seen := map[string]bool{}
			for i, raw := range *s.Providers {
				f := fmt.Sprintf("providers[%d]", i)
				p := strings.TrimSpace(raw)
				switch {
				case p == "" || !slices.Contains(allowed, p):
					add(f, "must be one of %s", strings.Join(allowed, ", "))
				case seen[p]:
					add(f, "duplicate entry")
				}
				seen[p] = true
			}
		}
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

type ContextFile struct {
	Path    string
	Mode    string
	Content string
}

type RenderedImage struct {
	Dockerfile    string
	ProfileScript string
	Files         []ContextFile
}

var ErrSpecViolations = errors.New("custom image spec has violations")

// 顺序不可打乱：先写文件与 profile（供换源/pip.conf 生效），再执行 apt/npm/pip/run（exec 形式防 Dockerfile 变量替换），
// 末尾重设 USER 与 ENTRYPOINT 封口（重设 ENTRYPOINT 会清空继承的 CMD，与 Runtime 一致）。
func RenderCustomImage(spec CustomImageSpec) (RenderedImage, []SpecViolation, error) {
	return RenderCustomImageWith(spec, SecretScanFilesEnvRun)
}

// 构建机核对 Dockerfile 摘要时用 files_only，避免误拒租户放宽检测的规范。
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

// og-init 不透传镜像 ENV，T3 从登录 shell 取 PATH；/opt/opengent/bin 须置最前防覆盖。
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

func execForm(args ...string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(a)
		parts[i] = strings.TrimSuffix(buf.String(), "\n")
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
