package domain

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

// InstanceState 是实例状态（需求文档 §5.2）。对外 API 与数据库使用小写下划线形式。
type InstanceState string

// 实例状态。
const (
	// StatePending 表示实例等待分配资源。
	StatePending InstanceState = "pending"
	// StateProvisioning 表示实例正在创建运行环境。
	StateProvisioning InstanceState = "provisioning"
	// StateStarting 表示实例正在启动。
	StateStarting InstanceState = "starting"
	// StateRunning 表示实例正在运行。
	StateRunning InstanceState = "running"
	// StateHibernating 表示实例正在休眠。
	StateHibernating InstanceState = "hibernating"
	// StateHibernated 表示实例已休眠但保留数据。
	StateHibernated InstanceState = "hibernated"
	// StateWaking 表示实例正在从休眠唤醒。
	StateWaking InstanceState = "waking"
	// StateRestarting 表示实例正在重启。
	StateRestarting InstanceState = "restarting"
	// StateStopping 表示实例正在停止。
	StateStopping InstanceState = "stopping"
	// StateStopped 表示实例已停止。
	StateStopped InstanceState = "stopped"
	// StateReclaiming 表示实例正在回收。
	StateReclaiming InstanceState = "reclaiming"
	// StateArchived 表示实例已归档，数据保存在回收快照中。
	StateArchived InstanceState = "archived"
	// StatePurged 表示实例资源与数据已清除。
	StatePurged InstanceState = "purged"
	// StateFailed 表示实例生命周期操作失败。
	StateFailed InstanceState = "failed"
	// StateUnavailable 表示实例执行目标或实例当前不可用。
	StateUnavailable InstanceState = "unavailable"
	// StateSnapshotting 表示实例正在生成快照。
	StateSnapshotting InstanceState = "snapshotting"
	// StateRebuilding 表示实例正在重建。
	StateRebuilding InstanceState = "rebuilding"
	// StateDeletePending 表示实例处于删除宽限期。
	StateDeletePending InstanceState = "delete_pending"
	// StateDeleting 表示实例正在清除资源与数据。
	StateDeleting InstanceState = "deleting"
)

// AllInstanceStates 列出全部状态，供测试与校验使用。
var AllInstanceStates = []InstanceState{
	StatePending, StateProvisioning, StateStarting, StateRunning, StateHibernating, StateHibernated, StateWaking,
	StateRestarting, StateStopping, StateStopped, StateReclaiming, StateArchived, StatePurged, StateFailed,
	StateUnavailable, StateSnapshotting, StateRebuilding, StateDeletePending, StateDeleting,
}

// transitional 是过渡状态（需求文档 §5.2.1 脚注）：期间的变更类操作返回 OPERATION_IN_PROGRESS。
var transitional = map[InstanceState]bool{
	StatePending: true, StateProvisioning: true, StateStarting: true, StateWaking: true, StateRestarting: true,
	StateHibernating: true, StateStopping: true, StateSnapshotting: true, StateRebuilding: true,
	StateReclaiming: true, StateDeleting: true,
}

// IsTransitional 报告 s 是否为过渡状态。
func (s InstanceState) IsTransitional() bool { return transitional[s] }

// CountsAsRunning 报告该状态是否计入"同时运行实例数"配额与节点已分配资源：占用或即将占用计算资源的状态。
func (s InstanceState) CountsAsRunning() bool {
	switch s {
	case StatePending, StateProvisioning, StateStarting, StateRunning, StateWaking, StateRestarting,
		StateHibernating, StateStopping, StateSnapshotting, StateRebuilding:
		return true
	}
	return false
}

// CountsAsInstance 报告该状态是否计入"实例总数"配额：已清除或正在清除的实例不计入。归档的实例已释放计算资源与卷（数据在回收快照中，快照大小计入存储配额），不计入实例数；恢复时按新建校验（D-064）。
func (s InstanceState) CountsAsInstance() bool {
	return s != StatePurged && s != StateDeleting && s != StateArchived
}

// RunningStates 返回计入运行配额与节点已分配资源的状态（字符串形式，供查询使用）。
func RunningStates() []string { return statesWhere(InstanceState.CountsAsRunning) }

// CountedStates 返回计入实例总数配额的状态。
func CountedStates() []string { return statesWhere(InstanceState.CountsAsInstance) }

