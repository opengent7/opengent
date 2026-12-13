//go:build integration

package test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSubscriptionPluginTwoLayerAdmissionAndRevocationPurge(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" })
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	adminID := mustUserID(t, c, w.adminA)

	const (
		pinnedSpec = "@magpie-community/opencode-copilot-auth@1.2.3"
		digest     = "sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	)

	// 1. Default platform delegation is off -> tenant approval must be rejected (409 INVALID_STATE).
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_provider_plugins": true,
	}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":              "standard",
		"model_gateway_provider_plugins": true,
		"subscription_plugin_approvals": []map[string]any{
			{"spec": pinnedSpec, "integrity": digest, "tos_ack": true},
		},
	}, bearer(w.adminA), hA), http.StatusConflict, "INVALID_STATE")

	// 2. Enable platform delegation switch -> invalid approvals (unpinned, tos_ack=false, bad digest) rejected 400.
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_provider_plugins":                    true,
		"allow_tenant_subscription_plugin_approval": true,
	}, bearer(w.super)), http.StatusOK, "")

	for _, bad := range []map[string]any{
		{"spec": "@magpie-community/opencode-copilot-auth", "integrity": digest, "tos_ack": true},
		{"spec": "@magpie-community/*", "integrity": digest, "tos_ack": true},
		{"spec": pinnedSpec, "integrity": digest, "tos_ack": false},
		{"spec": pinnedSpec, "integrity": "not-a-digest", "tos_ack": true},
	} {
		expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
			"min_sandbox_level":              "standard",
			"model_gateway_provider_plugins": true,
			"subscription_plugin_approvals":  []map[string]any{bad},
		}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	}

	// 3. Valid pinned approval succeeds and stamps tos_ack_actor + approved_at.
	okResp := c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":              "standard",
		"model_gateway_provider_plugins": true,
		"subscription_plugin_approvals": []map[string]any{
			{"spec": pinnedSpec, "integrity": digest, "tos_ack": true},
		},
	}, bearer(w.adminA), hA)
	expect(t, okResp, http.StatusOK, "")
	sp := okResp.body["security_policy"].(map[string]any)
	approvals := sp["subscription_plugin_approvals"].([]any)
	if len(approvals) != 1 {
		t.Fatalf("expected 1 approval, got %v", approvals)
	}
	first := approvals[0].(map[string]any)
	if first["tos_ack_actor"] != adminID || first["approved_at"] == "" {
		t.Fatalf("expected actor=%s and approved_at stamped, got %v", adminID, first)
	}

	// Helper to seed an installed #31 plugin + bound magpie_plugin provider + oauth_subscription account + secret.
	seedInstalled := func(suffix string) (pluginID, providerID, accountID, secretID string) {
		t.Helper()
		ctx := context.Background()
		pluginID = ids.New(ids.ProviderPlugin)
		providerID = ids.New(ids.ModelGatewayProvider)
		accountID = ids.New(ids.ModelGatewayAccount)
		secretID = ids.New(ids.Secret)
		if err := db.WithTenant(ctx, w.tenantA, adminID, func(q *sqlc.Queries) error {
			if _, err := q.CreateTenantProviderPlugin(ctx, sqlc.CreateTenantProviderPluginParams{
				ID:                  pluginID,
				TenantID:            w.tenantA,
				Spec:                pinnedSpec,
				PackageName:         "@magpie-community/opencode-copilot-auth",
				ResolvedVersion:     "1.2.3",
				PackageDigest:       digest,
				ProviderID:          "copilot",
				DisplayName:         "Copilot " + suffix,
				Status:              domain.ProviderPluginStatusReady,
				AuthMethods:         []byte("[]"),
				PluginOptionsSchema: []byte("[]"),
				PluginOptions:       []byte("{}"),
				DiscoveredModels:    []byte("[]"),
				Capabilities:        []byte("{}"),
				SyncedAt:            pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
			}); err != nil {
				return err
			}
			upCfg, _ := json.Marshal(domain.UpstreamCloudConfig{
				PluginID: pluginID, PluginSpec: pinnedSpec, PluginProviderID: "copilot",
			})
			if _, err := q.CreateModelGatewayProvider(ctx, sqlc.CreateModelGatewayProviderParams{
				ID:                providerID,
				TenantID:          w.tenantA,
				PluginKey:         domain.GatewayPluginOpenGent,
				ProviderKind:      "native",
				Name:              "copilot-prov-" + suffix,
				UpstreamProvider:  domain.UpstreamMagpiePlugin,
				UpstreamBaseUrl:   domain.MagpiePluginSentinelBaseURL,
				UpstreamConfig:    upCfg,
				Status:            "active",
				AllowedProjectIds: []string{},
				CreatedBy:         pgtype.Text{String: adminID, Valid: true},
				BaseApi:           "chat",
				Conversion:        "opengent",
				ModelSync:         "off",
			}); err != nil {
				return err
			}
			if _, err := q.CreateModelGatewaySecret(ctx, sqlc.CreateModelGatewaySecretParams{
				ID:        secretID,
				TenantID:  w.tenantA,
				Name:      "oauth-cred-" + suffix,
				Purpose:   "upstream_credential",
				ValueEnc:  []byte("sealed-oauth-blob"),
				Last4:     "9999",
				CreatedBy: pgtype.Text{String: adminID, Valid: true},
			}); err != nil {
				return err
			}
			_, err := q.CreateModelGatewayAccount(ctx, sqlc.CreateModelGatewayAccountParams{
				ID:           accountID,
				TenantID:     w.tenantA,
				ProviderID:   providerID,
				SecretID:     pgtype.Text{String: secretID, Valid: true},
				AccountLabel: "copilot-oauth-" + suffix,
				AuthKind:     domain.AccountAuthOAuthSubscription,
				Status:       domain.AccountStatusActive,
				CreatedBy:    pgtype.Text{String: adminID, Valid: true},
			})
			return err
		}); err != nil {
			t.Fatalf("seed subscription plugin %s: %v", suffix, err)
		}
		return
	}

	assertPurged := func(label, pluginID, providerID, secretID string) {
		t.Helper()
		ctx := context.Background()
		if err := db.WithTenant(ctx, w.tenantA, adminID, func(q *sqlc.Queries) error {
			pl, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: w.tenantA, ID: pluginID})
			if err != nil {
				return err
			}
			if pl.Status != domain.ProviderPluginStatusDisabled {
				t.Fatalf("%s: plugin status = %q, want disabled", label, pl.Status)
			}
			pr, err := q.GetModelGatewayProvider(ctx, sqlc.GetModelGatewayProviderParams{TenantID: w.tenantA, ID: providerID})
			if err != nil {
				return err
			}
			if pr.Status != "disabled" {
				t.Fatalf("%s: provider status = %q, want disabled", label, pr.Status)
			}
			accs, err := q.ListModelGatewayAccountSecretIDs(ctx, sqlc.ListModelGatewayAccountSecretIDsParams{TenantID: w.tenantA, ProviderID: providerID})
			if err != nil {
				return err
			}
			if len(accs) != 0 {
				t.Fatalf("%s: expected 0 remaining OAuth accounts, got %v", label, accs)
			}
			if _, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: w.tenantA, ID: secretID}); err == nil {
				t.Fatalf("%s: expected OAuth secret %s to be physically purged", label, secretID)
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: verify purged: %v", label, err)
		}
	}

	// 4. Tenant revokes approval -> same-tx disables plugin & provider and purges OAuth account + secret.
	pl1, pr1, _, sec1 := seedInstalled("tenant-revoke")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":             "standard",
		"subscription_plugin_approvals": []map[string]any{},
	}, bearer(w.adminA), hA), http.StatusOK, "")
	assertPurged("tenant-revoke", pl1, pr1, sec1)

	// Re-approve, re-seed another instance (delete old plugin first so spec is unique), then platform turns off delegation.
	if err := db.WithTenant(context.Background(), w.tenantA, adminID, func(q *sqlc.Queries) error {
		_, err := q.DeleteTenantProviderPlugin(context.Background(), sqlc.DeleteTenantProviderPluginParams{TenantID: w.tenantA, ID: pl1})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard",
		"subscription_plugin_approvals": []map[string]any{
			{"spec": pinnedSpec, "integrity": digest, "tos_ack": true},
		},
	}, bearer(w.adminA), hA), http.StatusOK, "")
	pl2, pr2, _, sec2 := seedInstalled("platform-revoke")

	// 5. Platform turns off delegation switch -> same-tx platform-wide disable + OAuth purge.
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{
		"allow_tenant_subscription_plugin_approval": false,
	}, bearer(w.super)), http.StatusOK, "")
	assertPurged("platform-revoke", pl2, pr2, sec2)
}
