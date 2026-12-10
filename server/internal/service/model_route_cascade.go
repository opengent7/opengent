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

// cascadeCatalogEntryUpdateTx propagates catalog entry identity (backend_model / backend_route_ref),
// protocol list, and enabled=false updates to all referencing route groups in the same transaction
// (D-137), automatically republishing affected published route groups or disabling them if no usable
// member remains.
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
		func(strategy, manualRef string, draftMembers []domain.RouteMember, draftCR *domain.ContentRoutingPolicy) (
			nextMembers []domain.RouteMember, membersChanged bool, nextCR *domain.ContentRoutingPolicy, crChanged bool, manualPickDisabled bool,
		) {
			nextMembers = make([]domain.RouteMember, len(draftMembers))
			copy(nextMembers, draftMembers)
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
							manualPickDisabled = true
						}
					}
				} else if !slices.Contains(newEntry.Protocols, cp.Protocol) {
					if alt := pickUniqueSupportedProtocol(provider, newEntry.Protocols, nextMembers, i, cp); alt != "" {
						cp.Protocol = alt
					} else if wasEnabled {
						en := false
						cp.Enabled = &en
						if isActiveManualPick(strategy, manualRef, draftMembers, i) {
							manualPickDisabled = true
						}
					}
				}
				if cp.BackendModel != m.BackendModel || cp.BackendRouteRef != m.BackendRouteRef ||
					cp.Protocol != m.Protocol || cp.IsEnabled() != m.IsEnabled() {
					membersChanged = true
					nextMembers[i] = cp
				}
			}

			nextCR = draftCR
			if draftCR != nil && draftCR.DecisionModel != nil && matchDecision(draftCR.DecisionModel) {
				cloned := *draftCR
				dm := *draftCR.DecisionModel
				if !newEntry.Enabled || newEntry.BackendRouteRef != "" {
					cloned.DecisionModel = nil
					crChanged = true
				} else {
					dm.BackendModel = newEntry.BackendModel
					if !slices.Contains(newEntry.Protocols, dm.Protocol) {
						if alt := pickSupportedProtocol(provider, newEntry.Protocols); alt != "" {
							dm.Protocol = alt
						} else {
							cloned.DecisionModel = nil
							crChanged = true
						}
					}
					if cloned.DecisionModel != nil {
						if dm.BackendModel != draftCR.DecisionModel.BackendModel || dm.Protocol != draftCR.DecisionModel.Protocol {
							cloned.DecisionModel = &dm
							crChanged = true
						}
					}
				}
				if crChanged {
					if !cloned.Active() {
						nextCR = nil
					} else {
						nextCR = &cloned
					}
				}
			}
			return nextMembers, membersChanged, nextCR, crChanged, manualPickDisabled
		},
	)
}

// cascadeProviderUpdateTx propagates provider plugin_key changes and removed protocol URLs to
// referencing route groups in the same transaction (D-137), remapping members to another supported
// protocol when available or disabling them cleanly, and republishing affected published route groups.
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
		func(strategy, manualRef string, draftMembers []domain.RouteMember, draftCR *domain.ContentRoutingPolicy) (
			nextMembers []domain.RouteMember, membersChanged bool, nextCR *domain.ContentRoutingPolicy, crChanged bool, manualPickDisabled bool,
		) {
			nextMembers = make([]domain.RouteMember, len(draftMembers))
			copy(nextMembers, draftMembers)
			for i, m := range draftMembers {
				if m.ProviderID != newProv.ID || providerHasProtocolURL(newProv, m.Protocol) {
					continue
				}
				cp := m
				entryProtos := catalogByModel[m.BackendModel+"\x00"+m.BackendRouteRef]
				if alt := pickUniqueSupportedProtocol(newProv, entryProtos, nextMembers, i, cp); alt != "" {
					cp.Protocol = alt
				} else if cp.IsEnabled() {
					en := false
					cp.Enabled = &en
					if isActiveManualPick(strategy, manualRef, draftMembers, i) {
						manualPickDisabled = true
					}
				}
				if cp.Protocol != m.Protocol || cp.IsEnabled() != m.IsEnabled() {
					membersChanged = true
					nextMembers[i] = cp
				}
			}

			nextCR = draftCR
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
				crChanged = true
				if !cloned.Active() {
					nextCR = nil
				} else {
					nextCR = &cloned
				}
			}
			return nextMembers, membersChanged, nextCR, crChanged, manualPickDisabled
		},
	)
}

