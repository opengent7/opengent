package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type DeletePreviewRouteGroupImpact struct {
	ID                   string
	Name                 string
	ModelSlug            string
	Status               string
	Published            bool
	WillDisable          bool
	RemainingMemberCount int
	DecisionModelCleared bool
}

type DeletePreviewPolicyImpact struct {
	ID          string
	Name        string
	Enabled     bool
	WillDisable bool
}

type ProviderDeletePreview struct {
	ProviderID          string
	AffectedRouteGroups []DeletePreviewRouteGroupImpact
	AffectedPolicies    []DeletePreviewPolicyImpact
}

type RouteGroupDeletePreview struct {
	RouteGroupID               string
	Status                     string
	Published                  bool
	AffectedPolicies           []DeletePreviewPolicyImpact
	AffectedVirtualKeysCount   int
	FailClosedVirtualKeysCount int
}

func computeProviderPolicyDeleteImpact(policies []sqlc.ModelGatewayPolicy, providerID string) []DeletePreviewPolicyImpact {
	out := make([]DeletePreviewPolicyImpact, 0)
	for _, row := range policies {
		var acts domain.ModelGatewayPolicyActions
		if len(row.Actions) > 0 {
			if err := json.Unmarshal(row.Actions, &acts); err != nil {
				continue
			}
		}
		if !slices.Contains(acts.PreferProviderIDs, providerID) {
			continue
		}
		remaining := 0
		for _, pid := range acts.PreferProviderIDs {
			if pid != providerID {
				remaining++
			}
		}
		hasAction := acts.Deny || acts.CapMaxTokens != nil || acts.SetReasoningEffort != "" ||
			remaining > 0 || acts.RequirePIIRedaction || acts.InjectSystemPrompt != nil
		out = append(out, DeletePreviewPolicyImpact{
			ID:          row.ID,
			Name:        row.Name,
			Enabled:     row.Enabled,
			WillDisable: row.Enabled && !hasAction,
		})
	}
	return out
}

func computeRouteGroupPolicyDeleteImpact(policies []sqlc.ModelGatewayPolicy, groupID string) []DeletePreviewPolicyImpact {
	out := make([]DeletePreviewPolicyImpact, 0)
	for _, row := range policies {
		var cond domain.ModelGatewayPolicyConditions
		if len(row.Conditions) > 0 {
			if err := json.Unmarshal(row.Conditions, &cond); err != nil {
				continue
			}
		}
		if !slices.Contains(cond.RouteGroupIDs, groupID) {
			continue
		}
		remaining := 0
		for _, gid := range cond.RouteGroupIDs {
			if gid != groupID {
				remaining++
			}
		}
		out = append(out, DeletePreviewPolicyImpact{
			ID:          row.ID,
			Name:        row.Name,
			Enabled:     row.Enabled,
			WillDisable: row.Enabled && remaining == 0,
		})
	}
	return out
}

func computeRouteGroupVirtualKeyDeleteImpact(keys []sqlc.ModelVirtualKey, groupID string) (updatedCount, failClosedCount int) {
	for _, k := range keys {
		if !slices.Contains(k.RouteGroupIds, groupID) {
			continue
		}
		remaining := 0
		for _, gid := range k.RouteGroupIds {
			if gid != groupID {
				remaining++
			}
		}
		if remaining == 0 {
			failClosedCount++
		} else {
			updatedCount++
		}
	}
	return updatedCount, failClosedCount
}

