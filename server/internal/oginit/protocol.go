// Package oginit 是实例内 init 进程 og-init 的逻辑（需求文档 §7.3；布局见 docs/design/plan-execution-runtime.md 第 2 节）。
//
// og-init 在 tini 之后以 root 运行，只保留 CAP_SETUID / CAP_SETGID：以 og-runtime 身份启动 Runtime Agent，
// 以 agent 身份启动 T3 Runtime，并通过本地套接字 init.sock 只向 Runtime Agent 开放固定的几个操作：
//   - start_runtime：写入 agent 家目录下的配置文件与 tmpfs 中的密钥文件（SecretsDir），并（重新）启动 T3 Runtime，
//     密钥只经环境变量与 tmpfs 文件传给 T3，不写入持久卷；
//   - issue_pairing：以 agent 身份执行 `t3 auth pairing create`，签发固定权限范围的一次性配对凭据（D-010）；带 Scopes
//     与 Label 时签发受控访问（Break-glass）的只读凭据，范围只能取 BreakGlassAllowedScopes；
//   - revoke_sessions：吊销全部 T3 会话；带 Label 时只吊销该受控访问授权的会话；
//   - issue_reader_session：以 agent 身份签发只有 orchestration:read 的 T3 会话，供 Runtime Agent 读取编排状态判定活跃度；
//   - issue_drain_session：以 agent 身份签发只有 environment:maintain 的短期 T3 会话，供 Runtime Agent 在停止前排空 T3；
//   - install_acp：以 agent 身份把 ACP Agent 的固定制品安装到持久卷（校验 integrity / sha256，M6 A2）；
//   - start_ide：以 agent 身份在回环端口按需启动 code-server（M6 C17），空闲 30 分钟后自动退出，重复调用幂等；
//   - status：查询 T3 Runtime 是否在运行；
//   - logs：读取实例系统日志缓冲（og-init、Runtime Agent 与 T3 写到标准输出的行，见 LogRing）；
//   - stop_runtime / pack_volumes / unpack_volumes：快照（M2 S3）——停止 T3 后以 agent 身份打包或恢复持久卷，明文只在
//     init.sock 上以分帧的流交给 Runtime Agent 加密上传（见 stream.go）。
//
// sync_capabilities 成功后还会以 agent 身份写入 T3 home 下的 ProviderReloadFile，T3（平台模式）据此在 Provider 会话
// 空闲时重建会话，让新回合加载新的 Skill、MCP 与插件配置（M3 R13）。
//
// sync_models 只把 T3 设置中的 providerInstances（模型列表）合并写入设置文件，不重启 T3：T3 监视设置文件，重新读取后把
// 新的模型列表推送给已连接的客户端（模型网关路由组变更的热更新，plan-model-gateway-plugins §7 阶段 4）。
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

