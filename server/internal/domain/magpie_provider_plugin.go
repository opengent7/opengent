package domain

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	ProviderPluginStatusInstalled = "installed"
	ProviderPluginStatusReady     = "ready"
	ProviderPluginStatusDisabled  = "disabled"
	ProviderPluginStatusError     = "error"
)

const (
	MagpiePluginSentinelBaseURL = "https://magpie-plugin.opengent.invalid"
)

var (
	ErrInvalidProviderPlugin = errors.New("invalid magpie provider plugin")

	npmSpecRE              = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*(@[A-Za-z0-9._^~+-]+)?$`)
	npmScopeWildRE         = regexp.MustCompile(`^@[a-z0-9][a-z0-9._-]*/\*$`)
	ghSpecRE               = regexp.MustCompile(`^github:[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(#[A-Za-z0-9._/-]+)?$`)
	ghOwnerWildRE          = regexp.MustCompile(`^github:[A-Za-z0-9_.-]+/\*$`)
	optKeyRE               = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
	exactSemverPinRE       = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
	exactGitCommitSHAPinRE = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
)

const (
	MaxProviderPluginAllowedSpecs        = 128
	MaxTenantSubscriptionPluginApprovals = 32
	DefaultSubscriptionEvalConcurrency   = 1

	EvalBlockReasonApprovalRevoked = "approval_revoked"
	EvalBlockReasonDigestChanged   = "digest_changed"
)

type PluginEvalApproval struct {
	ID              string
	TenantID        string
	PluginID        string
	Spec            string
	Version         string
	IntegrityDigest string
	TosAckActor     string
	ApprovedBy      string
	ApprovedAt      time.Time
	RevokedAt       *time.Time
	RevokedBy       string
	RevokeReason    string
}

var subscriptionIntegrityRE = regexp.MustCompile(`^(?:sha(?:256|384|512)-[A-Za-z0-9+/=_-]{32,128}|sha256:[0-9a-f]{64})$`)

type SubscriptionPluginApproval struct {
	Spec        string    `json:"spec"`
	Integrity   string    `json:"integrity"`
	TosAck      bool      `json:"tos_ack"`
	TosAckActor string    `json:"tos_ack_actor,omitempty"`
	ApprovedAt  time.Time `json:"approved_at,omitempty"`
}

func ValidateSubscriptionPluginIntegrity(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if !subscriptionIntegrityRE.MatchString(s) {
		return "", fmt.Errorf("%w: integrity must be a valid sha256-/sha384-/sha512- digest", ErrInvalidProviderPlugin)
	}
	return s, nil
}

func decodeBase64Digest(encoded string) ([]byte, bool) {
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if raw, err := enc.DecodeString(encoded); err == nil && len(raw) > 0 {
			return raw, true
		}
	}
	return nil, false
}

func parsePluginIntegrityDigest(raw string) (algo string, sum []byte, ok bool) {
	s := strings.TrimSpace(raw)
	if rest, found := strings.CutPrefix(s, "sha256:"); found {
		if len(rest) != 64 {
			return "", nil, false
		}
		b, err := hex.DecodeString(strings.ToLower(rest))
		if err != nil || len(b) != 32 {
			return "", nil, false
		}
		return "sha256", b, true
	}
	for _, spec := range []struct {
		prefix string
		algo   string
		size   int
	}{
		{"sha256-", "sha256", 32},
		{"sha384-", "sha384", 48},
		{"sha512-", "sha512", 64},
	} {
		if rest, found := strings.CutPrefix(s, spec.prefix); found {
			b, decOK := decodeBase64Digest(rest)
			if !decOK || len(b) != spec.size {
				return "", nil, false
			}
			return spec.algo, b, true
		}
	}
	return "", nil, false
}

func EqualPluginIntegrityDigest(a, b string) bool {
	sa := strings.TrimSpace(a)
	sb := strings.TrimSpace(b)
	if sa == "" || sb == "" {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(sa), []byte(sb)) == 1 {
		return true
	}
	algoA, sumA, okA := parsePluginIntegrityDigest(sa)
	algoB, sumB, okB := parsePluginIntegrityDigest(sb)
	if okA && okB && algoA == algoB {
		return subtle.ConstantTimeCompare(sumA, sumB) == 1
	}
	return false
}

func ValidatePinnedSubscriptionPluginSpec(raw string) (string, error) {
	s, err := ValidateMagpiePluginSpec(raw)
	if err != nil {
		return "", err
	}
	if !IsUnapprovedSubscriptionPluginSpec(s) {
		return "", fmt.Errorf("%w: spec %q is not one of the managed community subscription plugins", ErrInvalidProviderPlugin, s)
	}
	if !magpiePluginSpecHasPin(s) {
		return "", fmt.Errorf("%w: community subscription plugin %q must pin an exact version or ref (e.g. @1.2.3)", ErrInvalidProviderPlugin, s)
	}
	return s, nil
}

func NormalizeSubscriptionPluginApprovals(in []SubscriptionPluginApproval, actorID string, now time.Time) ([]SubscriptionPluginApproval, error) {
	if len(in) == 0 {
		return []SubscriptionPluginApproval{}, nil
	}
	if len(in) > MaxTenantSubscriptionPluginApprovals {
		return nil, fmt.Errorf("%w: at most %d tenant subscription plugin approvals are supported", ErrInvalidProviderPlugin, MaxTenantSubscriptionPluginApprovals)
	}
	out := make([]SubscriptionPluginApproval, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		spec, err := ValidatePinnedSubscriptionPluginSpec(raw.Spec)
		if err != nil {
			return nil, err
		}
		integrity, err := ValidateSubscriptionPluginIntegrity(raw.Integrity)
		if err != nil {
			return nil, err
		}
		if !raw.TosAck {
			return nil, fmt.Errorf("%w: tos_ack must be explicitly true for %s", ErrInvalidProviderPlugin, spec)
		}
		key := strings.ToLower(spec) + "\x00" + integrity
		if seen[key] {
			continue
		}
		seen[key] = true
		actor := strings.TrimSpace(raw.TosAckActor)
		if actor == "" {
			actor = strings.TrimSpace(actorID)
		}
		approvedAt := raw.ApprovedAt.UTC()
		if approvedAt.IsZero() && !now.IsZero() {
			approvedAt = now.UTC()
		}
		out = append(out, SubscriptionPluginApproval{
			Spec:        spec,
			Integrity:   integrity,
			TosAck:      true,
			TosAckActor: actor,
			ApprovedAt:  approvedAt,
		})
	}
	return out, nil
}

type ProviderPluginAdmission struct {
	Allowed               bool
	Reason                string
	ViaTenantApproval     bool
	LegacyBareSpecWarning bool
	MatchedApproval       *SubscriptionPluginApproval
	MatchedIntegrities    []string
}

func EvaluateProviderPluginAdmission(spec, integrity string, platform ModelGatewaySettings, tenant ModelGatewayD129Switches) ProviderPluginAdmission {
	return evaluateProviderPluginAdmission(spec, integrity, true, platform, tenant)
}

func EvaluateProviderPluginSpecAdmission(spec string, platform ModelGatewaySettings, tenant ModelGatewayD129Switches) ProviderPluginAdmission {
	return evaluateProviderPluginAdmission(spec, "", false, platform, tenant)
}

func evaluateProviderPluginAdmission(spec, integrity string, requireIntegrity bool, platform ModelGatewaySettings, tenant ModelGatewayD129Switches) ProviderPluginAdmission {
	if !platform.AllowProviderPlugins {
		return ProviderPluginAdmission{Reason: "platform_disabled"}
	}
	if !tenant.ModelGatewayProviderPlugins {
		return ProviderPluginAdmission{Reason: "tenant_disabled"}
	}
	normSpec, err := ValidateMagpiePluginSpec(spec)
	if err != nil {
		return ProviderPluginAdmission{Reason: "invalid_spec"}
	}
	if !IsUnapprovedSubscriptionPluginSpec(normSpec) {
		if MagpiePluginSpecAllowed(normSpec, platform.ProviderPluginAllowedSpecs) {
			return ProviderPluginAdmission{Allowed: true}
		}
		return ProviderPluginAdmission{Reason: "allowlist"}
	}

	if MagpiePluginSpecAllowed(normSpec, platform.ProviderPluginAllowedSpecs) {
		legacyBare := false
		for _, pat := range platform.ProviderPluginAllowedSpecs {
			p := strings.TrimSpace(pat)
			if p == "" || p == "*" || npmScopeWildRE.MatchString(p) || ghOwnerWildRE.MatchString(p) {
				continue
			}
			if !magpiePluginSpecHasSuffix(p) && strings.EqualFold(MagpiePluginSpecBase(p), MagpiePluginSpecBase(normSpec)) {
				legacyBare = true
				break
			}
		}
		return ProviderPluginAdmission{Allowed: true, LegacyBareSpecWarning: legacyBare}
	}

	if !platform.AllowTenantSubscriptionPluginApproval || !magpiePluginSpecHasPin(normSpec) {
		return ProviderPluginAdmission{Reason: "allowlist"}
	}
	wantIntegrity := strings.TrimSpace(integrity)
	specMatched := false
	var firstMatched *SubscriptionPluginApproval
	var matchedIntegrities []string
	for i := range tenant.SubscriptionPluginApprovals {
		ap := tenant.SubscriptionPluginApprovals[i]
		if !ap.TosAck || !strings.EqualFold(strings.TrimSpace(ap.Spec), normSpec) {
			continue
		}
		normInt, err := ValidateSubscriptionPluginIntegrity(ap.Integrity)
		if err != nil {
			continue
		}
		specMatched = true
		if requireIntegrity {
			if wantIntegrity == "" || !EqualPluginIntegrityDigest(normInt, wantIntegrity) {
				continue
			}
			cp := ap
			cp.Integrity = normInt
			return ProviderPluginAdmission{
				Allowed:            true,
				ViaTenantApproval:  true,
				MatchedApproval:    &cp,
				MatchedIntegrities: []string{normInt},
			}
		}
		if wantIntegrity != "" && !EqualPluginIntegrityDigest(normInt, wantIntegrity) {
			continue
		}
		if firstMatched == nil {
			cp := ap
			cp.Integrity = normInt
			firstMatched = &cp
		}
		matchedIntegrities = append(matchedIntegrities, normInt)
	}
	if firstMatched != nil {
		return ProviderPluginAdmission{
			Allowed:            true,
			ViaTenantApproval:  true,
			MatchedApproval:    firstMatched,
			MatchedIntegrities: matchedIntegrities,
		}
	}
	if specMatched && (requireIntegrity || wantIntegrity != "") {
		return ProviderPluginAdmission{Reason: "integrity_mismatch"}
	}
	return ProviderPluginAdmission{Reason: "allowlist"}
}

func CommunitySubscriptionPluginBases() []string {
	return slices.Sorted(maps.Keys(unapprovedSubscriptionPluginBases))
}

var unapprovedSubscriptionPluginBases = map[string]struct{}{
	"@magpie-community/opencode-copilot-auth": {},
	"@magpie-community/opencode-cursor-auth":  {},
	"@magpie-community/opencode-kiro-auth":    {},
	"@magpie-community/opencode-qoder-auth":   {},
	"@magpie-community/opencode-trae-auth":    {},
	"@magpie-community/opencode-factory-auth": {},
}

func IsUnapprovedSubscriptionPluginSpec(spec string) bool {
	s, err := ValidateMagpiePluginSpec(spec)
	if err != nil {
		return false
	}
	_, ok := unapprovedSubscriptionPluginBases[strings.ToLower(MagpiePluginSpecBase(s))]
	return ok
}

func MagpiePluginSpecBase(spec string) string {
	s := strings.TrimSpace(spec)
	if strings.HasPrefix(s, "github:") {
		if idx := strings.IndexByte(s, '#'); idx > 0 {
			s = s[:idx]
		}
		return strings.ToLower(s)
	}
	if strings.HasPrefix(s, "@") {
		if slash := strings.IndexByte(s, '/'); slash > 0 {
			if at := strings.IndexByte(s[slash+1:], '@'); at > 0 {
				return s[:slash+1+at]
			}
		}
		return s
	}
	if at := strings.IndexByte(s, '@'); at > 0 {
		return s[:at]
	}
	return s
}

func magpiePluginSpecHasSuffix(spec string) bool {
	s := strings.TrimSpace(spec)
	if strings.HasPrefix(s, "github:") {
		return strings.ContainsRune(s, '#')
	}
	if strings.HasPrefix(s, "@") {
		if slash := strings.IndexByte(s, '/'); slash > 0 {
			return strings.ContainsRune(s[slash+1:], '@')
		}
		return false
	}
	return strings.ContainsRune(s, '@')
}

func magpiePluginSpecHasPin(spec string) bool {
	s := strings.TrimSpace(spec)
	if strings.HasPrefix(s, "github:") {
		idx := strings.IndexByte(s, '#')
		if idx <= 0 || idx+1 >= len(s) {
			return false
		}
		return exactGitCommitSHAPinRE.MatchString(s[idx+1:])
	}
	var ver string
	if strings.HasPrefix(s, "@") {
		slash := strings.IndexByte(s, '/')
		if slash <= 0 {
			return false
		}
		rest := s[slash+1:]
		at := strings.IndexByte(rest, '@')
		if at <= 0 || at+1 >= len(rest) {
			return false
		}
		ver = rest[at+1:]
	} else {
		at := strings.IndexByte(s, '@')
		if at <= 0 || at+1 >= len(s) {
			return false
		}
		ver = s[at+1:]
	}
	return exactSemverPinRE.MatchString(ver)
}

func NormalizeProviderPluginAllowedSpecs(in []string) ([]string, error) {
	if len(in) == 0 {
		return []string{}, nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if len(out) >= MaxProviderPluginAllowedSpecs {
			return nil, fmt.Errorf("%w: at most %d allowed plugin specs are supported", ErrInvalidProviderPlugin, MaxProviderPluginAllowedSpecs)
		}
		if s != "*" && !npmScopeWildRE.MatchString(s) && !ghOwnerWildRE.MatchString(s) {
			valid, err := ValidateMagpiePluginSpec(s)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid allowlist entry %q", ErrInvalidProviderPlugin, s)
			}
			s = valid
		}
		key := s
		if strings.HasPrefix(strings.ToLower(s), "github:") {
			key = strings.ToLower(s)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out, nil
}

func MagpiePluginSpecAllowed(spec string, allowlist []string) bool {
	s, err := ValidateMagpiePluginSpec(spec)
	if err != nil || len(allowlist) == 0 {
		return false
	}
	base := MagpiePluginSpecBase(s)
	requireExplicit := IsUnapprovedSubscriptionPluginSpec(s)
	lowerSpec := s
	if strings.HasPrefix(strings.ToLower(s), "github:") {
		lowerSpec = strings.ToLower(s)
	}
	for _, raw := range allowlist {
		pat := strings.TrimSpace(raw)
		if pat == "" {
			continue
		}
		if pat == "*" {
			if requireExplicit {
				continue
			}
			return true
		}
		if npmScopeWildRE.MatchString(pat) {
			if requireExplicit {
				continue
			}
			prefix := strings.TrimSuffix(pat, "*")
			if strings.HasPrefix(base, prefix) {
				return true
			}
			continue
		}
		if ghOwnerWildRE.MatchString(pat) {
			if requireExplicit {
				continue
			}
			if magpiePluginSpecHasSuffix(s) {
				continue
			}
			prefix := strings.ToLower(strings.TrimSuffix(pat, "*"))
			if strings.HasPrefix(base, prefix) {
				return true
			}
			continue
		}
		if magpiePluginSpecHasSuffix(pat) {
			pNorm := pat
			if strings.HasPrefix(strings.ToLower(pat), "github:") {
				pNorm = strings.ToLower(pat)
			}
			if lowerSpec == pNorm {
				return true
			}
			continue
		}
		if strings.HasPrefix(base, "github:") && magpiePluginSpecHasSuffix(s) {
			continue
		}
		if base == MagpiePluginSpecBase(pat) {
			return true
		}
	}
	return false
}

func ValidateMagpiePluginSpec(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 200 {
		return "", fmt.Errorf("%w: spec must be 1-200 characters", ErrInvalidProviderPlugin)
	}
	if strings.Contains(s, "..") || strings.ContainsAny(s, " \t\r\n;|&$`<>\\") {
		return "", fmt.Errorf("%w: spec contains forbidden characters", ErrInvalidProviderPlugin)
	}
	if strings.HasPrefix(s, "github:") {
		if !ghSpecRE.MatchString(s) {
			return "", fmt.Errorf("%w: github spec must match github:owner/repo[#ref]", ErrInvalidProviderPlugin)
		}
		return s, nil
	}
	if !npmSpecRE.MatchString(s) {
		return "", fmt.Errorf("%w: spec must be a valid npm package name or github:owner/repo", ErrInvalidProviderPlugin)
	}
	return s, nil
}

func ValidateMagpiePluginOptions(in map[string]bool) (map[string]bool, error) {
	if len(in) == 0 {
		return map[string]bool{}, nil
	}
	if len(in) > 32 {
		return nil, fmt.Errorf("%w: at most 32 plugin options allowed", ErrInvalidProviderPlugin)
	}
	out := make(map[string]bool, len(in))
	for k, v := range in {
		k = strings.TrimSpace(k)
		if !optKeyRE.MatchString(k) {
			return nil, fmt.Errorf("%w: invalid option key %q", ErrInvalidProviderPlugin, k)
		}
		out[k] = v
	}
	return out, nil
}

func InferProtocolFromPluginNPM(npm string) string {
	s := strings.ToLower(strings.TrimSpace(npm))
	switch {
	case strings.Contains(s, "anthropic"):
		return GatewayProtocolAnthropic
	case strings.Contains(s, "google"):
		return GatewayProtocolGemini
	case s == "@ai-sdk/openai":
		return GatewayProtocolResponses
	default:
		return GatewayProtocolChat
	}
}

type PluginAuthPrompt struct {
	Type        string   `json:"type"`
	Key         string   `json:"key"`
	Message     string   `json:"message"`
	Placeholder string   `json:"placeholder,omitempty"`
	Options     []string `json:"options,omitempty"`
}

type PluginAuthMethod struct {
	Type        string             `json:"type"`
	Label       string             `json:"label"`
	Labels      map[string]string  `json:"labels,omitempty"`
	Placeholder string             `json:"placeholder,omitempty"`
	Keyless     bool               `json:"keyless,omitempty"`
	KeyAsked    bool               `json:"key_asked,omitempty"`
	Prompts     []PluginAuthPrompt `json:"prompts,omitempty"`
}

type PluginOptionSchema struct {
	Key           string            `json:"key"`
	Label         string            `json:"label"`
	Description   string            `json:"description,omitempty"`
	Default       bool              `json:"default,omitempty"`
	Confirm       string            `json:"confirm,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
	Descriptions  map[string]string `json:"descriptions,omitempty"`
	Confirms      map[string]string `json:"confirms,omitempty"`
	FiltersModels bool              `json:"filters_models,omitempty"`
	Placement     string            `json:"placement,omitempty"`
}

type PluginDiscoveredModel struct {
	ID         string   `json:"id"`
	Name       string   `json:"name,omitempty"`
	NPM        string   `json:"npm,omitempty"`
	URL        string   `json:"url,omitempty"`
	APIID      string   `json:"api_id,omitempty"`
	Context    int64    `json:"context,omitempty"`
	MaxContext int64    `json:"max_context,omitempty"`
	Input      int64    `json:"input,omitempty"`
	Output     int64    `json:"output,omitempty"`
	Reasoning  bool     `json:"reasoning,omitempty"`
	Image      bool     `json:"image,omitempty"`
	Free       bool     `json:"free,omitempty"`
	Variants   []string `json:"variants,omitempty"`
	Protocols  []string `json:"protocols,omitempty"`
}

type PluginCapabilities struct {
	Usage          bool `json:"usage,omitempty"`
	Checkin        bool `json:"checkin,omitempty"`
	Renews         bool `json:"renews,omitempty"`
	Rotating       bool `json:"rotating,omitempty"`
	Searches       bool `json:"searches,omitempty"`
	Passthrough    bool `json:"passthrough,omitempty"`
	MaxConcurrency int  `json:"max_concurrency,omitempty"`
	MaxAccounts    int  `json:"max_accounts,omitempty"`
}

type MagpieProviderPlugin struct {
	ID                  string                  `json:"id"`
	TenantID            string                  `json:"tenant_id"`
	Spec                string                  `json:"spec"`
	PackageName         string                  `json:"package_name"`
	ResolvedVersion     string                  `json:"resolved_version"`
	PackageDigest       string                  `json:"package_digest"`
	ProviderID          string                  `json:"provider_id"`
	DisplayName         string                  `json:"display_name"`
	Website             string                  `json:"website"`
	DefaultNPM          string                  `json:"default_npm"`
	DefaultAPIURL       string                  `json:"default_api_url"`
	Status              string                  `json:"status"`
	LastError           string                  `json:"last_error"`
	AuthMethods         []PluginAuthMethod      `json:"auth_methods"`
	PluginOptionsSchema []PluginOptionSchema    `json:"plugin_options_schema"`
	PluginOptions       map[string]bool         `json:"plugin_options"`
	DiscoveredModels    []PluginDiscoveredModel `json:"discovered_models"`
	Capabilities        PluginCapabilities      `json:"capabilities"`
	InstalledAt         time.Time               `json:"installed_at"`
	SyncedAt            *time.Time              `json:"synced_at,omitempty"`
	UpdatedAt           time.Time               `json:"updated_at"`
	ActiveEvalApproval  *PluginEvalApproval     `json:"active_eval_approval,omitempty"`
}

type MagpiePluginCatalogEntry struct {
	Spec        string `json:"spec"`
	Package     string `json:"package"`
	Repo        string `json:"repo"`
	Name        string `json:"name"`
	Description string `json:"description"`
	ProviderID  string `json:"provider_id,omitempty"`
	Stars       int    `json:"stars,omitempty"`
	Version     string `json:"version,omitempty"`
	Website     string `json:"website,omitempty"`
	Installed   bool   `json:"installed"`
	Allowed     bool   `json:"allowed"`
	PluginID    string `json:"plugin_id,omitempty"`
}

func MustJSONOr(v any, fallback string) []byte {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return []byte(fallback)
	}
	return raw
}
