package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type T3ManagedSettingRuleView struct {
	Value  any  `json:"value"`
	Locked bool `json:"locked"`
}

type PlatformT3PolicyView struct {
	Organization                string                              `json:"organization"`
	SupportURL                  string                              `json:"support_url"`
	MaxRuntimeModeCeiling       string                              `json:"max_runtime_mode_ceiling"`
	AllowedClients              []string                            `json:"allowed_clients"`
	AllowWebhookTasks           bool                                `json:"allow_webhook_tasks"`
	AllowPreviewTunnel          bool                                `json:"allow_preview_tunnel"`
	AllowWorktreeLayoutCommands bool                                `json:"allow_worktree_layout_commands"`
	AllowLinkedEnvironments     bool                                `json:"allow_linked_environments"`
	ManagedSettings             map[string]T3ManagedSettingRuleView `json:"managed_settings"`
	AllowedSettingKeys          []string                            `json:"allowed_setting_keys"`
	Runnable                    bool                                `json:"runnable"`
	Conflicts                   []domain.T3PolicyConflict           `json:"conflicts"`
}

type UpdatePlatformT3PolicyInput struct {
	Organization                *string
	SupportURL                  *string
	MaxRuntimeModeCeiling       *string
	AllowedClients              *[]string
	AllowWebhookTasks           *bool
	AllowPreviewTunnel          *bool
	AllowWorktreeLayoutCommands *bool
	AllowLinkedEnvironments     *bool
	ManagedSettings             *map[string]T3ManagedSettingRuleView
}

type TenantT3PolicyView struct {
	Organization                        string                              `json:"organization"`
	SupportURL                          string                              `json:"support_url"`
	MaxRuntimeMode                      string                              `json:"max_runtime_mode"`
	AllowedClients                      []string                            `json:"allowed_clients"`
	AllowWebhookTasks                   string                              `json:"allow_webhook_tasks"`
	AllowPreviewTunnel                  string                              `json:"allow_preview_tunnel"`
	AllowWorktreeLayoutCommands         string                              `json:"allow_worktree_layout_commands"`
	AllowLinkedEnvironments             string                              `json:"allow_linked_environments"`
	ManagedSettings                     map[string]T3ManagedSettingRuleView `json:"managed_settings"`
	AllowedSettingKeys                  []string                            `json:"allowed_setting_keys"`
	EffectiveOrganization               string                              `json:"effective_organization"`
	EffectiveSupportURL                 string                              `json:"effective_support_url"`
	EffectiveMaxRuntimeMode             string                              `json:"effective_max_runtime_mode"`
	EffectiveClients                    []string                            `json:"effective_clients"`
	EffectiveWebhookTasks               bool                                `json:"effective_webhook_tasks"`
	EffectivePreviewTunnel              bool                                `json:"effective_preview_tunnel"`
	EffectiveWorktreeLayoutCommands     bool                                `json:"effective_worktree_layout_commands"`
	EffectiveLinkedEnvironments         bool                                `json:"effective_linked_environments"`
	PlatformMaxRuntimeModeCeiling       string                              `json:"platform_max_runtime_mode_ceiling"`
	PlatformAllowedClients              []string                            `json:"platform_allowed_clients"`
	PlatformAllowWebhookTasks           bool                                `json:"platform_allow_webhook_tasks"`
	PlatformAllowPreviewTunnel          bool                                `json:"platform_allow_preview_tunnel"`
	PlatformAllowWorktreeLayoutCommands bool                                `json:"platform_allow_worktree_layout_commands"`
	PlatformAllowLinkedEnvironments     bool                                `json:"platform_allow_linked_environments"`
	PlatformManagedSettings             map[string]T3ManagedSettingRuleView `json:"platform_managed_settings"`
	Runnable                            bool                                `json:"runnable"`
	Conflicts                           []domain.T3PolicyConflict           `json:"conflicts"`
}

type UpdateTenantT3PolicyInput struct {
	Organization                *string
	SupportURL                  *string
	MaxRuntimeMode              *string
	AllowedClients              *[]string
	AllowWebhookTasks           *string
	AllowPreviewTunnel          *string
	AllowWorktreeLayoutCommands *string
	AllowLinkedEnvironments     *string
	ManagedSettings             *map[string]T3ManagedSettingRuleView
}

type PreviewTenantT3PolicyInput struct {
	InstanceID  string
	DraftPolicy *UpdateTenantT3PolicyInput
}

type TenantT3PolicyPreviewView struct {
	Scope                 string                 `json:"scope"`
	InstanceID            string                 `json:"instance_id,omitempty"`
	PolicyJSON            map[string]any         `json:"policy_json"`
	EffectiveDigest       string                 `json:"effective_digest"`
	DesiredDigest         string                 `json:"desired_digest,omitempty"`
	AppliedDigest         string                 `json:"applied_digest,omitempty"`
	RestartRequired       bool                   `json:"restart_required"`
	LockedSettings        []string               `json:"locked_settings"`
	PolicyApplication     *PolicyApplicationView `json:"policy_application,omitempty"`
	DesiredMCPLimitations []domain.MCPLimitation `json:"desired_mcp_limitations,omitempty"`
}

type PolicyApplicationView struct {
	State string `json:"state"`
	domain.PolicyReceipt
}

type T3PolicyService struct {
	agentPackages  *AgentPackageDelivery
	store          Store
	instanceSync   CapabilitySyncer
	audit          *audit.Recorder
	runtimeStatus  func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error)
	gatewayEnabled bool
}

func (s *T3PolicyService) SetAgentPackageDelivery(d *AgentPackageDelivery) {
	s.agentPackages = d
}

func (s *T3PolicyService) SetPolicyRuntime(status func(context.Context, sqlc.AgentInstance) (runtimeagent.StatusResponse, error), gatewayEnabled bool) {
	s.runtimeStatus = status
	s.gatewayEnabled = gatewayEnabled
}

func (s *T3PolicyService) SetInstanceSyncer(syncer CapabilitySyncer) {
	s.instanceSync = syncer
}

func NewT3PolicyService(s Store, rec *audit.Recorder) *T3PolicyService {
	return &T3PolicyService{store: s, audit: rec}
}

func (s *T3PolicyService) GetPlatformPolicy(ctx context.Context) (PlatformT3PolicyView, error) {
	if err := authorizePlatformT3Policy(ctx); err != nil {
		return PlatformT3PolicyView{}, err
	}
	var (
		raw    []byte
		loaded bool
	)
	err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		got, err := q.GetPlatformT3Policy(ctx)
		if err != nil {
			return err
		}
		raw = got
		loaded = true
		return nil
	})
	if err != nil && !loaded {
		return PlatformT3PolicyView{}, fmt.Errorf("get platform T3 policy: %w", err)
	}
	plat, legacyURL, parseErr := domain.ParseStoredPlatformT3Policy(raw)
	if parseErr != nil {
		return PlatformT3PolicyView{}, fmt.Errorf("get platform T3 policy: %w", parseErr)
	}
	if err != nil {
		return PlatformT3PolicyView{}, fmt.Errorf("get platform T3 policy: %w", err)
	}
	out := platformT3PolicyView(plat)
	if legacyURL != "" {
		out.SupportURL = legacyURL
	}
	return out, nil
}

