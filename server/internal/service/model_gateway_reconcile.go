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

// 实时只读比对外部后端与账本：不改账本、不写回后端、不缓存。

type ProviderReconciliation struct {
	Result           gateway.ManagementResult
	From, To         string
	Unit             string
	Meta             modelgateway.ReportMeta
	LedgerTruncated  bool
	BackendTruncated bool
	Report           *domain.ReconcileReport
	Scope            string
	QuotaPerUnit     string
	Notes            []string
}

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
