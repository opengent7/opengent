package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// LLM 用量报表（M6 L 阶段 3，plan-model-gateway-plugins.md §5.4、§8、§11 第 5、7 项）的分组维度。day 按报表时区划分日期。
const (
	// LLMGroupMember 按请求所属成员汇总用量。
	LLMGroupMember = "member"
	// LLMGroupProject 按请求所属项目汇总用量。
	LLMGroupProject = "project"
	// LLMGroupProvider 按供应商连接汇总用量，不包含连接内的账户维度。
	LLMGroupProvider = "provider"
	// LLMGroupModel 按请求模型汇总用量，可能包含多个实际服务模型。
	LLMGroupModel = "model"
	// LLMGroupRouteGroup 按模型网关路由组汇总用量。
	LLMGroupRouteGroup = "route_group"
	// LLMGroupDay 按报表时区的自然日汇总用量。
	LLMGroupDay = "day"
)

var llmUsageGroups = []string{LLMGroupMember, LLMGroupProject, LLMGroupProvider, LLMGroupModel, LLMGroupRouteGroup, LLMGroupDay}

// LLMUsageMetrics 是一组 LLM 请求的合计。Token 来自报告了用量的请求（UsageReportedCount 条）与失败切换中被替换、报告了用量的
// 尝试，其余的 Token 未知。AttemptCount 是上游尝试数（失败切换的每次尝试都计），不影响请求数。
type LLMUsageMetrics struct {
	RequestCount, FailedCount, DeniedCount, AbortedCount int64
	AttemptCount                                         int64
	UsageReportedCount                                   int64
	InputTokens, OutputTokens                            int64
	CacheReadTokens, CacheWriteTokens                    int64
	WebSearchRequests                                    int64
	// LatencyMS 是耗时之和（平均值 = LatencyMS / RequestCount）。
	LatencyMS int64
}

func (m *LLMUsageMetrics) add(r sqlc.LLMUsageReportRow) {
	m.RequestCount += r.RequestCount
	m.FailedCount += r.FailedCount
	m.DeniedCount += r.DeniedCount
	m.AbortedCount += r.AbortedCount
	m.AttemptCount += r.AttemptCount
	m.UsageReportedCount += r.UsageReportedCount
	m.InputTokens += r.InputTokens
	m.OutputTokens += r.OutputTokens
	m.CacheReadTokens += r.CacheReadTokens
	m.CacheWriteTokens += r.CacheWriteTokens
	m.WebSearchRequests += r.WebSearchRequests
	m.LatencyMS += r.LatencyMs
}

// AvgLatencyMS 是平均耗时（毫秒）；没有请求时为 0。
func (m LLMUsageMetrics) AvgLatencyMS() float64 {
	if m.RequestCount == 0 {
		return 0
	}
	return float64(m.LatencyMS) / float64(m.RequestCount)
}

// LLMCostTotal 是一个币种的估算费用合计（内部估算，不是供应商账单）。
type LLMCostTotal struct {
	Currency string
	// Amount 是十进制金额（最多 domain.LLMCostScale 位小数）。
	Amount string
	// RequestCount 是有估算费用的请求数。
	RequestCount int64
}

// LLMCosts 是一组请求的美元费用，UnpricedRequestCount 是没有估算费用的请求（没有价格、没有报告
// 用量、缺少缓存价格或代换路径），它们的费用未知、不是 0。
type LLMCosts struct {
	Estimated            []LLMCostTotal
	UnpricedRequestCount int64
}

type costAcc struct {
	amounts  map[string]*big.Rat
	counts   map[string]int64
	unpriced int64
}

func (c *costAcc) add(r sqlc.LLMUsageReportRow) error {
	if !r.Estimated || r.CostCurrency == "" {
		c.unpriced += r.RequestCount
		return nil
	}
	amount, ok := new(big.Rat).SetString(r.CostAmount)
	if !ok {
		return fmt.Errorf("decode cost amount %q", r.CostAmount)
	}
	if c.amounts == nil {
		c.amounts, c.counts = map[string]*big.Rat{}, map[string]int64{}
	}
	if c.amounts[r.CostCurrency] == nil {
		c.amounts[r.CostCurrency] = new(big.Rat)
	}
	c.amounts[r.CostCurrency].Add(c.amounts[r.CostCurrency], amount)
	c.counts[r.CostCurrency] += r.RequestCount
	return nil
}

