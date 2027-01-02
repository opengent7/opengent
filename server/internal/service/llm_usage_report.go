package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	LLMGroupMember     = "member"
	LLMGroupProject    = "project"
	LLMGroupProvider   = "provider"
	LLMGroupModel      = "model"
	LLMGroupRouteGroup = "route_group"
	LLMGroupDay        = "day"
	LLMGroupHour       = "hour"
)

const (
	LLMGranularityDay  = "day"
	LLMGranularityHour = "hour"
	maxHourlySpanDays  = 14
)

var llmUsageGroups = []string{LLMGroupMember, LLMGroupProject, LLMGroupProvider, LLMGroupModel, LLMGroupRouteGroup, LLMGroupDay}

type LLMUsageMetrics struct {
	RequestCount, FailedCount, DeniedCount, AbortedCount int64
	AttemptCount                                         int64
	UsageReportedCount                                   int64
	InputTokens, OutputTokens                            int64
	CacheReadTokens, CacheWriteTokens                    int64
	CacheWrite1hTokens, ReasoningTokens                  int64
	WebSearchRequests                                    int64
	LatencyMS                                            int64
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
	m.CacheWrite1hTokens += r.CacheWrite1hTokens
	m.ReasoningTokens += r.ReasoningTokens
	m.WebSearchRequests += r.WebSearchRequests
	m.LatencyMS += r.LatencyMs
}

func (m LLMUsageMetrics) AvgLatencyMS() float64 {
	if m.RequestCount == 0 {
		return 0
	}
	return float64(m.LatencyMS) / float64(m.RequestCount)
}

type LLMCostTotal struct {
	Currency     string
	Amount       string
	RequestCount int64
}

type LLMCosts struct {
	Estimated                []LLMCostTotal
	UnpricedRequestCount     int64
	SubscriptionRequestCount int64
}

type costAcc struct {
	amounts      map[string]*big.Rat
	counts       map[string]int64
	unpriced     int64
	subscription int64
}

func (c *costAcc) add(r sqlc.LLMUsageReportRow) error {
	if r.Subscription {
		c.subscription += r.RequestCount
		return nil
	}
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
	out := &LLMCosts{
		Estimated:                []LLMCostTotal{},
		UnpricedRequestCount:     c.unpriced,
		SubscriptionRequestCount: c.subscription,
	}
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

type LLMUsageReportRow struct {
	Key, Label                  string
	RequestedModel, ServedModel string
	Metrics                     LLMUsageMetrics
	Cost                        *LLMCosts
}

type LLMUsageHourRow struct {
	Hour    time.Time
	Metrics LLMUsageMetrics
	Cost    *LLMCosts
}

type LLMUsageReport struct {
	GroupBy       string
	From, To      time.Time
	TZ            string
	CostVisible   bool
	Items         []LLMUsageReportRow
	Hourly        []LLMUsageHourRow
	Totals        LLMUsageMetrics
	TotalCost     *LLMCosts
	NextPageToken string
}

type LLMUsageReportInput struct {
	GroupBy     string
	Granularity string
	From, To    time.Time
	TZ          string
	ProjectID   string
	PageSize    int
	PageToken   string
}

func (s *LLMUsageService) SetAudit(a *audit.Recorder) { s.audit = a }

type llmView struct {
	projects []string
	userID   string
	cost     bool
}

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

func projectExists(ctx context.Context, q *sqlc.Queries, tenantID, projectID string) error {
	if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID}); err != nil {
		return notFoundOr(err, "project")
	}
	return nil
}

func (s *LLMUsageService) Report(ctx context.Context, in LLMUsageReportInput, now time.Time) (*LLMUsageReport, error) {
	return s.report(ctx, in, now, false)
}

func (s *LLMUsageService) MyUsage(ctx context.Context, in LLMUsageReportInput, now time.Time) (*LLMUsageReport, error) {
	in.GroupBy = LLMGroupDay
	return s.report(ctx, in, now, true)
}

func llmUsageGroupNeedsLabels(groupBy string) bool {
	switch groupBy {
	case LLMGroupMember, LLMGroupProject, LLMGroupProvider, LLMGroupRouteGroup:
		return true
	default:
		return false
	}
}

