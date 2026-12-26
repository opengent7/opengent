package service

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type LLMUsageRequest struct {
	RequestID           string
	OccurredAt          time.Time
	ProjectID           string
	ProjectLabel        string
	UserID              string
	MemberLabel         string
	App, ClientProtocol string
	ProtocolPath        string
	RequestedModel      string
	ServedModel         string
	InputTokens         *int64
	OutputTokens        *int64
	CacheReadTokens     *int64
	CacheWriteTokens    *int64
	CacheWrite1hTokens  *int64
	ReasoningTokens     *int64
	StopReason          string
	Stream              *bool
	ProviderID          string
	ProviderLabel       string
	RouteGroupID        string
	RouteGroupLabel     string
	VirtualKeyID        string
	BytesIn             int64
	BytesOut            int64
	SessionHash         string
	SystemBytes         *int64
	ToolsBytes          *int64
	MessagesBytes       *int64
	WebSearchRequests   *int64
	UsageStatus         string
	CostStatus          string
	CostUSD             string
	TokensPerSecond     *float64
	FirstByteMS         *int64
	LatencyMS           int64
	Status              string
	ErrorClass          string
	StatusCode          int32
	AttemptCount        int64
	Failover            *LLMFailoverUsage
}

type LLMFailoverUsage struct {
	AttemptCount, UsageReportedCount  int64
	InputTokens, OutputTokens         *int64
	CacheReadTokens, CacheWriteTokens *int64
	CacheWrite1hTokens                *int64
	ReasoningTokens                   *int64
	WebSearchRequests                 *int64
	CostUSD                           string
}

type LLMUsageRequestsInput struct {
	From, To     time.Time
	TZ           string
	ProjectID    string
	UserID       string
	Model        string
	Status       string
	ProviderID   string
	RouteGroupID string
	VirtualKeyID string
	ErrorClass   string
	StatusCode   *int32
	RetriedOnly  bool
	PageSize     int
	PageToken    string
}

type LLMUsageRequests struct {
	From, To      time.Time
	TZ            string
	Items         []LLMUsageRequest
	NextPageToken string
}

var llmRequestStatuses = []string{domain.LLMStatusSucceeded, domain.LLMStatusFailed, domain.LLMStatusDenied, domain.LLMStatusAborted}

const maxLLMModelFilter = 256

func (s *LLMUsageService) ListRequests(ctx context.Context, in LLMUsageRequestsInput, now time.Time) (*LLMUsageRequests, error) {
	return s.listRequests(ctx, in, now, false)
}

func (s *LLMUsageService) MyRequests(ctx context.Context, in LLMUsageRequestsInput, now time.Time) (*LLMUsageRequests, error) {
	in.UserID = ""
	return s.listRequests(ctx, in, now, true)
}

