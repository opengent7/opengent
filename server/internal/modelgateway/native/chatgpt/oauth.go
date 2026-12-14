// 来源：yetone/magpie internal/provider/codex_device_signin.go、signin.go、account.go、
// codex_signin_gone.go、chatgpt_api.go @36f6f507ae873249e3bde3d482147e6a5dc80e01（MIT，见 ../../LICENSE.magpie 与 ../../UPSTREAM.md）。
package chatgpt

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// ClientID is Codex CLI's public OAuth client ID.
	ClientID = "app_EMoamEEZ73f0CkXaXp7hrann"

	DefaultIssuer          = "https://auth.openai.com"
	DefaultBackendBase     = "https://chatgpt.com/backend-api"
	DefaultCodexBase       = "https://chatgpt.com/backend-api/codex"
	DefaultPKCERedirectURI = "http://localhost:1455/auth/callback"
	CodexClientVersion     = "0.169.1"

	OAuthScopes = "openid profile email offline_access api.connectors.read api.connectors.invoke"

	RefreshReasonExpiry    = "proactive_expiry"
	RefreshReasonRecovery  = "unauthorized_recovery"
	RefreshReasonScheduled = "scheduled"
	RefreshReasonForced    = "forced"

	DefaultDeviceCodeWait  = 15 * time.Minute
	DefaultDevicePollFloor = 5 * time.Second
	maxOAuthBody           = 1 << 20
	redactedText           = "[REDACTED]"
)

var (
	// ErrDeviceAuthUnavailable indicates ChatGPT rejected device-code initiation with 404.
	ErrDeviceAuthUnavailable = errors.New("chatgpt device auth unavailable")
	// ErrInvalidCredentials indicates stored OAuth JSON could not be parsed or lacked required tokens.
	ErrInvalidCredentials = errors.New("chatgpt subscription credentials invalid")
	// ErrInvalidCallback indicates a pasted PKCE callback URL failed validation.
	ErrInvalidCallback = errors.New("chatgpt oauth callback invalid")
)

// Endpoints overrides default ChatGPT auth/backend URLs (used in tests; empty fields use official defaults).
type Endpoints struct {
	Issuer      string
	BackendBase string
}

func (e Endpoints) issuer() string {
	if s := strings.TrimRight(strings.TrimSpace(e.Issuer), "/"); s != "" {
		return s
	}
	return DefaultIssuer
}

func (e Endpoints) backendBase() string {
	if s := strings.TrimRight(strings.TrimSpace(e.BackendBase), "/"); s != "" {
		return s
	}
	return DefaultBackendBase
}

func (e Endpoints) codexBase() string {
	b := e.backendBase()
	if strings.HasSuffix(b, "/codex") {
		return b
	}
	return b + "/codex"
}

// Credentials holds decrypted ChatGPT/Codex OAuth tokens in memory only.
// String, GoString, LogValue, and MarshalJSON always redact to prevent accidental secret leaks;
// use MarshalSecretJSON explicitly when writing to envelope-encrypted storage.
type Credentials struct {
	AccessToken  string
	RefreshToken string
	IDToken      string
	AccountID    string
	PlanType     string
	Email        string
	ExpiresAt    *time.Time
	LastRefresh  *time.Time
}

