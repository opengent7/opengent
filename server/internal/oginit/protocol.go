package oginit

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	OpStartRuntime       = "start_runtime"
	OpIssuePairing       = "issue_pairing"
	OpRevokeSessions     = "revoke_sessions"
	OpStatus             = "status"
	OpSelfCheck          = "selfcheck"
	OpIssueReaderSession = "issue_reader_session"
	OpNextScheduledRun   = "next_scheduled_run"
	OpSyncCapabilities   = "sync_capabilities"
	OpIssueDrainSession  = "issue_drain_session"
	OpIssueAdminSession  = "issue_admin_session"
	OpDrainState         = "drain_state"
	OpCapabilityBaseline = "capability_baseline"

	DrainAcquire        = "acquire"
	DrainRollback       = "rollback"
	DrainPrepareRelease = "prepare_release"
	DrainCommitRelease  = "commit_release"
	OpStopRuntime       = "stop_runtime"
	OpPackVolumes       = "pack_volumes"
	OpUnpackVolumes     = "unpack_volumes"
	OpInstallACP        = "install_acp"
	OpInstallCLI        = "install_cli"
	OpListCLIOverrides  = "list_cli_overrides"
	OpStartIDE          = "start_ide"
	OpSyncModels        = "sync_models"
	OpSyncPersonalLogin = "sync_personal_login"
	OpLogs              = "logs"
	OpRunVerify         = "run_verify"
	MaxRequestBytes     = 256 << 20
)

// 与 t3code providerConfigReload.ts 约定；T3 只比内容变化，0700 目录权限本身即鉴权。
const ProviderReloadFile = "opengent/provider-config-reload"

var ReaderScopes = []string{"orchestration:read"}

// 仅防未认证回环调用排空（成员本就同 uid 控制 T3，故共享 environment:maintain）。
var DrainScopes = []string{"environment:maintain"}

// 仅由 og-init 签发给 runtime-agent 的回环管理令牌（成员、分享、受控访问与 MCP 会话均不含 access:write）。
var AdminScopes = []string{"access:write"}

var BreakGlassAllowedScopes = []string{"orchestration:read", "filesystem:read"}

var breakGlassLabel = regexp.MustCompile(`^opengent-break-glass-bkg_[a-z0-9]{26}$`)

func ValidBreakGlassPairing(scopes []string, label string) error {
	if !breakGlassLabel.MatchString(label) {
		return fmt.Errorf("invalid break-glass label %q", label)
	}
	if len(scopes) == 0 {
		return errors.New("break-glass pairing needs at least one scope")
	}
	for _, s := range scopes {
		ok := false
		for _, a := range BreakGlassAllowedScopes {
			ok = ok || s == a
		}
		if !ok {
			return fmt.Errorf("scope %q is not allowed for break-glass access", s)
		}
	}
	return nil
}

// 平台成员固定权限：去掉 relay:read，不含 access:* 与 relay:*；调用方不可覆盖。
var MemberScopes = []string{
	"orchestration:read", "orchestration:operate", "settings:write", "providers:manage",
	"environment:maintain", "preview:operate", "diagnostics:read", "terminal:read",
	"terminal:operate", "source-control:write", "filesystem:read", "filesystem:write",
}

// 存放密钥文件的 tmpfs 目录（agent 所有、0700、noexec，由执行目标挂载）。
const SecretsDir = "/run/opengent/secrets" //nolint:gosec // 目录路径，不是凭据

type Request struct {
	Op      string            `json:"op"`
	Env     map[string]string `json:"env,omitempty"`
	Files   []File            `json:"files,omitempty"`
	Secrets []SecretFile      `json:"secrets,omitempty"`
	// capsync.Plan JSON（不含密钥值），交 agent 子进程执行。
	Capabilities json.RawMessage `json:"capabilities,omitempty"`
	// 快照格式：2 为未压缩 tar 流，其余为 tar + zstd。
	Format  int           `json:"format,omitempty"`
	Scopes  []string      `json:"scopes,omitempty"`
	Label   string        `json:"label,omitempty"`
	ACP     []ACPInstall  `json:"acp,omitempty"`
	CLI     []ACPInstall  `json:"cli,omitempty"`
	SyncCLI bool          `json:"sync_cli,omitempty"`
	IDE     *IDEOptions   `json:"ide,omitempty"`
	Tail    int           `json:"tail,omitempty"`
	RunOpID string        `json:"run_op_id,omitempty"`
	Drain   *DrainCommand `json:"drain,omitempty"`
	// 非敏感能力热同步基线，仅存内存不落盘。
	CapabilityBaseline json.RawMessage `json:"capability_baseline,omitempty"`
	// T3Code 只读 ManagedPolicyDocument（零密钥），由 og-init 原子写入只读策略路径（D-131）。
	ManagedPolicy json.RawMessage `json:"managed_policy,omitempty"`
	// 经平台与租户 D-129 双层开关同时放行的个人订阅登录驱动白名单，仅对命中的驱动跳过订阅凭据清理。
	PersonalLoginDrivers []string `json:"personal_login_drivers,omitempty"`
	// 内存保留型唤醒（如 E2B pause/resume）允许在配置摘要未变且 T3 存活时复用热进程免冷重启。
	AllowWarm bool           `json:"allow_warm,omitempty"`
	Verify    *VerifyRequest `json:"verify,omitempty"`
}

