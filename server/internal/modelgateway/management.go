package modelgateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type ManagementTier string

const (
	TierInference ManagementTier = "inference"
	TierSelf      ManagementTier = "self"
	TierDedicated ManagementTier = "dedicated"
)

func ValidTier(t ManagementTier) bool {
	return t == TierInference || t == TierSelf || t == TierDedicated
}

const (
	CapabilityQuotaRead      = "quota.read"
	CapabilityUsageReconcile = "usage.reconcile"
	CapabilityPricingRead    = "pricing.read"
	CapabilityRoutesRead     = "routes.read"
	CapabilityRoutesWrite    = "routes.write"
	CapabilityTokensIssue    = "tokens.issue"
)

var ManagementCapabilities = []string{
	CapabilityQuotaRead, CapabilityUsageRead, CapabilityUsageReconcile, CapabilityPricingRead, CapabilityAccountsRead,
	CapabilityRoutesRead, CapabilityRoutesWrite, CapabilityTokensIssue, CapabilityOAuth,
}

var DataPlaneCapabilities = []string{CapabilityInference, CapabilityHealth, CapabilityModels}

const SourceBackendReported = "backend_reported"

const WarningVersionMismatch = "version_mismatch"

const (
	UnitQuotaPoints = "quota_points"
	UnitUSD         = "usd"
	UnitRequests    = "requests"
	UnitSignals     = "signals"
)

const (
	QuotaScopeToken        = "token"
	QuotaScopeKey          = "key"
	QuotaScopeSubscription = "subscription"
	QuotaScopeBalance      = "balance"
	QuotaScopeAccounts     = "accounts"
)

const (
	CostBasisStandard = "standard"
	CostBasisActual   = "actual"
)

const (
	KeyStatusActive    = "active"
	KeyStatusDisabled  = "disabled"
	KeyStatusExpired   = "expired"
	KeyStatusExhausted = "exhausted"
	KeyStatusOther     = "other"
)

type ManagementTarget struct {
	BaseURL    *url.URL
	Tier       ManagementTier
	Credential Credential
	ScopeRef   string
	KeySalt    string
}

func (t ManagementTarget) Covers(need ManagementTier) bool {
	return t.Tier == need || (t.Tier == TierDedicated && need == TierSelf)
}

type UsageRange struct {
	From, To             time.Time
	RequestID, TokenName string
}

type ReportMeta struct {
	Source         string    `json:"source"`
	ObservedAt     time.Time `json:"observed_at"`
	BackendVersion string    `json:"backend_version,omitempty"`
	Warnings       []string  `json:"warnings,omitempty"`
}

type QuotaWindow struct {
	Window    string     `json:"window"`
	Limit     string     `json:"limit,omitempty"`
	Used      string     `json:"used,omitempty"`
	Remaining string     `json:"remaining,omitempty"`
	ResetAt   *time.Time `json:"reset_at,omitempty"`
}

type BackendQuota struct {
	ReportMeta
	Scope             string         `json:"scope"`
	Unit              string         `json:"unit"`
	Unlimited         bool           `json:"unlimited"`
	Limit             string         `json:"limit,omitempty"`
	Used              string         `json:"used,omitempty"`
	Remaining         string         `json:"remaining,omitempty"`
	ExpiresAt         *time.Time     `json:"expires_at,omitempty"`
	KeyStatus         string         `json:"key_status,omitempty"`
	Windows           []QuotaWindow  `json:"windows,omitempty"`
	Accounts          []AccountQuota `json:"accounts,omitempty"`
	AccountsTruncated bool           `json:"accounts_truncated,omitempty"`
}

type QuotaSignal struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type ModelQuota struct {
	Model   string        `json:"model"`
	Signals []QuotaSignal `json:"signals"`
}

type AccountQuota struct {
	AccountID  string        `json:"account_id"`
	Label      string        `json:"label,omitempty"`
	Provider   string        `json:"provider,omitempty"`
	ObservedAt *time.Time    `json:"observed_at,omitempty"`
	Signals    []QuotaSignal `json:"signals"`
	Models     []ModelQuota  `json:"models,omitempty"`
}

