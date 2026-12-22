package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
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
	Scope           string         `json:"scope"`
	InstanceID      string         `json:"instance_id,omitempty"`
	PolicyJSON      map[string]any `json:"policy_json"`
	EffectiveDigest string         `json:"effective_digest"`
	DesiredDigest   string         `json:"desired_digest,omitempty"`
	AppliedDigest   string         `json:"applied_digest,omitempty"`
	RestartRequired bool           `json:"restart_required"`
	LockedSettings  []string       `json:"locked_settings"`
}

type T3PolicyService struct {
	store Store
	audit *audit.Recorder
}

func NewT3PolicyService(s Store, rec *audit.Recorder) *T3PolicyService {
	return &T3PolicyService{store: s, audit: rec}
}

func (s *T3PolicyService) GetPlatformPolicy(ctx context.Context) (PlatformT3PolicyView, error) {
	if err := authorizePlatformT3Policy(ctx); err != nil {
		return PlatformT3PolicyView{}, err
	}
	var out PlatformT3PolicyView
	err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		plat, err := loadPlatformT3Policy(ctx, q)
		if err != nil {
			return err
		}
		out = platformT3PolicyView(plat)
		return nil
	})
	if err != nil {
		return PlatformT3PolicyView{}, fmt.Errorf("get platform T3 policy: %w", err)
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
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		raw, err := q.LockPlatformT3Policy(ctx)
		if err != nil {
			return err
		}
		prev, err := domain.ParsePlatformT3Policy(raw)
		if err != nil {
			prev = domain.DefaultPlatformT3Policy()
		}
		next := applyPlatformT3PolicyPatch(prev, in)
		norm, err := next.NormalizeAndValidate()
		if err != nil {
			return mapT3PolicyError(err, true)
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
			persisted = norm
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
		if !prev.Equal(persisted) {
			tenantIDs, err := q.ListActiveTenantIDs(ctx)
			if err != nil {
				return err
			}
			for _, tid := range tenantIDs {
				ten, err := loadTenantT3Policy(ctx, q, tid)
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						continue
					}
					return err
				}
				prevEff := domain.ResolveEffectiveT3Policy(prev, ten)
				nextEff := domain.ResolveEffectiveT3Policy(persisted, ten)
				if prevEff.Equal(nextEff) {
					continue
				}
				if err := reconcileTenantPolicyDigests(ctx, q, tid, nextEff); err != nil {
					return err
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
	var out TenantT3PolicyView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		plat, err := loadPlatformT3Policy(ctx, q)
		if err != nil {
			return err
		}
		ten, err := loadTenantT3Policy(ctx, q, sc.TenantID)
		if err != nil {
			return notFoundOr(err, "tenant")
		}
		out = tenantT3PolicyView(plat, ten)
		return nil
	})
	if err != nil {
		return TenantT3PolicyView{}, fmt.Errorf("get tenant T3 policy: %w", err)
	}
	return out, nil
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
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		plat, err := loadPlatformT3Policy(ctx, q)
		if err != nil {
			return err
		}
		raw, err := q.LockTenantT3Policy(ctx, sc.TenantID)
		if err != nil {
			return notFoundOr(err, "tenant")
		}
		prev, err := domain.ParseTenantT3Policy(raw)
		if err != nil {
			prev = domain.DefaultTenantT3Policy()
		}
		next := applyTenantT3PolicyPatch(prev, in)
		norm, err := next.NormalizeAndValidate(plat)
		if err != nil {
			return mapT3PolicyError(err, false)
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
			persisted = norm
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
			if err := reconcileTenantPolicyDigests(ctx, q, sc.TenantID, nextEff); err != nil {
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
	scope := store.Scope{TenantID: sc.TenantID, ReadOnly: instID == ""}
	err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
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
			ten, err = ten.NormalizeAndValidate(plat)
			if err != nil {
				return mapT3PolicyError(err, false)
			}
		}
		effective := domain.ResolveEffectiveT3Policy(plat, ten)

		if instID == "" {
			managedOnly := false
			if rawSec, serr := q.GetTenantSecurityPolicy(ctx, sc.TenantID); serr == nil {
				if sec, perr := domain.ParseSecurityPolicy(rawSec); perr == nil {
					managedOnly = sec.CapabilitiesManagedOnly()
				}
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
			mem, merr := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: sc.TenantID, UserID: p.UserID})
			if merr != nil || mem.Status != "active" || mem.Role != authz.TenantAdmin {
				return errs.NotFound("instance")
			}
		}
		doc, err := synthesizeInstanceManagedPolicy(ctx, q, inst, effective)
		if err != nil {
			return err
		}
		raw, err := domain.MarshalManagedPolicy(doc)
		if err != nil {
			return err
		}
		var policyObj map[string]any
		if err := json.Unmarshal(raw, &policyObj); err != nil {
			return err
		}
		effectiveDigest := domain.ManagedPolicyDigest(raw)
		restartRequired := inst.PolicyRestartRequiredAt.Valid ||
			(inst.AppliedManagedPolicyDigest != "" && effectiveDigest != inst.AppliedManagedPolicyDigest)
		out = TenantT3PolicyPreviewView{
			Scope:           "instance",
			InstanceID:      inst.ID,
			PolicyJSON:      policyObj,
			EffectiveDigest: effectiveDigest,
			DesiredDigest:   inst.DesiredManagedPolicyDigest,
			AppliedDigest:   inst.AppliedManagedPolicyDigest,
			RestartRequired: restartRequired,
			LockedSettings:  domain.ManagedPolicyLockedSettings(doc),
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
	})
	if err != nil {
		return TenantT3PolicyPreviewView{}, fmt.Errorf("preview tenant T3 policy: %w", err)
	}
	return out, nil
}

