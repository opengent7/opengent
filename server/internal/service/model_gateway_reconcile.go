package service

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 对账报告（plan-model-gateway-plugins.md §6.1.1，PR E.6）：经 Gateway 实时读取外部后端在范围内的逐条请求记录（usage.reconcile），与本租户
// 账本中该连接的尝试记录按后端请求 ID（llm_attempts.backend_trace_id）逐条比对。只给出差异报告：从不更正账本、不写入后端、不缓存、不
// 轮询（产品决定 166）；只对租户管理员，写审计（只有计数与分类）。

// ProviderReconciliation 是一次对账的结果：Result 是 Gateway 读取的结果（失败时只有分类），读取成功时 Report 是比对结果。
type ProviderReconciliation struct {
	Result gateway.ManagementResult
	// From / To 是对账的 UTC 日期（含两端）。
	From, To string
	// Unit 是后端金额的单位（New API quota_points、Sub2API usd）；Meta 是后端读取的公共字段（来源、读取时间、版本与警告）。
	Unit             string
	Meta             modelgateway.ReportMeta
	LedgerTruncated  bool
	BackendTruncated bool
	Report           *domain.ReconcileReport
	// Scope 是读取的后端记录范围（New API 连接的 reconcile_scope，其他后端为空）；QuotaPerUnit 是换算费用所用的后端 QuotaPerUnit
	// （没有换算时为空）；Notes 是报告的说明（domain.ReconcileNote*）。
	Scope        string
	QuotaPerUnit string
	Notes        []string
}

