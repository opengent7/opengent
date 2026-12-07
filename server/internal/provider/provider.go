// Package provider 是各执行目标实现共用的类型（需求文档 §8.1；plan-execution-runtime.md 第 1 节，D-046）。
// 控制面的 Provider 接口定义在使用方 lifecycle 包；实现放在子包中：节点型 provider/node（Docker、SSH、K8s 模式 A，
// 经隧道向 Node Agent / Operator 下发期望状态），以及 API 型实现（K8s 模式 B、沙箱平台）。
package provider

import (
	"context"
	"errors"
	"strings"
	"time"
)

// CodeRegistrySecretForbidden 是 K8s 集群内组件不能写入实例命名空间的平台仓库拉取 Secret（og-registry）时回报的错误前缀：
// 权限问题，重试不会成功，只影响使用自定义镜像的实例（自定义镜像 CI2）。
const CodeRegistrySecretForbidden = "REGISTRY_SECRET_FORBIDDEN"

// CodeImagePrepareFailed 是沙箱平台为自定义镜像准备镜像 / snapshot / 模板失败时回报的错误前缀（M7-8：Vercel 的 VCR 同步、
// Daytona 的镜像仓库登记与 snapshot、E2B / CubeSandbox 的模板构建）：控制器按次数重试，用完后以同名原因使实例失败，
// 消息带平台给出的原因（例如平台仓库不可达、凭据被拒绝）。
const CodeImagePrepareFailed = "IMAGE_PREPARE_FAILED"

// CodeUnschedulable 是实例在执行目标上等待调度超时（K8s Pod 在等待时间内没有被调度）时回报的错误前缀：等待已经发生过，
// 控制器不再重试启动。新版执行目标在确认撤回完成后在消息开头附带 DetailUnschedulableWithdrawn；未带该标记（旧版组件）
// 或回报 CodeUnschedulableWithdrawFailed 时，控制器先转入停止阶段确认计算资源已撤回，再以 NO_CAPACITY 结束操作。
const CodeUnschedulable = "UNSCHEDULABLE"

// CodeUnschedulableWithdrawFailed 表示实例在执行目标上等待调度超时，且执行目标立即撤回或确认撤回时失败：
// 错误码位于回报文本最前端，不受消息长度截断影响；控制器收到后转入停止阶段持续重试撤回，绝不重新下发启动。
const CodeUnschedulableWithdrawFailed = "UNSCHEDULABLE_WITHDRAW_FAILED"

// DetailUnschedulableWithdrawn 紧跟在 CodeUnschedulable 冒号之后，标识执行目标已完成 Stop 并确认实例进入已停止状态。
const DetailUnschedulableWithdrawn = "[withdrawn] "

// UnschedulableWithdrawn 判断节点错误文本是否为已确认撤回完成的调度超时，并返回去掉内部确认标记后的诊断文本。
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

// DetailWaitingForScheduling 是实例实际状态说明中表示正在等待执行目标调度的片段（K8s Pod 尚未被调度、仍在等待时间内）。
const DetailWaitingForScheduling = "waiting for scheduling: "

// WaitingForScheduling 从实例的实际状态说明（可能带阶段前缀，例如 "Pending: waiting for scheduling: …"）中取出等待调度的
// 原因；不在等待调度时 ok 为 false。
func WaitingForScheduling(detail string) (reason string, ok bool) {
	_, reason, ok = strings.Cut(detail, DetailWaitingForScheduling)
	return reason, ok
}

// DetailUnschedulableFailed 是实例在执行目标上等待调度超时进入终态失败后的说明前缀（例如重连对账上报的 "Failed: unschedulable: …"）。
const DetailUnschedulableFailed = "unschedulable: "

// UnschedulableAttemptFailed 解析新版执行目标在实例实际状态说明中记录的带尝试编号的调度超时终态
// （格式："Failed: [attempt=<op>.<n>] unschedulable: <原因>"），用于在最终 OperationResult 丢失时仍把调度超时关联到本次命令并进入持久撤回。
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