func statesWhere(f func(InstanceState) bool) []string {
	var out []string
	for _, s := range AllInstanceStates {
		if f(s) {
			out = append(out, string(s))
		}
	}
	return out
}

// InstanceAction 是对实例的操作（需求文档 §5.2.1 的行）。
type InstanceAction string

// 实例操作。
const (
	// ActionStart 标记启动已停止实例的操作。
	ActionStart InstanceAction = "start"
	// ActionStop 标记停止实例的操作。
	ActionStop InstanceAction = "stop"
	// ActionHibernate 标记休眠实例的操作。
	ActionHibernate InstanceAction = "hibernate"
	// ActionWake 标记唤醒实例的操作。
	ActionWake InstanceAction = "wake"
	// ActionRestart 标记重启实例的操作。
	ActionRestart InstanceAction = "restart"
	// ActionUpgrade 标记升级实例 Runtime的操作。
	ActionUpgrade InstanceAction = "upgrade"
	// ActionKeepAwake 标记临时保持实例唤醒的操作。
	ActionKeepAwake InstanceAction = "keep_awake"
	// ActionConnect 标记连接实例，必要时触发唤醒的操作。
	ActionConnect InstanceAction = "connect"
	// ActionRetry 标记重试失败的实例操作的操作。
	ActionRetry InstanceAction = "retry"
	// ActionSnapshot 标记为实例生成快照的操作。
	ActionSnapshot InstanceAction = "snapshot"
	// ActionRebuild 标记重建实例运行环境的操作。
	ActionRebuild InstanceAction = "rebuild"
	// ActionDelete 标记将实例置入删除流程的操作。
	ActionDelete InstanceAction = "delete"
	// ActionForceDelete 标记由管理员跳过删除宽限期的操作。
	ActionForceDelete InstanceAction = "force_delete"
	// ActionUndelete 标记撤销宽限期内的实例删除的操作。
	ActionUndelete InstanceAction = "undelete"
	// ActionRestore 标记从归档恢复实例的操作。
	ActionRestore InstanceAction = "restore"
	// ActionPin 标记固定实例以保护其不被自动回收的操作。
	ActionPin InstanceAction = "pin"
	// ActionUnpin 标记取消实例固定保护的操作。
	ActionUnpin InstanceAction = "unpin"
	// ActionArchive 是管理员立即回收（§5.3.5 成员离职后的"归档"）；ActionTransfer 是转移所有权（租户管理员）。
	ActionArchive InstanceAction = "archive"
	// ActionTransfer 标记由管理员转移实例所有权的操作。
	ActionTransfer InstanceAction = "transfer"
)

// AllInstanceActions 列出全部操作，供测试使用。
var AllInstanceActions = []InstanceAction{
	ActionStart, ActionStop, ActionHibernate, ActionWake, ActionRestart, ActionUpgrade, ActionKeepAwake,
	ActionConnect, ActionRetry, ActionSnapshot, ActionRebuild, ActionDelete, ActionForceDelete, ActionUndelete,
	ActionRestore, ActionPin, ActionUnpin, ActionArchive, ActionTransfer,
}

// 实例操作的判定结果。
var (
	// ErrInvalidState 表示当前实例状态不允许请求的操作。
	ErrInvalidState = errors.New("the operation is not allowed in the current state")
	// ErrOperationInProgress 表示实例已有变更操作正在执行。
	ErrOperationInProgress = errors.New("another operation is in progress")
	// ErrAdminOnly 表示当前状态下的操作仅允许管理员执行。
	ErrAdminOnly = errors.New("only administrators may perform this operation in the current state")
	// ErrInstanceWaking 表示实例正在唤醒（或 :connect 触发了唤醒），客户端稍后重试。
	ErrInstanceWaking = errors.New("the instance is waking up")
	// ErrInstanceStopped 表示实例已停止，需要手动启动后才能连接。
	ErrInstanceStopped = errors.New("the instance is stopped")
)

// rule 描述一个操作在各稳定状态下的结果；未列出的稳定状态为 ErrInvalidState。
type rule struct {
	allowed   []InstanceState
	adminOnly []InstanceState
}