// Reconciliation 生成连接在日期范围内的对账报告（`GET …/reconciliation`）：日期按 domain.ReconcileDayRange 校验与补全；能力
// usage.reconcile 对连接不可用时不调用 Gateway，结果只有分类；否则读取后端记录（范围末尾另读 ReconcileGrace），在租户作用域内读取账本
// （只读），按 domain.Reconcile 比对。
func (s *ModelGatewayService) Reconciliation(ctx context.Context, id string, from, to *time.Time) (*ProviderReconciliation, error) {
	// the caller's role first: a member gets 403 / an outsider 404 whatever the range
	if _, pr, err := scopeAndPrincipal(ctx); err != nil {
		return nil, err
	} else if err := authz.CanTenant(pr, authz.ModelGatewayManage); err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	now := s.now().UTC()
	start, end, err := domain.ReconcileDayRange(from, to, now)
	if err != nil {
		return nil, gatewayFieldErr(err)
	}
	since, until, backendUntil := reconcileWindow(start, end, now)
	// the connection's reconciliation options (items 179, 180; New API only, validated on save)
	opts, err := s.reconcileOptions(ctx, id)
	if err != nil {
		return nil, err
	}
	req := gateway.ManagementRequest{Op: domain.GatewayManageUsageReconcile, Since: &since, Until: &backendUntil}
	if opts.ReconcileScope == domain.ReconcileScopeCurrentToken {
		req.ReconcileScope = opts.ReconcileScope
	}
	req.ReconcileQuotaPerUnit = opts.ReconcileQuotaPerUnit
	call, err := s.externalCall(ctx, req, id)
	if err != nil {
		return nil, err
	}
	out := &ProviderReconciliation{Result: call.res, From: start.Format(time.DateOnly), To: end.Format(time.DateOnly)}
	if br := call.res.Reconciliation; call.res.OK && br != nil {
		out.Unit, out.Meta, out.BackendTruncated = br.Unit, br.ReportMeta, br.Truncated
		if br.Unit == modelgateway.UnitQuotaPoints {
			out.Scope = domain.ReconcileScopeBackendUser
			if br.TokenScoped {
				out.Scope = domain.ReconcileScopeCurrentToken
				out.Notes = append(out.Notes, domain.ReconcileNoteRotatedTokensMissing)
			}
		}
		qpu := ""
		if opts.ReconcileQuotaPerUnit && br.Unit == modelgateway.UnitQuotaPoints {
			if _, ok := domain.ValidQuotaPerUnit(br.QuotaPerUnit); ok {
				qpu = br.QuotaPerUnit
			} else {
				out.Notes = append(out.Notes, domain.ReconcileNoteQuotaPerUnitUnavailable)
			}
		}
		out.QuotaPerUnit = qpu
		if err := s.store.WithScope(ctx, call.scope, func(q *sqlc.Queries) error {
			in, err := reconcileInput(ctx, q, call.scope.TenantID, id, since, until, now, br, qpu)
			if err != nil {
				return err
			}
			out.LedgerTruncated = in.LedgerTruncated
			rep := domain.Reconcile(in)
			out.Report = &rep
			return nil
		}); err != nil {
			return nil, fmt.Errorf("model gateway reconciliation: %w", err)
		}
	}
	params := map[string]any{"capability": domain.GatewayManageUsageReconcile, "ok": call.res.OK, "days": int(end.Sub(start).Hours()/24) + 1}
	if call.res.ErrorClass != "" {
		params["error_class"] = call.res.ErrorClass
	}
	if call.shared {
		params["shared_backend"] = true
	}
	if r := out.Report; r != nil {
		params["ledger_attempts"], params["backend_records"] = r.Counts.LedgerAttempts, r.Counts.BackendRecords
		params["matched"], params["token_mismatch"], params["cost_mismatch"] = r.Counts.Matched, r.Counts.TokenMismatch, r.Counts.CostMismatch
		params["missing_on_backend"], params["missing_in_opengent"] = r.Counts.MissingOnBackend, r.Counts.MissingInOpenGent
		params["untraced"], params["not_billed"], params["not_compared"] = r.Counts.Untraced, r.Counts.NotBilled, r.Counts.NotCompared
		params["ledger_truncated"], params["backend_truncated"] = out.LedgerTruncated, out.BackendTruncated
		if slices.Contains(out.Meta.Warnings, modelgateway.WarningVersionMismatch) {
			params["version_mismatch"] = true
		}
		if out.Scope != "" {
			params["reconcile_scope"] = out.Scope
		}
		if out.QuotaPerUnit != "" {
			params["quota_per_unit"] = true
		}
		if len(out.Notes) > 0 {
			params["notes"] = out.Notes
		}
	}
	if err := s.store.WithScope(ctx, call.scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "getModelGatewayProviderReconciliation", ResourceType: "model_gateway_provider", ResourceID: id, Params: params,
		})
	}); err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	return out, nil
}

// reconcileWindow returns the ledger range [since, until) of the UTC days start..end and the end of the backend read:
// ReconcileGrace after the range, not later than now (and after since).
func reconcileWindow(start, end, now time.Time) (since, until, backendUntil time.Time) {
	since, until = start, end.AddDate(0, 0, 1)
	backendUntil = until.Add(domain.ReconcileGrace)
	if backendUntil.After(now) {
		backendUntil = now.Add(time.Second).Truncate(time.Second)
	}
	if !since.Before(backendUntil) {
		backendUntil = since.Add(time.Second)
	}
	return since, until, backendUntil
}

// reconcileOptions reads the connection's reconciliation options (a member gets the same 403 / outsider 404 as the
// read itself; externalCall checks again).
func (s *ModelGatewayService) reconcileOptions(ctx context.Context, id string) (domain.ConnectionManagementOptions, error) {
	var out domain.ConnectionManagementOptions
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, id, false)
		if err != nil {
			return err
		}
		out = providerManagementOptions(p)
		return nil
	})
	return out, err
}

