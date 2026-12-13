package provider

import (
	"context"
	"errors"
	"strings"
	"time"
)

const CodeRegistrySecretForbidden = "REGISTRY_SECRET_FORBIDDEN"

const CodeImagePrepareFailed = "IMAGE_PREPARE_FAILED"

// 调度超时不可重试启动；未带 DetailUnschedulableWithdrawn 时控制器须先撤回确认再以 NO_CAPACITY 结束。
const CodeUnschedulable = "UNSCHEDULABLE"

// 置于回报文本最前端免受截断；收到后须持续重试撤回，绝不重新下发启动。
const CodeUnschedulableWithdrawFailed = "UNSCHEDULABLE_WITHDRAW_FAILED"

// 紧跟 CodeUnschedulable 冒号后，标识目标已确认撤回至停止态。
const DetailUnschedulableWithdrawn = "[withdrawn] "

func UnschedulableWithdrawn(detail string) (clean string, ok bool) {
	code, rest, hasSep := strings.Cut(detail, ":")
	if strings.TrimSpace(code) != CodeUnschedulable || !hasSep {
		return "", false
	}
	before, after, found := strings.Cut(rest, DetailUnschedulableWithdrawn)
	if !found || len(before) > 80 {
		return "", false
	}
	combined := strings.TrimSpace(before + after)
	if combined == "" {
		return CodeUnschedulable, true
	}
	return CodeUnschedulable + ": " + combined, true
}

const DetailWaitingForScheduling = "waiting for scheduling: "

func WaitingForScheduling(detail string) (reason string, ok bool) {
	_, reason, ok = strings.Cut(detail, DetailWaitingForScheduling)
	return reason, ok
}

const DetailUnschedulableFailed = "unschedulable: "

