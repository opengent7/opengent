package domain

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

type InstanceState string

const (
	StatePending       InstanceState = "pending"
	StateProvisioning  InstanceState = "provisioning"
	StateStarting      InstanceState = "starting"
	StateRunning       InstanceState = "running"
	StateHibernating   InstanceState = "hibernating"
	StateHibernated    InstanceState = "hibernated"
	StateWaking        InstanceState = "waking"
	StateRestarting    InstanceState = "restarting"
	StateStopping      InstanceState = "stopping"
	StateStopped       InstanceState = "stopped"
	StateReclaiming    InstanceState = "reclaiming"
	StateArchived      InstanceState = "archived"
	StatePurged        InstanceState = "purged"
	StateFailed        InstanceState = "failed"
	StateUnavailable   InstanceState = "unavailable"
	StateSnapshotting  InstanceState = "snapshotting"
	StateRebuilding    InstanceState = "rebuilding"
	StateDeletePending InstanceState = "delete_pending"
	StateDeleting      InstanceState = "deleting"
)

var AllInstanceStates = []InstanceState{
	StatePending, StateProvisioning, StateStarting, StateRunning, StateHibernating, StateHibernated, StateWaking,
	StateRestarting, StateStopping, StateStopped, StateReclaiming, StateArchived, StatePurged, StateFailed,
	StateUnavailable, StateSnapshotting, StateRebuilding, StateDeletePending, StateDeleting,
}

var transitional = map[InstanceState]bool{
	StatePending: true, StateProvisioning: true, StateStarting: true, StateWaking: true, StateRestarting: true,
	StateHibernating: true, StateStopping: true, StateSnapshotting: true, StateRebuilding: true,
	StateReclaiming: true, StateDeleting: true,
}

func (s InstanceState) IsTransitional() bool { return transitional[s] }

func (s InstanceState) CountsAsRunning() bool {
	switch s {
	case StatePending, StateProvisioning, StateStarting, StateRunning, StateWaking, StateRestarting,
		StateHibernating, StateStopping, StateSnapshotting, StateRebuilding:
		return true
	}
	return false
}

// 归档实例已释放计算与卷资源不计入总数，恢复时按新建校验配额。
func (s InstanceState) CountsAsInstance() bool {
	return s != StatePurged && s != StateDeleting && s != StateArchived
}

func RunningStates() []string { return statesWhere(InstanceState.CountsAsRunning) }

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

type InstanceAction string

const (
	ActionStart       InstanceAction = "start"
	ActionStop        InstanceAction = "stop"
	ActionHibernate   InstanceAction = "hibernate"
	ActionWake        InstanceAction = "wake"
	ActionRestart     InstanceAction = "restart"
	ActionUpgrade     InstanceAction = "upgrade"
	ActionKeepAwake   InstanceAction = "keep_awake"
	ActionConnect     InstanceAction = "connect"
	ActionRetry       InstanceAction = "retry"
	ActionSnapshot    InstanceAction = "snapshot"
	ActionRebuild     InstanceAction = "rebuild"
	ActionDelete      InstanceAction = "delete"
	ActionForceDelete InstanceAction = "force_delete"
	ActionUndelete    InstanceAction = "undelete"
	ActionRestore     InstanceAction = "restore"
	ActionPin         InstanceAction = "pin"
	ActionUnpin       InstanceAction = "unpin"
	ActionArchive     InstanceAction = "archive"
	ActionTransfer    InstanceAction = "transfer"
)

var AllInstanceActions = []InstanceAction{
	ActionStart, ActionStop, ActionHibernate, ActionWake, ActionRestart, ActionUpgrade, ActionKeepAwake,
	ActionConnect, ActionRetry, ActionSnapshot, ActionRebuild, ActionDelete, ActionForceDelete, ActionUndelete,
	ActionRestore, ActionPin, ActionUnpin, ActionArchive, ActionTransfer,
}