// LegacyUnschedulableFailed 判断旧版执行目标对账上报的实际状态说明是否为调度超时终态（"Failed: unschedulable: …"），
// 避免控制器将其误认为 Pod 已离开调度等待而清除 WaitingUnschedulable。
func LegacyUnschedulableFailed(detail string) (reason string, ok bool) {
	why, ok := strings.CutPrefix(detail, "Failed: "+DetailUnschedulableFailed)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(why), true
}

// UnschedulableAttemptWithdrawn 解析执行目标对账上报的已完成调度超时撤回状态（"Stopped: [withdrawn_attempt=<op>.<n>]"）：
// 当最终 OperationResult 因断线丢失而集群已完成撤回停止时，控制器据此直接以 NO_CAPACITY 收尾，不再重新下发 Ensure。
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

// UnschedulableAttemptWithdrawing 解析执行目标对账上报的正在执行调度超时撤回状态（"<Phase>: [withdrawing_attempt=<op>.<n>] …"）：
// 当最终 OperationResult 因断线丢失且集群正把该尝试缩容停止时，控制器据此转入持久停止等待，不再重新下发 Ensure。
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

// CodeDataNotProtected 是 Provider 拒绝删除未备份的持久数据时的错误前缀（经异步回报的错误文本以它开头）。
const CodeDataNotProtected = "DATA_NOT_PROTECTED"

// ErrDataNotProtected means the provider refused to remove compute because doing so would also delete persistent
// data that was neither captured in a snapshot nor retained independently. Nothing was changed.
var ErrDataNotProtected = errors.New(CodeDataNotProtected + ": deleting this sandbox would delete its uncaptured persistent data")

// CodeStopNotDispatched 是 Stop 指令在送达节点或沙箱平台产生副作用前即明确被拒绝/阻断时的错误前缀（D-126）。
const CodeStopNotDispatched = "STOP_NOT_DISPATCHED"

// ErrStopNotDispatched 表示 Stop 指令尚未被节点或沙箱平台受理即已终态失败（例如节点离线、目标未配置、驱动不可用或平台在执行前明确拒绝）；
// 仅携带该哨兵的错误才允许自动能力重启清除 unacked_stop_attempt 并在后续安全延期，超时/断连/轮询报错等不确定错误绝不携带该哨兵（D-126）。
var ErrStopNotDispatched = errors.New(CodeStopNotDispatched + ": stop command was not dispatched")

// CodeStaleStop 是迟到的 Stop 指令在执行前被运行轮次或跨副本操作围栏拒绝时的错误前缀（D-126）。
const CodeStaleStop = "STALE_STOP"

// ErrStaleStop 表示该次 Stop 已过期（实例已进入更新的运行轮次或操作已推进过该次 await_stop），驱动未向外部平台下发停止动作（D-126）。
var ErrStaleStop = errors.New(CodeStaleStop + ": stop command superseded by newer run or operation state")

// FormatStopAttemptDetail 在节点/对账上报的实例实际状态说明中写入与本次 Stop 尝试绑定的停止确认标签（D-126）：
// 当 OperationResult 因断线丢失时，控制面可据此确认容器确实在本次 Stop 中停止，绝不盲信未绑定的过期 stopped 观测。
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

// StopAttemptConfirmed 解析节点对账上报的实际状态说明中与本次 Stop 绑定的确认标签（"Stopped: [stopped_attempt=<op>.<n>]"，D-126）。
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

// Instance 标识一个实例及其所在位置。NodeID 只对有节点的目标有意义（见 Capabilities.Nodes）。
type Instance struct {
	ID        string
	TenantID  string
	ProjectID string
	NodeID    string
	// TargetID 是实例所在的目标（API 型 Provider 据此找到平台配置与凭据）。
	TargetID string
}

// Resources 是实例的资源上限。
type Resources struct {
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
}