func rewriteRouteGroupsTx(
	ctx context.Context,
	q *sqlc.Queries,
	clk clock.Clock,
	rec *audit.Recorder,
	tenantID, userID, reason string,
	matchMember func(domain.RouteMember) bool,
	matchDecision func(*domain.DecisionModelConfig) bool,
	transform func(strategy, manualRef string, members []domain.RouteMember, cr *domain.ContentRoutingPolicy) (
		nextMembers []domain.RouteMember, membersChanged bool, nextCR *domain.ContentRoutingPolicy, crChanged bool, manualPickDisabled bool,
	),
) ([]DetachedRouteGroup, error) {
	// Acquire the tenant auto-group lock before scanning so concurrent cascades/reconciliations serialize cleanly.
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

		nextMembers, membersChanged, nextCR, crChanged, manualPickDisabled := transform(cur.Strategy, cur.ManualMemberRef, draftMembers, draftCR)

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
		if !membersChanged && !crChanged && !publishedAffected {
			continue
		}

		if membersChanged {
			if err := q.DeleteModelRouteMembers(ctx, sqlc.DeleteModelRouteMembersParams{TenantID: tenantID, RouteGroupID: cur.ID}); err != nil {
				return nil, err
			}
			for _, m := range nextMembers {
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
		if membersChanged || crChanged {
			arg := sqlc.UpdateModelRouteGroupDraftParams{
				TenantID:           tenantID,
				ID:                 cur.ID,
				KeepPublishedClean: false,
			}
			if crChanged {
				arg.ContentRouting = domain.MarshalContentRouting(nextCR)
			}
			updated, err = q.UpdateModelRouteGroupDraft(ctx, arg)
			if err != nil {
				return nil, err
			}
		}

		action := routeDetachActionDraftUpdated
		if cur.Status == domain.RouteGroupPublished && (membersChanged || crChanged || publishedAffected) {
			enabledCount, distinctProviders := countEnabledMembersAndProviders(nextMembers)
			canRepublish := !manualPickDisabled && enabledCount > 0 &&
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
				"members": membersParam(nextMembers),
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

// cleanupPoliciesForDeletedProviderTx removes a deleted provider ID from every policy's
// actions.prefer_provider_ids. If removing it leaves a policy with no actions, the policy is
// automatically disabled so it never executes in an invalid state.
func cleanupPoliciesForDeletedProviderTx(
	ctx context.Context,
	q *sqlc.Queries,
	rec *audit.Recorder,
	tenantID, providerID string,
) (int, error) {
	rows, err := q.ListAllModelGatewayPoliciesForUpdate(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	updatedCount := 0
	for _, row := range rows {
		var acts domain.ModelGatewayPolicyActions
		if len(row.Actions) > 0 {
			if err := json.Unmarshal(row.Actions, &acts); err != nil {
				continue
			}
		}
		if !slices.Contains(acts.PreferProviderIDs, providerID) {
			continue
		}
		filtered := make([]string, 0, len(acts.PreferProviderIDs))
		for _, id := range acts.PreferProviderIDs {
			if id != providerID {
				filtered = append(filtered, id)
			}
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
			return updatedCount, err
		}
		if _, err := q.UpdateModelGatewayPolicy(ctx, sqlc.UpdateModelGatewayPolicyParams{
			TenantID:    tenantID,
			ID:          row.ID,
			Name:        row.Name,
			Description: row.Description,
			Enabled:     enabled,
			Priority:    row.Priority,
			Mode:        row.Mode,
			Conditions:  row.Conditions,
			Actions:     actsJSON,
		}); err != nil {
			return updatedCount, err
		}
		updatedCount++
		if rec != nil {
			params := map[string]any{
				"reason":              "provider_deleted",
				"removed_provider_id": providerID,
			}
			if enabled != row.Enabled {
				params["enabled"] = enabled
			}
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

// cleanupReferencesForDeletedRouteGroupTx removes a deleted route group ID from referencing
// policies and virtual keys while preserving fail-closed security invariants:
//   - A policy whose conditions.route_group_ids becomes empty is automatically disabled so it never
//     widens from single-group scope to tenant-wide scope.
//   - A virtual key whose route_group_ids had only the deleted group is left untouched (fail-closed)
//     rather than widened to empty (= all route groups).
func cleanupReferencesForDeletedRouteGroupTx(
	ctx context.Context,
	q *sqlc.Queries,
	rec *audit.Recorder,
	tenantID, groupID string,
) (policiesUpdated, keysUpdated int, err error) {
	pRows, err := q.ListAllModelGatewayPoliciesForUpdate(ctx, tenantID)
	if err != nil {
		return 0, 0, err
	}
	for _, row := range pRows {
		var cond domain.ModelGatewayPolicyConditions
		if len(row.Conditions) > 0 {
			if err := json.Unmarshal(row.Conditions, &cond); err != nil {
				continue
			}
		}
		if !slices.Contains(cond.RouteGroupIDs, groupID) {
			continue
		}
		filtered := make([]string, 0, len(cond.RouteGroupIDs))
		for _, id := range cond.RouteGroupIDs {
			if id != groupID {
				filtered = append(filtered, id)
			}
		}
		cond.RouteGroupIDs = filtered
		enabled := row.Enabled
		if len(filtered) == 0 {
			// Never widen a route-group-scoped policy into a tenant-wide policy.
			enabled = false
		}
		condJSON, merr := json.Marshal(cond)
		if merr != nil {
			return policiesUpdated, keysUpdated, merr
		}
		if _, uerr := q.UpdateModelGatewayPolicy(ctx, sqlc.UpdateModelGatewayPolicyParams{
			TenantID:    tenantID,
			ID:          row.ID,
			Name:        row.Name,
			Description: row.Description,
			Enabled:     enabled,
			Priority:    row.Priority,
			Mode:        row.Mode,
			Conditions:  condJSON,
			Actions:     row.Actions,
		}); uerr != nil {
			return policiesUpdated, keysUpdated, uerr
		}
		policiesUpdated++
		if rec != nil {
			params := map[string]any{
				"reason":                 "route_group_deleted",
				"removed_route_group_id": groupID,
			}
			if enabled != row.Enabled {
				params["enabled"] = enabled
			}
			if aerr := rec.Record(ctx, q, audit.Entry{
				TenantID:     tenantID,
				Action:       "updateModelGatewayPolicy",
				ResourceType: "model_gateway_policy",
				ResourceID:   row.ID,
				Params:       params,
			}); aerr != nil {
				return policiesUpdated, keysUpdated, aerr
			}
		}
	}

	kRows, err := q.ListActiveModelVirtualKeysWithBindingsForUpdate(ctx, tenantID)
	if err != nil {
		return policiesUpdated, keysUpdated, err
	}
	for _, k := range kRows {
		if !slices.Contains(k.RouteGroupIds, groupID) {
			continue
		}
		remaining := make([]string, 0, len(k.RouteGroupIds))
		for _, id := range k.RouteGroupIds {
			if id != groupID {
				remaining = append(remaining, id)
			}
		}
		// Never widen a group-restricted virtual key to empty (= allow all route groups).
		if len(remaining) == 0 {
			continue
		}
		if uerr := q.UpdateModelVirtualKeyBindings(ctx, sqlc.UpdateModelVirtualKeyBindingsParams{
			TenantID:      tenantID,
			ID:            k.ID,
			RouteGroupIds: remaining,
			ModelPatterns: k.ModelPatterns,
		}); uerr != nil {
			return policiesUpdated, keysUpdated, uerr
		}
		keysUpdated++
		if rec != nil {
			if aerr := rec.Record(ctx, q, audit.Entry{
				TenantID:     tenantID,
				Action:       "updateModelVirtualKey",
				ResourceType: "model_virtual_key",
				ResourceID:   k.ID,
				Params: map[string]any{
					"reason":                 "route_group_deleted",
					"removed_route_group_id": groupID,
				},
			}); aerr != nil {
				return policiesUpdated, keysUpdated, aerr
			}
		}
	}
	return policiesUpdated, keysUpdated, nil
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

// renameRouteGroupSlugReferencesTx updates exact model_slug references in policies and active
// virtual keys when a route group's public model_slug is renamed (D-137).
func renameRouteGroupSlugReferencesTx(
	ctx context.Context,
	q *sqlc.Queries,
	rec *audit.Recorder,
	tenantID, oldSlug, newSlug string,
) (policiesUpdated, keysUpdated int, err error) {
	if oldSlug == "" || newSlug == "" || oldSlug == newSlug {
		return 0, 0, nil
	}
	pRows, err := q.ListAllModelGatewayPoliciesForUpdate(ctx, tenantID)
	if err != nil {
		return 0, 0, err
	}
	for _, row := range pRows {
		var cond domain.ModelGatewayPolicyConditions
		if len(row.Conditions) > 0 {
			if err := json.Unmarshal(row.Conditions, &cond); err != nil {
				continue
			}
		}
		nextSlugs, changed := replaceExactString(cond.ModelSlugs, oldSlug, newSlug)
		if !changed {
			continue
		}
		cond.ModelSlugs = nextSlugs
		condJSON, merr := json.Marshal(cond)
		if merr != nil {
			return policiesUpdated, keysUpdated, merr
		}
		if _, uerr := q.UpdateModelGatewayPolicy(ctx, sqlc.UpdateModelGatewayPolicyParams{
			TenantID:    tenantID,
			ID:          row.ID,
			Name:        row.Name,
			Description: row.Description,
			Enabled:     row.Enabled,
			Priority:    row.Priority,
			Mode:        row.Mode,
			Conditions:  condJSON,
			Actions:     row.Actions,
		}); uerr != nil {
			return policiesUpdated, keysUpdated, uerr
		}
		policiesUpdated++
		if rec != nil {
			if aerr := rec.Record(ctx, q, audit.Entry{
				TenantID:     tenantID,
				Action:       "updateModelGatewayPolicy",
				ResourceType: "model_gateway_policy",
				ResourceID:   row.ID,
				Params: map[string]any{
					"reason":         "route_group_renamed",
					"old_model_slug": oldSlug,
					"new_model_slug": newSlug,
				},
			}); aerr != nil {
				return policiesUpdated, keysUpdated, aerr
			}
		}
	}

	kRows, err := q.ListActiveModelVirtualKeysWithBindingsForUpdate(ctx, tenantID)
	if err != nil {
		return policiesUpdated, keysUpdated, err
	}
	for _, k := range kRows {
		nextPatterns, changed := replaceExactString(k.ModelPatterns, oldSlug, newSlug)
		if !changed {
			continue
		}
		if uerr := q.UpdateModelVirtualKeyBindings(ctx, sqlc.UpdateModelVirtualKeyBindingsParams{
			TenantID:      tenantID,
			ID:            k.ID,
			RouteGroupIds: k.RouteGroupIds,
			ModelPatterns: nextPatterns,
		}); uerr != nil {
			return policiesUpdated, keysUpdated, uerr
		}
		keysUpdated++
		if rec != nil {
			if aerr := rec.Record(ctx, q, audit.Entry{
				TenantID:     tenantID,
				Action:       "updateModelVirtualKey",
				ResourceType: "model_virtual_key",
				ResourceID:   k.ID,
				Params: map[string]any{
					"reason":         "route_group_renamed",
					"old_model_slug": oldSlug,
					"new_model_slug": newSlug,
				},
			}); aerr != nil {
				return policiesUpdated, keysUpdated, aerr
			}
		}
	}
	return policiesUpdated, keysUpdated, nil
}