// 操作名。
const (
	// OpStartRuntime 写入平台配置并启动或重启 T3 Runtime。
	OpStartRuntime = "start_runtime"
	// OpIssuePairing 签发成员或受控访问的一次性配对凭据。
	OpIssuePairing = "issue_pairing"
	// OpRevokeSessions 吊销全部会话或指定受控访问标签的会话。
	OpRevokeSessions = "revoke_sessions"
	// OpStatus 查询运行状态和支持的快照恢复协议。
	OpStatus = "status"
	// OpSelfCheck 返回不含凭据的实例诊断结果。
	OpSelfCheck = "selfcheck"
	// OpIssueReaderSession 签发只读的 T3 会话（ReaderScopes），供 Runtime Agent 读取编排状态（需求文档 §5.3.1 条件 2）。
	OpIssueReaderSession = "issue_reader_session"
	// OpNextScheduledRun 查询 T3 定时任务的最早下次运行时间（M6 J），供平台在到期前唤醒休眠的实例。
	OpNextScheduledRun = "next_scheduled_run"
	// OpSyncCapabilities 同步 Skill、MCP 与 Agent 插件，不重启 T3 Runtime（M1b S2）。
	OpSyncCapabilities = "sync_capabilities"
	// OpIssueDrainSession 签发只有 DrainScopes 的短期 T3 会话，供 Runtime Agent 在休眠 / 停止前排空 T3（M3 R6）。
	OpIssueDrainSession = "issue_drain_session"
	// OpDrainState 维护跨 runtime-agent 重启保留的 T3 启动轮次与条件排空持有者状态（D-126）。
	OpDrainState = "drain_state"
	// OpCapabilityBaseline 返回 og-init 内存中保存的最近一次 T3 启动能力基线（仅含哈希摘要与非敏感字段，供 runtime-agent 单独重启后恢复热同步，D-126）。
	OpCapabilityBaseline = "capability_baseline"

	// DrainAcquire / DrainRollback / DrainPrepareRelease / DrainCommitRelease 是 OpDrainState 的原子状态机动作。
	DrainAcquire        = "acquire"
	DrainRollback       = "rollback"
	DrainPrepareRelease = "prepare_release"
	DrainCommitRelease  = "commit_release"
	// OpStopRuntime 停止 T3 Runtime（容器继续运行），快照打包前使用（M2 S3）。
	OpStopRuntime = "stop_runtime"
	// OpPackVolumes 以 agent 身份把 /home/agent 与 /workspace 打包为 tar + zstd，以分帧的流返回（T3 必须已停止）。
	OpPackVolumes = "pack_volumes"
	// OpUnpackVolumes 以 agent 身份把请求行之后的分帧流解包到 /home/agent 与 /workspace（T3 必须未运行）。
	OpUnpackVolumes = "unpack_volumes"
	// OpInstallACP 以 agent 身份安装 ACP Agent 的固定制品（install-acp 子命令，M6 A2，D-074），返回每个 Agent 的结果。
	// Runtime Agent 在 start_runtime 之前调用，只把安装成功的 Agent 写入 T3 设置；Env 中只有代理变量会被使用。
	OpInstallACP = "install_acp"
	// OpStartIDE 以 agent 身份在 127.0.0.1:IDEPort 启动 code-server（M6 C17）；已在运行时只刷新空闲计时，设置变化时重启。
	// 默认只使用 Env 中的代理变量；IDE.InheritEnv 时使用 Env 的全部变量（T3 的环境，T3CODE_ 变量除外）。
	OpStartIDE = "start_ide"
	// OpSyncModels 把运行中实例的模型列表（T3 设置的 providerInstances）合并写入设置文件，不重启 T3（ValidModelSettingsFiles）。
	OpSyncModels = "sync_models"
	// OpLogs 返回实例系统日志缓冲（LogRing）中最近的行（`GET /instances/{id}/logs`）；Tail 为行数。
	OpLogs = "logs"
	// MaxRequestBytes 是 init.sock 上一个请求的上限（同步计划中带有 Skill 与插件包）。
	MaxRequestBytes = 256 << 20
)

// ProviderReloadFile 是 T3 home 下的重载信号文件（相对路径，与 t3code `opengent/providerConfigReload.ts` 一致）。
// 内容每次不同（版本 + 时间），T3 只比较内容是否变化；只有 agent 能写 0700 的 T3 home，所以不需要 T3 令牌。
const ProviderReloadFile = "opengent/provider-config-reload"

// ReaderScopes 是 Runtime Agent 读取编排状态所用会话的权限范围：只读，不能操作。
var ReaderScopes = []string{"orchestration:read"}

// DrainScopes 是排空所用会话的权限范围（T3 的 /api/opengent/drain 要求 environment:maintain）。成员会话也带这个范围，
// 但成员本来就以同一用户身份控制 T3 进程，这里只是不让未认证的回环调用排空。
var DrainScopes = []string{"environment:maintain"}

// BreakGlassAllowedScopes 是受控访问（需求文档 §7.3）凭据可以使用的范围：只读查看编排状态与文件。
var BreakGlassAllowedScopes = []string{"orchestration:read", "filesystem:read"}

// breakGlassLabel 是受控访问会话的标签（opengent-break-glass-<授权 ID>），按标签吊销时只匹配这一类。
var breakGlassLabel = regexp.MustCompile(`^opengent-break-glass-bkg_[a-z0-9]{26}$`)

// ValidBreakGlassPairing 校验受控访问凭据的范围与标签。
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

// MemberScopes 是平台为成员签发的固定权限范围：T3 标准客户端权限去掉 relay:read，不含 access:* 与 relay:*
// （需求文档 §7.3）。调用方不能指定其他范围。
var MemberScopes = []string{
	"orchestration:read", "orchestration:operate", "settings:write", "providers:manage",
	"environment:maintain", "preview:operate", "diagnostics:read", "terminal:read",
	"terminal:operate", "source-control:write", "filesystem:read", "filesystem:write",
}