var actionRules = map[InstanceAction]rule{
	ActionStart:     {allowed: []InstanceState{StateStopped}},
	ActionStop:      {allowed: []InstanceState{StateRunning, StateHibernated}},
	ActionHibernate: {allowed: []InstanceState{StateRunning}},
	ActionWake:      {allowed: []InstanceState{StateHibernated}},
	ActionRestart:   {allowed: []InstanceState{StateRunning}},
	ActionUpgrade:   {allowed: []InstanceState{StateRunning, StateHibernated, StateStopped}},
	ActionKeepAwake: {allowed: []InstanceState{StateRunning, StateHibernated}},
	ActionRetry:     {allowed: []InstanceState{StateFailed}},
	ActionSnapshot:  {allowed: []InstanceState{StateRunning, StateHibernated, StateStopped, StateFailed}},
	ActionRebuild: {
		allowed:   []InstanceState{StateRunning, StateHibernated, StateStopped, StateFailed},
		adminOnly: []InstanceState{StateUnavailable},
	},
	ActionDelete: {
		allowed:   []InstanceState{StateRunning, StateHibernated, StateStopped, StateFailed, StateArchived},
		adminOnly: []InstanceState{StateUnavailable},
	},
	// 立即删除（跳过宽限期）只允许管理员（需求文档 §5.3.5）：经 DeletePending 立即进入 Deleting。
	ActionForceDelete: {adminOnly: []InstanceState{
		StateRunning, StateHibernated, StateStopped, StateFailed, StateArchived, StateUnavailable, StateDeletePending,
	}},
	ActionUndelete: {allowed: []InstanceState{StateDeletePending}},
	ActionRestore:  {allowed: []InstanceState{StateArchived}},
	ActionArchive:  {adminOnly: []InstanceState{StateHibernated, StateStopped}},
	// 转移只允许不占用计算资源的实例：实例中没有在线的 T3 会话，原所有者的会话在下次启动前清除。
	ActionTransfer: {adminOnly: []InstanceState{StateHibernated, StateStopped, StateFailed, StateArchived}},
}

// CheckAction 按需求文档 §5.2.1 的状态 × 操作矩阵判定操作能否执行。admin 表示调用者是该实例所在项目的
// 项目管理员、租户管理员或超级管理员。:connect 的结果另见 ErrInstanceWaking / ErrInstanceStopped。
func CheckAction(s InstanceState, a InstanceAction, admin bool) error {
	if s == StatePurged {
		return ErrInvalidState
	}
	if a == ActionConnect {
		switch s {
		case StateRunning:
			return nil
		case StateHibernated, StateWaking:
			return ErrInstanceWaking
		case StateStopped:
			return ErrInstanceStopped
		}
		return ErrInvalidState
	}
	if a == ActionPin || a == ActionUnpin {
		return nil
	}
	r, ok := actionRules[a]
	if !ok {
		return ErrInvalidState
	}
	if s.IsTransitional() {
		return ErrOperationInProgress
	}
	if slices.Contains(r.allowed, s) {
		return nil
	}
	if slices.Contains(r.adminOnly, s) {
		if admin {
			return nil
		}
		return ErrAdminOnly
	}
	return ErrInvalidState
}

// instanceTransitions 是需求文档 §5.2 状态图中的常规状态边。
// 等待容量期间被取消的启动与唤醒另有受限回退边（见 CanTransitionOnCancel），不向常规 Complete 开放。
var instanceTransitions = map[InstanceState][]InstanceState{
	StatePending:      {StateProvisioning, StateFailed},
	StateProvisioning: {StateStarting, StateFailed},
	StateStarting:     {StateRunning, StateFailed},
	StateRunning:      {StateHibernating, StateRestarting, StateStopping, StateUnavailable, StateSnapshotting, StateRebuilding, StateDeletePending},
	StateHibernating:  {StateHibernated, StateFailed},
	StateHibernated:   {StateWaking, StateStopped, StateReclaiming, StateUnavailable, StateSnapshotting, StateRebuilding, StateDeletePending},
	StateWaking:       {StateRunning, StateFailed},
	StateRestarting:   {StateRunning, StateFailed},
	StateStopping:     {StateStopped, StateFailed},
	StateStopped:      {StateStarting, StateReclaiming, StateUnavailable, StateSnapshotting, StateRebuilding, StateDeletePending},
	// 回收（需求文档 §5.3.4）：快照完成且资源删除后归档；不快照时删除后直接清除；快照或删除失败时回到回收前的状态。
	StateReclaiming:    {StateArchived, StatePurged, StateHibernated, StateStopped, StateFailed},
	StateArchived:      {StateProvisioning, StatePurged},
	StateFailed:        {StatePending, StateSnapshotting, StateRebuilding, StateDeletePending},
	StateUnavailable:   {StateRunning, StateHibernated, StateStopped, StateRebuilding, StateDeletePending},
	StateSnapshotting:  {StateRunning, StateHibernated, StateStopped, StateFailed},
	StateRebuilding:    {StateStarting, StateFailed},
	StateDeletePending: {StateStopped, StateDeleting},
	StateDeleting:      {StatePurged},
}

