package domain

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// 自定义镜像的构建流水线（CI3，plan-custom-images.md 第四节）：构建机选择、构建状态机、限额与配额。

// BuildBuilt 表示 publish 已把产物推送到 staging 标签（按 digest 记录）。控制面随即在同一事务中按扫描策略判定，
// 需要在线验证时进入 verifying，否则变为 succeeded 或 rejected；built 只是瞬时状态（CI3 遗留的构建可能停在这里）。
const BuildBuilt = "built"

// 构建失败的错误码（custom_image_builds.error_code；不是 API 错误码）。
const (
	// BuildErrTimeout 表示构建超过执行期限。
	BuildErrTimeout = "BUILD_TIMEOUT"
	// BuildErrFailed 表示镜像构建步骤失败。
	BuildErrFailed = "BUILD_FAILED"
	// BuildErrPrepareFailed 表示构建环境准备失败。
	BuildErrPrepareFailed = "PREPARE_FAILED"
	// BuildErrPublishFailed 表示构建产物推送失败。
	BuildErrPublishFailed = "PUBLISH_FAILED"
	// BuildErrBuilderLost 表示执行构建的节点失联。
	BuildErrBuilderLost = "BUILDER_LOST"
	// BuildErrQuotaExceeded 表示构建受租户配额限制。
	BuildErrQuotaExceeded = "QUOTA_EXCEEDED"
	// BuildErrBaseModified 表示构建产物修改了受保护的基础镜像层。
	BuildErrBaseModified = "IMAGE_BASE_MODIFIED"
	// BuildErrImageTooLarge 表示构建产物超过允许的镜像大小。
	BuildErrImageTooLarge = "IMAGE_TOO_LARGE"
	// BuildErrServiceDisabled 表示镜像构建服务当前不可用。
	BuildErrServiceDisabled = "BUILD_SERVICE_UNAVAILABLE"
	// BuildErrConfigModified 表示构建产物修改了受保护的镜像配置（plan 2.3）。
	BuildErrConfigModified = "IMAGE_CONFIG_MODIFIED"
	// BuildErrProtectedPath 表示镜像修改了受保护路径。
	BuildErrProtectedPath = "IMAGE_PROTECTED_PATH"
	// BuildErrUsersModified 表示镜像修改了受保护用户或占用了保留身份。
	BuildErrUsersModified = "IMAGE_USERS_MODIFIED"
	// BuildErrSmokeFailed 表示镜像冒烟检查失败。
	BuildErrSmokeFailed = "IMAGE_SMOKE_FAILED"
	// BuildErrScanBlocked 表示镜像安全扫描触发阻止策略。
	BuildErrScanBlocked = "IMAGE_SCAN_BLOCKED"
	// BuildErrScanFailed 表示安全扫描本身未能完成。
	BuildErrScanFailed = "IMAGE_SCAN_FAILED"
	// BuildErrVerificationFailed 表示镜像在线验证失败。
	BuildErrVerificationFailed = "IMAGE_VERIFICATION_FAILED"
	// BuildErrVerificationNotConfigured：租户策略要求租户公用镜像必须在线验证，而镜像没有设置验证项目（第 65 项）。
	BuildErrVerificationNotConfigured = "VERIFICATION_NOT_CONFIGURED"
)

// BuildDispatched 报告构建是否已派发到构建机且尚未结束（占用租户并发与构建机容量）。
func BuildDispatched(status string) bool {
	switch status {
	case BuildPreparing, BuildBuilding, BuildScanning, BuildPublishing:
		return true
	}
	return false
}

// BuildFinished 报告构建机回报的阶段是否是结束状态。
func BuildFinished(phase string) bool {
	switch phase {
	case BuildBuilt, BuildFailed, BuildRejected, BuildCancelled:
		return true
	}
	return false
}

// ErrInvalidBuildTransition 表示构建机回报的阶段不能从当前状态到达（重复、乱序或已结束的构建）。
var ErrInvalidBuildTransition = errors.New("invalid build status transition")

var buildPhaseOrder = map[string]int{BuildPreparing: 1, BuildBuilding: 2, BuildScanning: 3, BuildPublishing: 4}

