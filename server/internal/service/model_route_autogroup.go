package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/modelmeta"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type AutoGroupReconciler interface {
	ReconcileAutoGroupsIfEnabled(ctx context.Context) (*AutoGroupReconcileResult, error)
	ReconcileAutoGroupsForTenant(ctx context.Context, tenantID string) (*AutoGroupReconcileResult, error)
}

type AutoGroupReconcileResult struct {
	Created         int32
	Updated         int32
	Disabled        int32
	SkippedManual   int32
	TotalAutoGroups int32
}

type autoGroupCandidateMember struct {
	member          domain.RouteMember
	allowedProjects []string
}

type autoGroupCandidate struct {
	key             string
	displayName     string
	members         []domain.RouteMember
	memberDetails   []autoGroupCandidateMember
	providerIDs     []string
	allowedProjects []string
	scopeConflict   bool
}

func (s *ModelRouteGroupService) ReconcileAutoGroups(ctx context.Context) (*AutoGroupReconcileResult, error) {
	return s.reconcileAutoGroups(ctx, true)
}

func (s *ModelRouteGroupService) ReconcileAutoGroupsIfEnabled(ctx context.Context) (*AutoGroupReconcileResult, error) {
	return s.reconcileAutoGroups(ctx, false)
}

func (s *ModelRouteGroupService) ReconcileAutoGroupsForTenant(ctx context.Context, tenantID string) (*AutoGroupReconcileResult, error) {
	res := &AutoGroupReconcileResult{}
	var anyChanged bool
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var err error
		anyChanged, err = s.reconcileAutoGroupsTx(ctx, q, tenantID, "", false, res)
		if err != nil {
			return err
		}
		if anyChanged {
			if s.instanceSync != nil {
				if err := s.instanceSync.EnqueueCapabilitySync(ctx, tx, tenantID, ""); err != nil {
					return err
				}
			}
			return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
		}
		return nil
	})
	if err == nil && anyChanged {
		invalidateModelGatewayCache(tenantID)
	}
	return res, err
}

func (s *ModelRouteGroupService) reconcileAutoGroups(ctx context.Context, requireEnabled bool) (*AutoGroupReconcileResult, error) {
	res := &AutoGroupReconcileResult{}
	err := s.changeConditional(ctx, func(q *sqlc.Queries, tenantID, userID string) (bool, error) {
		return s.reconcileAutoGroupsTx(ctx, q, tenantID, userID, requireEnabled, res)
	})
	return res, err
}

type manualAppendPlan struct {
	key            string
	preloaded      sqlc.ModelRouteGroup
	cur            sqlc.ModelRouteGroup
	curMembers     []domain.RouteMember
	cand           *autoGroupCandidate
	nextMembers    []domain.RouteMember
	reviveDisabled bool
	validateGroup  sqlc.ModelRouteGroup
	pluginByProv   map[string]string
	normalizedCR   *domain.ContentRoutingPolicy
	orderIdx       int
}

func prepareValidManualAppendPlans(
	plans []manualAppendPlan,
	curGroupByID map[string]sqlc.ModelRouteGroup,
	curMembersByID map[string][]domain.RouteMember,
	providersByID map[string]sqlc.ModelGatewayProvider,
	entriesByKey map[catalogMemberKey]sqlc.ModelCatalogEntry,
	cloudCfgCache map[string]domain.UpstreamCloudConfig,
) ([]manualAppendPlan, int32, error) {
	valid := make([]manualAppendPlan, 0, len(plans))
	var skipped int32
	for _, p := range plans {
		cur, ok := curGroupByID[p.preloaded.ID]
		if !ok {
			return nil, skipped, errs.NotFound("model route group")
		}
		curMembers := curMembersByID[cur.ID]
		nextMembers, ok := planManualGroupAppend(cur, curMembers, p.cand.memberDetails)
		if !ok {
			skipped++
			continue
		}
		reviveDisabled := cur.Status == domain.RouteGroupDisabled && len(curMembers) == 0
		validateGroup := cur
		if reviveDisabled {
			nextStatus, serr := domain.RouteGroupStatusChange(domain.RouteGroupPublished, cur.PublishedRevisionID.Valid)
			if serr != nil {
				skipped++
				continue
			}
			validateGroup.Status = nextStatus
		}
		cr, _ := domain.ParseContentRouting(cur.ContentRouting)
		origLen := len(curMembers)
		maxRetries := 0
		if cur.Strategy != domain.RouteStrategyManual {
			maxRetries = origLen
		}
		var (
			pluginByProv map[string]string
			normalizedCR *domain.ContentRoutingPolicy
			publishable  bool
		)
		for attempt := 0; attempt <= maxRetries; attempt++ {
			var verr error
			pluginByProv, normalizedCR, verr = validateRouteGroupPublishFromCatalog(validateGroup, nextMembers, cr, providersByID, entriesByKey, cloudCfgCache)
			if verr == nil {
				publishable = true
				break
			}
			var problem domain.PublishProblem
			if attempt < maxRetries && errors.As(verr, &problem) &&
				problem.Reason == domain.PublishProblemDisabledProvider &&
				problem.Index >= 0 && problem.Index < origLen && nextMembers[problem.Index].IsEnabled() {
				disabled := false
				nextMembers[problem.Index].Enabled = &disabled
				continue
			}
			if isPublishFallbackErr(verr) {
				break
			}
			return nil, skipped, verr
		}
		if !publishable {
			skipped++
			continue
		}
		if err := validateMembersAgainstCatalog(nextMembers, providersByID, entriesByKey); err != nil {
			return nil, skipped, err
		}
		existingIDs := make(map[string]bool, len(curMembers))
		for _, m := range curMembers {
			existingIDs[m.ID] = true
		}
		usedIDs := make(map[string]bool, len(nextMembers))
		assigned := make([]domain.RouteMember, len(nextMembers))
		for j, m := range nextMembers {
			id := m.ID
			if id == "" || !existingIDs[id] || usedIDs[id] {
				id = ids.New(ids.ModelRouteMember)
			}
			usedIDs[id] = true
			en := m.IsEnabled()
			m.ID = id
			m.Enabled = &en
			assigned[j] = m
		}
		p.cur = cur
		p.curMembers = curMembers
		p.nextMembers = assigned
		p.reviveDisabled = reviveDisabled
		p.validateGroup = validateGroup
		p.pluginByProv = pluginByProv
		p.normalizedCR = normalizedCR
		valid = append(valid, p)
	}
	return valid, skipped, nil
}