func UnschedulableAttemptFailed(detail string) (attemptID, reason string, ok bool) {
	const prefix = "Failed: [attempt="
	if !strings.HasPrefix(detail, prefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(detail, prefix)
	id, after, hasClose := strings.Cut(rest, "] ")
	if !hasClose || id == "" {
		return "", "", false
	}
	why, isUnsched := strings.CutPrefix(after, DetailUnschedulableFailed)
	if !isUnsched {
		return "", "", false
	}
	return id, strings.TrimSpace(why), true
}

// 识别旧版对账的调度超时终态，防控制器误清 WaitingUnschedulable。
func LegacyUnschedulableFailed(detail string) (reason string, ok bool) {
	why, ok := strings.CutPrefix(detail, "Failed: "+DetailUnschedulableFailed)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(why), true
}

func UnschedulableAttemptWithdrawn(detail string) (attemptID string, ok bool) {
	const prefix = "Stopped: [withdrawn_attempt="
	rest, hasPrefix := strings.CutPrefix(detail, prefix)
	if !hasPrefix {
		return "", false
	}
	id, _, hasClose := strings.Cut(rest, "]")
	if !hasClose || id == "" {
		return "", false
	}
	return id, true
}

func UnschedulableAttemptWithdrawing(detail string) (attemptID, reason string, ok bool) {
	_, rest, found := strings.Cut(detail, ": [withdrawing_attempt=")
	if !found {
		return "", "", false
	}
	id, after, hasClose := strings.Cut(rest, "]")
	if !hasClose || id == "" {
		return "", "", false
	}
	return id, strings.TrimSpace(after), true
}

const CodeDataNotProtected = "DATA_NOT_PROTECTED"

var ErrDataNotProtected = errors.New(CodeDataNotProtected + ": deleting this sandbox would delete its uncaptured persistent data")

const CodeStopNotDispatched = "STOP_NOT_DISPATCHED"

// 仅确认未被节点/平台受理时携带此哨兵（允许清除 unacked_stop_attempt）；超时/断连/轮询错误绝不携带。
var ErrStopNotDispatched = errors.New(CodeStopNotDispatched + ": stop command was not dispatched")

const CodeStaleStop = "STALE_STOP"

// 本次 Stop 已过期且未向外部平台下发停止动作。
var ErrStaleStop = errors.New(CodeStaleStop + ": stop command superseded by newer run or operation state")

// 在对账状态中绑定本次 Stop 尝试标签，防断线丢结果时盲信未绑定的过期 stopped 观测。
func FormatStopAttemptDetail(attemptID, detail string) string {
	if attemptID == "" {
		return detail
	}
	tag := "Stopped: [stopped_attempt=" + attemptID + "]"
	if detail == "" {
		return tag
	}
	return tag + " " + detail
}

func StopAttemptConfirmed(detail string) (attemptID string, ok bool) {
	const prefix = "Stopped: [stopped_attempt="
	rest, hasPrefix := strings.CutPrefix(detail, prefix)
	if !hasPrefix {
		return "", false
	}
	id, _, hasClose := strings.Cut(rest, "]")
	if !hasClose || id == "" {
		return "", false
	}
	return id, true
}

type Instance struct {
	ID        string
	TenantID  string
	ProjectID string
	NodeID    string
	TargetID  string
	// DataClass distinguishes "durable" (default/empty) from "ephemeral" (D-144).
	DataClass string
}

// IsEphemeral reports whether this instance uses ephemeral storage semantics (D-144).
func (i Instance) IsEphemeral() bool { return i.DataClass == "ephemeral" }

type Resources struct {
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
}

type EnsureRequest struct {
	AttemptID      string
	Instance       Instance
	Image          string
	Resources      Resources
	SandboxRuntime string
	// 仅新建或受保护恢复允许创建缺失持久卷；普通恢复缺失数据时必须失败。
	AllowCreateData bool
	// 未保全数据的重建递增代次写入新卷，保留旧卷不动（仅 DataKeeper 驱动使用）。
	DataGeneration int32
	Env            map[string]string
	RegistryAuth   *RegistryAuth
	Arch           string
	// 沙箱平台原生出站策略：非 nil 时创建即生效、恢复后先于 og-init 下发；nil 时按 tunnel 仅放行平台地址。
	Egress              *NativeEgress
	AgentPackages       []AgentPackage
	AgentPackageOptions AgentPackageOptions
	// 按实例单调递增的 PostgreSQL 事务因果围栏序号。
	FenceSeq uint64
}

type AgentPackageOptions struct {
	// 缓存未命中时的等待策略：""/bounded（默认 3 分钟）、always、never。
	Wait        string
	WaitSeconds int32
	StrictImage bool
}

type AgentPackage struct {
	Agent   string
	Version string
	Files   []AgentPackageFile
}

// URL 为短时效预签名 GET 地址，视同凭据不得写入日志。
type AgentPackageFile struct {
	Platform string
	SHA256   string
	Size     int64
	URL      string
}

func (f AgentPackageFile) String() string {
	return f.Platform + ":" + f.SHA256
}

type RegistryAuth struct {
	Server   string
	Token    string
	Username string
	Password string
	// 租户仓库前缀 <server>/<namespace>/t-<租户>（无末尾斜杠）。
	Scope string
}

func (a *RegistryAuth) Robot() bool { return a != nil && a.Username != "" && a.Password != "" }

func (a *RegistryAuth) String() string {
	if a == nil {
		return "<none>"
	}
	kind := "token"
	if a.Token == "" {
		kind = "robot:" + a.Username
	}
	return a.Server + " (" + kind + ")"
}

type StopRequest struct {
	AttemptID string
	Instance  Instance
	Grace     time.Duration
	// 仅停止/休眠/撤回置 true；重启与零值为 false，防暂态空列表误报 Stop 成功。
	AllowAbsent bool
	// 非空且平台已切至更新运行标识时拒绝下发并返回 ErrStaleStop，防迟到 Stop 停掉新运行。
	ExpectedRunID string
	// 发出 /pause 或 /stop 前调用的跨副本围栏，返回 false 时返 ErrStaleStop 且不触碰沙箱。
	AllowStop func(ctx context.Context) (bool, error)
	// 须严格小于控制面 stopTimeout，确保旧 Stop 请求在进入 Ensure 前已取消。
	Timeout time.Duration
	// 仅向声明 durable_stop_ack=true 的在线节点投递 Stop。
	RequireDurableStopAck bool
	FenceSeq              uint64
}

type DeleteRequest struct {
	AttemptID string
	Instance  Instance
	// 区分有快照保护的重建与最终销毁：有独立持久卷的驱动可保留卷待恢复。
	Rebuild bool
	// 数据未保全：仅在持久卷可无损保留时删计算资源，否则不动任何资源并返回 ErrDataNotProtected。
	KeepData bool
	FenceSeq uint64
}

const (
	PersistenceDisk     = "disk"
	PersistencePause    = "pause"
	PersistenceSnapshot = "snapshot"

	HibernatePause = "pause"
	HibernateStop  = "stop"

	AccessNodeTunnel     = "node-tunnel"
	AccessInstanceTunnel = "instance-tunnel"

	EgressProxy    = "proxy"
	EgressTunnel   = "tunnel"
	EgressPlatform = "platform"
	EgressNone     = "none"

	IsolationL1              = "l1"
	IsolationL2              = "l2"
	IsolationL3              = "l3"
	IsolationProviderManaged = "provider-managed"

	HostingSelfHosted = "self-hosted"
	HostingSaaS       = "saas"
)

type Capabilities struct {
	Persistence string
	Hibernate   string
	Access      string
	Egress      string
	Isolation   string
	Hosting     string
	// 为 false 时无法切换 og-runtime/agent 身份，禁止注入租户/项目级密钥。
	UserIsolation bool
	Nodes         bool
	MaxRun        time.Duration
	Exec          bool
	PortPreview   bool
	CustomImage   bool
	// D-144 extended capability declarations for Runtime Verification & Agent Eval.
	Ephemeral      bool
	Fork           bool
	WarmPool       bool
	EgressProfiles []string
}

// EphemeralAbsenceVerifier is optionally implemented by providers/drivers that can
// confirm positive absence of compute & ephemeral volumes (D-144 crash-safe cleanup).
type EphemeralAbsenceVerifier interface {
	VerifyEphemeralAbsent(ctx context.Context, inst Instance, providerHandle string) (bool, error)
}

type ResourceLimits struct {
	MaxCPUMillis   int64 `json:"max_cpu_millis,omitempty"`
	MaxMemoryBytes int64 `json:"max_memory_bytes,omitempty"`
	MaxDiskBytes   int64 `json:"max_disk_bytes,omitempty"`
}

func (l ResourceLimits) Tighter(o ResourceLimits) ResourceLimits {
	pick := func(a, b int64) int64 {
		switch {
		case a <= 0:
			return max(b, 0)
		case b <= 0:
			return a
		}
		return min(a, b)
	}
	return ResourceLimits{
		MaxCPUMillis: pick(l.MaxCPUMillis, o.MaxCPUMillis), MaxMemoryBytes: pick(l.MaxMemoryBytes, o.MaxMemoryBytes),
		MaxDiskBytes: pick(l.MaxDiskBytes, o.MaxDiskBytes),
	}
}

type SandboxCheck struct {
	Reachable  bool            `json:"reachable"`
	Authorized bool            `json:"authorized"`
	Error      string          `json:"error,omitempty"`
	CheckedAt  time.Time       `json:"checked_at"`
	Warnings   []string        `json:"warnings,omitempty"`
	Limits     *ResourceLimits `json:"limits,omitempty"`
}

func (c SandboxCheck) OK() bool { return c.Reachable && c.Authorized && c.Error == "" }
