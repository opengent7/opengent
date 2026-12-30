package service

import (
	"context"
	"fmt"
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

type autoGroupCandidate struct {
	key             string
	displayName     string
	members         []domain.RouteMember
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
	minProvs := policy.ModelGatewayAutoGroupMinProviders
	if minProvs < 1 {
		minProvs = domain.DefaultAutoGroupMinProviders
	}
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

	manualSlugs := map[string]bool{}
	usedNames := map[string]bool{}
	autoByKey := map[string]sqlc.ModelRouteGroup{}
	for _, g := range groups {
		usedNames[strings.ToLower(g.Name)] = true
		if g.ManagedMode == domain.RouteGroupManagedAuto && g.AutoModelKey != "" {
			autoByKey[g.AutoModelKey] = g
		} else {
			manualSlugs[strings.ToLower(g.ModelSlug)] = true
		}
	}

	var membersByGroup map[string][]domain.RouteMember
	if len(autoByKey) > 0 {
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

	for _, k := range keys {
		cand := candidates[k]
		if cand.scopeConflict || len(cand.providerIDs) < minProvs || len(cand.members) == 0 {
			continue
		}
		if manualSlugs[strings.ToLower(k)] {
			res.SkippedManual++
			continue
		}
		members := cand.members
		if len(members) > domain.MaxRouteMembers {
			members = members[:domain.MaxRouteMembers]
		}
		existing, hasExisting := autoByKey[k]
		if !hasExisting {
			name := uniqueAutoGroupName(cand.displayName, k, usedNames)
			usedNames[strings.ToLower(name)] = true
			created, cerr := q.CreateAutoModelRouteGroup(ctx, sqlc.CreateAutoModelRouteGroupParams{
				ID: ids.New(ids.ModelRouteGroup), TenantID: tenantID, Name: name, ModelSlug: k,
				Description: "", Strategy: strategy, AffinityMode: domain.RouteAffinitySession,
				SinkMode: domain.RouteSinkSink, FirstTokenTimeoutSec: 0, PatienceSec: 0,
				ManualMemberRef: "", AllowedProjectIds: cand.allowedProjects,
				CreatedBy: text(userID), ContentRouting: []byte("{}"), AutoModelKey: k,
			})
			if cerr != nil {
				return false, cerr
			}
			if _, _, merr := replaceMembers(ctx, q, tenantID, created.ID, members); merr != nil {
				return false, merr
			}
			if _, _, perr := s.publishTx(ctx, q, tenantID, userID, created, created.DraftVersion); perr != nil {
				return false, perr
			}
			autoByKey[k] = created
			res.Created++
			anyChanged = true
			continue
		}

		preNeedsUpdate := !sameAutoMembers(membersByGroup[existing.ID], members) ||
			existing.Strategy != strategy ||
			!slices.Equal(existing.AllowedProjectIds, cand.allowedProjects) ||
			existing.Status != domain.RouteGroupPublished
		if !preNeedsUpdate {
			continue
		}

		cur, lerr := s.loadRouteGroupForUpdate(ctx, q, tenantID, existing.ID)
		if lerr != nil {
			return false, lerr
		}
		curRows, rerr := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: tenantID, RouteGroupID: cur.ID})
		if rerr != nil {
			return false, rerr
		}
		curMembers := rowsToRouteMembers(curRows)
		needsUpdate := !sameAutoMembers(curMembers, members) ||
			cur.Strategy != strategy ||
			!slices.Equal(cur.AllowedProjectIds, cand.allowedProjects) ||
			cur.Status != domain.RouteGroupPublished
		if !needsUpdate {
			continue
		}
		if _, _, merr := replaceMembers(ctx, q, tenantID, cur.ID, members); merr != nil {
			return false, merr
		}
		updated, uerr := q.UpdateModelRouteGroupDraft(ctx, sqlc.UpdateModelRouteGroupDraftParams{
			TenantID: tenantID, ID: cur.ID,
			Strategy:           text(strategy),
			Status:             text(domain.RouteGroupDraft),
			AllowedProjectIds:  cand.allowedProjects,
			KeepPublishedClean: false,
		})
		if uerr != nil {
			return false, uerr
		}
		if _, _, perr := s.publishTx(ctx, q, tenantID, userID, updated, updated.DraftVersion); perr != nil {
			return false, perr
		}
		res.Updated++
		anyChanged = true
	}

	autoKeys := make([]string, 0, len(autoByKey))
	for k := range autoByKey {
		autoKeys = append(autoKeys, k)
	}
	slices.Sort(autoKeys)
	for _, k := range autoKeys {
		existing := autoByKey[k]
		cand, ok := candidates[k]
		eligible := ok && !cand.scopeConflict && len(cand.providerIDs) >= minProvs && len(cand.members) > 0 && !manualSlugs[strings.ToLower(k)]
		if eligible {
			res.TotalAutoGroups++
			continue
		}
		if existing.Status == domain.RouteGroupDisabled {
			continue
		}
		cur, lerr := s.loadRouteGroupForUpdate(ctx, q, tenantID, existing.ID)
		if lerr != nil {
			return false, lerr
		}
		if _, uerr := q.UpdateModelRouteGroupDraft(ctx, sqlc.UpdateModelRouteGroupDraftParams{
			TenantID: tenantID, ID: cur.ID,
			Status:             text(domain.RouteGroupDisabled),
			KeepPublishedClean: true,
		}); uerr != nil {
			return false, uerr
		}
		res.Disabled++
		anyChanged = true
	}

	if requireEnabled || anyChanged {
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID,
			Action:   "reconcileAutoRouteGroups", ResourceType: "model_route_group", ResourceID: tenantID,
			Params: map[string]any{
				"created": res.Created, "updated": res.Updated, "disabled": res.Disabled,
				"skipped_manual": res.SkippedManual, "total_auto_groups": res.TotalAutoGroups,
				"min_providers": minProvs, "strategy": strategy,
			},
		}); err != nil {
			return false, err
		}
	}
	return anyChanged, nil
}