func (s *LLMUsageService) resolveReportView(
	ctx context.Context, readScope store.Scope, tenantID, projectID string, p authz.Principal, self bool,
) (llmView, error) {
	switch {
	case self:
		if err := authz.CanTenant(p, authz.TenantRead); err != nil {
			return llmView{}, err
		}
		if projectID == "" {
			return llmView{userID: p.UserID, cost: true}, nil
		}
	case authz.CanTenant(p, authz.ModelUsageRead) == nil:
		if projectID == "" {
			return llmView{cost: true}, nil
		}
		var v llmView
		err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			var err error
			v, err = llmUsageView(ctx, q, tenantID, projectID, p, false)
			return err
		})
		return v, err
	case projectID == "":
		var v llmView
		err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			var err error
			v, err = llmUsageView(ctx, q, tenantID, "", p, false)
			return err
		})
		return v, err
	}
	var v llmView
	err := s.store.WithScope(ctx, readScope, func(q *sqlc.Queries) error {
		var err error
		v, err = llmUsageView(ctx, q, tenantID, projectID, p, self)
		return err
	})
	return v, err
}

func buildLLMUsageHourly(hrows []sqlc.LLMUsageReportRow, win reportWindow, now time.Time, costVisible bool) ([]LLMUsageHourRow, error) {
	hByKey := map[string]*LLMUsageHourRow{}
	hCosts := map[string]*costAcc{}
	for _, r := range hrows {
		t, err := time.Parse(time.RFC3339, r.Key)
		if err != nil {
			continue
		}
		row, ok := hByKey[r.Key]
		if !ok {
			row = &LLMUsageHourRow{Hour: t.UTC()}
			hByKey[r.Key], hCosts[r.Key] = row, &costAcc{}
		}
		row.Metrics.add(r)
		if err := hCosts[r.Key].add(r); err != nil {
			return nil, err
		}
	}
	sinceH, untilH := alignedUTCHourBounds(win.Since, win.Until, now)
	hourly := make([]LLMUsageHourRow, 0, max(int(untilH.Sub(sinceH)/time.Hour), 0))
	for h := sinceH; h.Before(untilH); h = h.Add(time.Hour) {
		k := h.Format(time.RFC3339)
		if row, ok := hByKey[k]; ok {
			if costVisible {
				row.Cost = hCosts[k].costs()
			}
			hourly = append(hourly, *row)
		} else {
			empty := LLMUsageHourRow{Hour: h}
			if costVisible {
				empty.Cost = (&costAcc{}).costs()
			}
			hourly = append(hourly, empty)
		}
	}
	return hourly, nil
}