// EnsureRequest 让实例达到运行所需的状态（创建或调和，幂等）。AttemptID 为 "<操作 ID>.<发送次数>"，
// 执行结果按该编号回报，只接受当前这一次发送的结果。
type EnsureRequest struct {
	AttemptID      string
	Instance       Instance
	Image          string
	Resources      Resources
	SandboxRuntime string
	// AllowCreateData permits creating missing persistent storage only for a new instance or a
	// restore whose complete source is protected. Ordinary recovery must fail on missing data.
	// Currently enforced by the OpenSandbox driver; node protocols retain their own storage handling.
	AllowCreateData bool
	// DataGeneration selects the set of persistent volumes. A rebuild that cannot capture the current data increments
	// it so the restore writes into fresh volumes and the previous ones stay untouched (D-079). 0 is the original set.
	// Only drivers that keep data (sandbox.DataKeeper) use it.
	DataGeneration int32
	// Env 是实例启动时注入的引导变量（平台 CA、实例 ID），不含密钥。
	Env map[string]string
	// RegistryAuth 是镜像在平台仓库时的拉取凭据（自定义镜像 CI2）；为 nil 时匿名拉取。
	RegistryAuth *RegistryAuth
	// Arch 是镜像的架构（amd64、arm64），只在实例使用按单一架构构建的自定义镜像时填写。K8s 目标据此设置 Pod 的
	// kubernetes.io/arch nodeSelector；其他目标由调度器按节点架构放置，忽略它。
	Arch string
	// Egress 是沙箱平台的原生出站策略（M7-6，egress=platform）：非 nil 时驱动在创建时就带上它、恢复后先下发再启动 og-init；
	// nil 时按 tunnel 方式只放行平台地址。只有实现 sandbox.EgressApplier 的驱动使用。
	Egress *NativeEgress
	// AgentPackages 是要只读挂载到 /opt/opengent/agents/{agent}/{version} 的 Agent 制品（PRD §9.7，plan-execution-runtime.md
	// 6.1）。只有支持制品的目标（Docker 与 SSH 节点）会收到；节点下载失败或超时时跳过，实例使用镜像中的 CLI。
	AgentPackages []AgentPackage
	// AgentPackageOptions 是节点准备制品的方式（平台设置，待确认第 248、262 项）；零值为默认行为。
	AgentPackageOptions AgentPackageOptions
	// FenceSeq 是按实例由 PostgreSQL 事务单调递增的因果围栏序号（D-126）。
	FenceSeq uint64
}

// AgentPackageOptions 是节点准备与挂载制品的方式。
type AgentPackageOptions struct {
	// Wait 是节点上还没有缓存时启动等待下载的方式：空或 bounded（最多 WaitSeconds，0 为节点默认 3 分钟）、always、never。
	Wait        string
	WaitSeconds int32
	// StrictImage 为真时镜像结构不合规（制品挂载点越出镜像 rootfs）让启动失败；默认跳过该制品。
	StrictImage bool
}

// AgentPackage 是一个要挂载的 Agent 制品：各平台的文件由节点按自己的架构选择。
type AgentPackage struct {
	Agent   string
	Version string
	Files   []AgentPackageFile
}

// AgentPackageFile 是制品在一个平台上的文件。URL 是控制面签发的短时效预签名 GET 地址（相当于凭据，不能写日志）。
type AgentPackageFile struct {
	Platform string
	SHA256   string
	Size     int64
	URL      string
}

// String 不输出预签名地址。
func (f AgentPackageFile) String() string {
	return f.Platform + ":" + f.SHA256
}

// RegistryAuth 是拉取平台仓库中镜像的凭据（plan-custom-images 5.2）。Docker / SSH 节点每次拉取使用 Token（单个仓库、
// 短期）；K8s 与沙箱平台使用按"目标 × 租户"签发的机器人凭据 Username / Password（向仓库的 token 接口换取拉取令牌）。
// 凭据只用于拉取，不写日志（String 不输出秘密部分）。
type RegistryAuth struct {
	Server   string
	Token    string
	Username string
	Password string
	// Scope 是机器人凭据能拉取的租户仓库前缀 <server>/<namespace>/t-<租户>（不带末尾斜杠；只在机器人凭据上填写）。沙箱
	// 驱动据此把平台仓库登记到平台账号中（Daytona 按镜像名前缀匹配仓库条目，M7-8），只对该租户的镜像生效。
	Scope string
}