type credentialsWire struct {
	AccessToken  string     `json:"access_token"`
	RefreshToken string     `json:"refresh_token"`
	IDToken      string     `json:"id_token,omitempty"`
	AccountID    string     `json:"account_id,omitempty"`
	PlanType     string     `json:"plan_type,omitempty"`
	Email        string     `json:"email,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	LastRefresh  *time.Time `json:"last_refresh,omitempty"`
}

func (Credentials) String() string               { return redactedText }
func (Credentials) GoString() string             { return redactedText }
func (Credentials) LogValue() slog.Value         { return slog.StringValue(redactedText) }
func (Credentials) MarshalJSON() ([]byte, error) { return []byte(`"` + redactedText + `"`), nil }

// MarshalSecretJSON encodes Credentials for envelope-encrypted secret storage.
func (c Credentials) MarshalSecretJSON() ([]byte, error) {
	return json.Marshal(credentialsWire(c)) //nolint:gosec // explicit secret serialization for envelope encryption
}

// ParseCredentials parses stored secret JSON (flat Credentials or Codex auth.json shape)
// and backfills AccountID, Email, PlanType, and ExpiresAt from JWT claims when omitted.
func ParseCredentials(raw string) (Credentials, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return Credentials{}, ErrInvalidCredentials
	}
	var w credentialsWire
	if err := json.Unmarshal([]byte(trimmed), &w); err != nil {
		return Credentials{}, ErrInvalidCredentials
	}
	if w.AccessToken == "" {
		// Defensive compatibility with Codex auth.json nested {"tokens": {...}} shape.
		var nested struct {
			Tokens struct {
				IDToken      string `json:"id_token"`
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
				AccountID    string `json:"account_id"`
			} `json:"tokens"`
		}
		if json.Unmarshal([]byte(trimmed), &nested) == nil && nested.Tokens.AccessToken != "" {
			w.AccessToken = nested.Tokens.AccessToken
			w.RefreshToken = nested.Tokens.RefreshToken
			w.IDToken = nested.Tokens.IDToken
			w.AccountID = nested.Tokens.AccountID
		}
	}
	if w.AccessToken == "" {
		return Credentials{}, ErrInvalidCredentials
	}
	c := Credentials{
		AccessToken:  w.AccessToken,
		RefreshToken: w.RefreshToken,
		IDToken:      w.IDToken,
		AccountID:    strings.TrimSpace(w.AccountID),
		PlanType:     strings.TrimSpace(w.PlanType),
		Email:        strings.TrimSpace(w.Email),
		ExpiresAt:    w.ExpiresAt,
		LastRefresh:  w.LastRefresh,
	}
	c.populateFromJWT()
	return c, nil
}

func (c *Credentials) populateFromJWT() {
	idClaims := ParseJWTClaims(c.IDToken)
	accessClaims := ParseJWTClaims(c.AccessToken)
	if c.AccountID == "" {
		c.AccountID = firstNonEmpty(idClaims.AccountID, accessClaims.AccountID)
	}
	if c.PlanType == "" {
		c.PlanType = firstNonEmpty(idClaims.PlanType, accessClaims.PlanType)
	}
	if c.Email == "" {
		c.Email = firstNonEmpty(idClaims.Email, accessClaims.Email, idClaims.Sub, accessClaims.Sub)
	}
	if c.ExpiresAt == nil && !accessClaims.Exp.IsZero() {
		exp := accessClaims.Exp.UTC()
		c.ExpiresAt = &exp
	}
}

// JWTClaims contains non-sensitive identity/expiry metadata decoded from an OIDC JWT payload.
type JWTClaims struct {
	Email     string
	Sub       string
	AccountID string
	PlanType  string
	Exp       time.Time
}

// ParseJWTClaims decodes the unverified payload of a JWT to read expiry and OpenAI auth claims.
func ParseJWTClaims(tok string) JWTClaims {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return JWTClaims{}
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return JWTClaims{}
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return JWTClaims{}
	}
	out := JWTClaims{
		Email:     strings.TrimSpace(claimString(m, "email")),
		Sub:       strings.TrimSpace(claimString(m, "sub")),
		AccountID: strings.TrimSpace(claimString(m, "https://api.openai.com/auth", "chatgpt_account_id")),
		PlanType:  strings.TrimSpace(claimString(m, "https://api.openai.com/auth", "chatgpt_plan_type")),
	}
	if exp, ok := m["exp"].(float64); ok && exp > 0 {
		out.Exp = time.Unix(int64(exp), 0).UTC()
	}
	return out
}

func claimString(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[k]
	}
	s, _ := cur.(string)
	return s
}

// StatusError captures an upstream HTTP failure without exposing raw response bodies in Error().
type StatusError struct {
	Operation     string
	StatusCode    int
	TokenExpired  bool
	TokenRevoked  bool
	PermanentGone bool
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("chatgpt %s failed (status %d)", e.Operation, e.StatusCode)
}

// DeviceSigninStart is returned by StartDeviceSignin.
type DeviceSigninStart struct {
	DeviceAuthID    string
	UserCode        string
	VerificationURI string
	IntervalSeconds int
	ExpiresAt       time.Time
}

// DevicePollResult is returned by PollDeviceSignin.
type DevicePollResult struct {
	Status            string // "pending" | "ready" | "refused"
	AuthorizationCode string
	CodeVerifier      string
	RefusedStatus     int
}

// PKCESigninStart is returned by StartPKCESignin.
type PKCESigninStart struct {
	AuthorizeURL string
	CodeVerifier string
	State        string
	RedirectURI  string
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

func postJSON(ctx context.Context, client *http.Client, targetURL string, payload any) (int, []byte, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	ClientHeaders(req.Header, CodexClientVersion)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := httpClientOrDefault(client).Do(req)
	if err != nil {
		return 0, nil, errors.New("chatgpt auth endpoint unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	out, _ := io.ReadAll(io.LimitReader(res.Body, maxOAuthBody))
	return res.StatusCode, out, nil
}

// StartDeviceSignin initiates ChatGPT's Codex device-code flow.
func StartDeviceSignin(ctx context.Context, client *http.Client, ep Endpoints, now time.Time) (DeviceSigninStart, error) {
	base := ep.issuer()
	code, b, err := postJSON(ctx, client, base+"/api/accounts/deviceauth/usercode", map[string]string{
		"client_id": ClientID,
	})
	if err != nil {
		return DeviceSigninStart{}, err
	}
	defer clear(b)
	if code == http.StatusNotFound {
		return DeviceSigninStart{}, ErrDeviceAuthUnavailable
	}
	if code != http.StatusOK {
		return DeviceSigninStart{}, &StatusError{Operation: "device usercode", StatusCode: code}
	}
	var uc struct {
		ID       string `json:"device_auth_id"`
		Code     string `json:"user_code"`
		Code2    string `json:"usercode"`
		Interval any    `json:"interval"`
	}
	if err := json.Unmarshal(b, &uc); err != nil {
		return DeviceSigninStart{}, errors.New("chatgpt device usercode response invalid")
	}
	userCode := strings.TrimSpace(firstNonEmpty(uc.Code, uc.Code2))
	deviceID := strings.TrimSpace(uc.ID)
	if deviceID == "" || userCode == "" {
		return DeviceSigninStart{}, errors.New("chatgpt device usercode response incomplete")
	}
	secs := 5
	switch v := uc.Interval.(type) {
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			secs = n
		}
	case float64:
		if int(v) > 0 {
			secs = int(v)
		}
	}
	if secs < 1 {
		secs = 5
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return DeviceSigninStart{
		DeviceAuthID:    deviceID,
		UserCode:        userCode,
		VerificationURI: base + "/codex/device",
		IntervalSeconds: secs,
		ExpiresAt:       now.UTC().Add(DefaultDeviceCodeWait),
	}, nil
}

// PollDeviceSignin polls ChatGPT once for whether the user finished entering the device code.
func PollDeviceSignin(ctx context.Context, client *http.Client, ep Endpoints, deviceAuthID, userCode string) (DevicePollResult, error) {
	base := ep.issuer()
	code, b, err := postJSON(ctx, client, base+"/api/accounts/deviceauth/token", map[string]string{
		"device_auth_id": deviceAuthID,
		"user_code":      userCode,
	})
	if err != nil {
		return DevicePollResult{}, err
	}
	defer clear(b)
	if code == http.StatusForbidden || code == http.StatusNotFound {
		return DevicePollResult{Status: "pending"}, nil
	}
	if code != http.StatusOK {
		return DevicePollResult{Status: "refused", RefusedStatus: code}, nil
	}
	var ok struct {
		Code     string `json:"authorization_code"`
		Verifier string `json:"code_verifier"`
	}
	if json.Unmarshal(b, &ok) != nil || strings.TrimSpace(ok.Code) == "" || strings.TrimSpace(ok.Verifier) == "" {
		return DevicePollResult{Status: "refused", RefusedStatus: code}, nil
	}
	return DevicePollResult{
		Status:            "ready",
		AuthorizationCode: strings.TrimSpace(ok.Code),
		CodeVerifier:      strings.TrimSpace(ok.Verifier),
	}, nil
}

// StartPKCESignin constructs a Codex browser OAuth PKCE authorization URL (fallback when device auth is unavailable).
func StartPKCESignin(ep Endpoints) (PKCESigninStart, error) {
	verifier, err := randomURLToken(64)
	if err != nil {
		return PKCESigninStart{}, err
	}
	state, err := randomURLToken(24)
	if err != nil {
		return PKCESigninStart{}, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", ClientID)
	q.Set("redirect_uri", DefaultPKCERedirectURI)
	q.Set("scope", OAuthScopes)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("id_token_add_organizations", "true")
	q.Set("codex_cli_simplified_flow", "true")
	q.Set("state", state)
	q.Set("originator", "codex_cli_rs")

	return PKCESigninStart{
		AuthorizeURL: ep.issuer() + "/oauth/authorize?" + q.Encode(),
		CodeVerifier: verifier,
		State:        state,
		RedirectURI:  DefaultPKCERedirectURI,
	}, nil
}

// ParsePKCECallbackURL parses a user-pasted browser callback URL and verifies its OAuth state.
func ParsePKCECallbackURL(rawURL, expectedState string) (string, error) {
	s := strings.TrimSpace(rawURL)
	if s == "" || expectedState == "" {
		return "", ErrInvalidCallback
	}
	var q url.Values
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", ErrInvalidCallback
		}
		q = u.Query()
	} else {
		qStr := strings.TrimPrefix(s, "?")
		if idx := strings.IndexByte(qStr, '?'); idx >= 0 {
			qStr = qStr[idx+1:]
		}
		var err error
		q, err = url.ParseQuery(qStr)
		if err != nil {
			return "", ErrInvalidCallback
		}
	}
	if strings.TrimSpace(q.Get("error")) != "" {
		return "", ErrInvalidCallback
	}
	gotState := strings.TrimSpace(q.Get("state"))
	if subtle.ConstantTimeCompare([]byte(gotState), []byte(expectedState)) != 1 {
		return "", ErrInvalidCallback
	}
	code := strings.TrimSpace(q.Get("code"))
	if code == "" {
		return "", ErrInvalidCallback
	}
	return code, nil
}

// ExchangeCode exchanges a device-auth or PKCE authorization code for ChatGPT OAuth tokens.
func ExchangeCode(ctx context.Context, client *http.Client, ep Endpoints, code, codeVerifier, redirectURI string, now time.Time) (Credentials, error) {
	if strings.TrimSpace(redirectURI) == "" {
		redirectURI = ep.issuer() + "/deviceauth/callback"
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {ClientID},
		"code_verifier": {codeVerifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.issuer()+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return Credentials{}, err
	}
	ClientHeaders(req.Header, CodexClientVersion)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := httpClientOrDefault(client).Do(req)
	if err != nil {
		return Credentials{}, errors.New("chatgpt token endpoint unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(res.Body, maxOAuthBody))
	defer clear(b)
	if res.StatusCode != http.StatusOK {
		return Credentials{}, &StatusError{Operation: "token exchange", StatusCode: res.StatusCode}
	}
	var tok struct {
		IDToken      string `json:"id_token"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if json.Unmarshal(b, &tok) != nil || tok.AccessToken == "" || tok.RefreshToken == "" || tok.IDToken == "" {
		return Credentials{}, errors.New("chatgpt token exchange response incomplete")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ts := now.UTC()
	creds := Credentials{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		IDToken:      tok.IDToken,
		LastRefresh:  &ts,
	}
	creds.populateFromJWT()
	if creds.Email == "" && creds.AccountID == "" {
		return Credentials{}, errors.New("chatgpt id token missing account identity")
	}
	return creds, nil
}

// RefreshToken refreshes a ChatGPT OAuth credential.
// Once dispatched, the HTTP call completes even if the caller's context cancels so OpenAI's rotating
// refresh_token is never discarded mid-flight (Magpie refresh_token_reused protection).
func RefreshToken(ctx context.Context, client *http.Client, ep Endpoints, prev Credentials, reason string, now time.Time) (Credentials, bool, error) {
	if strings.TrimSpace(prev.RefreshToken) == "" {
		return Credentials{}, true, ErrInvalidCredentials
	}
	if err := ctx.Err(); err != nil {
		return Credentials{}, false, err
	}
	if strings.TrimSpace(reason) == "" {
		reason = RefreshReasonExpiry
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	status, b, err := postJSON(rctx, client, ep.issuer()+"/oauth/token", map[string]string{
		"client_id":      ClientID,
		"grant_type":     "refresh_token",
		"refresh_token":  prev.RefreshToken,
		"refresh_reason": reason,
	})
	if err != nil {
		return Credentials{}, false, err
	}
	defer clear(b)

	var fresh struct {
		IDToken      string `json:"id_token"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if status != http.StatusOK || json.Unmarshal(b, &fresh) != nil || fresh.AccessToken == "" {
		gone := status != http.StatusOK && isRefreshPermanentlyGone(status, b)
		return Credentials{}, gone, &StatusError{
			Operation:     "token refresh",
			StatusCode:    status,
			TokenRevoked:  gone,
			PermanentGone: gone,
		}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ts := now.UTC()
	next := prev
	next.AccessToken = fresh.AccessToken
	if fresh.IDToken != "" {
		next.IDToken = fresh.IDToken
	}
	if fresh.RefreshToken != "" {
		next.RefreshToken = fresh.RefreshToken
	}
	next.ExpiresAt = nil
	next.LastRefresh = &ts
	next.populateFromJWT()
	return next, false, nil
}

func extractRefreshErrorCode(b []byte) string {
	var v map[string]json.RawMessage
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	text := func(r json.RawMessage) string {
		var s string
		if json.Unmarshal(r, &s) == nil && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
		return ""
	}
	if s := text(v["error"]); s != "" {
		return s
	}
	var nested map[string]json.RawMessage
	if json.Unmarshal(v["error"], &nested) == nil {
		if s := text(nested["code"]); s != "" {
			return s
		}
	}
	return text(v["code"])
}

func isRefreshPermanentlyGone(status int, body []byte) bool {
	code := strings.ToLower(extractRefreshErrorCode(body))
	switch {
	case code == "refresh_token_expired", code == "refresh_token_reused", code == "refresh_token_invalidated":
		return true
	case status == http.StatusBadRequest && code == "invalid_grant":
		return true
	}
	return status == http.StatusUnauthorized && code != ""
}

// RevokeToken performs best-effort OAuth refresh-token revocation against OpenAI's revocation endpoint.
// Discovered revocation URLs are validated to share the same scheme and host as the issuer.
func RevokeToken(ctx context.Context, client *http.Client, ep Endpoints, refreshToken string) error {
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" {
		return nil
	}
	base := ep.issuer()
	issuerURL, err := url.Parse(base)
	if err != nil {
		return err
	}
	revokeURL := base + "/oauth/revoke"
	discReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/.well-known/openid-configuration", nil)
	if err == nil {
		ClientHeaders(discReq.Header, CodexClientVersion)
		if res, derr := httpClientOrDefault(client).Do(discReq); derr == nil {
			var disc struct {
				Revoke string `json:"revocation_endpoint"`
			}
			_ = json.NewDecoder(io.LimitReader(res.Body, maxOAuthBody)).Decode(&disc)
			_ = res.Body.Close()
			if u, uerr := url.Parse(strings.TrimSpace(disc.Revoke)); uerr == nil &&
				strings.EqualFold(u.Scheme, issuerURL.Scheme) &&
				strings.EqualFold(u.Host, issuerURL.Host) &&
				u.User == nil {
				revokeURL = u.String()
			}
		}
	}
	form := url.Values{
		"token":           {refreshToken},
		"token_type_hint": {"refresh_token"},
		"client_id":       {ClientID},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, revokeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	ClientHeaders(req.Header, CodexClientVersion)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := httpClientOrDefault(client).Do(req)
	if err != nil {
		return errors.New("chatgpt revoke endpoint unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxOAuthBody))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return &StatusError{Operation: "token revoke", StatusCode: res.StatusCode}
	}
	return nil
}

func randomURLToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