func (s *LLMUsageService) report(ctx context.Context, in LLMUsageReportInput, now time.Time, self bool) (*LLMUsageReport, error) {
	if !slices.Contains(llmUsageGroups, in.GroupBy) {
		return nil, invalidArgument("group_by", errors.New("group_by must be member, project, provider, model, route_group or day"))
	}
	if in.Granularity != "" && in.Granularity != LLMGranularityDay && in.Granularity != LLMGranularityHour {
		return nil, invalidArgument("granularity", errors.New("granularity must be day or hour"))
	}
	win, err := newReportWindow(in.From, in.To, in.TZ, now)
	if err != nil {
		return nil, err
	}
	if in.Granularity == LLMGranularityHour {
		days := int(win.To.Sub(win.From)/(24*time.Hour)) + 1
		if days > maxHourlySpanDays {
			return nil, invalidArgument("granularity", fmt.Errorf("hourly granularity supports at most %d days", maxHourlySpanDays))
		}
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	v, err := s.resolveReportView(ctx, readScope, sc.TenantID, in.ProjectID, p, self)
	if err != nil {
		return nil, fmt.Errorf("llm usage report: %w", err)
	}

	out := &LLMUsageReport{GroupBy: in.GroupBy, From: win.From, To: win.To, TZ: win.Loc.String(), CostVisible: v.cost}
	mainParams := sqlc.LLMUsageReportParams{
		GroupBy: in.GroupBy, Tz: win.Loc.String(), TenantID: sc.TenantID, Since: ts(win.Since), Until: ts(win.Until),
		ProjectID: optText(in.ProjectID), ProjectIds: v.projects, UserID: optText(v.userID),
	}
	hourlyParams := sqlc.LLMUsageReportParams{
		GroupBy: LLMGroupHour, Tz: win.Loc.String(), TenantID: sc.TenantID, Since: ts(win.Since), Until: ts(win.Until),
		ProjectID: optText(in.ProjectID), ProjectIds: v.projects, UserID: optText(v.userID),
	}

	var (
		mainRows []sqlc.LLMUsageReportRow
		items    []LLMUsageReportRow
		total    costAcc
		labels   map[string]string
		hrows    []sqlc.LLMUsageReportRow
	)
	decodeMain := func(rows []sqlc.LLMUsageReportRow) error {
		mainRows = rows
		byKey := make(map[string]int, len(rows))
		items = nil
		if len(rows) > 0 {
			items = make([]LLMUsageReportRow, 0, len(rows))
		}
		total = costAcc{}
		out.Totals = LLMUsageMetrics{}
		for _, r := range rows {
			idx, ok := byKey[r.Key]
			if !ok {
				idx = len(items)
				byKey[r.Key] = idx
				row := LLMUsageReportRow{Key: r.Key, Label: r.Key}
				if in.GroupBy == LLMGroupModel {
					row.RequestedModel, row.ServedModel = r.RequestedModel, r.ServedModel
				}
				items = append(items, row)
			}
			row := &items[idx]
			if in.GroupBy == LLMGroupModel && row.ServedModel != r.ServedModel {
				row.ServedModel = ""
			}
			row.Metrics.add(r)
			out.Totals.add(r)
			if err := total.add(r); err != nil {
				return err
			}
		}
		if in.GroupBy == LLMGroupDay {
			for d := win.From; !d.After(win.To); d = d.AddDate(0, 0, 1) {
				k := d.Format(time.DateOnly)
				if _, ok := byKey[k]; !ok {
					byKey[k] = len(items)
					items = append(items, LLMUsageReportRow{Key: k, Label: k})
				}
			}
		}
		return nil
	}

	sortAndPage := func() error {
		if len(items) > 0 {
			sort.SliceStable(items, func(i, j int) bool {
				a, b := items[i], items[j]
				if in.GroupBy == LLMGroupDay {
					return a.Key < b.Key
				}
				if a.Metrics.RequestCount != b.Metrics.RequestCount {
					return a.Metrics.RequestCount > b.Metrics.RequestCount
				}
				return a.Key < b.Key
			})
		}
		out.Items = items
		if in.PageSize > 0 || in.PageToken != "" {
			paged, next, err := paginateLLMRows(out.Items, in.GroupBy, in.PageSize, in.PageToken)
			if err != nil {
				return err
			}
			out.Items, out.NextPageToken = paged, next
		}
		return nil
	}

	needLabels := llmUsageGroupNeedsLabels(in.GroupBy)
	wantHourly := in.Granularity == LLMGranularityHour

	if wantHourly && !needLabels {
		aggScope := readScope
		aggScope.RepeatableRead = true
		err = withScopeReadBatch(ctx, s.store, aggScope,
			func(q *sqlc.Queries) error {
				rows, err := q.LLMUsageReport(ctx, mainParams)
				if err != nil {
					return err
				}
				return decodeMain(rows)
			},
			func(q *sqlc.Queries) error {
				var err error
				hrows, err = q.LLMUsageReport(ctx, hourlyParams)
				return err
			},
		)
		if err != nil {
			return nil, fmt.Errorf("llm usage report: %w", err)
		}
		if err := sortAndPage(); err != nil {
			return nil, err
		}
	} else {
		if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			rows, err := q.LLMUsageReport(ctx, mainParams)
			if err != nil {
				return err
			}
			return decodeMain(rows)
		}); err != nil {
			return nil, fmt.Errorf("llm usage report: %w", err)
		}
		if err := sortAndPage(); err != nil {
			return nil, err
		}

		var stage2Steps []func(q *sqlc.Queries) error
		if needLabels && len(out.Items) > 0 {
			pageKeys := make([]string, len(out.Items))
			for i := range out.Items {
				pageKeys[i] = out.Items[i].Key
			}
			stage2Steps = append(stage2Steps, func(q *sqlc.Queries) error {
				var err error
				labels, err = llmUsageLabels(ctx, q, sc.TenantID, in.GroupBy, pageKeys)
				return err
			})
		}
		if wantHourly {
			stage2Steps = append(stage2Steps, func(q *sqlc.Queries) error {
				var err error
				hrows, err = q.LLMUsageReport(ctx, hourlyParams)
				return err
			})
		}
		if len(stage2Steps) > 0 {
			if err := withScopeReadBatch(ctx, s.store, readScope, stage2Steps...); err != nil {
				return nil, fmt.Errorf("llm usage report: %w", err)
			}
		}
	}

	if len(labels) > 0 {
		for i := range out.Items {
			if l, ok := labels[out.Items[i].Key]; ok && l != "" {
				out.Items[i].Label = l
			}
		}
	}
	if v.cost {
		if len(out.Items) > 0 {
			pageIdx := make(map[string]int, len(out.Items))
			for i := range out.Items {
				pageIdx[out.Items[i].Key] = i
			}
			pageCosts := make([]costAcc, len(out.Items))
			for _, r := range mainRows {
				if idx, ok := pageIdx[r.Key]; ok {
					if err := pageCosts[idx].add(r); err != nil {
						return nil, fmt.Errorf("llm usage report: %w", err)
					}
				}
			}
			for i := range out.Items {
				out.Items[i].Cost = pageCosts[i].costs()
			}
		}
		out.TotalCost = total.costs()
	}
	if wantHourly {
		hourly, err := buildLLMUsageHourly(hrows, win, now, v.cost)
		if err != nil {
			return nil, fmt.Errorf("llm usage report: %w", err)
		}
		out.Hourly = hourly
	}
	return out, nil
}