type BackendCost struct {
	Basis  string `json:"cost_basis"`
	Amount string `json:"amount"`
}

type UsageFigures struct {
	Requests         int64         `json:"requests"`
	FailedRequests   int64         `json:"failed_requests,omitempty"`
	InputTokens      int64         `json:"input_tokens"`
	OutputTokens     int64         `json:"output_tokens"`
	CacheReadTokens  int64         `json:"cache_read_tokens"`
	CacheWriteTokens int64         `json:"cache_write_tokens"`
	TotalTokens      int64         `json:"total_tokens"`
	Costs            []BackendCost `json:"costs,omitempty"`
}

type UsageTotal struct {
	Period string `json:"period"`
	UsageFigures
}

const (
	UsagePeriodToday        = "today"
	UsagePeriodAllTime      = "all_time"
	UsagePeriodRange        = "range"
	UsagePeriodSinceRestart = "since_restart"
)

type UsageDay struct {
	Date string `json:"date"`
	UsageFigures
}

type UsageModel struct {
	Model string `json:"model"`
	UsageFigures
}

type UsageRequest struct {
	RequestID        string        `json:"request_id"`
	CreatedAt        time.Time     `json:"created_at"`
	Model            string        `json:"model,omitempty"`
	Group            string        `json:"group,omitempty"`
	TokenID          int64         `json:"token_id,omitempty"`
	PromptTokens     int64         `json:"prompt_tokens"`
	CompletionTokens int64         `json:"completion_tokens"`
	Quota            string        `json:"quota,omitempty"`
	UseTimeSeconds   int64         `json:"use_time_seconds"`
	Stream           bool          `json:"is_stream"`
	CacheReadTokens  int64         `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64         `json:"cache_write_tokens,omitempty"`
	Costs            []BackendCost `json:"costs,omitempty"`
	AccountID        string        `json:"account_id,omitempty"`
	DurationMS       int64         `json:"duration_ms,omitempty"`
}

const MaxUsageRequests = 100

type BackendUsage struct {
	ReportMeta
	Unit              string         `json:"unit"`
	From              string         `json:"from"`
	To                string         `json:"to"`
	Totals            []UsageTotal   `json:"totals"`
	Daily             []UsageDay     `json:"daily"`
	Models            []UsageModel   `json:"models"`
	TotalTokensOnly   bool           `json:"total_tokens_only,omitempty"`
	RequestCountsOnly bool           `json:"request_counts_only,omitempty"`
	Requests          []UsageRequest `json:"requests,omitempty"`
	RequestsTruncated bool           `json:"requests_truncated,omitempty"`
}

type BackendRequests struct {
	ReportMeta
	Unit         string         `json:"unit"`
	Requests     []UsageRequest `json:"requests"`
	Truncated    bool           `json:"truncated,omitempty"`
	QuotaPerUnit string         `json:"quota_per_unit,omitempty"`
	TokenScoped  bool           `json:"token_scoped,omitempty"`
}

type RequestsPlugin interface {
	ReadRequests(ctx context.Context, t ManagementTarget, r UsageRange) (BackendRequests, error)
}

const MaxReconcileRequests = 1000

type ReconcileRange struct {
	Since, Until time.Time
	CurrentToken *Credential
	QuotaPerUnit bool
}

type ReconcilePlugin interface {
	ReadReconciliation(ctx context.Context, t ManagementTarget, r ReconcileRange) (BackendRequests, error)
}

const (
	MultiplierGroup       = "group"
	MultiplierUser        = "user"
	MultiplierResolved    = "resolved"
	MultiplierPeak        = "peak"
	MultiplierAppliedPeak = "applied_peak"
	MultiplierEffective   = "effective"
)

type RateMultiplier struct {
	Kind  string `json:"kind"`
	Group string `json:"group,omitempty"`
	Value string `json:"value"`
}

type PeakWindow struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	Timezone string `json:"timezone,omitempty"`
}

const (
	BillingModeRatio      = "ratio"
	BillingModePerRequest = "per_request"
)

type ModelPricing struct {
	Model           string   `json:"model"`
	BillingMode     string   `json:"billing_mode"`
	ModelRatio      string   `json:"model_ratio,omitempty"`
	CompletionRatio string   `json:"completion_ratio,omitempty"`
	ModelPrice      string   `json:"model_price,omitempty"`
	CacheRatio      string   `json:"cache_ratio,omitempty"`
	CacheWriteRatio string   `json:"cache_write_ratio,omitempty"`
	Groups          []string `json:"groups,omitempty"`
}

const MaxPricedModels = 500

type BackendPricing struct {
	ReportMeta
	BillingScope    string           `json:"billing_scope"`
	Multipliers     []RateMultiplier `json:"multipliers"`
	PeakWindow      *PeakWindow      `json:"peak_window,omitempty"`
	Models          []ModelPricing   `json:"models,omitempty"`
	ModelsTruncated bool             `json:"models_truncated,omitempty"`
}

type RouteGroup struct {
	Name     string `json:"name"`
	Ratio    string `json:"ratio,omitempty"`
	Auto     bool   `json:"auto,omitempty"`
	Platform string `json:"platform,omitempty"`
	Status   string `json:"status,omitempty"`
}

const MaxRouteModels = 500

type BackendRoutes struct {
	ReportMeta
	Groups          []RouteGroup `json:"groups"`
	Models          []string     `json:"models"`
	ModelsTruncated bool         `json:"models_truncated,omitempty"`
}

type RoutesPlugin interface {
	ReadRoutes(ctx context.Context, t ManagementTarget) (BackendRoutes, error)
}

type UserQuotaPlugin interface {
	ReadUserQuota(ctx context.Context, t ManagementTarget) (BackendQuota, error)
}

type ScopeIdentity struct {
	ID             string   `json:"id"`
	Name           string   `json:"name,omitempty"`
	Privileged     bool     `json:"privileged"`
	BackendAddress string   `json:"backend_address,omitempty"`
	Grants         []string `json:"grants,omitempty"`
}

type ScopeProbePlugin interface {
	ProbeScope(ctx context.Context, t ManagementTarget) (ScopeIdentity, error)
}

const (
	AccountStatusActive      = "active"
	AccountStatusDisabled    = "disabled"
	AccountStatusError       = "error"
	AccountStatusUnavailable = "unavailable"
	AccountStatusRateLimited = "rate_limited"
	AccountStatusPending     = "pending"
	AccountStatusOther       = "other"
)

type BackendAccount struct {
	ID               string     `json:"id"`
	Label            string     `json:"label,omitempty"`
	Provider         string     `json:"provider,omitempty"`
	Type             string     `json:"type,omitempty"`
	Status           string     `json:"status"`
	Schedulable      *bool      `json:"schedulable,omitempty"`
	NextRetryAfter   *time.Time `json:"next_retry_after,omitempty"`
	RateLimitResetAt *time.Time `json:"rate_limit_reset_at,omitempty"`
	OverloadUntil    *time.Time `json:"overload_until,omitempty"`
	LastRefreshAt    *time.Time `json:"last_refresh_at,omitempty"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	SuccessRequests  *int64     `json:"success_requests,omitempty"`
	FailedRequests   *int64     `json:"failed_requests,omitempty"`
	Groups           []string   `json:"groups,omitempty"`
}

