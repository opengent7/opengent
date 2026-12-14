package domain

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
)

const (
	AgentAutoPublishOff    = "off"
	AgentAutoPublishBeta   = "beta"
	AgentAutoPublishStable = "stable"
)

const (
	DefaultAgentAutoPublishCooldownHours = 48
	MinAgentAutoPublishCooldownHours     = 0
	MaxAgentAutoPublishCooldownHours     = 720
	DefaultAgentVersionSyncInterval      = 6 * time.Hour
)

const (
	TenantAgentUpgradeKeep         = "keep"
	TenantAgentUpgradeFollowLatest = "follow_latest"
)

const (
	VersionSourceVersion       = "version"
	VersionSourceImage         = "image"
	VersionSourceOverride      = "override"
	VersionSourceFallbackImage = "fallback_image"
	VersionSourceNone          = "none"
)

const (
	VersionWarningNoCompatible        = "no_compatible_version"
	VersionWarningRecordedInvalidated = "recorded_version_invalidated"
)

var (
	ErrInvalidAgentSemver   = errors.New("version must be valid semver, e.g. 2.1.300")
	ErrInvalidVersionRange  = errors.New("version range must be a valid semver constraint of at most 128 characters")
	ErrInvalidAutoPublish   = errors.New("auto_publish must be off, beta or stable")
	ErrInvalidCooldownHours = fmt.Errorf("cooldown_hours must be between %d and %d", MinAgentAutoPublishCooldownHours, MaxAgentAutoPublishCooldownHours)
	ErrInvalidUpgradePolicy = errors.New("upgrade_policy must be keep or follow_latest")
)

var prereleaseInConstraintRE = regexp.MustCompile(`\d-[0-9A-Za-z]`)

// ParseAgentSemver 解析 Agent 版本号为 semver（要求以数字开头，拒绝 nightly / v1.0.0 等非规范格式）。
func ParseAgentSemver(v string) (*semver.Version, error) {
	v = strings.TrimSpace(v)
	if v == "" || ValidateVersion(v) != nil || v[0] < '0' || v[0] > '9' {
		return nil, ErrInvalidAgentSemver
	}
	sv, err := semver.NewVersion(v)
	if err != nil {
		return nil, ErrInvalidAgentSemver
	}
	return sv, nil
}

// ValidateAgentSemver 校验新登记的 Agent 版本号是否为合法 semver（D-146 §2）。
func ValidateAgentSemver(v string) error {
	_, err := ParseAgentSemver(v)
	return err
}

// IsAgentSemver 判断版本号是否为合法 semver；历史非 semver 记录返回 false。
func IsAgentSemver(v string) bool {
	return ValidateAgentSemver(v) == nil
}

// ValidateVersionRange 校验平台/租户 semver 范围约束（空串表示不限，最长 128 字符）。
func ValidateVersionRange(expr string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}
	if len(expr) > 128 {
		return ErrInvalidVersionRange
	}
	if _, err := semver.NewConstraint(expr); err != nil {
		return ErrInvalidVersionRange
	}
	return nil
}

// ValidateCompatibleRuntimeRange 校验版本兼容的 Runtime 范围（兼容历史 ">=rt-1.0.0" 写法）。
func ValidateCompatibleRuntimeRange(expr string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}
	if len(expr) > 128 {
		return ErrInvalidVersionRange
	}
	if _, err := constraintOf(expr); err != nil {
		return ErrInvalidVersionRange
	}
	return nil
}

// ConstraintIncludesPrerelease 判断约束表达式是否显式包含预发布标识（如 >=2.2.0-0）。
func ConstraintIncludesPrerelease(expr string) bool {
	return prereleaseInConstraintRE.MatchString(expr)
}

// CompareAgentVersionStringsDesc 按 semver 倒序比较两个版本号字符串；合法 semver 始终排在非 semver 之前。
func CompareAgentVersionStringsDesc(a, b string) int {
	sa, errA := ParseAgentSemver(a)
	sb, errB := ParseAgentSemver(b)
	switch {
	case errA == nil && errB == nil:
		if c := sb.Compare(sa); c != 0 {
			return c
		}
		return strings.Compare(b, a)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	default:
		return 0
	}
}