func alignedUTCHourBounds(since, until, now time.Time) (time.Time, time.Time) {
	ceilHour := func(t time.Time) time.Time {
		u := t.UTC()
		h := u.Truncate(time.Hour)
		if h.Before(u) {
			return h.Add(time.Hour)
		}
		return h
	}
	sinceH := ceilHour(since)
	untilH := ceilHour(until)
	capH := now.UTC().Truncate(time.Hour).Add(time.Hour)
	if untilH.After(capH) {
		untilH = capH
	}
	return sinceH, untilH
}

type llmReportCursor struct {
	requestCount int64
	key          string
}

func paginateLLMRows(items []LLMUsageReportRow, groupBy string, requested int, token string) ([]LLMUsageReportRow, string, error) {
	if groupBy == LLMGroupDay {
		return pageReportRows(items, requested, token, false,
			func(r LLMUsageReportRow) pagination.Cursor { return pagination.Cursor{ID: r.Key} },
			func(c pagination.Cursor) (string, error) { return c.ID, nil },
			func(r LLMUsageReportRow, id string) bool { return r.Key > id })
	}
	return pageReportRows(items, requested, token, false,
		func(r LLMUsageReportRow) pagination.Cursor {
			return pagination.Cursor{CreatedAt: strconv.FormatInt(r.Metrics.RequestCount, 10), ID: r.Key}
		},
		func(c pagination.Cursor) (llmReportCursor, error) {
			n, err := strconv.ParseInt(c.CreatedAt, 10, 64)
			if err != nil {
				return llmReportCursor{}, err
			}
			return llmReportCursor{requestCount: n, key: c.ID}, nil
		},
		func(r LLMUsageReportRow, c llmReportCursor) bool {
			return r.Metrics.RequestCount < c.requestCount || (r.Metrics.RequestCount == c.requestCount && r.Key > c.key)
		})
}

func llmUsageCSVHeader(groupBy string, costVisible bool, currencies []string) []string {
	header := []string{
		groupBy, "label", "request_count", "failed_count", "denied_count", "aborted_count", "usage_reported_count",
		"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "cache_write_1h_tokens", "reasoning_tokens", "avg_latency_ms", "attempt_count",
	}
	if groupBy == LLMGroupModel {
		header = append([]string{groupBy, "label", "requested_model", "served_model"}, header[2:]...)
	}
	if costVisible {
		for _, c := range currencies {
			header = append(header, "estimated_cost_"+c)
		}
		header = append(header, "unpriced_request_count", "subscription_request_count")
	}
	header = append(header, "web_search_requests")
	return header
}

