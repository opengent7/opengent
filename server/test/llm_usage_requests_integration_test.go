//go:build integration

package test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestLLMUsageRequests(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	memberID, adminID := mustUserID(t, c, w.memberA), mustUserID(t, c, w.adminA)

	plainMail := "plain-req-" + w.slugA + "@example.com"
	plainID := createUser(t, plainMail, "authz-password-1")
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: w.tenantA, UserID: plainID, Role: "member"}); err != nil {
			return err
		}
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{ProjectID: w.p1, TenantID: w.tenantA, UserID: plainID, Role: "project_member"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := c.login(plainMail, "authz-password-1")
	expect(t, r, http.StatusOK, "")
	plain := r.str("access_token")

	substProvider := ids.New(ids.ModelProvider)
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		_, err := q.CreateModelProvider(ctx, sqlc.CreateModelProviderParams{
			ID: substProvider, TenantID: w.tenantA, Type: "anthropic", Name: "claude-direct", BaseUrl: "https://api.example.com",
			// 没有密钥（api_key_enc 为空）：启动时的密钥迁移不处理这一行，只用于推断应用。
			Models: []byte(`[{"slug":"claude-x"}]`), ApiKeyLast4: "0001",
			CredentialMode: "substitute", AllowedProjectIds: []string{},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	const account, backendID, prompt = "mga_SENSITIVEACCOUNT", "msg_SENSITIVEBACKEND", "SECRET_PROMPT_TEXT"
	usd := &gateway.ModelPriceSnapshot{CatalogEntryID: "mce_usd", Price: domain.ModelPrice{
		Currency: "USD", InputPerMTok: "3", OutputPerMTok: "15", CacheReadPerMTok: "0.3", CacheWritePerMTok: "3.75",
	}}
	day := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	h9, h10 := day.Add(9*time.Hour), day.Add(10*time.Hour)
	gw := func(user, project, protocol string, at time.Time) gateway.ModelRequestEvent {
		return gateway.ModelRequestEvent{
			RequestID: ids.New(ids.ModelRequest), TenantID: w.tenantA, ProjectID: project, UserID: user, InstanceID: "ins_" + user,
			TargetScope: "tenant", ProviderID: "mgw_x", Status: "succeeded", ErrorClass: "none", Method: "POST",
			ProtocolPath: "model_gateway", ClientProtocol: protocol, StatusCode: 200, LatencyMS: 3000, OccurredAt: at,
			RouteGroupID: "mrg_x", RevisionID: "mrr_x", AccountID: account, BackendRequestID: backendID,
			RequestedModel: "claude-slug", ServedModel: "claude-sonnet-4-5", UsageStatus: domain.LLMUsageComplete,
		}
	}
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))

	e1 := gw(memberID, w.p1, domain.LLMClientAnthropic, h9)
	e1.InputTokens, e1.OutputTokens, e1.CacheReadTokens, e1.Price = 1000, 500, 2000, usd
	e1.FirstByteMS, e1.HasFirstByte = 500, true
	e2 := gw(memberID, w.p2, "", h9.Add(10*time.Minute))
	e2.ClientProtocol, e2.RequestedModel, e2.ServedModel = domain.LLMClientResponses, "gpt-slug", "gpt-5-codex-2026"
	e2.InputTokens, e2.OutputTokens, e2.LatencyMS = 300, 1200, 2400
	attempt := gateway.ModelAttempt{
		AttemptID: ids.New(ids.LLMAttempt), RequestID: e2.RequestID, AttemptNo: 1, TenantID: w.tenantA, ProjectID: w.p2,
		UserID: memberID, InstanceID: e2.InstanceID, TargetScope: "tenant", RouteGroupID: "mrg_x", RevisionID: "mrr_x",
		ProviderID: "mgw_x", AccountID: account, RequestedModel: "gpt-slug", StartedAt: e2.OccurredAt.Add(-2400 * time.Millisecond),
	}
	if err := svc.StartAttempt(ctx, attempt); err != nil {
		t.Fatal(err)
	}
	e2.FinalAttempt = &gateway.ModelAttemptResult{
		TenantID: w.tenantA, RequestID: e2.RequestID, AttemptID: attempt.AttemptID, Status: "succeeded", ErrorClass: "none",
		StatusCode: 200, Wrote: true, FirstByteMS: 400, LatencyMS: 2400, FinishedAt: e2.OccurredAt,
	}
	e3 := gw(plainID, w.p1, domain.LLMClientChat, h10)
	e3.Status, e3.ErrorClass, e3.StatusCode, e3.UsageStatus, e3.RequestedModel, e3.ServedModel = "failed", "upstream_http", 502, domain.LLMUsageUnknown, "qwen-slug", ""
	e4 := gateway.ModelRequestEvent{
		RequestID: ids.New(ids.ModelRequest), TenantID: w.tenantA, ProjectID: w.p3, UserID: adminID, InstanceID: "ins_admin",
		TargetScope: "tenant", ProviderID: substProvider, Status: "succeeded", ErrorClass: "none", Method: "GET",
		ProtocolPath: "models", StatusCode: 200, LatencyMS: 120, OccurredAt: h10.Add(30 * time.Minute), FirstByteMS: 110, HasFirstByte: true,
	}
	e5 := gw(memberID, w.p1, domain.LLMClientAnthropic, day.Add(-4*time.Hour))
	for _, e := range []gateway.ModelRequestEvent{e1, e2, e3, e4, e5} {
		if err := svc.RecordModelRequest(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	get := func(token, path string) response { return c.do(http.MethodGet, path, nil, bearer(token), h) }
	const rng = "from=2026-10-18&to=2026-10-18"
	items := func(r response) []map[string]any {
		var out []map[string]any
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any))
		}
		return out
	}
	idsOf := func(r response) []string {
		var out []string
		for _, it := range items(r) {
			out = append(out, it["request_id"].(string))
		}
		return out
	}
	all := get(w.adminA, "/usage/llm/requests?"+rng)
	expect(t, all, http.StatusOK, "")
	want := []string{e4.RequestID, e3.RequestID, e2.RequestID, e1.RequestID}
	if got := idsOf(all); !slices.Equal(got, want) || all.body["next_page_token"] != nil || all.body["from"] != "2026-10-18" {
		t.Fatalf("all requests %v, want %v: %v", got, want, all.body)
	}
	byID := map[string]map[string]any{}
	for _, it := range items(all) {
		byID[it["request_id"].(string)] = it
	}
	num := func(v any) float64 { return v.(float64) }
	if it := byID[e1.RequestID]; it["app"] != "claude_code" || it["client_protocol"] != "anthropic" || num(it["first_byte_ms"]) != 500 ||
		num(it["tokens_per_second"]) != 200 || it["cost_usd"] != "0.0111" || num(it["input_tokens"]) != 1000 || num(it["output_tokens"]) != 500 ||
		num(it["cache_read_tokens"]) != 2000 || num(it["latency_ms"]) != 3000 || it["project_label"] != "p1" ||
		!strings.Contains(it["member_label"].(string), "@") || it["status"] != "succeeded" || it["occurred_at"] != "2026-10-18T09:00:00Z" {
		t.Fatalf("claude code request: %v", it)
	}
	if it := byID[e2.RequestID]; it["app"] != "codex" || num(it["first_byte_ms"]) != 400 || num(it["tokens_per_second"]) != 600 ||
		it["requested_model"] != "gpt-slug" || it["served_model"] != "gpt-5-codex-2026" || it["cost_usd"] != nil {
		t.Fatalf("codex request (attempt first byte fallback, unpriced): %v", it)
	}
	if it := byID[e3.RequestID]; it["app"] != "qwen_code" || it["status"] != "failed" || it["error_class"] != "upstream_http" ||
		num(it["status_code"]) != 502 || it["input_tokens"] != nil || it["tokens_per_second"] != nil || it["first_byte_ms"] != nil ||
		it["usage_status"] != "unknown" || it["cost_usd"] != nil {
		t.Fatalf("failed qwen code request: %v", it)
	}
	if it := byID[e4.RequestID]; it["app"] != "claude_code" || it["client_protocol"] != nil || it["protocol_path"] != "models" ||
		it["requested_model"] != nil || num(it["first_byte_ms"]) != 110 || it["tokens_per_second"] != nil {
		t.Fatalf("substitution request: %v", it)
	}
	allowed := []string{
		"request_id", "occurred_at", "project_id", "project_label", "user_id", "member_label", "app", "client_protocol",
		"protocol_path", "requested_model", "served_model", "input_tokens", "output_tokens", "cache_read_tokens",
		"cache_write_tokens", "cache_write_1h_tokens", "reasoning_tokens", "usage_status", "cost_usd", "cost_status",
		"tokens_per_second", "first_byte_ms", "latency_ms", "status", "error_class", "status_code", "attempt_count",
		"failover_usage", "stop_reason", "stream", "provider_id", "provider_label", "route_group_id", "route_group_label",
		"virtual_key_id", "session_hash", "system_bytes", "messages_bytes", "tools_bytes", "bytes_in", "bytes_out",
	}
	for _, it := range items(all) {
		for k := range it {
			if !slices.Contains(allowed, k) {
				t.Fatalf("unexpected field %q in %v", k, it)
			}
		}
	}
	raw, _ := json.Marshal(all.body)
	for _, leaked := range []string{account, backendID, prompt, "mce_", "sk-ant-"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("request detail leaks %q: %s", leaked, raw)
		}
	}

	if sh := get(w.adminA, "/usage/llm/requests?tz=Asia/Shanghai&"+rng); len(items(sh)) != 5 || !slices.Contains(idsOf(sh), e5.RequestID) {
		t.Fatalf("shanghai day: %v", idsOf(sh))
	}

	var paged []string
	token := ""
	for page := 0; ; page++ {
		if page > 5 {
			t.Fatal("pagination did not terminate")
		}
		q := "/usage/llm/requests?page_size=1&" + rng
		if token != "" {
			q += "&page_token=" + token
		}
		r := get(w.adminA, q)
		expect(t, r, http.StatusOK, "")
		paged = append(paged, idsOf(r)...)
		next, _ := r.body["next_page_token"].(string)
		if next == "" {
			break
		}
		token = next
	}
	if !slices.Equal(paged, want) {
		t.Fatalf("paged %v, want %v", paged, want)
	}
	expect(t, get(w.adminA, "/usage/llm/requests?page_token=not-a-token&"+rng), http.StatusBadRequest, "INVALID_ARGUMENT")

	filter := func(q string) []string {
		t.Helper()
		r := get(w.adminA, "/usage/llm/requests?"+rng+"&"+q)
		expect(t, r, http.StatusOK, "")
		return idsOf(r)
	}
	if got := filter("user_id=" + memberID); !slices.Equal(got, []string{e2.RequestID, e1.RequestID}) {
		t.Fatalf("by member: %v", got)
	}
	if got := filter("project_id=" + w.p2); !slices.Equal(got, []string{e2.RequestID}) {
		t.Fatalf("by project: %v", got)
	}
	if got := filter("model=gpt-5-codex-2026"); !slices.Equal(got, []string{e2.RequestID}) {
		t.Fatalf("by served model: %v", got)
	}
	if got := filter("model=claude-slug"); !slices.Equal(got, []string{e1.RequestID}) {
		t.Fatalf("by requested model: %v", got)
	}
	if got := filter("status=failed"); !slices.Equal(got, []string{e3.RequestID}) {
		t.Fatalf("by status: %v", got)
	}
	expect(t, get(w.adminA, "/usage/llm/requests?status=unknown"), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, get(w.adminA, "/usage/llm/requests?from=2026-10-19&to=2026-10-18"), http.StatusBadRequest, "INVALID_ARGUMENT")

	for _, token := range []string{w.auditorA, w.super} {
		if r := get(token, "/usage/llm/requests?"+rng); r.status != http.StatusOK || len(items(r)) != 4 {
			t.Fatalf("auditor / super admin: %d %v", r.status, r.body)
		}
	}
	if r := get(w.memberA, "/usage/llm/requests?"+rng); r.status != http.StatusOK || !slices.Equal(idsOf(r), []string{e2.RequestID}) {
		t.Fatalf("project admin: %d %v", r.status, r.body)
	}
	expect(t, get(w.memberA, "/usage/llm/requests?project_id="+w.p1), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, get(w.memberA, "/usage/llm/requests?project_id="+w.p3), http.StatusNotFound, "NOT_FOUND")

	expect(t, get(plain, "/usage/llm/requests?"+rng), http.StatusForbidden, "PERMISSION_DENIED")
	if r := get(plain, "/me/llm-usage/requests?"+rng); r.status != http.StatusOK || !slices.Equal(idsOf(r), []string{e3.RequestID}) {
		t.Fatalf("my requests: %d %v", r.status, r.body)
	}
	if r := get(w.memberA, "/me/llm-usage/requests?"+rng); r.status != http.StatusOK || !slices.Equal(idsOf(r), []string{e2.RequestID, e1.RequestID}) {
		t.Fatalf("project admin's own requests: %d %v", r.status, r.body)
	}
	if r := get(plain, "/me/llm-usage/requests?user_id="+memberID+"&"+rng); r.status != http.StatusOK || !slices.Equal(idsOf(r), []string{e3.RequestID}) {
		t.Fatalf("my requests ignore user_id: %d %v", r.status, r.body)
	}
	expect(t, get(plain, "/me/llm-usage/requests?project_id="+w.p3), http.StatusNotFound, "NOT_FOUND")

	for _, path := range []string{"/usage/llm/requests", "/me/llm-usage/requests"} {
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	}
}
