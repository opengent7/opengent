package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	SeverityCritical = "CRITICAL"
	SeverityHigh     = "HIGH"
	SeverityMedium   = "MEDIUM"
	SeverityLow      = "LOW"
	SeverityUnknown  = "UNKNOWN"
	SeverityNone     = "NONE"
)

var Severities = []string{SeverityCritical, SeverityHigh, SeverityMedium, SeverityLow, SeverityUnknown}

var severityRank = map[string]int{SeverityCritical: 4, SeverityHigh: 3, SeverityMedium: 2, SeverityLow: 1, SeverityUnknown: 0}

// 数值越小阻断越严（LOW=1 最严，NONE 最宽不阻断）。
var thresholdRank = map[string]int{SeverityCritical: 4, SeverityHigh: 3, SeverityMedium: 2, SeverityLow: 1, SeverityNone: 5}

func ValidBlockSeverity(s string) bool {
	_, ok := thresholdRank[s]
	return ok
}

func SeverityRank(s string) int { return severityRank[strings.ToUpper(s)] }

func NormalizeSeverity(s string) string {
	s = strings.ToUpper(s)
	if _, ok := severityRank[s]; ok {
		return s
	}
	return SeverityUnknown
}

type ScanPolicy struct {
	BlockSeverity string `json:"block_severity"`
	BlockUnfixed  bool   `json:"block_unfixed"`
	AllowWaiver   bool   `json:"allow_waiver"`
}

func (s ImageBuildSettings) PlatformScanFloor() ScanPolicy {
	return ScanPolicy{BlockSeverity: s.ScanMinBlockSeverity, BlockUnfixed: s.ScanBlockUnfixed, AllowWaiver: s.AllowScanWaiver}
}

func EffectiveScanPolicy(platform ImageBuildSettings, tenant ImagePolicy) ScanPolicy {
	floor := platform.PlatformScanFloor()
	sev := tenant.ScanBlockSeverity
	if !ValidBlockSeverity(sev) || thresholdRank[floor.BlockSeverity] < thresholdRank[sev] {
		sev = floor.BlockSeverity
	}
	return ScanPolicy{
		BlockSeverity: sev,
		BlockUnfixed:  tenant.ScanBlockUnfixed || floor.BlockUnfixed,
		AllowWaiver:   tenant.AllowScanWaiver && floor.AllowWaiver,
	}
}

var ErrPolicyBelowFloor = errors.New("image policy is looser than the platform floor")

type PolicyFloorViolation struct {
	Field string
	Floor any
}

func CheckImagePolicyFloor(platform ImageBuildSettings, tenant ImagePolicy) []PolicyFloorViolation {
	floor := platform.PlatformScanFloor()
	var out []PolicyFloorViolation
	if thresholdRank[tenant.ScanBlockSeverity] > thresholdRank[floor.BlockSeverity] {
		out = append(out, PolicyFloorViolation{Field: "scan_block_severity", Floor: floor.BlockSeverity})
	}
	if floor.BlockUnfixed && !tenant.ScanBlockUnfixed {
		out = append(out, PolicyFloorViolation{Field: "scan_block_unfixed", Floor: true})
	}
	if !floor.AllowWaiver && tenant.AllowScanWaiver {
		out = append(out, PolicyFloorViolation{Field: "allow_scan_waiver", Floor: false})
	}
	return append(out, checkSwitchFloor(platform, tenant)...)
}

type Vulnerability struct {
	ID        string `json:"id"`
	Pkg       string `json:"pkg"`
	Installed string `json:"installed"`
	Fixed     string `json:"fixed"`
	Severity  string `json:"severity"`
	Status    string `json:"status"`
	Base      bool   `json:"base"`
	Target    string `json:"target"`
	Type      string `json:"type"`
	Title     string `json:"title"`
}

func (v Vulnerability) Blocks(p ScanPolicy) bool {
	t := thresholdRank[p.BlockSeverity]
	if v.Base || t > severityRank[SeverityCritical] {
		return false
	}
	return SeverityRank(v.Severity) >= t && SeverityRank(v.Severity) > 0 && (v.Fixed != "" || p.BlockUnfixed)
}

