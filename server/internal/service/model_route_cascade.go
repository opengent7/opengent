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

func pickSupportedProtocol(p sqlc.ModelGatewayProvider, allowed []string) string {
	for _, proto := range allowed {
		if providerHasProtocolURL(p, proto) {
			return proto
		}
	}
	return ""
}

func pickUniqueSupportedProtocol(p sqlc.ModelGatewayProvider, allowed []string, members []domain.RouteMember, selfIdx int, cand domain.RouteMember) string {
	for _, proto := range allowed {
		if !providerHasProtocolURL(p, proto) {
			continue
		}
		dup := false
		for j, other := range members {
			if j == selfIdx {
				continue
			}
			if other.ProviderID == cand.ProviderID &&
				other.BackendModel == cand.BackendModel &&
				other.BackendRouteRef == cand.BackendRouteRef &&
				other.Protocol == proto {
				dup = true
				break
			}
		}
		if !dup {
			return proto
		}
	}
	return ""
}

func isActiveManualPick(strategy, manualMemberRef string, members []domain.RouteMember, idx int) bool {
	if strategy != domain.RouteStrategyManual {
		return false
	}
	if manualMemberRef != "" {
		return members[idx].ID != "" && members[idx].ID == manualMemberRef
	}
	for i, m := range members {
		if !m.IsEnabled() {
			continue
		}
		return i == idx
	}
	return false
}

func cascadeCatalogEntryUpdateTx(
	ctx context.Context,
	q *sqlc.Queries,
	clk clock.Clock,
	rec *audit.Recorder,
	tenantID, userID string,
	provider sqlc.ModelGatewayProvider,
	oldEntry, newEntry sqlc.ModelCatalogEntry,
) ([]DetachedRouteGroup, error) {
	identityChanged := oldEntry.BackendModel != newEntry.BackendModel || oldEntry.BackendRouteRef != newEntry.BackendRouteRef
	protocolsRemoved := false
	for _, p := range oldEntry.Protocols {
		if !slices.Contains(newEntry.Protocols, p) {
			protocolsRemoved = true
			break
		}
	}
	disabledNow := oldEntry.Enabled && !newEntry.Enabled
	if !identityChanged && !protocolsRemoved && !disabledNow {
		return nil, nil
	}

	matchMember := func(m domain.RouteMember) bool {
		return m.ProviderID == provider.ID &&
			m.BackendModel == oldEntry.BackendModel &&
			m.BackendRouteRef == oldEntry.BackendRouteRef
	}
	matchDecision := func(dm *domain.DecisionModelConfig) bool {
		return dm != nil &&
			dm.ProviderID == provider.ID &&
			dm.BackendModel == oldEntry.BackendModel &&
			oldEntry.BackendRouteRef == ""
	}

	return rewriteRouteGroupsTx(ctx, q, clk, rec, tenantID, userID, "catalog_entry_updated",
		matchMember, matchDecision,
		func(strategy, manualRef string, draftMembers []domain.RouteMember, draftCR *domain.ContentRoutingPolicy) routeGroupRewrite {
			rw := routeGroupRewrite{
				Members:        make([]domain.RouteMember, len(draftMembers)),
				ContentRouting: draftCR,
			}
			copy(rw.Members, draftMembers)
			for i, m := range draftMembers {
				if !matchMember(m) {
					continue
				}
				cp := m
				if identityChanged {
					cp.BackendModel = newEntry.BackendModel
					cp.BackendRouteRef = newEntry.BackendRouteRef
				}
				wasEnabled := cp.IsEnabled()
				if !newEntry.Enabled {
					if wasEnabled {
						en := false
						cp.Enabled = &en
						if isActiveManualPick(strategy, manualRef, draftMembers, i) {
							rw.ManualPickDisabled = true
						}
					}
				} else if !slices.Contains(newEntry.Protocols, cp.Protocol) {
					if alt := pickUniqueSupportedProtocol(provider, newEntry.Protocols, rw.Members, i, cp); alt != "" {
						cp.Protocol = alt
					} else if wasEnabled {
						en := false
						cp.Enabled = &en
						if isActiveManualPick(strategy, manualRef, draftMembers, i) {
							rw.ManualPickDisabled = true
						}
					}
				}
				if cp.BackendModel != m.BackendModel || cp.BackendRouteRef != m.BackendRouteRef ||
					cp.Protocol != m.Protocol || cp.IsEnabled() != m.IsEnabled() {
					rw.MembersChanged = true
					rw.Members[i] = cp
				}
			}

			if draftCR != nil && draftCR.DecisionModel != nil && matchDecision(draftCR.DecisionModel) {
				cloned := *draftCR
				dm := *draftCR.DecisionModel
				if !newEntry.Enabled || newEntry.BackendRouteRef != "" {
					cloned.DecisionModel = nil
					rw.ContentChanged = true
				} else {
					dm.BackendModel = newEntry.BackendModel
					if !slices.Contains(newEntry.Protocols, dm.Protocol) {
						if alt := pickSupportedProtocol(provider, newEntry.Protocols); alt != "" {
							dm.Protocol = alt
						} else {
							cloned.DecisionModel = nil
							rw.ContentChanged = true
						}
					}
					if cloned.DecisionModel != nil {
						if dm.BackendModel != draftCR.DecisionModel.BackendModel || dm.Protocol != draftCR.DecisionModel.Protocol {
							cloned.DecisionModel = &dm
							rw.ContentChanged = true
						}
					}
				}
				if rw.ContentChanged {
					if !cloned.Active() {
						rw.ContentRouting = nil
					} else {
						rw.ContentRouting = &cloned
					}
				}
			}
			return rw
		},
	)
}

