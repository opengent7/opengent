package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 外部后端费用独立于 llm_usage_events 与小时汇总，不写回后端、不改成员可见数字，仅租户管理员可见。

const backendCostSyncActor = "backend-cost-sync"

const (
	backendCostSyncBatch    = 20
	backendCostRetryMinBase = 15 * time.Minute
	backendCostRetryMax     = 6 * time.Hour
)

func backendCostRetryBackoff(interval time.Duration, failures int32) time.Duration {
	if interval <= 0 {
		return 0
	}
	base := min(interval, backendCostRetryMinBase)
	capDelay := max(interval, backendCostRetryMax)
	if failures <= 1 {
		return base
	}
	shift := min(failures-1, 6)
	delay := base << shift
	if delay <= 0 || delay > capDelay {
		return capDelay
	}
	return delay
}

type BackendCostSync struct {
	Result                              gateway.ManagementResult
	From, To                            string
	Unit                                string
	BackendRecords, Recorded, Unmatched int
	BackendTruncated                    bool
}

func (s *ModelGatewayService) WithBackendCostSync(interval time.Duration) *ModelGatewayService {
	s.backendCostInterval = interval
	return s
}

func errBackendCostDisabled() error {
	return errs.New(errs.CodeInvalidState, "recording backend costs is turned off in the tenant security policy").
		WithDetails(map[string]any{"reason": "record_backend_cost_disabled"})
}

func (s *ModelGatewayService) SyncBackendCosts(ctx context.Context, id string, from, to *time.Time) (*BackendCostSync, error) {
	sc, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(pr, authz.ModelGatewayManage); err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: pr.UserID}
	if err := s.requireBackendCostRecording(ctx, scope, id); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	start, end, err := domain.ReconcileDayRange(from, to, now)
	if err != nil {
		return nil, gatewayFieldErr(err)
	}
	out, err := s.syncBackendCosts(ctx, scope, id, start, end, now)
	if err != nil {
		return nil, err
	}
	if err := s.auditBackendCostSync(ctx, scope, id, out, start, end, nil); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *ModelGatewayService) requireBackendCostRecording(ctx context.Context, scope store.Scope, id string) error {
	return s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if _, err := loadGatewayProvider(ctx, q, scope.TenantID, id, false); err != nil {
			return err
		}
		raw, err := q.GetTenantSecurityPolicy(ctx, scope.TenantID)
		if err != nil {
			return err
		}
		policy, err := domain.ParseSecurityPolicy(raw)
		if err != nil {
			return err
		}
		if !policy.RecordBackendCost {
			return errBackendCostDisabled()
		}
		return nil
	})
}

// 调用方须已完成鉴权，scope 为连接所属租户。
func (s *ModelGatewayService) syncBackendCosts(ctx context.Context, scope store.Scope, id string, start, end, now time.Time) (*BackendCostSync, error) {
	since, until, backendUntil := reconcileWindow(start, end, now)
	var opts domain.ConnectionManagementOptions
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		p, err := loadGatewayProvider(ctx, q, scope.TenantID, id, false)
		if err != nil {
			return err
		}
		opts = providerManagementOptions(p)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	req := gateway.ManagementRequest{
		Op: domain.GatewayManageUsageReconcile, Since: &since, Until: &backendUntil,
		ReconcileQuotaPerUnit: opts.ReconcileQuotaPerUnit,
	}
	if opts.ReconcileScope == domain.ReconcileScopeCurrentToken {
		req.ReconcileScope = opts.ReconcileScope
	}
	call, err := s.externalCallAs(ctx, scope, req, id)
	if err != nil {
		return nil, err
	}
	out := &BackendCostSync{Result: call.res, From: start.Format(time.DateOnly), To: end.Format(time.DateOnly)}
	br := call.res.Reconciliation
	if !call.res.OK || br == nil {
		return out, nil
	}
	out.Unit, out.BackendTruncated = br.Unit, br.Truncated
	qpu := ""
	if opts.ReconcileQuotaPerUnit && br.Unit == modelgateway.UnitQuotaPoints {
		if _, ok := domain.ValidQuotaPerUnit(br.QuotaPerUnit); ok {
			qpu = br.QuotaPerUnit
		}
	}
	records := make(map[string]modelgateway.UsageRequest, len(br.Requests))
	traceIDs := make([]string, 0, len(br.Requests))
	for _, r := range br.Requests {
		if _, dup := records[r.RequestID]; dup || r.RequestID == "" {
			continue
		}
		records[r.RequestID] = r
		traceIDs = append(traceIDs, r.RequestID)
	}
	out.BackendRecords = len(traceIDs)
	err = s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		if len(traceIDs) > 0 {
			attempts, err := q.ListBackendCostAttempts(ctx, sqlc.ListBackendCostAttemptsParams{
				TenantID: scope.TenantID, ProviderID: id, TraceIds: traceIDs, Since: ts(since), Until: ts(until),
			})
			if err != nil {
				return fmt.Errorf("list attempts: %w", err)
			}
			done := make(map[string]bool, len(attempts))
			for _, a := range attempts {
				if done[a.BackendTraceID] {
					continue // two attempts reporting the same backend request: the first one carries the cost
				}
				done[a.BackendTraceID] = true
				if err := upsertBackendCost(ctx, q, scope.TenantID, id, a, records[a.BackendTraceID], br.Unit, qpu, now); err != nil {
					return err
				}
				out.Recorded++
			}
		}
		return q.TouchModelGatewayBackendCostsSynced(ctx, sqlc.TouchModelGatewayBackendCostsSyncedParams{
			TenantID: scope.TenantID, ID: id, SyncedAt: ts(now),
		})
	})
	if err != nil {
		return nil, fmt.Errorf("record backend costs: %w", err)
	}
	out.Unmatched = out.BackendRecords - out.Recorded
	return out, nil
}

