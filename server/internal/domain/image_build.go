package domain

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// publish 推 staging 后的瞬时状态（同事务推进），仅历史遗留构建可能停留。
const BuildBuilt = "built"

const (
	BuildErrTimeout                   = "BUILD_TIMEOUT"
	BuildErrFailed                    = "BUILD_FAILED"
	BuildErrPrepareFailed             = "PREPARE_FAILED"
	BuildErrPublishFailed             = "PUBLISH_FAILED"
	BuildErrBuilderLost               = "BUILDER_LOST"
	BuildErrQuotaExceeded             = "QUOTA_EXCEEDED"
	BuildErrBaseModified              = "IMAGE_BASE_MODIFIED"
	BuildErrImageTooLarge             = "IMAGE_TOO_LARGE"
	BuildErrServiceDisabled           = "BUILD_SERVICE_UNAVAILABLE"
	BuildErrConfigModified            = "IMAGE_CONFIG_MODIFIED"
	BuildErrProtectedPath             = "IMAGE_PROTECTED_PATH"
	BuildErrUsersModified             = "IMAGE_USERS_MODIFIED"
	BuildErrSmokeFailed               = "IMAGE_SMOKE_FAILED"
	BuildErrScanBlocked               = "IMAGE_SCAN_BLOCKED"
	BuildErrScanFailed                = "IMAGE_SCAN_FAILED"
	BuildErrVerificationFailed        = "IMAGE_VERIFICATION_FAILED"
	BuildErrVerificationNotConfigured = "VERIFICATION_NOT_CONFIGURED"
)

func BuildDispatched(status string) bool {
	switch status {
	case BuildPreparing, BuildBuilding, BuildScanning, BuildPublishing:
		return true
	}
	return false
}

// 仅指构建机侧工作结束，不含控制面终态 succeeded。
func BuildFinished(phase string) bool {
	switch phase {
	case BuildBuilt, BuildFailed, BuildRejected, BuildCancelled:
		return true
	}
	return false
}

var ErrInvalidBuildTransition = errors.New("invalid build status transition")

var buildPhaseOrder = map[string]int{BuildPreparing: 1, BuildBuilding: 2, BuildScanning: 3, BuildPublishing: 4}

// 进行中阶段单调前进（重扫可跳过 building/publishing），排队与终态拒收回报。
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

// 仅用于排查，实例与后续步骤必须按 digest 引用。
func StagingTag(buildID string) string { return "staging-" + strings.ToLower(buildID) }

func (s ImageBuildSettings) BuildDeadline(dispatched time.Time) time.Time {
	return dispatched.Add(time.Duration(s.TotalTimeoutMinutes) * time.Minute)
}

func (s ImageBuildSettings) BuildStepTimeout() time.Duration {
	return time.Duration(s.BuildTimeoutMinutes) * time.Minute
}

func (s ImageBuildSettings) LogLimitBytes() int64 { return int64(s.LogMiB) << 20 }

// 须与 custom_image_build_logs 的 CHECK 约束一致。
const MaxBuildLogChunk = 64 << 10

type BuilderMember struct {
	Arch                   string
	CPUMillis, MemoryBytes int64
}

type BuilderNode struct {
	ID, TenantID, TargetID string
	TargetType             string
	Arch                   string
	SandboxRuntimes        []string
	CPUMillis, MemoryBytes int64
	Members                []BuilderMember
	Role                   string
	BuildEnabled           bool
	ActiveBuilds           int
	ActiveByPlatform       map[string]int
}

type BuilderRequirements struct {
	TenantID            string
	PoolTenantID        string
	Platform            string
	CPUMillis           int64
	MemoryBytes         int64
	RequireSandbox      bool
	AllowTenantBuilders bool
}

var kataRuntimes = []string{"kata", "kata-runtime", "kata-qemu", "kata-clh", "kata-fc", "io.containerd.kata.v2"}

// Docker 构建机禁 Kata：virtiofsd 按原始 UID 鉴权会导致 rootless BuildKit 无法读子 UID 文件（K8s 走 emptyDir 无此问题）。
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

func archOf(platform string) string {
	_, arch, _ := strings.Cut(platform, "/")
	return arch
}

// Docker 仅设 cgroup 上限至少 1 槽位；K8s Pod 申请完整 requests，不足 1 份为 0。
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

func SelectBuilder(nodes []BuilderNode, req BuilderRequirements) (BuilderNode, string, bool) {
	var (
		best    BuilderNode
		runtime string
		found   bool
	)
	for _, n := range nodes {
		// 资源池执行全租户不可信 Dockerfile，始终强制沙箱（RequireSandbox 仅放宽租户自建机）。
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

// Runtime 自动重建与重扫只计量不扣构建分钟配额。
func BuildCountsTowardQuota(trigger string) bool {
	return trigger == BuildTriggerManual || trigger == BuildTriggerRevision
}

func BuildMinutesExceeded(usedSeconds int64, limitMinutes *int64) bool {
	if limitMinutes == nil || *limitMinutes > math.MaxInt64/60 {
		// 换算后溢出 int64 时任何已用秒数都不可能超限。
		return false
	}
	return usedSeconds >= *limitMinutes*60
}

func QuotaMonthStart(now time.Time) time.Time {
	n := now.UTC()
	return time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func (s ImageBuildSettings) LogRetentionCutoff(now time.Time) time.Time {
	return now.Add(-time.Duration(s.LogRetentionDays) * 24 * time.Hour)
}

var ErrBaseLayersModified = errors.New("image does not start with the base image layers")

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