func (s *ModelGatewayService) PreviewDeleteProvider(ctx context.Context, id string) (*ProviderDeletePreview, error) {
	out := &ProviderDeletePreview{
		ProviderID:          id,
		AffectedRouteGroups: []DeletePreviewRouteGroupImpact{},
		AffectedPolicies:    []DeletePreviewPolicyImpact{},
	}
	sc, _, err := tenantAuth(ctx, authz.ModelGatewayManage)
	if err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	sc.ReadOnly = true
	sc.RepeatableRead = true
	tenantID := sc.TenantID
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		if _, err := loadGatewayProvider(ctx, q, tenantID, id, false); err != nil {
			return err
		}
		groups, err := q.ListAllModelRouteGroups(ctx, tenantID)
		if err != nil {
			return err
		}
		matchMember := func(m domain.RouteMember) bool { return m.ProviderID == id }
		matchDecision := func(dm *domain.DecisionModelConfig) bool { return dm != nil && dm.ProviderID == id }

		var membersByGroup map[string][]domain.RouteMember
		var pubRevByID map[string]sqlc.ModelRouteRevision
		if len(groups) > 0 {
			allMemberRows, err := q.ListAllModelRouteMembers(ctx, tenantID)
			if err != nil {
				return err
			}
			membersByGroup = groupRouteMembersByGroupID(allMemberRows)
			revIDs := make([]string, 0, len(groups))
			seenRevs := make(map[string]struct{}, len(groups))
			for _, g := range groups {
				if g.Status == domain.RouteGroupPublished && g.PublishedRevisionID.Valid {
					if _, ok := seenRevs[g.PublishedRevisionID.String]; !ok {
						seenRevs[g.PublishedRevisionID.String] = struct{}{}
						revIDs = append(revIDs, g.PublishedRevisionID.String)
					}
				}
			}
			if len(revIDs) > 0 {
				pubRevs, err := q.ListModelRouteRevisionsByIDs(ctx, sqlc.ListModelRouteRevisionsByIDsParams{
					TenantID: tenantID,
					Ids:      revIDs,
				})
				if err != nil {
					return err
				}
				pubRevByID = make(map[string]sqlc.ModelRouteRevision, len(pubRevs))
				for _, r := range pubRevs {
					pubRevByID[r.ID] = r
				}
			}
		}

		minAutoProviders := domain.DefaultAutoGroupMinProviders
		loadedAutoMin := false

		for _, g := range groups {
			draftMembers := membersByGroup[g.ID]
			draftCR, err := domain.ParseContentRouting(g.ContentRouting)
			if err != nil {
				return err
			}

			draftMemberMatched := slices.ContainsFunc(draftMembers, matchMember)
			decisionCleared := draftCR != nil && matchDecision(draftCR.DecisionModel)

			publishedAffected := false
			published := g.Status == domain.RouteGroupPublished
			if published && g.PublishedRevisionID.Valid {
				if prevRev, ok := pubRevByID[g.PublishedRevisionID.String]; ok && prevRev.RouteGroupID == g.ID {
					publishedAffected = publishedRevisionMatches(prevRev.StrategySnapshot, prevRev.MembersSnapshot, matchMember, matchDecision)
				}
			}

			if !draftMemberMatched && !decisionCleared && !publishedAffected {
				continue
			}

			pruned := pruneRouteGroupDraft(g.Strategy, g.ManualMemberRef, draftCR, draftMembers, matchMember, matchDecision)

			if g.ManagedMode == domain.RouteGroupManagedAuto && !loadedAutoMin {
				secPolicy, perr := loadSecurityPolicy(ctx, q, tenantID)
				if perr != nil {
					return perr
				}
				if secPolicy.ModelGatewayAutoGroupMinProviders >= 1 {
					minAutoProviders = secPolicy.ModelGatewayAutoGroupMinProviders
				}
				loadedAutoMin = true
			}

			enabledCount, distinctProviders := countEnabledMembersAndProviders(pruned.Members)
			willDisable := false
			if published {
				canRepublish := !pruned.ManualPickRemoved && enabledCount > 0 &&
					(g.ManagedMode != domain.RouteGroupManagedAuto || distinctProviders >= minAutoProviders)
				if !canRepublish {
					willDisable = true
				} else {
					prunedGroup := g
					if pruned.ManualRefChanged {
						prunedGroup.ManualMemberRef = pruned.ManualMemberRef
					}
					if _, _, verr := validateRouteGroupPublishCandidatesWithMode(ctx, q, tenantID, prunedGroup, pruned.Members, pruned.ContentRouting, false); verr != nil {
						if isPublishFallbackErr(verr) {
							willDisable = true
						} else {
							return verr
						}
					}
				}
			}

			out.AffectedRouteGroups = append(out.AffectedRouteGroups, DeletePreviewRouteGroupImpact{
				ID:                   g.ID,
				Name:                 g.Name,
				ModelSlug:            g.ModelSlug,
				Status:               g.Status,
				Published:            published,
				WillDisable:          willDisable,
				RemainingMemberCount: enabledCount,
				DecisionModelCleared: decisionCleared,
			})
		}

		policies, err := q.ListAllModelGatewayPolicies(ctx, tenantID)
		if err != nil {
			return err
		}
		out.AffectedPolicies = computeProviderPolicyDeleteImpact(policies, id)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	return out, nil
}

func (s *ModelRouteGroupService) PreviewDelete(ctx context.Context, id string) (*RouteGroupDeletePreview, error) {
	out := &RouteGroupDeletePreview{
		RouteGroupID:     id,
		AffectedPolicies: []DeletePreviewPolicyImpact{},
	}
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		g, err := loadRouteGroup(ctx, q, tenantID, id, false)
		if err != nil {
			return err
		}
		out.Status = g.Status
		out.Published = g.Status == domain.RouteGroupPublished

		policies, err := q.ListAllModelGatewayPolicies(ctx, tenantID)
		if err != nil {
			return err
		}
		out.AffectedPolicies = computeRouteGroupPolicyDeleteImpact(policies, id)

		keys, err := q.ListActiveModelVirtualKeysWithBindings(ctx, tenantID)
		if err != nil {
			return err
		}
		out.AffectedVirtualKeysCount, out.FailClosedVirtualKeysCount = computeRouteGroupVirtualKeyDeleteImpact(keys, id)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