func llmUsageCSVRecord(groupBy string, costVisible bool, currencies []string, row LLMUsageReportRow) []string {
	n := func(v int64) string { return strconv.FormatInt(v, 10) }
	m := row.Metrics
	line := []string{
		csvSafe(row.Key), csvSafe(row.Label), n(m.RequestCount), n(m.FailedCount), n(m.DeniedCount), n(m.AbortedCount),
		n(m.UsageReportedCount), n(m.InputTokens), n(m.OutputTokens), n(m.CacheReadTokens), n(m.CacheWriteTokens), n(m.CacheWrite1hTokens), n(m.ReasoningTokens),
		strconv.FormatFloat(m.AvgLatencyMS(), 'f', 1, 64), n(m.AttemptCount),
	}
	if groupBy == LLMGroupModel {
		line = append([]string{csvSafe(row.Key), csvSafe(row.Label), csvSafe(row.RequestedModel), csvSafe(row.ServedModel)}, line[2:]...)
	}
	if costVisible {
		if row.Cost != nil {
			for _, cur := range currencies {
				amount := ""
				for _, c := range row.Cost.Estimated {
					if c.Currency == cur {
						amount = c.Amount
					}
				}
				line = append(line, amount)
			}
			line = append(line, n(row.Cost.UnpricedRequestCount), n(row.Cost.SubscriptionRequestCount))
		} else {
			for range currencies {
				line = append(line, "")
			}
			line = append(line, "0", "0")
		}
	}
	line = append(line, n(m.WebSearchRequests))
	return line
}

func decodeLLMUsageExportPageRow(groupBy string, costVisible bool, r sqlc.LLMUsageReportExportPageRow) (LLMUsageReportRow, error) {
	row := LLMUsageReportRow{
		Key:   r.Key,
		Label: r.Key,
		Metrics: LLMUsageMetrics{
			RequestCount:       r.RequestCount,
			FailedCount:        r.FailedCount,
			DeniedCount:        r.DeniedCount,
			AbortedCount:       r.AbortedCount,
			AttemptCount:       r.AttemptCount,
			UsageReportedCount: r.UsageReportedCount,
			InputTokens:        r.InputTokens,
			OutputTokens:       r.OutputTokens,
			CacheReadTokens:    r.CacheReadTokens,
			CacheWriteTokens:   r.CacheWriteTokens,
			CacheWrite1hTokens: r.CacheWrite1hTokens,
			ReasoningTokens:    r.ReasoningTokens,
			WebSearchRequests:  r.WebSearchRequests,
			LatencyMS:          r.LatencyMs,
		},
	}
	if groupBy == LLMGroupModel {
		row.RequestedModel = r.RequestedModel
		row.ServedModel = r.ServedModel
	}
	if costVisible {
		costs := &LLMCosts{
			Estimated:                []LLMCostTotal{},
			UnpricedRequestCount:     r.UnpricedRequestCount,
			SubscriptionRequestCount: r.SubscriptionRequestCount,
		}
		if len(r.EstimatedCosts) > 2 {
			var raw map[string]string
			if err := json.Unmarshal(r.EstimatedCosts, &raw); err != nil {
				return LLMUsageReportRow{}, fmt.Errorf("decode estimated costs: %w", err)
			}
			if len(raw) > 0 {
				curs := make([]string, 0, len(raw))
				for cur := range raw {
					curs = append(curs, cur)
				}
				slices.Sort(curs)
				for _, cur := range curs {
					amt, ok := new(big.Rat).SetString(raw[cur])
					if !ok {
						return LLMUsageReportRow{}, fmt.Errorf("decode cost amount %q", raw[cur])
					}
					costs.Estimated = append(costs.Estimated, LLMCostTotal{
						Currency: cur,
						Amount:   domain.FormatDecimal(amt, domain.LLMCostScale),
					})
				}
			}
		}
		row.Cost = costs
	}
	return row, nil
}

func attachLLMUsageLabelsWithQueries(ctx context.Context, q *sqlc.Queries, tenantID, groupBy string, items []LLMUsageReportRow) error {
	if !llmUsageGroupNeedsLabels(groupBy) || len(items) == 0 {
		return nil
	}
	pageKeys := make([]string, len(items))
	for i := range items {
		pageKeys[i] = items[i].Key
	}
	labels, err := llmUsageLabels(ctx, q, tenantID, groupBy, pageKeys)
	if err != nil {
		return err
	}
	for i := range items {
		if l, ok := labels[items[i].Key]; ok && l != "" {
			items[i].Label = l
		}
	}
	return nil
}

