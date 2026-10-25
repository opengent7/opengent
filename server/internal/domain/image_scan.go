package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// 自定义镜像的漏洞扫描策略、发布与在线验证规则（CI4，plan-custom-images.md 第六节、第 42 / 43 项）。

// 漏洞严重级别（Trivy）与阻断阈值。阈值 NONE 表示不阻断。
const (
	// SeverityCritical 表示严重漏洞级别。
	SeverityCritical = "CRITICAL"
	// SeverityHigh 表示高危漏洞级别。
	SeverityHigh = "HIGH"
	// SeverityMedium 表示中危漏洞级别。
	SeverityMedium = "MEDIUM"
	// SeverityLow 表示低危漏洞级别。
	SeverityLow = "LOW"
	// SeverityUnknown 表示扫描器未识别出漏洞严重性。
	SeverityUnknown = "UNKNOWN"
	// SeverityNone 表示不按漏洞严重性阻止镜像。
	SeverityNone = "NONE"
)

// Severities 是报告中的严重级别，从高到低。
var Severities = []string{SeverityCritical, SeverityHigh, SeverityMedium, SeverityLow, SeverityUnknown}

var severityRank = map[string]int{SeverityCritical: 4, SeverityHigh: 3, SeverityMedium: 2, SeverityLow: 1, SeverityUnknown: 0}

// thresholdRank 是阈值的排名：越小越严格；NONE 最宽松（不阻断）。
var thresholdRank = map[string]int{SeverityCritical: 4, SeverityHigh: 3, SeverityMedium: 2, SeverityLow: 1, SeverityNone: 5}

// ValidBlockSeverity 报告阻断阈值是否合法（CRITICAL / HIGH / MEDIUM / LOW / NONE）。
func ValidBlockSeverity(s string) bool {
	_, ok := thresholdRank[s]
	return ok
}

// SeverityRank 返回漏洞严重级别的排名（未知的级别按 UNKNOWN）。
func SeverityRank(s string) int { return severityRank[strings.ToUpper(s)] }

// NormalizeSeverity 把报告中的严重级别规范为五个取值之一。
func NormalizeSeverity(s string) string {
	s = strings.ToUpper(s)
	if _, ok := severityRank[s]; ok {
		return s
	}
	return SeverityUnknown
}

// ScanPolicy 是执行时的扫描策略（租户策略叠加平台下限）。
type ScanPolicy struct {
	BlockSeverity string `json:"block_severity"`
	BlockUnfixed  bool   `json:"block_unfixed"`
	AllowWaiver   bool   `json:"allow_waiver"`
}

// PlatformScanFloor 返回平台下限（租户不能放宽）。
func (s ImageBuildSettings) PlatformScanFloor() ScanPolicy {
	return ScanPolicy{BlockSeverity: s.ScanMinBlockSeverity, BlockUnfixed: s.ScanBlockUnfixed, AllowWaiver: s.AllowScanWaiver}
}

// EffectiveScanPolicy 叠加租户策略与平台下限：阈值取更严格者，阻断无修复版本与禁止豁免取更严格者。平台下限在租户设置
// 之后提高时，执行时同样按更严格的一方。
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

// ErrPolicyBelowFloor 表示租户策略比平台下限宽松。
var ErrPolicyBelowFloor = errors.New("image policy is looser than the platform floor")

// PolicyFloorViolation 是租户策略中比平台下限宽松的一项。
type PolicyFloorViolation struct {
	Field string
	Floor any
}

// CheckImagePolicyFloor 返回租户策略中比平台下限宽松的项（为空表示满足下限）。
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

// Vulnerability 是扫描报告中的一条漏洞（构建机解析 Trivy 报告后上报的固定字段）。
type Vulnerability struct {
	ID        string `json:"id"`
	Pkg       string `json:"pkg"`
	Installed string `json:"installed"`
	Fixed     string `json:"fixed"`
	Severity  string `json:"severity"`
	Status    string `json:"status"`
	// Base 表示漏洞在基础镜像（Runtime）的层中：属于平台，只展示不阻断（plan 6.1）。
	Base   bool   `json:"base"`
	Target string `json:"target"`
	Type   string `json:"type"`
	Title  string `json:"title"`
}

// Blocks 报告这条漏洞是否按策略阻断：只看新增层；达到阈值；有修复版本，或策略要求连无修复版本的也阻断。
func (v Vulnerability) Blocks(p ScanPolicy) bool {
	t := thresholdRank[p.BlockSeverity]
	if v.Base || t > severityRank[SeverityCritical] {
		return false
	}
	return SeverityRank(v.Severity) >= t && SeverityRank(v.Severity) > 0 && (v.Fixed != "" || p.BlockUnfixed)
}

