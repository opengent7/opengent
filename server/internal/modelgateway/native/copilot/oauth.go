// 来源：yetone/magpie internal/provider/copilot_signin.go、copilot_ghe.go、copilot_accounts.go、
// copilot_entitlement.go、copilot_tos.go、account.go、subscription_usage.go @36f6f507ae873249e3bde3d482147e6a5dc80e01
// （MIT，见 ../../LICENSE.magpie 与 ../../UPSTREAM.md）。
package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/domain"
)

const (
	// ClientID is GitHub Copilot editor OAuth App client ID.
	ClientID = "Iv1.b507a08c87ecfe98"

	DefaultAPIBase      = "https://api.githubcopilot.com"
	EditorVersion       = "vscode/1.140.0"
	EditorPluginVersion = "copilot-chat/0.68.0"
	IntegrationID       = "vscode-chat"
	UserAgent           = "GitHubCopilotChat/0.68.0"
	APIVersion          = "2026-01-09"
	ModelsAPIVersion    = "2026-08-01"

	DefaultDeviceCodeWait = 15 * time.Minute
	defaultToSHold        = time.Hour
	maxOAuthBody          = 1 << 20
	redactedText          = "[REDACTED]"
)

var (
	ErrInvalidHost        = errors.New("copilot enterprise host must be empty, github.com, or <org>.ghe.com")
	ErrInvalidCredentials = errors.New("copilot subscription credentials invalid")
	ErrNoSubscription     = errors.New("github account has no copilot subscription")

	gheSubdomainRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	tosWordsRE     = regexp.MustCompile(`(?i)for more on scraping github|github terms of service|review our terms of service|rate limit`)
)

// Endpoints overrides default GitHub/Copilot URLs (used in tests; empty fields use official endpoints).
type Endpoints struct {
	DeviceURL        string
	OAuthTokenURL    string
	TokenExchangeURL string
	UserURL          string
	CopilotUserURL   string
	APIBase          string
	VerificationURI  string
}

func (e Endpoints) isOverridden() bool {
	return e.DeviceURL != "" || e.OAuthTokenURL != "" || e.TokenExchangeURL != "" ||
		e.UserURL != "" || e.CopilotUserURL != "" || e.APIBase != ""
}

func (e Endpoints) deviceURL(host string) string {
	if e.DeviceURL != "" {
		return e.DeviceURL
	}
	if host == "" {
		return "https://github.com/login/device/code"
	}
	return "https://" + host + "/login/device/code"
}

func (e Endpoints) oauthTokenURL(host string) string {
	if e.OAuthTokenURL != "" {
		return e.OAuthTokenURL
	}
	if host == "" {
		return "https://github.com/login/oauth/access_token"
	}
	return "https://" + host + "/login/oauth/access_token"
}

func (e Endpoints) verificationURI(host string) string {
	if e.VerificationURI != "" {
		return e.VerificationURI
	}
	if host == "" {
		return "https://github.com/login/device"
	}
	return "https://" + host + "/login/device"
}

func (e Endpoints) tokenExchangeURL(host string) string {
	if e.TokenExchangeURL != "" {
		return e.TokenExchangeURL
	}
	if host == "" {
		return "https://api.github.com/copilot_internal/v2/token"
	}
	return "https://api." + host + "/copilot_internal/v2/token"
}

func (e Endpoints) userURL(host string) string {
	if e.UserURL != "" {
		return e.UserURL
	}
	if host == "" {
		return "https://api.github.com/user"
	}
	return "https://api." + host + "/user"
}

func (e Endpoints) copilotUserURL(host string) string {
	if e.CopilotUserURL != "" {
		return e.CopilotUserURL
	}
	if host == "" {
		return "https://api.github.com/copilot_internal/user"
	}
	return "https://api." + host + "/copilot_internal/user"
}

func (e Endpoints) apiBase(host string) string {
	if e.APIBase != "" {
		return strings.TrimRight(e.APIBase, "/")
	}
	if host == "" {
		return DefaultAPIBase
	}
	return "https://copilot-api." + host
}