func (s *LLMUsageService) attachLLMUsageLabels(ctx context.Context, readScope store.Scope, tenantID, groupBy string, items []LLMUsageReportRow) error {
	if !llmUsageGroupNeedsLabels(groupBy) || len(items) == 0 {
		return nil
	}
	return withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		return attachLLMUsageLabelsWithQueries(ctx, q, tenantID, groupBy, items)
	})
}

type PreparedLLMUsageCSVExport struct {
	GroupBy     string
	From, To    time.Time
	TZ          string
	CostVisible bool
	TotalRows   int64
	Currencies  []string

	readScope             store.Scope
	tenantID              string
	since, until          time.Time
	projectID             string
	projects              []string
	userID                string
	firstChunk            []LLMUsageReportRow
	hasMore               bool
	nextAfterRequestCount int64
	nextAfterKey          string
	chunkSize             int
	snap                  *exportSnapshotTx
}

func (p *PreparedLLMUsageCSVExport) Close() {
	if p == nil {
		return
	}
	p.snap.Close(context.Background())
}

func (s *LLMUsageService) PrepareExportCSV(ctx context.Context, in LLMUsageReportInput, now time.Time) (*PreparedLLMUsageCSVExport, error) {
	if !slices.Contains(llmUsageGroups, in.GroupBy) {
		return nil, invalidArgument("group_by", errors.New("group_by must be member, project, provider, model, route_group or day"))
	}
	if in.Granularity != "" && in.Granularity != LLMGranularityDay && in.Granularity != LLMGranularityHour {
		return nil, invalidArgument("granularity", errors.New("granularity must be day or hour"))
	}
	win, err := newReportWindow(in.From, in.To, in.TZ, now)
	if err != nil {
		return nil, err
	}
	if in.Granularity == LLMGranularityHour {
		days := int(win.To.Sub(win.From)/(24*time.Hour)) + 1
		if days > maxHourlySpanDays {
			return nil, invalidArgument("granularity", fmt.Errorf("hourly granularity supports at most %d days", maxHourlySpanDays))
		}
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	v, err := s.resolveReportView(ctx, readScope, sc.TenantID, in.ProjectID, p, false)
	if err != nil {
		return nil, fmt.Errorf("llm usage report: %w", err)
	}

	snap, err := openExportSnapshotTx(ctx, s.store, readScope)
	if err != nil {
		return nil, fmt.Errorf("llm usage report: %w", err)
	}
	keepSnap := false
	defer func() {
		if !keepSnap {
			snap.Close(ctx)
		}
	}()

	chunkSize := usageCSVExportChunkSize
	pageParams := sqlc.LLMUsageReportExportPageParams{
		GroupBy:    in.GroupBy,
		Tz:         win.Loc.String(),
		TenantID:   sc.TenantID,
		Since:      ts(win.Since),
		Until:      ts(win.Until),
		ProjectID:  optText(in.ProjectID),
		ProjectIds: v.projects,
		UserID:     optText(v.userID),
		PageLimit:  int64(chunkSize + 1),
	}
	var pageRows []sqlc.LLMUsageReportExportPageRow
	if snap != nil {
		pageRows, err = snap.queries().LLMUsageReportExportPage(ctx, pageParams)
	} else {
		err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			var qerr error
			pageRows, qerr = q.LLMUsageReportExportPage(ctx, pageParams)
			return qerr
		})
	}
	if err != nil {
		return nil, fmt.Errorf("llm usage report: %w", err)
	}

	prep := &PreparedLLMUsageCSVExport{
		GroupBy:     in.GroupBy,
		From:        win.From,
		To:          win.To,
		TZ:          win.Loc.String(),
		CostVisible: v.cost,
		readScope:   readScope,
		tenantID:    sc.TenantID,
		since:       win.Since,
		until:       win.Until,
		projectID:   in.ProjectID,
		projects:    v.projects,
		userID:      v.userID,
		chunkSize:   chunkSize,
	}
	if v.cost && len(pageRows) > 0 && len(pageRows[0].Currencies) > 0 {
		prep.Currencies = slices.Clone(pageRows[0].Currencies)
		slices.Sort(prep.Currencies)
	}
	if in.GroupBy == LLMGroupDay {
		byKey := make(map[string]LLMUsageReportRow, len(pageRows))
		for _, r := range pageRows {
			if !r.HasItem {
				continue
			}
			row, err := decodeLLMUsageExportPageRow(in.GroupBy, v.cost, r)
			if err != nil {
				return nil, fmt.Errorf("llm usage report: %w", err)
			}
			byKey[row.Key] = row
		}
		for d := win.From; !d.After(win.To); d = d.AddDate(0, 0, 1) {
			k := d.Format(time.DateOnly)
			if _, ok := byKey[k]; !ok {
				row := LLMUsageReportRow{Key: k, Label: k}
				if v.cost {
					row.Cost = (&costAcc{}).costs()
				}
				byKey[k] = row
			}
		}
		keys := make([]string, 0, len(byKey))
		for k := range byKey {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		prep.firstChunk = make([]LLMUsageReportRow, len(keys))
		for i, k := range keys {
			prep.firstChunk[i] = byKey[k]
		}
		prep.TotalRows = int64(len(prep.firstChunk))
	} else if len(pageRows) > 0 {
		prep.TotalRows = pageRows[0].TotalGroups
		if pageRows[0].HasItem {
			prep.hasMore = len(pageRows) > chunkSize
			limit := min(len(pageRows), chunkSize)
			prep.firstChunk = make([]LLMUsageReportRow, limit)
			for i := range limit {
				row, err := decodeLLMUsageExportPageRow(in.GroupBy, v.cost, pageRows[i])
				if err != nil {
					return nil, fmt.Errorf("llm usage report: %w", err)
				}
				prep.firstChunk[i] = row
			}
			if prep.hasMore {
				last := prep.firstChunk[limit-1]
				prep.nextAfterRequestCount = last.Metrics.RequestCount
				prep.nextAfterKey = last.Key
			}
			if snap != nil {
				err = attachLLMUsageLabelsWithQueries(ctx, snap.queries(), sc.TenantID, in.GroupBy, prep.firstChunk)
			} else {
				err = s.attachLLMUsageLabels(ctx, readScope, sc.TenantID, in.GroupBy, prep.firstChunk)
			}
			if err != nil {
				return nil, fmt.Errorf("llm usage report: %w", err)
			}
		}
	}
	if !prep.hasMore {
		snap.Close(ctx)
	}

	if s.audit != nil {
		if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
			return s.audit.Record(ctx, q, audit.Entry{
				Action: "exportLlmUsageReport", ResourceType: "tenant", ResourceID: sc.TenantID,
				Params: map[string]any{
					"group_by": prep.GroupBy, "from": prep.From.Format(time.DateOnly), "to": prep.To.Format(time.DateOnly),
					"tz": prep.TZ, "project_id": in.ProjectID, "rows": prep.TotalRows, "cost_included": prep.CostVisible,
				},
			})
		}); err != nil {
			return nil, fmt.Errorf("audit llm usage export: %w", err)
		}
	}
	if prep.hasMore && snap != nil {
		prep.snap = snap
		keepSnap = true
	}
	return prep, nil
}

