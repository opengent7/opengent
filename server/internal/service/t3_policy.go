package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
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

var defaultAllowedT3SettingKeys = []string{
	"defaultRuntimeMode",
	"defaultThreadEnvMode",
	"pullRequestMergeMethod",
	"removeAgentCreditsOnMerge",
	"newWorktreesStartFromOrigin",
	"worktreeSubmodules",
	"branchNamingMode",
	"branchNamePrefix",
	"responseStreamingMode",
	"promptSuggestionsEnabled",
	"reviewGuidesEnabled",
	"workflowsEnabled",
	"threadGroupsEnabled",
}

type T3PolicyService struct {
	store Store
	audit *audit.Recorder
}

func NewT3PolicyService(s Store, rec *audit.Recorder) *T3PolicyService {
	return &T3PolicyService{store: s, audit: rec}
}

func defaultPlatformT3PolicyView() PlatformT3PolicyView {
	return PlatformT3PolicyView{
		Organization:                domain.DefaultManagedPolicyOrganization,
		SupportURL:                  "",
		MaxRuntimeModeCeiling:       "full-access",
		AllowedClients:              []string{"desktop", "local-browser", "remote"},
		AllowWebhookTasks:           false,
		AllowPreviewTunnel:          true,
		AllowWorktreeLayoutCommands: true,
		AllowLinkedEnvironments:     false,
		ManagedSettings:             map[string]T3ManagedSettingRuleView{},
		AllowedSettingKeys:          append([]string(nil), defaultAllowedT3SettingKeys...),
	}
}

func defaultTenantT3PolicyView(plat PlatformT3PolicyView) TenantT3PolicyView {
	return TenantT3PolicyView{
		Organization:                        "",
		SupportURL:                          "",
		MaxRuntimeMode:                      "inherit",
		AllowedClients:                      []string{},
		AllowWebhookTasks:                   "inherit",
		AllowPreviewTunnel:                  "inherit",
		AllowWorktreeLayoutCommands:         "inherit",
		AllowLinkedEnvironments:             "inherit",
		ManagedSettings:                     map[string]T3ManagedSettingRuleView{},
		AllowedSettingKeys:                  append([]string(nil), defaultAllowedT3SettingKeys...),
		EffectiveOrganization:               plat.Organization,
		EffectiveSupportURL:                 plat.SupportURL,
		EffectiveMaxRuntimeMode:             plat.MaxRuntimeModeCeiling,
		EffectiveClients:                    append([]string(nil), plat.AllowedClients...),
		EffectiveWebhookTasks:               plat.AllowWebhookTasks,
		EffectivePreviewTunnel:              plat.AllowPreviewTunnel,
		EffectiveWorktreeLayoutCommands:     plat.AllowWorktreeLayoutCommands,
		EffectiveLinkedEnvironments:         plat.AllowLinkedEnvironments,
		PlatformMaxRuntimeModeCeiling:       plat.MaxRuntimeModeCeiling,
		PlatformAllowedClients:              append([]string(nil), plat.AllowedClients...),
		PlatformAllowWebhookTasks:           plat.AllowWebhookTasks,
		PlatformAllowPreviewTunnel:          plat.AllowPreviewTunnel,
		PlatformAllowWorktreeLayoutCommands: plat.AllowWorktreeLayoutCommands,
		PlatformAllowLinkedEnvironments:     plat.AllowLinkedEnvironments,
	}
}

func (s *T3PolicyService) GetPlatformPolicy(ctx context.Context) (PlatformT3PolicyView, error) {
	out := defaultPlatformT3PolicyView()
	p := NewPlatformService(s.store, s.audit, DeploymentInfo{})
	err := p.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		raw, err := q.GetPlatformT3Policy(ctx)
		if err != nil {
			return err
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &out)
		}
		if out.ManagedSettings == nil {
			out.ManagedSettings = map[string]T3ManagedSettingRuleView{}
		}
		out.AllowedSettingKeys = append([]string(nil), defaultAllowedT3SettingKeys...)
		return nil
	})
	return out, err
}

func (s *T3PolicyService) UpdatePlatformPolicy(ctx context.Context, in UpdatePlatformT3PolicyInput) (PlatformT3PolicyView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return PlatformT3PolicyView{}, err
	}
	out := defaultPlatformT3PolicyView()
	p := NewPlatformService(s.store, s.audit, DeploymentInfo{})
	err := p.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		raw, err := q.GetPlatformT3Policy(ctx)
		if err != nil {
			return err
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &out)
		}
		if in.Organization != nil {
			org := strings.TrimSpace(*in.Organization)
			if org == "" {
				return invalidArgument("organization", errs.New(errs.CodeInvalidArgument, "organization must be non-empty"))
			}
			out.Organization = org
		}
		if in.SupportURL != nil {
			out.SupportURL = strings.TrimSpace(*in.SupportURL)
		}
		if in.MaxRuntimeModeCeiling != nil {
			out.MaxRuntimeModeCeiling = *in.MaxRuntimeModeCeiling
		}
		if in.AllowedClients != nil {
			out.AllowedClients = append([]string(nil), (*in.AllowedClients)...)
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
			out.ManagedSettings = *in.ManagedSettings
		}
		if out.ManagedSettings == nil {
			out.ManagedSettings = map[string]T3ManagedSettingRuleView{}
		}
		out.AllowedSettingKeys = append([]string(nil), defaultAllowedT3SettingKeys...)
		encoded, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if _, err := q.UpdatePlatformT3Policy(ctx, encoded); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "updatePlatformT3Policy",
			ResourceType: "platform_settings",
			ResourceID:   "platform",
		})
	})
	return out, err
}

