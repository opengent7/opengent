package service

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	routeDetachActionRepublished  = "republished"
	routeDetachActionDisabled     = "disabled"
	routeDetachActionDraftUpdated = "draft_updated"
)

type DetachedRouteGroup struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ModelSlug string `json:"model_slug"`
	Action    string `json:"action"`
}

type prunedRouteDraft struct {
	Members           []domain.RouteMember
	MembersChanged    bool
	ManualMemberRef   string
	ManualRefChanged  bool
	ManualPickRemoved bool
	ContentRouting    *domain.ContentRoutingPolicy
	ContentChanged    bool
	Changed           bool
}

func pruneRouteGroupDraft(
	strategy, manualMemberRef string,
	cr *domain.ContentRoutingPolicy,
	members []domain.RouteMember,
	matchMember func(domain.RouteMember) bool,
	matchDecision func(*domain.DecisionModelConfig) bool,
) prunedRouteDraft {
	kept := make([]domain.RouteMember, 0, len(members))
	oldIdxToNewIdx := make(map[int]int, len(members))
	idToNewIdx := make(map[string]int, len(members))
	removedIDs := map[string]bool{}
	membersChanged := false

	for i, m := range members {
		if matchMember != nil && matchMember(m) {
			membersChanged = true
			if m.ID != "" {
				removedIDs[m.ID] = true
			}
			continue
		}
		newIdx := len(kept)
		oldIdxToNewIdx[i] = newIdx
		if m.ID != "" {
			idToNewIdx[m.ID] = newIdx
		}
		cp := m
		cp.Priority = int32(newIdx) //nolint:gosec // bounded by MaxRouteMembers
		if cp.Priority != m.Priority {
			membersChanged = true
		}
		kept = append(kept, cp)
	}

	newManualRef := manualMemberRef
	manualRefChanged := false
	manualPickRemoved := false
	if newManualRef != "" {
		if removedIDs[newManualRef] {
			newManualRef = ""
			manualRefChanged = true
			if strategy == domain.RouteStrategyManual {
				manualPickRemoved = true
			}
		} else if _, ok := idToNewIdx[newManualRef]; !ok && membersChanged {
			newManualRef = ""
			manualRefChanged = true
			if strategy == domain.RouteStrategyManual {
				manualPickRemoved = true
			}
		}
	} else if strategy == domain.RouteStrategyManual {
		for _, m := range members {
			if !m.IsEnabled() {
				continue
			}
			if matchMember != nil && matchMember(m) {
				manualPickRemoved = true
			}
			break
		}
	}

	var newCR *domain.ContentRoutingPolicy
	contentChanged := false
	if cr.Active() {
		cloned := &domain.ContentRoutingPolicy{
			DecisionModel: cr.DecisionModel,
		}
		if cloned.DecisionModel != nil && matchDecision != nil && matchDecision(cloned.DecisionModel) {
			cloned.DecisionModel = nil
			contentChanged = true
		}
		if len(cr.Rules) > 0 {
			rules := make([]domain.ContentRoutingRule, 0, len(cr.Rules))
			for _, r := range cr.Rules {
				if r.TargetMemberRef != "" {
					newIdx, ok := idToNewIdx[r.TargetMemberRef]
					if !ok {
						contentChanged = true
						continue
					}
					if r.TargetMemberIndex != newIdx {
						r.TargetMemberIndex = newIdx
						contentChanged = true
					}
					rules = append(rules, r)
					continue
				}
				newIdx, ok := oldIdxToNewIdx[r.TargetMemberIndex]
				if !ok {
					contentChanged = true
					continue
				}
				if r.TargetMemberIndex != newIdx {
					r.TargetMemberIndex = newIdx
					contentChanged = true
				}
				rules = append(rules, r)
			}
			cloned.Rules = rules
		}
		if cloned.Active() {
			newCR = cloned
		}
	}

	return prunedRouteDraft{
		Members:           kept,
		MembersChanged:    membersChanged,
		ManualMemberRef:   newManualRef,
		ManualRefChanged:  manualRefChanged,
		ManualPickRemoved: manualPickRemoved,
		ContentRouting:    newCR,
		ContentChanged:    contentChanged,
		Changed:           membersChanged || manualRefChanged || contentChanged,
	}
}