func buildAutoGroupCandidates(entries []sqlc.ListEnabledCatalogEntriesForAutoGroupsRow) map[string]*autoGroupCandidate {
	out := map[string]*autoGroupCandidate{}
	seenTriple := map[string]bool{}
	for _, e := range entries {
		proto := bestAutoGroupProtocol(e)
		if proto == "" {
			continue
		}
		key := canonicalAutoGroupKey(e.BackendModel, e.ModelSlug)
		if key == "" {
			continue
		}
		triple := key + "\x00" + e.ProviderID + "\x00" + e.BackendModel + "\x00" + e.BackendRouteRef + "\x00" + proto
		if seenTriple[triple] {
			continue
		}
		seenTriple[triple] = true

		cand, ok := out[key]
		if !ok {
			disp := strings.TrimSpace(e.DisplayName)
			if disp == "" {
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
		cand.members = append(cand.members, domain.RouteMember{
			ProviderID:      e.ProviderID,
			BackendModel:    e.BackendModel,
			BackendRouteRef: e.BackendRouteRef,
			Protocol:        proto,
			Priority:        int32(len(cand.members)), //nolint:gosec // bounded
			Weight:          1,
			Enabled:         &en,
		})
		if !slices.Contains(cand.providerIDs, e.ProviderID) {
			cand.providerIDs = append(cand.providerIDs, e.ProviderID)
		}
	}
	return out
}

func canonicalAutoGroupKey(backendModel, modelSlug string) string {
	key := modelmeta.SameModel(backendModel)
	if key == "" {
		key = strings.ToLower(strings.TrimSpace(modelSlug))
	}
	norm, err := domain.NormalizeModelSlug(key)
	if err != nil {
		norm, err = domain.NormalizeModelSlug(modelSlug)
		if err != nil {
			return ""
		}
	}
	return norm
}

func bestAutoGroupProtocol(e sqlc.ListEnabledCatalogEntriesForAutoGroupsRow) string {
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
		cloudCfg, _ := domain.ParseUpstreamCloudConfig(e.UpstreamConfig)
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
