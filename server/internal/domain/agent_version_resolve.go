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

func SameAgentBuild(a, b *semver.Version) bool {
	return a != nil && b != nil && a.String() == b.String()
}

func SameAgentBuildString(a, b string) bool {
	if a == b {
		return true
	}
	left, _ := ParseAgentSemver(a)
	right, _ := ParseAgentSemver(b)
	return SameAgentBuild(left, right)
}

type AgentBuildBlocks map[string]bool

func agentBuildKey(version string) string {
	if sv, err := ParseAgentSemver(version); err == nil {
		return sv.String()
	}
	return version
}

func (blocks AgentBuildBlocks) Add(version string) {
	blocks[agentBuildKey(version)] = true
}

func BlockedAgentBuilds(candidates []AgentVersionCandidate) AgentBuildBlocks {
	blocks := make(AgentBuildBlocks)
	for _, c := range candidates {
		if c.Status != AgentVersionBlocked {
			continue
		}
		blocks.Add(c.Version)
	}
	return blocks
}

func (blocks AgentBuildBlocks) Contains(version string) bool {
	if len(blocks) == 0 {
		return false
	}
	return blocks[agentBuildKey(version)]
}

func ValidateAgentSemver(v string) error {
	_, err := ParseAgentSemver(v)
	return err
}

func IsAgentSemver(v string) bool {
	return ValidateAgentSemver(v) == nil
}

func ValidateVersionRange(expr string) error {
	if len(expr) > 128 {
		return ErrInvalidVersionRange
	}
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}
	if _, err := semver.NewConstraint(expr); err != nil {
		return ErrInvalidVersionRange
	}
	return nil
}

func ValidateCompatibleRuntimeRange(expr string) error {
	if len(expr) > 128 {
		return ErrInvalidVersionRange
	}
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}
	if _, err := constraintOf(expr); err != nil {
		return ErrInvalidVersionRange
	}
	return nil
}

func ConstraintIncludesPrerelease(expr string) bool {
	return prereleaseInConstraintRE.MatchString(expr)
}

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
		fields := &AgentVersionPolicyUpdate{
			Range: &p.Range, AutoDiscover: &p.AutoDiscover, AutoPublish: &p.AutoPublish, CooldownHours: &p.CooldownHours,
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			return p, fmt.Errorf("decode agent version policy: %w", err)
		}
		if fields == nil || fields.Range == nil || fields.AutoDiscover == nil || fields.AutoPublish == nil || fields.CooldownHours == nil {
			return p, errors.New("null agent version policy or field")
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
	Range         *string `json:"range,omitempty"`
	AutoDiscover  *bool   `json:"auto_discover,omitempty"`
	AutoPublish   *string `json:"auto_publish,omitempty"`
	CooldownHours *int    `json:"cooldown_hours,omitempty"`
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

type AgentVersionCandidate struct {
	ID                string
	Version           string
	Status            string
	Channel           string
	CompatibleRuntime string
	IsImage           bool
	HasPackages       bool
}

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

func ResolveAgentVersion(in AgentVersionResolveInput) AgentVersionResolveResult {
	blocks := BlockedAgentBuilds(in.Candidates)
	if len(blocks) > 0 {
		in.Candidates = slices.DeleteFunc(slices.Clone(in.Candidates), func(c AgentVersionCandidate) bool { return blocks.Contains(c.Version) })
	}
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
	pinnedID, pinnedVersion := "", ""
	if tenantRange == "" && in.PinnedVersionID != "" {
		for _, c := range in.Candidates {
			if !c.IsImage && c.ID == in.PinnedVersionID && c.Status == AgentVersionPublished {
				if _, err := ParseAgentSemver(c.Version); err == nil {
					tenantRange = "=" + c.Version
					pinnedID, pinnedVersion = c.ID, c.Version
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

	eligibleByVersion := map[string]parsedCandidate{}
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
		if pinnedID != "" && c.ID != pinnedID && (!c.IsImage || !SameAgentBuildString(c.Version, pinnedVersion)) {
			continue
		}
		key := c.Version
		if prev, dup := eligibleByVersion[key]; dup {
			if c.IsImage && !prev.cand.IsImage {
				eligibleByVersion[key] = parsedCandidate{cand: c, sv: sv}
			}
			continue
		}
		eligibleByVersion[key] = parsedCandidate{cand: c, sv: sv}
	}

	eligible := make([]parsedCandidate, 0, len(eligibleByVersion))
	for _, pc := range eligibleByVersion {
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
		if imageCand != nil && SameAgentBuildString(imageCand.Version, target) {
			if image, ok := eligibleByVersion[imageCand.Version]; ok && image.cand.IsImage {
				return image, true
			}
		}
		if exact, ok := eligibleByVersion[target]; ok {
			return exact, true
		}
		targetSV, err := ParseAgentSemver(target)
		if err != nil {
			return parsedCandidate{}, false
		}
		for _, pc := range eligible {
			if SameAgentBuild(pc.sv, targetSV) {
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
	} else if strings.TrimSpace(in.RecordedVersion) != "" {
		if pc, ok := findVersion(in.RecordedVersion); !ok {
			res.RecordedInvalid = true
			res.Warning = VersionWarningRecordedInvalidated
		} else if upgradePolicy == TenantAgentUpgradeKeep {
			winner = pc
			res.KeptRecorded = true
			if latest.sv.GreaterThan(pc.sv) {
				res.UpgradeAvailable = true
			}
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
