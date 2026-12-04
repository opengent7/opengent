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

// LLMUsageRequest 是请求明细的一行（M6 L，产品负责人 2026-10-23）：一个终态请求的元数据。没有正文、密钥、连接账户与上游
// 响应 ID。未知的值为 nil（Token 没有报告、未计价、没有首字节耗时等），不当作 0。
type LLMUsageRequest struct {
	RequestID    string
	OccurredAt   time.Time
	ProjectID    string
	ProjectLabel string
	UserID       string
	MemberLabel  string
	// App 是推断的调用方 Agent（domain.LLMApp*），无法判断时为空；ClientProtocol 同理（domain.LLMClient*）。
	App, ClientProtocol string
	ProtocolPath        string
	RequestedModel      string
	ServedModel         string
	InputTokens         *int64
	OutputTokens        *int64
	CacheReadTokens     *int64
	WebSearchRequests   *int64
	UsageStatus         string
	// CostUSD 是内部估算费用（十进制字符串）；未计价时为空。
	CostUSD         string
	TokensPerSecond *float64
	FirstByteMS     *int64
	LatencyMS       int64
	Status          string
	ErrorClass      string
	StatusCode      int32
	// AttemptCount 是上游尝试数（模型网关路径；代换路径与没有调用上游的请求为 0）。
	AttemptCount int64
	// Failover 是失败切换中被替换的尝试的用量（尝试用量事件）；没有被替换的尝试时为 nil。上面的 Token 与费用只是最后一条尝试的。
	Failover *LLMFailoverUsage
}

// LLMFailoverUsage 是一个请求中被替换的尝试的用量合计：Token 只来自报告了用量的尝试（UsageReportedCount 条，没有时为 nil）；
// CostUSD 是有估算费用的尝试的合计（没有时为空）。
type LLMFailoverUsage struct {
	AttemptCount, UsageReportedCount  int64
	InputTokens, OutputTokens         *int64
	CacheReadTokens, CacheWriteTokens *int64
	WebSearchRequests                 *int64
	CostUSD                           string
}

// LLMUsageRequestsInput 是请求明细的筛选与分页参数；From、To 为零时取默认（最近 30 天）。
type LLMUsageRequestsInput struct {
	From, To  time.Time
	TZ        string
	ProjectID string
	// UserID 只看该成员（经 /me 查询时忽略，固定为调用者本人）。
	UserID    string
	Model     string
	Status    string
	PageSize  int
	PageToken string
}

// LLMUsageRequests 是一页请求明细。From、To 是按 TZ 划分的日期（含两端）。
type LLMUsageRequests struct {
	From, To      time.Time
	TZ            string
	Items         []LLMUsageRequest
	NextPageToken string
}

var llmRequestStatuses = []string{domain.LLMStatusSucceeded, domain.LLMStatusFailed, domain.LLMStatusDenied, domain.LLMStatusAborted}

// maxLLMModelFilter 是模型筛选的最大长度（与 OpenAPI 一致）。
const maxLLMModelFilter = 256

// ListRequests 返回请求明细（原始事件，保留 30 天），按时间倒序游标分页。范围见 llmUsageView：租户管理员与审计员看全租户，
// 项目管理员看所管理的项目，其他成员 403（用 MyRequests）。
func (s *LLMUsageService) ListRequests(ctx context.Context, in LLMUsageRequestsInput, now time.Time) (*LLMUsageRequests, error) {
	return s.listRequests(ctx, in, now, false)
}

// MyRequests 返回调用者本人在当前租户的请求明细。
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

// llmUsageRequest 把一条事件转换为明细行：应用由客户端协议推断（旧事件按协议路径，代换路径再按供应商类型），速度是输出
// Token 除以首字节之后的耗时。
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

// numericRat 把 PostgreSQL numeric 转为有理数（金额不经过浮点）。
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