func (s *LLMUsageService) WritePreparedExportCSV(ctx context.Context, prep *PreparedLLMUsageCSVExport, w io.Writer) error {
	if prep == nil {
		return errors.New("llm usage csv export not prepared")
	}
	defer prep.snap.Close(ctx)
	bw := bufio.NewWriterSize(w, exportStreamBufferBytes)
	cw := csv.NewWriter(bw)
	if err := cw.Write(llmUsageCSVHeader(prep.GroupBy, prep.CostVisible, prep.Currencies)); err != nil {
		return fmt.Errorf("write llm usage csv header: %w", err)
	}
	for _, row := range prep.firstChunk {
		if err := cw.Write(llmUsageCSVRecord(prep.GroupBy, prep.CostVisible, prep.Currencies, row)); err != nil {
			return fmt.Errorf("write llm usage csv row: %w", err)
		}
	}
	if err := flushCSVStream(cw, bw, w); err != nil {
		return fmt.Errorf("flush llm usage csv: %w", err)
	}

	chunkSize := prep.chunkSize
	if chunkSize <= 0 {
		chunkSize = usageCSVExportChunkSize
	}
	hasMore := prep.hasMore
	afterReqCount := prep.nextAfterRequestCount
	afterKey := prep.nextAfterKey
	chunkBuf := make([]LLMUsageReportRow, 0, chunkSize)
	for hasMore {
		if err := ctx.Err(); err != nil {
			return err
		}
		pageParams := sqlc.LLMUsageReportExportPageParams{
			GroupBy:           prep.GroupBy,
			Tz:                prep.TZ,
			TenantID:          prep.tenantID,
			Since:             ts(prep.since),
			Until:             ts(prep.until),
			ProjectID:         optText(prep.projectID),
			ProjectIds:        prep.projects,
			UserID:            optText(prep.userID),
			AfterKey:          pgtype.Text{String: afterKey, Valid: true},
			AfterRequestCount: pgtype.Int8{Int64: afterReqCount, Valid: true},
			PageLimit:         int64(chunkSize + 1),
		}
		var pageRows []sqlc.LLMUsageReportExportPageRow
		var err error
		if prep.snap != nil {
			q := prep.snap.queries()
			if q == nil {
				return errors.New("llm usage csv export snapshot closed")
			}
			pageRows, err = q.LLMUsageReportExportPage(ctx, pageParams)
		} else {
			err = withScopeReadBatch(ctx, s.store, prep.readScope, func(q *sqlc.Queries) error {
				var qerr error
				pageRows, qerr = q.LLMUsageReportExportPage(ctx, pageParams)
				return qerr
			})
		}
		if err != nil {
			return fmt.Errorf("llm usage report: %w", err)
		}
		if len(pageRows) == 0 || !pageRows[0].HasItem {
			break
		}
		hasMore = len(pageRows) > chunkSize
		limit := min(len(pageRows), chunkSize)
		chunkBuf = chunkBuf[:0]
		for i := range limit {
			row, err := decodeLLMUsageExportPageRow(prep.GroupBy, prep.CostVisible, pageRows[i])
			if err != nil {
				return fmt.Errorf("llm usage report: %w", err)
			}
			chunkBuf = append(chunkBuf, row)
		}
		if prep.snap != nil {
			q := prep.snap.queries()
			if q == nil {
				return errors.New("llm usage csv export snapshot closed")
			}
			err = attachLLMUsageLabelsWithQueries(ctx, q, prep.tenantID, prep.GroupBy, chunkBuf)
		} else {
			err = s.attachLLMUsageLabels(ctx, prep.readScope, prep.tenantID, prep.GroupBy, chunkBuf)
		}
		if err != nil {
			return fmt.Errorf("llm usage report: %w", err)
		}
		for _, row := range chunkBuf {
			if err := cw.Write(llmUsageCSVRecord(prep.GroupBy, prep.CostVisible, prep.Currencies, row)); err != nil {
				return fmt.Errorf("write llm usage csv row: %w", err)
			}
		}
		if err := flushCSVStream(cw, bw, w); err != nil {
			return fmt.Errorf("flush llm usage csv: %w", err)
		}
		last := chunkBuf[limit-1]
		afterReqCount = last.Metrics.RequestCount
		afterKey = last.Key
	}
	return nil
}