func cascadeProviderUpdateTx(
	ctx context.Context,
	q *sqlc.Queries,
	clk clock.Clock,
	rec *audit.Recorder,
	tenantID, userID string,
	oldProv, newProv sqlc.ModelGatewayProvider,
) ([]DetachedRouteGroup, error) {
	pluginChanged := oldProv.PluginKey != newProv.PluginKey
	var removedProtos []string
	for _, proto := range []string{
		domain.GatewayProtocolChat,
		domain.GatewayProtocolResponses,
		domain.GatewayProtocolAnthropic,
		domain.GatewayProtocolGemini,
	} {
		if providerHasProtocolURL(oldProv, proto) && !providerHasProtocolURL(newProv, proto) {
			removedProtos = append(removedProtos, proto)
		}
	}
	if !pluginChanged && len(removedProtos) == 0 {
		return nil, nil
	}

	matchMember := func(m domain.RouteMember) bool {
		if m.ProviderID != newProv.ID {
			return false
		}
		return pluginChanged || !providerHasProtocolURL(newProv, m.Protocol)
	}
	matchDecision := func(dm *domain.DecisionModelConfig) bool {
		if dm == nil || dm.ProviderID != newProv.ID {
			return false
		}
		return pluginChanged || !providerHasProtocolURL(newProv, dm.Protocol)
	}

	catalogByModel := map[string][]string{}
	if len(removedProtos) > 0 {
		entries, err := q.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{
			TenantID: tenantID, ProviderIds: []string{newProv.ID},
		})
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			catalogByModel[e.BackendModel+"\x00"+e.BackendRouteRef] = e.Protocols
		}
	}

	return rewriteRouteGroupsTx(ctx, q, clk, rec, tenantID, userID, "provider_updated",
		matchMember, matchDecision,
		func(strategy, manualRef string, draftMembers []domain.RouteMember, draftCR *domain.ContentRoutingPolicy) routeGroupRewrite {
			rw := routeGroupRewrite{
				Members:        make([]domain.RouteMember, len(draftMembers)),
				ContentRouting: draftCR,
			}
			copy(rw.Members, draftMembers)
			for i, m := range draftMembers {
				if m.ProviderID != newProv.ID || providerHasProtocolURL(newProv, m.Protocol) {
					continue
				}
				cp := m
				entryProtos := catalogByModel[m.BackendModel+"\x00"+m.BackendRouteRef]
				if alt := pickUniqueSupportedProtocol(newProv, entryProtos, rw.Members, i, cp); alt != "" {
					cp.Protocol = alt
				} else if cp.IsEnabled() {
					en := false
					cp.Enabled = &en
					if isActiveManualPick(strategy, manualRef, draftMembers, i) {
						rw.ManualPickDisabled = true
					}
				}
				if cp.Protocol != m.Protocol || cp.IsEnabled() != m.IsEnabled() {
					rw.MembersChanged = true
					rw.Members[i] = cp
				}
			}

			if draftCR != nil && draftCR.DecisionModel != nil && draftCR.DecisionModel.ProviderID == newProv.ID &&
				!providerHasProtocolURL(newProv, draftCR.DecisionModel.Protocol) {
				cloned := *draftCR
				dm := *draftCR.DecisionModel
				entryProtos := catalogByModel[dm.BackendModel+"\x00"]
				if alt := pickSupportedProtocol(newProv, entryProtos); alt != "" {
					dm.Protocol = alt
					cloned.DecisionModel = &dm
				} else {
					cloned.DecisionModel = nil
				}
				rw.ContentChanged = true
				if !cloned.Active() {
					rw.ContentRouting = nil
				} else {
					rw.ContentRouting = &cloned
				}
			}
			return rw
		},
	)
}

