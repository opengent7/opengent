package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"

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

// DetachedRouteGroup describes how a route group was updated when a referenced
// provider or model catalog entry was deleted (Magpie-aligned auto-detach).
type DetachedRouteGroup struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ModelSlug string `json:"model_slug"`
	Action    string `json:"action"` // republished | disabled | draft_updated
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
			// Fallback for legacy refs that no longer match any surviving member after pruning.
			newManualRef = ""
			manualRefChanged = true
			if strategy == domain.RouteStrategyManual {
				manualPickRemoved = true
			}
		}
	} else if strategy == domain.RouteStrategyManual {
		// When strategy=manual has no explicit manual_member_ref, the first enabled member is the active pick.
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

// detachFromRouteGroupsTx removes all references to a deleted provider or catalog entry from
// every route group in the tenant inside the caller's transaction:
//   - Draft members, manual_member_ref, and content_routing rules/decision_model are pruned cleanly.
//   - Published route groups with usable surviving members (and whose manual pick was not removed)
//     are seamlessly republished as a new revision so traffic stays uninterrupted.
//   - Published route groups left without usable members, whose manual pick was removed, whose
//     auto-group provider count dropped below min_providers, or whose draft cannot be published
//     are automatically transitioned to disabled instead of blocking deletion.
func detachFromRouteGroupsTx(
	ctx context.Context,
	q *sqlc.Queries,
	clk clock.Clock,
	rec *audit.Recorder,
	tenantID, userID, reason string,
	matchMember func(domain.RouteMember) bool,
	matchDecision func(*domain.DecisionModelConfig) bool,
) ([]DetachedRouteGroup, error) {
	// Deterministic lock order matching ReconcileAutoGroups: auto-group lock -> scan -> sorted group IDs.
	if err := q.LockTenantModelRouteAutoGroups(ctx, tenantID); err != nil {
		return nil, err
	}
	groups, err := q.ListAllModelRouteGroups(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return nil, nil
	}

	// Pre-filter affected groups before taking per-group locks so unaffected groups are untouched.
	var candidateIDs []string
	anyAuto := false
	for _, g := range groups {
		affected, err := routeGroupAffected(ctx, q, tenantID, g, matchMember, matchDecision)
		if err != nil {
			return nil, err
		}
		if affected {
			candidateIDs = append(candidateIDs, g.ID)
			if g.ManagedMode == domain.RouteGroupManagedAuto {
				anyAuto = true
			}
		}
	}
	if len(candidateIDs) == 0 {
		return nil, nil
	}
	slices.SortFunc(candidateIDs, cmp.Compare)

	minAutoProviders := domain.DefaultAutoGroupMinProviders
	if anyAuto {
		policy, err := loadSecurityPolicy(ctx, q, tenantID)
		if err != nil {
			return nil, err
		}
		if policy.ModelGatewayAutoGroupMinProviders >= 1 {
			minAutoProviders = policy.ModelGatewayAutoGroupMinProviders
		}
	}

	detached := make([]DetachedRouteGroup, 0, len(candidateIDs))
	for _, gid := range candidateIDs {
		cur, err := lockRouteGroupForUpdate(ctx, q, tenantID, gid, resetCooldownPrepareTimeout)
		if errors.Is(err, pgx.ErrNoRows) || (err != nil && errs.From(err).Code == errs.CodeNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}

		rows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: tenantID, RouteGroupID: cur.ID})
		if err != nil {
			return nil, err
		}
		draftMembers := rowsToRouteMembers(rows)
		draftCR, err := domain.ParseContentRouting(cur.ContentRouting)
		if err != nil {
			return nil, err
		}
		pruned := pruneRouteGroupDraft(cur.Strategy, cur.ManualMemberRef, draftCR, draftMembers, matchMember, matchDecision)

		publishedAffected := false
		if cur.Status == domain.RouteGroupPublished && cur.PublishedRevisionID.Valid {
			prevRev, rerr := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{
				TenantID: tenantID, RouteGroupID: cur.ID, ID: cur.PublishedRevisionID.String,
			})
			if rerr != nil && !errors.Is(rerr, pgx.ErrNoRows) {
				return nil, rerr
			}
			if rerr == nil {
				publishedAffected = publishedRevisionMatches(prevRev.StrategySnapshot, prevRev.MembersSnapshot, matchMember, matchDecision)
			}
		}
		if !pruned.Changed && !publishedAffected {
			continue
		}

		if pruned.MembersChanged {
			if err := q.DeleteModelRouteMembers(ctx, sqlc.DeleteModelRouteMembersParams{TenantID: tenantID, RouteGroupID: cur.ID}); err != nil {
				return nil, err
			}
			for _, m := range pruned.Members {
				if err := q.CreateModelRouteMember(ctx, sqlc.CreateModelRouteMemberParams{
					ID: m.ID, TenantID: tenantID, RouteGroupID: cur.ID, ProviderID: m.ProviderID,
					BackendModel: m.BackendModel, BackendRouteRef: m.BackendRouteRef, Protocol: m.Protocol,
					Priority: m.Priority, Weight: m.Weight, Enabled: m.IsEnabled(), ReasoningEffort: m.ReasoningEffort,
				}); err != nil {
					return nil, err
				}
			}
		}

		updated := cur
		if pruned.Changed {
			arg := sqlc.UpdateModelRouteGroupDraftParams{
				TenantID:           tenantID,
				ID:                 cur.ID,
				KeepPublishedClean: false,
			}
			if pruned.ManualRefChanged {
				arg.ManualMemberRef = text(pruned.ManualMemberRef)
			}
			if pruned.ContentChanged {
				arg.ContentRouting = domain.MarshalContentRouting(pruned.ContentRouting)
			}
			updated, err = q.UpdateModelRouteGroupDraft(ctx, arg)
			if err != nil {
				return nil, err
			}
		}

		action := routeDetachActionDraftUpdated
		if cur.Status == domain.RouteGroupPublished {
			enabledCount, distinctProviders := countEnabledMembersAndProviders(pruned.Members)
			canRepublish := !pruned.ManualPickRemoved && enabledCount > 0 &&
				(cur.ManagedMode != domain.RouteGroupManagedAuto || distinctProviders >= minAutoProviders)

			republished := false
			if canRepublish {
				if _, _, perr := publishRouteGroupTx(ctx, q, clk, rec, tenantID, userID, updated, updated.DraftVersion); perr == nil {
					republished = true
					action = routeDetachActionRepublished
				} else if !isPublishFallbackErr(perr) {
					return nil, perr
				}
			}
			if !republished {
				if _, uerr := q.UpdateModelRouteGroupDraft(ctx, sqlc.UpdateModelRouteGroupDraftParams{
					TenantID:           tenantID,
					ID:                 cur.ID,
					Status:             text(domain.RouteGroupDisabled),
					KeepPublishedClean: false,
				}); uerr != nil {
					return nil, uerr
				}
				action = routeDetachActionDisabled
			}
		}

		if rec != nil {
			params := map[string]any{
				"reason":  reason,
				"action":  action,
				"members": membersParam(pruned.Members),
			}
			if action == routeDetachActionDisabled {
				params["status"] = domain.RouteGroupDisabled
			}
			if err := rec.Record(ctx, q, audit.Entry{
				TenantID:     tenantID,
				Action:       "updateModelRouteGroup",
				ResourceType: "model_route_group",
				ResourceID:   cur.ID,
				Params:       params,
			}); err != nil {
				return nil, err
			}
		}

		detached = append(detached, DetachedRouteGroup{
			ID:        cur.ID,
			Name:      cur.Name,
			ModelSlug: cur.ModelSlug,
			Action:    action,
		})
	}
	return detached, nil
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