// SortBySemverDesc 就地按 semver 倒序排序，同值或非 semver 保持创建时间倒序。
func SortBySemverDesc[T any](items []T, version func(T) string, createdAt func(T) time.Time) {
	slices.SortStableFunc(items, func(a, b T) int {
		if c := CompareAgentVersionStringsDesc(version(a), version(b)); c != 0 {
			return c
		}
		if createdAt != nil {
			ta, tb := createdAt(a), createdAt(b)
			if !ta.Equal(tb) {
				if tb.After(ta) {
					return 1
				}
				return -1
			}
		}
		return cmp.Compare(version(b), version(a))
	})
}

// AgentVersionPolicy 是平台按 Agent 配置的版本范围与上游自动发现/发布策略（D-146 §6）。
type AgentVersionPolicy struct {
	Range         string `json:"range,omitempty"`
	AutoDiscover  bool   `json:"auto_discover"`
	AutoPublish   string `json:"auto_publish"`
	CooldownHours int    `json:"cooldown_hours"`
}

func DefaultAgentVersionPolicy() AgentVersionPolicy {
	return AgentVersionPolicy{
		AutoPublish:   AgentAutoPublishOff,
		CooldownHours: DefaultAgentAutoPublishCooldownHours,
	}
}

func ParseAgentVersionPolicy(raw []byte) (AgentVersionPolicy, error) {
	p := DefaultAgentVersionPolicy()
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return p, fmt.Errorf("decode agent version policy: %w", err)
		}
	}
	p.Range = strings.TrimSpace(p.Range)
	if p.AutoPublish == "" {
		p.AutoPublish = AgentAutoPublishOff
	}
	return p, p.Validate()
}

func (p AgentVersionPolicy) Validate() error {
	if err := ValidateVersionRange(p.Range); err != nil {
		return err
	}
	if !slices.Contains([]string{AgentAutoPublishOff, AgentAutoPublishBeta, AgentAutoPublishStable}, p.AutoPublish) {
		return ErrInvalidAutoPublish
	}
	if p.CooldownHours < MinAgentAutoPublishCooldownHours || p.CooldownHours > MaxAgentAutoPublishCooldownHours {
		return ErrInvalidCooldownHours
	}
	return nil
}

func (p AgentVersionPolicy) JSON() []byte {
	raw, _ := json.Marshal(p)
	return raw
}

type AgentVersionPolicyUpdate struct {
	Range         *string
	AutoDiscover  *bool
	AutoPublish   *string
	CooldownHours *int
}

func (u AgentVersionPolicyUpdate) Apply(prev AgentVersionPolicy) AgentVersionPolicy {
	out := prev
	if u.Range != nil {
		out.Range = strings.TrimSpace(*u.Range)
	}
	if u.AutoDiscover != nil {
		out.AutoDiscover = *u.AutoDiscover
	}
	if u.AutoPublish != nil {
		out.AutoPublish = strings.TrimSpace(*u.AutoPublish)
		if out.AutoPublish == "" {
			out.AutoPublish = AgentAutoPublishOff
		}
	}
	if u.CooldownHours != nil {
		out.CooldownHours = *u.CooldownHours
	}
	return out
}

func ValidateTenantAgentUpgradePolicy(policy string) error {
	if policy == "" {
		return nil
	}
	if policy != TenantAgentUpgradeKeep && policy != TenantAgentUpgradeFollowLatest {
		return ErrInvalidUpgradePolicy
	}
	return nil
}

func NormalizeTenantAgentUpgradePolicy(policy string) string {
	if policy == TenantAgentUpgradeFollowLatest {
		return TenantAgentUpgradeFollowLatest
	}
	return TenantAgentUpgradeKeep
}

// AgentVersionCandidate 表示参与范围解析的一个候选版本（目录版本或 Runtime 镜像隐式预装版本）。
type AgentVersionCandidate struct {
	ID                string
	Version           string
	Status            string
	Channel           string
	CompatibleRuntime string
	IsImage           bool
	HasPackages       bool
}