func (c *costAcc) costs() *LLMCosts {
	out := &LLMCosts{Estimated: []LLMCostTotal{}, UnpricedRequestCount: c.unpriced}
	currencies := make([]string, 0, len(c.amounts))
	for cur := range c.amounts {
		currencies = append(currencies, cur)
	}
	slices.Sort(currencies)
	for _, cur := range currencies {
		out.Estimated = append(out.Estimated, LLMCostTotal{
			Currency: cur, Amount: domain.FormatDecimal(c.amounts[cur], domain.LLMCostScale), RequestCount: c.counts[cur],
		})
	}
	return out
}

// LLMUsageReportRow 是报表的一行。模型分组时同时返回请求模型与服务模型。
type LLMUsageReportRow struct {
	Key, Label                  string
	RequestedModel, ServedModel string
	Metrics                     LLMUsageMetrics
	Cost                        *LLMCosts
}

// LLMUsageReport 是一份 LLM 用量报表。From、To 是按 TZ 划分的日期（含两端）。
type LLMUsageReport struct {
	GroupBy       string
	From, To      time.Time
	TZ            string
	CostVisible   bool
	Items         []LLMUsageReportRow
	Totals        LLMUsageMetrics
	TotalCost     *LLMCosts
	NextPageToken string
}

// LLMUsageReportInput 是报表的参数；From、To 为零时取默认（最近 30 天）。
type LLMUsageReportInput struct {
	GroupBy   string
	From, To  time.Time
	TZ        string
	ProjectID string
	PageSize  int
	PageToken string
}

// SetAudit 设置审计（导出报表写审计）。
func (s *LLMUsageService) SetAudit(a *audit.Recorder) { s.audit = a }

// llmView 是调用者能看到的范围：projects 非 nil 时只看这些项目，userID 非空时只看该成员。
type llmView struct {
	projects []string
	userID   string
	cost     bool
}

// llmUsageView 按 §11 第 5、7 项决定调用者的范围：租户管理员（含超级管理员）与审计员看全租户，项目管理员看所管理的项目；
// 成员只能经 self（/me）看自己的用量。所有可见范围都返回内部估算费用。不是租户成员时 404（由租户解析保证）。
func llmUsageView(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, p authz.Principal, self bool) (llmView, error) {
	switch {
	case self:
		if err := authz.CanTenant(p, authz.TenantRead); err != nil {
			return llmView{}, err
		}
		if projectID != "" {
			if err := projectVisible(ctx, q, tenantID, projectID, p); err != nil {
				return llmView{}, err
			}
		}
		return llmView{userID: p.UserID, cost: true}, nil
	case authz.CanTenant(p, authz.ModelUsageRead) == nil:
		if projectID != "" {
			if err := projectExists(ctx, q, tenantID, projectID); err != nil {
				return llmView{}, err
			}
		}
		return llmView{cost: true}, nil
	}
	roles, err := q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: tenantID, UserID: p.UserID})
	if err != nil {
		return llmView{}, err
	}
	projects := []string{}
	for _, r := range roles {
		if authz.CanProject(p, r.Role, authz.ProjectReadModelUsage) == nil {
			projects = append(projects, r.ProjectID)
		}
	}
	if projectID != "" {
		if err := projectVisible(ctx, q, tenantID, projectID, p); err != nil {
			return llmView{}, err
		}
		if !slices.Contains(projects, projectID) {
			return llmView{}, authz.CanTenant(p, authz.ModelUsageRead)
		}
	}
	if len(projects) == 0 {
		return llmView{}, authz.CanTenant(p, authz.ModelUsageRead)
	}
	return llmView{projects: projects, cost: true}, nil
}

// projectExists 校验项目属于当前租户（不存在时 404）。用于能看全租户用量的角色（审计员不是项目成员，也能按项目筛选）。
func projectExists(ctx context.Context, q *sqlc.Queries, tenantID, projectID string) error {
	if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID}); errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("project")
	} else if err != nil {
		return err
	}
	return nil
}

// Report 返回 LLM 用量报表：按成员、项目、供应商（连接）、模型、路由组或日期汇总一段日期内的小时汇总（最近一小时可能
// 尚未汇总）。范围见 llmUsageView。不含账户维度与外部账户标识。
func (s *LLMUsageService) Report(ctx context.Context, in LLMUsageReportInput, now time.Time) (*LLMUsageReport, error) {
	return s.report(ctx, in, now, false)
}

// MyUsage 返回调用者本人在当前租户的 LLM 用量（按日期），包含内部估算费用。
func (s *LLMUsageService) MyUsage(ctx context.Context, in LLMUsageReportInput, now time.Time) (*LLMUsageReport, error) {
	in.GroupBy = LLMGroupDay
	return s.report(ctx, in, now, true)
}