type DrainCommand struct {
	Action  string `json:"action"`
	Holder  string `json:"holder,omitempty"`
	RunOpID string `json:"run_op_id,omitempty"`
}

type DrainState struct {
	RuntimeRunning bool   `json:"runtime_running"`
	StillHeld      bool   `json:"still_held,omitempty"`
	RunOpID        string `json:"run_op_id,omitempty"`
	// DrainAcquire 返回 true 表示调用方此前已持有该轮次排空权；复核失败时绝不能用 DrainRollback 撤销既有门闸。
	AlreadyHeld bool `json:"already_held,omitempty"`
}

const snapshotFormatRaw = 2

type SecretFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

var secretFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func ValidateSecrets(files []SecretFile) error {
	if len(files) > 50 {
		return errors.New("too many secrets")
	}
	seen := map[string]bool{}
	for _, f := range files {
		if !secretFileName.MatchString(f.Name) || seen[f.Name] {
			return fmt.Errorf("invalid or duplicate secret file name %q", f.Name)
		}
		seen[f.Name] = true
		if len(f.Content) > 64<<10 {
			return fmt.Errorf("secret %q is too large", f.Name)
		}
	}
	return nil
}

const EnvironmentIDFilePath = ".t3/userdata/environment-id"

type File struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Mode      uint32 `json:"mode,omitempty"`
	Delete    bool   `json:"delete,omitempty"`
	MergeJSON bool   `json:"merge_json,omitempty"`
	// MergeJSON only: repairs stale model selections without writing ModelLists into T3 settings.
	ModelLists map[string][]string `json:"model_lists,omitempty"`
}

type ConfigureTimings struct {
	ACPInstallMS   *int64 `json:"acp_install_ms,omitempty"`
	CLIOverrideMS  *int64 `json:"cli_override_ms,omitempty"`
	ScrubMS        *int64 `json:"scrub_ms,omitempty"`
	FilesSecretsMS *int64 `json:"files_secrets_ms,omitempty"`
	CapSyncMS      *int64 `json:"cap_sync_ms,omitempty"`
	StartRuntimeMS *int64 `json:"start_runtime_ms,omitempty"`
	TotalMS        *int64 `json:"total_ms,omitempty"`
}

func MSPtr(d time.Duration) *int64 {
	v := max(d.Milliseconds(), 0)
	return &v
}

type Response struct {
	OK                    bool               `json:"ok"`
	Error                 string             `json:"error,omitempty"`
	Stale                 bool               `json:"stale,omitempty"`
	Pairing               *Pairing           `json:"pairing,omitempty"`
	Revoked               int                `json:"revoked,omitempty"`
	Warnings              []string           `json:"warnings,omitempty"`
	Removed               []string           `json:"removed,omitempty"`
	ScrubbedSubscriptions []string           `json:"scrubbed_subscriptions,omitempty"`
	Status                *Status            `json:"status,omitempty"`
	Checks                []Check            `json:"checks,omitempty"`
	Token                 string             `json:"token,omitempty"`
	NextScheduledRun      *time.Time         `json:"next_scheduled_run,omitempty"`
	ACP                   []ACPInstallResult `json:"acp,omitempty"`
	CLI                   []ACPInstallResult `json:"cli,omitempty"`
	InstalledCLIOverrides []string           `json:"installed_cli_overrides,omitempty"`
	IDE                   *IDEStatus         `json:"ide,omitempty"`
	Logs                  *LogTail           `json:"logs,omitempty"`
	Drain                 *DrainState        `json:"drain,omitempty"`
	CapabilityBaseline    json.RawMessage    `json:"capability_baseline,omitempty"`
	Warm                  bool               `json:"warm,omitempty"`
	Verify                *VerifyResult      `json:"verify,omitempty"`
	Timings               *ConfigureTimings  `json:"timings,omitempty"`
}

