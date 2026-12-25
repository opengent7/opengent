package opengent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/sdk/go/gen"
)

func newTestClient(t *testing.T, h http.HandlerFunc, mutate ...func(*Options)) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	o := Options{BaseURL: srv.URL, APIKey: "ogsa_test", Tenant: "acme", Retry: RetryOptions{BaseDelay: time.Millisecond}}
	for _, m := range mutate {
		m(&o)
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func TestHeadersAndResources(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/projects" || r.Header.Get("Authorization") != "Bearer ogsa_test" ||
			r.Header.Get(tenantHeader) != "acme" || !strings.HasPrefix(r.Header.Get("User-Agent"), "opengent-sdk-go/") {
			t.Errorf("unexpected request %s %v", r.URL.Path, r.Header)
		}
		writeJSON(w, 200, map[string]any{"items": []any{map[string]any{"id": "prj_1", "name": "p", "slug": "p"}}})
	})
	page, err := c.Projects.List(context.Background(), &gen.ListProjectsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Id != "prj_1" {
		t.Fatalf("page: %+v", page)
	}
}

func TestEnvDefaults(t *testing.T) {
	t.Setenv("OPENGENT_BASE_URL", "https://example.test/")
	t.Setenv("OPENGENT_API_KEY", "ogt_env")
	t.Setenv("OPENGENT_TENANT", "env-tenant")
	c, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if access, _, tenant := c.state(); access != "ogt_env" || tenant != "env-tenant" || c.baseURL != "https://example.test" {
		t.Fatalf("env defaults: %q %q %q", access, tenant, c.baseURL)
	}
	t.Setenv("OPENGENT_BASE_URL", "")
	if _, err := New(Options{}); err == nil {
		t.Fatal("missing base URL must fail")
	}
}

func TestAPIError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 422, map[string]any{"error": map[string]any{
			"code": "QUOTA_EXCEEDED", "message": "limit", "details": map[string]any{"limit": 2}, "request_id": "req-1",
		}})
	})
	_, err := c.Instances.Create(context.Background(), gen.CreateInstanceRequest{Name: "dev", ProjectId: "prj_1"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 422 || apiErr.Code != CodeQuotaExceeded ||
		apiErr.RequestID != "req-1" || apiErr.Details["limit"] != float64(2) {
		t.Fatalf("error: %#v", err)
	}
}

func TestRetryIdempotentAndAutoKey(t *testing.T) {
	var calls atomic.Int32
	keys := make(chan string, 4)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get("Idempotency-Key")
		if calls.Add(1) < 3 {
			w.Header().Set("Retry-After", "0")
			writeJSON(w, 503, map[string]any{"error": map[string]any{"code": "UNAVAILABLE", "message": "x"}})
			return
		}
		writeJSON(w, 202, map[string]any{"instance": map[string]any{"id": "ins_1"}, "operation": map[string]any{"id": "op_1"}})
	})
	out, err := c.Instances.Create(context.Background(), gen.CreateInstanceRequest{Name: "dev", ProjectId: "prj_1"})
	if err != nil || out.Operation.Id != "op_1" {
		t.Fatalf("create: %+v %v", out, err)
	}
	k1, k2, k3 := <-keys, <-keys, <-keys
	if k1 == "" || k1 != k2 || k2 != k3 {
		t.Fatalf("retries must reuse the same Idempotency-Key: %q %q %q", k1, k2, k3)
	}
}

func TestNoRetryWithoutIdempotency(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeJSON(w, 503, map[string]any{"error": map[string]any{"code": "UNAVAILABLE", "message": "x"}})
	}, func(o *Options) { o.DisableAutoIdempotency = true })
	_, err := c.Instances.Create(context.Background(), gen.CreateInstanceRequest{Name: "dev", ProjectId: "prj_1"})
	if err == nil || calls.Load() != 1 {
		t.Fatalf("POST without Idempotency-Key must not be retried: calls=%d err=%v", calls.Load(), err)
	}
}

func TestNoAutoIdempotencyWithoutAuth(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Idempotency-Key") != "" {
			t.Error("unauthenticated writes must not carry an automatic Idempotency-Key")
		}
		writeJSON(w, 503, map[string]any{"error": map[string]any{"code": "INTERNAL", "message": "x"}})
	}, func(o *Options) { o.APIKey = "" })
	t.Setenv("OPENGENT_API_KEY", "")
	if _, err := c.Login(context.Background(), "a@b.c", "p"); err == nil || calls.Load() != 1 {
		t.Fatalf("login must not be retried: calls=%d err=%v", calls.Load(), err)
	}
}

