package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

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

// computeProviderPolicyDeleteImpact mirrors cleanupPoliciesForDeletedProviderTx without mutating state.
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

// computeRouteGroupPolicyDeleteImpact mirrors cleanupReferencesForDeletedRouteGroupTx for policies.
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

// computeRouteGroupVirtualKeyDeleteImpact mirrors cleanupReferencesForDeletedRouteGroupTx for virtual keys.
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

// PreviewDeleteProvider computes read-only D-137 cascade impacts for deleting a model gateway provider.
func (s *ModelGatewayService) PreviewDeleteProvider(ctx context.Context, id string) (*ProviderDeletePreview, error) {
	out := &ProviderDeletePreview{
		ProviderID:          id,
		AffectedRouteGroups: []DeletePreviewRouteGroupImpact{},
		AffectedPolicies:    []DeletePreviewPolicyImpact{},
	}
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		if _, err := loadGatewayProvider(ctx, q, tenantID, id, false); err != nil {
			return err
		}
		groups, err := q.ListAllModelRouteGroups(ctx, tenantID)
		if err != nil {
			return err
		}
		matchMember := func(m domain.RouteMember) bool { return m.ProviderID == id }
		matchDecision := func(dm *domain.DecisionModelConfig) bool { return dm != nil && dm.ProviderID == id }

		minAutoProviders := domain.DefaultAutoGroupMinProviders
		loadedAutoMin := false

		for _, g := range groups {
			rows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: tenantID, RouteGroupID: g.ID})
			if err != nil {
				return err
			}
			draftMembers := rowsToRouteMembers(rows)
			draftCR, err := domain.ParseContentRouting(g.ContentRouting)
			if err != nil {
				return err
			}

			draftMemberMatched := slices.ContainsFunc(draftMembers, matchMember)
			decisionCleared := draftCR != nil && matchDecision(draftCR.DecisionModel)

			publishedAffected := false
			published := g.Status == domain.RouteGroupPublished
			if published && g.PublishedRevisionID.Valid {
				prevRev, rerr := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{
					TenantID: tenantID, RouteGroupID: g.ID, ID: g.PublishedRevisionID.String,
				})
				if rerr != nil && !errors.Is(rerr, pgx.ErrNoRows) {
					return rerr
				}
				if rerr == nil {
					publishedAffected = publishedRevisionMatches(prevRev.StrategySnapshot, prevRev.MembersSnapshot, matchMember, matchDecision)
				}
			}

			// Match routeGroupAffected prefilter in detachFromRouteGroupsTx so unrelated groups
			// with stale content-routing references or priority gaps are never reported as affected.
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
					if _, _, verr := validateRouteGroupPublishCandidates(ctx, q, tenantID, prunedGroup, pruned.Members, pruned.ContentRouting); verr != nil {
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
		return nil, err
	}
	return out, nil
}

// PreviewDelete computes read-only D-137 cascade impacts for deleting a model route group.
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