// AgentVersionResolveInput 是 D-146 统一版本解析引擎的纯输入参数。
type AgentVersionResolveInput struct {
	Candidates        []AgentVersionCandidate
	PlatformRange     string
	TenantRange       string
	PinnedVersionID   string
	Channel           string
	RuntimeVersion    string
	RuntimeConstraint string
	UpgradePolicy     string
	RecordedVersion   string
	MemberVersion     string
}

// AgentVersionResolveResult 描述解析结果、来源、是否保留旧版本及升级提示。
type AgentVersionResolveResult struct {
	Candidate        AgentVersionCandidate
	Source           string
	KeptRecorded     bool
	RecordedInvalid  bool
	LatestVersion    string
	UpgradeAvailable bool
	Warning          string
}

type parsedCandidate struct {
	cand AgentVersionCandidate
	sv   *semver.Version
}

// ResolveAgentVersion 按 D-146 规则解析版本：
// 1. 过滤已发布且满足通道约束的目录版本，并与 Runtime 镜像隐式版本合并；
// 2. 逐项检查平台范围、租户范围（或旧版 pinned_version 映射为 =version）、Runtime 约束与 compatible_runtime；
// 3. 按 semver 倒序排序；成员显式选择 > keep 策略保留有效记录版本 > 最大 semver 版本；
// 4. 交集为空时回退镜像 CLI 并标记告警。
func ResolveAgentVersion(in AgentVersionResolveInput) AgentVersionResolveResult {
	channel := in.Channel
	if channel != "beta" {
		channel = "stable"
	}
	upgradePolicy := NormalizeTenantAgentUpgradePolicy(in.UpgradePolicy)

	var imageCand *AgentVersionCandidate
	for i := range in.Candidates {
		if in.Candidates[i].IsImage && strings.TrimSpace(in.Candidates[i].Version) != "" {
			c := in.Candidates[i]
			imageCand = &c
			break
		}
	}

	platformC, platformOK := compileRange(in.PlatformRange)
	tenantRange := strings.TrimSpace(in.TenantRange)
	pinnedID := ""
	if tenantRange == "" && in.PinnedVersionID != "" {
		// 旧版 pinned_version 仅在目标仍为 published 时映射为 =version；已下线（deprecated）或拉黑（blocked）时退出候选并重新解析（D-146 §5）。
		for _, c := range in.Candidates {
			if !c.IsImage && c.ID == in.PinnedVersionID && c.Status == AgentVersionPublished {
				if _, err := ParseAgentSemver(c.Version); err == nil {
					tenantRange = "=" + c.Version
					pinnedID = c.ID
				}
				break
			}
		}
	}
	tenantC, tenantOK := compileRange(tenantRange)
	runtimeC, runtimeOK := compileRuntimeAgentConstraint(in.RuntimeConstraint)
	if !platformOK || !tenantOK || !runtimeOK {
		return fallbackResolveResult(imageCand, in.RecordedVersion)
	}

	hasAnyConstraint := platformC != nil || tenantC != nil || runtimeC != nil
	allowPrerelease := ConstraintIncludesPrerelease(in.PlatformRange) ||
		ConstraintIncludesPrerelease(tenantRange) ||
		ConstraintIncludesPrerelease(in.RuntimeConstraint)

	eligibleBySemver := map[string]parsedCandidate{}
	for _, c := range in.Candidates {
		if !c.IsImage {
			if c.Status != AgentVersionPublished {
				continue
			}
			ch := c.Channel
			if ch == "" {
				ch = "stable"
			}
			if channel != "beta" && ch != "stable" && (pinnedID == "" || c.ID != pinnedID) {
				continue
			}
		}
		sv, err := ParseAgentSemver(c.Version)
		if err != nil {
			continue
		}
		if platformC != nil && !platformC.Check(sv) {
			continue
		}
		if tenantC != nil && !tenantC.Check(sv) {
			continue
		}
		if runtimeC != nil && !runtimeC.Check(sv) {
			continue
		}
		if !c.IsImage && strings.TrimSpace(c.CompatibleRuntime) != "" && strings.TrimSpace(in.RuntimeVersion) != "" {
			if !AgentVersionCompatible(c.Version, c.CompatibleRuntime, in.RuntimeVersion, "") {
				continue
			}
		}
		if !hasAnyConstraint && sv.Prerelease() != "" && !allowPrerelease && channel != "beta" && (pinnedID == "" || c.ID != pinnedID) {
			continue
		}
		key := sv.String()
		if prev, dup := eligibleBySemver[key]; dup {
			// 目录版本与镜像预装版本相同时优先复用镜像 CLI，避免无意义安装（D-146 §1）。
			if c.IsImage && !prev.cand.IsImage {
				eligibleBySemver[key] = parsedCandidate{cand: c, sv: sv}
			}
			continue
		}
		eligibleBySemver[key] = parsedCandidate{cand: c, sv: sv}
	}

	eligible := make([]parsedCandidate, 0, len(eligibleBySemver))
	for _, pc := range eligibleBySemver {
		eligible = append(eligible, pc)
	}
	slices.SortFunc(eligible, func(a, b parsedCandidate) int {
		if c := b.sv.Compare(a.sv); c != 0 {
			return c
		}
		if a.cand.IsImage != b.cand.IsImage {
			if a.cand.IsImage {
				return -1
			}
			return 1
		}
		return strings.Compare(b.cand.Version, a.cand.Version)
	})

	if len(eligible) == 0 {
		return fallbackResolveResult(imageCand, in.RecordedVersion)
	}

	latest := eligible[0]
	res := AgentVersionResolveResult{
		LatestVersion: latest.cand.Version,
	}

	findVersion := func(target string) (parsedCandidate, bool) {
		target = strings.TrimSpace(target)
		if target == "" {
			return parsedCandidate{}, false
		}
		targetSV, err := ParseAgentSemver(target)
		for _, pc := range eligible {
			if pc.cand.Version == target || (err == nil && pc.sv.Equal(targetSV)) {
				return pc, true
			}
		}
		return parsedCandidate{}, false
	}

	winner := latest
	if member := strings.TrimSpace(in.MemberVersion); member != "" {
		if pc, ok := findVersion(member); ok {
			winner = pc
		}
	} else if upgradePolicy == TenantAgentUpgradeKeep && strings.TrimSpace(in.RecordedVersion) != "" {
		if pc, ok := findVersion(in.RecordedVersion); ok {
			winner = pc
			res.KeptRecorded = true
			if latest.sv.GreaterThan(pc.sv) {
				res.UpgradeAvailable = true
			}
		} else {
			res.RecordedInvalid = true
			res.Warning = VersionWarningRecordedInvalidated
		}
	}

	res.Candidate = winner.cand
	if winner.cand.IsImage {
		res.Source = VersionSourceImage
	} else {
		res.Source = VersionSourceVersion
	}
	return res
}

