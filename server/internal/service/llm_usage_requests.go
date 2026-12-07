package service

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 终态请求元数据（不含正文、密钥、连接账户与上游响应 ID）；未知数值为 nil 而非 0。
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
	WebSearchRequests   *int64
	UsageStatus         string
	CostUSD             string
	TokensPerSecond     *float64
	FirstByteMS         *int64
	LatencyMS           int64
	Status              string
	ErrorClass          string
	StatusCode          int32
	AttemptCount        int64
	// 仅记录失败切换中被替换尝试的用量；顶层 Token 与费用仅属最后一条尝试。
	Failover *LLMFailoverUsage
}

type LLMFailoverUsage struct {
	AttemptCount, UsageReportedCount  int64
	InputTokens, OutputTokens         *int64
	CacheReadTokens, CacheWriteTokens *int64
	WebSearchRequests                 *int64
	CostUSD                           string
}

type LLMUsageRequestsInput struct {
	From, To  time.Time
	TZ        string
	ProjectID string
	UserID    string
	Model     string
	Status    string
	PageSize  int
	PageToken string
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
	if len(in.Model) > maxLLMModelFilter {
		return nil, invalidArgument("model", fmt.Errorf("model must not exceed %d characters", maxLLMModelFilter))
	}
	win, err := newReportWindow(in.From, in.To, in.TZ, now)
	if err != nil {
		return nil, err
	}
	cur, err := pagination.Decode(in.PageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	beforeAt, beforeID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(in.PageSize)
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	out := &LLMUsageRequests{From: win.From, To: win.To, TZ: win.Loc.String(), Items: []LLMUsageRequest{}}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		v, err := llmUsageView(ctx, q, sc.TenantID, in.ProjectID, p, self)
		if err != nil {
			return err
		}
		userID := in.UserID
		if v.userID != "" {
			userID = v.userID
		}
		rows, err := q.ListLLMUsageRequests(ctx, sqlc.ListLLMUsageRequestsParams{
			TenantID: sc.TenantID, Since: ts(win.Since), Until: ts(win.Until), ProjectID: optText(in.ProjectID),
			ProjectIds: v.projects, UserID: optText(userID), Model: optText(in.Model), Status: optText(in.Status),
			BeforeOccurredAt: beforeAt, BeforeID: beforeID,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			last := rows[size-1]
			out.NextPageToken = pagination.Encode(pagination.Cursor{
				CreatedAt: last.OccurredAt.Time.UTC().Format(time.RFC3339Nano), ID: last.EventID,
			})
		}
		var projectIDs, userIDs []string
		for _, r := range rows {
			if !slices.Contains(projectIDs, r.ProjectID) {
				projectIDs = append(projectIDs, r.ProjectID)
			}
			if !slices.Contains(userIDs, r.UserID) {
				userIDs = append(userIDs, r.UserID)
			}
		}
		projects, err := usageLabels(ctx, q, sc.TenantID, "project", projectIDs)
		if err != nil {
			return err
		}
		members, err := usageLabels(ctx, q, sc.TenantID, "member", userIDs)
		if err != nil {
			return err
		}
		for _, r := range rows {
			item, err := llmUsageRequest(r)
			if err != nil {
				return err
			}
			item.ProjectLabel, item.MemberLabel = labelOr(projects, r.ProjectID), labelOr(members, r.UserID)
			out.Items = append(out.Items, item)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list llm usage requests: %w", err)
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
		WebSearchRequests: optPositiveInt8(r.WebSearchRequests),
		UsageStatus:       r.UsageStatus, FirstByteMS: optInt8(r.FirstByteMs), LatencyMS: r.LatencyMs,
		Status: r.Status, ErrorClass: r.ErrorClass, StatusCode: r.StatusCode, AttemptCount: r.AttemptCount,
	}
	if r.FailoverCount > 0 {
		f := &LLMFailoverUsage{AttemptCount: r.FailoverCount, UsageReportedCount: r.FailoverUsageCount}
		if r.FailoverUsageCount > 0 {
			f.InputTokens, f.OutputTokens = &r.FailoverInputTokens, &r.FailoverOutputTokens
			f.CacheReadTokens, f.CacheWriteTokens = &r.FailoverCacheReadTokens, &r.FailoverCacheWriteTokens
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
