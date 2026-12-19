package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/copilot"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func TestSubscriptionInternalEndpointsRequireControlPlaneCert(t *testing.T) {
	e := newProbeEnv(t)
	paths := []string{
		SubscriptionStartDevicePath,
		SubscriptionPollDevicePath,
		SubscriptionExchangeCodePath,
		SubscriptionRefreshTokenPath,
		SubscriptionFetchUsagePath,
		SubscriptionRevokeTokenPath,
		SubscriptionEvictSessionPath,
	}
	for _, p := range paths {
		resp, err := e.clientWith(e.cert).Post(e.srv.URL+p, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("POST %s: %v", p, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("POST %s with instance cert = %d, want 403", p, resp.StatusCode)
		}
	}
}

func TestSubscriptionInternalRPCsRoundTrip(t *testing.T) {
	var revoked atomic.Int32
	var mockChatGPTURL string
	mockChatGPT := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			_, _ = io.WriteString(w, `{"device_auth_id":"da_123","user_code":"ABCD-9876","interval":5}`)
		case "/api/accounts/deviceauth/token":
			_, _ = io.WriteString(w, `{"authorization_code":"ac_777","code_verifier":"cv_777"}`)
		case "/oauth/token":
			hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
			pay := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"u@example.com","https://api.openai.com/auth":{"chatgpt_account_id":"acct_123","chatgpt_plan_type":"plus"},"exp":1893456000}`))
			idTok := hdr + "." + pay + ".sig"
			_, _ = io.WriteString(w, `{"id_token":"`+idTok+`","access_token":"`+idTok+`","refresh_token":"rt_fresh_5678","expires_in":3600}`)
		case "/backend-api/wham/usage":
			_, _ = io.WriteString(w, `{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":35,"limit_window_seconds":18000,"reset_at":1800000000}}}`)
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"revocation_endpoint": mockChatGPTURL + "/oauth/revoke"})
		case "/oauth/revoke":
			revoked.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	mockChatGPTURL = mockChatGPT.URL
	t.Cleanup(mockChatGPT.Close)

	mockCopilot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/login/device/code":
			_, _ = io.WriteString(w, `{"device_code":"dc_999","user_code":"GH-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`)
		case "/login/oauth/access_token":
			_, _ = io.WriteString(w, `{"access_token":"ghu_token_abcd"}`)
		case "/user":
			_, _ = io.WriteString(w, `{"login":"octocat"}`)
		case "/copilot_internal/user":
			_, _ = io.WriteString(w, `{"copilot_plan":"individual","access_type_sku":"copilot_for_individuals","quota_reset_date_utc":"2027-01-01T00:00:00Z","quota_snapshots":{"premium_interactions":{"entitlement":300,"remaining":240,"percent_remaining":80,"unlimited":false}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mockCopilot.Close)

	e := newProbeEnv(t)
	e.proxy.ModelGateway.SavedNativeProbeClient = mockChatGPT.Client()
	e.proxy.ModelGateway.ChatGPTEndpoints = chatgpt.Endpoints{
		Issuer:      mockChatGPT.URL,
		BackendBase: mockChatGPT.URL + "/backend-api",
	}
	e.proxy.ModelGateway.CopilotEndpoints = copilot.Endpoints{
		DeviceURL:        mockCopilot.URL + "/login/device/code",
		OAuthTokenURL:    mockCopilot.URL + "/login/oauth/access_token",
		TokenExchangeURL: mockCopilot.URL + "/copilot_internal/v2/token",
		UserURL:          mockCopilot.URL + "/user",
		CopilotUserURL:   mockCopilot.URL + "/copilot_internal/user",
		APIBase:          mockCopilot.URL,
		VerificationURI:  "https://github.com/login/device",
	}

	c := e.controlClient(t, ControlPlaneComponent)
	ctx := context.Background()

	cgStart, err := c.StartSubscriptionDevice(ctx, SubscriptionStartDeviceRequest{UpstreamProvider: domain.UpstreamChatGPT})
	if err != nil || !cgStart.OK || cgStart.UserCode != "ABCD-9876" || cgStart.DeviceID != "da_123" {
		t.Fatalf("StartSubscriptionDevice chatgpt: %+v %v", cgStart, err)
	}
	cgPoll, err := c.PollSubscriptionDevice(ctx, SubscriptionPollDeviceRequest{
		UpstreamProvider: domain.UpstreamChatGPT, DeviceID: cgStart.DeviceID, UserCode: cgStart.UserCode,
	})
	if err != nil || !cgPoll.OK || cgPoll.Status != "ready" || cgPoll.PlanType != "plus" || cgPoll.CredentialJSON == "" {
		t.Fatalf("PollSubscriptionDevice chatgpt: %+v %v", cgPoll, err)
	}
	cgRef, err := c.RefreshSubscriptionToken(ctx, SubscriptionRefreshTokenRequest{
		UpstreamProvider: domain.UpstreamChatGPT, CredentialJSON: cgPoll.CredentialJSON, Reason: chatgpt.RefreshReasonExpiry,
	})
	if err != nil || !cgRef.OK || cgRef.CredentialJSON == "" {
		t.Fatalf("RefreshSubscriptionToken chatgpt: %+v %v", cgRef, err)
	}
	cgUsage, err := c.FetchSubscriptionUsage(ctx, SubscriptionFetchUsageRequest{
		UpstreamProvider: domain.UpstreamChatGPT, CredentialJSON: cgRef.CredentialJSON,
	})
	if err != nil || !cgUsage.OK || cgUsage.Snapshot == nil || len(cgUsage.Snapshot.Windows) != 1 {
		t.Fatalf("FetchSubscriptionUsage chatgpt: %+v %v", cgUsage, err)
	}
	cgRev, err := c.RevokeSubscriptionToken(ctx, SubscriptionRevokeTokenRequest{
		UpstreamProvider: domain.UpstreamChatGPT, CredentialJSON: cgRef.CredentialJSON,
	})
	if err != nil || !cgRev.OK || revoked.Load() != 1 {
		t.Fatalf("RevokeSubscriptionToken chatgpt: %+v %v revoked=%d", cgRev, err, revoked.Load())
	}

	cpStart, err := c.StartSubscriptionDevice(ctx, SubscriptionStartDeviceRequest{UpstreamProvider: domain.UpstreamCopilot})
	if err != nil || !cpStart.OK || cpStart.UserCode != "GH-1234" {
		t.Fatalf("StartSubscriptionDevice copilot: %+v %v", cpStart, err)
	}
	cpPoll, err := c.PollSubscriptionDevice(ctx, SubscriptionPollDeviceRequest{
		UpstreamProvider: domain.UpstreamCopilot, DeviceID: cpStart.DeviceID,
	})
	if err != nil || !cpPoll.OK || cpPoll.Status != "ready" || cpPoll.ExternalAccountID != "octocat" {
		t.Fatalf("PollSubscriptionDevice copilot: %+v %v", cpPoll, err)
	}
	cpUsage, err := c.FetchSubscriptionUsage(ctx, SubscriptionFetchUsageRequest{
		UpstreamProvider: domain.UpstreamCopilot, CredentialJSON: cpPoll.CredentialJSON,
	})
	if err != nil || !cpUsage.OK || cpUsage.Snapshot == nil || len(cpUsage.Snapshot.Windows) == 0 {
		t.Fatalf("FetchSubscriptionUsage copilot: %+v %v", cpUsage, err)
	}
	if err := c.EvictSubscriptionSession(ctx, SubscriptionEvictSessionRequest{TenantID: "tnt_x", AccountID: "mga_1", TokenVersion: 1}); err != nil {
		t.Fatalf("EvictSubscriptionSession: %v", err)
	}
}

type subHotpathRoutes struct {
	mu          sync.Mutex
	base        *url.URL
	credJSON    string
	acctMeta    AccountRouteMeta
	upstreamPrv string
}

func (r *subHotpathRoutes) ResolveModelRoute(_ context.Context, _ Upstream, _ string) (ModelRoute, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return ModelRoute{
		RouteGroupID: "mrg_sub",
		RevisionID:   "mrr_sub",
		Strategy:     route.StrategyOrder,
		Members: []route.Member{{
			ProviderID:   "mgw_sub",
			PluginKey:    native.PluginKey,
			Protocol:     wire.Responses,
			BackendModel: "gpt-5.4",
			Weight:       1,
			Accounts:     []string{"mga_sub"},
		}},
		ProviderURLs: map[string]map[wire.Protocol]ResolvedUpstreamURL{
			"mgw_sub": {
				wire.Responses: {
					URL:              r.base,
					UpstreamProvider: r.upstreamPrv,
				},
			},
		},
		AccountMeta: map[string]AccountRouteMeta{
			"mga_sub": r.acctMeta,
		},
	}, nil
}

func (r *subHotpathRoutes) ModelCredential(_ context.Context, _, _, _ string) (modelgateway.Credential, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return modelgateway.Credential{Value: r.credJSON}, nil
}

type fakeSubOps struct {
	mu             sync.Mutex
	refreshCalls   int
	refreshReasons []string
	refreshedCred  string
	refreshGone    bool
	refreshErr     error
	revokedCalls   []string
	mergedWindows  []domain.SubscriptionQuotaWindow
	mergedDone     chan struct{}
}

func (f *fakeSubOps) RefreshChatGPTAccountToken(
	ctx context.Context,
	_, _, _, _, reason string,
	refreshFn func(ctx context.Context, prev chatgpt.Credentials, reason string) (chatgpt.Credentials, bool, error),
) (modelgateway.Credential, AccountRouteMeta, bool, error) {
	f.mu.Lock()
	f.refreshCalls++
	f.refreshReasons = append(f.refreshReasons, reason)
	gone, rerr, cred := f.refreshGone, f.refreshErr, f.refreshedCred
	f.mu.Unlock()
	if rerr != nil {
		return modelgateway.Credential{}, AccountRouteMeta{}, gone, rerr
	}
	if cred == "" && refreshFn != nil {
		next, g, err := refreshFn(ctx, chatgpt.Credentials{AccessToken: "old", RefreshToken: "rt_1", AccountID: "acct_1"}, reason)
		if err != nil {
			return modelgateway.Credential{}, AccountRouteMeta{}, g, err
		}
		raw, _ := next.MarshalSecretJSON()
		cred = string(raw)
	}
	return modelgateway.Credential{Value: cred}, AccountRouteMeta{
		AuthKind:           domain.AccountAuthOAuthSubscription,
		ExternalAccountRef: "acct_1",
		TokenVersion:       2,
		PlanType:           "plus",
	}, false, nil
}

func (f *fakeSubOps) MarkSubscriptionAccountRevoked(_ context.Context, _, _, accountID, errorCode string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokedCalls = append(f.revokedCalls, accountID+":"+errorCode)
	return nil
}

func (f *fakeSubOps) MergeSubscriptionObservedQuota(_ context.Context, _, _, _ string, windows []domain.SubscriptionQuotaWindow, _ *bool, _ time.Time) error {
	f.mu.Lock()
	f.mergedWindows = append(f.mergedWindows, windows...)
	ch := f.mergedDone
	f.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
	return nil
}

type fakeAlertCapture struct {
	mu     sync.Mutex
	alerts []notify.AlertPayload
}

func (a *fakeAlertCapture) EmitAlert(_ context.Context, _ string, payload notify.AlertPayload) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.alerts = append(a.alerts, payload)
}

type fakeUsageCapture struct {
	mu     sync.Mutex
	events []ModelRequestEvent
}

func (u *fakeUsageCapture) RecordModelRequest(_ context.Context, ev ModelRequestEvent) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.events = append(u.events, ev)
	return nil
}

func TestModelGatewayChatGPT401RefreshRetryAndLiveQuotaRest(t *testing.T) {
	resetAt := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	var seenAuth []string
	var mu sync.Mutex
	codexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		n := len(seenAuth)
		mu.Unlock()
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":"token_expired","message":"expired"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("x-codex-primary-used-percent", "100")
		w.Header().Set("x-codex-primary-window-minutes", "300")
		b, _ := json.Marshal(resetAt.Unix())
		w.Header().Set("x-codex-primary-reset-at", string(b))
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-5.4\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":10,\"output_tokens\":5}}}\n\n")
	}))
	t.Cleanup(codexSrv.Close)

	up := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(up.Close)
	e := newCredEnv(t, up, false)

	oldCred, _ := (&chatgpt.Credentials{AccessToken: "at_expired_1", RefreshToken: "rt_1", AccountID: "acct_1"}).MarshalSecretJSON()
	newCred, _ := (&chatgpt.Credentials{AccessToken: "at_refreshed_2", RefreshToken: "rt_2", AccountID: "acct_1"}).MarshalSecretJSON()
	futureExp := time.Now().UTC().Add(time.Hour)
	baseURL, _ := url.Parse(codexSrv.URL)
	routes := &subHotpathRoutes{
		base:        baseURL,
		credJSON:    string(oldCred),
		upstreamPrv: domain.UpstreamChatGPT,
		acctMeta: AccountRouteMeta{
			AuthKind:           domain.AccountAuthOAuthSubscription,
			ExternalAccountRef: "acct_1",
			TokenVersion:       1,
			PlanType:           "plus",
			TokenExpiresAt:     &futureExp,
		},
	}
	subOps := &fakeSubOps{
		refreshedCred: string(newCred),
		mergedDone:    make(chan struct{}),
	}
	alerts := &fakeAlertCapture{}
	usageCap := &fakeUsageCapture{}
	e.proxy.Usage = usageCap
	e.proxy.ModelGateway = &ModelGateway{
		Routes:          routes,
		Registry:        route.NewRegistry(route.Options{}),
		SubscriptionOps: subOps,
		Alerts:          alerts,
		ChatGPTEndpoints: chatgpt.Endpoints{
			BackendBase: codexSrv.URL,
		},
		Plugins: map[string]modelgateway.Plugin{
			native.PluginKey: native.New(native.Options{
				Client:           codexSrv.Client(),
				Logger:           e.proxy.Logger,
				ChatGPTEndpoints: chatgpt.Endpoints{BackendBase: codexSrv.URL},
			}),
		},
	}

	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/m/responses/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":true,"input":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer og-ph-test")
	resp, err := e.clientWith(e.cert).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, string(body))
	}

	mu.Lock()
	gotAuth := append([]string(nil), seenAuth...)
	mu.Unlock()
	if len(gotAuth) != 2 || gotAuth[0] != "Bearer at_expired_1" || gotAuth[1] != "Bearer at_refreshed_2" {
		t.Fatalf("upstream auth attempts = %v, want expired then refreshed", gotAuth)
	}
	if subOps.refreshCalls != 1 || subOps.refreshReasons[0] != chatgpt.RefreshReasonRecovery {
		t.Fatalf("refresh calls = %d reasons=%v", subOps.refreshCalls, subOps.refreshReasons)
	}

	select {
	case <-subOps.mergedDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async MergeSubscriptionObservedQuota")
	}
	if len(subOps.mergedWindows) == 0 || subOps.mergedWindows[0].UsedPercent != 100 {
		t.Fatalf("merged windows = %+v", subOps.mergedWindows)
	}
	state := e.proxy.routeState("tnt_x")
	if rest, resting := state.RestOf(route.Candidate{
		ProviderID: "mgw_sub", AccountID: "mga_sub", BackendModel: "gpt-5.4", Protocol: wire.Responses,
	}); !resting || rest.Until.Before(resetAt.Add(-time.Minute)) {
		t.Fatalf("expected immediate rest until %v, got resting=%v rest=%+v", resetAt, resting, rest)
	}

	usageCap.mu.Lock()
	defer usageCap.mu.Unlock()
	if len(usageCap.events) != 1 || !usageCap.events[0].IsSubscription {
		t.Fatalf("expected 1 ModelRequestEvent with IsSubscription=true, got %+v", usageCap.events)
	}
}

func TestModelGatewayChatGPTTokenRevokedMarksAccountAndEmitsAlert(t *testing.T) {
	codexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"refresh_token_revoked","message":"revoked"}}`)
	}))
	t.Cleanup(codexSrv.Close)

	up := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(up.Close)
	e := newCredEnv(t, up, false)

	oldCred, _ := (&chatgpt.Credentials{AccessToken: "at_revoked", RefreshToken: "rt_revoked", AccountID: "acct_1"}).MarshalSecretJSON()
	futureExp := time.Now().UTC().Add(time.Hour)
	baseURL, _ := url.Parse(codexSrv.URL)
	routes := &subHotpathRoutes{
		base:        baseURL,
		credJSON:    string(oldCred),
		upstreamPrv: domain.UpstreamChatGPT,
		acctMeta: AccountRouteMeta{
			AuthKind:           domain.AccountAuthOAuthSubscription,
			ExternalAccountRef: "acct_1",
			TokenVersion:       1,
			PlanType:           "plus",
			TokenExpiresAt:     &futureExp,
		},
	}
	subOps := &fakeSubOps{}
	alerts := &fakeAlertCapture{}
	e.proxy.ModelGateway = &ModelGateway{
		Routes:          routes,
		Registry:        route.NewRegistry(route.Options{}),
		SubscriptionOps: subOps,
		Alerts:          alerts,
		ChatGPTEndpoints: chatgpt.Endpoints{
			BackendBase: codexSrv.URL,
		},
		Plugins: map[string]modelgateway.Plugin{
			native.PluginKey: native.New(native.Options{
				Client:           codexSrv.Client(),
				Logger:           e.proxy.Logger,
				ChatGPTEndpoints: chatgpt.Endpoints{BackendBase: codexSrv.URL},
			}),
		},
	}

	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/m/responses/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":true,"input":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer og-ph-test")
	resp, err := e.clientWith(e.cert).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	subOps.mu.Lock()
	revoked := append([]string(nil), subOps.revokedCalls...)
	refreshCount := subOps.refreshCalls
	subOps.mu.Unlock()
	if refreshCount != 0 {
		t.Fatalf("token_revoked must not attempt refresh, got %d", refreshCount)
	}
	wantMark := "mga_sub:" + string(errs.CodeUpstreamAccountRevoked)
	if len(revoked) != 1 || revoked[0] != wantMark {
		t.Fatalf("revoked calls = %v, want [%s]", revoked, wantMark)
	}
	alerts.mu.Lock()
	foundRevokedAlert := false
	for _, a := range alerts.alerts {
		if a.Metadata["reason"] == "upstream_account_revoked" && a.Severity == "critical" {
			foundRevokedAlert = true
		}
	}
	alerts.mu.Unlock()
	if !foundRevokedAlert {
		t.Fatalf("expected critical upstream_account_revoked alert, got %+v", alerts.alerts)
	}
}