type LogTail struct {
	Lines     []string `json:"lines"`
	Truncated bool     `json:"truncated"`
}

// 仅含警告与移除条目名，严禁包含配置值或密钥。
type CapabilityReport struct {
	Warnings []string `json:"warnings,omitempty"`
	Removed  []string `json:"removed,omitempty"`
}

type Pairing struct {
	ID         string   `json:"id"`
	Credential string   `json:"credential"`
	Scopes     []string `json:"scopes"`
	ExpiresAt  string   `json:"expiresAt"`
}

const RestoreProtocolStagedV1 = "staged-v1"

type Status struct {
	RestoreProtocol string `json:"restore_protocol,omitempty"`
	RuntimeRunning  bool   `json:"runtime_running"`
	Restarts        int    `json:"restarts"`
	RunRestarts     int    `json:"run_restarts,omitempty"`
	LastExitCode    *int   `json:"last_exit_code,omitempty"`
	RunOpID         string `json:"run_op_id,omitempty"`
	ManagedPolicy   bool   `json:"managed_policy,omitempty"`
}

var envKey = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

// 禁止注入会改变动态链接、解释器加载或进程身份的环境变量。
var deniedEnv = map[string]bool{
	"HOME": true, "USER": true, "PATH": true, "SHELL": true, "T3CODE_HOME": true,
	"NODE_OPTIONS": true, "NODE_PATH": true, "PYTHONPATH": true, "PYTHONSTARTUP": true, "BASH_ENV": true, "ENV": true,
}

func ValidateEnv(env map[string]string) error {
	if len(env) > 256 {
		return errors.New("too many environment variables")
	}
	for k, v := range env {
		if !envKey.MatchString(k) || deniedEnv[k] || strings.HasPrefix(k, "LD_") || strings.HasPrefix(k, "DYLD_") {
			return fmt.Errorf("environment variable %q is not allowed", k)
		}
		if strings.ContainsRune(v, 0) || len(v) > 64*1024 {
			return fmt.Errorf("environment variable %q has an invalid value", k)
		}
	}
	return nil
}

// 须与 runtimeagent.T3SettingsPath 保持一致。
const T3SettingsFile = t3StateDir + "/settings.json"

// 校验 sync_models 补丁仅修改 T3 设置文件的 providerInstances，不改动成员其他设置。
func ValidModelSettingsFiles(files []File) error {
	if err := ValidateFiles(files); err != nil {
		return err
	}
	if len(files) != 1 || path.Clean(files[0].Path) != T3SettingsFile || !files[0].MergeJSON {
		return errors.New("sync_models accepts exactly one merged T3 settings file")
	}
	var patch map[string]json.RawMessage
	if err := json.Unmarshal([]byte(files[0].Content), &patch); err != nil || patch == nil {
		return errors.New("sync_models settings patch is not a JSON object")
	}
	for key := range patch {
		if key != "providerInstances" {
			return fmt.Errorf("sync_models cannot change the T3 setting %q", key)
		}
	}
	return nil
}

func ValidateFiles(files []File) error {
	if len(files) > 64 {
		return errors.New("too many files")
	}
	for _, f := range files {
		p := path.Clean(f.Path)
		if f.Path == "" || path.IsAbs(f.Path) || p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsRune(f.Path, 0) {
			return fmt.Errorf("file path %q must stay inside the home directory", f.Path)
		}
		if len(f.Content) > 1<<20 {
			return fmt.Errorf("file %q is too large", f.Path)
		}
		if f.Delete && f.MergeJSON {
			return fmt.Errorf("file %q cannot be deleted and merged", f.Path)
		}
		if len(f.ModelLists) > 0 && (!f.MergeJSON || f.Delete) {
			return fmt.Errorf("file %q model lists require a merged JSON file", f.Path)
		}
		if f.Delete && f.Content != "" {
			return fmt.Errorf("file %q delete request cannot include content", f.Path)
		}
		if f.Mode&^0o777 != 0 {
			return fmt.Errorf("file %q has an invalid mode", f.Path)
		}
	}
	return nil
}