// Robot 报告凭据是否为机器人凭据（用户名 + 密码）。沙箱驱动只把机器人凭据交给平台（短期令牌只给节点）。
func (a *RegistryAuth) Robot() bool { return a != nil && a.Username != "" && a.Password != "" }

// String 只输出仓库地址与凭据形式，避免日志中出现令牌或密码。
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

// StopRequest 停止实例（休眠与停止共用，区别在控制面），保留持久数据。
type StopRequest struct {
	AttemptID string
	Instance  Instance
	// Grace 是优雅停止的等待时间（按秒下发）。
	Grace time.Duration
	// AllowAbsent 允许在连续复查确认外部平台确实没有该实例的沙箱后按已停止处理（仅用于停止/休眠/撤回；
	// 重启与默认零值路径为 false，防止暂态空列表产生虚假的 Stop 成功回报，D-126）。
	AllowAbsent bool
	// ExpectedRunID 是派发 Stop 前观测到的平台原生运行标识（例如 E2B 的 sandboxID@startedAt、Vercel 的 CurrentSessionID）；
	// 非空且驱动在执行停止前读到实例已切换至更新的运行标识时，拒绝下发停止并返回 ErrStaleStop，防止迟到 Stop 停掉已恢复的新运行（D-126）。
	ExpectedRunID string
	// AllowStop 是跨副本/持久化操作围栏（可选，由 sandbox.Router 经控制面 PostgreSQL 注入）：
	// 驱动在向外部平台发出变更类 /pause 或 /stop 请求前调用，返回 false 时直接返回 ErrStaleStop 不触碰沙箱（D-126）。
	AllowStop func(ctx context.Context) (bool, error)
	// Timeout 限制本次异步 Stop 执行上下文的上限（由控制面按严格小于 stopTimeout(op) 的预算填入）；
	// 确保旧 Stop 的 HTTP 请求在控制面超时恢复或进入 Ensure 前已经到期取消（D-126）。
	Timeout time.Duration
	// RequireDurableStopAck 要求 Gateway / Hub 仅向声明 durable_stop_ack=true 的在线节点会话投递 Stop（D-126）。
	RequireDurableStopAck bool
	// FenceSeq 是按实例由 PostgreSQL 事务单调递增的因果围栏序号（D-126）。
	FenceSeq uint64
}

// DeleteRequest 删除实例的计算资源与持久数据。
type DeleteRequest struct {
	AttemptID string
	Instance  Instance
	// Rebuild distinguishes compute replacement backed by a protected snapshot from final data
	// cleanup. Drivers with independent retained volumes may leave those volumes for restoration.
	Rebuild bool
	// KeepData means the current persistent data has not been captured: the provider may delete compute only while
	// the volumes survive untouched, and must otherwise return ErrDataNotProtected without changing anything.
	KeepData bool
	// FenceSeq 是按实例由 PostgreSQL 事务单调递增的因果围栏序号（D-126）。
	FenceSeq uint64
}