// NextBuildStatus 判定构建机回报的阶段能否写入：进行中的阶段只能前进（preparing → building → scanning → publishing，
// 重新扫描跳过 building 与 publishing），
// 结束状态可以从任一进行中阶段到达（排队中的构建只能由控制面取消）；已结束的构建不再变化。
func NextBuildStatus(current, reported string) (string, error) {
	if !BuildDispatched(current) {
		return current, fmt.Errorf("%w: build is %s", ErrInvalidBuildTransition, current)
	}
	if BuildFinished(reported) {
		return reported, nil
	}
	next, ok := buildPhaseOrder[reported]
	if !ok {
		return current, fmt.Errorf("%w: unknown phase %q", ErrInvalidBuildTransition, reported)
	}
	if next <= buildPhaseOrder[current] {
		return current, fmt.Errorf("%w: %s after %s", ErrInvalidBuildTransition, reported, current)
	}
	return reported, nil
}

// StagingTag 返回构建产物在仓库中的 staging 标签（只为排查；实例与后续步骤按 digest 引用）。
func StagingTag(buildID string) string { return "staging-" + strings.ToLower(buildID) }

// BuildDeadline 返回整次构建的截止时间。
func (s ImageBuildSettings) BuildDeadline(dispatched time.Time) time.Time {
	return dispatched.Add(time.Duration(s.TotalTimeoutMinutes) * time.Minute)
}

// BuildStepTimeout 返回构建步骤的时长上限。
func (s ImageBuildSettings) BuildStepTimeout() time.Duration {
	return time.Duration(s.BuildTimeoutMinutes) * time.Minute
}

// LogLimitBytes 返回单次构建的日志上限。
func (s ImageBuildSettings) LogLimitBytes() int64 { return int64(s.LogMiB) << 20 }

// MaxBuildLogChunk 是一个日志分块的上限（与 custom_image_build_logs 的 CHECK 一致）。
const MaxBuildLogChunk = 64 << 10

// 构建机选择

// BuilderMember 是 K8s / K3s 构建集群中单个就绪成员节点的可分配容量与架构。
type BuilderMember struct {
	Arch                   string
	CPUMillis, MemoryBytes int64
}

// BuilderNode 是一台候选构建机节点。
type BuilderNode struct {
	ID, TenantID, TargetID string
	// TargetType 是节点所属目标的类型（docker / kubernetes）：Docker 构建机不使用 Kata（见 BuilderSandboxRuntime）。
	TargetType             string
	Arch                   string
	SandboxRuntimes        []string
	CPUMillis, MemoryBytes int64
	// Members 是完整 K8s / K3s 集群快照中的就绪成员节点（可选；非空时按单节点能容纳的构建 Pod 数上限计算）。
	Members []BuilderMember
	// Role 与 BuildEnabled 来自目标：role = builder 的目标属于平台资源池租户、服务全部租户；build_enabled 的租户机器只
	// 构建本租户的镜像，并且只在部署允许租户机器兼作构建机时使用（单租户部署）。
	Role         string
	BuildEnabled bool
	ActiveBuilds int
	// ActiveByPlatform 是节点上各构建平台（linux/amd64、linux/arm64）进行中的构建数（可选；非空时混合架构 K8s 集群按各架构独立核对槽位）。
	ActiveByPlatform map[string]int
}

// BuilderRequirements 是一次构建对构建机的要求。
type BuilderRequirements struct {
	TenantID string
	// PoolTenantID 是平台资源池租户（构建机角色的目标登记在它名下）。
	PoolTenantID string
	Platform     string
	CPUMillis    int64
	MemoryBytes  int64
	// RequireSandbox 为真时只选择有 gVisor / Kata 运行时的节点（多租户部署的默认，D-081）；资源池构建机不受它影响，
	// 总是要求沙箱运行时（SelectBuilder）。
	RequireSandbox bool
	// AllowTenantBuilders 为真时 build_enabled 的租户机器可以构建本租户的镜像。
	AllowTenantBuilders bool
}

// kataRuntimes 是 Kata Containers 在 Docker 中常见的运行时名称。
var kataRuntimes = []string{"kata", "kata-runtime", "kata-qemu", "kata-clh", "kata-fc", "io.containerd.kata.v2"}