func (s *LLMUsageService) report(ctx context.Context, in LLMUsageReportInput, now time.Time, self bool) (*LLMUsageReport, error) {
	if !slices.Contains(llmUsageGroups, in.GroupBy) {
		return nil, invalidArgument("group_by", errors.New("group_by must be member, project, provider, model, route_group or day"))
	}
	win, err := newReportWindow(in.From, in.To, in.TZ, now)
	if err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	out := &LLMUsageReport{GroupBy: in.GroupBy, From: win.From, To: win.To, TZ: win.Loc.String()}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		v, err := llmUsageView(ctx, q, sc.TenantID, in.ProjectID, p, self)
		if err != nil {
			return err
		}
		out.CostVisible = v.cost
		rows, err := q.LLMUsageReport(ctx, sqlc.LLMUsageReportParams{
			GroupBy: in.GroupBy, Tz: win.Loc.String(), TenantID: sc.TenantID, Since: ts(win.Since), Until: ts(win.Until),
			ProjectID: optText(in.ProjectID), ProjectIds: v.projects, UserID: optText(v.userID),
		})
		if err != nil {
			return err
		}
		byKey := map[string]*LLMUsageReportRow{}
		costs := map[string]*costAcc{}
		var keys []string
		var total costAcc
		for _, r := range rows {
			row, ok := byKey[r.Key]
			if !ok {
				row = &LLMUsageReportRow{Key: r.Key, Label: r.Key}
				if in.GroupBy == LLMGroupModel {
					row.RequestedModel, row.ServedModel = r.RequestedModel, r.ServedModel
				}
				byKey[r.Key], costs[r.Key] = row, &costAcc{}
				keys = append(keys, r.Key)
			}
			if in.GroupBy == LLMGroupModel && row.ServedModel != r.ServedModel {
				// 空值也可能表示未知或多个服务模型，后续记录不能把它恢复成单一模型。
				row.ServedModel = ""
			}
			row.Metrics.add(r)
			out.Totals.add(r)
			if err := costs[r.Key].add(r); err != nil {
				return err
			}
			if err := total.add(r); err != nil {
				return err
			}
		}
		if in.GroupBy == LLMGroupDay {
			// 没有请求的日期也列出（全为 0），便于画趋势图。
			for d := win.From; !d.After(win.To); d = d.AddDate(0, 0, 1) {
				k := d.Format(time.DateOnly)
				if _, ok := byKey[k]; !ok {
					byKey[k], costs[k] = &LLMUsageReportRow{Key: k, Label: k}, &costAcc{}
					keys = append(keys, k)
				}
			}
		}
		labels, err := llmUsageLabels(ctx, q, sc.TenantID, in.GroupBy, keys)
		if err != nil {
			return err
		}
		for _, k := range keys {
			row := byKey[k]
			if l, ok := labels[k]; ok && l != "" {
				row.Label = l
			}
			if v.cost {
				row.Cost = costs[k].costs()
			}
			out.Items = append(out.Items, *row)
		}
		if v.cost {
			out.TotalCost = total.costs()
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("llm usage report: %w", err)
	}
	sort.SliceStable(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		if in.GroupBy == LLMGroupDay {
			return a.Key < b.Key
		}
		if a.Metrics.RequestCount != b.Metrics.RequestCount {
			return a.Metrics.RequestCount > b.Metrics.RequestCount
		}
		return a.Key < b.Key
	})
	if in.PageSize > 0 || in.PageToken != "" {
		items, next, err := paginateLLMRows(out.Items, in.GroupBy, in.PageSize, in.PageToken)
		if err != nil {
			return nil, err
		}
		out.Items, out.NextPageToken = items, next
	}
	return out, nil
}

// paginateLLMRows 对已排序的报表行分页。游标是上一页最后一行的排序键：按日期分组时是日期（升序），其他分组是请求数（降序）
// 加分组键（升序）。
func paginateLLMRows(items []LLMUsageReportRow, groupBy string, requested int, token string) ([]LLMUsageReportRow, string, error) {
	if groupBy == LLMGroupDay {
		return pageReportRows(items, requested, token,
			func(r LLMUsageReportRow) pagination.Cursor { return pagination.Cursor{ID: r.Key} },
			func(r LLMUsageReportRow, c pagination.Cursor) (bool, error) { return r.Key > c.ID, nil })
	}
	return pageReportRows(items, requested, token,
		func(r LLMUsageReportRow) pagination.Cursor {
			return pagination.Cursor{CreatedAt: strconv.FormatInt(r.Metrics.RequestCount, 10), ID: r.Key}
		},
		func(r LLMUsageReportRow, c pagination.Cursor) (bool, error) {
			n, err := strconv.ParseInt(c.CreatedAt, 10, 64)
			if err != nil {
				return false, err
			}
			return r.Metrics.RequestCount < n || (r.Metrics.RequestCount == n && r.Key > c.ID), nil
		})
}