var (
	ErrInvalidState        = errors.New("the operation is not allowed in the current state")
	ErrOperationInProgress = errors.New("another operation is in progress")
	ErrAdminOnly           = errors.New("only administrators may perform this operation in the current state")
	ErrInstanceWaking      = errors.New("the instance is waking up")
	ErrInstanceStopped     = errors.New("the instance is stopped")
)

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
	ActionForceDelete: {adminOnly: []InstanceState{
		StateRunning, StateHibernated, StateStopped, StateFailed, StateArchived, StateUnavailable, StateDeletePending,
	}},
	ActionUndelete: {allowed: []InstanceState{StateDeletePending}},
	ActionRestore:  {allowed: []InstanceState{StateArchived}},
	ActionArchive:  {adminOnly: []InstanceState{StateHibernated, StateStopped}},
	// 仅允许非运行态转移，确保无在线 T3 会话且原所有者会话在下次启动前清除。
	ActionTransfer: {adminOnly: []InstanceState{StateHibernated, StateStopped, StateFailed, StateArchived}},
}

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

// 仅含常规边；等待容量取消与条件排空回退的受限边分别见 CanTransitionOnCancel / CanTransitionOnAbort，不可向常规 Complete 开放。
var instanceTransitions = map[InstanceState][]InstanceState{
	StatePending:       {StateProvisioning, StateFailed},
	StateProvisioning:  {StateStarting, StateFailed},
	StateStarting:      {StateRunning, StateFailed},
	StateRunning:       {StateHibernating, StateRestarting, StateStopping, StateUnavailable, StateSnapshotting, StateRebuilding, StateDeletePending, StateDeleting},
	StateHibernating:   {StateHibernated, StateFailed},
	StateHibernated:    {StateWaking, StateStopped, StateReclaiming, StateUnavailable, StateSnapshotting, StateRebuilding, StateDeletePending, StateDeleting},
	StateWaking:        {StateRunning, StateFailed},
	StateRestarting:    {StateRunning, StateFailed},
	StateStopping:      {StateStopped, StateFailed},
	StateStopped:       {StateStarting, StateReclaiming, StateUnavailable, StateSnapshotting, StateRebuilding, StateDeletePending, StateDeleting},
	StateReclaiming:    {StateArchived, StatePurged, StateHibernated, StateStopped, StateFailed},
	StateArchived:      {StateProvisioning, StatePurged},
	StateFailed:        {StatePending, StateSnapshotting, StateRebuilding, StateDeletePending, StateDeleting},
	StateUnavailable:   {StateRunning, StateHibernated, StateStopped, StateRebuilding, StateDeletePending, StateDeleting},
	StateSnapshotting:  {StateRunning, StateHibernated, StateStopped, StateFailed},
	StateRebuilding:    {StateStarting, StateFailed},
	StateDeletePending: {StateStopped, StateDeleting},
	StateDeleting:      {StatePurged},
}

func CanTransition(from, to InstanceState) bool {
	return slices.Contains(instanceTransitions[from], to)
}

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

// CanTransitionOnAbort 允许空闲休眠或自动重启在停机前条件排空复核失败时安全回退至 running。
func CanTransitionOnAbort(from, to InstanceState) bool {
	switch from {
	case StateHibernating, StateRestarting, StateSnapshotting:
		return to == StateRunning
	}
	return false
}

const MaxKeepAwake = 49 * time.Hour

const DeletionGrace = time.Duration(0)

type InstanceClass struct {
	Key         string
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
}

const DefaultInstanceClass = "standard-2c4g"

type SeedInstanceClass struct {
	InstanceClass
	Name    string
	Default bool
}

// 默认涵盖全部目标类型，防止接入非 Docker 目标后静默无法调度。
func DefaultAllowedTargetTypes() []string {
	return []string{"docker", "kubernetes", "ssh", "sandbox"}
}

func DefaultInstanceClasses() []SeedInstanceClass {
	return []SeedInstanceClass{
		{InstanceClass: InstanceClass{Key: "small-1c2g", CPUMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30}, Name: "Small (1 vCPU, 2 GiB)"},
		{InstanceClass: InstanceClass{Key: DefaultInstanceClass, CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30}, Name: "Standard (2 vCPU, 4 GiB)", Default: true},
		{InstanceClass: InstanceClass{Key: "large-4c8g", CPUMillis: 4000, MemoryBytes: 8 << 30, DiskBytes: 40 << 30}, Name: "Large (4 vCPU, 8 GiB)"},
	}
}