// ScanResult 是一次扫描的结果。
type ScanResult struct {
	OK bool
	// Error 是扫描失败的固定原因（不含扫描器输出）。
	Error string
	// DBUpdatedAt 是漏洞库的更新时间（零值表示未知）。
	DBUpdatedAt time.Time
	JavaDB      bool
	Total       int
	Truncated   bool
	Vulns       []Vulnerability
}

// 扫描状态（custom_image_builds.scan_status）。
const (
	// ScanPending 表示镜像等待安全扫描结论。
	ScanPending = "pending"
	// ScanPassed 表示扫描结果符合当前策略。
	ScanPassed = "passed"
	// ScanBlocked 表示扫描结果触发阻止策略。
	ScanBlocked = "blocked"
	// ScanWaived 表示扫描阻止结果已获人工豁免。
	ScanWaived = "waived"
	// ScanFailed 表示扫描过程失败，无法获得有效结论。
	ScanFailed = "failed"
)

// ScanDBStaleAfter 是漏洞库多久没有更新后在报告中提示（plan 6.1：离线部署的库过期 7 天后提示）。
const ScanDBStaleAfter = 7 * 24 * time.Hour

// EvaluateScan 按策略判定扫描结果，返回扫描状态与阻断的漏洞数：扫描失败一律阻断（failed，可重新扫描）；新增层有阻断级
// 漏洞为 blocked；否则 passed。上报的明细可能被截断，截断时按总数无法确认的部分不影响判定（构建机把严重级别高、新增层的
// 漏洞排在前面，阻断级漏洞不会被截掉，除非超过上限，此时已足以阻断）。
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

// ScanSummary 返回扫描摘要（custom_image_builds.scan_summary）：新增层与基础层按严重级别的数量、阻断数、判定策略、
// 漏洞库时间与是否过期、是否扫描了 Java 归档。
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

// ErrScanNotWaivable 表示构建不在可豁免的状态（只有被扫描策略拒绝的构建可以豁免；扫描失败要重新扫描）。
var ErrScanNotWaivable = errors.New("the build is not blocked by the scan policy")

// ErrScanWaiverDisabled 表示租户策略或平台下限禁止豁免。
var ErrScanWaiverDisabled = errors.New("scan waivers are disabled by policy")

// CheckScanWaiver 判定能否豁免构建的扫描阻断。
func CheckScanWaiver(status, scanStatus, errorCode string, p ScanPolicy) error {
	if status != BuildRejected || scanStatus != ScanBlocked || errorCode != BuildErrScanBlocked {
		return ErrScanNotWaivable
	}
	if !p.AllowWaiver {
		return ErrScanWaiverDisabled
	}
	return nil
}

// RescanSourceAllowed 报告构建能否作为重新扫描的源：产物已推送且未回收（成功、遗留的 built，或被扫描拒绝 / 扫描失败）。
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

// 在线验证状态（custom_image_builds.verification_status）。
const (
	// VerificationPending 表示镜像等待在线验证。
	VerificationPending = "pending"
	// VerificationSkipped 表示当前策略无需在线验证。
	VerificationSkipped = "skipped"
	// VerificationRunning 表示在线验证正在进行。
	VerificationRunning = "running"
	// VerificationPassed 表示在线验证已通过。
	VerificationPassed = "passed"
	// VerificationFailed 表示在线验证未通过。
	VerificationFailed = "failed"
)

// VerificationRequired 报告扫描通过（或已豁免）的构建是否需要在线验证（第 42 项，mode 是叠加平台下限后的频率）：
//   - first_build_per_revision（默认）：Runtime 发布或拉黑触发的自动重建只做结构检查与冒烟；修订已有通过验证的构建时不再
//     验证；其余（修订的首个手动、修订触发或重新扫描的构建）需要验证；
//   - every_build：每个构建都验证（包括自动重建与重新扫描）；
//   - never：都不做在线验证（结构检查、冒烟与扫描照常）。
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

// ImageVerifier 是在线验证用的项目、所有者与规格。
type ImageVerifier struct {
	ProjectID, OwnerID, InstanceClass string
}

// ResolveImageVerifier 选择在线验证的项目与所有者（plan 6.3）：镜像设置中指定的优先；项目自用镜像默认用该项目与构建的
// 发起人；租户公用镜像没有设置时不能验证（返回 false，跳过在线验证）。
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

// ImageTag 返回成功构建在仓库中的排查标签 r<修订>-<Runtime 版本>-<架构>（只为排查，实例按 digest 引用；不合法的字符
// 换成连字符，总长不超过 128）。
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