func (s *LLMUsageService) listRequests(ctx context.Context, in LLMUsageRequestsInput, now time.Time, self bool) (*LLMUsageRequests, error) {
	if in.Status != "" && !slices.Contains(llmRequestStatuses, in.Status) {
		return nil, invalidArgument("status", errors.New("status must be succeeded, failed, denied or aborted"))
	}
	if in.ErrorClass != "" && !domain.ValidLLMErrorClass(in.ErrorClass) {
		return nil, invalidArgument("error_class", errors.New("invalid error_class"))
	}
	if in.StatusCode != nil && (*in.StatusCode < 100 || *in.StatusCode > 599) {
		return nil, invalidArgument("status_code", errors.New("status_code must be between 100 and 599"))
	}
	if len(in.Model) > maxLLMModelFilter {
		return nil, invalidArgument("model", fmt.Errorf("model must not exceed %d characters", maxLLMModelFilter))
	}
	win, err := newReportWindow(in.From, in.To, in.TZ, now)
	if err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(in.PageToken, in.PageSize)
	if err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	out := &LLMUsageRequests{From: win.From, To: win.To, TZ: win.Loc.String(), Items: []LLMUsageRequest{}}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	buildParams := func(v llmView) sqlc.ListLLMUsageRequestsParams {
		userID := in.UserID
		if v.userID != "" {
			userID = v.userID
		}
		return sqlc.ListLLMUsageRequestsParams{
			TenantID: sc.TenantID, Since: ts(win.Since), Until: ts(win.Until), ProjectID: optText(in.ProjectID),
			ProjectIds: v.projects, UserID: optText(userID), Model: optText(in.Model), Status: optText(in.Status),
			ProviderID: optText(in.ProviderID), RouteGroupID: optText(in.RouteGroupID),
			VirtualKeyID: optText(in.VirtualKeyID), ErrorClass: optText(in.ErrorClass),
			StatusCode: optInt4(in.StatusCode), RetriedOnly: pgtype.Bool{Bool: in.RetriedOnly, Valid: in.RetriedOnly},
			BeforeOccurredAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
		}
	}

	var rows []sqlc.ListLLMUsageRequestsRow
	switch {
	case self:
		if err := authz.CanTenant(p, authz.TenantRead); err != nil {
			return nil, fmt.Errorf("list llm usage requests: %w", err)
		}
		if in.ProjectID == "" {
			params := buildParams(llmView{userID: p.UserID, cost: true})
			err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
				var qerr error
				rows, qerr = q.ListLLMUsageRequests(ctx, params)
				return qerr
			})
		} else {
			err = s.store.WithScope(ctx, readScope, func(q *sqlc.Queries) error {
				v, qerr := llmUsageView(ctx, q, sc.TenantID, in.ProjectID, p, true)
				if qerr != nil {
					return qerr
				}
				rows, qerr = q.ListLLMUsageRequests(ctx, buildParams(v))
				return qerr
			})
		}
	case in.ProjectID == "" && authz.CanTenant(p, authz.ModelUsageRead) == nil:
		params := buildParams(llmView{cost: true})
		err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			var qerr error
			rows, qerr = q.ListLLMUsageRequests(ctx, params)
			return qerr
		})
	default:
		err = s.store.WithScope(ctx, readScope, func(q *sqlc.Queries) error {
			v, qerr := llmUsageView(ctx, q, sc.TenantID, in.ProjectID, p, false)
			if qerr != nil {
				return qerr
			}
			rows, qerr = q.ListLLMUsageRequests(ctx, buildParams(v))
			return qerr
		})
	}
	if err != nil {
		return nil, fmt.Errorf("list llm usage requests: %w", err)
	}

	rows, out.NextPageToken = paginate(rows, size, func(r sqlc.ListLLMUsageRequestsRow) (time.Time, string) { return r.OccurredAt.Time, r.EventID })
	if len(rows) == 0 {
		return out, nil
	}

	var projectIDs, userIDs, providerIDs, routeGroupIDs []string
	for _, r := range rows {
		if r.ProjectID != "" && !slices.Contains(projectIDs, r.ProjectID) {
			projectIDs = append(projectIDs, r.ProjectID)
		}
		if r.UserID != "" && !slices.Contains(userIDs, r.UserID) {
			userIDs = append(userIDs, r.UserID)
		}
		if r.ProviderID.Valid && r.ProviderID.String != "" && !slices.Contains(providerIDs, r.ProviderID.String) {
			providerIDs = append(providerIDs, r.ProviderID.String)
		}
		if r.RouteGroupID.Valid && r.RouteGroupID.String != "" && !slices.Contains(routeGroupIDs, r.RouteGroupID.String) {
			routeGroupIDs = append(routeGroupIDs, r.RouteGroupID.String)
		}
	}

	var (
		projects    map[string]string
		members     map[string]string
		providers   map[string]string
		routeGroups map[string]string
	)
	labelSteps := make([]func(q *sqlc.Queries) error, 0, 4)
	if len(projectIDs) > 0 {
		labelSteps = append(labelSteps, func(q *sqlc.Queries) error {
			var qerr error
			projects, qerr = usageLabels(ctx, q, sc.TenantID, "project", projectIDs)
			return qerr
		})
	}
	if len(userIDs) > 0 {
		labelSteps = append(labelSteps, func(q *sqlc.Queries) error {
			var qerr error
			members, qerr = usageLabels(ctx, q, sc.TenantID, "member", userIDs)
			return qerr
		})
	}
	if len(providerIDs) > 0 {
		labelSteps = append(labelSteps, func(q *sqlc.Queries) error {
			var qerr error
			providers, qerr = llmUsageLabels(ctx, q, sc.TenantID, LLMGroupProvider, providerIDs)
			return qerr
		})
	}
	if len(routeGroupIDs) > 0 {
		labelSteps = append(labelSteps, func(q *sqlc.Queries) error {
			var qerr error
			routeGroups, qerr = llmUsageLabels(ctx, q, sc.TenantID, LLMGroupRouteGroup, routeGroupIDs)
			return qerr
		})
	}
	if len(labelSteps) > 0 {
		if err := withScopeReadBatch(ctx, s.store, readScope, labelSteps...); err != nil {
			return nil, fmt.Errorf("list llm usage requests: %w", err)
		}
	}

	for _, r := range rows {
		item, err := llmUsageRequest(r)
		if err != nil {
			return nil, fmt.Errorf("list llm usage requests: %w", err)
		}
		item.ProjectLabel, item.MemberLabel = labelOr(projects, r.ProjectID), labelOr(members, r.UserID)
		if item.ProviderID != "" {
			item.ProviderLabel = labelOr(providers, item.ProviderID)
		}
		if item.RouteGroupID != "" {
			item.RouteGroupLabel = labelOr(routeGroups, item.RouteGroupID)
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

func labelOr(labels map[string]string, id string) string {
	if l := labels[id]; l != "" {
		return l
	}
	return id
}

func llmUsageRequest(r sqlc.ListLLMUsageRequestsRow) (LLMUsageRequest, error) {
	protocol := domain.LLMRequestProtocol(r.ClientProtocol.String, r.ProtocolPath)
	item := LLMUsageRequest{
		RequestID: r.EventID, OccurredAt: r.OccurredAt.Time.UTC(), ProjectID: r.ProjectID, UserID: r.UserID,
		App: domain.LLMRequestApp(protocol, r.ProviderType.String), ClientProtocol: protocol, ProtocolPath: r.ProtocolPath,
		RequestedModel: r.RequestedModel.String, ServedModel: r.ServedModel.String,
		InputTokens: optInt8(r.InputTokens), OutputTokens: optInt8(r.OutputTokens), CacheReadTokens: optInt8(r.CacheReadTokens),
		CacheWriteTokens:   optInt8(r.CacheWriteTokens),
		CacheWrite1hTokens: optPositiveInt8(r.CacheWrite1hTokens),
		ReasoningTokens:    optPositiveInt8(r.ReasoningTokens),
		StopReason:         r.StopReason.String,
		Stream:             optBoolPtr(r.Stream),
		ProviderID:         r.ProviderID.String,
		RouteGroupID:       r.RouteGroupID.String,
		VirtualKeyID:       r.VirtualKeyID.String,
		BytesIn:            r.BytesIn,
		BytesOut:           r.BytesOut,
		SessionHash:        r.SessionHash.String,
		SystemBytes:        optInt8(r.SystemBytes),
		ToolsBytes:         optInt8(r.ToolsBytes),
		MessagesBytes:      optInt8(r.MessagesBytes),
		WebSearchRequests:  optPositiveInt8(r.WebSearchRequests),
		UsageStatus:        r.UsageStatus, CostStatus: r.CostStatus.String, FirstByteMS: optInt8(r.FirstByteMs), LatencyMS: r.LatencyMs,
		Status: r.Status, ErrorClass: r.ErrorClass, StatusCode: r.StatusCode, AttemptCount: r.AttemptCount,
	}
	if r.FailoverCount > 0 {
		f := &LLMFailoverUsage{AttemptCount: r.FailoverCount, UsageReportedCount: r.FailoverUsageCount}
		if r.FailoverUsageCount > 0 {
			f.InputTokens, f.OutputTokens = &r.FailoverInputTokens, &r.FailoverOutputTokens
			f.CacheReadTokens, f.CacheWriteTokens = &r.FailoverCacheReadTokens, &r.FailoverCacheWriteTokens
			if r.FailoverCacheWrite1hTokens > 0 {
				v := r.FailoverCacheWrite1hTokens
				f.CacheWrite1hTokens = &v
			}
			if r.FailoverReasoningTokens > 0 {
				v := r.FailoverReasoningTokens
				f.ReasoningTokens = &v
			}
			if r.FailoverWebSearchRequests > 0 {
				v := r.FailoverWebSearchRequests
				f.WebSearchRequests = &v
			}
		}
		if r.FailoverCostCount > 0 {
			amount, ok := new(big.Rat).SetString(r.FailoverCostAmount)
			if !ok {
				return item, fmt.Errorf("decode failover cost %q", r.FailoverCostAmount)
			}
			f.CostUSD = domain.FormatDecimal(amount, domain.LLMCostScale)
		}
		item.Failover = f
	}
	if tps, ok := domain.LLMTokensPerSecond(r.OutputTokens.Int64, r.OutputTokens.Valid, r.LatencyMs, r.FirstByteMs.Int64, r.FirstByteMs.Valid); ok {
		item.TokensPerSecond = &tps
	}
	if r.CostStatus.String == domain.LLMCostEstimated && r.CostCurrency.String == "USD" && r.CostAmount.Valid {
		amount, err := numericRat(r.CostAmount)
		if err != nil {
			return item, err
		}
		item.CostUSD = domain.FormatDecimal(amount, domain.LLMCostScale)
	}
	return item, nil
}

func optInt8(v pgtype.Int8) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func optBool(v *bool) pgtype.Bool {
	if v == nil {
		return pgtype.Bool{}
	}
	return pgtype.Bool{Bool: *v, Valid: true}
}

func optBoolPtr(v pgtype.Bool) *bool {
	if !v.Valid {
		return nil
	}
	b := v.Bool
	return &b
}

func optInt4(v *int32) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: *v, Valid: true}
}

func optInt64Ptr(v *int64) pgtype.Int8 {
	if v == nil {
		return pgtype.Int8{}
	}
	return pgtype.Int8{Int64: *v, Valid: true}
}

func optPositiveInt8(v pgtype.Int8) *int64 {
	if !v.Valid || v.Int64 <= 0 {
		return nil
	}
	n := v.Int64
	return &n
}

func numericRat(n pgtype.Numeric) (*big.Rat, error) {
	if !n.Valid || n.NaN || n.InfinityModifier != pgtype.Finite || n.Int == nil {
		return nil, errors.New("cost amount is not a finite number")
	}
	r := new(big.Rat).SetInt(n.Int)
	if n.Exp != 0 {
		scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(abs32(n.Exp))), nil)
		if n.Exp > 0 {
			r.Mul(r, new(big.Rat).SetInt(scale))
		} else {
			r.Quo(r, new(big.Rat).SetInt(scale))
		}
	}
	return r, nil
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}