func (s *T3PolicyService) EffectivePolicyForTenant(ctx context.Context, tenantID string) (domain.EffectiveT3Policy, error) {
	var out domain.EffectiveT3Policy
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		plat, err := loadPlatformT3Policy(ctx, q)
		if err != nil {
			return err
		}
		ten, err := loadTenantT3Policy(ctx, q, tenantID)
		if err != nil {
			return notFoundOr(err, "tenant")
		}
		out = domain.ResolveEffectiveT3Policy(plat, ten)
		return nil
	})
	if err != nil {
		return domain.EffectiveT3Policy{}, fmt.Errorf("resolve effective T3 policy for %s: %w", tenantID, err)
	}
	return out, nil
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
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.DefaultPlatformT3Policy(), nil
		}
		return domain.PlatformT3Policy{}, err
	}
	plat, err := domain.ParsePlatformT3Policy(raw)
	if err != nil {
		return domain.DefaultPlatformT3Policy(), nil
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
		return domain.DefaultTenantT3Policy(), nil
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

func reconcileTenantPolicyDigests(ctx context.Context, q *sqlc.Queries, tenantID string, effective domain.EffectiveT3Policy) error {
	rows, err := q.ListRunningInstancesForSync(ctx, sqlc.ListRunningInstancesForSyncParams{
		TenantID: tenantID,
	})
	if err != nil {
		return err
	}
	for _, inst := range rows {
		doc, err := synthesizeInstanceManagedPolicy(ctx, q, inst, effective)
		if err != nil {
			return err
		}
		desiredDigest, err := domain.ManagedPolicyDocumentDigest(doc)
		if err != nil {
			return err
		}
		if inst.AppliedManagedPolicyDigest != "" && desiredDigest == inst.AppliedManagedPolicyDigest {
			if _, err := q.SetInstanceManagedPolicyState(ctx, sqlc.SetInstanceManagedPolicyStateParams{
				TenantID:             inst.TenantID,
				ID:                   inst.ID,
				DesiredDigest:        desiredDigest,
				AppliedDigest:        inst.AppliedManagedPolicyDigest,
				ClearRestartRequired: true,
			}); err != nil {
				return err
			}
			continue
		}
		if desiredDigest != inst.DesiredManagedPolicyDigest || !inst.PolicyRestartRequiredAt.Valid {
			if _, err := q.MarkInstancePolicyRestartRequired(ctx, sqlc.MarkInstancePolicyRestartRequiredParams{
				TenantID:      inst.TenantID,
				ID:            inst.ID,
				DesiredDigest: desiredDigest,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func synthesizeInstanceManagedPolicy(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, effective domain.EffectiveT3Policy) (domain.ManagedPolicyDocument, error) {
	secPol := domain.DefaultSecurityPolicy()
	if rawSec, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID); err == nil {
		if parsed, perr := domain.ParseSecurityPolicy(rawSec); perr == nil {
			secPol = parsed
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return domain.ManagedPolicyDocument{}, err
	}
	managedOnly := secPol.CapabilitiesManagedOnly()

	onPool, err := q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.ManagedPolicyDocument{}, err
	}

	var availableProtocols []string
	if routes, rerr := listProjectGatewayRoutes(ctx, q, inst.TenantID, inst.ProjectID); rerr == nil {
		for _, proto := range instanceGatewayProtocols {
			if len(routes.Models[proto]) > 0 {
				availableProtocols = append(availableProtocols, proto)
			}
		}
	}

	state, err := loadTenantProviderState(ctx, q, inst.TenantID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.ManagedPolicyDocument{}, err
	}
	_, _, effPersonal, err := loadTenantEffectivePersonalLogin(ctx, q, inst.TenantID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.ManagedPolicyDocument{}, err
	}
	pol := buildInstanceProviderPolicy(state, effPersonal, availableProtocols, onPool)

	var enabledDrivers []string
	addDriver := func(drv string) {
		if drv != "" && !slices.Contains(enabledDrivers, drv) {
			enabledDrivers = append(enabledDrivers, drv)
		}
	}
	if !pol.enforced {
		addDriver(domain.ProviderDriverClaudeAgent)
		addDriver(domain.ProviderDriverCodex)
	} else {
		for _, dp := range pol.driverPolicies {
			addDriver(dp.Driver)
		}
	}
	for _, drv := range pol.personalLoginDrivers {
		addDriver(drv)
	}

	driverEnv := map[string][]domain.ManagedProviderEnvVar{}
	if slices.Contains(enabledDrivers, domain.ProviderDriverClaudeAgent) && secPol.InstanceModelGateway {
		driverEnv[domain.ProviderDriverClaudeAgent] = append(driverEnv[domain.ProviderDriverClaudeAgent], domain.ManagedProviderEnvVar{
			Name:  "ANTHROPIC_BASE_URL",
			Value: domain.DefaultModelProxyBaseURL + "/m/anthropic",
		})
	}
	if len(pol.personalLoginDrivers) > 0 {
		csv := domain.FormatPersonalLoginDriversEnv(pol.personalLoginDrivers)
		for _, drv := range enabledDrivers {
			driverEnv[drv] = append(driverEnv[drv], domain.ManagedProviderEnvVar{
				Name:  domain.EnvPersonalLoginDrivers,
				Value: csv,
			})
		}
	}

	hasACPAgents := secPol.InstanceModelGateway
	for _, a := range state.acpAgents {
		if a.enabled {
			hasACPAgents = true
			break
		}
	}

	managedMCPs, err := synthesizeInstanceManagedMCPs(ctx, q, inst, secPol.BlocksHighRiskStdioMCP())
	if err != nil {
		return domain.ManagedPolicyDocument{}, err
	}

	baseDoc := domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{
		Organization:   effective.Organization,
		EnabledDrivers: enabledDrivers,
		HasACPAgents:   hasACPAgents,
		DriverEnv:      driverEnv,
	})
	return domain.ApplyEffectiveT3PolicyToDocument(baseDoc, effective, managedMCPs, managedOnly), nil
}

func synthesizeInstanceManagedMCPs(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, blockHighRiskStdio bool) ([]domain.ManagedPolicyMCP, error) {
	items, err := instanceCapabilities(ctx, q, inst)
	if err != nil {
		return nil, err
	}
	visibleMCPs := map[string]InstanceCapability{}
	for _, it := range items {
		if it.Type == domain.CapabilityMCP {
			visibleMCPs[it.ID] = it
		}
	}
	if len(visibleMCPs) == 0 {
		return nil, nil
	}
	rows, err := q.ListMcpServers(ctx, inst.TenantID)
	if err != nil {
		return nil, err
	}
	out := make([]domain.ManagedPolicyMCP, 0, len(visibleMCPs))
	for _, r := range rows {
		it, ok := visibleMCPs[r.ID]
		if !ok {
			continue
		}
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			continue
		}
		if r.Kind == "stdio" && blockHighRiskStdio && r.ScanStatus == skillscan.StatusHigh {
			continue
		}
		m := domain.ManagedPolicyMCP{
			Name:    r.Name,
			Kind:    r.Kind,
			Enabled: it.Enabled,
		}
		if cfg.Stdio != nil {
			m.Command = cfg.Stdio.Command
			m.Args = slices.Clone(cfg.Stdio.Args)
			for _, v := range cfg.Stdio.Env {
				if v.SecretID != "" {
					m.Env = append(m.Env, domain.ManagedPolicyMCPVar{Name: v.Name, Value: "${" + v.Name + "}"})
				} else {
					m.Env = append(m.Env, domain.ManagedPolicyMCPVar{Name: v.Name, Value: v.Value})
				}
			}
		}
		if cfg.Remote != nil {
			m.Transport = cfg.Remote.Transport
			if cfg.Remote.IsGatewayProxied() {
				m.URL = domain.DefaultModelProxyBaseURL + "/mcp/" + r.ID
				m.Headers = []domain.ManagedPolicyMCPVar{{Name: "Authorization", Value: "Bearer ${" + domain.MCPGatewayAuthEnv + "}"}}
			} else {
				m.URL = cfg.Remote.URL
				for _, h := range cfg.Remote.Headers {
					if h.SecretID != "" {
						m.Headers = append(m.Headers, domain.ManagedPolicyMCPVar{Name: h.Name, Value: "${" + domain.MCPHeaderEnvKey(r.Name, h.Name) + "}"})
					} else {
						m.Headers = append(m.Headers, domain.ManagedPolicyMCPVar{Name: h.Name, Value: h.Value})
					}
				}
			}
		}
		out = append(out, m)
	}
	return out, nil
}