func TestChatGPTProactiveRefreshGoneLeavesNoOrphanedAttempt(t *testing.T) {
	codexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when proactive refresh returns gone")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer codexSrv.Close()

	e := newCredEnv(t, codexSrv, true)
	oldCred, err := (chatgpt.Credentials{AccessToken: "at_old", RefreshToken: "rt_old", AccountID: "acct_1"}).MarshalSecretJSON()
	if err != nil {
		t.Fatal(err)
	}
	soonExp := time.Now().UTC().Add(time.Minute)
	baseURL, _ := url.Parse(codexSrv.URL)
	routes := &subHotpathRoutes{
		base:        baseURL,
		credJSON:    string(oldCred),
		upstreamPrv: domain.UpstreamChatGPT,
		acctMeta: AccountRouteMeta{
			AuthKind:           domain.AccountAuthOAuthSubscription,
			ExternalAccountRef: "acct_1",
			TokenVersion:       1,
			PlanType:           "plus",
			TokenExpiresAt:     &soonExp,
		},
	}
	subOps := &fakeSubOps{
		refreshGone: true,
		refreshErr:  errors.New("token revoked"),
	}
	attempts := &fakeAttempts{}
	alerts := &fakeAlertCapture{}
	e.proxy.ModelGateway = &ModelGateway{
		Routes:           routes,
		Registry:         route.NewRegistry(route.Options{}),
		SubscriptionOps:  subOps,
		Attempts:         attempts,
		Alerts:           alerts,
		ChatGPTEndpoints: chatgpt.Endpoints{BackendBase: codexSrv.URL},
		Plugins: map[string]modelgateway.Plugin{
			native.PluginKey: native.New(native.Options{
				Client:           codexSrv.Client(),
				Logger:           e.proxy.Logger,
				ChatGPTEndpoints: chatgpt.Endpoints{BackendBase: codexSrv.URL},
			}),
		},
	}

	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/m/responses/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":true,"input":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer og-ph-test")
	resp, err := e.clientWith(e.cert).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	attempts.mu.Lock()
	started, finished := len(attempts.started), len(attempts.finished)
	attempts.mu.Unlock()
	if started != finished {
		t.Fatalf("proactive refresh gone left orphaned in_progress attempts: started=%d finished=%d", started, finished)
	}
}
