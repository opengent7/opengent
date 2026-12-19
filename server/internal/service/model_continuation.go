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

var errInvalidContinuation = errors.New("invalid model continuation binding")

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

func (s *CredentialService) ResolveContinuationRoute(ctx context.Context, caller gateway.Upstream, model string, b gateway.ContinuationBinding) (gateway.ModelRoute, error) {
	var out gateway.ModelRoute
	if caller.TenantID == "" || caller.ProjectID == "" || model == "" {
		return out, gateway.ErrContinuationRevoked
	}
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: caller.TenantID, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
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
		rt, err := s.buildModelRoute(ctx, q, tx, caller, g.ID, g.ModelSlug, rev.ID, rev.StrategySnapshot, rev.MembersSnapshot)
		if err != nil {
			return err
		}
		rt.PIIMaskingOverride = domain.NormalizeRoutePIIOverride(g.PiiMaskingOverride)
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
			PIIMasking: rt.PIIMasking, PIIMaskingOverride: rt.PIIMaskingOverride, PIIConfig: rt.PIIConfig,
			ContentRoutingEnabled: rt.ContentRoutingEnabled, ContentRouting: rt.ContentRouting,
			Policies: rt.Policies, D129: rt.D129,
		}
		if base := rt.BaseURLs[m.ProviderID]; base != nil {
			out.BaseURLs[m.ProviderID] = base
		}
		if byProto := rt.ProviderURLs[m.ProviderID]; len(byProto) > 0 {
			out.ProviderURLs = map[string]map[wire.Protocol]gateway.ResolvedUpstreamURL{m.ProviderID: byProto}
		}
		if updatedAt, ok := rt.ProviderUpdatedAt[m.ProviderID]; ok && !updatedAt.IsZero() {
			out.ProviderUpdatedAt = map[string]time.Time{m.ProviderID: updatedAt}
		}
		if !m.ConnectionCredential && b.AccountID != "" {
			if meta, ok := rt.AccountMeta[b.AccountID]; ok {
				out.AccountMeta = map[string]gateway.AccountRouteMeta{b.AccountID: meta}
			}
		}
		if i < len(rt.Prices) {
			out.Prices = []*gateway.ModelPriceSnapshot{rt.Prices[i]}
		}
		return out, true
	}
	return gateway.ModelRoute{}, false
}