type ScanResult struct {
	OK bool
	// 固定失败原因码，不含原始扫描器输出。
	Error       string
	DBUpdatedAt time.Time
	JavaDB      bool
	Total       int
	Truncated   bool
	Vulns       []Vulnerability
}

const (
	ScanPending = "pending"
	ScanPassed  = "passed"
	ScanBlocked = "blocked"
	ScanWaived  = "waived"
	ScanFailed  = "failed"
)

const ScanDBStaleAfter = 7 * 24 * time.Hour

// 截断仍安全：构建机须将新增层高危漏洞前置。
func EvaluateScan(r ScanResult, p ScanPolicy) (string, int) {
	if !r.OK {
		return ScanFailed, 0
	}
	n := 0
	for _, v := range r.Vulns {
		if v.Blocks(p) {
			n++
		}
	}
	if n > 0 {
		return ScanBlocked, n
	}
	return ScanPassed, 0
}

func ScanSummary(r ScanResult, p ScanPolicy, now time.Time) map[string]any {
	count := func() map[string]int {
		m := map[string]int{}
		for _, s := range Severities {
			m[s] = 0
		}
		return m
	}
	added, base := count(), count()
	for _, v := range r.Vulns {
		if v.Base {
			base[NormalizeSeverity(v.Severity)]++
		} else {
			added[NormalizeSeverity(v.Severity)]++
		}
	}
	_, blocking := EvaluateScan(r, p)
	out := map[string]any{
		"added": added, "base": base, "blocking": blocking, "total": r.Total, "truncated": r.Truncated,
		"java_db": r.JavaDB, "policy": p,
	}
	if !r.DBUpdatedAt.IsZero() {
		out["db_updated_at"] = r.DBUpdatedAt.UTC().Format(time.RFC3339)
		out["db_stale"] = now.Sub(r.DBUpdatedAt) > ScanDBStaleAfter
	}
	if !r.OK {
		out["error"] = r.Error
	}
	return out
}

var ErrScanNotWaivable = errors.New("the build is not blocked by the scan policy")

var ErrScanWaiverDisabled = errors.New("scan waivers are disabled by policy")

func CheckScanWaiver(status, scanStatus, errorCode string, p ScanPolicy) error {
	if status != BuildRejected || scanStatus != ScanBlocked || errorCode != BuildErrScanBlocked {
		return ErrScanNotWaivable
	}
	if !p.AllowWaiver {
		return ErrScanWaiverDisabled
	}
	return nil
}

func RescanSourceAllowed(status, scanStatus, imageRef string) bool {
	if imageRef == "" {
		return false
	}
	switch status {
	case BuildSucceeded, BuildBuilt:
		return true
	case BuildRejected:
		return scanStatus == ScanBlocked || scanStatus == ScanFailed
	}
	return false
}

const (
	VerificationPending = "pending"
	VerificationSkipped = "skipped"
	VerificationRunning = "running"
	VerificationPassed  = "passed"
	VerificationFailed  = "failed"
)

func VerificationRequired(mode, trigger string, revisionVerified bool) bool {
	switch mode {
	case VerificationModeNever:
		return false
	case VerificationModeEveryBuild:
		return true
	}
	if trigger == BuildTriggerRuntimePublished || trigger == BuildTriggerRuntimeBlocked {
		return false
	}
	return !revisionVerified
}

type ImageVerifier struct {
	ProjectID, OwnerID, InstanceClass string
}

func ResolveImageVerifier(configured ImageVerifier, imageProjectID, buildCreator string) (ImageVerifier, bool) {
	if configured.ProjectID != "" && configured.OwnerID != "" {
		return configured, true
	}
	if imageProjectID != "" && buildCreator != "" {
		return ImageVerifier{ProjectID: imageProjectID, OwnerID: buildCreator, InstanceClass: configured.InstanceClass}, true
	}
	return ImageVerifier{}, false
}

var imageTagUnsafe = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

func ImageTag(revision int32, runtimeVersion, platform string) string {
	v := strings.Trim(imageTagUnsafe.ReplaceAllString(runtimeVersion, "-"), "-.")
	if v == "" {
		v = "runtime"
	}
	tag := fmt.Sprintf("r%d-%s-%s", revision, v, archOf(platform))
	if len(tag) > 128 {
		tag = tag[:128]
	}
	return tag
}