func publishedRevisionMatches(
	strategyRaw, membersRaw []byte,
	matchMember func(domain.RouteMember) bool,
	matchDecision func(*domain.DecisionModelConfig) bool,
) bool {
	if matchMember != nil && len(membersRaw) > 0 {
		var members []domain.RouteMember
		if json.Unmarshal(membersRaw, &members) == nil {
			for _, m := range members {
				if matchMember(m) {
					return true
				}
			}
		}
	}
	if matchDecision != nil && len(strategyRaw) > 0 {
		var snap domain.RouteStrategySnapshot
		if json.Unmarshal(strategyRaw, &snap) == nil && snap.ContentRouting != nil && snap.ContentRouting.DecisionModel != nil {
			if matchDecision(snap.ContentRouting.DecisionModel) {
				return true
			}
		}
	}
	return false
}

func countEnabledMembersAndProviders(members []domain.RouteMember) (enabledCount, distinctProviders int) {
	seen := map[string]bool{}
	for _, m := range members {
		if !m.IsEnabled() {
			continue
		}
		enabledCount++
		if !seen[m.ProviderID] {
			seen[m.ProviderID] = true
			distinctProviders++
		}
	}
	return enabledCount, distinctProviders
}

func isPublishFallbackErr(err error) bool {
	if err == nil {
		return false
	}
	e := errs.From(err)
	return e.Code == errs.CodeInvalidState || e.Code == errs.CodeInvalidArgument
}

func detachFromRouteGroupsTx(
	ctx context.Context,
	q *sqlc.Queries,
	clk clock.Clock,
	rec *audit.Recorder,
	tenantID, userID, reason string,
	matchMember func(domain.RouteMember) bool,
	matchDecision func(*domain.DecisionModelConfig) bool,
) ([]DetachedRouteGroup, error) {
	return rewriteRouteGroupsTx(
		ctx, q, clk, rec, tenantID, userID, reason, matchMember, matchDecision,
		func(strategy, manualRef string, members []domain.RouteMember, cr *domain.ContentRoutingPolicy) routeGroupRewrite {
			pruned := pruneRouteGroupDraft(strategy, manualRef, cr, members, matchMember, matchDecision)
			return routeGroupRewrite{
				Members:            pruned.Members,
				MembersChanged:     pruned.MembersChanged,
				ManualMemberRef:    pruned.ManualMemberRef,
				ManualRefChanged:   pruned.ManualRefChanged,
				ContentRouting:     pruned.ContentRouting,
				ContentChanged:     pruned.ContentChanged,
				ManualPickDisabled: pruned.ManualPickRemoved,
			}
		},
	)
}

func routeGroupAffected(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID string,
	g sqlc.ModelRouteGroup,
	matchMember func(domain.RouteMember) bool,
	matchDecision func(*domain.DecisionModelConfig) bool,
) (bool, error) {
	if matchDecision != nil {
		cr, err := domain.ParseContentRouting(g.ContentRouting)
		if err != nil {
			return false, err
		}
		if cr != nil && cr.DecisionModel != nil && matchDecision(cr.DecisionModel) {
			return true, nil
		}
	}
	if matchMember != nil {
		rows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: tenantID, RouteGroupID: g.ID})
		if err != nil {
			return false, err
		}
		for _, m := range rowsToRouteMembers(rows) {
			if matchMember(m) {
				return true, nil
			}
		}
	}
	if g.Status == domain.RouteGroupPublished && g.PublishedRevisionID.Valid {
		rev, err := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{
			TenantID: tenantID, RouteGroupID: g.ID, ID: g.PublishedRevisionID.String,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if err == nil && publishedRevisionMatches(rev.StrategySnapshot, rev.MembersSnapshot, matchMember, matchDecision) {
			return true, nil
		}
	}
	return false, nil
}

func detachedRouteGroupsAuditParam(detached []DetachedRouteGroup) []map[string]any {
	out := make([]map[string]any, 0, len(detached))
	for _, d := range detached {
		out = append(out, map[string]any{
			"id":         d.ID,
			"model_slug": d.ModelSlug,
			"action":     d.Action,
		})
	}
	return out
}