func upsertBackendCost(ctx context.Context, q *sqlc.Queries, tenantID, providerID string, a sqlc.ListBackendCostAttemptsRow,
	r modelgateway.UsageRequest, unit, qpu string, now time.Time,
) error {
	var standard, actual string
	for _, c := range r.Costs {
		switch c.Basis {
		case modelgateway.CostBasisStandard:
			standard = c.Amount
		case modelgateway.CostBasisActual:
			actual = c.Amount
		}
	}
	amounts := domain.BackendCostFrom(unit, standard, actual, r.Quota, qpu)
	params := sqlc.UpsertLLMBackendCostParams{
		ID: ids.New(ids.LLMBackendCost), TenantID: tenantID, ProviderID: providerID, RequestID: a.RequestID, AttemptID: a.AttemptID,
		BackendTraceID: a.BackendTraceID, StartedAt: a.StartedAt, RawUnit: amounts.Unit, CostCurrency: optText(amounts.Currency),
		QuotaPerUnit: optText(amounts.QuotaPerUnit), SyncedAt: ts(now),
	}
	for _, f := range []struct {
		v   string
		dst *pgtype.Numeric
	}{{amounts.Actual, &params.ActualAmount}, {amounts.Standard, &params.StandardAmount}, {amounts.ActualUSD, &params.ActualUsd}} {
		if f.v == "" {
			continue
		}
		if err := f.dst.Scan(f.v); err != nil {
			return fmt.Errorf("backend cost amount: %w", err)
		}
	}
	switch {
	case a.FinalCostStatus.String == domain.LLMCostEstimated && a.FinalCostCurrency.String == "USD" && a.FinalCostAmount.Valid:
		params.EstimateAmount = a.FinalCostAmount
	case a.ReplacedCostStatus.String == domain.LLMCostEstimated && a.ReplacedCostCurrency.String == "USD" && a.ReplacedCostAmount.Valid:
		params.EstimateAmount = a.ReplacedCostAmount
	}
	return q.UpsertLLMBackendCost(ctx, params)
}

func (s *ModelGatewayService) auditBackendCostSync(ctx context.Context, scope store.Scope, id string, out *BackendCostSync, start, end time.Time, system *string) error {
	params := map[string]any{
		"capability": domain.GatewayManageUsageReconcile, "ok": out.Result.OK, "days": int(end.Sub(start).Hours()/24) + 1,
		"backend_records": out.BackendRecords, "recorded": out.Recorded, "unmatched": out.Unmatched, "backend_truncated": out.BackendTruncated,
	}
	if out.Result.ErrorClass != "" {
		params["error_class"] = out.Result.ErrorClass
	}
	entry := audit.Entry{Action: "syncModelGatewayProviderBackendCosts", ResourceType: "model_gateway_provider", ResourceID: id, Params: params}
	if system != nil {
		entry.TenantID, entry.ActorType, entry.ActorID = scope.TenantID, audit.ActorSystem, *system
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error { return s.audit.Record(ctx, q, entry) }); err != nil {
		return fmt.Errorf("model gateway: %w", err)
	}
	return nil
}