// 能力声明的取值（plan-execution-runtime.md 第 1 节的 Capabilities 表）。
const (
	// PersistenceDisk 表示持久卷独立于实例的计算资源保留。
	PersistenceDisk = "disk"
	// PersistencePause 表示暂停沙箱时保留其持久数据。
	PersistencePause = "pause"
	// PersistenceSnapshot 表示通过快照保存与恢复持久数据。
	PersistenceSnapshot = "snapshot"

	// HibernatePause 表示通过平台的暂停功能休眠实例。
	HibernatePause = "pause"
	// HibernateStop 表示通过停止计算资源休眠实例，再次启动为冷启动。
	HibernateStop = "stop"

	// AccessNodeTunnel 表示实例通过所属节点的隧道访问。
	AccessNodeTunnel = "node-tunnel"
	// AccessInstanceTunnel 表示实例主动建立自己的访问隧道。
	AccessInstanceTunnel = "instance-tunnel"

	// EgressProxy 表示出站由节点代理执行规则。
	EgressProxy = "proxy"
	// EgressTunnel 表示出站通过实例隧道转发到平台。
	EgressTunnel = "tunnel"
	// EgressPlatform 表示由沙箱平台的原生网络策略执行出站规则。
	EgressPlatform = "platform"
	// EgressNone 表示目标不提供出站控制能力。
	EgressNone = "none"

	// IsolationL1 表示共享宿主内核的标准加固隔离，SSH 目标为弱化版。
	IsolationL1 = "l1"
	// IsolationL2 表示由沙箱运行时提供用户态内核隔离。
	IsolationL2 = "l2"
	// IsolationL3 表示由虚拟机提供隔离。
	IsolationL3 = "l3"
	// IsolationProviderManaged 表示隔离实现由沙箱平台管理。
	IsolationProviderManaged = "provider-managed"

	// HostingSelfHosted 表示执行环境部署在自有基础设施中。
	HostingSelfHosted = "self-hosted"
	// HostingSaaS 表示执行环境由外部平台托管。
	HostingSaaS = "saas"
)

// Capabilities 声明一个执行目标的能力。控制器、调度器与 Gateway 只依据它区分目标，不判断具体类型。
type Capabilities struct {
	Persistence string
	Hibernate   string
	Access      string
	Egress      string
	Isolation   string
	Hosting     string
	// UserIsolation 表示能以 root 启动 og-init 并切换到 og-runtime / agent；为 false 时禁止注入租户 / 项目级密钥。
	UserIsolation bool
	// Nodes 表示目标有节点概念（容量按节点计算）；沙箱平台为 false。
	Nodes bool
	// MaxRun 是单次运行上限，0 表示不限（展示用；到期前的轮换见 plan-m7-sandbox-drivers.md M7-5）。
	MaxRun      time.Duration
	Exec        bool
	PortPreview bool
	// CustomImage 表示能以平台签发的凭据拉取平台仓库中的租户镜像（自定义镜像，plan 第十节）：节点型目标（Docker、SSH、
	// K8s）为 true（调度侧口径见 domain.TargetSupportsCustomImage）；沙箱目标按驱动声明（M7-8：vercel、daytona、e2b、
	// opensandbox 为 true），调度器按目标的能力（sandbox.CapabilitiesFor）过滤。
	CustomImage bool
}

// ResourceLimits 是执行目标能承载的单个实例的资源上限（M7-1）：沙箱平台对单个沙箱的 vCPU、内存与磁盘有上限（例如 Daytona
// 4 vCPU / 8 GiB / 10 GiB），调度器不把超出上限的规格放到该目标。0 表示不限。
type ResourceLimits struct {
	MaxCPUMillis   int64 `json:"max_cpu_millis,omitempty"`
	MaxMemoryBytes int64 `json:"max_memory_bytes,omitempty"`
	MaxDiskBytes   int64 `json:"max_disk_bytes,omitempty"`
}

// Tighter 返回两组上限中逐项较严的一组（0 为不限）。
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

// SandboxCheck 是沙箱平台凭据的连通性与授权校验结果（M2 U5）。错误写入结果，不返回。
type SandboxCheck struct {
	Reachable  bool      `json:"reachable"`
	Authorized bool      `json:"authorized"`
	Error      string    `json:"error,omitempty"`
	CheckedAt  time.Time `json:"checked_at"`
	// Warnings 是不影响校验结果的提示（例如 platform_entry_private，D-080）。
	Warnings []string `json:"warnings,omitempty"`
	// Limits 是校验时从平台账号读到的单个沙箱的资源上限（M7-1；平台不提供时为空）。调度按它与驱动声明的上限中较严的一组
	// 过滤规格（sandbox.LimitsFor）。
	Limits *ResourceLimits `json:"limits,omitempty"`
}

// OK 报告凭据可以使用。
func (c SandboxCheck) OK() bool { return c.Reachable && c.Authorized && c.Error == "" }
