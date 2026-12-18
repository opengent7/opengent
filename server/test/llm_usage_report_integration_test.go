//go:build integration

package test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestLLMUsageCostReport(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	memberID, adminID := mustUserID(t, c, w.memberA), mustUserID(t, c, w.adminA)

	plainMail := "plain-" + w.slugA + "@example.com"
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

	newProvider := func(name string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key": "opengent", "name": name, "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		id := r.str("id")
		expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+id+"/models", map[string]any{
			"backend_model": name + "-model", "model_slug": name + "-slug", "protocols": []string{"anthropic"},
		}, bearer(w.adminA), h), http.StatusCreated, "")
		return id
	}
	newGroup := func(name, slug, provider string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/model-route-groups", map[string]any{
			"name": name, "model_slug": slug,
			"members": []any{map[string]any{"provider_id": provider, "backend_model": strings.TrimSuffix(slug, "-slug") + "-model", "protocol": "anthropic"}},
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	provA, provB := newProvider("prov-a"), newProvider("prov-b")
	groupA, groupB := newGroup("Claude", "prov-a-slug", provA), newGroup("GPT", "prov-b-slug", provB)

	usd := &gateway.ModelPriceSnapshot{CatalogEntryID: "mce_usd", Price: domain.ModelPrice{
		Currency: "USD", InputPerMTok: "3", OutputPerMTok: "15", CacheReadPerMTok: "0.3", CacheWritePerMTok: "3.75",
	}}
	alt := &gateway.ModelPriceSnapshot{CatalogEntryID: "mce_alt", Price: domain.ModelPrice{Currency: "USD", InputPerMTok: "1", OutputPerMTok: "2"}}
	const account = "mga_SENSITIVEACCOUNT"
	ev := func(user, project, provider, group string, at time.Time, usage string, tok [4]int64, price *gateway.ModelPriceSnapshot) gateway.ModelRequestEvent {
		e := gateway.ModelRequestEvent{
			RequestID: ids.New(ids.ModelRequest), TenantID: w.tenantA, ProjectID: project, UserID: user, InstanceID: "ins_" + user,
			TargetScope: "tenant", ProviderID: provider, Status: "succeeded", ErrorClass: "none", Method: "POST",
			ProtocolPath: "model_gateway", StatusCode: 200, LatencyMS: 100, OccurredAt: at, RouteGroupID: group, RevisionID: "mrr_x",
			AccountID: account, RequestedModel: "slug-" + provider[len(provider)-4:], UsageStatus: usage, Price: price,
			ServedModel: "served-" + provider[len(provider)-4:],
		}
		if group == "" {
			e.ProtocolPath, e.RevisionID, e.AccountID, e.RequestedModel, e.ServedModel = "messages", "", "", "", ""
		}
		if usage != domain.LLMUsageUnknown {
			e.InputTokens, e.OutputTokens, e.CacheReadTokens, e.CacheWriteTokens = tok[0], tok[1], tok[2], tok[3]
		}
		return e
	}
	day := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	h9, h10, prev := day.Add(9*time.Hour), day.Add(10*time.Hour), day.Add(-4*time.Hour)
	failed := ev(adminID, w.p3, provB, groupB, h10.Add(30*time.Minute), domain.LLMUsageUnknown, [4]int64{}, alt)
	failed.Status, failed.ErrorClass, failed.StatusCode = "failed", "upstream_http", 502
	dup := ev(memberID, w.p1, provA, groupA, h9.Add(5*time.Minute), domain.LLMUsageComplete, [4]int64{1000, 500, 0, 0}, usd)
	events := []gateway.ModelRequestEvent{
		dup,
		ev(memberID, w.p2, provA, groupA, h9.Add(10*time.Minute), domain.LLMUsageComplete, [4]int64{2000, 0, 10_000, 0}, usd),
		ev(plainID, w.p1, provA, groupA, h9.Add(20*time.Minute), domain.LLMUsageComplete, [4]int64{0, 1000, 0, 0}, usd),
		ev(plainID, w.p1, provB, groupB, h10, domain.LLMUsageComplete, [4]int64{1_000_000, 1_000_000, 0, 0}, alt),
		failed,
		ev(adminID, w.p3, provA, groupA, h10.Add(40*time.Minute), domain.LLMUsageComplete, [4]int64{100, 0, 0, 0}, nil),
		ev(memberID, w.p2, "mdp_subst", "", h10.Add(50*time.Minute), domain.LLMUsageUnknown, [4]int64{}, nil),
		ev(memberID, w.p1, provA, groupA, prev, domain.LLMUsageComplete, [4]int64{1000, 0, 0, 0}, usd),
	}
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))
	for _, e := range events {
		if err := svc.RecordModelRequest(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	rollup := func() {
		t.Helper()
		for _, hour := range []time.Time{prev, h9, h10} {
			if _, err := svc.RollupPeriod(ctx, w.tenantA, hour); err != nil {
				t.Fatal(err)
			}
		}
	}
	rollup()

	get := func(token, path string) response { return c.do(http.MethodGet, path, nil, bearer(token), h) }
	const rng = "from=2026-10-18&to=2026-10-18"
	overview := get(w.adminA, "/usage/llm?"+rng)
	expect(t, overview, http.StatusOK, "")
	totals := func(r response) map[string]any { return r.body["totals"].(map[string]any) }
	num := func(m map[string]any, k string) int64 { return int64(m[k].(float64)) }
	costOf := func(v any) string {
		if v == nil {
			return "-"
		}
		raw, _ := json.Marshal(v)
		return string(raw)
	}
	if tot := totals(overview); num(tot, "request_count") != 7 || num(tot, "failed_count") != 1 || num(tot, "usage_reported_count") != 5 ||
		num(tot, "input_tokens") != 1_003_100 || num(tot, "output_tokens") != 1_001_500 || num(tot, "cache_read_tokens") != 10_000 {
		t.Fatalf("overview totals: %v", overview.body)
	}
	wantTotal := `{"estimated":[{"amount":"3.0345","currency":"USD","request_count":4}],"subscription_request_count":0,"unpriced_request_count":3}`
	if overview.body["cost_visible"] != true || costOf(overview.body["total_cost"]) != wantTotal {
		t.Fatalf("overview cost: %s", costOf(overview.body["total_cost"]))
	}
	if daily := overview.body["daily"].([]any); len(daily) != 1 || daily[0].(map[string]any)["date"] != "2026-10-18" {
		t.Fatalf("daily: %v", daily)
	}
	sh := get(w.adminA, "/usage/llm?from=2026-10-17&to=2026-10-18&tz=Asia/Shanghai")
	expect(t, sh, http.StatusOK, "")
	if daily := sh.body["daily"].([]any); len(daily) != 2 || num(daily[0].(map[string]any)["metrics"].(map[string]any), "request_count") != 0 ||
		num(daily[1].(map[string]any)["metrics"].(map[string]any), "request_count") != 8 {
		t.Fatalf("shanghai daily: %v", daily)
	}

	report := func(token, query string) response { return get(token, "/usage/llm/report?"+query) }
	rows := func(r response) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, it := range r.body["items"].([]any) {
			m := it.(map[string]any)
			out[m["key"].(string)] = m
		}
		return out
	}
	byMember := report(w.adminA, "group_by=member&"+rng)
	expect(t, byMember, http.StatusOK, "")
	m := rows(byMember)
	if len(m) != 3 || num(m[memberID]["metrics"].(map[string]any), "request_count") != 3 ||
		costOf(m[memberID]["cost"]) != `{"estimated":[{"amount":"0.0195","currency":"USD","request_count":2}],"subscription_request_count":0,"unpriced_request_count":1}` ||
		costOf(m[plainID]["cost"]) != `{"estimated":[{"amount":"3.015","currency":"USD","request_count":2}],"subscription_request_count":0,"unpriced_request_count":0}` ||
		costOf(m[adminID]["cost"]) != `{"estimated":[],"subscription_request_count":0,"unpriced_request_count":2}` || !strings.Contains(m[plainID]["label"].(string), "@") {
		t.Fatalf("by member: %v", byMember.body)
	}
	var sum int64
	for _, row := range m {
		sum += num(row["metrics"].(map[string]any), "request_count")
	}
	if sum != num(totals(overview), "request_count") || costOf(byMember.body["total_cost"]) != wantTotal {
		t.Fatalf("member aggregates %d do not add up to the overview", sum)
	}
	var paged []string
	token := ""
	for page := 0; ; page++ {
		if page > 3 {
			t.Fatal("llm pagination did not terminate")
		}
		q := "group_by=member&page_size=1&" + rng
		if token != "" {
			q += "&page_token=" + token
		}
		r := report(w.adminA, q)
		expect(t, r, http.StatusOK, "")
		its := r.body["items"].([]any)
		if len(its) != 1 || num(totals(r), "request_count") != 7 || costOf(r.body["total_cost"]) != wantTotal {
			t.Fatalf("llm page %d: %v", page, r.body)
		}
		paged = append(paged, its[0].(map[string]any)["key"].(string))
		next, _ := r.body["next_page_token"].(string)
		if next == "" {
			break
		}
		token = next
	}
	var unpaged []string
	for _, it := range byMember.body["items"].([]any) {
		unpaged = append(unpaged, it.(map[string]any)["key"].(string))
	}
	if strings.Join(paged, ",") != strings.Join(unpaged, ",") || len(paged) != 3 {
		t.Fatalf("paged members %v, unpaged %v", paged, unpaged)
	}
	expect(t, report(w.adminA, "group_by=member&page_token=not-a-token&"+rng), http.StatusBadRequest, "INVALID_ARGUMENT")
	if p := rows(report(w.adminA, "group_by=provider&"+rng)); p[provA]["label"] != "prov-a" || p[provB]["label"] != "prov-b" || p["mdp_subst"] == nil {
		t.Fatalf("by provider: %v", p)
	}
	if g := rows(report(w.adminA, "group_by=route_group&"+rng)); g[groupA]["label"] != "Claude (prov-a-slug)" ||
		num(g[groupB]["metrics"].(map[string]any), "request_count") != 2 || num(g[""]["metrics"].(map[string]any), "request_count") != 1 {
		t.Fatalf("by route group: %v", g)
	}
	slugA := provA[len(provA)-4:]
	if md := rows(report(w.adminA, "group_by=model&"+rng)); len(md) != 3 || md["slug-"+slugA]["requested_model"] != "slug-"+slugA ||
		md["slug-"+slugA]["served_model"] != "served-"+slugA || md[""]["requested_model"] != nil || md[""]["served_model"] != nil {
		t.Fatalf("by model: %v", md)
	}
	if pr := rows(report(w.adminA, "group_by=project&"+rng)); pr[w.p1]["label"] != "p1" || num(pr[w.p2]["metrics"].(map[string]any), "request_count") != 2 {
		t.Fatalf("by project: %v", pr)
	}
	if r := report(w.super, "group_by=project&"+rng); r.status != http.StatusOK || r.body["cost_visible"] != true {
		t.Fatalf("super admin: %v", r.body)
	}

	if err := svc.RecordModelRequest(ctx, dup); err != nil {
		t.Fatal(err)
	}
	rollup()
	rollup()
	again := get(w.adminA, "/usage/llm?"+rng)
	if num(totals(again), "request_count") != 7 || costOf(again.body["total_cost"]) != wantTotal {
		t.Fatalf("rerun changed the totals: %v", again.body)
	}
	var hourlyRows int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM llm_usage_hourly WHERE tenant_id = $1`, w.tenantA).Scan(&hourlyRows)
	}); err != nil {
		t.Fatal(err)
	}
	if hourlyRows != 8 {
		t.Fatalf("hourly rows after reruns: %d", hourlyRows)
	}

	aud := report(w.auditorA, "group_by=member&"+rng)
	expect(t, aud, http.StatusOK, "")
	if aud.body["cost_visible"] != true || aud.body["total_cost"] == nil || len(rows(aud)) != 3 {
		t.Fatalf("auditor: %v", aud.body)
	}
	expect(t, report(w.auditorA, "group_by=project&project_id="+w.p3+"&"+rng), http.StatusOK, "")

	pa := report(w.memberA, "group_by=project&"+rng)
	expect(t, pa, http.StatusOK, "")
	if p := rows(pa); len(p) != 1 || num(p[w.p2]["metrics"].(map[string]any), "request_count") != 2 || pa.body["cost_visible"] != true || pa.body["total_cost"] == nil || p[w.p2]["cost"] == nil {
		t.Fatalf("project admin: %v", pa.body)
	}
	expect(t, report(w.memberA, "group_by=project&project_id="+w.p1), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, report(w.memberA, "group_by=project&project_id="+w.p3), http.StatusNotFound, "NOT_FOUND")

	expect(t, get(plain, "/usage/llm?"+rng), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, report(plain, "group_by=member"), http.StatusForbidden, "PERMISSION_DENIED")
	mine := get(plain, "/me/llm-usage?"+rng)
	expect(t, mine, http.StatusOK, "")
	if tot := totals(mine); num(tot, "request_count") != 2 || num(tot, "output_tokens") != 1_001_000 || mine.body["cost_visible"] != true ||
		mine.body["total_cost"] == nil {
		t.Fatalf("my usage: %v", mine.body)
	}
	if mineSH := get(w.memberA, "/me/llm-usage?tz=Asia/Shanghai&"+rng); num(totals(mineSH), "request_count") != 4 || mineSH.body["total_cost"] == nil {
		t.Fatalf("project admin's own usage: %v", mineSH.body)
	}
	expect(t, get(plain, "/me/llm-usage?project_id="+w.p3), http.StatusNotFound, "NOT_FOUND")

	for _, path := range []string{"/usage/llm", "/usage/llm/report?group_by=member", "/usage/llm/report/export?group_by=member", "/me/llm-usage"} {
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	}
	expect(t, report(w.adminA, "group_by=account"), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, report(w.adminA, "group_by=member&from=2026-10-19&to=2026-10-18"), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, report(w.adminA, "group_by=member&tz=Mars/Base"), http.StatusBadRequest, "INVALID_ARGUMENT")

	before := auditCountAction(t, "exportLlmUsageReport")
	raw := c.raw(http.MethodGet, "/usage/llm/report/export?group_by=member&"+rng, bearer(w.adminA), h)
	if raw.status != http.StatusOK || !strings.HasPrefix(raw.header.Get("Content-Type"), "text/csv") ||
		!strings.Contains(raw.header.Get("Content-Disposition"), "llm-usage-member-2026-10-18-2026-10-18.csv") {
		t.Fatalf("export: %d %v", raw.status, raw.header)
	}
	lines := strings.Split(strings.TrimSpace(raw.text), "\n")
	if len(lines) != 4 || !strings.HasSuffix(lines[0], ",avg_latency_ms,attempt_count,estimated_cost_USD,unpriced_request_count,subscription_request_count,web_search_requests") ||
		!strings.Contains(raw.text, plainID+",") || !strings.Contains(raw.text, ",3.015,0,0,0") {
		t.Fatalf("csv:\n%s", raw.text)
	}
	audRaw := c.raw(http.MethodGet, "/usage/llm/report/export?group_by=provider&"+rng, bearer(w.auditorA), h)
	if audRaw.status != http.StatusOK || !strings.Contains(audRaw.text, "estimated_cost") || !strings.Contains(audRaw.text, "unpriced") {
		t.Fatalf("auditor csv: %d\n%s", audRaw.status, audRaw.text)
	}
	modelRaw := c.raw(http.MethodGet, "/usage/llm/report/export?group_by=model&"+rng, bearer(w.adminA), h)
	if modelRaw.status != http.StatusOK || !strings.Contains(modelRaw.text, ",requested_model,served_model,request_count,") {
		t.Fatalf("model csv must expose requested and served models: %d\n%s", modelRaw.status, modelRaw.text)
	}
	if n := auditCountAction(t, "exportLlmUsageReport"); n != before+3 {
		t.Fatalf("exports must be audited: %d → %d", before, n)
	}
	for _, body := range []string{raw.text, audRaw.text, fmt.Sprint(byMember.body), fmt.Sprint(overview.body)} {
		if strings.Contains(body, account) || strings.Contains(body, "mce_") {
			t.Fatalf("an account or catalog identifier leaked into a report: %s", body)
		}
	}
}

func TestLLMUsageCatalogPrice(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "priced", "upstream_provider": "openai", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	base := "/model-gateway/providers/" + r.str("id") + "/models"
	create := func(price map[string]any) response {
		return c.do(http.MethodPost, base, map[string]any{
			"backend_model": "gpt-" + ids.New(ids.Project)[4:12], "model_slug": "gpt-x", "protocols": []string{"chat"}, "price": price,
		}, bearer(w.adminA), h)
	}
	expect(t, create(map[string]any{"currency": "USD", "input_per_mtok": "1"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(map[string]any{"currency": "USD", "input_per_mtok": "2000000", "output_per_mtok": "1"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(map[string]any{"currency": "US", "input_per_mtok": "1", "output_per_mtok": "1"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = create(map[string]any{"input_per_mtok": "1.50", "output_per_mtok": "6"})
	expect(t, r, http.StatusCreated, "")
	entry := base + "/" + r.str("id")
	if p := r.body["price"].(map[string]any); p["currency"] != "USD" || p["input_per_mtok"] != "1.5" || p["cache_read_per_mtok"] != nil {
		t.Fatalf("created price: %v", p)
	}
	expect(t, c.do(http.MethodPatch, entry, map[string]any{"clear_price": true}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, entry, map[string]any{"clear_price": true, "price": map[string]any{"currency": "USD", "input_per_mtok": "1", "output_per_mtok": "1"}},
		bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, entry, map[string]any{"price": map[string]any{"currency": "EUR", "input_per_mtok": "1", "output_per_mtok": "2", "cache_read_per_mtok": "0.1"}},
		bearer(w.adminA), h)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, entry, map[string]any{"display_name": "GPT X"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["price"] == nil {
		t.Fatal("a patch without price must keep the price")
	}
	r = c.do(http.MethodPatch, entry, map[string]any{"clear_price": true}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["price"] != nil {
		t.Fatalf("cleared price: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, entry, map[string]any{"clear_price": true}, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
}