type routeGroupRewrite struct {
	Members            []domain.RouteMember
	MembersChanged     bool
	ManualMemberRef    string
	ManualRefChanged   bool
	ContentRouting     *domain.ContentRoutingPolicy
	ContentChanged     bool
	ManualPickDisabled bool
}

func (r routeGroupRewrite) changed() bool {
	return r.MembersChanged || r.ManualRefChanged || r.ContentChanged
}

func rewriteRouteGroupsTx(
	ctx context.Context,
	q *sqlc.Queries,
	clk clock.Clock,
	rec *audit.Recorder,
	tenantID, userID, reason string,
	matchMember func(domain.RouteMember) bool,
	matchDecision func(*domain.DecisionModelConfig) bool,
	transform func(strategy, manualRef string, members []domain.RouteMember, cr *domain.ContentRoutingPolicy) routeGroupRewrite,
) ([]DetachedRouteGroup, error) {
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

	allMemberRows, err := q.ListAllModelRouteMembers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	membersByGroup := groupRouteMembersByGroupID(allMemberRows)
	pubRevs, err := q.ListPublishedModelRouteRevisions(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	pubRevByGroup := make(map[string]sqlc.ModelRouteRevision, len(pubRevs))
	for _, r := range pubRevs {
		pubRevByGroup[r.RouteGroupID] = r
	}

	var candidateIDs []string
	anyAuto := false
	for _, g := range groups {
		var pubRev *sqlc.ModelRouteRevision
		if g.Status == domain.RouteGroupPublished && g.PublishedRevisionID.Valid {
			if r, ok := pubRevByGroup[g.ID]; ok && r.ID == g.PublishedRevisionID.String {
				pubRev = &r
			}
		}
		affected, err := routeGroupAffectedPreloaded(g, membersByGroup[g.ID], pubRev, matchMember, matchDecision)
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

	updatedGroups := make([]DetachedRouteGroup, 0, len(candidateIDs))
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

		rw := transform(cur.Strategy, cur.ManualMemberRef, draftMembers, draftCR)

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
		if !rw.changed() && !publishedAffected {
			continue
		}

		if rw.MembersChanged {
			if err := q.DeleteModelRouteMembers(ctx, sqlc.DeleteModelRouteMembersParams{TenantID: tenantID, RouteGroupID: cur.ID}); err != nil {
				return nil, err
			}
			if err := insertModelRouteMembersBatch(ctx, q, tenantID, cur.ID, rw.Members); err != nil {
				return nil, err
			}
		}

		updated := cur
		if rw.changed() {
			arg := sqlc.UpdateModelRouteGroupDraftParams{
				TenantID:           tenantID,
				ID:                 cur.ID,
				KeepPublishedClean: false,
			}
			if rw.ManualRefChanged {
				arg.ManualMemberRef = text(rw.ManualMemberRef)
			}
			if rw.ContentChanged {
				arg.ContentRouting = domain.MarshalContentRouting(rw.ContentRouting)
			}
			updated, err = q.UpdateModelRouteGroupDraft(ctx, arg)
			if err != nil {
				return nil, err
			}
		}

		action := routeDetachActionDraftUpdated
		if cur.Status == domain.RouteGroupPublished {
			enabledCount, distinctProviders := countEnabledMembersAndProviders(rw.Members)
			canRepublish := !rw.ManualPickDisabled && enabledCount > 0 &&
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
				"members": membersParam(rw.Members),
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

		updatedGroups = append(updatedGroups, DetachedRouteGroup{
			ID:        cur.ID,
			Name:      cur.Name,
			ModelSlug: cur.ModelSlug,
			Action:    action,
		})
	}
	return updatedGroups, nil
}

func updateGatewayPoliciesForUpdateTx(
	ctx context.Context,
	q *sqlc.Queries,
	rec *audit.Recorder,
	tenantID string,
	rewrite func(row sqlc.ModelGatewayPolicy) (enabled bool, conditions, actions []byte, params map[string]any, changed bool, err error),
) (int, error) {
	rows, err := q.ListAllModelGatewayPoliciesForUpdate(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	updatedCount := 0
	for _, row := range rows {
		enabled, conditions, actions, params, changed, err := rewrite(row)
		if err != nil {
			return updatedCount, err
		}
		if !changed {
			continue
		}
		if _, err := q.UpdateModelGatewayPolicy(ctx, sqlc.UpdateModelGatewayPolicyParams{
			TenantID:    tenantID,
			ID:          row.ID,
			Name:        row.Name,
			Description: row.Description,
			Enabled:     enabled,
			Priority:    row.Priority,
			Mode:        row.Mode,
			Conditions:  conditions,
			Actions:     actions,
		}); err != nil {
			return updatedCount, err
		}
		updatedCount++
		if rec != nil {
			if err := rec.Record(ctx, q, audit.Entry{
				TenantID:     tenantID,
				Action:       "updateModelGatewayPolicy",
				ResourceType: "model_gateway_policy",
				ResourceID:   row.ID,
				Params:       params,
			}); err != nil {
				return updatedCount, err
			}
		}
	}
	return updatedCount, nil
}

func updateVirtualKeyBindingsForUpdateTx(
	ctx context.Context,
	q *sqlc.Queries,
	rec *audit.Recorder,
	tenantID string,
	rewrite func(k sqlc.ModelVirtualKey) (routeGroupIDs, modelPatterns []string, params map[string]any, changed bool),
) (int, error) {
	rows, err := q.ListActiveModelVirtualKeysWithBindingsForUpdate(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	updatedCount := 0
	for _, k := range rows {
		routeGroupIDs, modelPatterns, params, changed := rewrite(k)
		if !changed {
			continue
		}
		if err := q.UpdateModelVirtualKeyBindings(ctx, sqlc.UpdateModelVirtualKeyBindingsParams{
			TenantID:      tenantID,
			ID:            k.ID,
			RouteGroupIds: routeGroupIDs,
			ModelPatterns: modelPatterns,
		}); err != nil {
			return updatedCount, err
		}
		updatedCount++
		if rec != nil {
			if err := rec.Record(ctx, q, audit.Entry{
				TenantID:     tenantID,
				Action:       "updateModelVirtualKey",
				ResourceType: "model_virtual_key",
				ResourceID:   k.ID,
				Params:       params,
			}); err != nil {
				return updatedCount, err
			}
		}
	}
	return updatedCount, nil
}

func removeExactString(list []string, target string) ([]string, bool) {
	if !slices.Contains(list, target) {
		return list, false
	}
	out := make([]string, 0, len(list))
	for _, id := range list {
		if id != target {
			out = append(out, id)
		}
	}
	return out, true
}

func cleanupPoliciesForDeletedProviderTx(
	ctx context.Context,
	q *sqlc.Queries,
	rec *audit.Recorder,
	tenantID, providerID string,
) (int, error) {
	return updateGatewayPoliciesForUpdateTx(ctx, q, rec, tenantID, func(row sqlc.ModelGatewayPolicy) (bool, []byte, []byte, map[string]any, bool, error) {
		var acts domain.ModelGatewayPolicyActions
		if len(row.Actions) > 0 {
			if err := json.Unmarshal(row.Actions, &acts); err != nil {
				return false, nil, nil, nil, false, nil
			}
		}
		filtered, changed := removeExactString(acts.PreferProviderIDs, providerID)
		if !changed {
			return false, nil, nil, nil, false, nil
		}
		acts.PreferProviderIDs = filtered
		hasAction := acts.Deny || acts.CapMaxTokens != nil || acts.SetReasoningEffort != "" ||
			len(acts.PreferProviderIDs) > 0 || acts.RequirePIIRedaction || acts.InjectSystemPrompt != nil
		enabled := row.Enabled
		if !hasAction {
			enabled = false
		}
		actsJSON, err := json.Marshal(acts)
		if err != nil {
			return false, nil, nil, nil, false, err
		}
		params := map[string]any{
			"reason":              "provider_deleted",
			"removed_provider_id": providerID,
		}
		if enabled != row.Enabled {
			params["enabled"] = enabled
		}
		return enabled, row.Conditions, actsJSON, params, true, nil
	})
}

func cleanupReferencesForDeletedRouteGroupTx(
	ctx context.Context,
	q *sqlc.Queries,
	rec *audit.Recorder,
	tenantID, groupID string,
) (policiesUpdated, keysUpdated int, err error) {
	policiesUpdated, err = updateGatewayPoliciesForUpdateTx(ctx, q, rec, tenantID, func(row sqlc.ModelGatewayPolicy) (bool, []byte, []byte, map[string]any, bool, error) {
		var cond domain.ModelGatewayPolicyConditions
		if len(row.Conditions) > 0 {
			if uerr := json.Unmarshal(row.Conditions, &cond); uerr != nil {
				return false, nil, nil, nil, false, nil
			}
		}
		filtered, changed := removeExactString(cond.RouteGroupIDs, groupID)
		if !changed {
			return false, nil, nil, nil, false, nil
		}
		cond.RouteGroupIDs = filtered
		enabled := row.Enabled
		if len(filtered) == 0 {
			enabled = false
		}
		condJSON, merr := json.Marshal(cond)
		if merr != nil {
			return false, nil, nil, nil, false, merr
		}
		params := map[string]any{
			"reason":                 "route_group_deleted",
			"removed_route_group_id": groupID,
		}
		if enabled != row.Enabled {
			params["enabled"] = enabled
		}
		return enabled, condJSON, row.Actions, params, true, nil
	})
	if err != nil {
		return policiesUpdated, 0, err
	}

	keysUpdated, err = updateVirtualKeyBindingsForUpdateTx(ctx, q, rec, tenantID, func(k sqlc.ModelVirtualKey) ([]string, []string, map[string]any, bool) {
		remaining, changed := removeExactString(k.RouteGroupIds, groupID)
		if !changed || len(remaining) == 0 {
			return nil, nil, nil, false
		}
		return remaining, k.ModelPatterns, map[string]any{
			"reason":                 "route_group_deleted",
			"removed_route_group_id": groupID,
		}, true
	})
	return policiesUpdated, keysUpdated, err
}

func replaceExactString(list []string, oldVal, newVal string) ([]string, bool) {
	if !slices.Contains(list, oldVal) {
		return list, false
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		v := item
		if v == oldVal {
			v = newVal
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out, true
}

func renameRouteGroupSlugReferencesTx(
	ctx context.Context,
	q *sqlc.Queries,
	rec *audit.Recorder,
	tenantID, oldSlug, newSlug string,
) (policiesUpdated, keysUpdated int, err error) {
	if oldSlug == "" || newSlug == "" || oldSlug == newSlug {
		return 0, 0, nil
	}
	policiesUpdated, err = updateGatewayPoliciesForUpdateTx(ctx, q, rec, tenantID, func(row sqlc.ModelGatewayPolicy) (bool, []byte, []byte, map[string]any, bool, error) {
		var cond domain.ModelGatewayPolicyConditions
		if len(row.Conditions) > 0 {
			if uerr := json.Unmarshal(row.Conditions, &cond); uerr != nil {
				return false, nil, nil, nil, false, nil
			}
		}
		nextSlugs, changed := replaceExactString(cond.ModelSlugs, oldSlug, newSlug)
		if !changed {
			return false, nil, nil, nil, false, nil
		}
		cond.ModelSlugs = nextSlugs
		condJSON, merr := json.Marshal(cond)
		if merr != nil {
			return false, nil, nil, nil, false, merr
		}
		return row.Enabled, condJSON, row.Actions, map[string]any{
			"reason":         "route_group_renamed",
			"old_model_slug": oldSlug,
			"new_model_slug": newSlug,
		}, true, nil
	})
	if err != nil {
		return policiesUpdated, 0, err
	}

	keysUpdated, err = updateVirtualKeyBindingsForUpdateTx(ctx, q, rec, tenantID, func(k sqlc.ModelVirtualKey) ([]string, []string, map[string]any, bool) {
		nextPatterns, changed := replaceExactString(k.ModelPatterns, oldSlug, newSlug)
		if !changed {
			return nil, nil, nil, false
		}
		return k.RouteGroupIds, nextPatterns, map[string]any{
			"reason":         "route_group_renamed",
			"old_model_slug": oldSlug,
			"new_model_slug": newSlug,
		}, true
	})
	return policiesUpdated, keysUpdated, err
}