// CanTransition 报告 from → to 是否是常规状态图中的一条边。
func CanTransition(from, to InstanceState) bool {
	return slices.Contains(instanceTransitions[from], to)
}

// CanTransitionOnCancel 报告等待容量期间取消创建、重试、启动或唤醒（D-115）时是否允许从 from 回到 to：
// 创建与重试回到 Failed；启动回到 Stopped；唤醒回到 Hibernated（若等待期间收到策略停止要求则直接收敛到 Stopped）。
func CanTransitionOnCancel(from, to InstanceState) bool {
	switch from {
	case StatePending, StateProvisioning:
		return to == StateFailed
	case StateStarting:
		return to == StateStopped
	case StateWaking:
		return to == StateHibernated || to == StateStopped
	}
	return false
}

// MaxKeepAwake 是成员单次设置"保持唤醒"的上限（需求文档 §5.3.1；可调上限随生命周期策略 G2 提供）。
const MaxKeepAwake = 49 * time.Hour

// DeletionGrace 是删除宽限期 deletion_grace 的默认值（需求文档 §5.3.5）。
const DeletionGrace = 24 * time.Hour

// InstanceClass 是实例规格的资源部分（需求文档 §6.6），配额检查与调度使用。
type InstanceClass struct {
	Key         string
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
}

// DefaultInstanceClass 是新租户的默认规格 standard-2c4g（2 vCPU、4 GiB 内存、20 GiB 磁盘）。
const DefaultInstanceClass = "standard-2c4g"

// SeedInstanceClass 是新租户初始化时写入的规格。
type SeedInstanceClass struct {
	InstanceClass
	Name    string
	Default bool
}

// DefaultAllowedTargetTypes 是新租户默认实例规格允许调度的机器类型：涵盖全部受支持的执行目标类型，
// 避免接入沙箱平台、Kubernetes 或 SSH 机器后因规格默认仅限 Docker 而静默无法调度。
func DefaultAllowedTargetTypes() []string {
	return []string{"docker", "kubernetes", "ssh", "sandbox"}
}

// DefaultInstanceClasses 返回新租户初始化时写入的规格（与 M1a 的内置规格相同）。
func DefaultInstanceClasses() []SeedInstanceClass {
	return []SeedInstanceClass{
		{InstanceClass: InstanceClass{Key: "small-1c2g", CPUMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30}, Name: "Small (1 vCPU, 2 GiB)"},
		{InstanceClass: InstanceClass{Key: DefaultInstanceClass, CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30}, Name: "Standard (2 vCPU, 4 GiB)", Default: true},
		{InstanceClass: InstanceClass{Key: "large-4c8g", CPUMillis: 4000, MemoryBytes: 8 << 30, DiskBytes: 40 << 30}, Name: "Large (4 vCPU, 8 GiB)"},
	}
}

// 实例规格的取值范围。
const (
	// MinClassCPUMillis 是实例规格允许的最小 CPU 毫核数。
	MinClassCPUMillis = 250
	// MaxClassCPUMillis 是实例规格允许的最大 CPU 毫核数。
	MaxClassCPUMillis = 64_000
	// MinClassMemoryBytes 是实例规格允许的最小内存字节数。
	MinClassMemoryBytes = 512 << 20
	// MaxClassMemoryBytes 是实例规格允许的最大内存字节数。
	MaxClassMemoryBytes = 256 << 30
	// MinClassDiskBytes 是实例规格允许的最小磁盘字节数。
	MinClassDiskBytes = 1 << 30
	// MaxClassDiskBytes 是实例规格允许的最大磁盘字节数。
	MaxClassDiskBytes = 2 << 40
)