func compileRange(expr string) (*semver.Constraints, bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, true
	}
	c, err := semver.NewConstraint(expr)
	if err != nil {
		return nil, false
	}
	return c, true
}

func compileRuntimeAgentConstraint(expr string) (*semver.Constraints, bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, true
	}
	c, err := constraintOf(expr)
	if err != nil {
		return nil, false
	}
	return c, true
}

func fallbackResolveResult(imageCand *AgentVersionCandidate, recorded string) AgentVersionResolveResult {
	res := AgentVersionResolveResult{
		Source:          VersionSourceNone,
		Warning:         VersionWarningNoCompatible,
		RecordedInvalid: strings.TrimSpace(recorded) != "",
	}
	if imageCand != nil {
		res.Candidate = *imageCand
		res.Source = VersionSourceFallbackImage
	}
	return res
}

// UpstreamVersionEligibleForRange 判断上游发现的某个版本号是否符合平台范围与预发布约束。
func UpstreamVersionEligibleForRange(version, platformRange string) bool {
	sv, err := ParseAgentSemver(version)
	if err != nil {
		return false
	}
	platformRange = strings.TrimSpace(platformRange)
	if platformRange == "" {
		return sv.Prerelease() == ""
	}
	c, err := semver.NewConstraint(platformRange)
	if err != nil {
		return false
	}
	return c.Check(sv)
}