func TestRefreshOn401(t *testing.T) {
	var refreshed atomic.Int32
	var saved atomic.Value
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/auth/refresh":
			refreshed.Add(1)
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["refresh_token"] != "rt-1" {
				writeJSON(w, 401, map[string]any{"error": map[string]any{"code": "UNAUTHENTICATED", "message": "x"}})
				return
			}
			writeJSON(w, 200, map[string]any{"access_token": "at-2", "refresh_token": "rt-2"})
		case r.Header.Get("Authorization") == "Bearer at-2":
			writeJSON(w, 200, map[string]any{"user": map[string]any{"id": "usr_1"}, "tenants": []any{}})
		default:
			writeJSON(w, 401, map[string]any{"error": map[string]any{"code": "UNAUTHENTICATED", "message": "x"}})
		}
	}, func(o *Options) {
		o.APIKey, o.AccessToken, o.RefreshToken = "", "at-1", "rt-1"
		o.OnTokens = func(t Tokens) { saved.Store(t) }
	})
	me, err := c.Me.Get(context.Background())
	if err != nil || me.User.Id != "usr_1" || refreshed.Load() != 1 {
		t.Fatalf("me: %+v err=%v refreshed=%d", me, err, refreshed.Load())
	}
	if _, rt, _ := c.state(); rt != "rt-2" {
		t.Fatalf("refresh token not rotated: %q", rt)
	}
	deadline := time.Now().Add(time.Second)
	for saved.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if v, _ := saved.Load().(Tokens); v.AccessToken != "at-2" {
		t.Fatalf("OnTokens: %+v", v)
	}
}

func TestPaginate(t *testing.T) {
	pages := map[string][]string{"": {"a", "b"}, "t2": {"c"}}
	next := map[string]string{"": "t2"}
	got, err := Collect(context.Background(), func(_ context.Context, token *string) ([]string, *string, error) {
		k := ""
		if token != nil {
			k = *token
		}
		var n *string
		if v, ok := next[k]; ok {
			n = &v
		}
		return pages[k], n, nil
	})
	if err != nil || strings.Join(got, ",") != "a,b,c" {
		t.Fatalf("collect: %v %v", got, err)
	}
	boom := errors.New("boom")
	sawErr := false
	for _, err := range Paginate(context.Background(), func(context.Context, *string) ([]string, *string, error) { return nil, nil, boom }) {
		if !errors.Is(err, boom) {
			t.Fatalf("paginate error: %v", err)
		}
		sawErr = true
	}
	if !sawErr {
		t.Fatal("expected Paginate to yield boom error")
	}
}

func TestWaitForOperation(t *testing.T) {
	var n atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		status := "running"
		if n.Add(1) >= 2 {
			status = "failed"
		}
		writeJSON(w, 200, map[string]any{
			"id": "op_1", "instance_id": "ins_1", "type": "start", "status": status,
			"error_code": "NO_CAPACITY", "error_message": "no node", "created_at": time.Now().UTC(),
		})
	})
	_, err := c.WaitForOperation(context.Background(), "op_1", WaitOptions{Interval: time.Millisecond})
	var opErr *OperationError
	if !errors.As(err, &opErr) || opErr.Code != "NO_CAPACITY" {
		t.Fatalf("wait: %v", err)
	}
}

func TestConvenienceMethodsRejectMissingJSONResponse(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(context.Context, *Client) error
	}{
		{
			name: "login",
			call: func(ctx context.Context, c *Client) error {
				_, err := c.Login(ctx, "a@b.c", "password")
				return err
			},
		},
		{
			name: "operation",
			call: func(ctx context.Context, c *Client) error {
				_, err := c.WaitForOperation(ctx, "op_1", WaitOptions{})
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, "<html>proxy response</html>")
			})
			if err := tc.call(context.Background(), c); err == nil {
				t.Fatal("missing JSON response must return an error")
			}
		})
	}
}

func TestStreamEventsReconnects(t *testing.T) {
	var conns atomic.Int32
	lastIDs := make(chan string, 4)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		lastIDs <- r.Header.Get("Last-Event-ID")
		w.Header().Set("Content-Type", "text/event-stream")
		if conns.Add(1) == 1 {
			_, _ = fmt.Fprint(w, ": ping\n\nid: 1\nevent: instance.updated\ndata: {\"id\":\"ins_1\"}\n\n")
			return
		}
		_, _ = fmt.Fprint(w, "id: 2\nevent: operation.updated\ndata: {\"id\":\"op_1\"}\n\n")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got []string
	for e, err := range c.StreamEvents(ctx, StreamOptions{MaxRetryDelay: 10 * time.Millisecond}) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, e.Type+":"+e.ID+":"+e.Data["id"].(string))
		if len(got) == 2 {
			break
		}
	}
	if strings.Join(got, ",") != "instance.updated:1:ins_1,operation.updated:2:op_1" {
		t.Fatalf("events: %v", got)
	}
	if first, second := <-lastIDs, <-lastIDs; first != "" || second != "1" {
		t.Fatalf("Last-Event-ID: %q %q", first, second)
	}
}

func TestStreamEventsStopsOnAuthError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 403, map[string]any{"error": map[string]any{"code": "PERMISSION_DENIED", "message": "x"}})
	})
	sawErr := false
	for _, err := range c.StreamEvents(context.Background(), StreamOptions{}) {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != CodePermissionDenied {
			t.Fatalf("stream error: %v", err)
		}
		sawErr = true
	}
	if !sawErr {
		t.Fatal("expected StreamEvents to yield permission denied APIError")
	}
}