func (s *ModelGatewayService) recordBackendCostSyncFailureAndAudit(
	ctx context.Context, scope store.Scope, id string, now time.Time, failures int32,
	out *BackendCostSync, start, end time.Time, errClass string,
) error {
	nextAttempt := now.UTC().Add(backendCostRetryBackoff(s.backendCostInterval, failures))
	params := map[string]any{
		"capability": domain.GatewayManageUsageReconcile,
		"ok":         false,
		"days":       int(end.Sub(start).Hours()/24) + 1,
		"failures":   failures,
	}
	if out != nil {
		params["backend_records"] = out.BackendRecords
		params["recorded"] = out.Recorded
		params["unmatched"] = out.Unmatched
		params["backend_truncated"] = out.BackendTruncated
		if errClass == "" {
			errClass = out.Result.ErrorClass
		}
	}
	if errClass != "" {
		params["error_class"] = errClass
	}
	return s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := q.RecordModelGatewayBackendCostsFailure(ctx, sqlc.RecordModelGatewayBackendCostsFailureParams{
			TenantID:      scope.TenantID,
			ID:            id,
			AttemptedAt:   ts(now.UTC()),
			NextAttemptAt: ts(nextAttempt),
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID:     scope.TenantID,
			ActorType:    audit.ActorSystem,
			ActorID:      backendCostSyncActor,
			Action:       "syncModelGatewayProviderBackendCosts",
			ResourceType: "model_gateway_provider",
			ResourceID:   id,
			Params:       params,
			Result:       audit.ResultFailure,
		})
	})
}

func (s *ModelGatewayService) SweepBackendCosts(ctx context.Context, now time.Time) error {
	if s.backendCostInterval <= 0 || s.manager == nil {
		return nil
	}
	nowUTC := now.UTC()
	var due []sqlc.ListDueBackendCostProvidersRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		due, err = q.ListDueBackendCostProviders(ctx, sqlc.ListDueBackendCostProvidersParams{
			Now: ts(nowUTC), DueBefore: ts(nowUTC.Add(-s.backendCostInterval)), PageLimit: backendCostSyncBatch,
		})
		return err
	}); err != nil {
		return fmt.Errorf("list due backend cost sync: %w", err)
	}
	today := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
	start := today.AddDate(0, 0, -1)
	actor := backendCostSyncActor
	for _, d := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		scope := store.Scope{TenantID: d.TenantID}
		out, err := s.syncBackendCosts(ctx, scope, d.ID, start, today, nowUTC)
		if err != nil {
			if errs.From(err).Code != errs.CodeNotFound {
				if rerr := s.recordBackendCostSyncFailureAndAudit(ctx, scope, d.ID, nowUTC, d.BackendCostsConsecutiveFailures+1, nil, start, today, string(errs.From(err).Code)); rerr != nil {
					s.log().WarnContext(ctx, "record backend cost sync failure", "tenant_id", d.TenantID, "provider_id", d.ID, "error", rerr)
				}
				s.log().WarnContext(ctx, "backend cost sync failed", "tenant_id", d.TenantID, "provider_id", d.ID, "error", err)
			}
			continue
		}
		if !out.Result.OK || out.Result.Reconciliation == nil {
			if rerr := s.recordBackendCostSyncFailureAndAudit(ctx, scope, d.ID, nowUTC, d.BackendCostsConsecutiveFailures+1, out, start, today, out.Result.ErrorClass); rerr != nil {
				s.log().WarnContext(ctx, "record backend cost sync failure", "tenant_id", d.TenantID, "provider_id", d.ID, "error", rerr)
				continue
			}
		} else if err := s.auditBackendCostSync(ctx, scope, d.ID, out, start, today, &actor); err != nil {
			if errs.From(err).Code != errs.CodeNotFound {
				s.log().WarnContext(ctx, "audit backend cost sync failed", "tenant_id", d.TenantID, "provider_id", d.ID, "error", err)
			}
			continue
		}
		s.log().InfoContext(ctx, "backend cost sync", "tenant_id", d.TenantID, "provider_id", d.ID, "ok", out.Result.OK,
			"error_class", out.Result.ErrorClass, "recorded", out.Recorded, "unmatched", out.Unmatched)
	}
	return nil
}

type BackendCostItem struct {
	ProviderID, ProviderName, RequestID, AttemptID, BackendRequestID string
	StartedAt, SyncedAt                                              time.Time
	Unit, Currency, Actual, Standard, ActualUSD, QuotaPerUnit        string
	ReversedEstimateUSD                                              string
}