func (s *T3PolicyService) UpdatePlatformPolicy(ctx context.Context, in UpdatePlatformT3PolicyInput) (PlatformT3PolicyView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return PlatformT3PolicyView{}, err
	}
	if err := authorizePlatformT3Policy(ctx); err != nil {
		return PlatformT3PolicyView{}, err
	}
	var out PlatformT3PolicyView
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := q.LockPlatformT3Policy(ctx)
		if err != nil {
			return err
		}
		prev, legacyURL, err := domain.ParseStoredPlatformT3Policy(raw)
		if err != nil {
			return t3PolicyBlocked("invalid_platform_policy", nil)
		}
		next := applyPlatformT3PolicyPatch(prev, in)
		norm, err := next.NormalizeAndValidate()
		if err != nil {
			return mapT3PolicyError(err, true)
		}
		if !slices.Contains(norm.AllowedClients, domain.T3PolicyClientLocalBrowser) {
			return invalidArgument("allowed_clients", errors.New("platform policy must include local-browser"))
		}
		encoded, err := norm.JSON()
		if err != nil {
			return err
		}
		saved, err := q.UpdatePlatformT3Policy(ctx, encoded)
		if err != nil {
			return err
		}
		persisted, err := domain.ParsePlatformT3Policy(saved)
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action:       "updatePlatformT3Policy",
			ResourceType: "platform_settings",
			ResourceID:   "platform",
			Params: map[string]any{
				"organization":                   persisted.Organization,
				"max_runtime_mode_ceiling":       persisted.MaxRuntimeModeCeiling,
				"allowed_clients":                persisted.AllowedClients,
				"allow_webhook_tasks":            persisted.AllowWebhookTasks,
				"allow_preview_tunnel":           persisted.AllowPreviewTunnel,
				"allow_worktree_layout_commands": persisted.AllowWorktreeLayoutCommands,
				"allow_linked_environments":      persisted.AllowLinkedEnvironments,
				"managed_settings_count":         len(persisted.ManagedSettings),
			},
		}); err != nil {
			return err
		}
		if legacyURL != "" || !prev.Equal(persisted) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if tx != nil {
				if err := s.reconcilePlatformPolicyTenantsBatchTx(ctx, q, tx, prev, persisted, legacyURL); err != nil {
					return err
				}
			} else {
				tenantIDs, err := q.ListPolicyTenantIDs(ctx)
				if err != nil {
					return err
				}
				var platCache *t3PolicyPlatformCache
				for _, tid := range tenantIDs {
					if err := ctx.Err(); err != nil {
						return err
					}
					tenantRaw, err := q.LockTenantT3Policy(ctx, tid)
					if err != nil {
						if errors.Is(err, pgx.ErrNoRows) {
							continue
						}
						return err
					}
					ten, err := domain.ParseTenantT3Policy(tenantRaw)
					if err != nil {
						return fmt.Errorf("parse locked tenant %s T3 policy: %w", tid, err)
					}
					prevEff := domain.ResolveEffectiveT3Policy(prev, ten)
					nextEff := domain.ResolveEffectiveT3Policy(persisted, ten)
					removeInheritedLink := legacyURL != "" && prevEff.SupportURL == ""
					if prevEff.Equal(nextEff) && !removeInheritedLink {
						continue
					}
					if platCache == nil {
						platCache = &t3PolicyPlatformCache{}
					}
					if err := s.reconcileTenantPolicyDigestsWithCache(ctx, q, tx, tid, prevEff, nextEff, platCache); err != nil {
						return err
					}
				}
			}
		}
		out = platformT3PolicyView(persisted)
		return nil
	})
	if err != nil {
		return PlatformT3PolicyView{}, fmt.Errorf("update platform T3 policy: %w", err)
	}
	return out, nil
}

func (s *T3PolicyService) GetTenantPolicy(ctx context.Context) (TenantT3PolicyView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return TenantT3PolicyView{}, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return TenantT3PolicyView{}, err
	}
	plat, ten, err := s.loadTenantPolicyPair(ctx, sc.TenantID)
	if err != nil {
		return TenantT3PolicyView{}, fmt.Errorf("get tenant T3 policy: %w", err)
	}
	return tenantT3PolicyView(plat, ten), nil
}

func (s *T3PolicyService) UpdateTenantPolicy(ctx context.Context, in UpdateTenantT3PolicyInput) (TenantT3PolicyView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return TenantT3PolicyView{}, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return TenantT3PolicyView{}, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return TenantT3PolicyView{}, err
	}
	var out TenantT3PolicyView
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		platformRaw, err := q.GetPlatformT3PolicyForShare(ctx)
		if err != nil {
			return err
		}
		plat, err := domain.ParsePlatformT3Policy(platformRaw)
		if err != nil {
			return fmt.Errorf("parse shared-locked platform T3 policy: %w", err)
		}
		raw, err := q.LockTenantT3Policy(ctx, sc.TenantID)
		if err != nil {
			return notFoundOr(err, "tenant")
		}
		prev, err := domain.ParseTenantT3Policy(raw)
		if err != nil {
			return t3PolicyBlocked("invalid_tenant_policy", nil)
		}
		next := applyTenantT3PolicyPatch(prev, in)
		norm, err := normalizeTenantPolicyForWrite(next, plat)
		if err != nil {
			return err
		}
		encoded, err := norm.JSON()
		if err != nil {
			return err
		}
		saved, err := q.SetTenantT3Policy(ctx, sqlc.SetTenantT3PolicyParams{
			ID:       sc.TenantID,
			T3Policy: encoded,
		})
		if err != nil {
			return notFoundOr(err, "tenant")
		}
		persisted, err := domain.ParseTenantT3Policy(saved)
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action:       "updateTenantT3Policy",
			ResourceType: "tenant",
			ResourceID:   sc.TenantID,
			Params: map[string]any{
				"organization":                   persisted.Organization,
				"max_runtime_mode":               persisted.MaxRuntimeMode,
				"allowed_clients":                persisted.AllowedClients,
				"allow_webhook_tasks":            persisted.AllowWebhookTasks,
				"allow_preview_tunnel":           persisted.AllowPreviewTunnel,
				"allow_worktree_layout_commands": persisted.AllowWorktreeLayoutCommands,
				"allow_linked_environments":      persisted.AllowLinkedEnvironments,
				"managed_settings_count":         len(persisted.ManagedSettings),
			},
		}); err != nil {
			return err
		}
		prevEff := domain.ResolveEffectiveT3Policy(plat, prev)
		nextEff := domain.ResolveEffectiveT3Policy(plat, persisted)
		if !prevEff.Equal(nextEff) {
			if err := s.reconcileTenantPolicyDigests(ctx, q, tx, sc.TenantID, prevEff, nextEff); err != nil {
				return err
			}
		}
		out = tenantT3PolicyView(plat, persisted)
		return nil
	})
	if err != nil {
		return TenantT3PolicyView{}, fmt.Errorf("update tenant T3 policy: %w", err)
	}
	return out, nil
}

