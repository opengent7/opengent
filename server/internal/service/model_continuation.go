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

var (
	_ gateway.ContinuationResolver     = (*CredentialService)(nil)
	_ gateway.FastContinuationResolver = (*CredentialService)(nil)
)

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

func (s *CredentialService) continuationClock(nowFn func() time.Time) func() time.Time {
	if nowFn != nil {
		return func() time.Time { return nowFn().UTC() }
	}
	return func() time.Time { return s.now().UTC() }
}

func (s *CredentialService) LookupContinuation(ctx context.Context, c gateway.ContinuationCaller, responseHash string, now time.Time) (gateway.ContinuationBinding, error) {
	callerID, ok := continuationCallerID(c)
	if !ok || len(responseHash) != 64 {
		return gateway.ContinuationBinding{}, gateway.ErrContinuationNotFound
	}
	started := time.Now()
	useServiceClock := now.IsZero() || s.clk != nil
	queryNow := now.UTC()
	if now.IsZero() {
		queryNow = s.now().UTC()
	}
	var row sqlc.GetModelContinuationBindingRow
	err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: c.TenantID, ReadOnly: true, RepeatableRead: true}, func(q *sqlc.Queries) error {
		var err error
		row, err = q.GetModelContinuationBinding(ctx, sqlc.GetModelContinuationBindingParams{
			TenantID: c.TenantID, ResponseHash: responseHash, ProjectID: c.ProjectID, UserID: c.UserID, CallerKind: c.CallerKind,
			CallerID: callerID, Now: ts(queryNow),
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.ContinuationBinding{}, gateway.ErrContinuationNotFound
	}
	if err != nil {
		return gateway.ContinuationBinding{}, fmt.Errorf("look up model continuation: %w", err)
	}
	expiresAt := row.ExpiresAt.Time.UTC()
	checkNow := queryNow.Add(time.Since(started))
	if useServiceClock {
		checkNow = s.now().UTC()
	}
	if !row.ExpiresAt.Valid || !domain.ContinuationLive(expiresAt, queryNow) || !domain.ContinuationLive(expiresAt, checkNow) {
		return gateway.ContinuationBinding{}, gateway.ErrContinuationNotFound
	}
	return gateway.ContinuationBinding{
		ResponseHash: responseHash, RouteGroupID: row.RouteGroupID, RevisionID: row.RevisionID, MemberIndex: int(row.MemberIndex),
		ProviderID: row.ProviderID, AccountID: row.AccountID, ExpiresAt: expiresAt,
	}, nil
}

func (s *CredentialService) LookupAndResolveContinuation(ctx context.Context, c gateway.ContinuationCaller, model, responseHash string, nowFn func() time.Time) (gateway.ModelRoute, error) {
	callerID, ok := continuationCallerID(c)
	if !ok || len(responseHash) != 64 {
		return gateway.ModelRoute{}, gateway.ErrContinuationNotFound
	}
	liveNow := s.continuationClock(nowFn)
	queryNow := liveNow()
	var row sqlc.GetModelContinuationWithGroupAndRevisionRow
	err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: c.TenantID, ReadOnly: true, RepeatableRead: true}, func(q *sqlc.Queries) error {
		var err error
		row, err = q.GetModelContinuationWithGroupAndRevision(ctx, sqlc.GetModelContinuationWithGroupAndRevisionParams{
			TenantID: c.TenantID, ResponseHash: responseHash, ProjectID: c.ProjectID, UserID: c.UserID, CallerKind: c.CallerKind,
			CallerID: callerID, Now: ts(queryNow),
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.ModelRoute{}, gateway.ErrContinuationNotFound
	}
	if err != nil {
		return gateway.ModelRoute{}, fmt.Errorf("look up model continuation: %w", err)
	}
	expiresAt := row.ExpiresAt.Time.UTC()
	if !row.ExpiresAt.Valid || !domain.ContinuationLive(expiresAt, liveNow()) {
		return gateway.ModelRoute{}, gateway.ErrContinuationNotFound
	}
	if model == "" {
		return gateway.ModelRoute{}, gateway.ErrContinuationRevoked
	}
	if err := validateContinuationGroupAndRevision(
		c.TenantID, c.ProjectID, model,
		row.GroupFound, row.GroupStatus, row.GroupModelSlug, row.GroupAllowedProjectIds,
		row.TenantFound, row.TenantSecurityPolicy,
		row.RevisionFound,
	); err != nil {
		if !errors.Is(err, gateway.ErrContinuationRevoked) && !errors.Is(err, gateway.ErrContinuationModelMismatch) {
			return gateway.ModelRoute{}, fmt.Errorf("resolve model continuation route: %w", err)
		}
		return gateway.ModelRoute{}, err
	}
	b := gateway.ContinuationBinding{
		ResponseHash: responseHash,
		RouteGroupID: row.RouteGroupID,
		RevisionID:   row.RevisionID,
		MemberIndex:  int(row.MemberIndex),
		ProviderID:   row.ProviderID,
		AccountID:    row.AccountID,
		ExpiresAt:    expiresAt,
	}
	caller := gateway.Upstream{TenantID: c.TenantID, ProjectID: c.ProjectID, UserID: c.UserID}
	return s.finishContinuationRoute(ctx, caller, model, b, row.StrategySnapshot, row.MembersSnapshot, liveNow)
}

func (s *CredentialService) ResolveContinuationRoute(ctx context.Context, caller gateway.Upstream, model string, b gateway.ContinuationBinding) (gateway.ModelRoute, error) {
	if caller.TenantID == "" || caller.ProjectID == "" || model == "" {
		return gateway.ModelRoute{}, gateway.ErrContinuationRevoked
	}
	var liveNow func() time.Time
	if s.clk != nil {
		liveNow = func() time.Time { return s.clk.Now().UTC() }
	}
	if liveNow != nil && !b.ExpiresAt.IsZero() && !domain.ContinuationLive(b.ExpiresAt, liveNow()) {
		return gateway.ModelRoute{}, gateway.ErrContinuationNotFound
	}
	var (
		g           sqlc.ModelRouteGroup
		groupFound  bool
		rev         sqlc.ModelRouteRevision
		revFound    bool
		policyRaw   []byte
		tenantFound bool
	)
	err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: caller.TenantID, ReadOnly: true, RepeatableRead: true},
		func(q *sqlc.Queries) error {
			var err error
			g, err = q.GetModelRouteGroup(ctx, sqlc.GetModelRouteGroupParams{TenantID: caller.TenantID, ID: b.RouteGroupID})
			if errors.Is(err, pgx.ErrNoRows) {
				groupFound = false
				return nil
			}
			if err != nil {
				return err
			}
			groupFound = true
			return nil
		},
		func(q *sqlc.Queries) error {
			var err error
			rev, err = q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{TenantID: caller.TenantID, RouteGroupID: b.RouteGroupID, ID: b.RevisionID})
			if errors.Is(err, pgx.ErrNoRows) {
				revFound = false
				return nil
			}
			if err != nil {
				return err
			}
			revFound = true
			return nil
		},
		func(q *sqlc.Queries) error {
			var err error
			policyRaw, err = q.GetTenantSecurityPolicy(ctx, caller.TenantID)
			if errors.Is(err, pgx.ErrNoRows) {
				tenantFound = false
				return nil
			}
			if err != nil {
				return err
			}
			tenantFound = true
			return nil
		},
	)
	if err != nil {
		return gateway.ModelRoute{}, fmt.Errorf("resolve model continuation route: %w", err)
	}
	if liveNow != nil && !b.ExpiresAt.IsZero() && !domain.ContinuationLive(b.ExpiresAt, liveNow()) {
		return gateway.ModelRoute{}, gateway.ErrContinuationNotFound
	}
	if err := validateContinuationGroupAndRevision(
		caller.TenantID, caller.ProjectID, model,
		groupFound, g.Status, g.ModelSlug, g.AllowedProjectIds,
		tenantFound, policyRaw,
		revFound,
	); err != nil {
		if !errors.Is(err, gateway.ErrContinuationRevoked) && !errors.Is(err, gateway.ErrContinuationModelMismatch) {
			return gateway.ModelRoute{}, fmt.Errorf("resolve model continuation route: %w", err)
		}
		return gateway.ModelRoute{}, err
	}
	return s.finishContinuationRoute(ctx, caller, model, b, rev.StrategySnapshot, rev.MembersSnapshot, liveNow)
}