// ExportCSV 返回报表的 CSV（第一行是表头）并写审计。不导出账户维度与外部账户标识；能看费用时每个出现的币种一列
// `estimated_cost_<币种>`，另有 `unpriced_request_count`。
func (s *LLMUsageService) ExportCSV(ctx context.Context, in LLMUsageReportInput, now time.Time) ([]byte, *LLMUsageReport, error) {
	r, err := s.Report(ctx, in, now)
	if err != nil {
		return nil, nil, err
	}
	var currencies []string
	if r.CostVisible && r.TotalCost != nil {
		for _, c := range r.TotalCost.Estimated {
			currencies = append(currencies, c.Currency)
		}
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	n := func(v int64) string { return strconv.FormatInt(v, 10) }
	header := []string{
		r.GroupBy, "label", "request_count", "failed_count", "denied_count", "aborted_count", "usage_reported_count",
		"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "avg_latency_ms", "attempt_count",
	}
	if r.GroupBy == LLMGroupModel {
		header = append([]string{r.GroupBy, "label", "requested_model", "served_model"}, header[2:]...)
	}
	if r.CostVisible {
		for _, c := range currencies {
			header = append(header, "estimated_cost_"+c)
		}
		header = append(header, "unpriced_request_count")
	}
	if err := w.Write(header); err != nil {
		return nil, nil, fmt.Errorf("write llm usage csv header: %w", err)
	}
	for _, row := range r.Items {
		m := row.Metrics
		line := []string{
			csvSafe(row.Key), csvSafe(row.Label), n(m.RequestCount), n(m.FailedCount), n(m.DeniedCount), n(m.AbortedCount),
			n(m.UsageReportedCount), n(m.InputTokens), n(m.OutputTokens), n(m.CacheReadTokens), n(m.CacheWriteTokens),
			strconv.FormatFloat(m.AvgLatencyMS(), 'f', 1, 64), n(m.AttemptCount),
		}
		if r.GroupBy == LLMGroupModel {
			line = append([]string{csvSafe(row.Key), csvSafe(row.Label), csvSafe(row.RequestedModel), csvSafe(row.ServedModel)}, line[2:]...)
		}
		if r.CostVisible && row.Cost != nil {
			for _, cur := range currencies {
				amount := ""
				for _, c := range row.Cost.Estimated {
					if c.Currency == cur {
						amount = c.Amount
					}
				}
				line = append(line, amount)
			}
			line = append(line, n(row.Cost.UnpricedRequestCount))
		}
		if err := w.Write(line); err != nil {
			return nil, nil, fmt.Errorf("write llm usage csv row: %w", err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, nil, fmt.Errorf("flush llm usage csv: %w", err)
	}
	if s.audit != nil {
		sc, p, err := scopeAndPrincipal(ctx)
		if err != nil {
			return nil, nil, err
		}
		if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
			return s.audit.Record(ctx, q, audit.Entry{
				Action: "exportLlmUsageReport", ResourceType: "tenant", ResourceID: sc.TenantID,
				Params: map[string]any{
					"group_by": r.GroupBy, "from": r.From.Format(time.DateOnly), "to": r.To.Format(time.DateOnly),
					"tz": r.TZ, "project_id": in.ProjectID, "rows": len(r.Items), "cost_included": r.CostVisible,
				},
			})
		}); err != nil {
			return nil, nil, fmt.Errorf("audit llm usage export: %w", err)
		}
	}
	return buf.Bytes(), r, nil
}

// llmUsageLabels 查询分组键的显示名：成员（名字 <邮箱>）、项目名、供应商 / 连接名、路由组名（slug）。模型与日期的键就是
// 显示名；已删除的对象没有显示名（调用方显示 ID）；空键（未路由、没有供应商）保持为空。
func llmUsageLabels(ctx context.Context, q *sqlc.Queries, tenantID, group string, keys []string) (map[string]string, error) {
	switch group {
	case LLMGroupMember, LLMGroupProject:
		return usageLabels(ctx, q, tenantID, group, keys)
	}
	out := map[string]string{}
	if len(keys) == 0 {
		return out, nil
	}
	switch group {
	case LLMGroupProvider:
		rows, err := q.LLMUsageProviderLabels(ctx, sqlc.LLMUsageProviderLabelsParams{TenantID: tenantID, Ids: keys})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.ID] = r.Name
		}
	case LLMGroupRouteGroup:
		rows, err := q.LLMUsageRouteGroupLabels(ctx, sqlc.LLMUsageRouteGroupLabelsParams{TenantID: tenantID, Ids: keys})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.ID] = r.Name + " (" + r.ModelSlug + ")"
		}
	}
	return out, nil
}