func (s *T3PolicyService) PreviewTenantPolicy(ctx context.Context, in PreviewTenantT3PolicyInput) (TenantT3PolicyPreviewView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return TenantT3PolicyPreviewView{}, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return TenantT3PolicyPreviewView{}, err
	}
	instID := strings.TrimSpace(in.InstanceID)
	var out TenantT3PolicyPreviewView
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: instID == "", RepeatableRead: true}
	var probe *sqlc.AgentInstance
	var status *runtimeagent.StatusResponse
	preview := func(q *sqlc.Queries) error {
		plat, err := loadPlatformT3Policy(ctx, q)
		if err != nil {
			return err
		}
		ten, err := loadTenantT3Policy(ctx, q, sc.TenantID)
		if err != nil {
			return notFoundOr(err, "tenant")
		}
		if in.DraftPolicy != nil {
			ten = applyTenantT3PolicyPatch(ten, *in.DraftPolicy)
			ten, err = normalizeTenantPolicyForWrite(ten, plat)
			if err != nil {
				return err
			}
		}
		effective := domain.ResolveEffectiveT3Policy(plat, ten)
		if !effective.Runnable {
			return t3PolicyBlocked("policy_not_runnable", effective.Conflicts)
		}

		if instID == "" {
			managedOnly, err := instanceManagedOnly(ctx, q, sqlc.AgentInstance{TenantID: sc.TenantID})
			if err != nil {
				return err
			}
			baseDoc := domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{
				Organization: effective.Organization,
			})
			doc := domain.ApplyEffectiveT3PolicyToDocument(baseDoc, effective, nil, managedOnly)
			raw, err := domain.MarshalManagedPolicy(doc)
			if err != nil {
				return err
			}
			var policyObj map[string]any
			if err := json.Unmarshal(raw, &policyObj); err != nil {
				return err
			}
			out = TenantT3PolicyPreviewView{
				Scope:           "template",
				PolicyJSON:      policyObj,
				EffectiveDigest: domain.ManagedPolicyDigest(raw),
				RestartRequired: false,
				LockedSettings:  domain.ManagedPolicyLockedSettings(doc),
			}
			return nil
		}

		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if inst.OwnerID != p.UserID {
			if probe != nil {
				return errs.NotFound("instance")
			}
			mem, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: sc.TenantID, UserID: p.UserID})
			if err != nil {
				return notFoundOr(err, "instance")
			}
			if mem.Status != "active" || mem.Role != authz.TenantAdmin {
				return errs.NotFound("instance")
			}
		} else if probe != nil || s.canObservePolicyRuntime(ctx, inst) {
			if err := authorizePolicyObservation(ctx, q, inst); err != nil {
				return err
			}
			if probe == nil {
				probe = &inst
				return nil
			}
			if !samePolicyObservation(*probe, inst) {
				status = nil
			}
		}
		projection, err := s.projectInstancePolicy(ctx, q, inst, effective, status)
		if err != nil {
			return err
		}
		raw := projection.ManagedPolicy
		var doc domain.ManagedPolicyDocument
		if err := json.Unmarshal(raw, &doc); err != nil {
			return err
		}
		var policyObj map[string]any
		if err := json.Unmarshal(raw, &policyObj); err != nil {
			return err
		}
		effectiveDigest := projection.ManagedPolicyDigest()
		application := previewPolicyApplication(inst, status, projection)
		limitations := legacyMCPLimitations(projection.LegacyUnsupportedMCPs)
		if projection.ManagedProjection != nil {
			limitations = projection.ManagedProjection.MCPLimitations
		}
		restartRequired := inst.PolicyRestartRequiredAt.Valid || policyInputsRequireRestart(inst) ||
			(inst.AppliedManagedPolicyDigest != "" && effectiveDigest != inst.AppliedManagedPolicyDigest)
		out = TenantT3PolicyPreviewView{
			Scope:                 "instance",
			InstanceID:            inst.ID,
			PolicyJSON:            policyObj,
			EffectiveDigest:       effectiveDigest,
			DesiredDigest:         inst.DesiredManagedPolicyDigest,
			AppliedDigest:         inst.AppliedManagedPolicyDigest,
			RestartRequired:       restartRequired,
			LockedSettings:        domain.ManagedPolicyLockedSettings(doc),
			PolicyApplication:     application,
			DesiredMCPLimitations: limitations,
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "previewTenantT3Policy",
			ResourceType: "instance",
			ResourceID:   inst.ID,
			Params: map[string]any{
				"has_draft":        in.DraftPolicy != nil,
				"effective_digest": effectiveDigest,
			},
		})
	}
	err = s.store.WithScope(ctx, scope, preview)
	if err == nil && probe != nil {
		status = currentRuntimeObservation(ctx, *probe, s.runtimeStatus)
		err = s.store.WithScope(ctx, scope, preview)
	}
	if err != nil {
		return TenantT3PolicyPreviewView{}, fmt.Errorf("preview tenant T3 policy: %w", err)
	}
	return out, nil
}

func (s *T3PolicyService) canObservePolicyRuntime(ctx context.Context, inst sqlc.AgentInstance) bool {
	id, ok := auth.FromContext(ctx)
	return s.runtimeStatus != nil && ok && id.UserID == inst.OwnerID && id.SessionID != "" && id.TokenID == "" &&
		inst.State == string(domain.StateRunning) && inst.RuntimeRunOpID.Valid && inst.RuntimeRunOpID.String != "" &&
		inst.RuntimeRunOpID.String == inst.T3MigrationObservedRunOpID && inst.T3MigrationBootEpoch != "" && inst.T3MigrationConfigSeq > 0
}

func authorizePolicyObservation(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	now := time.Now()
	if err := checkLoginSession(ctx, q, now); err != nil {
		return err
	}
	_, decision, err := loadAccessDecision(ctx, q, inst.TenantID, inst.ID, inst.OwnerID, now, false)
	if err != nil {
		return err
	}
	if decision.Kind != instanceAccessOwner {
		return errs.NotFound("instance")
	}
	return decisionError(decision)
}