// BuilderSandboxRuntime 返回构建容器使用的运行时：优先 gVisor（runsc），其次 Kata；都没有时 require 为真则不可用，
// 否则为空（节点默认 runc）。
//
// Kata 只用于 K8s / K3s 构建机（emptyDir 可以按 emptydir_mode = "block-plain" 成为客户机中的块设备）。Docker 构建机上
// Kata 容器的卷与根文件系统总是经 virtio-fs 共享，virtiofsd 按客户机中的原始 UID 检查权限，rootless BuildKit 读不了
// 基础镜像中子 UID 所有的文件，构建一律失败（2026-10-26 测试机验收），因此 Docker 节点只上报 Kata 时视为没有沙箱运行时。
func BuilderSandboxRuntime(targetType string, runtimes []string, require bool) (string, bool) {
	if slices.Contains(runtimes, "runsc") {
		return "runsc", true
	}
	if targetType != "docker" {
		for _, k := range kataRuntimes {
			if slices.Contains(runtimes, k) {
				return k, true
			}
		}
	}
	if require {
		return "", false
	}
	return "", true
}

// archOf 把 linux/amd64 转为节点上报的 GOARCH。
func archOf(platform string) string {
	_, arch, _ := strings.Cut(platform, "/")
	return arch
}

// BuilderSlots 返回节点可以同时执行的构建数：按 CPU 与内存各自能容纳的构建容器数取小；非集群节点在容量未知或不足一整份限额时仍允许
// 1 个构建（Docker 仅设 cgroup 上限），K8s / K3s 集群构建 Pod 申请完整 requests，装不下一份时为 0。
func BuilderSlots(n BuilderNode, cpuMillis, memoryBytes int64) int {
	return builderSlotsForPlatform(n, "", cpuMillis, memoryBytes)
}

func builderSlotsForPlatform(n BuilderNode, platform string, cpuMillis, memoryBytes int64) int {
	if n.TargetType == "kubernetes" && (n.CPUMillis <= 0 || n.MemoryBytes <= 0) {
		return 0
	}
	slots := 1 << 20
	if cpuMillis > 0 && n.CPUMillis > 0 {
		slots = min(slots, int(n.CPUMillis/cpuMillis))
	}
	if memoryBytes > 0 && n.MemoryBytes > 0 {
		slots = min(slots, int(n.MemoryBytes/memoryBytes))
	}
	if slots == 1<<20 {
		slots = 1
	}
	if n.TargetType == "kubernetes" {
		if len(n.Members) > 0 {
			targetArch := archOf(platform)
			memberSlots := 0
			for _, m := range n.Members {
				if targetArch != "" && m.Arch != "" && !NodeSupportsArch(m.Arch, targetArch) {
					continue
				}
				ms := 1 << 20
				if cpuMillis > 0 {
					ms = min(ms, int(m.CPUMillis/cpuMillis))
				}
				if memoryBytes > 0 {
					ms = min(ms, int(m.MemoryBytes/memoryBytes))
				}
				if ms == 1<<20 {
					ms = 1
				}
				memberSlots += max(ms, 0)
			}
			slots = min(slots, memberSlots)
		}
		return max(slots, 0)
	}
	return max(slots, 1)
}