// 实例规格规则错误。
var (
	// ErrUnknownInstanceClass 表示实例规格不存在。
	ErrUnknownInstanceClass = errors.New("unknown instance class")
	// ErrInvalidClassKey 表示规格标识的长度或字符集不合法。
	ErrInvalidClassKey = errors.New("key must be 1-63 characters of lowercase letters, digits and hyphens, starting with a letter or digit")
	// ErrInvalidClassResources 表示规格 CPU、内存或磁盘超出允许范围。
	ErrInvalidClassResources = errors.New("cpu, memory or disk is out of range")
	// ErrInvalidTargetTypes 表示规格未选择有效的执行目标类型。
	ErrInvalidTargetTypes = errors.New("allowed target types must be a non-empty subset of the supported types")
	// ErrTargetTypeNotAllowed 表示规格不允许使用该执行目标类型。
	ErrTargetTypeNotAllowed = errors.New("target type is not allowed by the instance class")
	// ErrSandboxNotSupported 表示执行目标类型无法提供所选沙箱等级。
	ErrSandboxNotSupported = errors.New("docker targets support the standard and gvisor sandbox levels; ssh targets only standard")
	// ErrSandboxBelowMinimum 表示沙箱等级低于租户要求。
	ErrSandboxBelowMinimum = errors.New("sandbox level is below the tenant's minimum sandbox level")
)

// TargetTypeAllowed reports whether a target type is allowed by the instance
// class selected for an instance.
func TargetTypeAllowed(allowed []string, targetType string) bool {
	return slices.Contains(allowed, targetType)
}

// ValidateInstanceClass 校验规格（需求文档 §10.2.6）。tenantMinLevel 为租户安全策略中的最低沙箱等级（空表示 standard）。
// Docker 目标支持 standard 与 gvisor（M5 G，节点需安装 runsc），Kata 只在 Kubernetes 目标上；SSH 主机只有 L1 隔离。
func ValidateInstanceClass(key string, c InstanceClass, level string, targetTypes []string, tenantMinLevel string) error {
	if ValidateProjectSlug(key) != nil {
		return ErrInvalidClassKey
	}
	if c.CPUMillis < MinClassCPUMillis || c.CPUMillis > MaxClassCPUMillis ||
		c.MemoryBytes < MinClassMemoryBytes || c.MemoryBytes > MaxClassMemoryBytes ||
		c.DiskBytes < MinClassDiskBytes || c.DiskBytes > MaxClassDiskBytes {
		return ErrInvalidClassResources
	}
	if err := ValidateSandboxLevel(level); err != nil {
		return err
	}
	if len(targetTypes) == 0 {
		return ErrInvalidTargetTypes
	}
	for _, t := range targetTypes {
		if ValidateTargetType(t) != nil {
			return ErrInvalidTargetTypes
		}
	}
	// Docker 目标支持 gVisor（M5 G），不支持 Kata；SSH 主机只有 L1 隔离（§8.5.3）。
	if (slices.Contains(targetTypes, "docker") && level == "kata") || (slices.Contains(targetTypes, "ssh") && level != "standard") {
		return ErrSandboxNotSupported
	}
	if SandboxRank(level) < SandboxRank(tenantMinLevel) {
		return ErrSandboxBelowMinimum
	}
	return nil
}

// SandboxRank 返回沙箱等级的强弱顺序：standard < gvisor < kata；空值视为 standard。
func SandboxRank(level string) int {
	switch level {
	case "gvisor":
		return 1
	case "kata":
		return 2
	}
	return 0
}

// StrongerSandbox 返回两个沙箱等级中较强的一个（实例规格与执行目标的最低等级取较强者）。
func StrongerSandbox(a, b string) string {
	if SandboxRank(b) > SandboxRank(a) {
		return b
	}
	if a == "" {
		return "standard"
	}
	return a
}