func (s *LLMUsageService) StreamExportCSV(ctx context.Context, in LLMUsageReportInput, now time.Time, w io.Writer) (*LLMUsageReport, error) {
	prep, err := s.PrepareExportCSV(ctx, in, now)
	if err != nil {
		return nil, err
	}
	defer prep.snap.Close(ctx)
	if err := s.WritePreparedExportCSV(ctx, prep, w); err != nil {
		return nil, err
	}
	return &LLMUsageReport{
		GroupBy:     prep.GroupBy,
		From:        prep.From,
		To:          prep.To,
		TZ:          prep.TZ,
		CostVisible: prep.CostVisible,
	}, nil
}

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
	if err := w.Write(llmUsageCSVHeader(r.GroupBy, r.CostVisible, currencies)); err != nil {
		return nil, nil, fmt.Errorf("write llm usage csv header: %w", err)
	}
	for _, row := range r.Items {
		if err := w.Write(llmUsageCSVRecord(r.GroupBy, r.CostVisible, currencies, row)); err != nil {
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

func llmUsageLabels(ctx context.Context, q *sqlc.Queries, tenantID, group string, keys []string) (map[string]string, error) {
	switch group {
	case LLMGroupMember, LLMGroupProject:
		return usageLabels(ctx, q, tenantID, group, keys)
	}
	if len(keys) == 0 {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(keys))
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