// reconcileInput reads the connection's attempts in [since, until) (at most MaxReconcileLedger, newest first) and
// which unmatched backend request IDs the tenant's ledger knows elsewhere, and assembles the comparison input.
//
// quotaPerUnit (item 179: a New API connection that compares costs, and the backend reported a usable value) turns
// each record's quota points into US dollars as its standard cost, so the costs are compared like Sub2API's.
func reconcileInput(ctx context.Context, q *sqlc.Queries, tenantID, providerID string, since, until, now time.Time, br *modelgateway.BackendRequests, quotaPerUnit string) (domain.ReconcileInput, error) {
	in := domain.ReconcileInput{
		Since: since, Until: until, Now: now, BackendTruncated: br.Truncated,
		CostComparable: br.Unit == modelgateway.UnitUSD || (br.Unit == modelgateway.UnitQuotaPoints && quotaPerUnit != ""),
	}
	rows, err := q.ListLLMAttemptsForReconciliation(ctx, sqlc.ListLLMAttemptsForReconciliationParams{
		TenantID: tenantID, ProviderID: providerID, Since: ts(since), Until: ts(until), RowLimit: domain.MaxReconcileLedger + 1,
	})
	if err != nil {
		return in, fmt.Errorf("list attempts: %w", err)
	}
	if len(rows) > domain.MaxReconcileLedger {
		rows, in.LedgerTruncated = rows[:domain.MaxReconcileLedger], true
	}
	traced := make(map[string]bool, len(rows))
	in.Ledger = make([]domain.ReconcileLedgerAttempt, 0, len(rows))
	for _, r := range rows {
		a := domain.ReconcileLedgerAttempt{
			AttemptID: r.AttemptID, RequestID: r.RequestID, TraceID: r.BackendTraceID.String, Status: r.Status,
			StartedAt: r.StartedAt.Time.UTC(), Model: r.RequestedModel, InputTokens: optInt8(r.InputTokens),
			OutputTokens: optInt8(r.OutputTokens), CacheReadTokens: optInt8(r.CacheReadTokens), CacheWriteTokens: optInt8(r.CacheWriteTokens),
		}
		if r.CostStatus.String == domain.LLMCostEstimated && r.CostCurrency.String == "USD" && r.CostAmount.Valid {
			if amount, err := numericRat(r.CostAmount); err == nil {
				a.CostUSD = domain.FormatDecimal(amount, domain.LLMCostScale)
			}
		}
		if a.TraceID != "" {
			traced[a.TraceID] = true
		}
		in.Ledger = append(in.Ledger, a)
	}
	var unknown []string
	in.Backend = make([]domain.ReconcileBackendRecord, 0, len(br.Requests))
	for _, r := range br.Requests {
		b := domain.ReconcileBackendRecord{
			RequestID: r.RequestID, CreatedAt: r.CreatedAt.UTC(), Model: r.Model, PromptTokens: r.PromptTokens,
			CompletionTokens: r.CompletionTokens, CacheReadTokens: r.CacheReadTokens, CacheWriteTokens: r.CacheWriteTokens, ActualCost: r.Quota,
		}
		for _, c := range r.Costs {
			switch c.Basis {
			case modelgateway.CostBasisStandard:
				b.StandardCost = c.Amount
			case modelgateway.CostBasisActual:
				b.ActualCost = c.Amount
			}
		}
		if br.Unit == modelgateway.UnitQuotaPoints && quotaPerUnit != "" {
			b.StandardCost = domain.QuotaToUSD(r.Quota, quotaPerUnit)
		}
		if !traced[b.RequestID] {
			unknown = append(unknown, b.RequestID)
		}
		in.Backend = append(in.Backend, b)
	}
	if len(unknown) > 0 {
		known, err := q.ListKnownLLMAttemptTraceIDs(ctx, sqlc.ListKnownLLMAttemptTraceIDsParams{TenantID: tenantID, TraceIds: unknown})
		if err != nil {
			return in, fmt.Errorf("look up backend request IDs: %w", err)
		}
		in.KnownTraceIDs = make(map[string]bool, len(known))
		for _, k := range known {
			in.KnownTraceIDs[k] = true
		}
	}
	return in, nil
}
