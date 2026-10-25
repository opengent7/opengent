//go:build integration

// 尝试级用量与跨小时更正（M6 L 阶段 3 第 1 / 5 步，plan-model-gateway-plugins.md §5.4）：失败切换中被替换的尝试的用量事件
// （归属从尝试记录复制、重复上报与重试不重复计入、不增加请求数、不与终态事件重复计 Token）、报表与请求明细中的尝试数与失败切换用量、
// 跨租户 404 与 RLS；落在已汇总旧小时的账本行由标记触发整小时重算（幂等），保留期之外的标记只报告、不改写小时汇总。
package test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// llmProviderHourly 是租户小时汇总按连接的合计。
type llmProviderHourly struct {
	requests, attempts, input, output int64
	cost                              string
}

func llmHourlyByProvider(t *testing.T, tenantID string, since, until time.Time) map[string]llmProviderHourly {
	t.Helper()
	ctx := context.Background()
	out := map[string]llmProviderHourly{}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT coalesce(provider_id, ''), sum(request_count)::bigint, sum(attempt_count)::bigint,
			sum(input_tokens)::bigint, sum(output_tokens)::bigint, sum(cost_amount)::text FROM llm_usage_hourly
			WHERE tenant_id = $1 AND period_start >= $2 AND period_start < $3 GROUP BY 1`, tenantID, since, until)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			var h llmProviderHourly
			if err := rows.Scan(&p, &h.requests, &h.attempts, &h.input, &h.output, &h.cost); err != nil {
				return err
			}
			out[p] = h
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func llmMarks(t *testing.T, tenantID string) []time.Time {
	t.Helper()
	ctx := context.Background()
	var out []time.Time
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT period_start FROM llm_usage_rollup_marks WHERE tenant_id = $1 ORDER BY period_start`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p time.Time
			if err := rows.Scan(&p); err != nil {
				return err
			}
			out = append(out, p.UTC())
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// llmFailover 写一个经失败切换的模型网关请求：first 被替换（带 firstUsage），second 是最后一条尝试（终态事件带 final 的用量）。
type llmFailover struct {
	svc                 *service.LLMUsageService
	tenantID, projectID string
	userID              string
	price               *gateway.ModelPriceSnapshot
}

func (f llmFailover) record(t *testing.T, at time.Time, firstUsage *gateway.ModelAttemptUsage, final gateway.ModelRequestEvent) (gateway.ModelAttempt, gateway.ModelRequestEvent) {
	t.Helper()
	ctx := context.Background()
	requestID := ids.New(ids.ModelRequest)
	attempt := func(no int, provider string) gateway.ModelAttempt {
		return gateway.ModelAttempt{
			AttemptID: ids.New(ids.LLMAttempt), RequestID: requestID, AttemptNo: no, TenantID: f.tenantID, ProjectID: f.projectID,
			UserID: f.userID, InstanceID: "ins_" + f.userID, TargetScope: "tenant", RouteGroupID: "mrg_fo", RevisionID: "mrr_fo",
			ProviderID: provider, AccountID: "mga_" + provider, RequestedModel: "claude-slug", StartedAt: at.Add(-time.Minute),
		}
	}
	first, second := attempt(1, "mgw_first"), attempt(2, "mgw_second")
	for _, a := range []gateway.ModelAttempt{first, second} {
		if err := f.svc.StartAttempt(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	superseded := gateway.ModelAttemptResult{
		TenantID: f.tenantID, RequestID: requestID, AttemptID: first.AttemptID, Status: "failed", ErrorClass: "upstream_http",
		StatusCode: 502, LatencyMS: 30, FinishedAt: at.Add(-30 * time.Second), Usage: firstUsage,
	}
	// 重试：同一尝试的终态与用量写两次（第二次的数字不同），只记第一次。
	retry := superseded
	retry.Usage = &gateway.ModelAttemptUsage{UsageStatus: domain.LLMUsageComplete, InputTokens: 999_999, OutputTokens: 999_999, Price: f.price}
	for _, r := range []gateway.ModelAttemptResult{superseded, retry} {
		if err := f.svc.FinishAttempt(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	final.RequestID, final.TenantID, final.ProjectID, final.UserID = requestID, f.tenantID, f.projectID, f.userID
	final.InstanceID, final.TargetScope, final.ProviderID, final.AccountID = "ins_"+f.userID, "tenant", "mgw_second", "mga_mgw_second"
	final.Method, final.ProtocolPath, final.ClientProtocol, final.OccurredAt = "POST", "model_gateway", domain.LLMClientAnthropic, at
	final.RouteGroupID, final.RevisionID, final.RequestedModel, final.Price = "mrg_fo", "mrr_fo", "claude-slug", f.price
	final.FinalAttempt = &gateway.ModelAttemptResult{
		TenantID: f.tenantID, RequestID: requestID, AttemptID: second.AttemptID, Status: final.Status, ErrorClass: final.ErrorClass,
		StatusCode: final.StatusCode, Wrote: final.Status == "succeeded", LatencyMS: 40, FinishedAt: at,
	}
	// 重复上报的终态事件只记一次。
	for range 2 {
		if err := f.svc.RecordModelRequest(ctx, final); err != nil {
			t.Fatal(err)
		}
	}
	return first, final
}

func TestLLMUsageAttemptUsageAndFailover(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	memberID := mustUserID(t, c, w.memberA)
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))
	price := &gateway.ModelPriceSnapshot{CatalogEntryID: "mce_fo", Price: domain.ModelPrice{Currency: "USD", InputPerMTok: "3", OutputPerMTok: "15"}}
	f := llmFailover{svc: svc, tenantID: w.tenantA, projectID: w.p2, userID: memberID, price: price}

	now := time.Now().UTC()
	at := now.Truncate(time.Hour).Add(-3 * time.Hour).Add(20 * time.Minute)
	// r1：第一条尝试报告了用量后失败（1000 / 10 → 0.00315 USD），第二条成功（2000 / 100 → 0.0075 USD）。
	ok := gateway.ModelRequestEvent{
		Status: "succeeded", ErrorClass: "none", StatusCode: 200, LatencyMS: 900, UsageStatus: domain.LLMUsageComplete,
		InputTokens: 2000, OutputTokens: 100, ServedModel: "claude-backend",
	}
	firstUsage := &gateway.ModelAttemptUsage{UsageStatus: domain.LLMUsagePartial, InputTokens: 1000, OutputTokens: 10, ServedModel: "claude-backend", Price: price}
	a1, r1 := f.record(t, at, firstUsage, ok)
	// r2：第一条尝试 429 没有用量（unknown，不是 0），第二条也失败、没有用量（请求未计价）。
	failed := gateway.ModelRequestEvent{Status: "failed", ErrorClass: "upstream_http", StatusCode: 502, LatencyMS: 300, UsageStatus: domain.LLMUsageUnknown}
	_, r2 := f.record(t, at.Add(5*time.Minute), &gateway.ModelAttemptUsage{UsageStatus: domain.LLMUsageUnknown, Price: price}, failed)

	// 尝试用量事件的归属来自尝试记录；Token 与费用按该尝试的价格估算。
	var ev struct {
		provider, user, project, usage, costStatus, cost string
		input                                            *int64
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT provider_id, user_id, project_id, usage_status, coalesce(cost_status, ''), coalesce(cost_amount::text, ''),
			input_tokens FROM llm_attempt_usage_events WHERE tenant_id = $1 AND attempt_id = $2`, w.tenantA, a1.AttemptID).
			Scan(&ev.provider, &ev.user, &ev.project, &ev.usage, &ev.costStatus, &ev.cost, &ev.input)
	}); err != nil {
		t.Fatal(err)
	}
	if ev.provider != "mgw_first" || ev.user != memberID || ev.project != w.p2 || ev.usage != "partial" || ev.costStatus != "estimated" ||
		ev.cost != "0.00315" || ev.input == nil || *ev.input != 1000 {
		t.Fatalf("attempt usage event %+v", ev)
	}
	if n := llmCount(t, store.Scope{TenantID: w.tenantA}, "llm_attempt_usage_events", w.tenantA); n != 2 {
		t.Fatalf("attempt usage events: %d, want 2 (retries and the final attempts are not recorded again)", n)
	}

	for range 2 {
		if err := svc.RollupUsage(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	got := llmHourlyByProvider(t, w.tenantA, at.Truncate(time.Hour), now)
	// 被替换的尝试计入它的连接：尝试数与 Token 增加，请求数不增加；请求数之和等于业务请求数。
	if got["mgw_first"] != (llmProviderHourly{requests: 0, attempts: 2, input: 1000, output: 10, cost: "0.00315"}) ||
		got["mgw_second"] != (llmProviderHourly{requests: 2, attempts: 2, input: 2000, output: 100, cost: "0.0075"}) || len(got) != 2 {
		t.Fatalf("hourly by provider %+v", got)
	}

	get := func(token, path string, opts ...opt) response {
		return c.do(http.MethodGet, path, nil, append([]opt{bearer(token)}, opts...)...)
	}
	day := at.Format(time.DateOnly)
	rng := "from=" + day + "&to=" + day + "&tz=UTC"
	rep := get(w.adminA, "/usage/llm/report?group_by=provider&"+rng, h)
	expect(t, rep, http.StatusOK, "")
	totals := rep.body["totals"].(map[string]any)
	if totals["request_count"].(float64) != 2 || totals["attempt_count"].(float64) != 4 || totals["input_tokens"].(float64) != 3000 ||
		totals["usage_reported_count"].(float64) != 1 {
		t.Fatalf("report totals %v", totals)
	}
	tc := rep.body["total_cost"].(map[string]any)
	est := tc["estimated"].([]any)[0].(map[string]any)
	if est["amount"] != "0.01065" || est["request_count"].(float64) != 1 || tc["unpriced_request_count"].(float64) != 1 {
		t.Fatalf("report cost %v", tc)
	}
	for _, it := range rep.body["items"].([]any) {
		row := it.(map[string]any)
		m := row["metrics"].(map[string]any)
		if row["key"] == "mgw_first" && (m["request_count"].(float64) != 0 || m["attempt_count"].(float64) != 2) {
			t.Fatalf("superseded connection row %v", row)
		}
	}
	csv := c.raw(http.MethodGet, "/usage/llm/report/export?group_by=provider&"+rng, bearer(w.adminA), h)
	if csv.status != http.StatusOK || !strings.Contains(csv.text, ",avg_latency_ms,attempt_count,") || !strings.Contains(csv.text, "mgw_first,") {
		t.Fatalf("csv %d\n%s", csv.status, csv.text)
	}

	// 请求明细：尝试数与被替换尝试的用量（行上的 Token 与费用只是最后一条尝试的）。
	reqs := get(w.adminA, "/usage/llm/requests?"+rng, h)
	expect(t, reqs, http.StatusOK, "")
	byID := map[string]map[string]any{}
	for _, it := range reqs.body["items"].([]any) {
		byID[it.(map[string]any)["request_id"].(string)] = it.(map[string]any)
	}
	it1, it2 := byID[r1.RequestID], byID[r2.RequestID]
	fo1, _ := it1["failover_usage"].(map[string]any)
	if it1["attempt_count"].(float64) != 2 || it1["input_tokens"].(float64) != 2000 || it1["cost_usd"] != "0.0075" || fo1 == nil ||
		fo1["attempt_count"].(float64) != 1 || fo1["usage_reported_count"].(float64) != 1 || fo1["input_tokens"].(float64) != 1000 ||
		fo1["cost_usd"] != "0.00315" {
		t.Fatalf("request with a superseded attempt that reported usage: %v", it1)
	}
	fo2, _ := it2["failover_usage"].(map[string]any)
	if it2["attempt_count"].(float64) != 2 || fo2 == nil || fo2["usage_reported_count"].(float64) != 0 || fo2["input_tokens"] != nil ||
		fo2["cost_usd"] != nil || it2["cost_usd"] != nil {
		t.Fatalf("request whose superseded attempt reported nothing: %v", it2)
	}

	// 权限：项目管理员看所管理的项目（p2），其他租户的成员与用其他租户访问 404。
	if r := get(w.memberA, "/usage/llm/report?group_by=provider&"+rng, h); r.status != http.StatusOK ||
		r.body["totals"].(map[string]any)["attempt_count"].(float64) != 4 {
		t.Fatalf("project admin report: %d %v", r.status, r.body)
	}
	expect(t, get(w.memberB, "/usage/llm/requests?"+rng, h), http.StatusNotFound, "NOT_FOUND")
	expect(t, get(w.memberB, "/usage/llm/report?group_by=provider&"+rng, h), http.StatusNotFound, "NOT_FOUND")
	if r := get(w.memberB, "/usage/llm/report?group_by=provider&"+rng, tenantHeader(w.slugB)); r.status == http.StatusOK &&
		r.body["totals"].(map[string]any)["attempt_count"].(float64) != 0 {
		t.Fatalf("tenant B sees tenant A's attempts: %v", r.body)
	}

	// 其他租户的作用域写这个尝试的用量：尝试记录在 RLS 下不可见，不写入任何一方。
	cross := gateway.ModelAttemptResult{
		TenantID: w.tenantB, RequestID: r1.RequestID, AttemptID: a1.AttemptID, Status: "failed", ErrorClass: "upstream_http",
		StatusCode: 502, LatencyMS: 1, FinishedAt: at, Usage: &gateway.ModelAttemptUsage{UsageStatus: domain.LLMUsageComplete, InputTokens: 5, Price: price},
	}
	if err := svc.FinishAttempt(ctx, cross); err != nil {
		t.Fatal(err)
	}
	if llmCount(t, store.Scope{TenantID: w.tenantB}, "llm_attempt_usage_events", w.tenantB) != 0 ||
		llmCount(t, store.Scope{TenantID: w.tenantA}, "llm_attempt_usage_events", w.tenantA) != 2 {
		t.Fatal("a write in another tenant's scope must not record an attempt usage event")
	}
}

// TestLLMAttemptUsageRLS：尝试用量事件与跨小时更正标记的跨租户读写被 RLS 拒绝，没有作用域时读不到。
func TestLLMAttemptUsageRLS(t *testing.T) {
	ctx := context.Background()
	tn := llmTenants(t, 2)
	a, b := tn[0], tn[1]
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))
	f := llmFailover{svc: svc, tenantID: a, projectID: "prj_llm", userID: "usr_llm"}
	// 四小时之前：终态与尝试用量都落在需要标记的小时。
	f.record(t, time.Now().UTC().Add(-4*time.Hour), &gateway.ModelAttemptUsage{UsageStatus: domain.LLMUsageUnknown},
		gateway.ModelRequestEvent{Status: "succeeded", ErrorClass: "none", StatusCode: 200, UsageStatus: domain.LLMUsageUnknown})
	for _, table := range []string{"llm_attempt_usage_events", "llm_usage_rollup_marks"} {
		if llmCount(t, store.Scope{TenantID: a}, table, a) != 1 {
			t.Fatalf("%s: tenant A must see its own row", table)
		}
		if llmCount(t, store.Scope{TenantID: b}, table, a) != 0 || llmCount(t, store.Scope{}, table, a) != 0 {
			t.Fatalf("%s: tenant B / no scope must not read tenant A's rows", table)
		}
	}
	writes := map[string]string{
		"llm_attempt_usage_events": `INSERT INTO llm_attempt_usage_events (event_id, tenant_id, request_id, attempt_id, attempt_no, project_id,
			user_id, instance_id, caller_kind, target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, status,
			error_class, usage_status, occurred_at) VALUES ('lat_x', $1, 'lrq_x', 'lat_x', 1, 'prj_x', 'usr_x', 'ins_x', 'instance', 'tenant',
			'mrg_x', 'mrr_x', 'mgw_x', '', 'm', 'failed', 'upstream_http', 'unknown', now())`,
		"llm_usage_rollup_marks": `INSERT INTO llm_usage_rollup_marks (tenant_id, period_start) VALUES ($1, date_trunc('hour', now()) - interval '9 hours')`,
	}
	for table, stmt := range writes {
		err := db.WithScopeTx(ctx, store.Scope{TenantID: b}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt, a)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Fatalf("%s: cross-tenant insert must be rejected by RLS, got %v", table, err)
		}
		err = db.WithScopeTx(ctx, store.Scope{TenantID: b}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `DELETE FROM `+pgx.Identifier{table}.Sanitize()+` WHERE tenant_id = $1`, a)
			if err == nil && tag.RowsAffected() != 0 {
				return fmt.Errorf("deleted %d rows of another tenant", tag.RowsAffected())
			}
			return err
		})
		if err != nil {
			t.Fatalf("%s: cross-tenant delete: %v", table, err)
		}
	}
	// 只追加：应用角色不能改写尝试用量事件。
	err := db.WithScopeTx(ctx, store.Scope{TenantID: a}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE llm_attempt_usage_events SET input_tokens = 1 WHERE tenant_id = $1`, a)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("attempt usage events must be append-only, got %v", err)
	}
}

// TestLLMUsageCrossHourCorrection：账本行落在已经汇总、不再自动重算的小时时，写入方在同一事务中标记该小时，汇总任务整小时重算
// （重复与重跑不放大，标记随之删除）；保留期之外的标记不重算、不改写已有的小时汇总，只报告并删除标记。
func TestLLMUsageCrossHourCorrection(t *testing.T) {
	ctx := context.Background()
	tn := llmTenants(t, 2)
	a, b := tn[0], tn[1]
	svc := service.NewLLMUsageService(db, slog.New(slog.DiscardHandler))
	now := time.Now().UTC()
	old := now.Truncate(time.Hour).Add(-5 * time.Hour)
	recent := now.Truncate(time.Hour).Add(-time.Hour)
	record := func(tenantID string, e gateway.ModelRequestEvent) {
		t.Helper()
		if err := svc.RecordModelRequest(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	rollup := func() {
		t.Helper()
		if err := svc.RollupUsage(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	record(a, llmEvent(a, "mdp_a", "succeeded", "none", old.Add(10*time.Minute)))
	record(a, llmEvent(a, "mdp_a", "succeeded", "none", recent.Add(10*time.Minute)))
	rollup()
	rows := func() map[time.Time]int64 {
		out := map[time.Time]int64{}
		for _, r := range llmHourlyRows(t, a) {
			out[r.period] += r.requests
		}
		return out
	}
	if got := rows(); got[old] != 1 || got[recent] != 1 {
		t.Fatalf("initial rollup %v", got)
	}
	// 晚到的终态（例如写入重试）与被替换尝试的用量都属于 old：最近已汇总的小时是 recent，old 不在自动重算范围内。
	late := llmEvent(a, "mdp_a", "failed", "upstream_http", old.Add(40*time.Minute))
	record(a, late)
	f := llmFailover{svc: svc, tenantID: a, projectID: "prj_llm", userID: "usr_llm"}
	f.record(t, old.Add(50*time.Minute), &gateway.ModelAttemptUsage{UsageStatus: domain.LLMUsageComplete, InputTokens: 70, OutputTokens: 7},
		gateway.ModelRequestEvent{Status: "succeeded", ErrorClass: "none", StatusCode: 200, UsageStatus: domain.LLMUsageComplete, InputTokens: 30, OutputTokens: 3})
	if marks := llmMarks(t, a); len(marks) != 1 || !marks[0].Equal(old) {
		t.Fatalf("late rows must mark their hour once: %v", marks)
	}
	if len(llmMarks(t, b)) != 0 {
		t.Fatal("another tenant's marks")
	}
	for range 2 {
		rollup()
	}
	if got := rows(); got[old] != 3 || got[recent] != 1 {
		t.Fatalf("after the cross-hour correction %v", got)
	}
	byProvider := llmHourlyByProvider(t, a, old, old.Add(time.Hour))
	if byProvider["mgw_first"].input != 70 || byProvider["mgw_second"].input != 30 || byProvider["mgw_first"].requests != 0 {
		t.Fatalf("late attempt usage %+v", byProvider)
	}
	if marks := llmMarks(t, a); len(marks) != 0 {
		t.Fatalf("marks must be cleared by the rollup: %v", marks)
	}
	// 重复上报的晚到终态：不写标记、不改变汇总。
	record(a, late)
	if marks := llmMarks(t, a); len(marks) != 0 {
		t.Fatalf("a duplicate must not mark: %v", marks)
	}
	rollup()
	if got := rows(); got[old] != 3 {
		t.Fatalf("duplicate late event changed the rollup: %v", got)
	}

	// 保留期边界：保留期之内（起点之后两小时）的晚到行照常重算；之外（31 天前）的不重算，已有的小时汇总不变。
	inside := now.Add(-service.UsageEventRetention).Truncate(time.Hour).Add(2 * time.Hour)
	outside := now.Add(-31 * 24 * time.Hour).Truncate(time.Hour)
	if err := db.WithScope(ctx, store.Scope{TenantID: a}, func(q *sqlc.Queries) error {
		return q.InsertModelUsageHourly(ctx, sqlc.InsertModelUsageHourlyParams{
			ID: ids.New(ids.LLMUsageHourly), TenantID: a, UserID: "usr_llm", ProjectID: "prj_llm", InstanceID: "ins_llm",
			ProviderID: pgtype.Text{String: "mdp_a", Valid: true}, TargetScope: "tenant", PeriodStart: pgtype.Timestamptz{Time: outside, Valid: true},
			RequestCount: 7,
		})
	}); err != nil {
		t.Fatal(err)
	}
	record(a, llmEvent(a, "mdp_a", "succeeded", "none", inside.Add(time.Minute)))
	record(a, llmEvent(a, "mdp_a", "succeeded", "none", outside.Add(time.Minute)))
	if marks := llmMarks(t, a); len(marks) != 2 {
		t.Fatalf("boundary marks %v", marks)
	}
	rollup()
	got := rows()
	if got[inside] != 1 || got[outside] != 7 {
		t.Fatalf("retention boundary: inside %d (want 1), outside %d (want the old 7 unchanged)", got[inside], got[outside])
	}
	if marks := llmMarks(t, a); len(marks) != 0 {
		t.Fatalf("an outside-window mark must be dropped after reporting: %v", marks)
	}
	// 尝试用量事件与原始事件同样保留 30 天。
	if llmCount(t, store.Scope{TenantID: a}, "llm_attempt_usage_events", a) != 1 {
		t.Fatal("attempt usage event before pruning")
	}
	if _, err := svc.PruneUsage(ctx, now.Add(service.UsageEventRetention)); err != nil {
		t.Fatal(err)
	}
	if llmCount(t, store.Scope{TenantID: a}, "llm_attempt_usage_events", a) != 0 {
		t.Fatal("attempt usage events older than 30 days must be pruned")
	}
}