func samePolicyObservation(before, after sqlc.AgentInstance) bool {
	return sameInstanceRun(before, after) && after.State == string(domain.StateRunning) &&
		before.RuntimeRunOpID == after.RuntimeRunOpID && before.T3MigrationObservedRunOpID == after.T3MigrationObservedRunOpID &&
		before.T3MigrationConfigSeq == after.T3MigrationConfigSeq && before.T3MigrationBootEpoch == after.T3MigrationBootEpoch &&
		before.T3MigrationMaxSeenBootID == after.T3MigrationMaxSeenBootID &&
		before.CapabilitySyncRevision == after.CapabilitySyncRevision && before.CapabilityDesiredRevision == after.CapabilityDesiredRevision &&
		before.PolicyRemotePending == after.PolicyRemotePending
}

func normalizeTenantPolicyForWrite(tenant domain.TenantT3Policy, platform domain.PlatformT3Policy) (domain.TenantT3Policy, error) {
	normalized, err := tenant.NormalizeAndValidate(platform)
	if err == nil {
		tenant = normalized
	}
	effective := domain.ResolveEffectiveT3Policy(platform, tenant)
	if conflicts := tenantPolicyConflicts(tenant, effective); len(conflicts) > 0 {
		return domain.TenantT3Policy{}, tenantPolicyConflictsError(conflicts)
	}
	if err != nil {
		return domain.TenantT3Policy{}, mapT3PolicyError(err, false)
	}
	return normalized, nil
}

func tenantPolicyConflicts(tenant domain.TenantT3Policy, effective domain.EffectiveT3Policy) []domain.T3PolicyConflict {
	const key = "defaultRuntimeMode"
	conflicts := effective.Conflicts
	requested, ok := tenant.ManagedSettings[key].Value.(string)
	if !ok || requested == effective.ManagedSettings[key].Value {
		return conflicts
	}
	for _, conflict := range conflicts {
		if conflict.Field == "managed_settings" && conflict.Key == key {
			return conflicts
		}
	}
	return append(conflicts, domain.T3PolicyConflict{Field: "managed_settings", Key: key, Reason: "platform_ceiling"})
}

func tenantPolicyConflictsError(conflicts []domain.T3PolicyConflict) error {
	return errs.New(errs.CodeInvalidArgument, "tenant T3 policy conflicts with the platform policy").WithDetails(map[string]any{
		"field": "policy", "conflicts": conflicts,
	})
}

func effectivePolicyForTenant(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.EffectiveT3Policy, error) {
	plat, err := loadPlatformT3Policy(ctx, q)
	if err != nil {
		return domain.EffectiveT3Policy{}, err
	}
	ten, err := loadTenantT3Policy(ctx, q, tenantID)
	if err != nil {
		return domain.EffectiveT3Policy{}, notFoundOr(err, "tenant")
	}
	return domain.ResolveEffectiveT3Policy(plat, ten), nil
}

func (s *T3PolicyService) loadTenantPolicyPair(ctx context.Context, tenantID string) (domain.PlatformT3Policy, domain.TenantT3Policy, error) {
	var (
		platformRaw    []byte
		platformLoaded bool
		tenantRaw      []byte
		tenantLoaded   bool
	)
	err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tenantID, ReadOnly: true, RepeatableRead: true},
		func(q *sqlc.Queries) error {
			raw, err := q.GetPlatformT3Policy(ctx)
			if err != nil {
				return err
			}
			platformRaw = raw
			platformLoaded = true
			return nil
		},
		func(q *sqlc.Queries) error {
			raw, err := q.GetTenantT3Policy(ctx, tenantID)
			if err != nil {
				return err
			}
			tenantRaw = raw
			tenantLoaded = true
			return nil
		},
	)
	if err != nil && !platformLoaded {
		return domain.PlatformT3Policy{}, domain.TenantT3Policy{}, err
	}
	plat, parseErr := domain.ParsePlatformT3Policy(platformRaw)
	if parseErr != nil {
		return domain.PlatformT3Policy{}, domain.TenantT3Policy{}, parseErr
	}
	if err != nil && !tenantLoaded {
		return domain.PlatformT3Policy{}, domain.TenantT3Policy{}, notFoundOr(err, "tenant")
	}
	ten, parseErr := domain.ParseTenantT3Policy(tenantRaw)
	if parseErr != nil {
		return domain.PlatformT3Policy{}, domain.TenantT3Policy{}, parseErr
	}
	if err != nil {
		return domain.PlatformT3Policy{}, domain.TenantT3Policy{}, err
	}
	return plat, ten, nil
}

func (s *T3PolicyService) EffectivePolicyForTenant(ctx context.Context, tenantID string) (domain.EffectiveT3Policy, error) {
	plat, ten, err := s.loadTenantPolicyPair(ctx, tenantID)
	if err != nil {
		return domain.EffectiveT3Policy{}, fmt.Errorf("resolve effective T3 policy for %s: %w", tenantID, err)
	}
	out := domain.ResolveEffectiveT3Policy(plat, ten)
	if !out.Runnable {
		return domain.EffectiveT3Policy{}, t3PolicyBlocked("policy_not_runnable", out.Conflicts)
	}
	return out, nil
}

func checkEffectiveRemotePolicy(effective domain.EffectiveT3Policy) error {
	if !effective.Runnable {
		return t3PolicyBlocked("policy_not_runnable", effective.Conflicts)
	}
	if !slices.Contains(effective.Clients, domain.T3PolicyClientRemote) {
		return t3PolicyBlocked("remote_client_disabled", effective.Conflicts)
	}
	return nil
}

func checkInstanceRemotePolicy(ctx context.Context, q *sqlc.Queries, tenantID string, remotePending bool) error {
	if remotePending {
		return t3PolicyBlocked("policy_generation_pending", nil)
	}
	effective, err := effectivePolicyForTenant(ctx, q, tenantID)
	if err != nil {
		return err
	}
	return checkEffectiveRemotePolicy(effective)
}

func t3PolicyBlocked(reason string, conflicts []domain.T3PolicyConflict) error {
	return errs.New(errs.CodeT3PolicyBlocked, "instance access is blocked by the effective T3 policy").WithDetails(map[string]any{
		"reason":      reason,
		"conflicts":   conflicts,
		"remediation": "review platform and tenant T3 policy, then apply a policy generation confirmed by the runtime",
	})
}

func (s *T3PolicyService) EffectivePolicyJSON(ctx context.Context, tenantID string) (json.RawMessage, error) {
	eff, err := s.EffectivePolicyForTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(eff)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func authorizePlatformT3Policy(ctx context.Context) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	return authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformManageSettings)
}