// SecretsDir 是实例内存放密钥文件的 tmpfs（归 agent 所有、0700、noexec，由执行目标挂载；需求文档 §6.5，D-032）。
const SecretsDir = "/run/opengent/secrets" //nolint:gosec // 目录路径，不是凭据

// Request 是 init.sock 上的一个请求（一行 JSON）。
type Request struct {
	Op    string            `json:"op"`
	Env   map[string]string `json:"env,omitempty"`
	Files []File            `json:"files,omitempty"`
	// Secrets 是 start_runtime 时写入 SecretsDir 的全部密钥文件（整体替换，未列出的旧文件删除）。
	Secrets []SecretFile `json:"secrets,omitempty"`
	// Capabilities 是 Skill、MCP 与插件的同步计划（runtimeagent/capsync.Plan，不含密钥的值），由 agent 身份的子进程执行。
	Capabilities json.RawMessage `json:"capabilities,omitempty"`
	// Format 是 pack_volumes / unpack_volumes 的快照格式：2 为未压缩的 tar 流（格式 v2，D-058），其他为 tar + zstd。
	Format int `json:"format,omitempty"`
	// Scopes 与 Label 用于受控访问：issue_pairing 签发只读凭据，revoke_sessions 只吊销该标签的会话。
	Scopes []string `json:"scopes,omitempty"`
	Label  string   `json:"label,omitempty"`
	// ACP 是 install_acp 的安装请求。
	ACP []ACPInstall `json:"acp,omitempty"`
	// IDE 是 start_ide 的设置（租户安全策略，产品负责人 2026-10-24）；nil 为默认（终端只带代理、默认扩展市场）。
	IDE *IDEOptions `json:"ide,omitempty"`
	// Tail 是 logs 读取的行数（≤ LogTailMax，0 为上限）。
	Tail int `json:"tail,omitempty"`
	// RunOpID 是 start_runtime 绑定的平台启动操作 ID，由 og-init 跨 runtime-agent 重启保存（D-126）。
	RunOpID string `json:"run_op_id,omitempty"`
	// Drain 是 drain_state 请求的参数（D-126）。
	Drain *DrainCommand `json:"drain,omitempty"`
	// CapabilityBaseline 是 start_runtime 附带的非敏感能力热同步基线（仅存 og-init 内存，不落盘，D-126）。
	CapabilityBaseline json.RawMessage `json:"capability_baseline,omitempty"`
}

// DrainCommand 是 init.sock 上 OpDrainState 的操作参数（D-126）。
type DrainCommand struct {
	Action  string `json:"action"`
	Holder  string `json:"holder,omitempty"`
	RunOpID string `json:"run_op_id,omitempty"`
}

// DrainState 是 OpDrainState 返回的当前容器排空状态（D-126）。
type DrainState struct {
	RuntimeRunning bool   `json:"runtime_running"`
	StillHeld      bool   `json:"still_held,omitempty"`
	RunOpID        string `json:"run_op_id,omitempty"`
	// AlreadyHeld 在 DrainAcquire 返回时表示调用方在本次请求前已持有该轮次的排空权；
	// 复核失败时绝不能用 DrainRollback 撤销先前已持有的门闸（D-126）。
	AlreadyHeld bool `json:"already_held,omitempty"`
}

// snapshotFormatRaw 是未压缩 tar 流的快照格式（snapshot.FormatV2）。
const snapshotFormatRaw = 2

// SecretFile 是 SecretsDir 下的一个密钥文件（权限 0400）。
type SecretFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

var secretFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// ValidateSecrets 校验密钥文件：文件名不含路径，数量与大小有上限。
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

// EnvironmentIDFilePath 是 T3 环境 ID 文件相对 agent 家目录的路径（T3 读取 $T3CODE_HOME/userdata/environment-id）。
const EnvironmentIDFilePath = ".t3/userdata/environment-id"

// File 描述对 agent 家目录文件的写入、JSON 合并或删除；Path 是相对家目录的路径。
type File struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Mode      uint32 `json:"mode,omitempty"`
	Delete    bool   `json:"delete,omitempty"`
	MergeJSON bool   `json:"merge_json,omitempty"`
	// ModelLists lets a platform settings patch repair selections that point at
	// a model no longer present in the corresponding provider instance. It is
	// applied only when MergeJSON is set and is intentionally separate from the
	// settings document so it never becomes a T3 setting.
	ModelLists map[string][]string `json:"model_lists,omitempty"`
}