const MaxBackendAccounts = 500

type BackendAccounts struct {
	ReportMeta
	Accounts  []BackendAccount `json:"accounts"`
	Truncated bool             `json:"truncated,omitempty"`
}

type AccountsPlugin interface {
	ListAccounts(ctx context.Context, t ManagementTarget) (BackendAccounts, error)
}

func AccountRef(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("og-backend-account\x00" + raw))
	return hex.EncodeToString(sum[:8])
}

func MaskLabel(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !utf8.ValidString(s) {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	const mask = "***"
	head := func(v string, n int) string {
		r := []rune(v)
		if len(r) <= n {
			return string(r[:min(len(r), 1)])
		}
		return string(r[:n])
	}
	if at := strings.LastIndex(s, "@"); at > 0 && at < len(s)-1 {
		local, domain := s[:at], s[at+1:]
		out := head(local, 1) + mask + "@" + head(domain, 1) + mask
		if dot := strings.LastIndex(domain, "."); dot > 0 && dot < len(domain)-1 && len(domain)-dot <= 12 {
			out += domain[dot:]
		}
		return out
	}
	r := []rune(s)
	switch {
	case len(r) <= 4:
		return string(r[:1]) + mask
	case len(r) <= 8:
		return string(r[:2]) + mask
	}
	out := string(r[:2]) + mask + string(r[len(r)-2:])
	if len(out) > 64 {
		return string(r[:2]) + mask
	}
	return out
}

var (
	signalNameRE  = regexp.MustCompile(`^(retry-after|anthropic-ratelimit-unified-[a-z0-9-]{1,64}|x-codex-[a-z0-9-]{1,96}|x-ratelimit-[a-z0-9-]{1,64})$`)
	signalValueRE = regexp.MustCompile(`^[A-Za-z0-9._:+-]{1,64}$`)
)

const MaxQuotaSignals = 32

func CleanQuotaSignals(in map[string]string) []QuotaSignal {
	out := make([]QuotaSignal, 0, len(in))
	for k, v := range in {
		name, value := strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		if signalNameRE.MatchString(name) && signalValueRE.MatchString(value) {
			out = append(out, QuotaSignal{Name: name, Value: value})
		}
	}
	slices.SortFunc(out, func(a, b QuotaSignal) int { return strings.Compare(a.Name, b.Name) })
	if len(out) > MaxQuotaSignals {
		out = out[:MaxQuotaSignals]
	}
	return out
}

type ManagementPlugin interface {
	ReadQuota(ctx context.Context, t ManagementTarget) (BackendQuota, error)
	ReadUsage(ctx context.Context, t ManagementTarget, r UsageRange) (BackendUsage, error)
	ReadPricing(ctx context.Context, t ManagementTarget) (BackendPricing, error)
}

var decimalRE = regexp.MustCompile(`^-?[0-9]{1,30}(\.[0-9]{1,30})?([eE][-+]?[0-9]{1,3})?$`)

func Decimal(s string) string {
	s = strings.TrimSpace(s)
	if !decimalRE.MatchString(s) {
		return ""
	}
	return s
}

func CleanVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 64 {
		return ""
	}
	for _, r := range v {
		if r < 0x21 || r > 0x7e {
			return ""
		}
	}
	return v
}

func CleanLabel(s string, limit int) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > limit {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '�' {
			return ""
		}
	}
	return s
}

const MaxTraceIDLength = 128

func CleanTraceID(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > MaxTraceIDLength {
		return ""
	}
	for _, r := range v {
		if r < 0x21 || r > 0x7e {
			return ""
		}
	}
	return v
}

var ErrBackendTokenNotFound = errors.New("the connection's inference key is not found on the backend")

var ErrBackendTokenAmbiguous = errors.New("more than one backend token matches the connection's inference key")

type BackendTokenRef struct {
	ExternalID string
	KeyHash    string
	Name       string
	Template   []byte
}

type TokenIssuerPlugin interface {
	CurrentToken(ctx context.Context, t ManagementTarget, current Credential) (BackendTokenRef, error)
	IssueToken(ctx context.Context, t ManagementTarget, name string, like BackendTokenRef, record func(BackendTokenRef) error) (BackendTokenRef, Credential, error)
	RevokeToken(ctx context.Context, t ManagementTarget, ref BackendTokenRef) error
}

const GrantTokenIssue = "tokens.issue"

func ManagedKeyHash(salt, key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("og-managed-key\x00" + salt + "\x00" + key))
	return hex.EncodeToString(sum[:])
}