// ValidateEnterpriseHost validates a Copilot sign-in host:
// "" / "github.com" / "www.github.com" normalize to ""; "<org>.ghe.com" returns normalized host;
// all other domains, IPs, ports, paths, or userinfo are rejected to prevent token exfiltration / SSRF.
func ValidateEnterpriseHost(raw string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(raw))
	if h == "" {
		return "", nil
	}
	if strings.Contains(h, "://") {
		u, err := url.Parse(h)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") ||
			u.User != nil || u.Port() != "" || (u.Path != "" && u.Path != "/") ||
			u.RawQuery != "" || u.Fragment != "" {
			return "", ErrInvalidHost
		}
		h = strings.ToLower(u.Hostname())
	}
	h = strings.TrimSuffix(h, "/")
	if h == "" || h == "github.com" || h == "www.github.com" {
		return "", nil
	}
	if name, ok := strings.CutSuffix(h, ".ghe.com"); ok && gheSubdomainRE.MatchString(name) {
		return h, nil
	}
	return "", ErrInvalidHost
}

// Credentials holds a decrypted GitHub Copilot OAuth token in memory only.
// String, GoString, LogValue, and MarshalJSON redact the token; use MarshalSecretJSON for encrypted storage.
type Credentials struct {
	GitHubToken    string
	EnterpriseHost string
	Login          string
	PlanType       string
	AccessSKU      string
}

type credentialsWire struct {
	GitHubToken    string `json:"github_token"`
	EnterpriseHost string `json:"enterprise_host,omitempty"`
	Login          string `json:"login,omitempty"`
	PlanType       string `json:"plan_type,omitempty"`
	AccessSKU      string `json:"access_sku,omitempty"`
}

func (Credentials) String() string               { return redactedText }
func (Credentials) GoString() string             { return redactedText }
func (Credentials) LogValue() slog.Value         { return slog.StringValue(redactedText) }
func (Credentials) MarshalJSON() ([]byte, error) { return []byte(`"` + redactedText + `"`), nil }

// MarshalSecretJSON encodes Credentials for envelope-encrypted secret storage.
func (c Credentials) MarshalSecretJSON() ([]byte, error) {
	return json.Marshal(credentialsWire(c)) //nolint:gosec // explicit secret serialization for envelope encryption
}

// ParseCredentials parses stored secret JSON into Copilot Credentials and validates EnterpriseHost.
func ParseCredentials(raw string) (Credentials, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return Credentials{}, ErrInvalidCredentials
	}
	var w credentialsWire
	if err := json.Unmarshal([]byte(trimmed), &w); err != nil {
		return Credentials{}, ErrInvalidCredentials
	}
	if strings.TrimSpace(w.GitHubToken) == "" {
		return Credentials{}, ErrInvalidCredentials
	}
	host, err := ValidateEnterpriseHost(w.EnterpriseHost)
	if err != nil {
		return Credentials{}, ErrInvalidCredentials
	}
	return Credentials{
		GitHubToken:    strings.TrimSpace(w.GitHubToken),
		EnterpriseHost: host,
		Login:          strings.TrimSpace(w.Login),
		PlanType:       strings.TrimSpace(w.PlanType),
		AccessSKU:      strings.TrimSpace(w.AccessSKU),
	}, nil
}

// StatusError captures an upstream GitHub/Copilot failure without exposing raw response bodies or tokens.
type StatusError struct {
	Operation    string
	StatusCode   int
	TokenRevoked bool
	Restricted   bool
	RetryAfter   time.Duration
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("copilot %s failed (status %d)", e.Operation, e.StatusCode)
}

// IsToSRefused reports whether GitHub refused a Copilot token/user call under Terms of Service or abuse limits.
func IsToSRefused(status int, body []byte) bool {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return false
	}
	return tosWordsRE.Match(body)
}