func (s *ModelRouteGroupService) reconcileAutoGroupsTx(ctx context.Context, q *sqlc.Queries, tenantID, userID string, requireEnabled bool, res *AutoGroupReconcileResult) (bool, error) {
	if err := q.LockTenantModelRouteAutoGroups(ctx, tenantID); err != nil {
		return false, err
	}
	policy, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil {
		return false, err
	}
	if !policy.ModelGatewayAutoGroups {
		if requireEnabled {
			return false, errs.New(errs.CodeInvalidState, "auto-groups are disabled in tenant security policy")
		}
		return false, nil
	}
	minProvs := domain.DefaultAutoGroupMinProviders
	strategy := policy.ModelGatewayAutoGroupStrategy
	if strategy == "" || strategy == domain.RouteStrategyManual {
		strategy = domain.RouteStrategyOrder
	}

	entries, err := q.ListEnabledCatalogEntriesForAutoGroups(ctx, tenantID)
	if err != nil {
		return false, err
	}
	groups, err := q.ListAllModelRouteGroups(ctx, tenantID)
	if err != nil {
		return false, err
	}

	idx := indexExistingRouteGroupsForAuto(groups)

	var membersByGroup map[string][]domain.RouteMember
	if len(groups) > 0 {
		allMemberRows, err := q.ListAllModelRouteMembers(ctx, tenantID)
		if err != nil {
			return false, err
		}
		membersByGroup = groupRouteMembersByGroupID(allMemberRows)
	}

	candidates := buildAutoGroupCandidates(entries)
	anyChanged := false

	keys := make([]string, 0, len(candidates))
	for k := range candidates {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	type autoCreatePlan struct {
		key          string
		id           string
		name         string
		cand         *autoGroupCandidate
		members      []domain.RouteMember
		pluginByProv map[string]string
		normalizedCR *domain.ContentRoutingPolicy
		orderIdx     int
	}
	type autoUpdatePlan struct {
		key          string
		existing     sqlc.ModelRouteGroup
		cur          sqlc.ModelRouteGroup
		cand         *autoGroupCandidate
		members      []domain.RouteMember
		pluginByProv map[string]string
		normalizedCR *domain.ContentRoutingPolicy
		orderIdx     int
	}

	var (
		createPlans         []autoCreatePlan
		maybeUpdateAuto     []autoUpdatePlan
		manualWaves         [][]manualAppendPlan
		manualWaveByGroupID = make(map[string]int)
		lockIDs             []string
		memberReadIDs       []string
	)

	for orderIdx, k := range keys {
		cand := candidates[k]
		if len(cand.providerIDs) < minProvs || len(cand.members) == 0 {
			continue
		}
		existing, hasExisting := idx.autoByKey[k]
		if mg, hasManual := idx.matchManualGroup(k, hasExisting); hasManual {
			waveIdx := manualWaveByGroupID[mg.ID]
			if waveIdx == 0 {
				if _, ok := planManualGroupAppend(mg, membersByGroup[mg.ID], cand.memberDetails); !ok {
					res.SkippedManual++
					continue
				}
				lockIDs = append(lockIDs, mg.ID)
				memberReadIDs = append(memberReadIDs, mg.ID)
			}
			for len(manualWaves) <= waveIdx {
				manualWaves = append(manualWaves, nil)
			}
			manualWaves[waveIdx] = append(manualWaves[waveIdx], manualAppendPlan{
				key:       k,
				preloaded: mg,
				cand:      cand,
				orderIdx:  orderIdx,
			})
			manualWaveByGroupID[mg.ID] = waveIdx + 1
			continue
		}
		if cand.scopeConflict {
			continue
		}
		members := cand.members
		if len(members) > domain.MaxRouteMembers {
			members = members[:domain.MaxRouteMembers]
		}
		if !hasExisting {
			name := uniqueAutoGroupName(cand.displayName, k, idx.usedNames)
			idx.usedNames[strings.ToLower(name)] = true
			createPlans = append(createPlans, autoCreatePlan{
				key:      k,
				id:       ids.New(ids.ModelRouteGroup),
				name:     name,
				cand:     cand,
				members:  members,
				orderIdx: orderIdx,
			})
			continue
		}
		preNeedsUpdate := !sameAutoMembers(membersByGroup[existing.ID], members) ||
			existing.Strategy != strategy ||
			!slices.Equal(existing.AllowedProjectIds, cand.allowedProjects) ||
			existing.Status != domain.RouteGroupPublished
		if !preNeedsUpdate {
			continue
		}
		maybeUpdateAuto = append(maybeUpdateAuto, autoUpdatePlan{
			key:      k,
			existing: existing,
			cand:     cand,
			members:  members,
			orderIdx: orderIdx,
		})
		lockIDs = append(lockIDs, existing.ID)
		memberReadIDs = append(memberReadIDs, existing.ID)
	}

	autoKeys := make([]string, 0, len(idx.autoByKey))
	for k := range idx.autoByKey {
		autoKeys = append(autoKeys, k)
	}
	slices.Sort(autoKeys)
	var disablePlans []sqlc.ModelRouteGroup
	for _, k := range autoKeys {
		existing := idx.autoByKey[k]
		cand, ok := candidates[k]
		eligible := ok && !cand.scopeConflict && len(cand.providerIDs) >= minProvs && len(cand.members) > 0 && !idx.manualSlugs[strings.ToLower(k)]
		if eligible {
			res.TotalAutoGroups++
			continue
		}
		if existing.Status == domain.RouteGroupDisabled {
			continue
		}
		disablePlans = append(disablePlans, existing)
		lockIDs = append(lockIDs, existing.ID)
	}
	res.TotalAutoGroups += safeInt32(len(createPlans))

	lockedGroups, err := lockRouteGroupsForUpdateBatch(ctx, q, tenantID, lockIDs, s.resetPrepareTimeout())
	if err != nil {
		return false, err
	}

	freshMembersByGroup := map[string][]domain.RouteMember{}
	if len(memberReadIDs) > 0 {
		freshRows, rerr := q.ListModelRouteMembersByGroups(ctx, sqlc.ListModelRouteMembersByGroupsParams{
			TenantID:      tenantID,
			RouteGroupIds: memberReadIDs,
		})
		if rerr != nil {
			return false, rerr
		}
		freshMembersByGroup = groupRouteMembersByGroupID(freshRows)
	}

	updatePlans := make([]autoUpdatePlan, 0, len(maybeUpdateAuto))
	for _, plan := range maybeUpdateAuto {
		cur, ok := lockedGroups[plan.existing.ID]
		if !ok {
			return false, errs.NotFound("model route group")
		}
		curMembers := freshMembersByGroup[cur.ID]
		needsUpdate := !sameAutoMembers(curMembers, plan.members) ||
			cur.Strategy != strategy ||
			!slices.Equal(cur.AllowedProjectIds, plan.cand.allowedProjects) ||
			cur.Status != domain.RouteGroupPublished
		if !needsUpdate {
			continue
		}
		plan.cur = cur
		updatePlans = append(updatePlans, plan)
	}

	lockedDisable := make([]sqlc.ModelRouteGroup, 0, len(disablePlans))
	for _, existing := range disablePlans {
		cur, ok := lockedGroups[existing.ID]
		if !ok {
			return false, errs.NotFound("model route group")
		}
		lockedDisable = append(lockedDisable, cur)
	}

	lookupCap := 0
	for i := range createPlans {
		lookupCap += len(createPlans[i].members)
	}
	for i := range updatePlans {
		lookupCap += len(updatePlans[i].members)
	}
	for _, wave := range manualWaves {
		for i := range wave {
			lookupCap += len(wave[i].cand.memberDetails)
		}
	}
	allLookupMembers := make([]domain.RouteMember, 0, lookupCap)
	for i := range createPlans {
		allLookupMembers = append(allLookupMembers, createPlans[i].members...)
	}
	for i := range updatePlans {
		allLookupMembers = append(allLookupMembers, updatePlans[i].members...)
		if cr, _ := domain.ParseContentRouting(updatePlans[i].cur.ContentRouting); cr != nil && cr.DecisionModel != nil && strategy != domain.RouteStrategyManual {
			d := cr.DecisionModel
			allLookupMembers = append(allLookupMembers, domain.RouteMember{
				ProviderID: d.ProviderID, BackendModel: d.BackendModel, Protocol: d.Protocol,
			})
		}
	}
	addedManualBase := make(map[string]bool, len(manualWaveByGroupID))
	for _, wave := range manualWaves {
		for i := range wave {
			mgID := wave[i].preloaded.ID
			cur, ok := lockedGroups[mgID]
			if !ok {
				return false, errs.NotFound("model route group")
			}
			if !addedManualBase[mgID] {
				addedManualBase[mgID] = true
				allLookupMembers = append(allLookupMembers, freshMembersByGroup[mgID]...)
				if cr, _ := domain.ParseContentRouting(cur.ContentRouting); cr != nil && cr.DecisionModel != nil && cur.Strategy != domain.RouteStrategyManual {
					d := cr.DecisionModel
					allLookupMembers = append(allLookupMembers, domain.RouteMember{
						ProviderID: d.ProviderID, BackendModel: d.BackendModel, Protocol: d.Protocol,
					})
				}
			}
			for _, cm := range wave[i].cand.memberDetails {
				allLookupMembers = append(allLookupMembers, cm.member)
			}
		}
	}

	var (
		providersByID map[string]sqlc.ModelGatewayProvider
		entriesByKey  map[catalogMemberKey]sqlc.ModelCatalogEntry
	)
	if len(allLookupMembers) > 0 {
		providersByID, entriesByKey, err = batchLookupCatalog(ctx, q, tenantID, allLookupMembers, true)
		if err != nil {
			return false, err
		}
	}
	cloudCfgCache := make(map[string]domain.UpstreamCloudConfig, len(providersByID))

	for i := range createPlans {
		p := &createPlans[i]
		if err := validateMembersAgainstCatalog(p.members, providersByID, entriesByKey); err != nil {
			return false, err
		}
		assigned := make([]domain.RouteMember, len(p.members))
		for j, m := range p.members {
			en := m.IsEnabled()
			m.ID = ids.New(ids.ModelRouteMember)
			m.Enabled = &en
			assigned[j] = m
		}
		p.members = assigned
		synthGroup := sqlc.ModelRouteGroup{
			ID:                p.id,
			TenantID:          tenantID,
			Name:              p.name,
			ModelSlug:         p.key,
			Strategy:          strategy,
			Status:            domain.RouteGroupDraft,
			AffinityMode:      domain.RouteAffinitySession,
			SinkMode:          domain.RouteSinkSink,
			AllowedProjectIds: p.cand.allowedProjects,
			ContentRouting:    []byte("{}"),
		}
		pluginByProv, normalizedCR, verr := validateRouteGroupPublishFromCatalog(synthGroup, p.members, nil, providersByID, entriesByKey, cloudCfgCache)
		if verr != nil {
			return false, verr
		}
		p.pluginByProv = pluginByProv
		p.normalizedCR = normalizedCR
	}

	for i := range updatePlans {
		p := &updatePlans[i]
		if err := validateMembersAgainstCatalog(p.members, providersByID, entriesByKey); err != nil {
			return false, err
		}
		assigned := make([]domain.RouteMember, len(p.members))
		for j, m := range p.members {
			en := m.IsEnabled()
			m.ID = ids.New(ids.ModelRouteMember)
			m.Enabled = &en
			assigned[j] = m
		}
		p.members = assigned
		validateGroup := p.cur
		validateGroup.Strategy = strategy
		validateGroup.Status = domain.RouteGroupDraft
		validateGroup.AllowedProjectIds = p.cand.allowedProjects
		curCR, _ := domain.ParseContentRouting(p.cur.ContentRouting)
		pluginByProv, normalizedCR, verr := validateRouteGroupPublishFromCatalog(validateGroup, p.members, curCR, providersByID, entriesByKey, cloudCfgCache)
		if verr != nil {
			return false, verr
		}
		p.pluginByProv = pluginByProv
		p.normalizedCR = normalizedCR
	}

	var validManualWave0 []manualAppendPlan
	if len(manualWaves) > 0 {
		var skippedWave0 int32
		validManualWave0, skippedWave0, err = prepareValidManualAppendPlans(
			manualWaves[0], lockedGroups, freshMembersByGroup, providersByID, entriesByKey, cloudCfgCache,
		)
		if err != nil {
			return false, err
		}
		res.SkippedManual += skippedWave0
	}

	createdByID := make(map[string]sqlc.ModelRouteGroup, len(createPlans))
	if len(createPlans) == 1 {
		p := createPlans[0]
		created, cerr := q.CreateAutoModelRouteGroup(ctx, sqlc.CreateAutoModelRouteGroupParams{
			ID: p.id, TenantID: tenantID, Name: p.name, ModelSlug: p.key,
			Description: "", Strategy: strategy, AffinityMode: domain.RouteAffinitySession,
			SinkMode: domain.RouteSinkSink, FirstTokenTimeoutSec: 0, PatienceSec: 0,
			ManualMemberRef: "", AllowedProjectIds: p.cand.allowedProjects,
			CreatedBy: text(userID), ContentRouting: []byte("{}"), AutoModelKey: p.key,
		})
		if cerr != nil {
			return false, cerr
		}
		createdByID[created.ID] = created
	} else if len(createPlans) > 1 {
		createArg := sqlc.CreateAutoModelRouteGroupsBatchParams{
			Ids:                  make([]string, len(createPlans)),
			TenantID:             tenantID,
			Names:                make([]string, len(createPlans)),
			ModelSlugs:           make([]string, len(createPlans)),
			Strategy:             strategy,
			AffinityMode:         domain.RouteAffinitySession,
			SinkMode:             domain.RouteSinkSink,
			AllowedProjectIdsCsv: make([]string, len(createPlans)),
			CreatedBy:            text(userID),
			AutoModelKeys:        make([]string, len(createPlans)),
		}
		for i, p := range createPlans {
			createArg.Ids[i] = p.id
			createArg.Names[i] = p.name
			createArg.ModelSlugs[i] = p.key
			createArg.AllowedProjectIdsCsv[i] = strings.Join(p.cand.allowedProjects, ",")
			createArg.AutoModelKeys[i] = p.key
		}
		createdRows, cerr := q.CreateAutoModelRouteGroupsBatch(ctx, createArg)
		if cerr != nil {
			return false, cerr
		}
		for _, g := range createdRows {
			createdByID[g.ID] = g
		}
	}

	deleteMemberGroupIDs := make([]string, 0, len(updatePlans)+len(validManualWave0))
	for _, p := range updatePlans {
		deleteMemberGroupIDs = append(deleteMemberGroupIDs, p.cur.ID)
	}
	for _, p := range validManualWave0 {
		deleteMemberGroupIDs = append(deleteMemberGroupIDs, p.cur.ID)
	}
	if len(deleteMemberGroupIDs) > 0 {
		if err := q.DeleteModelRouteMembersByGroups(ctx, sqlc.DeleteModelRouteMembersByGroupsParams{
			TenantID:      tenantID,
			RouteGroupIds: deleteMemberGroupIDs,
		}); err != nil {
			return false, err
		}
	}

	memberBatchItems := make([]routeGroupMembersBatchItem, 0, len(createPlans)+len(updatePlans)+len(validManualWave0))
	for _, p := range createPlans {
		memberBatchItems = append(memberBatchItems, routeGroupMembersBatchItem{groupID: p.id, members: p.members})
	}
	for _, p := range updatePlans {
		memberBatchItems = append(memberBatchItems, routeGroupMembersBatchItem{groupID: p.cur.ID, members: p.members})
	}
	for _, p := range validManualWave0 {
		memberBatchItems = append(memberBatchItems, routeGroupMembersBatchItem{groupID: p.cur.ID, members: p.nextMembers})
	}
	if err := insertModelRouteMembersMultiGroupBatch(ctx, q, tenantID, memberBatchItems); err != nil {
		return false, err
	}

	draftBuilder := newRouteGroupDraftBatchBuilder(tenantID, len(updatePlans)+len(validManualWave0)+len(lockedDisable))
	for _, p := range updatePlans {
		if err := draftBuilder.add(p.cur.ID, p.cur.DraftVersion, routeGroupDraftUpdate{
			VersionDelta:         1,
			SetStrategy:          true,
			Strategy:             strategy,
			SetStatus:            true,
			Status:               domain.RouteGroupDraft,
			SetAllowedProjectIDs: true,
			AllowedProjectIDs:    p.cand.allowedProjects,
			KeepPublishedClean:   false,
		}); err != nil {
			return false, err
		}
	}
	for _, p := range validManualWave0 {
		upd := routeGroupDraftUpdate{VersionDelta: 1, KeepPublishedClean: false}
		if p.reviveDisabled {
			upd.SetStatus = true
			upd.Status = p.validateGroup.Status
		}
		if err := draftBuilder.add(p.cur.ID, p.cur.DraftVersion, upd); err != nil {
			return false, err
		}
	}
	for _, cur := range lockedDisable {
		if err := draftBuilder.add(cur.ID, cur.DraftVersion, routeGroupDraftUpdate{
			VersionDelta:       1,
			SetStatus:          true,
			Status:             domain.RouteGroupDisabled,
			KeepPublishedClean: true,
		}); err != nil {
			return false, err
		}
	}
	updatedByID, err := draftBuilder.execute(ctx, q)
	if err != nil {
		return false, err
	}

	type orderedPublishJob struct {
		orderIdx int
		job      routeGroupPublishJob
	}
	orderedJobs := make([]orderedPublishJob, 0, len(createPlans)+len(updatePlans)+len(validManualWave0))
	for _, p := range createPlans {
		g := createdByID[p.id]
		orderedJobs = append(orderedJobs, orderedPublishJob{
			orderIdx: p.orderIdx,
			job: routeGroupPublishJob{
				group:            g,
				expectedVersion:  g.DraftVersion,
				members:          p.members,
				pluginByProvider: p.pluginByProv,
				normalizedCR:     p.normalizedCR,
				isNewGroup:       true,
			},
		})
	}
	for _, p := range updatePlans {
		g := updatedByID[p.cur.ID]
		orderedJobs = append(orderedJobs, orderedPublishJob{
			orderIdx: p.orderIdx,
			job: routeGroupPublishJob{
				group:            g,
				expectedVersion:  g.DraftVersion,
				members:          p.members,
				pluginByProvider: p.pluginByProv,
				normalizedCR:     p.normalizedCR,
				isNewGroup:       false,
			},
		})
	}
	for _, p := range validManualWave0 {
		g := updatedByID[p.cur.ID]
		orderedJobs = append(orderedJobs, orderedPublishJob{
			orderIdx: p.orderIdx,
			job: routeGroupPublishJob{
				group:            g,
				expectedVersion:  g.DraftVersion,
				members:          p.nextMembers,
				pluginByProvider: p.pluginByProv,
				normalizedCR:     p.normalizedCR,
				isNewGroup:       false,
			},
		})
	}
	slices.SortFunc(orderedJobs, func(a, b orderedPublishJob) int {
		return a.orderIdx - b.orderIdx
	})
	publishJobs := make([]routeGroupPublishJob, len(orderedJobs))
	for i, oj := range orderedJobs {
		publishJobs[i] = oj.job
	}

	publishedByID, pubAuditsByGroup, err := publishRouteGroupsBatchTx(ctx, q, s.clock, tenantID, userID, publishJobs)
	if err != nil {
		return false, err
	}

	type orderedAuditEntry struct {
		orderIdx int
		entry    audit.Entry
	}
	allPubAudits := make([]orderedAuditEntry, 0, len(publishJobs))
	for _, oj := range orderedJobs {
		if entry, ok := pubAuditsByGroup[oj.job.group.ID]; ok {
			allPubAudits = append(allPubAudits, orderedAuditEntry{
				orderIdx: oj.orderIdx,
				entry:    entry,
			})
		}
	}

	res.Created += safeInt32(len(createPlans))
	res.Updated += safeInt32(len(updatePlans) + len(validManualWave0))
	res.Disabled += safeInt32(len(lockedDisable))

	if len(manualWaves) > 1 {
		for id, g := range publishedByID {
			lockedGroups[id] = g
		}
		for _, p := range validManualWave0 {
			freshMembersByGroup[p.cur.ID] = p.nextMembers
		}
		for waveIdx := 1; waveIdx < len(manualWaves); waveIdx++ {
			validWave, skippedWave, werr := prepareValidManualAppendPlans(
				manualWaves[waveIdx], lockedGroups, freshMembersByGroup, providersByID, entriesByKey, cloudCfgCache,
			)
			if werr != nil {
				return false, werr
			}
			res.SkippedManual += skippedWave
			if len(validWave) == 0 {
				continue
			}

			waveDelIDs := make([]string, len(validWave))
			waveMemberItems := make([]routeGroupMembersBatchItem, len(validWave))
			waveDraftBuilder := newRouteGroupDraftBatchBuilder(tenantID, len(validWave))
			for i, p := range validWave {
				waveDelIDs[i] = p.cur.ID
				waveMemberItems[i] = routeGroupMembersBatchItem{groupID: p.cur.ID, members: p.nextMembers}
				upd := routeGroupDraftUpdate{VersionDelta: 1, KeepPublishedClean: false}
				if p.reviveDisabled {
					upd.SetStatus = true
					upd.Status = p.validateGroup.Status
				}
				if err := waveDraftBuilder.add(p.cur.ID, p.cur.DraftVersion, upd); err != nil {
					return false, err
				}
			}
			if err := q.DeleteModelRouteMembersByGroups(ctx, sqlc.DeleteModelRouteMembersByGroupsParams{
				TenantID:      tenantID,
				RouteGroupIds: waveDelIDs,
			}); err != nil {
				return false, err
			}
			if err := insertModelRouteMembersMultiGroupBatch(ctx, q, tenantID, waveMemberItems); err != nil {
				return false, err
			}
			waveUpdatedByID, err := waveDraftBuilder.execute(ctx, q)
			if err != nil {
				return false, err
			}

			waveJobs := make([]routeGroupPublishJob, len(validWave))
			for i, p := range validWave {
				g := waveUpdatedByID[p.cur.ID]
				waveJobs[i] = routeGroupPublishJob{
					group:            g,
					expectedVersion:  g.DraftVersion,
					members:          p.nextMembers,
					pluginByProvider: p.pluginByProv,
					normalizedCR:     p.normalizedCR,
					isNewGroup:       false,
				}
			}
			wavePublishedByID, waveAudits, err := publishRouteGroupsBatchTx(ctx, q, s.clock, tenantID, userID, waveJobs)
			if err != nil {
				return false, err
			}
			for id, g := range wavePublishedByID {
				lockedGroups[id] = g
			}
			for _, p := range validWave {
				freshMembersByGroup[p.cur.ID] = p.nextMembers
				if entry, ok := waveAudits[p.cur.ID]; ok {
					allPubAudits = append(allPubAudits, orderedAuditEntry{
						orderIdx: p.orderIdx,
						entry:    entry,
					})
				}
			}
			res.Updated += safeInt32(len(validWave))
		}
	}

	anyChanged = res.Created > 0 || res.Updated > 0 || res.Disabled > 0

	slices.SortFunc(allPubAudits, func(a, b orderedAuditEntry) int {
		return a.orderIdx - b.orderIdx
	})
	auditEntries := make([]audit.Entry, 0, len(allPubAudits)+1)
	for _, oa := range allPubAudits {
		auditEntries = append(auditEntries, oa.entry)
	}
	if requireEnabled || anyChanged {
		auditEntries = append(auditEntries, audit.Entry{
			TenantID: tenantID,
			Action:   "reconcileAutoRouteGroups", ResourceType: "model_route_group", ResourceID: tenantID,
			Params: map[string]any{
				"created": res.Created, "updated": res.Updated, "disabled": res.Disabled,
				"skipped_manual": res.SkippedManual, "total_auto_groups": res.TotalAutoGroups,
				"min_providers": minProvs, "strategy": strategy,
			},
		})
	}
	if s.audit != nil && len(auditEntries) > 0 {
		if err := s.audit.RecordBatch(ctx, q, auditEntries); err != nil {
			return false, err
		}
	}
	return anyChanged, nil
}

func planManualGroupAppend(
	g sqlc.ModelRouteGroup,
	curMembers []domain.RouteMember,
	candMembers []autoGroupCandidateMember,
) ([]domain.RouteMember, bool) {
	isEmptyDisabled := g.Status == domain.RouteGroupDisabled && len(curMembers) == 0
	isCleanPublished := g.Status == domain.RouteGroupPublished && g.PublishedDraftVersion.Valid && g.PublishedDraftVersion.Int64 == g.DraftVersion
	if !isCleanPublished && !isEmptyDisabled {
		return nil, false
	}
	if len(curMembers) >= domain.MaxRouteMembers {
		return nil, false
	}
	type memberIdentity struct {
		providerID      string
		backendModel    string
		backendRouteRef string
	}
	existing := make(map[memberIdentity]bool, len(curMembers))
	var nextPriority int32
	for _, m := range curMembers {
		existing[memberIdentity{
			providerID:      m.ProviderID,
			backendModel:    m.BackendModel,
			backendRouteRef: m.BackendRouteRef,
		}] = true
		if m.Priority >= nextPriority {
			if m.Priority < math.MaxInt32 {
				nextPriority = m.Priority + 1
			} else {
				nextPriority = math.MaxInt32
			}
		}
	}
	var toAppend []domain.RouteMember
	for _, cm := range candMembers {
		if len(curMembers)+len(toAppend) >= domain.MaxRouteMembers {
			break
		}
		if !domain.ProjectScopeCovers(cm.allowedProjects, g.AllowedProjectIds) {
			continue
		}
		id := memberIdentity{
			providerID:      cm.member.ProviderID,
			backendModel:    cm.member.BackendModel,
			backendRouteRef: cm.member.BackendRouteRef,
		}
		if existing[id] {
			continue
		}
		existing[id] = true
		en := true
		added := cm.member
		added.Priority = nextPriority
		if nextPriority < math.MaxInt32 {
			nextPriority++
		}
		added.Weight = 1
		added.Enabled = &en
		toAppend = append(toAppend, added)
	}
	if len(toAppend) == 0 {
		return nil, false
	}
	next := make([]domain.RouteMember, 0, len(curMembers)+len(toAppend))
	next = append(next, curMembers...)
	next = append(next, toAppend...)
	return next, true
}

type autoGroupMemberTriple struct {
	key             string
	providerID      string
	backendModel    string
	backendRouteRef string
	protocol        string
}

func buildAutoGroupCandidates(entries []sqlc.ListEnabledCatalogEntriesForAutoGroupsRow) map[string]*autoGroupCandidate {
	out := make(map[string]*autoGroupCandidate, len(entries))
	seenTriple := make(map[autoGroupMemberTriple]bool, len(entries))
	cloudCfgByProvider := make(map[string]domain.UpstreamCloudConfig)
	for _, e := range entries {
		var cloudCfg domain.UpstreamCloudConfig
		if e.ProviderKind != domain.GatewayKindExternal {
			var ok bool
			if cloudCfg, ok = cloudCfgByProvider[e.ProviderID]; !ok {
				cloudCfg, _ = domain.ParseUpstreamCloudConfig(e.UpstreamConfig)
				cloudCfgByProvider[e.ProviderID] = cloudCfg
			}
		}
		proto := bestAutoGroupProtocolWithCloudCfg(e, cloudCfg)
		if proto == "" {
			continue
		}
		key, isAlias := canonicalAutoGroupKeyAndAlias(e.BackendModel, e.ModelSlug)
		if key == "" {
			continue
		}
		triple := autoGroupMemberTriple{
			key:             key,
			providerID:      e.ProviderID,
			backendModel:    e.BackendModel,
			backendRouteRef: e.BackendRouteRef,
			protocol:        proto,
		}
		if seenTriple[triple] {
			continue
		}
		seenTriple[triple] = true

		cand, ok := out[key]
		if !ok {
			disp := strings.TrimSpace(e.DisplayName)
			if disp == "" || isAlias {
				disp = key
			}
			allowed := slices.Clone(e.AllowedProjectIds)
			slices.Sort(allowed)
			cand = &autoGroupCandidate{
				key:             key,
				displayName:     disp,
				allowedProjects: allowed,
			}
			out[key] = cand
		} else {
			merged, conflict := intersectAllowedProjects(cand.allowedProjects, e.AllowedProjectIds)
			if conflict {
				cand.scopeConflict = true
			} else {
				cand.allowedProjects = merged
			}
		}

		en := true
		member := domain.RouteMember{
			ProviderID:      e.ProviderID,
			BackendModel:    e.BackendModel,
			BackendRouteRef: e.BackendRouteRef,
			Protocol:        proto,
			Priority:        safeInt32(len(cand.members)),
			Weight:          1,
			Enabled:         &en,
		}
		cand.members = append(cand.members, member)
		cand.memberDetails = append(cand.memberDetails, autoGroupCandidateMember{
			member:          member,
			allowedProjects: slices.Clone(e.AllowedProjectIds),
		})
		if !slices.Contains(cand.providerIDs, e.ProviderID) {
			cand.providerIDs = append(cand.providerIDs, e.ProviderID)
		}
	}
	return out
}

func canonicalAutoGroupKeyAndAlias(backendModel, modelSlug string) (string, bool) {
	slug := strings.TrimSpace(modelSlug)
	backend := strings.TrimSpace(backendModel)
	backendCanon := ""
	if backend != "" {
		backendCanon = modelmeta.SameModel(backend)
	}
	explicitAlias := false
	if slug != "" && backend != "" && !strings.EqualFold(slug, backend) {
		slugCanon := modelmeta.SameModel(slug)
		if slugCanon != "" && backendCanon != "" && slugCanon != backendCanon {
			explicitAlias = true
		}
	}
	if explicitAlias {
		norm, err := domain.NormalizeModelSlug(strings.ToLower(slug))
		if err == nil {
			return norm, true
		}
	}
	key := backendCanon
	if key == "" {
		key = strings.ToLower(slug)
	}
	norm, err := domain.NormalizeModelSlug(key)
	if err != nil {
		norm, err = domain.NormalizeModelSlug(modelSlug)
		if err != nil {
			return "", explicitAlias
		}
	}
	return norm, explicitAlias
}

func canonicalAutoGroupKey(backendModel, modelSlug string) string {
	key, _ := canonicalAutoGroupKeyAndAlias(backendModel, modelSlug)
	return key
}

func bestAutoGroupProtocolWithCloudCfg(e sqlc.ListEnabledCatalogEntriesForAutoGroupsRow, cloudCfg domain.UpstreamCloudConfig) string {
	low := strings.ToLower(e.BackendModel)
	order := []string{domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolAnthropic, domain.GatewayProtocolGemini}
	switch {
	case strings.Contains(low, "claude"):
		order = []string{domain.GatewayProtocolAnthropic, domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolGemini}
	case strings.Contains(low, "gemini"):
		order = []string{domain.GatewayProtocolGemini, domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolAnthropic}
	case strings.HasPrefix(low, "gpt-") || strings.HasPrefix(low, "o1") || strings.HasPrefix(low, "o3") || strings.HasPrefix(low, "o4"):
		order = []string{domain.GatewayProtocolResponses, domain.GatewayProtocolChat, domain.GatewayProtocolAnthropic, domain.GatewayProtocolGemini}
	}
	for _, want := range order {
		if !slices.Contains(e.Protocols, want) {
			continue
		}
		if e.ProviderKind == domain.GatewayKindExternal {
			if strings.TrimSpace(e.InferenceBaseUrl) != "" {
				return want
			}
			continue
		}
		if _, ok := domain.ResolveNativeProviderURLWithGemini(
			e.UpstreamProvider, cloudCfg, e.UpstreamBaseUrl, e.ChatBaseUrl, e.ResponsesBaseUrl, e.AnthropicBaseUrl, e.GeminiBaseUrl, want,
		); ok {
			return want
		}
	}
	return ""
}

func intersectAllowedProjects(a, b []string) ([]string, bool) {
	if len(a) == 0 {
		out := slices.Clone(b)
		slices.Sort(out)
		return slices.Compact(out), false
	}
	if len(b) == 0 {
		out := slices.Clone(a)
		slices.Sort(out)
		return slices.Compact(out), false
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(a) == 1 {
		if slices.Contains(b, a[0]) {
			return []string{a[0]}, false
		}
		return nil, true
	}
	if len(a) <= 64/len(b) {
		var out []string
		for _, id := range a {
			if slices.Contains(b, id) {
				out = append(out, id)
			}
		}
		if len(out) == 0 {
			return nil, true
		}
		slices.Sort(out)
		return slices.Compact(out), false
	}
	if slices.IsSorted(a) && slices.IsSorted(b) {
		var out []string
		for i, j := 0, 0; i < len(a) && j < len(b); {
			switch {
			case a[i] < b[j]:
				i++
			case a[i] > b[j]:
				j++
			default:
				id := a[i]
				if len(out) == 0 || out[len(out)-1] != id {
					out = append(out, id)
				}
				i++
				j++
			}
		}
		if len(out) == 0 {
			return nil, true
		}
		return out, false
	}
	set := make(map[string]struct{}, len(a))
	for _, id := range a {
		set[id] = struct{}{}
	}
	var out []string
	for _, id := range b {
		if _, ok := set[id]; ok {
			out = append(out, id)
			delete(set, id)
			if len(set) == 0 {
				break
			}
		}
	}
	if len(out) == 0 {
		return nil, true
	}
	slices.Sort(out)
	return out, false
}

func uniqueAutoGroupName(displayName, slug string, used map[string]bool) string {
	base := strings.TrimSpace(displayName)
	if base == "" {
		base = slug
	}
	if len([]rune(base)) > 90 {
		base = string([]rune(base)[:90])
	}
	if !used[strings.ToLower(base)] {
		return base
	}
	autoLabel := base + " (Auto)"
	if !used[strings.ToLower(autoLabel)] {
		return autoLabel
	}
	slugBase := slug
	if len([]rune(slugBase)) > 84 {
		slugBase = string([]rune(slugBase)[:84])
	}
	cand := slugBase + "-auto"
	if !used[strings.ToLower(cand)] {
		return cand
	}
	for n := 2; ; n++ {
		next := fmt.Sprintf("%s-auto-%d", slugBase, n)
		if !used[strings.ToLower(next)] {
			return next
		}
	}
}

type existingAutoGroupIndex struct {
	manualSlugs       map[string]bool
	manualBySlug      map[string]sqlc.ModelRouteGroup
	manualByCanonical map[string]sqlc.ModelRouteGroup
	usedNames         map[string]bool
	autoByKey         map[string]sqlc.ModelRouteGroup
}

func indexExistingRouteGroupsForAuto(groups []sqlc.ModelRouteGroup) existingAutoGroupIndex {
	idx := existingAutoGroupIndex{
		manualSlugs:       make(map[string]bool),
		manualBySlug:      make(map[string]sqlc.ModelRouteGroup),
		manualByCanonical: make(map[string]sqlc.ModelRouteGroup),
		usedNames:         make(map[string]bool, len(groups)),
		autoByKey:         make(map[string]sqlc.ModelRouteGroup),
	}
	for _, g := range groups {
		idx.usedNames[strings.ToLower(g.Name)] = true
		if g.ManagedMode == domain.RouteGroupManagedAuto && g.AutoModelKey != "" {
			idx.autoByKey[g.AutoModelKey] = g
			continue
		}
		lowSlug := strings.ToLower(g.ModelSlug)
		idx.manualSlugs[lowSlug] = true
		if _, exists := idx.manualBySlug[lowSlug]; !exists {
			idx.manualBySlug[lowSlug] = g
		}
		if ck := canonicalAutoGroupKey(g.ModelSlug, g.ModelSlug); ck != "" {
			lowCanon := strings.ToLower(ck)
			if _, exists := idx.manualByCanonical[lowCanon]; !exists {
				idx.manualByCanonical[lowCanon] = g
			}
		}
	}
	return idx
}

func (idx existingAutoGroupIndex) matchManualGroup(key string, hasExistingAuto bool) (sqlc.ModelRouteGroup, bool) {
	low := strings.ToLower(key)
	if g, ok := idx.manualBySlug[low]; ok {
		return g, true
	}
	if !hasExistingAuto {
		if g, ok := idx.manualByCanonical[low]; ok {
			return g, true
		}
	}
	return sqlc.ModelRouteGroup{}, false
}

func sameAutoMembers(a, b []domain.RouteMember) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ProviderID != b[i].ProviderID ||
			a[i].BackendModel != b[i].BackendModel ||
			a[i].BackendRouteRef != b[i].BackendRouteRef ||
			a[i].Protocol != b[i].Protocol ||
			a[i].IsEnabled() != b[i].IsEnabled() {
			return false
		}
	}
	return true
}