func (s *T3PolicyService) GetTenantPolicy(ctx context.Context) (TenantT3PolicyView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return TenantT3PolicyView{}, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return TenantT3PolicyView{}, err
	}
	plat := defaultPlatformT3PolicyView()
	out := defaultTenantT3PolicyView(plat)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID}, func(q *sqlc.Queries) error {
		if praw, err := q.GetPlatformT3Policy(ctx); err == nil && len(praw) > 0 {
			_ = json.Unmarshal(praw, &plat)
		}
		out = defaultTenantT3PolicyView(plat)
		raw, err := q.GetTenantT3Policy(ctx, sc.TenantID)
		if err != nil {
			return notFoundOr(err, "tenant")
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &out)
		}
		if out.ManagedSettings == nil {
			out.ManagedSettings = map[string]T3ManagedSettingRuleView{}
		}
		out.AllowedSettingKeys = append([]string(nil), defaultAllowedT3SettingKeys...)
		return nil
	})
	return out, err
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
	plat := defaultPlatformT3PolicyView()
	out := defaultTenantT3PolicyView(plat)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID}, func(q *sqlc.Queries) error {
		if praw, err := q.GetPlatformT3Policy(ctx); err == nil && len(praw) > 0 {
			_ = json.Unmarshal(praw, &plat)
		}
		out = defaultTenantT3PolicyView(plat)
		raw, err := q.GetTenantT3Policy(ctx, sc.TenantID)
		if err != nil {
			return notFoundOr(err, "tenant")
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &out)
		}
		if in.Organization != nil {
			out.Organization = strings.TrimSpace(*in.Organization)
		}
		if in.SupportURL != nil {
			out.SupportURL = strings.TrimSpace(*in.SupportURL)
		}
		if in.MaxRuntimeMode != nil {
			out.MaxRuntimeMode = *in.MaxRuntimeMode
		}
		if in.AllowedClients != nil {
			out.AllowedClients = append([]string(nil), (*in.AllowedClients)...)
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
			out.ManagedSettings = *in.ManagedSettings
		}
		if out.ManagedSettings == nil {
			out.ManagedSettings = map[string]T3ManagedSettingRuleView{}
		}
		out.AllowedSettingKeys = append([]string(nil), defaultAllowedT3SettingKeys...)
		encoded, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if _, err := q.SetTenantT3Policy(ctx, sqlc.SetTenantT3PolicyParams{ID: sc.TenantID, T3Policy: encoded}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "updateTenantT3Policy",
			ResourceType: "tenant",
			ResourceID:   sc.TenantID,
		})
	})
	return out, err
}

func (s *T3PolicyService) PreviewTenantPolicy(ctx context.Context, in PreviewTenantT3PolicyInput) (TenantT3PolicyPreviewView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return TenantT3PolicyPreviewView{}, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return TenantT3PolicyPreviewView{}, err
	}
	doc := domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{Organization: domain.DefaultManagedPolicyOrganization})
	raw, err := json.Marshal(doc)
	if err != nil {
		return TenantT3PolicyPreviewView{}, err
	}
	var policyObj map[string]any
	if err := json.Unmarshal(raw, &policyObj); err != nil {
		return TenantT3PolicyPreviewView{}, err
	}
	sum := sha256.Sum256(raw)
	out := TenantT3PolicyPreviewView{
		Scope:           "template",
		PolicyJSON:      policyObj,
		EffectiveDigest: hex.EncodeToString(sum[:]),
		RestartRequired: false,
		LockedSettings:  []string{"enableProviderUpdateChecks"},
	}
	if strings.TrimSpace(in.InstanceID) != "" {
		instID := strings.TrimSpace(in.InstanceID)
		err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID}, func(q *sqlc.Queries) error {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instID})
			if err != nil {
				return notFoundOr(err, "instance")
			}
			if inst.OwnerID != p.UserID && sc.Role != authz.TenantAdmin {
				return errs.NotFound("instance")
			}
			out.Scope = "instance"
			out.InstanceID = inst.ID
			out.DesiredDigest = inst.DesiredManagedPolicyDigest
			out.AppliedDigest = inst.AppliedManagedPolicyDigest
			out.RestartRequired = inst.PolicyRestartRequiredAt.Valid
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "previewTenantT3Policy",
				ResourceType: "instance",
				ResourceID:   inst.ID,
			})
		})
		if err != nil {
			return TenantT3PolicyPreviewView{}, err
		}
	}
	return out, nil
}