const (
	MinClassCPUMillis   = 250
	MaxClassCPUMillis   = 64_000
	MinClassMemoryBytes = 512 << 20
	MaxClassMemoryBytes = 256 << 30
	MinClassDiskBytes   = 1 << 30
	MaxClassDiskBytes   = 2 << 40
)

var (
	ErrUnknownInstanceClass  = errors.New("unknown instance class")
	ErrInvalidClassKey       = errors.New("key must be 1-63 characters of lowercase letters, digits and hyphens, starting with a letter or digit")
	ErrInvalidClassResources = errors.New("cpu, memory or disk is out of range")
	ErrInvalidTargetTypes    = errors.New("allowed target types must be a non-empty subset of the supported types")
	ErrTargetTypeNotAllowed  = errors.New("target type is not allowed by the instance class")
	ErrSandboxNotSupported   = errors.New("docker targets support the standard and gvisor sandbox levels; ssh targets only standard")
	ErrSandboxBelowMinimum   = errors.New("sandbox level is below the tenant's minimum sandbox level")
)

func TargetTypeAllowed(allowed []string, targetType string) bool {
	return slices.Contains(allowed, targetType)
}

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
	if (slices.Contains(targetTypes, "docker") && level == "kata") || (slices.Contains(targetTypes, "ssh") && level != "standard") {
		return ErrSandboxNotSupported
	}
	if SandboxRank(level) < SandboxRank(tenantMinLevel) {
		return ErrSandboxBelowMinimum
	}
	return nil
}

func SandboxRank(level string) int {
	switch level {
	case "gvisor":
		return 1
	case "kata":
		return 2
	}
	return 0
}

func StrongerSandbox(a, b string) string {
	if SandboxRank(b) > SandboxRank(a) {
		return b
	}
	if a == "" {
		return "standard"
	}
	return a
}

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
	// K8s 成员节点剩余资源；非空时须能放入单个成员，防止总量够但碎片化致 Pod 不可调度。
	Members []Resources
}

type Resources struct {
	CPUMillis   int64
	MemoryBytes int64
}

func (n NodeCandidate) Fits(cpu, memory int64) bool {
	if n.CapacityCPU-n.AllocatedCPU < cpu || n.CapacityMemory-n.AllocatedMemory < memory {
		return false
	}
	if len(n.Members) == 0 {
		return true
	}
	return slices.ContainsFunc(n.Members, func(m Resources) bool { return m.CPUMillis >= cpu && m.MemoryBytes >= memory })
}

var ErrNoCapacity = errors.New("no node has enough free capacity")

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

func SandboxRuntimeFor(level string) string {
	switch level {
	case "gvisor":
		return "runsc"
	case "kata":
		return "kata-runtime"
	}
	return ""
}

type SandboxCandidate struct {
	TargetID       string
	Healthy        bool
	MaxConcurrency int64
	Running        int64
	Limits         SandboxLimits
	ShapeMismatch  string
}

type SandboxLimits struct {
	MaxCPUMillis, MaxMemoryBytes, MaxDiskBytes int64
}

type SandboxSpec struct {
	CPUMillis, MemoryBytes, DiskBytes int64
}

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

type SandboxLimitsError struct {
	Exceeded map[string][]string
	Shape    map[string]string
}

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

func (e *SandboxLimitsError) Unwrap() error { return ErrNoCapacity }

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

// 按优先级列举通用 Kata CRI handler；机密计算/GPU/Firecracker 变体需专有硬件或快照器，不自动选用。
var kataHandlers = []string{
	"kata-runtime", "kata", "kata-qemu", "kata-clh", "kata-qemu-runtime-rs", "kata-clh-runtime-rs", "kata-dragonball",
}

func PreferredKataHandler(handlers []string) string {
	for _, h := range kataHandlers {
		if slices.Contains(handlers, h) {
			return h
		}
	}
	return ""
}
