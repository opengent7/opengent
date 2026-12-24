package handler

import (
	"context"
	"slices"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestT3PolicyHandlerUnconfiguredReturnsUnavailable(t *testing.T) {
	a := &API{}
	if _, err := a.GetPlatformT3Policy(context.Background(), gen.GetPlatformT3PolicyRequestObject{}); err == nil || errs.From(err).Code != errs.CodeUnavailable {
		t.Fatalf("GetPlatformT3Policy err = %v, want CodeUnavailable", err)
	}
	if _, err := a.UpdatePlatformT3Policy(context.Background(), gen.UpdatePlatformT3PolicyRequestObject{}); err == nil || errs.From(err).Code != errs.CodeUnavailable {
		t.Fatalf("UpdatePlatformT3Policy err = %v, want CodeUnavailable", err)
	}
	if _, err := a.GetTenantT3Policy(context.Background(), gen.GetTenantT3PolicyRequestObject{}); err == nil || errs.From(err).Code != errs.CodeUnavailable {
		t.Fatalf("GetTenantT3Policy err = %v, want CodeUnavailable", err)
	}
	if _, err := a.UpdateTenantT3Policy(context.Background(), gen.UpdateTenantT3PolicyRequestObject{}); err == nil || errs.From(err).Code != errs.CodeUnavailable {
		t.Fatalf("UpdateTenantT3Policy err = %v, want CodeUnavailable", err)
	}
	if _, err := a.PreviewTenantT3Policy(context.Background(), gen.PreviewTenantT3PolicyRequestObject{}); err == nil || errs.From(err).Code != errs.CodeUnavailable {
		t.Fatalf("PreviewTenantT3Policy err = %v, want CodeUnavailable", err)
	}
}

func TestT3PolicyDTOConversions(t *testing.T) {
	platDTO := platformT3PolicyDTO(service.PlatformT3PolicyView{
		Organization:                "Acme",
		SupportURL:                  "https://help.acme.example",
		MaxRuntimeModeCeiling:       domain.T3RuntimeModeAuto,
		AllowedClients:              []string{domain.T3PolicyClientRemote},
		AllowWebhookTasks:           false,
		AllowPreviewTunnel:          true,
		AllowWorktreeLayoutCommands: true,
		AllowLinkedEnvironments:     false,
		ManagedSettings: map[string]service.T3ManagedSettingRuleView{
			"workflowsEnabled": {Value: false, Locked: true},
		},
		AllowedSettingKeys: domain.AllowedT3SettingKeysSlice(),
		Runnable:           false,
		Conflicts: []domain.T3PolicyConflict{{
			Field: "allowed_clients", Reason: "empty_intersection",
		}},
	})
	if platDTO.Organization != "Acme" || platDTO.MaxRuntimeModeCeiling != gen.T3RuntimeModeAuto {
		t.Fatalf("unexpected platform DTO: %+v", platDTO)
	}
	if platDTO.AllowedSettingKeys == nil || !slices.Contains(*platDTO.AllowedSettingKeys, "defaultRuntimeMode") {
		t.Fatalf("missing allowed_setting_keys in platform DTO: %+v", platDTO.AllowedSettingKeys)
	}
	if platDTO.Runnable == nil || *platDTO.Runnable || platDTO.Conflicts == nil || len(*platDTO.Conflicts) != 1 || (*platDTO.Conflicts)[0].Reason != "empty_intersection" {
		t.Fatalf("policy conflict and runnable state missing from DTO: %+v", platDTO)
	}
	if !platDTO.ManagedSettings["workflowsEnabled"].Locked || platDTO.ManagedSettings["workflowsEnabled"].Value != false {
		t.Fatalf("unexpected managed_settings in platform DTO: %+v", platDTO.ManagedSettings)
	}

	tenDTO := tenantT3PolicyDTO(service.TenantT3PolicyView{
		Organization:                        "Acme Team",
		MaxRuntimeMode:                      domain.T3PolicyInherit,
		AllowedClients:                      []string{},
		AllowWebhookTasks:                   domain.T3PolicyToggleInherit,
		AllowPreviewTunnel:                  domain.T3PolicyToggleDisabled,
		AllowWorktreeLayoutCommands:         domain.T3PolicyToggleInherit,
		AllowLinkedEnvironments:             domain.T3PolicyToggleInherit,
		ManagedSettings:                     map[string]service.T3ManagedSettingRuleView{},
		AllowedSettingKeys:                  nil,
		EffectiveOrganization:               "Acme Team",
		EffectiveMaxRuntimeMode:             domain.T3RuntimeModeAuto,
		EffectiveClients:                    []string{domain.T3PolicyClientRemote},
		EffectivePreviewTunnel:              false,
		EffectiveWorktreeLayoutCommands:     true,
		PlatformMaxRuntimeModeCeiling:       domain.T3RuntimeModeAuto,
		PlatformAllowedClients:              []string{domain.T3PolicyClientRemote},
		PlatformAllowPreviewTunnel:          true,
		PlatformAllowWorktreeLayoutCommands: true,
	})
	if tenDTO.AllowedSettingKeys == nil || len(*tenDTO.AllowedSettingKeys) != 0 {
		t.Fatalf("nil AllowedSettingKeys must serialize as empty non-nil slice: %+v", tenDTO.AllowedSettingKeys)
	}
	if tenDTO.EffectiveMaxRuntimeMode != gen.T3RuntimeModeAuto || tenDTO.EffectivePreviewTunnel == nil || *tenDTO.EffectivePreviewTunnel {
		t.Fatalf("unexpected tenant DTO effective fields: %+v", tenDTO)
	}

	prevDTO := tenantT3PolicyPreviewDTO(service.TenantT3PolicyPreviewView{
		Scope:           "instance",
		InstanceID:      "ins_1",
		PolicyJSON:      map[string]any{"schemaVersion": 1},
		EffectiveDigest: "abc123",
		DesiredDigest:   "abc123",
		AppliedDigest:   "def456",
		RestartRequired: true,
		LockedSettings:  nil,
		PolicyApplication: &service.PolicyApplicationView{
			State:         "loaded",
			PolicyReceipt: domain.PolicyReceipt{ProjectionVersion: 1, ConfigSeq: 4, PolicyGeneration: 3, NormalizedDigest: "digest", Loaded: true},
		},
	})
	if prevDTO.Scope != gen.TenantT3PolicyPreviewScopeInstance || prevDTO.InstanceId == nil || *prevDTO.InstanceId != "ins_1" || !prevDTO.RestartRequired {
		t.Fatalf("unexpected preview DTO: %+v", prevDTO)
	}
	if prevDTO.LockedSettings == nil || len(prevDTO.LockedSettings) != 0 {
		t.Fatalf("nil LockedSettings must serialize as empty non-nil slice: %+v", prevDTO.LockedSettings)
	}
	if prevDTO.PolicyApplication == nil || prevDTO.PolicyApplication.State != "loaded" || prevDTO.PolicyApplication.ConfigSeq == nil || *prevDTO.PolicyApplication.ConfigSeq != 4 {
		t.Fatalf("unexpected policy application DTO: %+v", prevDTO.PolicyApplication)
	}

	mode := gen.T3TenantRuntimeModeAuto
	toggle := gen.T3PolicyToggleDisabled
	clients := []gen.T3PolicyClient{gen.T3PolicyClientRemote}
	ms := map[string]gen.T3ManagedSettingRule{"workflowsEnabled": {Value: false, Locked: true}}
	in := updateTenantT3PolicyInput(&gen.UpdateTenantT3PolicyRequest{
		MaxRuntimeMode:    &mode,
		AllowedClients:    &clients,
		AllowWebhookTasks: &toggle,
		ManagedSettings:   &ms,
	})
	if in.MaxRuntimeMode == nil || *in.MaxRuntimeMode != "auto" ||
		in.AllowedClients == nil || !slices.Equal(*in.AllowedClients, []string{"remote"}) ||
		in.AllowWebhookTasks == nil || *in.AllowWebhookTasks != "disabled" ||
		in.ManagedSettings == nil || !(*in.ManagedSettings)["workflowsEnabled"].Locked {
		t.Fatalf("unexpected mapped updateTenantT3PolicyInput: %+v", in)
	}
}