// Response 是 init.sock 上的响应（一行 JSON）。
type Response struct {
	OK      bool     `json:"ok"`
	Error   string   `json:"error,omitempty"`
	Stale   bool     `json:"stale,omitempty"`
	Pairing *Pairing `json:"pairing,omitempty"`
	Revoked int      `json:"revoked,omitempty"`
	// Warnings 是同步 Skill、MCP 与插件时的警告（不含密钥）。
	Warnings []string `json:"warnings,omitempty"`
	// Removed 只包含因仅托管策略而移除的条目名称，供控制面审计。
	Removed []string `json:"removed,omitempty"`
	Status  *Status  `json:"status,omitempty"`
	Checks  []Check  `json:"checks,omitempty"`
	// Token 是 issue_reader_session / issue_drain_session 签发的 Bearer 令牌（只出现在响应中）。
	Token string `json:"token,omitempty"`
	// NextScheduledRun 是 next_scheduled_run 的结果；没有定时任务时为空。
	NextScheduledRun *time.Time `json:"next_scheduled_run,omitempty"`
	// ACP 是 install_acp 的结果。
	ACP []ACPInstallResult `json:"acp,omitempty"`
	// IDE 是 start_ide 的结果。
	IDE *IDEStatus `json:"ide,omitempty"`
	// Logs 是 logs 的结果。
	Logs *LogTail `json:"logs,omitempty"`
	// Drain 是 drain_state 的结果（D-126）。
	Drain *DrainState `json:"drain,omitempty"`
	// CapabilityBaseline 是 capability_baseline 返回的非敏感能力热同步基线（D-126）。
	CapabilityBaseline json.RawMessage `json:"capability_baseline,omitempty"`
}

// LogTail 是系统日志缓冲中最近的行（旧的在前）；Truncated 表示更早的行没有返回。
type LogTail struct {
	Lines     []string `json:"lines"`
	Truncated bool     `json:"truncated"`
}

// CapabilityReport 是适配器同步的警告与移除条目名称，不包含配置值或密钥。
type CapabilityReport struct {
	Warnings []string `json:"warnings,omitempty"`
	Removed  []string `json:"removed,omitempty"`
}

// Pairing 是签发的一次性配对凭据（`t3 auth pairing create --json` 的输出）。
type Pairing struct {
	ID         string   `json:"id"`
	Credential string   `json:"credential"`
	Scopes     []string `json:"scopes"`
	ExpiresAt  string   `json:"expiresAt"`
}

// RestoreProtocolStagedV1 identifies authenticated full-stream staging before replacing live volume entries.
const RestoreProtocolStagedV1 = "staged-v1"

// Status 是 T3 Runtime 的运行状态。
type Status struct {
	RestoreProtocol string `json:"restore_protocol,omitempty"`
	RuntimeRunning  bool   `json:"runtime_running"`
	Restarts        int    `json:"restarts"`
	// RunOpID 是当前存活 T3 的排空围栏轮次 ID（新控制面传入的 op_* 或旧控制面启动时由 og-init 生成的 boot:*，D-126）。
	RunOpID string `json:"run_op_id,omitempty"`
}

var envKey = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

// deniedEnv 是不允许由配置注入的环境变量：会改变动态链接、解释器加载或进程身份。
var deniedEnv = map[string]bool{
	"HOME": true, "USER": true, "PATH": true, "SHELL": true, "T3CODE_HOME": true,
	"NODE_OPTIONS": true, "NODE_PATH": true, "PYTHONPATH": true, "PYTHONSTARTUP": true, "BASH_ENV": true, "ENV": true,
}

// ValidateEnv 校验要注入 T3 Runtime 的环境变量。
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

// T3SettingsFile 是 T3 设置文件相对 agent 家目录的路径（与 runtimeagent.T3SettingsPath 相同）。
const T3SettingsFile = t3StateDir + "/settings.json"

// ValidModelSettingsFiles 校验 sync_models 的文件：只能是一个合并写入 T3 设置文件的补丁，且只含 providerInstances，
// 运行中只更新模型列表，不改动成员的其他设置。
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

// ValidateFiles 校验要写入家目录的文件：路径必须是家目录内的相对路径。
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