func validateContinuationGroupAndRevision(
	tenantID, projectID, model string,
	groupFound bool,
	groupStatus, groupModelSlug string,
	allowedProjectIDs []string,
	tenantFound bool,
	tenantSecurityPolicyRaw []byte,
	revisionFound bool,
) error {
	if !groupFound || groupStatus != domain.RouteGroupPublished || !domain.ProjectAllowed(allowedProjectIDs, projectID) {
		return gateway.ErrContinuationRevoked
	}
	if groupModelSlug != model {
		if !tenantFound {
			return fmt.Errorf("load security policy of %s: %w", tenantID, pgx.ErrNoRows)
		}
		policy, err := domain.ParseSecurityPolicy(tenantSecurityPolicyRaw)
		if err != nil {
			return fmt.Errorf("decode security policy of %s: %w", tenantID, err)
		}
		if !policy.IgnoreContinuationModelMismatch() {
			return gateway.ErrContinuationModelMismatch
		}
	}
	if !revisionFound {
		return gateway.ErrContinuationRevoked
	}
	return nil
}

func (s *CredentialService) finishContinuationRoute(
	ctx context.Context,
	caller gateway.Upstream,
	requestedModel string,
	b gateway.ContinuationBinding,
	strategySnapshot, membersSnapshot []byte,
	liveNow func() time.Time,
) (gateway.ModelRoute, error) {
	rt, err := s.buildContinuationRouteReadBatch(ctx, caller, requestedModel, b, strategySnapshot, membersSnapshot, liveNow)
	if err != nil {
		if !errors.Is(err, gateway.ErrContinuationNotFound) &&
			!errors.Is(err, gateway.ErrContinuationRevoked) &&
			!errors.Is(err, gateway.ErrContinuationModelMismatch) {
			return gateway.ModelRoute{}, fmt.Errorf("resolve model continuation route: %w", err)
		}
		return gateway.ModelRoute{}, err
	}
	member, ok := boundMember(rt, b)
	if !ok {
		return gateway.ModelRoute{}, gateway.ErrContinuationRevoked
	}
	return member, nil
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