func TestOperationPath(t *testing.T) {
	if m, p, ok := OperationPath("startInstance"); !ok || m != "POST" || p != "/instances/{instance}:start" {
		t.Fatalf("startInstance: %s %s %v", m, p, ok)
	}
}

func TestInstanceNMinusOneCompatibility(t *testing.T) {
	legacy := map[string]any{
		"id": "ins_1", "name": "dev", "project_id": "prj_1", "owner_id": "usr_1",
		"state": "running", "desired_state": "running", "instance_class": "standard-2c4g",
		"runtime_version_id": "rtv_1", "pinned": false, "status_reason": "", "status_message": "",
		"resources":  map[string]any{"cpu_millis": 2000, "memory_bytes": 1, "disk_bytes": 1},
		"created_at": "2026-10-19T00:00:00Z", "updated_at": "2026-10-19T00:00:00Z",
	}
	applied := map[string]any{
		"id": "ins_1", "name": "dev", "project_id": "prj_1", "owner_id": "usr_1",
		"state": "running", "desired_state": "running", "instance_class": "standard-2c4g",
		"runtime_version_id": "rtv_1", "pinned": false, "status_reason": "", "status_message": "",
		"environment_id":         "ea59a095-3a71-56f1-bba3-3f5fb120672c",
		"environment_id_status":  "applied",
		"environment_id_pending": false,
		"resources":              map[string]any{"cpu_millis": 2000, "memory_bytes": 1, "disk_bytes": 1},
		"created_at":             "2026-10-19T00:00:00Z", "updated_at": "2026-10-19T00:00:00Z",
	}
	var useApplied atomic.Bool
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		inst := legacy
		if useApplied.Load() {
			inst = applied
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/instances":
			writeJSON(w, 200, map[string]any{"items": []any{inst}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/instances/ins_1":
			writeJSON(w, 200, inst)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/instances/ins_1:wake":
			writeJSON(w, 202, map[string]any{"instance": inst, "operation": map[string]any{"id": "op_1"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/instances/ins_1:upgrade":
			writeJSON(w, 202, map[string]any{"instance": inst, "operation": map[string]any{"id": "op_2"}})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	ctx := context.Background()
	got, err := c.Instances.Get(ctx, "ins_1")
	if err != nil || EnvironmentIDApplied(*got) || got.EnvironmentId != nil || got.EnvironmentIdPending != nil {
		t.Fatalf("legacy get: %+v err=%v", got, err)
	}
	page, err := c.Instances.List(ctx, &gen.ListInstancesParams{})
	if err != nil || len(page.Items) != 1 || EnvironmentIDApplied(page.Items[0]) {
		t.Fatalf("legacy list: %+v err=%v", page, err)
	}
	woke, err := c.Instances.Wake(ctx, "ins_1")
	if err != nil || EnvironmentIDApplied(woke.Instance) {
		t.Fatalf("legacy wake: %+v err=%v", woke, err)
	}
	rtv := "rtv_2"
	upg, err := c.Instances.Upgrade(ctx, "ins_1", gen.UpgradeInstanceJSONRequestBody{RuntimeVersionId: &rtv})
	if err != nil || EnvironmentIDApplied(upg.Instance) {
		t.Fatalf("legacy upgrade: %+v err=%v", upg, err)
	}

	useApplied.Store(true)
	gotApplied, err := c.Instances.Get(ctx, "ins_1")
	if err != nil || !EnvironmentIDApplied(*gotApplied) {
		t.Fatalf("applied get: %+v err=%v", gotApplied, err)
	}
}

func TestMcpRemoteGoSDKSourceCompatibility(t *testing.T) {
	remoteOf := func(m gen.McpServer) *gen.McpRemote { return m.Remote }
	remoteHTTP := &gen.McpRemote{
		Url:       "https://mcp.example.com/mcp",
		Transport: gen.StreamableHttp,
	}
	remoteSSE := &gen.McpRemote{
		Url:       "https://mcp.example.com/sse",
		Transport: gen.Sse,
	}
	createReq := gen.CreateMcpServerRequest{
		Scope:  gen.CreateMcpServerRequestScopeTenant,
		Name:   "jira",
		Kind:   gen.CreateMcpServerRequestKindRemote,
		Remote: remoteHTTP,
	}
	updateReq := gen.UpdateMcpServerRequest{Remote: remoteSSE}
	dmDirect := gen.UpdateMcpServerConfigRequestDeliveryModeDirect
	updateCfgReq := gen.UpdateMcpServerConfigRequest{
		ExpectedConfigVersion: 1,
		Remote:                remoteHTTP,
		DeliveryMode:          &dmDirect,
	}
	dmGW := gen.McpServerDeliveryModeGateway
	resp := gen.McpServer{
		Remote:       remoteHTTP,
		DeliveryMode: &dmGW,
	}
	if remoteOf(resp).Url != createReq.Remote.Url || updateReq.Remote.Transport != gen.Sse || updateCfgReq.ExpectedConfigVersion != 1 || *resp.DeliveryMode != gen.McpServerDeliveryModeGateway {
		t.Fatalf("unexpected mcp request/response values")
	}
}