func loadPlatformT3Policy(ctx context.Context, q *sqlc.Queries) (domain.PlatformT3Policy, error) {
	raw, err := q.GetPlatformT3Policy(ctx)
	if err != nil {
		return domain.PlatformT3Policy{}, err
	}
	plat, err := domain.ParsePlatformT3Policy(raw)
	if err != nil {
		return domain.PlatformT3Policy{}, err
	}
	return plat, nil
}

func loadTenantT3Policy(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.TenantT3Policy, error) {
	raw, err := q.GetTenantT3Policy(ctx, tenantID)
	if err != nil {
		return domain.TenantT3Policy{}, err
	}
	ten, err := domain.ParseTenantT3Policy(raw)
	if err != nil {
		return domain.TenantT3Policy{}, err
	}
	return ten, nil
}

func applyPlatformT3PolicyPatch(prev domain.PlatformT3Policy, in UpdatePlatformT3PolicyInput) domain.PlatformT3Policy {
	out := prev
	out.AllowedClients = slices.Clone(prev.AllowedClients)
	out.ManagedSettings = cloneT3ManagedSettingMap(prev.ManagedSettings)
	if in.Organization != nil {
		out.Organization = *in.Organization
	}
	if in.SupportURL != nil {
		out.SupportURL = *in.SupportURL
	}
	if in.MaxRuntimeModeCeiling != nil {
		out.MaxRuntimeModeCeiling = *in.MaxRuntimeModeCeiling
	}
	if in.AllowedClients != nil {
		out.AllowedClients = slices.Clone(*in.AllowedClients)
	}
	if in.AllowWebhookTasks != nil {
		out.AllowWebhookTasks = *in.AllowWebhookTasks
	}
	if in.AllowPreviewTunnel != nil {
		out.AllowPreviewTunnel = *in.AllowPreviewTunnel
	}
	if in.AllowWorktreeLayoutCommands != nil {
		out.AllowWorktreeLayoutCommands = *in.AllowWorktreeLayoutCommands
	}
	if in.AllowLinkedEnvironments != nil {
		out.AllowLinkedEnvironments = *in.AllowLinkedEnvironments
	}
	if in.ManagedSettings != nil {
		out.ManagedSettings = domainManagedSettingsFromView(*in.ManagedSettings)
	}
	return out
}

func applyTenantT3PolicyPatch(prev domain.TenantT3Policy, in UpdateTenantT3PolicyInput) domain.TenantT3Policy {
	out := prev
	out.AllowedClients = slices.Clone(prev.AllowedClients)
	out.ManagedSettings = cloneT3ManagedSettingMap(prev.ManagedSettings)
	if in.Organization != nil {
		out.Organization = *in.Organization
	}
	if in.SupportURL != nil {
		out.SupportURL = *in.SupportURL
	}
	if in.MaxRuntimeMode != nil {
		out.MaxRuntimeMode = *in.MaxRuntimeMode
	}
	if in.AllowedClients != nil {
		out.AllowedClients = slices.Clone(*in.AllowedClients)
	}
	if in.AllowWebhookTasks != nil {
		out.AllowWebhookTasks = *in.AllowWebhookTasks
	}
	if in.AllowPreviewTunnel != nil {
		out.AllowPreviewTunnel = *in.AllowPreviewTunnel
	}
	if in.AllowWorktreeLayoutCommands != nil {
		out.AllowWorktreeLayoutCommands = *in.AllowWorktreeLayoutCommands
	}
	if in.AllowLinkedEnvironments != nil {
		out.AllowLinkedEnvironments = *in.AllowLinkedEnvironments
	}
	if in.ManagedSettings != nil {
		out.ManagedSettings = domainManagedSettingsFromView(*in.ManagedSettings)
	}
	return out
}

func domainManagedSettingsFromView(in map[string]T3ManagedSettingRuleView) map[string]domain.T3ManagedSettingRule {
	out := make(map[string]domain.T3ManagedSettingRule, len(in))
	for k, v := range in {
		out[k] = domain.T3ManagedSettingRule{Value: v.Value, Locked: v.Locked}
	}
	return out
}

func viewManagedSettingsFromDomain(in map[string]domain.T3ManagedSettingRule) map[string]T3ManagedSettingRuleView {
	out := make(map[string]T3ManagedSettingRuleView, len(in))
	for k, v := range in {
		out[k] = T3ManagedSettingRuleView{Value: v.Value, Locked: v.Locked}
	}
	return out
}

