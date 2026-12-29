//go:build integration

package service

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestEgressServiceListPresetsWireRTTCap(t *testing.T) {
	ctx := context.Background()
	_, rawURL := openIntegrationDB(t)
	proxiedURL, proxy := startServiceTCPDelayProxy(t, rawURL, 0)

	db, err := store.Open(ctx, proxiedURL, 1, "opengent_app")
	if err != nil {
		t.Fatalf("open via delay proxy: %v", err)
	}
	t.Cleanup(db.Close)

	tenantID := ids.New(ids.Tenant)
	userID := ids.New(ids.User)
	providerID := ids.New(ids.ModelProvider)
	rtID := ids.New(ids.RuntimeVersion)
	targetID := ids.New(ids.Target)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: "egress-wire@example.com", Name: "Egress Wire"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1, 'egress-wire', 'egress-wire', 'pln_default', 'en-US', 'UTC')`, tenantID); err != nil {
			return err
		}
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: tenantID, UserID: userID, Role: authz.TenantAdmin}); err != nil {
			return err
		}
		if _, err := q.UpdateAgentPackageSettings(ctx, []byte(`{"cli_source":"managed"}`)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE runtime_versions SET is_default = false WHERE is_default`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default)
			VALUES ($1, '0.1.0-egress-wire', 'example.com/rt@sha256:' || repeat('d', 64), '0.1.0', 'published', true)`, rtID); err != nil {
			return err
		}
		acp, err := q.GetAgentDefinition(ctx, "qwen-code")
		if err != nil {
			return err
		}
		pkgs, err := json.Marshal(domain.AgentPackages{
			Binary: map[string]domain.BinaryPackage{
				"linux-x64": {
					URL:     "https://acp-wire.example.test/qwen.tar.gz",
					SHA256:  strings.Repeat("b", 64),
					Command: "bin/qwen",
				},
			},
		})
		if err != nil {
			return err
		}
		ver, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID:       ids.New(ids.AgentVersion),
			AgentID:  acp.ID,
			Version:  "91.0.0",
			Packages: pkgs,
		})
		if err != nil {
			return err
		}
		if _, err := q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{
			ID:      ver.ID,
			Status:  domain.AgentVersionPublished,
			Channel: optText("stable"),
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed platform fixture: %v", err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.SetEgressPresetSetting(ctx, sqlc.SetEgressPresetSettingParams{
			TenantID:  tenantID,
			Preset:    "git_hosting",
			Enabled:   false,
			UpdatedBy: userID,
		}); err != nil {
			return err
		}
		if _, err := q.CreateModelProvider(ctx, sqlc.CreateModelProviderParams{
			ID:                providerID,
			TenantID:          tenantID,
			Type:              "openai",
			Name:              "wire-openai",
			BaseUrl:           "https://wire-llm.example.test/v1",
			AllowedProjectIds: []string{},
			Models:            []byte(`[]`),
			ApiKeyEnc:         []byte{1},
			ApiKeyLast4:       "1234",
			CreatedBy:         optText(userID),
			CredentialMode:    domain.CredentialDirect,
		}); err != nil {
			return err
		}
		acp, err := q.GetAgentDefinition(ctx, "qwen-code")
		if err != nil {
			return err
		}
		if _, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
			TenantID:      tenantID,
			AgentID:       acp.ID,
			Enabled:       true,
			Channel:       "stable",
			UpgradePolicy: domain.TenantAgentUpgradeFollowLatest,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'egress-wire-tgt', 'sandbox')`, targetID, tenantID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed tenant fixture: %v", err)
	}

	svc := &EgressService{store: db, substitution: true}
	tenantCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: userID}),
		tenant.Scope{TenantID: tenantID, Slug: "egress-wire", Status: domain.TenantActive, Role: authz.TenantAdmin},
	)

	var want []EgressPresetView
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var qerr error
		want, qerr = svc.presetDomains(ctx, q, tenantID)
		return qerr
	}); err != nil {
		t.Fatalf("reference presetDomains: %v", err)
	}

	warmup, err := svc.ListPresets(tenantCtx)
	if err != nil {
		t.Fatalf("warmup ListPresets: %v", err)
	}
	if !reflect.DeepEqual(warmup, want) {
		t.Fatalf("ListPresets parity mismatch:\ngot:  %#v\nwant: %#v", warmup, want)
	}

	const iters = 3
	proxy.turns.Store(0)
	for range iters {
		got, err := svc.ListPresets(tenantCtx)
		if err != nil {
			t.Fatalf("ListPresets: %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ListPresets parity mismatch:\ngot:  %#v\nwant: %#v", got, want)
		}
	}
	avgRTT := float64(proxy.turns.Load()) / float64(iters)
	if avgRTT <= 0 || avgRTT > 1.1 {
		t.Fatalf("expected EgressService.ListPresets 0 < avgRTT <= 1.1, got %.2f", avgRTT)
	}
}