// NodeCandidate 是调度器看到的一个节点。
type NodeCandidate struct {
	NodeID          string
	TargetID        string
	Ready           bool
	Cordoned        bool
	Draining        bool
	CapacityCPU     int64
	CapacityMemory  int64
	AllocatedCPU    int64
	AllocatedMemory int64
	SandboxRuntimes []string
	// Members 是 K8s / K3s 集群（作为一个节点接入）中各就绪成员节点的剩余资源（可分配减去已有 Pod 的请求）。非空时实例
	// 还必须能放进其中一个成员节点：集群总量够但被分散在各节点上时 Pod 无法调度。Docker 节点为空。
	Members []Resources
}

// Resources 是一组 CPU 与内存资源。
type Resources struct {
	CPUMillis   int64
	MemoryBytes int64
}

// Fits 报告节点（集群节点还包括其成员节点之一）的剩余资源能否放下给定的 CPU 与内存，不检查状态与沙箱运行时。
func (n NodeCandidate) Fits(cpu, memory int64) bool {
	if n.CapacityCPU-n.AllocatedCPU < cpu || n.CapacityMemory-n.AllocatedMemory < memory {
		return false
	}
	if len(n.Members) == 0 {
		return true
	}
	return slices.ContainsFunc(n.Members, func(m Resources) bool { return m.CPUMillis >= cpu && m.MemoryBytes >= memory })
}

// ErrNoCapacity 表示没有满足条件的节点。
var ErrNoCapacity = errors.New("no node has enough free capacity")

// PickNode 从候选节点中选择一个：节点必须 Ready、未封锁、未排空、剩余 CPU 与内存满足规格（Fits），
// 需要特定沙箱运行时时必须支持；满足条件的节点中选剩余内存最多的（同分时按节点 ID，保证结果确定）。
func PickNode(nodes []NodeCandidate, cpu, memory int64, sandboxRuntime string) (NodeCandidate, error) {
	var best NodeCandidate
	found := false
	var bestFree int64
	for _, n := range nodes {
		if !n.Ready || n.Cordoned || n.Draining {
			continue
		}
		if sandboxRuntime != "" && !slices.Contains(n.SandboxRuntimes, sandboxRuntime) {
			continue
		}
		if !n.Fits(cpu, memory) {
			continue
		}
		freeMem := n.CapacityMemory - n.AllocatedMemory
		if !found || freeMem > bestFree || (freeMem == bestFree && n.NodeID < best.NodeID) {
			best, bestFree, found = n, freeMem, true
		}
	}
	if !found {
		return NodeCandidate{}, ErrNoCapacity
	}
	return best, nil
}

// SandboxRuntimeFor 返回沙箱等级对应的 Docker 运行时（需求文档 §8.6.2）：standard 使用节点默认运行时。
func SandboxRuntimeFor(level string) string {
	switch level {
	case "gvisor":
		return "runsc"
	case "kata":
		return "kata-runtime"
	}
	return ""
}

// SandboxCandidate 是调度候选中的沙箱平台目标（没有节点，容量是平台账号的并发限额，M2 U5）。
type SandboxCandidate struct {
	TargetID       string
	Healthy        bool
	MaxConcurrency int64
	Running        int64
	// Limits 是目标上单个实例的资源上限（驱动声明与账号上限中较严者，M7-1）；0 为不限。
	Limits SandboxLimits
	// ShapeMismatch 非空表示规格不符合目标要求的资源配比（目标设置 resource_shape=reject，第 129 项），内容为原因。
	ShapeMismatch string
}

// SandboxLimits 是沙箱目标上单个实例的资源上限（0 为该项不限）。
type SandboxLimits struct {
	MaxCPUMillis, MaxMemoryBytes, MaxDiskBytes int64
}

// SandboxSpec 是待调度实例的资源规格。
type SandboxSpec struct {
	CPUMillis, MemoryBytes, DiskBytes int64
}

// Exceeded 返回规格超出上限的项（cpu / memory / disk），都满足时为空。
func (l SandboxLimits) Exceeded(s SandboxSpec) []string {
	var out []string
	if l.MaxCPUMillis > 0 && s.CPUMillis > l.MaxCPUMillis {
		out = append(out, "cpu")
	}
	if l.MaxMemoryBytes > 0 && s.MemoryBytes > l.MaxMemoryBytes {
		out = append(out, "memory")
	}
	if l.MaxDiskBytes > 0 && s.DiskBytes > l.MaxDiskBytes {
		out = append(out, "disk")
	}
	return out
}

