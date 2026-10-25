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

// 外部后端上报的实际费用（`用户待确认下.md` 第 202 项）：租户安全策略 record_backend_cost 开启后，租户管理员同步（或部署配置
// model_gateway.backend_cost_sync_interval 大于 0 时的周期同步）经 Gateway 读取后端的逐条请求记录（与对账报告相同的 usage.reconcile），
// 按后端请求 ID 对上本租户这个连接的尝试，写成单独的费用口径（llm_backend_costs，cost_source = backend）。不写入后端，不改变
// llm_usage_events、小时汇总与成员可见的数字；报表只对租户管理员。

// backendCostSyncActor 是周期同步写审计时的系统主体。
const backendCostSyncActor = "backend-cost-sync"

// backendCostSyncBatch 是一次周期任务最多同步的连接数；没处理到的在下一个周期继续（按上次同步时间排序）。
const backendCostSyncBatch = 20

// BackendCostSync 是一次同步的结果：Result 是 Gateway 读取的结果（失败时只有分类）。
type BackendCostSync struct {
	Result gateway.ManagementResult
	// From / To 是同步的 UTC 日期（含两端）。
	From, To string
	// Unit 是后端金额的单位（读取成功时）。
	Unit string
	// BackendRecords 是读到的后端记录数（按后端请求 ID 去重）；Recorded 是对上尝试并写入的条数；Unmatched 是没有对上的条数。
	BackendRecords, Recorded, Unmatched int
	BackendTruncated                    bool
}

// WithBackendCostSync 设置后端费用周期同步的间隔（应用组装时注入；0 表示不做周期同步，只能由租户管理员手动同步）。
func (s *ModelGatewayService) WithBackendCostSync(interval time.Duration) *ModelGatewayService {
	s.backendCostInterval = interval
	return s
}

// BackendCostSyncEnabled 报告部署是否开启了后端费用的周期同步（River 周期任务只在开启时注册）。
func (s *ModelGatewayService) BackendCostSyncEnabled() bool { return s.backendCostInterval > 0 }

// errBackendCostDisabled 是租户安全策略没有开启 record_backend_cost 时的同步错误。
func errBackendCostDisabled() error {
	return errs.New(errs.CodeInvalidState, "recording backend costs is turned off in the tenant security policy").
		WithDetails(map[string]any{"reason": "record_backend_cost_disabled"})
}

// SyncBackendCosts 同步连接在日期范围内的后端实际费用（`POST …:sync-backend-costs`，租户管理员）：日期按 domain.ReconcileDayRange 校验
// 与补全；租户策略没有开启 record_backend_cost 时 INVALID_STATE；能力 usage.reconcile 对连接不可用时不调用 Gateway，结果只有分类。
// 写审计（只有能力、分类、天数与计数）。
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

// requireBackendCostRecording 确认连接属于本租户（否则 NOT_FOUND）且租户安全策略开启了 record_backend_cost。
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

// syncBackendCosts 读取后端在 [start, end] 的请求记录并写入对上的后端费用（调用方已授权，scope 是连接的租户）。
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

// upsertBackendCost 写入（或更新）一条后端费用；被冲销的目录估算取该尝试的估算（只有 estimated 的美元估算）。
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

// SweepBackendCosts 周期同步到期连接的后端费用（River 周期任务，只在部署配置 model_gateway.backend_cost_sync_interval 大于 0 时注册）：
// 租户安全策略开启了 record_backend_cost 的租户中、申请了管理级别的 New API / Sub2API 外部连接，距上次同步已满间隔时同步昨天与今天
// （UTC）。单个连接失败只记录日志。部署没有开启模型网关时什么也不做。
func (s *ModelGatewayService) SweepBackendCosts(ctx context.Context, now time.Time) error {
	if s.backendCostInterval <= 0 || s.manager == nil {
		return nil
	}
	var due []sqlc.ListDueBackendCostProvidersRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		due, err = q.ListDueBackendCostProviders(ctx, sqlc.ListDueBackendCostProvidersParams{
			DueBefore: ts(now.Add(-s.backendCostInterval).UTC()), PageLimit: backendCostSyncBatch,
		})
		return err
	}); err != nil {
		return fmt.Errorf("list due backend cost sync: %w", err)
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	start := today.AddDate(0, 0, -1)
	actor := backendCostSyncActor
	for _, d := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		scope := store.Scope{TenantID: d.TenantID}
		out, err := s.syncBackendCosts(ctx, scope, d.ID, start, today, now.UTC())
		if err == nil {
			err = s.auditBackendCostSync(ctx, scope, d.ID, out, start, today, &actor)
		}
		if err != nil {
			if errs.From(err).Code != errs.CodeNotFound {
				s.log().WarnContext(ctx, "backend cost sync failed", "tenant_id", d.TenantID, "provider_id", d.ID, "error", err)
			}
			continue
		}
		s.log().InfoContext(ctx, "backend cost sync", "tenant_id", d.TenantID, "provider_id", d.ID, "ok", out.Result.OK,
			"error_class", out.Result.ErrorClass, "recorded", out.Recorded, "unmatched", out.Unmatched)
	}
	return nil
}

// ---------- 报表 ----------

// BackendCostItem 是报表中的一条后端费用（金额为十进制字符串，空表示没有）。
type BackendCostItem struct {
	ProviderID, ProviderName, RequestID, AttemptID, BackendRequestID string
	StartedAt, SyncedAt                                              time.Time
	Unit, Currency, Actual, Standard, ActualUSD, QuotaPerUnit        string
	// ReversedEstimateUSD 是被冲销的目录估算（美元）；为空表示该尝试没有估算。
	ReversedEstimateUSD string
}

// BackendCostTotal 是报表按连接与原始单位的合计。
type BackendCostTotal struct {
	ProviderID, ProviderName, Unit                   string
	RecordCount                                      int64
	Actual, Standard, ActualUSD, ReversedEstimateUSD string
}

// BackendCostList 是报表的一页。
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

// ListBackendCosts 列出记录的后端费用（`GET /usage/llm/backend-costs`）：只有租户管理员（authz.ModelGatewayManage）；日期按
// domain.BackendCostDayRange；按尝试开始时间倒序游标分页，合计按筛选范围全量计算。只读，不写审计（与其他用量报表相同）。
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

// decimalString 格式化金额（最多 LLMCostScale 位小数、去掉末尾的 0）；空值或非有限数为空串。
func decimalString(n pgtype.Numeric) string {
	r, err := numericRat(n)
	if err != nil {
		return ""
	}
	return domain.FormatDecimal(new(big.Rat).Set(r), domain.LLMCostScale)
}
