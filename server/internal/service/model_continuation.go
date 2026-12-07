package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var _ gateway.ContinuationResolver = (*CredentialService)(nil)

// errInvalidContinuation 表示绑定的取值不合法（编程错误，不写入）。
var errInvalidContinuation = errors.New("invalid model continuation binding")

// continuationCallerID 是绑定按调用方隔离的标识：实例调用为实例 ID，虚拟 Key 调用为 Key ID；归属不完整时为空。
func continuationCallerID(c gateway.ContinuationCaller) (string, bool) {
	if c.TenantID == "" || c.ProjectID == "" || c.UserID == "" {
		return "", false
	}
	switch c.CallerKind {
	case domain.LLMCallerInstance:
		return c.InstanceID, c.InstanceID != "" && c.VirtualKeyID == ""
	case domain.LLMCallerVirtualKey:
		return c.VirtualKeyID, c.VirtualKeyID != ""
	}
	return "", false
}

// RecordContinuation 实现 gateway.ContinuationResolver（plan §5.2，D-085）：在调用方租户的作用域内登记绑定（只有响应 ID 的哈希）。同一
// 响应哈希已有绑定时不改写。
func (s *CredentialService) RecordContinuation(ctx context.Context, c gateway.ContinuationCaller, b gateway.ContinuationBinding) error {
	if _, ok := continuationCallerID(c); !ok || len(b.ResponseHash) != 64 || b.RouteGroupID == "" || b.RevisionID == "" ||
		b.ProviderID == "" || b.MemberIndex < 0 || b.MemberIndex > math.MaxInt32 || b.CreatedAt.IsZero() || !b.ExpiresAt.After(b.CreatedAt) {
		return errInvalidContinuation
	}
	var vk pgtype.Text
	if c.CallerKind == domain.LLMCallerVirtualKey {
		vk = optText(c.VirtualKeyID)
	}
	err := s.store.WithScope(ctx, store.Scope{TenantID: c.TenantID}, func(q *sqlc.Queries) error {
		_, err := q.CreateModelContinuationBinding(ctx, sqlc.CreateModelContinuationBindingParams{
			ID: ids.New(ids.ModelContinuation), TenantID: c.TenantID, ProjectID: c.ProjectID, UserID: c.UserID, CallerKind: c.CallerKind,
			InstanceID: optText(c.InstanceID), VirtualKeyID: vk, ResponseHash: b.ResponseHash, RouteGroupID: b.RouteGroupID,
			RevisionID: b.RevisionID, MemberIndex: int32(b.MemberIndex), //nolint:gosec // 上面已校验 0..MaxInt32
			ProviderID: b.ProviderID, AccountID: b.AccountID, ExpiresAt: ts(b.ExpiresAt.UTC()), CreatedAt: ts(b.CreatedAt.UTC()),
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("record model continuation: %w", err)
	}
	return nil
}

// LookupContinuation 实现 gateway.ContinuationResolver：在调用方租户的作用域内按响应哈希读取调用方自己的、在 now 仍有效的绑定；其他
// 调用方（项目、成员、实例或虚拟 Key 不同）的绑定与过期的绑定都与不存在相同（gateway.ErrContinuationNotFound）。
func (s *CredentialService) LookupContinuation(ctx context.Context, c gateway.ContinuationCaller, responseHash string, now time.Time) (gateway.ContinuationBinding, error) {
	callerID, ok := continuationCallerID(c)
	if !ok || len(responseHash) != 64 {
		return gateway.ContinuationBinding{}, gateway.ErrContinuationNotFound
	}
	var row sqlc.GetModelContinuationBindingRow
	err := s.store.WithScope(ctx, store.Scope{TenantID: c.TenantID}, func(q *sqlc.Queries) error {
		var err error
		row, err = q.GetModelContinuationBinding(ctx, sqlc.GetModelContinuationBindingParams{
			TenantID: c.TenantID, ResponseHash: responseHash, ProjectID: c.ProjectID, UserID: c.UserID, CallerKind: c.CallerKind,
			CallerID: callerID, Now: ts(now.UTC()),
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.ContinuationBinding{}, gateway.ErrContinuationNotFound
	}
	if err != nil {
		return gateway.ContinuationBinding{}, fmt.Errorf("look up model continuation: %w", err)
	}
	return gateway.ContinuationBinding{
		ResponseHash: responseHash, RouteGroupID: row.RouteGroupID, RevisionID: row.RevisionID, MemberIndex: int(row.MemberIndex),
		ProviderID: row.ProviderID, AccountID: row.AccountID, ExpiresAt: row.ExpiresAt.Time.UTC(),
	}, nil
}

// ResolveContinuationRoute 实现 gateway.ContinuationResolver：在 caller 租户的作用域内读取绑定的发布版本（不是当前发布版本），按与
// ResolveModelRoute 相同的当前状态过滤，只保留绑定的成员与账户。路由组不存在、不是发布状态（停用）、不再允许 caller 的项目，版本不存在，
// 或成员 / 账户 / 连接 / 目录条目 / 插件已不可用时返回 gateway.ErrContinuationRevoked（撤销优先于旧快照，不回退到其他成员或最新版本）；
// 请求的模型不是路由组当前的模型 slug 时返回 gateway.ErrContinuationModelMismatch（租户策略 continuation_model_mismatch=ignore 时
// 忽略模型名，第 191 项）。
func (s *CredentialService) ResolveContinuationRoute(ctx context.Context, caller gateway.Upstream, model string, b gateway.ContinuationBinding) (gateway.ModelRoute, error) {
	var out gateway.ModelRoute
	if caller.TenantID == "" || caller.ProjectID == "" || model == "" {
		return out, gateway.ErrContinuationRevoked
	}
	err := s.store.WithScope(ctx, store.Scope{TenantID: caller.TenantID}, func(q *sqlc.Queries) error {
		g, err := q.GetModelRouteGroup(ctx, sqlc.GetModelRouteGroupParams{TenantID: caller.TenantID, ID: b.RouteGroupID})
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ErrContinuationRevoked
		}
		if err != nil {
			return err
		}
		if g.Status != domain.RouteGroupPublished || !domain.ProjectAllowed(g.AllowedProjectIds, caller.ProjectID) {
			return gateway.ErrContinuationRevoked
		}
		if g.ModelSlug != model {
			// 第 191 项：租户策略 continuation_model_mismatch=ignore 时忽略请求中的模型名，照常按绑定继续（只在名字不同时读取策略）
			policy, err := loadSecurityPolicy(ctx, q, caller.TenantID)
			if err != nil {
				return err
			}
			if !policy.IgnoreContinuationModelMismatch() {
				return gateway.ErrContinuationModelMismatch
			}
		}
		rev, err := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{TenantID: caller.TenantID, RouteGroupID: g.ID, ID: b.RevisionID})
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ErrContinuationRevoked
		}
		if err != nil {
			return err
		}
		rt, err := s.buildModelRoute(ctx, q, caller, g.ID, g.ModelSlug, rev.ID, rev.StrategySnapshot, rev.MembersSnapshot)
		if err != nil {
			return err
		}
		member, ok := boundMember(rt, b)
		if !ok {
			return gateway.ErrContinuationRevoked
		}
		out = member
		return nil
	})
	if err != nil && !errors.Is(err, gateway.ErrContinuationRevoked) && !errors.Is(err, gateway.ErrContinuationModelMismatch) {
		return gateway.ModelRoute{}, fmt.Errorf("resolve model continuation route: %w", err)
	}
	return out, err
}

// boundMember 从按当前状态过滤后的路由中取出绑定的成员（快照序号与连接都相同），只带绑定的账户（外部连接没有账户）。成员已被过滤掉、
// 账户已停用或没有凭据时不可用。
func boundMember(rt gateway.ModelRoute, b gateway.ContinuationBinding) (gateway.ModelRoute, bool) {
	for i, m := range rt.Members {
		if i >= len(rt.MemberIndexes) || rt.MemberIndexes[i] != b.MemberIndex || m.ProviderID != b.ProviderID {
			continue
		}
		switch {
		case m.ConnectionCredential && b.AccountID != "":
			return gateway.ModelRoute{}, false
		case !m.ConnectionCredential && !slices.Contains(m.Accounts, b.AccountID):
			return gateway.ModelRoute{}, false
		case !m.ConnectionCredential:
			m.Accounts = []string{b.AccountID}
		}
		out := gateway.ModelRoute{
			RouteGroupID: rt.RouteGroupID, ModelSlug: rt.ModelSlug, RevisionID: rt.RevisionID, Strategy: rt.Strategy, Members: []route.Member{m},
			MemberIndexes: []int{b.MemberIndex}, BaseURLs: map[string]*url.URL{},
			AccountLimits: rt.AccountLimits, LoopGuard: rt.LoopGuard, StreamContinuation: rt.StreamContinuation,
			PIIMasking: rt.PIIMasking, ContentRoutingEnabled: rt.ContentRoutingEnabled, ContentRouting: rt.ContentRouting,
			Policies: rt.Policies,
		}
		if base := rt.BaseURLs[m.ProviderID]; base != nil {
			out.BaseURLs[m.ProviderID] = base
		}
		if byProto := rt.ProviderURLs[m.ProviderID]; len(byProto) > 0 {
			out.ProviderURLs = map[string]map[wire.Protocol]gateway.ResolvedUpstreamURL{m.ProviderID: byProto}
		}
		if i < len(rt.Prices) {
			out.Prices = []*gateway.ModelPriceSnapshot{rt.Prices[i]}
		}
		return out, true
	}
	return gateway.ModelRoute{}, false
}