// DeviceSigninStart is returned by StartDeviceSignin.
type DeviceSigninStart struct {
	DeviceCode      string
	UserCode        string
	VerificationURI string
	IntervalSeconds int
	ExpiresAt       time.Time
	EnterpriseHost  string
}

// DevicePollResult is returned by PollDeviceSignin.
type DevicePollResult struct {
	Status      string // "pending" | "slow_down" | "ready" | "expired" | "denied" | "failed"
	GitHubToken string
	ErrorCode   string
}

func httpClientOrDefault(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func setCopilotEditorHeaders(h http.Header) {
	h.Set("Editor-Version", EditorVersion)
	h.Set("Editor-Plugin-Version", EditorPluginVersion)
	h.Set("Copilot-Integration-Id", IntegrationID)
	h.Set("User-Agent", UserAgent)
}

func postFormJSON(ctx context.Context, client *http.Client, targetURL string, form url.Values, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", UserAgent)
	res, err := httpClientOrDefault(client).Do(req)
	if err != nil {
		return 0, errors.New("github auth endpoint unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(res.Body, maxOAuthBody))
	defer clear(b)
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, &StatusError{Operation: "device oauth", StatusCode: res.StatusCode}
	}
	if err := json.Unmarshal(b, out); err != nil {
		return res.StatusCode, errors.New("github oauth response invalid")
	}
	return res.StatusCode, nil
}

// StartDeviceSignin initiates GitHub's OAuth device flow for Copilot on github.com or <org>.ghe.com.
func StartDeviceSignin(ctx context.Context, client *http.Client, enterpriseHost string, ep Endpoints, now time.Time) (DeviceSigninStart, error) {
	host, err := ValidateEnterpriseHost(enterpriseHost)
	if err != nil {
		return DeviceSigninStart{}, err
	}
	var dc struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		URI        string `json:"verification_uri"`
		ExpiresIn  int    `json:"expires_in"`
		Interval   int    `json:"interval"`
	}
	if _, err := postFormJSON(ctx, client, ep.deviceURL(host), url.Values{
		"client_id": {ClientID},
		"scope":     {"read:user"},
	}, &dc); err != nil {
		return DeviceSigninStart{}, err
	}
	if strings.TrimSpace(dc.DeviceCode) == "" || strings.TrimSpace(dc.UserCode) == "" {
		return DeviceSigninStart{}, errors.New("github device code response incomplete")
	}
	uri := strings.TrimSpace(dc.URI)
	if uri == "" {
		uri = ep.verificationURI(host)
	}
	interval := dc.Interval
	if interval < 5 {
		interval = 5
	}
	wait := DefaultDeviceCodeWait
	if dc.ExpiresIn > 0 {
		wait = time.Duration(dc.ExpiresIn) * time.Second
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return DeviceSigninStart{
		DeviceCode:      strings.TrimSpace(dc.DeviceCode),
		UserCode:        strings.TrimSpace(dc.UserCode),
		VerificationURI: uri,
		IntervalSeconds: interval,
		ExpiresAt:       now.UTC().Add(wait),
		EnterpriseHost:  host,
	}, nil
}

// PollDeviceSignin polls GitHub once for device-flow completion.
func PollDeviceSignin(ctx context.Context, client *http.Client, enterpriseHost string, ep Endpoints, deviceCode string) (DevicePollResult, error) {
	host, err := ValidateEnterpriseHost(enterpriseHost)
	if err != nil {
		return DevicePollResult{}, err
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if _, err := postFormJSON(ctx, client, ep.oauthTokenURL(host), url.Values{
		"client_id":   {ClientID},
		"device_code": {deviceCode},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	}, &tok); err != nil {
		return DevicePollResult{}, err
	}
	switch tok.Error {
	case "authorization_pending":
		return DevicePollResult{Status: "pending"}, nil
	case "slow_down":
		return DevicePollResult{Status: "slow_down"}, nil
	case "expired_token":
		return DevicePollResult{Status: "expired", ErrorCode: tok.Error}, nil
	case "access_denied":
		return DevicePollResult{Status: "denied", ErrorCode: tok.Error}, nil
	case "":
		if strings.TrimSpace(tok.AccessToken) == "" {
			return DevicePollResult{Status: "failed"}, nil
		}
		return DevicePollResult{
			Status:      "ready",
			GitHubToken: strings.TrimSpace(tok.AccessToken),
		}, nil
	default:
		return DevicePollResult{Status: "failed", ErrorCode: tok.Error}, nil
	}
}

// UserQuotaResult holds GitHub handle, Copilot plan/SKU, and rolling quota windows.
type UserQuotaResult struct {
	Login     string
	PlanType  string
	AccessSKU string
	Snapshot  *domain.SubscriptionQuotaSnapshot
}

var copilotPlans = map[string]string{
	"free":           "Free",
	"individual":     "Pro",
	"individual_pro": "Pro+",
	"individual_max": "Max",
	"individual_edu": "Education",
	"business":       "Business",
	"enterprise":     "Enterprise",
}

var copilotTiers = map[string]string{
	"free":       "free",
	"education":  "edu",
	"pro":        "pro",
	"pro+":       "pro_plus",
	"max":        "max",
	"business":   "business",
	"enterprise": "enterprise",
}

func planLabel(plan, sku string) string {
	if sku == "free_educational_quota" {
		return "Education"
	}
	if sku == "free_limited_copilot" {
		return "Free"
	}
	if name := copilotPlans[strings.ToLower(strings.TrimSpace(plan))]; name != "" {
		return name
	}
	plan = strings.TrimSpace(plan)
	if plan != "" {
		return strings.ToUpper(plan[:1]) + plan[1:]
	}
	return ""
}

func planTier(plan, sku string) string {
	return copilotTiers[strings.ToLower(planLabel(plan, sku))]
}

type copilotNumber struct {
	n  float64
	ok bool
}

func (c *copilotNumber) UnmarshalJSON(b []byte) error {
	var n float64
	if json.Unmarshal(b, &n) == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
		*c = copilotNumber{n: n, ok: true}
		return nil
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		if n, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			*c = copilotNumber{n: n, ok: true}
		}
	}
	return nil
}

func (c copilotNumber) value() (float64, bool) { return c.n, c.ok }

// FetchUserAndQuota retrieves GitHub login (when fetchLogin is true) and Copilot entitlement/quota snapshots.
func FetchUserAndQuota(ctx context.Context, client *http.Client, enterpriseHost string, ep Endpoints, githubToken string, fetchLogin bool, now time.Time) (UserQuotaResult, error) {
	host, err := ValidateEnterpriseHost(enterpriseHost)
	if err != nil {
		return UserQuotaResult{}, err
	}
	var out UserQuotaResult
	if fetchLogin {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.userURL(host), nil)
		if err != nil {
			return UserQuotaResult{}, err
		}
		req.Header.Set("Authorization", "token "+githubToken)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", UserAgent)
		res, err := httpClientOrDefault(client).Do(req)
		if err != nil {
			return UserQuotaResult{}, errors.New("github user endpoint unreachable")
		}
		b, _ := io.ReadAll(io.LimitReader(res.Body, maxOAuthBody))
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			clear(b)
			return UserQuotaResult{}, &StatusError{
				Operation:    "github user",
				StatusCode:   res.StatusCode,
				TokenRevoked: res.StatusCode == http.StatusUnauthorized,
			}
		}
		var gh struct {
			Login string `json:"login"`
		}
		if json.Unmarshal(b, &gh) != nil || strings.TrimSpace(gh.Login) == "" {
			clear(b)
			return UserQuotaResult{}, errors.New("github user response missing login")
		}
		clear(b)
		out.Login = strings.TrimSpace(gh.Login)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.copilotUserURL(host), nil)
	if err != nil {
		return UserQuotaResult{}, err
	}
	req.Header.Set("Authorization", "token "+githubToken)
	req.Header.Set("Accept", "application/json")
	setCopilotEditorHeaders(req.Header)
	res, err := httpClientOrDefault(client).Do(req)
	if err != nil {
		return UserQuotaResult{}, errors.New("copilot user endpoint unreachable")
	}
	b, _ := io.ReadAll(io.LimitReader(res.Body, maxOAuthBody))
	_ = res.Body.Close()
	defer clear(b)

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if IsToSRefused(res.StatusCode, b) {
			return UserQuotaResult{}, &StatusError{
				Operation:  "copilot user",
				StatusCode: res.StatusCode,
				Restricted: true,
				RetryAfter: parseRetryAfterHeader(res.Header, now),
			}
		}
		if fetchLogin && (res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusNotFound) {
			return UserQuotaResult{}, ErrNoSubscription
		}
		return UserQuotaResult{}, &StatusError{
			Operation:    "copilot user",
			StatusCode:   res.StatusCode,
			TokenRevoked: res.StatusCode == http.StatusUnauthorized,
		}
	}

	var data struct {
		Plan      string `json:"copilot_plan"`
		AccessSKU string `json:"access_type_sku"`
		Snapshots map[string]struct {
			Unlimited   bool          `json:"unlimited"`
			HasQuota    *bool         `json:"has_quota"`
			Entitlement copilotNumber `json:"entitlement"`
			Remaining   copilotNumber `json:"quota_remaining"`
			Percent     *float64      `json:"percent_remaining"`
			Overage     bool          `json:"overage_permitted"`
			ResetAt     copilotNumber `json:"quota_reset_at"`
		} `json:"quota_snapshots"`
		Reset    string `json:"quota_reset_date_utc"`
		ResetDay string `json:"quota_reset_date"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return UserQuotaResult{}, errors.New("copilot user response invalid")
	}

	if now.IsZero() {
		now = time.Now().UTC()
	}
	out.PlanType = planLabel(data.Plan, data.AccessSKU)
	out.AccessSKU = strings.TrimSpace(data.AccessSKU)

	var defaultReset string
	if t, err := time.Parse(time.RFC3339, data.Reset); err == nil {
		defaultReset = t.UTC().Format(time.RFC3339)
	} else if t, err := time.Parse("2006-01-02", data.ResetDay); err == nil {
		defaultReset = t.UTC().Format(time.RFC3339)
	}

	managed := strings.EqualFold(data.Plan, "business") || strings.EqualFold(data.Plan, "enterprise")
	const monthSecs = int64(30 * 24 * 60 * 60)
	windows := make([]domain.SubscriptionQuotaWindow, 0, 3)
	var unlimited []domain.SubscriptionQuotaWindow

	for _, spec := range []struct{ id, name string }{
		{"chat", "Chat requests"},
		{"completions", "Completions"},
		{"premium_interactions", "Premium requests"},
	} {
		w, ok := data.Snapshots[spec.id]
		if !ok {
			continue
		}
		resetsAt := defaultReset
		if sec, ok := w.ResetAt.value(); ok && sec > 0 {
			resetsAt = time.Unix(int64(sec), 0).UTC().Format(time.RFC3339)
		}
		if w.Unlimited {
			if spec.id == "premium_interactions" && w.HasQuota != nil && !*w.HasQuota {
				windows = append(windows, domain.SubscriptionQuotaWindow{
					Name:          spec.name,
					UsedPercent:   100,
					WindowSeconds: monthSecs,
					ResetsAt:      resetsAt,
					Aside:         w.Overage && !managed,
				})
				continue
			}
			unlimited = append(unlimited, domain.SubscriptionQuotaWindow{
				Name:      spec.name,
				Unlimited: true,
				Aside:     true,
			})
			continue
		}
		ent, entOK := w.Entitlement.value()
		if entOK && ent <= 0 {
			continue
		}
		var used float64
		var remPtr, entPtr *int64
		if rem, ok := w.Remaining.value(); entOK && ok {
			n := max(0, ent-rem)
			used = min(100, 100*n/ent)
			r := int64(math.Round(max(0, rem)))
			e := int64(math.Round(ent))
			remPtr, entPtr = &r, &e
		} else if w.Percent != nil && !math.IsNaN(*w.Percent) && !math.IsInf(*w.Percent, 0) {
			used = min(100, max(0, 100-*w.Percent))
		} else {
			continue
		}
		windows = append(windows, domain.SubscriptionQuotaWindow{
			Name:          spec.name,
			UsedPercent:   used,
			WindowSeconds: monthSecs,
			ResetsAt:      resetsAt,
			Aside:         spec.id == "completions" || (spec.id == "premium_interactions" && w.Overage && !managed),
			Remaining:     remPtr,
			Entitlement:   entPtr,
		})
	}
	windows = append(windows, unlimited...)
	out.Snapshot = &domain.SubscriptionQuotaSnapshot{
		PlanType:   out.PlanType,
		ObservedAt: now.UTC().Format(time.RFC3339),
		Windows:    windows,
	}
	return out, nil
}

// SessionToken is a short-lived Copilot API bearer token returned by /copilot_internal/v2/token.
type SessionToken struct {
	Token     string
	ExpiresAt time.Time
	APIBase   string
}

func (SessionToken) String() string               { return redactedText }
func (SessionToken) GoString() string             { return redactedText }
func (SessionToken) LogValue() slog.Value         { return slog.StringValue(redactedText) }
func (SessionToken) MarshalJSON() ([]byte, error) { return []byte(`"` + redactedText + `"`), nil }

// ExchangeSessionToken trades a long-lived GitHub OAuth token for a short-lived Copilot API session token.
func ExchangeSessionToken(ctx context.Context, client *http.Client, enterpriseHost string, ep Endpoints, githubToken string, now time.Time) (SessionToken, error) {
	host, err := ValidateEnterpriseHost(enterpriseHost)
	if err != nil {
		return SessionToken{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.tokenExchangeURL(host), nil)
	if err != nil {
		return SessionToken{}, err
	}
	req.Header.Set("Authorization", "token "+githubToken)
	req.Header.Set("Accept", "application/json")
	setCopilotEditorHeaders(req.Header)

	res, err := httpClientOrDefault(client).Do(req)
	if err != nil {
		return SessionToken{}, errors.New("copilot token exchange endpoint unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(res.Body, maxOAuthBody))
	defer clear(b)

	if res.StatusCode != http.StatusOK {
		if IsToSRefused(res.StatusCode, b) {
			return SessionToken{}, &StatusError{
				Operation:  "token exchange",
				StatusCode: res.StatusCode,
				Restricted: true,
				RetryAfter: parseRetryAfterHeader(res.Header, now),
			}
		}
		return SessionToken{}, &StatusError{
			Operation:    "token exchange",
			StatusCode:   res.StatusCode,
			TokenRevoked: res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden,
		}
	}
	var wireResp struct {
		Token     string `json:"token"`
		ExpiresAt int64  `json:"expires_at"`
		Endpoints struct {
			API string `json:"api"`
		} `json:"endpoints"`
	}
	if json.Unmarshal(b, &wireResp) != nil || strings.TrimSpace(wireResp.Token) == "" {
		return SessionToken{}, errors.New("copilot token exchange response incomplete")
	}
	apiBase := ep.apiBase(host)
	if returned := strings.TrimRight(strings.TrimSpace(wireResp.Endpoints.API), "/"); returned != "" {
		if validCopilotAPIBase(returned, host, ep.isOverridden()) {
			apiBase = returned
		}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	exp := now.UTC().Add(20 * time.Minute)
	if wireResp.ExpiresAt > 0 {
		exp = time.Unix(wireResp.ExpiresAt, 0).UTC()
	}
	return SessionToken{
		Token:     strings.TrimSpace(wireResp.Token),
		ExpiresAt: exp,
		APIBase:   apiBase,
	}, nil
}

func validCopilotAPIBase(raw, enterpriseHost string, allowOverride bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	if allowOverride {
		return u.Scheme == "http" || u.Scheme == "https"
	}
	if u.Scheme != "https" || u.Port() != "" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if enterpriseHost == "" {
		return h == "api.githubcopilot.com" || strings.HasSuffix(h, ".githubcopilot.com")
	}
	return h == enterpriseHost || strings.HasSuffix(h, "."+enterpriseHost)
}

func parseRetryAfterHeader(h http.Header, now time.Time) time.Duration {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if ra := strings.TrimSpace(h.Get("Retry-After")); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
			return min(time.Duration(secs)*time.Second, 24*time.Hour)
		}
		if t, err := http.ParseTime(ra); err == nil && t.After(now) {
			return min(t.Sub(now), 24*time.Hour)
		}
	}
	if reset := strings.TrimSpace(h.Get("X-RateLimit-Reset")); reset != "" {
		if unix, err := strconv.ParseInt(reset, 10, 64); err == nil {
			if t := time.Unix(unix, 0).UTC(); t.After(now) {
				return min(t.Sub(now), 24*time.Hour)
			}
		}
	}
	return defaultToSHold
}

// SessionCache caches short-lived Copilot API session tokens and temporary ToS holds in memory.
type SessionCache struct {
	mu      sync.Mutex
	entries map[string]SessionToken
	holds   map[string]time.Time
	sf      singleflight.Group
}

// GetOrExchange returns a cached session token (with 2-minute refresh margin) or exchanges a fresh one.
func (c *SessionCache) GetOrExchange(
	ctx context.Context,
	cacheKey string,
	client *http.Client,
	enterpriseHost string,
	ep Endpoints,
	githubToken string,
	now time.Time,
) (SessionToken, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	c.mu.Lock()
	if until, held := c.holds[cacheKey]; held {
		if now.Before(until) {
			c.mu.Unlock()
			return SessionToken{}, &StatusError{
				Operation:  "token exchange",
				StatusCode: http.StatusForbidden,
				Restricted: true,
				RetryAfter: until.Sub(now),
			}
		}
		delete(c.holds, cacheKey)
	}
	if s, ok := c.entries[cacheKey]; ok && now.Add(2*time.Minute).Before(s.ExpiresAt) {
		c.mu.Unlock()
		return s, nil
	}
	c.mu.Unlock()

	v, err, _ := c.sf.Do(cacheKey, func() (any, error) {
		s, err := ExchangeSessionToken(ctx, client, enterpriseHost, ep, githubToken, now)
		if err != nil {
			var se *StatusError
			if errors.As(err, &se) && se.Restricted {
				holdDur := se.RetryAfter
				if holdDur <= 0 {
					holdDur = defaultToSHold
				}
				c.mu.Lock()
				if c.holds == nil {
					c.holds = make(map[string]time.Time)
				}
				c.holds[cacheKey] = now.Add(holdDur)
				c.mu.Unlock()
			}
			return SessionToken{}, err
		}
		c.set(cacheKey, s, now)
		return s, nil
	})
	if err != nil {
		return SessionToken{}, err
	}
	return v.(SessionToken), nil
}

func (c *SessionCache) set(key string, s SessionToken, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]SessionToken)
	}
	if len(c.entries) >= 256 {
		for k, v := range c.entries {
			if !now.Add(2 * time.Minute).Before(v.ExpiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= 256 {
			var oldestKey string
			var oldestExp time.Time
			for k, v := range c.entries {
				if oldestKey == "" || v.ExpiresAt.Before(oldestExp) {
					oldestKey, oldestExp = k, v.ExpiresAt
				}
			}
			if oldestKey != "" {
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[key] = s
	delete(c.holds, key)
}

// Invalidate evicts cached sessions and holds for cacheKey (e.g. on re-login or account deletion).
func (c *SessionCache) Invalidate(cacheKey string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, cacheKey)
	delete(c.holds, cacheKey)
}