// SelectBuilder 从候选节点中选择一台：租户可以使用、架构相同、满足沙箱要求、还有空闲容量；按进行中构建最少、
// 其次按输入顺序（节点创建顺序）。返回选中的节点与构建容器的运行时。
func SelectBuilder(nodes []BuilderNode, req BuilderRequirements) (BuilderNode, string, bool) {
	var (
		best    BuilderNode
		runtime string
		found   bool
	)
	for _, n := range nodes {
		// 资源池构建机为全部租户执行不可信的 Dockerfile，始终要求沙箱运行时；关闭 RequireSandbox 只放宽本租户自己的机器。
		requireSandbox := req.RequireSandbox
		switch {
		case n.Role == "builder" && n.TenantID == req.PoolTenantID:
			requireSandbox = true
		case n.BuildEnabled && req.AllowTenantBuilders && n.TenantID == req.TenantID:
		default:
			continue
		}
		if a := archOf(req.Platform); a != "" && !slices.Contains(SplitArches(n.Arch), a) {
			continue
		}
		rt, ok := BuilderSandboxRuntime(n.TargetType, n.SandboxRuntimes, requireSandbox)
		if !ok {
			continue
		}
		totalSlots := BuilderSlots(n, req.CPUMillis, req.MemoryBytes)
		platformSlots := builderSlotsForPlatform(n, req.Platform, req.CPUMillis, req.MemoryBytes)
		if platformSlots <= 0 || n.ActiveBuilds >= totalSlots {
			continue
		}
		if n.ActiveByPlatform != nil && req.Platform != "" && n.ActiveByPlatform[req.Platform] >= platformSlots {
			continue
		}
		if !found || n.ActiveBuilds < best.ActiveBuilds {
			best, runtime, found = n, rt, true
		}
	}
	return best, runtime, found
}

// BuilderPlatformHasSlot 报告候选构建机中是否至少有一台仍可承接指定架构的新构建，用于派发扫描跳过已无空闲槽位的架构。
func BuilderPlatformHasSlot(
	nodes []BuilderNode, platform, poolTenantID string, cpuMillis, memoryBytes int64, requireSandbox, allowTenantBuilders bool,
) bool {
	wantArch := archOf(platform)
	for _, n := range nodes {
		needSandbox := requireSandbox
		switch {
		case n.Role == "builder" && n.TenantID == poolTenantID:
			needSandbox = true
		case n.BuildEnabled && allowTenantBuilders:
		default:
			continue
		}
		if wantArch != "" && !slices.Contains(SplitArches(n.Arch), wantArch) {
			continue
		}
		if _, ok := BuilderSandboxRuntime(n.TargetType, n.SandboxRuntimes, needSandbox); !ok {
			continue
		}
		totalSlots := BuilderSlots(n, cpuMillis, memoryBytes)
		platformSlots := builderSlotsForPlatform(n, platform, cpuMillis, memoryBytes)
		if platformSlots <= 0 || n.ActiveBuilds >= totalSlots {
			continue
		}
		if n.ActiveByPlatform != nil && platform != "" && n.ActiveByPlatform[platform] >= platformSlots {
			continue
		}
		return true
	}
	return false
}

// 并发与配额

// BuildCountsTowardQuota 报告构建耗时是否计入租户的构建分钟配额（第 45 项：Runtime 发布或拉黑触发的自动重建、重扫只计量）。
func BuildCountsTowardQuota(trigger string) bool {
	return trigger == BuildTriggerManual || trigger == BuildTriggerRevision
}

// BuildMinutesExceeded 报告本月已用构建秒数是否已达到配额（limit 为 nil 表示不限）。
func BuildMinutesExceeded(usedSeconds int64, limitMinutes *int64) bool {
	if limitMinutes == nil || *limitMinutes > math.MaxInt64/60 {
		// 上限换算后超过 int64 时，任何可表示的已用秒数都不可能达到它。
		return false
	}
	return usedSeconds >= *limitMinutes*60
}

// QuotaMonthStart 返回构建分钟配额的统计起点（UTC 自然月）。
func QuotaMonthStart(now time.Time) time.Time {
	n := now.UTC()
	return time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// LogRetentionCutoff 返回构建日志的保留截止时间：早于它写入的分块被清扫任务删除。
func (s ImageBuildSettings) LogRetentionCutoff(now time.Time) time.Time {
	return now.Add(-time.Duration(s.LogRetentionDays) * 24 * time.Hour)
}

// ErrBaseLayersModified 表示产物的前若干层与基础镜像不同（只允许在基础镜像之上追加层，plan 2.3 第 1 点）。
var ErrBaseLayersModified = errors.New("image does not start with the base image layers")

// CheckBaseLayers 校验产物的层以基础镜像的层为前缀，返回新增层的下标起点。
func CheckBaseLayers(base, built []string) (int, error) {
	if len(built) < len(base) {
		return 0, ErrBaseLayersModified
	}
	for i, d := range base {
		if built[i] != d {
			return 0, ErrBaseLayersModified
		}
	}
	return len(base), nil
}