func cloneT3ManagedSettingMap(in map[string]domain.T3ManagedSettingRule) map[string]domain.T3ManagedSettingRule {
	out := make(map[string]domain.T3ManagedSettingRule, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func platformT3PolicyView(p domain.PlatformT3Policy) PlatformT3PolicyView {
	eff := domain.ResolveEffectiveT3Policy(p, domain.DefaultTenantT3Policy())
	clients := slices.Clone(p.AllowedClients)
	if clients == nil {
		clients = []string{}
	}
	return PlatformT3PolicyView{
		Organization:                p.Organization,
		SupportURL:                  p.SupportURL,
		MaxRuntimeModeCeiling:       p.MaxRuntimeModeCeiling,
		AllowedClients:              clients,
		AllowWebhookTasks:           p.AllowWebhookTasks,
		AllowPreviewTunnel:          p.AllowPreviewTunnel,
		AllowWorktreeLayoutCommands: p.AllowWorktreeLayoutCommands,
		AllowLinkedEnvironments:     p.AllowLinkedEnvironments,
		ManagedSettings:             viewManagedSettingsFromDomain(p.ManagedSettings),
		AllowedSettingKeys:          domain.AllowedT3SettingKeysSlice(),
		Runnable:                    eff.Runnable,
		Conflicts:                   eff.Conflicts,
	}
}

func tenantT3PolicyView(plat domain.PlatformT3Policy, ten domain.TenantT3Policy) TenantT3PolicyView {
	eff := domain.ResolveEffectiveT3Policy(plat, ten)
	tenClients := slices.Clone(ten.AllowedClients)
	if tenClients == nil {
		tenClients = []string{}
	}
	effClients := slices.Clone(eff.Clients)
	if effClients == nil {
		effClients = []string{}
	}
	platClients := slices.Clone(plat.AllowedClients)
	if platClients == nil {
		platClients = []string{}
	}
	return TenantT3PolicyView{
		Organization:                        ten.Organization,
		SupportURL:                          ten.SupportURL,
		MaxRuntimeMode:                      ten.MaxRuntimeMode,
		AllowedClients:                      tenClients,
		AllowWebhookTasks:                   ten.AllowWebhookTasks,
		AllowPreviewTunnel:                  ten.AllowPreviewTunnel,
		AllowWorktreeLayoutCommands:         ten.AllowWorktreeLayoutCommands,
		AllowLinkedEnvironments:             ten.AllowLinkedEnvironments,
		ManagedSettings:                     viewManagedSettingsFromDomain(ten.ManagedSettings),
		AllowedSettingKeys:                  domain.AllowedT3SettingKeysSlice(),
		EffectiveOrganization:               eff.Organization,
		EffectiveSupportURL:                 eff.SupportURL,
		EffectiveMaxRuntimeMode:             eff.MaxRuntimeMode,
		EffectiveClients:                    effClients,
		EffectiveWebhookTasks:               eff.WebhookTasks,
		EffectivePreviewTunnel:              eff.PreviewTunnel,
		EffectiveWorktreeLayoutCommands:     eff.WorktreeLayoutCommands,
		EffectiveLinkedEnvironments:         eff.LinkedEnvironments,
		PlatformMaxRuntimeModeCeiling:       plat.MaxRuntimeModeCeiling,
		PlatformAllowedClients:              platClients,
		PlatformAllowWebhookTasks:           plat.AllowWebhookTasks,
		PlatformAllowPreviewTunnel:          plat.AllowPreviewTunnel,
		PlatformAllowWorktreeLayoutCommands: plat.AllowWorktreeLayoutCommands,
		PlatformAllowLinkedEnvironments:     plat.AllowLinkedEnvironments,
		PlatformManagedSettings:             viewManagedSettingsFromDomain(plat.ManagedSettings),
		Runnable:                            eff.Runnable,
		Conflicts:                           tenantPolicyConflicts(ten, eff),
	}
}

func mapT3PolicyError(err error, platform bool) error {
	field := "policy"
	switch {
	case errors.Is(err, domain.ErrInvalidT3PolicyOrganization):
		field = "organization"
	case errors.Is(err, domain.ErrInvalidT3PolicySupportURL):
		field = "support_url"
	case errors.Is(err, domain.ErrInvalidT3RuntimeMode):
		if platform {
			field = "max_runtime_mode_ceiling"
		} else {
			field = "max_runtime_mode"
		}
	case errors.Is(err, domain.ErrInvalidT3PolicyClients):
		field = "allowed_clients"
	case errors.Is(err, domain.ErrInvalidT3ManagedSettingKey),
		errors.Is(err, domain.ErrInvalidT3ManagedSettingValue),
		errors.Is(err, domain.ErrT3PolicyCannotUnlockPlatformSetting):
		field = "managed_settings"
	}
	return invalidArgument(field, err)
}

type changedPlatformPolicyTenant struct {
	tenantID    string
	prevEff     domain.EffectiveT3Policy
	nextEff     domain.EffectiveT3Policy
	blockRemote bool
}

func (s *T3PolicyService) reconcilePlatformPolicyTenantsBatchTx(
	ctx context.Context,
	q *sqlc.Queries,
	tx pgx.Tx,
	prev, persisted domain.PlatformT3Policy,
	legacyURL string,
) error {
	rows, err := tx.Query(ctx, `
SELECT id, t3_policy
FROM tenants
WHERE NOT system AND status IN ('active', 'suspended')
ORDER BY id
FOR UPDATE`)
	if err != nil {
		return err
	}
	type lockedTenantRow struct {
		id  string
		raw []byte
	}
	var locked []lockedTenantRow
	for rows.Next() {
		var r lockedTenantRow
		if err := rows.Scan(&r.id, &r.raw); err != nil {
			rows.Close()
			return err
		}
		locked = append(locked, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var (
		changed       []changedPlatformPolicyTenant
		changedIDs    []string
		blockTrueIDs  []string
		blockFalseIDs []string
		runnableIDs   []string
	)
	for _, r := range locked {
		if err := ctx.Err(); err != nil {
			return err
		}
		ten, err := domain.ParseTenantT3Policy(r.raw)
		if err != nil {
			return fmt.Errorf("parse locked tenant %s T3 policy: %w", r.id, err)
		}
		prevEff := domain.ResolveEffectiveT3Policy(prev, ten)
		nextEff := domain.ResolveEffectiveT3Policy(persisted, ten)
		removeInheritedLink := legacyURL != "" && prevEff.SupportURL == ""
		if prevEff.Equal(nextEff) && !removeInheritedLink {
			continue
		}
		block := !prevEff.Runnable || !nextEff.Runnable ||
			!slices.Contains(prevEff.Clients, domain.T3PolicyClientRemote) ||
			!slices.Contains(nextEff.Clients, domain.T3PolicyClientRemote)
		changed = append(changed, changedPlatformPolicyTenant{
			tenantID:    r.id,
			prevEff:     prevEff,
			nextEff:     nextEff,
			blockRemote: block,
		})
		changedIDs = append(changedIDs, r.id)
		if block {
			blockTrueIDs = append(blockTrueIDs, r.id)
		} else {
			blockFalseIDs = append(blockFalseIDs, r.id)
		}
		if nextEff.Runnable {
			runnableIDs = append(runnableIDs, r.id)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if len(blockTrueIDs) > 0 {
		if _, err := tx.Exec(ctx, `
UPDATE agent_instances
SET policy_generation = policy_generation + 1,
    policy_remote_pending = policy_remote_pending OR $1::boolean,
    updated_at = now()
WHERE tenant_id = ANY($2::text[]) AND state <> 'purged'`,
			true, blockTrueIDs,
		); err != nil {
			return err
		}
	}
	if len(blockFalseIDs) > 0 {
		if _, err := tx.Exec(ctx, `
UPDATE agent_instances
SET policy_generation = policy_generation + 1,
    policy_remote_pending = policy_remote_pending OR $1::boolean,
    updated_at = now()
WHERE tenant_id = ANY($2::text[]) AND state <> 'purged'`,
			false, blockFalseIDs,
		); err != nil {
			return err
		}
	}
	if s.instanceSync != nil {
		if err := enqueueTenantCapabilitySyncBatch(ctx, s.instanceSync, tx, changedIDs); err != nil {
			return fmt.Errorf("enqueue T3 policy reconciliation: %w", err)
		}
	}
	if len(runnableIDs) == 0 {
		return nil
	}
	activeRows, err := tx.Query(ctx, `
SELECT DISTINCT tenant_id
FROM agent_instances
WHERE state = 'running'
  AND (node_id IS NOT NULL OR target_id IS NOT NULL)
  AND tenant_id = ANY($1::text[])`,
		runnableIDs,
	)
	if err != nil {
		return err
	}
	activeTenants := make(map[string]struct{})
	for activeRows.Next() {
		var tid string
		if err := activeRows.Scan(&tid); err != nil {
			activeRows.Close()
			return err
		}
		activeTenants[tid] = struct{}{}
	}
	activeRows.Close()
	if err := activeRows.Err(); err != nil {
		return err
	}
	if len(activeTenants) == 0 {
		return nil
	}
	platCache := &t3PolicyPlatformCache{}
	for _, c := range changed {
		if !c.nextEff.Runnable {
			continue
		}
		if _, ok := activeTenants[c.tenantID]; !ok {
			continue
		}
		if err := s.reconcileRunningTenantPolicyDigestsWithCache(ctx, q, c.tenantID, c.nextEff, platCache); err != nil {
			return err
		}
	}
	return nil
}

func (s *T3PolicyService) reconcileTenantPolicyDigests(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID string, previous, effective domain.EffectiveT3Policy) error {
	return s.reconcileTenantPolicyDigestsWithCache(ctx, q, tx, tenantID, previous, effective, nil)
}

func (s *T3PolicyService) reconcileTenantPolicyDigestsWithCache(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID string, previous, effective domain.EffectiveT3Policy, platCache *t3PolicyPlatformCache) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	block := !previous.Runnable || !effective.Runnable || !slices.Contains(previous.Clients, domain.T3PolicyClientRemote) || !slices.Contains(effective.Clients, domain.T3PolicyClientRemote)
	if _, err := q.AdvanceTenantPolicyGeneration(ctx, sqlc.AdvanceTenantPolicyGenerationParams{TenantID: tenantID, BlockRemote: block}); err != nil {
		return err
	}
	if s.instanceSync != nil {
		if err := s.instanceSync.EnqueueCapabilitySync(ctx, tx, tenantID, ""); err != nil {
			return fmt.Errorf("enqueue T3 policy reconciliation: %w", err)
		}
	}
	return s.reconcileRunningTenantPolicyDigestsWithCache(ctx, q, tenantID, effective, platCache)
}

func (s *T3PolicyService) reconcileRunningTenantPolicyDigestsWithCache(ctx context.Context, q *sqlc.Queries, tenantID string, effective domain.EffectiveT3Policy, platCache *t3PolicyPlatformCache) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !effective.Runnable {
		return nil
	}
	rows, err := q.ListRunningInstancesForSync(ctx, sqlc.ListRunningInstancesForSyncParams{
		TenantID: tenantID,
	})
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	policyJSON, err := json.Marshal(effective)
	if err != nil {
		return err
	}
	if platCache == nil {
		platCache = &t3PolicyPlatformCache{}
	}
	tenantCache, err := newT3PolicyTenantCache(ctx, q, tenantID, rows, platCache)
	if err != nil {
		return err
	}
	var (
		clearIDs     []string
		clearDesired []string
		clearApplied []string
		markIDs      []string
		markDesired  []string
	)
	for _, inst := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		projected, err := s.projectInstancePolicyCached(ctx, q, inst, effective, policyJSON, tenantCache)
		if err != nil {
			return err
		}
		desiredDigest := projected.ManagedPolicyDigest()
		if !inst.PolicyRemotePending && inst.AppliedManagedPolicyDigest != "" && desiredDigest == inst.AppliedManagedPolicyDigest {
			clearIDs = append(clearIDs, inst.ID)
			clearDesired = append(clearDesired, desiredDigest)
			clearApplied = append(clearApplied, inst.AppliedManagedPolicyDigest)
			continue
		}
		if desiredDigest != inst.DesiredManagedPolicyDigest || !inst.PolicyRestartRequiredAt.Valid {
			markIDs = append(markIDs, inst.ID)
			markDesired = append(markDesired, desiredDigest)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(clearIDs) > 0 {
		if err := q.BatchSetInstanceManagedPolicyStateClearRestart(ctx, sqlc.BatchSetInstanceManagedPolicyStateClearRestartParams{
			TenantID:       tenantID,
			Ids:            clearIDs,
			DesiredDigests: clearDesired,
			AppliedDigests: clearApplied,
		}); err != nil {
			return err
		}
	}
	if len(markIDs) > 0 {
		if err := q.BatchMarkInstancePolicyRestartRequired(ctx, sqlc.BatchMarkInstancePolicyRestartRequiredParams{
			TenantID:       tenantID,
			Ids:            markIDs,
			DesiredDigests: markDesired,
		}); err != nil {
			return err
		}
	}
	return nil
}

func mcpNeedsProjection(agents, disabledTools []string) bool {
	return len(agents) > 0 || len(disabledTools) > 0
}

func instanceMCPCapabilities(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]InstanceCapability, []sqlc.McpServer, error) {
	mcps, err := q.ListMcpServers(ctx, inst.TenantID)
	if err != nil || len(mcps) == 0 {
		return nil, mcps, err
	}
	assignRows, err := q.ListMCPCapabilityAssignments(ctx, sqlc.ListMCPCapabilityAssignmentsParams{
		TenantID:  inst.TenantID,
		ProjectID: inst.ProjectID,
	})
	if err != nil {
		return nil, nil, err
	}
	modes := capModes{}
	for _, r := range assignRows {
		m := modes[capKey(r.CapabilityType, r.CapabilityID)]
		switch r.ProjectID {
		case "":
			m.Tenant = r.Mode
		case inst.ProjectID:
			m.Project = r.Mode
		}
		modes[capKey(r.CapabilityType, r.CapabilityID)] = m
	}
	overrides, err := q.ListInstanceMCPCapabilityOverrides(ctx, sqlc.ListInstanceMCPCapabilityOverridesParams{
		TenantID:   inst.TenantID,
		InstanceID: inst.ID,
	})
	if err != nil {
		return nil, nil, err
	}
	member := make(map[string]bool, len(overrides))
	for _, o := range overrides {
		member[capKey(o.CapabilityType, o.CapabilityID)] = o.Enabled
	}
	return resolveMCPCapabilities(mcps, inst.ProjectID, modes, member), mcps, nil
}

func resolveMCPCapabilities(mcps []sqlc.McpServer, projectID string, modes capModes, member map[string]bool) []InstanceCapability {
	out := make([]InstanceCapability, 0, len(mcps))
	for _, r := range mcps {
		entry := domain.CapabilityEntry{
			Type:      domain.CapabilityMCP,
			Scope:     r.Scope,
			ProjectID: r.ProjectID,
			Status:    r.Status,
			Published: true,
		}
		key := capKey(domain.CapabilityMCP, r.ID)
		m := modes[key]
		if !domain.InstanceVisible(entry, projectID, m) {
			continue
		}
		var setting *bool
		if v, ok := member[key]; ok {
			setting = &v
		}
		out = append(out, InstanceCapability{
			Type:      domain.CapabilityMCP,
			ID:        r.ID,
			Name:      r.Name,
			Source:    entry.Scope,
			Mode:      domain.EffectiveMode(entry, projectID, m),
			Enabled:   domain.InstanceEnabled(entry, projectID, m, setting),
			MemberSet: setting != nil,
			Version:   r.ConfigVersion,
		})
	}
	return out
}

func projectPolicyMCPs(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, blockHighRiskStdio, gateway bool, caps *runtimeagent.Capabilities) error {
	items, mcps, err := instanceMCPCapabilities(ctx, q, inst)
	if err != nil {
		return err
	}
	return projectSelectedMCPsWithRows(ctx, inst, items, mcps, blockHighRiskStdio, gateway, caps, nil)
}

func projectSelectedMCPs(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, items []InstanceCapability, blockHighRiskStdio, gateway bool, caps *runtimeagent.Capabilities, deliver *delivery) error {
	hasMCP := false
	for _, it := range items {
		if it.Type == domain.CapabilityMCP {
			hasMCP = true
			break
		}
	}
	if !hasMCP {
		return nil
	}
	rows, err := q.ListMcpServers(ctx, inst.TenantID)
	if err != nil {
		return err
	}
	return projectSelectedMCPsWithRows(ctx, inst, items, rows, blockHighRiskStdio, gateway, caps, deliver)
}

func mcpStdioIsHighRisk(r sqlc.McpServer, cfg domain.MCPConfig) bool {
	return r.ScanStatus == skillscan.StatusHigh ||
		((r.ScanStatus == "" || r.ScanStatus == skillscan.StatusPending) && cfg.Stdio != nil && scanMcpStdioConfig(cfg.Stdio).Status == skillscan.StatusHigh)
}

func projectSelectedMCPsWithRows(ctx context.Context, inst sqlc.AgentInstance, items []InstanceCapability, rows []sqlc.McpServer, blockHighRiskStdio, gateway bool, caps *runtimeagent.Capabilities, deliver *delivery) error {
	visibleMCPs := map[string]InstanceCapability{}
	for _, it := range items {
		if it.Type == domain.CapabilityMCP {
			visibleMCPs[it.ID] = it
		}
	}
	if len(visibleMCPs) == 0 {
		return nil
	}
	winners := winningCapabilityIDs(items, domain.CapabilityMCP)
	for _, r := range rows {
		it, ok := visibleMCPs[r.ID]
		if !ok || winners[strings.ToLower(strings.TrimSpace(r.Name))] != r.ID {
			continue
		}
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return errors.New("invalid managed MCP configuration")
		}
		highRisk := false
		if r.Kind == "stdio" && it.Enabled {
			highRisk = mcpStdioIsHighRisk(r, cfg)
			if highRisk && blockHighRiskStdio {
				it.Enabled = false
				if deliver != nil {
					deliver.skippedHighRiskMCPs = append(deliver.skippedHighRiskMCPs, r.ID)
				}
			}
		}
		if inst.PolicyGeneration == 0 && (mcpNeedsProjection(r.ApplicableAgents, cfg.DisabledTools) || !domain.ValidT3MCPServerName(r.Name)) {
			if it.Enabled {
				caps.LegacyUnsupportedMCPs = append(caps.LegacyUnsupportedMCPs, r.Name)
			}
			it.Enabled = false
		}
		proxied := cfg.Remote.IsGatewayProxied()
		if it.Enabled && proxied && !gateway {
			caps.SkippedGatewayMCPs = append(caps.SkippedGatewayMCPs, r.Name)
			if inst.PolicyGeneration == 0 {
				it.Enabled = false
			}
		}
		m := domain.ManagedPolicyMCP{
			Name:    r.Name,
			Kind:    r.Kind,
			Enabled: it.Enabled,
		}
		if !m.Enabled {
			if inst.PolicyGeneration == 0 && !caps.ManagedOnly {
				// external: Legacy T3 requires a transport for a per-name lock. Never expose the disabled server's real configuration.
				m.Kind, m.Command = "stdio", "/bin/false"
			}
			caps.PolicyMCPs = append(caps.PolicyMCPs, m)
			continue
		}
		if cfg.Stdio != nil {
			m.Command = cfg.Stdio.Command
			m.Args = slices.Clone(cfg.Stdio.Args)
			for _, v := range cfg.Stdio.Env {
				if v.SecretID != "" {
					m.Env = append(m.Env, domain.ManagedPolicyMCPVar{Name: v.Name, Value: "${" + v.Name + "}"})
				} else {
					if domain.IsCredentialMCPEnv(v.Name, v.Value) {
						return errors.New("unsafe managed MCP environment")
					}
					m.Env = append(m.Env, domain.ManagedPolicyMCPVar{Name: v.Name, Value: v.Value})
				}
			}
		}
		if cfg.Remote != nil {
			m.Transport = cfg.Remote.Transport
			if cfg.Remote.IsGatewayProxied() {
				m.URL = domain.DefaultModelProxyBaseURL + "/mcp/" + r.ID
				m.Headers = []domain.ManagedPolicyMCPVar{{Name: "Authorization", Value: "${" + domain.MCPGatewayAuthEnv + "}"}}
			} else {
				m.URL = cfg.Remote.URL
				for _, h := range cfg.Remote.Headers {
					if h.SecretID != "" {
						m.Headers = append(m.Headers, domain.ManagedPolicyMCPVar{Name: h.Name, Value: "${" + domain.MCPHeaderEnvKey(r.Name, h.Name) + "}"})
					} else {
						if domain.IsCredentialMCPHeader(h.Name) || domain.IsCredentialMCPEnv("", h.Value) {
							return errors.New("unsafe managed MCP header")
						}
						m.Headers = append(m.Headers, domain.ManagedPolicyMCPVar{Name: h.Name, Value: h.Value})
					}
				}
			}
		}
		caps.PolicyMCPs = append(caps.PolicyMCPs, m)
		if !domain.ValidT3MCPServerName(m.Name) || (proxied && !gateway) {
			continue
		}
		payload := runtimeagent.MCPPayload{
			ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID, Version: r.ConfigVersion,
			Name: r.Name, Kind: r.Kind, Command: m.Command, Args: m.Args, Transport: m.Transport,
			URL: m.URL, GatewayProxy: proxied, Agents: r.ApplicableAgents, DisabledTools: slices.Clone(cfg.DisabledTools),
		}
		if deliver != nil {
			if err := deliver.materializeMCP(ctx, cfg, &payload); err != nil {
				return err
			}
			caps.HighRiskStdio = caps.HighRiskStdio || highRisk
		}
		caps.MCP = append(caps.MCP, payload)
	}
	caps.PolicyMCPs = deduplicatePolicyMCPs(caps.PolicyMCPs)
	slices.Sort(caps.LegacyUnsupportedMCPs)
	return nil
}
