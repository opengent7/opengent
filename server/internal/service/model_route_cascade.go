package service

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func pickSupportedProtocolCached(p sqlc.ModelGatewayProvider, allowed []string, cache map[string]domain.UpstreamCloudConfig) string {
	for _, proto := range allowed {
		if providerHasProtocolURLCached(p, proto, cache) {
			return proto
		}
	}
	return ""
}

func pickUniqueSupportedProtocol(p sqlc.ModelGatewayProvider, allowed []string, members []domain.RouteMember, selfIdx int, cand domain.RouteMember) string {
	return pickUniqueSupportedProtocolCached(p, allowed, members, selfIdx, cand, nil)
}

func pickUniqueSupportedProtocolCached(p sqlc.ModelGatewayProvider, allowed []string, members []domain.RouteMember, selfIdx int, cand domain.RouteMember, cache map[string]domain.UpstreamCloudConfig) string {
	for _, proto := range allowed {
		if !providerHasProtocolURLCached(p, proto, cache) {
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

	provCloudCache := make(map[string]domain.UpstreamCloudConfig, 1)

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
					if alt := pickUniqueSupportedProtocolCached(provider, newEntry.Protocols, rw.Members, i, cp, provCloudCache); alt != "" {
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
						if alt := pickSupportedProtocolCached(provider, newEntry.Protocols, provCloudCache); alt != "" {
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
	oldCloudCache := make(map[string]domain.UpstreamCloudConfig, 1)
	newCloudCache := make(map[string]domain.UpstreamCloudConfig, 1)
	var removedProtos []string
	for _, proto := range []string{
		domain.GatewayProtocolChat,
		domain.GatewayProtocolResponses,
		domain.GatewayProtocolAnthropic,
		domain.GatewayProtocolGemini,
	} {
		if providerHasProtocolURLCached(oldProv, proto, oldCloudCache) && !providerHasProtocolURLCached(newProv, proto, newCloudCache) {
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
		return pluginChanged || !providerHasProtocolURLCached(newProv, m.Protocol, newCloudCache)
	}
	matchDecision := func(dm *domain.DecisionModelConfig) bool {
		if dm == nil || dm.ProviderID != newProv.ID {
			return false
		}
		return pluginChanged || !providerHasProtocolURLCached(newProv, dm.Protocol, newCloudCache)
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
				if m.ProviderID != newProv.ID || providerHasProtocolURLCached(newProv, m.Protocol, newCloudCache) {
					continue
				}
				cp := m
				entryProtos := catalogByModel[m.BackendModel+"\x00"+m.BackendRouteRef]
				if alt := pickUniqueSupportedProtocolCached(newProv, entryProtos, rw.Members, i, cp, newCloudCache); alt != "" {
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
				!providerHasProtocolURLCached(newProv, draftCR.DecisionModel.Protocol, newCloudCache) {
				cloned := *draftCR
				dm := *draftCR.DecisionModel
				entryProtos := catalogByModel[dm.BackendModel+"\x00"]
				if alt := pickSupportedProtocolCached(newProv, entryProtos, newCloudCache); alt != "" {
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
		}
	}
	if len(candidateIDs) == 0 {
		return nil, nil
	}
	slices.SortFunc(candidateIDs, cmp.Compare)

	minAutoProviders := domain.DefaultAutoGroupMinProviders

	lockedGroups, err := lockRouteGroupsForUpdateBatch(ctx, q, tenantID, candidateIDs, resetCooldownPrepareTimeout)
	if err != nil {
		return nil, err
	}
	lockedIDs := make([]string, 0, len(lockedGroups))
	pubRevIDs := make([]string, 0, len(lockedGroups))
	for _, gid := range candidateIDs {
		cur, ok := lockedGroups[gid]
		if !ok {
			continue
		}
		lockedIDs = append(lockedIDs, cur.ID)
		if cur.Status == domain.RouteGroupPublished && cur.PublishedRevisionID.Valid {
			pubRevIDs = append(pubRevIDs, cur.PublishedRevisionID.String)
		}
	}
	if len(lockedIDs) == 0 {
		return nil, nil
	}

	freshMemberRows, err := q.ListModelRouteMembersByGroups(ctx, sqlc.ListModelRouteMembersByGroupsParams{
		TenantID:      tenantID,
		RouteGroupIds: lockedIDs,
	})
	if err != nil {
		return nil, err
	}
	freshMembersByGroup := groupRouteMembersByGroupID(freshMemberRows)

	revByID := make(map[string]sqlc.ModelRouteRevision, len(pubRevIDs))
	if len(pubRevIDs) > 0 {
		revs, rerr := q.ListModelRouteRevisionsByIDs(ctx, sqlc.ListModelRouteRevisionsByIDsParams{
			TenantID: tenantID,
			Ids:      pubRevIDs,
		})
		if rerr != nil {
			return nil, rerr
		}
		for _, r := range revs {
			revByID[r.ID] = r
		}
	}

	type rewriteWorkItem struct {
		cur              sqlc.ModelRouteGroup
		rw               routeGroupRewrite
		canRepublish     bool
		willRepublish    bool
		willDisable      bool
		action           string
		pluginByProvider map[string]string
		normalizedCR     *domain.ContentRoutingPolicy
	}

	workItems := make([]rewriteWorkItem, 0, len(lockedIDs))
	var allLookupMembers []domain.RouteMember
	for _, gid := range lockedIDs {
		cur := lockedGroups[gid]
		draftMembers := freshMembersByGroup[cur.ID]
		draftCR, perr := domain.ParseContentRouting(cur.ContentRouting)
		if perr != nil {
			return nil, perr
		}
		rw := transform(cur.Strategy, cur.ManualMemberRef, draftMembers, draftCR)

		publishedAffected := false
		if cur.Status == domain.RouteGroupPublished && cur.PublishedRevisionID.Valid {
			if prevRev, ok := revByID[cur.PublishedRevisionID.String]; ok && prevRev.RouteGroupID == cur.ID {
				publishedAffected = publishedRevisionMatches(prevRev.StrategySnapshot, prevRev.MembersSnapshot, matchMember, matchDecision)
			}
		}
		if !rw.changed() && !publishedAffected {
			continue
		}

		item := rewriteWorkItem{
			cur:    cur,
			rw:     rw,
			action: routeDetachActionDraftUpdated,
		}
		if cur.Status == domain.RouteGroupPublished {
			enabledCount, distinctProviders := countEnabledMembersAndProviders(rw.Members)
			item.canRepublish = !rw.ManualPickDisabled && enabledCount > 0 &&
				(cur.ManagedMode != domain.RouteGroupManagedAuto || distinctProviders >= minAutoProviders)
			if item.canRepublish {
				allLookupMembers = append(allLookupMembers, rw.Members...)
				if rw.ContentRouting.Active() && cur.Strategy != domain.RouteStrategyManual && rw.ContentRouting.DecisionModel != nil {
					d := rw.ContentRouting.DecisionModel
					allLookupMembers = append(allLookupMembers, domain.RouteMember{
						ProviderID: d.ProviderID, BackendModel: d.BackendModel, Protocol: d.Protocol,
					})
				}
			}
		}
		workItems = append(workItems, item)
	}
	if len(workItems) == 0 {
		return nil, nil
	}

	var (
		providersByID map[string]sqlc.ModelGatewayProvider
		entriesByKey  map[catalogMemberKey]sqlc.ModelCatalogEntry
	)
	if len(allLookupMembers) > 0 {
		providersByID, entriesByKey, err = batchLookupCatalog(ctx, q, tenantID, allLookupMembers, true)
		if err != nil {
			return nil, err
		}
	}
	cloudCfgCache := make(map[string]domain.UpstreamCloudConfig, len(providersByID))

	deleteMemberGroupIDs := make([]string, 0, len(workItems))
	memberBatchItems := make([]routeGroupMembersBatchItem, 0, len(workItems))
	draftBuilder := newRouteGroupDraftBatchBuilder(tenantID, len(workItems))
	republishCount := 0

	for i := range workItems {
		it := &workItems[i]
		if it.cur.Status == domain.RouteGroupPublished {
			if it.canRepublish {
				validateGroup := it.cur
				if it.rw.ManualRefChanged {
					validateGroup.ManualMemberRef = it.rw.ManualMemberRef
				}
				if it.rw.ContentChanged {
					validateGroup.ContentRouting = domain.MarshalContentRouting(it.rw.ContentRouting)
				}
				pluginByProv, normalizedCR, verr := validateRouteGroupPublishFromCatalog(
					validateGroup, it.rw.Members, it.rw.ContentRouting, providersByID, entriesByKey, cloudCfgCache,
				)
				if verr == nil {
					it.willRepublish = true
					it.pluginByProvider = pluginByProv
					it.normalizedCR = normalizedCR
					it.action = routeDetachActionRepublished
					republishCount++
				} else if isPublishFallbackErr(verr) {
					it.willDisable = true
					it.action = routeDetachActionDisabled
				} else {
					return nil, verr
				}
			} else {
				it.willDisable = true
				it.action = routeDetachActionDisabled
			}
		}

		if it.rw.MembersChanged {
			deleteMemberGroupIDs = append(deleteMemberGroupIDs, it.cur.ID)
			if len(it.rw.Members) > 0 {
				memberBatchItems = append(memberBatchItems, routeGroupMembersBatchItem{
					groupID: it.cur.ID,
					members: it.rw.Members,
				})
			}
		}
		if it.rw.changed() || it.willDisable {
			delta := int32(1)
			if it.rw.changed() && it.willDisable {
				delta = 2
			}
			upd := routeGroupDraftUpdate{
				VersionDelta:       delta,
				SetManualMemberRef: it.rw.ManualRefChanged,
				ManualMemberRef:    it.rw.ManualMemberRef,
				SetContentRouting:  it.rw.ContentChanged,
				SetStatus:          it.willDisable,
				Status:             domain.RouteGroupDisabled,
				KeepPublishedClean: false,
			}
			if it.rw.ContentChanged {
				upd.ContentRouting = domain.MarshalContentRouting(it.rw.ContentRouting)
			}
			if err := draftBuilder.add(it.cur.ID, it.cur.DraftVersion, upd); err != nil {
				return nil, err
			}
		}
	}

	if len(deleteMemberGroupIDs) > 0 {
		if err := q.DeleteModelRouteMembersByGroups(ctx, sqlc.DeleteModelRouteMembersByGroupsParams{
			TenantID:      tenantID,
			RouteGroupIds: deleteMemberGroupIDs,
		}); err != nil {
			return nil, err
		}
	}
	if err := insertModelRouteMembersMultiGroupBatch(ctx, q, tenantID, memberBatchItems); err != nil {
		return nil, err
	}

	updatedByID, err := draftBuilder.execute(ctx, q)
	if err != nil {
		return nil, err
	}

	publishJobs := make([]routeGroupPublishJob, 0, republishCount)
	for i := range workItems {
		it := &workItems[i]
		if !it.willRepublish {
			continue
		}
		g := it.cur
		if upd, ok := updatedByID[it.cur.ID]; ok {
			g = upd
		}
		publishJobs = append(publishJobs, routeGroupPublishJob{
			group:            g,
			expectedVersion:  g.DraftVersion,
			members:          it.rw.Members,
			pluginByProvider: it.pluginByProvider,
			normalizedCR:     it.normalizedCR,
			isNewGroup:       false,
		})
	}
	_, pubAuditsByGroup, err := publishRouteGroupsBatchTx(ctx, q, clk, tenantID, userID, publishJobs)
	if err != nil {
		return nil, err
	}

	updatedGroups := make([]DetachedRouteGroup, 0, len(workItems))
	var auditEntries []audit.Entry
	if rec != nil {
		auditEntries = make([]audit.Entry, 0, len(workItems)+republishCount)
	}
	for i := range workItems {
		it := &workItems[i]
		if rec != nil {
			if it.willRepublish {
				if pubEntry, ok := pubAuditsByGroup[it.cur.ID]; ok {
					auditEntries = append(auditEntries, pubEntry)
				}
			}
			params := map[string]any{
				"reason":  reason,
				"action":  it.action,
				"members": membersParam(it.rw.Members),
			}
			if it.action == routeDetachActionDisabled {
				params["status"] = domain.RouteGroupDisabled
			}
			auditEntries = append(auditEntries, audit.Entry{
				TenantID:     tenantID,
				Action:       "updateModelRouteGroup",
				ResourceType: "model_route_group",
				ResourceID:   it.cur.ID,
				Params:       params,
			})
		}
		updatedGroups = append(updatedGroups, DetachedRouteGroup{
			ID:        it.cur.ID,
			Name:      it.cur.Name,
			ModelSlug: it.cur.ModelSlug,
			Action:    it.action,
		})
	}
	if rec != nil && len(auditEntries) > 0 {
		if err := rec.RecordBatch(ctx, q, auditEntries); err != nil {
			return nil, err
		}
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
	type policyUpdate struct {
		row        sqlc.ModelGatewayPolicy
		enabled    bool
		conditions []byte
		actions    []byte
	}
	var (
		updates      []policyUpdate
		auditEntries []audit.Entry
	)
	for _, row := range rows {
		enabled, conditions, actions, params, changed, rerr := rewrite(row)
		if rerr != nil {
			return 0, rerr
		}
		if !changed {
			continue
		}
		updates = append(updates, policyUpdate{
			row:        row,
			enabled:    enabled,
			conditions: conditions,
			actions:    actions,
		})
		if rec != nil {
			auditEntries = append(auditEntries, audit.Entry{
				TenantID:     tenantID,
				Action:       "updateModelGatewayPolicy",
				ResourceType: "model_gateway_policy",
				ResourceID:   row.ID,
				Params:       params,
			})
		}
	}
	if len(updates) == 0 {
		return 0, nil
	}
	if len(updates) == 1 {
		u := updates[0]
		if _, err := q.UpdateModelGatewayPolicy(ctx, sqlc.UpdateModelGatewayPolicyParams{
			TenantID:    tenantID,
			ID:          u.row.ID,
			Name:        u.row.Name,
			Description: u.row.Description,
			Enabled:     u.enabled,
			Priority:    u.row.Priority,
			Mode:        u.row.Mode,
			Conditions:  u.conditions,
			Actions:     u.actions,
		}); err != nil {
			return 0, err
		}
	} else {
		arg := sqlc.UpdateModelGatewayPoliciesBatchParams{
			TenantID:       tenantID,
			Ids:            make([]string, len(updates)),
			Enableds:       make([]bool, len(updates)),
			ConditionsList: make([]string, len(updates)),
			ActionsList:    make([]string, len(updates)),
		}
		for i, u := range updates {
			arg.Ids[i] = u.row.ID
			arg.Enableds[i] = u.enabled
			if len(u.conditions) > 0 {
				arg.ConditionsList[i] = string(u.conditions)
			} else {
				arg.ConditionsList[i] = "{}"
			}
			if len(u.actions) > 0 {
				arg.ActionsList[i] = string(u.actions)
			} else {
				arg.ActionsList[i] = "{}"
			}
		}
		if err := q.UpdateModelGatewayPoliciesBatch(ctx, arg); err != nil {
			return 0, err
		}
	}
	if rec != nil && len(auditEntries) > 0 {
		if err := rec.RecordBatch(ctx, q, auditEntries); err != nil {
			return 0, err
		}
	}
	return len(updates), nil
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
	type vkUpdate struct {
		id            string
		routeGroupIDs []string
		modelPatterns []string
	}
	var (
		updates      []vkUpdate
		auditEntries []audit.Entry
	)
	for _, k := range rows {
		routeGroupIDs, modelPatterns, params, changed := rewrite(k)
		if !changed {
			continue
		}
		updates = append(updates, vkUpdate{
			id:            k.ID,
			routeGroupIDs: routeGroupIDs,
			modelPatterns: modelPatterns,
		})
		if rec != nil {
			auditEntries = append(auditEntries, audit.Entry{
				TenantID:     tenantID,
				Action:       "updateModelVirtualKey",
				ResourceType: "model_virtual_key",
				ResourceID:   k.ID,
				Params:       params,
			})
		}
	}
	if len(updates) == 0 {
		return 0, nil
	}
	if len(updates) == 1 {
		u := updates[0]
		if err := q.UpdateModelVirtualKeyBindings(ctx, sqlc.UpdateModelVirtualKeyBindingsParams{
			TenantID:      tenantID,
			ID:            u.id,
			RouteGroupIds: u.routeGroupIDs,
			ModelPatterns: u.modelPatterns,
		}); err != nil {
			return 0, err
		}
	} else {
		arg := sqlc.UpdateModelVirtualKeyBindingsBatchParams{
			TenantID:          tenantID,
			Ids:               make([]string, len(updates)),
			RouteGroupIdsJson: make([]string, len(updates)),
			ModelPatternsJson: make([]string, len(updates)),
		}
		for i, u := range updates {
			arg.Ids[i] = u.id
			rgJSON, merr := marshalStringSliceJSON(u.routeGroupIDs)
			if merr != nil {
				return 0, merr
			}
			mpJSON, merr := marshalStringSliceJSON(u.modelPatterns)
			if merr != nil {
				return 0, merr
			}
			arg.RouteGroupIdsJson[i] = rgJSON
			arg.ModelPatternsJson[i] = mpJSON
		}
		if err := q.UpdateModelVirtualKeyBindingsBatch(ctx, arg); err != nil {
			return 0, err
		}
	}
	if rec != nil && len(auditEntries) > 0 {
		if err := rec.RecordBatch(ctx, q, auditEntries); err != nil {
			return 0, err
		}
	}
	return len(updates), nil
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