type BackendCostTotal struct {
	ProviderID, ProviderName, Unit                   string
	RecordCount                                      int64
	Actual, Standard, ActualUSD, ReversedEstimateUSD string
}

type BackendCostList struct {
	From, To      string
	Totals        []BackendCostTotal
	Items         []BackendCostItem
	NextPageToken string
}

type backendCostCursor struct {
	At time.Time `json:"t"`
	ID string    `json:"i"`
}

func (s *ModelGatewayService) ListBackendCosts(ctx context.Context, from, to *time.Time, providerID string, pageSize int, pageToken string) (*BackendCostList, error) {
	sc, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(pr, authz.ModelGatewayManage); err != nil {
		return nil, fmt.Errorf("backend costs: %w", err)
	}
	start, end, err := domain.BackendCostDayRange(from, to, s.now())
	if err != nil {
		return nil, gatewayFieldErr(err)
	}
	if pageSize <= 0 {
		pageSize = 50
	}
	if pageSize > 200 {
		pageSize = 200
	}
	var cursor *backendCostCursor
	if pageToken != "" {
		b, err := base64.RawURLEncoding.DecodeString(pageToken)
		cursor = &backendCostCursor{}
		if err != nil || json.Unmarshal(b, cursor) != nil || cursor.ID == "" {
			return nil, invalidArgument("page_token", errors.New("invalid page token"))
		}
	}
	out := &BackendCostList{From: start.Format(time.DateOnly), To: end.Format(time.DateOnly), Totals: []BackendCostTotal{}, Items: []BackendCostItem{}}
	since, until := start, end.AddDate(0, 0, 1)
	provider := pgtype.Text{String: providerID, Valid: providerID != ""}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: pr.UserID}, func(q *sqlc.Queries) error {
		params := sqlc.ListLLMBackendCostsParams{TenantID: sc.TenantID, Since: ts(since), Until: ts(until), ProviderID: provider, RowLimit: int32(pageSize + 1)} //nolint:gosec // ≤ 201
		if cursor != nil {
			params.CursorAt, params.CursorID = ts(cursor.At), pgtype.Text{String: cursor.ID, Valid: true}
		}
		rows, err := q.ListLLMBackendCosts(ctx, params)
		if err != nil {
			return err
		}
		if len(rows) > pageSize {
			last := rows[pageSize-1]
			b, _ := json.Marshal(backendCostCursor{At: last.StartedAt.Time.UTC(), ID: last.ID})
			out.NextPageToken, rows = base64.RawURLEncoding.EncodeToString(b), rows[:pageSize]
		}
		for _, r := range rows {
			out.Items = append(out.Items, BackendCostItem{
				ProviderID: r.ProviderID, ProviderName: r.ProviderName, RequestID: r.RequestID, AttemptID: r.AttemptID,
				BackendRequestID: r.BackendTraceID, StartedAt: r.StartedAt.Time.UTC(), SyncedAt: r.SyncedAt.Time.UTC(), Unit: r.RawUnit,
				Currency: r.CostCurrency.String, Actual: decimalString(r.ActualAmount), Standard: decimalString(r.StandardAmount),
				ActualUSD: decimalString(r.ActualUsd), QuotaPerUnit: r.QuotaPerUnit.String, ReversedEstimateUSD: decimalString(r.EstimateAmount),
			})
		}
		sums, err := q.SumLLMBackendCosts(ctx, sqlc.SumLLMBackendCostsParams{TenantID: sc.TenantID, Since: ts(since), Until: ts(until), ProviderID: provider})
		if err != nil {
			return err
		}
		for _, t := range sums {
			out.Totals = append(out.Totals, BackendCostTotal{
				ProviderID: t.ProviderID, ProviderName: t.ProviderName, Unit: t.RawUnit, RecordCount: t.RecordCount,
				Actual: decimalString(t.ActualAmount), Standard: decimalString(t.StandardAmount), ActualUSD: decimalString(t.ActualUsd),
				ReversedEstimateUSD: decimalString(t.EstimateAmount),
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("backend costs: %w", err)
	}
	return out, nil
}

func decimalString(n pgtype.Numeric) string {
	r, err := numericRat(n)
	if err != nil {
		return ""
	}
	return domain.FormatDecimal(new(big.Rat).Set(r), domain.LLMCostScale)
}