// SandboxLimitsError 表示有可用的沙箱目标，但实例规格超出了它们全部的资源上限（M7-1），或不符合它们要求的资源配比
// （第 129 项）。它是 ErrNoCapacity 的一种（errors.Is 成立），控制器据此给出具体原因。
type SandboxLimitsError struct {
	// Exceeded 是每个被排除目标超出的项（目标 ID → cpu / memory / disk）。
	Exceeded map[string][]string
	// Shape 是因资源配比被排除的目标（目标 ID → 原因）。
	Shape map[string]string
}

// Error 按目标 ID 排序列出调度失败原因，使诊断结果保持确定。
func (e *SandboxLimitsError) Error() string {
	var parts []string
	for _, id := range slices.Sorted(maps.Keys(e.Exceeded)) {
		parts = append(parts, id+" ("+strings.Join(e.Exceeded[id], ", ")+")")
	}
	limits := "the instance class exceeds the per-instance resource limits of every available sandbox target: " + strings.Join(parts, "; ")
	if len(e.Shape) == 0 {
		return limits
	}
	var shapes []string
	for _, id := range slices.Sorted(maps.Keys(e.Shape)) {
		shapes = append(shapes, id+" ("+e.Shape[id]+")")
	}
	shape := "the instance class does not match the resource shape required by sandbox targets that reject rounding up: " + strings.Join(shapes, "; ")
	if len(parts) == 0 {
		return shape
	}
	return limits + "; " + shape
}

// Unwrap 让 errors.Is(err, ErrNoCapacity) 成立。
func (e *SandboxLimitsError) Unwrap() error { return ErrNoCapacity }

// PickSandboxTarget 选择凭据健康、未达并发限额、单实例资源上限容得下 spec 且资源配比符合要求的沙箱目标，负载比例最低者
// 优先（相同时按 ID）。没有可用目标时返回 ErrNoCapacity；可用目标都因资源上限或配比被排除时返回 *SandboxLimitsError（同样
// 满足 ErrNoCapacity）。
func PickSandboxTarget(cands []SandboxCandidate, spec SandboxSpec) (string, error) {
	var best *SandboxCandidate
	excluded := &SandboxLimitsError{}
	for i := range cands {
		c := &cands[i]
		if !c.Healthy || c.MaxConcurrency <= 0 || c.Running >= c.MaxConcurrency {
			continue
		}
		if over := c.Limits.Exceeded(spec); len(over) > 0 {
			if excluded.Exceeded == nil {
				excluded.Exceeded = map[string][]string{}
			}
			excluded.Exceeded[c.TargetID] = over
			continue
		}
		if c.ShapeMismatch != "" {
			if excluded.Shape == nil {
				excluded.Shape = map[string]string{}
			}
			excluded.Shape[c.TargetID] = c.ShapeMismatch
			continue
		}
		// 比较 Running / MaxConcurrency，交叉相乘避免浮点。
		if best == nil {
			best = c
		} else if l, r := c.Running*best.MaxConcurrency, best.Running*c.MaxConcurrency; l < r || (l == r && c.TargetID < best.TargetID) {
			best = c
		}
	}
	if best == nil {
		if excluded.Exceeded != nil || excluded.Shape != nil {
			return "", excluded
		}
		return "", ErrNoCapacity
	}
	return best.TargetID, nil
}

// kataHandlers 是可以承载 kata 沙箱等级的 CRI handler，按优先顺序：Docker / containerd 的 kata-runtime，
// kata-deploy 安装的通用虚拟机后端（kata-qemu、kata-clh 等）。机密计算、GPU 与 Firecracker 变体需要专门的硬件或
// 快照器，不自动选用。
var kataHandlers = []string{
	"kata-runtime", "kata", "kata-qemu", "kata-clh", "kata-qemu-runtime-rs", "kata-clh-runtime-rs", "kata-dragonball",
}

// PreferredKataHandler 返回 handlers 中优先级最高的 Kata handler；没有时返回空字符串。
func PreferredKataHandler(handlers []string) string {
	for _, h := range kataHandlers {
		if slices.Contains(handlers, h) {
			return h
		}
	}
	return ""
}
