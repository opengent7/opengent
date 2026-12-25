package domain

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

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

func BuildFinished(phase string) bool {
	switch phase {
	case BuildBuilt, BuildFailed, BuildRejected, BuildCancelled:
		return true
	}
	return false
}

var ErrInvalidBuildTransition = errors.New("invalid build status transition")

var buildPhaseOrder = map[string]int{BuildPreparing: 1, BuildBuilding: 2, BuildScanning: 3, BuildPublishing: 4}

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

func StagingTag(buildID string) string { return "staging-" + strings.ToLower(buildID) }

func (s ImageBuildSettings) BuildDeadline(dispatched time.Time) time.Time {
	return dispatched.Add(time.Duration(s.TotalTimeoutMinutes) * time.Minute)
}

func (s ImageBuildSettings) BuildStepTimeout() time.Duration {
	return time.Duration(s.BuildTimeoutMinutes) * time.Minute
}

func (s ImageBuildSettings) LogLimitBytes() int64 { return int64(s.LogMiB) << 20 }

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

// external: virtiofsd enforces original host UIDs under Kata, preventing rootless BuildKit from reading sub-UID files.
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

func eligibleBuilderRuntime(n BuilderNode, req BuilderRequirements, matchTenant bool) (string, bool) {
	requireSandbox := req.RequireSandbox
	switch {
	case n.Role == "builder" && n.TenantID == req.PoolTenantID:
		requireSandbox = true
	case n.BuildEnabled && req.AllowTenantBuilders && (!matchTenant || n.TenantID == req.TenantID):
	default:
		return "", false
	}
	if a := archOf(req.Platform); a != "" && !slices.Contains(SplitArches(n.Arch), a) {
		return "", false
	}
	rt, ok := BuilderSandboxRuntime(n.TargetType, n.SandboxRuntimes, requireSandbox)
	if !ok {
		return "", false
	}
	totalSlots := BuilderSlots(n, req.CPUMillis, req.MemoryBytes)
	platformSlots := builderSlotsForPlatform(n, req.Platform, req.CPUMillis, req.MemoryBytes)
	if platformSlots <= 0 || n.ActiveBuilds >= totalSlots {
		return "", false
	}
	if n.ActiveByPlatform != nil && req.Platform != "" && n.ActiveByPlatform[req.Platform] >= platformSlots {
		return "", false
	}
	return rt, true
}

func SelectBuilder(nodes []BuilderNode, req BuilderRequirements) (BuilderNode, string, bool) {
	var (
		best    BuilderNode
		runtime string
		found   bool
	)
	for _, n := range nodes {
		rt, ok := eligibleBuilderRuntime(n, req, true)
		if !ok {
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
	req := BuilderRequirements{
		PoolTenantID:        poolTenantID,
		Platform:            platform,
		CPUMillis:           cpuMillis,
		MemoryBytes:         memoryBytes,
		RequireSandbox:      requireSandbox,
		AllowTenantBuilders: allowTenantBuilders,
	}
	for _, n := range nodes {
		if _, ok := eligibleBuilderRuntime(n, req, false); ok {
			return true
		}
	}
	return false
}

func BuildCountsTowardQuota(trigger string) bool {
	return trigger == BuildTriggerManual || trigger == BuildTriggerRevision
}

func BuildMinutesExceeded(usedSeconds int64, limitMinutes *int64) bool {
	if limitMinutes == nil || *limitMinutes > math.MaxInt64/60 {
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
