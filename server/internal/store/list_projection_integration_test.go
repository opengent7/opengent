//go:build integration

package store

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNarrowListProjectionsIntegrationPG18(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	fix, _, userID := seedLifecyclePolicyReferences(t, s)
	now := time.Now().UTC().Truncate(time.Microsecond)

	t.Run("R4-03a ListTargetNodeStatusSummariesByTargets parity and row size reduction", func(t *testing.T) {
		bigCluster := []byte(`{"nodes":"` + string(bytes.Repeat([]byte("c"), 32*1024)) + `"}`)
		bigCapacity := []byte(`{"cpu":"` + string(bytes.Repeat([]byte("k"), 4*1024)) + `"}`)
		bigUsed := []byte(`{"cpu":"` + string(bytes.Repeat([]byte("u"), 4*1024)) + `"}`)
		bigExternal := []byte(`{"meta":"` + string(bytes.Repeat([]byte("e"), 8*1024)) + `"}`)

		nodeSpecs := []struct {
			id       string
			hb       pgtype.Timestamptz
			cordoned bool
			fw       string
		}{
			{id: ids.New(ids.Node), hb: pgtype.Timestamptz{Time: now.Add(-10 * time.Second), Valid: true}, cordoned: false, fw: "healthy"},
			{id: ids.New(ids.Node), hb: pgtype.Timestamptz{Time: now.Add(-10 * time.Minute), Valid: true}, cordoned: true, fw: "unhealthy"},
			{id: ids.New(ids.Node), hb: pgtype.Timestamptz{}, cordoned: false, fw: "unknown"},
		}

		var (
			wideNodes   []sqlc.TargetNode
			narrowNodes []sqlc.ListTargetNodeStatusSummariesByTargetsRow
			wideBytes   int64
			narrowBytes int64
		)
		if err := s.WithScopeTx(ctx, Scope{TenantID: fix.tenantID, UserID: userID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			for i, ns := range nodeSpecs {
				if err := q.CreateTargetNode(ctx, sqlc.CreateTargetNodeParams{
					ID: ns.id, TenantID: fix.tenantID, TargetID: fix.targetID,
					Hostname: fmt.Sprintf("host-%d", i), AgentVersion: "1.2.3", Arch: "amd64",
				}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					UPDATE target_nodes
					SET cluster = $2, capacity = $3, used = $4, external = $5,
					    last_heartbeat_at = $6, cordoned = $7, firewall_status = $8,
					    firewall_healthy = $9, created_at = $10
					WHERE id = $1`,
					ns.id, bigCluster, bigCapacity, bigUsed, bigExternal,
					ns.hb, ns.cordoned, ns.fw, ns.fw == "healthy", now.Add(time.Duration(i)*time.Second),
				); err != nil {
					return err
				}
			}

			var err error
			wideNodes, err = q.ListTargetNodesByTargets(ctx, sqlc.ListTargetNodesByTargetsParams{
				TenantID: fix.tenantID, TargetIds: []string{fix.targetID},
			})
			if err != nil {
				return err
			}
			narrowNodes, err = q.ListTargetNodeStatusSummariesByTargets(ctx, sqlc.ListTargetNodeStatusSummariesByTargetsParams{
				TenantID: fix.tenantID, TargetIds: []string{fix.targetID},
			})
			if err != nil {
				return err
			}

			if err := tx.QueryRow(ctx, `
				SELECT
				    coalesce(sum(octet_length(row_to_json(n)::text)), 0)::bigint,
				    coalesce(sum(octet_length(row_to_json((SELECT x FROM (SELECT n.target_id, n.last_heartbeat_at, n.cordoned, n.firewall_status) x))::text)), 0)::bigint
				FROM target_nodes n
				WHERE n.tenant_id = $1 AND n.target_id = ANY($2::text[])`,
				fix.tenantID, []string{fix.targetID},
			).Scan(&wideBytes, &narrowBytes); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("R4-03a integration query failed: %v", err)
		}

		if len(wideNodes) != len(nodeSpecs) || len(narrowNodes) != len(nodeSpecs) {
			t.Fatalf("node counts wide=%d narrow=%d, want %d", len(wideNodes), len(narrowNodes), len(nodeSpecs))
		}
		for i := range wideNodes {
			w, n := wideNodes[i], narrowNodes[i]
			if n.TargetID != w.TargetID || n.Cordoned != w.Cordoned || n.FirewallStatus != w.FirewallStatus || n.LastHeartbeatAt != w.LastHeartbeatAt {
				t.Errorf("node[%d] mismatch: narrow=%+v wide=(%s,%v,%v,%q)", i, n, w.TargetID, w.LastHeartbeatAt, w.Cordoned, w.FirewallStatus)
			}
		}
		if narrowBytes >= wideBytes/10 {
			t.Errorf("expected >=90%% row size reduction for R4-03a, got wide=%d narrow=%d", wideBytes, narrowBytes)
		}
		t.Logf("PG18 R4-03a row bytes (3 nodes): wide=%d narrow=%d reduction=%.2f%%", wideBytes, narrowBytes, 100*float64(wideBytes-narrowBytes)/float64(wideBytes))
	})

	t.Run("R4-03b ListTargetSandboxConfigsByTargets has_credential matrix and row size reduction", func(t *testing.T) {
		cases := []struct {
			name    string
			credEnc []byte
			last4   string
			healthy bool
			wantHas bool
		}{
			{name: "null_cred_empty_last4", credEnc: nil, last4: "", healthy: true, wantHas: false},
			{name: "empty_cred_empty_last4", credEnc: []byte{}, last4: "", healthy: true, wantHas: false},
			{name: "ciphertext_only", credEnc: bytes.Repeat([]byte("s"), 16*1024), last4: "", healthy: true, wantHas: true},
			{name: "last4_only", credEnc: nil, last4: "9876", healthy: false, wantHas: true},
			{name: "both_present", credEnc: bytes.Repeat([]byte("b"), 16*1024), last4: "4321", healthy: true, wantHas: true},
		}

		targetIDs := make([]string, 0, len(cases))
		wantByTarget := make(map[string]sqlc.TargetSandboxConfig, len(cases))
		wantHasByTarget := make(map[string]bool, len(cases))
		var (
			narrowRows  []sqlc.ListTargetSandboxConfigsByTargetsRow
			wideBytes   int64
			narrowBytes int64
		)

		if err := s.WithScopeTx(ctx, Scope{TenantID: fix.tenantID, UserID: userID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			for i, tc := range cases {
				tid := ids.New(ids.Target)
				targetIDs = append(targetIDs, tid)
				wantHasByTarget[tid] = tc.wantHas
				if _, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
					ID: tid, TenantID: fix.tenantID, Name: "sbx-" + tc.name, Type: "sandbox",
					MinSandboxLevel: "standard", Labels: []byte(`{}`),
				}); err != nil {
					return err
				}
				if _, err := q.InsertTargetSandboxConfig(ctx, sqlc.InsertTargetSandboxConfigParams{
					TargetID: tid, TenantID: fix.tenantID, Driver: "e2b", Hosting: "saas",
					Endpoint: "https://api.e2b.dev", Region: "us-east-1", DataProcessor: "E2B",
					MaxConcurrency: int32(10 + i), SandboxUrl: "https://sbx.example.com",
					EgressPolicy: "sandbox", PlatformEntry: "direct",
					Options: []byte(`{"team":"alpha"}`), ExtraOptions: []byte(`{"tier":"pro"}`),
				}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					UPDATE target_sandbox_configs
					SET credential_enc = $3, key_last4 = $4, healthy = $5,
					    check_result = '{"reachable":true,"authorized":true}'::jsonb,
					    checked_at = $6, settings = '{"strict_account_checks":true}'::jsonb,
					    configuration_revision = $7
					WHERE tenant_id = $1 AND target_id = $2`,
					fix.tenantID, tid, tc.credEnc, tc.last4, tc.healthy, now, int64(2+i),
				); err != nil {
					return err
				}
				full, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{
					TenantID: fix.tenantID, TargetID: tid,
				})
				if err != nil {
					return err
				}
				wantByTarget[tid] = full
			}

			var err error
			narrowRows, err = q.ListTargetSandboxConfigsByTargets(ctx, sqlc.ListTargetSandboxConfigsByTargetsParams{
				TenantID: fix.tenantID, TargetIds: targetIDs,
			})
			if err != nil {
				return err
			}

			if err := tx.QueryRow(ctx, `
				SELECT
				    coalesce(sum(octet_length(row_to_json(c)::text)), 0)::bigint,
				    coalesce(sum(octet_length(row_to_json((SELECT x FROM (
				        SELECT c.target_id, c.tenant_id, c.driver, c.hosting, c.endpoint, c.region, c.data_processor, c.max_concurrency,
				               c.key_last4, c.check_result, c.checked_at, c.healthy, c.created_by, c.created_at, c.updated_at,
				               c.sandbox_url, c.egress_policy, c.platform_entry, c.options, c.egress_mode, c.platform_entry_migration,
				               c.settings, c.extra_options, c.configuration_revision, c.credential_revision,
				               c.current_credential_version_id, c.credential_changed_at,
				               coalesce(octet_length(c.credential_enc) > 0 OR c.key_last4 <> '', false)::boolean AS has_credential
				    ) x))::text)), 0)::bigint
				FROM target_sandbox_configs c
				WHERE c.tenant_id = $1 AND c.target_id = ANY($2::text[])`,
				fix.tenantID, targetIDs,
			).Scan(&wideBytes, &narrowBytes); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("R4-03b integration query failed: %v", err)
		}

		if len(narrowRows) != len(cases) {
			t.Fatalf("got %d sandbox rows, want %d", len(narrowRows), len(cases))
		}
		for _, r := range narrowRows {
			w := wantByTarget[r.TargetID]
			wantHas := wantHasByTarget[r.TargetID]
			if r.HasCredential != wantHas {
				t.Errorf("target %s: HasCredential=%v, want %v (len(enc)=%d last4=%q)", r.TargetID, r.HasCredential, wantHas, len(w.CredentialEnc), w.KeyLast4)
			}
			if r.Driver != w.Driver || r.Hosting != w.Hosting || r.Endpoint != w.Endpoint ||
				r.Region != w.Region || r.DataProcessor != w.DataProcessor || r.MaxConcurrency != w.MaxConcurrency ||
				r.KeyLast4 != w.KeyLast4 || !bytes.Equal(r.CheckResult, w.CheckResult) || r.CheckedAt != w.CheckedAt ||
				r.Healthy != w.Healthy || r.CreatedBy != w.CreatedBy || r.CreatedAt != w.CreatedAt ||
				r.UpdatedAt != w.UpdatedAt || r.SandboxUrl != w.SandboxUrl || r.EgressPolicy != w.EgressPolicy ||
				r.PlatformEntry != w.PlatformEntry || !bytes.Equal(r.Options, w.Options) || r.EgressMode != w.EgressMode ||
				r.PlatformEntryMigration != w.PlatformEntryMigration || !bytes.Equal(r.Settings, w.Settings) ||
				!bytes.Equal(r.ExtraOptions, w.ExtraOptions) || r.ConfigurationRevision != w.ConfigurationRevision ||
				r.CredentialRevision != w.CredentialRevision || r.CurrentCredentialVersionID != w.CurrentCredentialVersionID ||
				r.CredentialChangedAt != w.CredentialChangedAt {
				t.Errorf("target %s: narrow row diverged from GetTargetSandboxConfig", r.TargetID)
			}
		}
		if narrowBytes >= wideBytes/4 {
			t.Errorf("expected >75%% row size reduction for R4-03b, got wide=%d narrow=%d", wideBytes, narrowBytes)
		}
		t.Logf("PG18 R4-03b row bytes (5 sandbox targets): wide=%d narrow=%d reduction=%.2f%%", wideBytes, narrowBytes, 100*float64(wideBytes-narrowBytes)/float64(wideBytes))
	})

	t.Run("R4-03d ListInstanceSecretBindingViews parity and row size reduction", func(t *testing.T) {
		bigCipher := bytes.Repeat([]byte("v"), 64*1024)
		secGeneralID := ids.New(ids.Secret)
		secUserID := ids.New(ids.Secret)
		secGatewayID := ids.New(ids.Secret)

		var (
			fullRows    []sqlc.Secret
			viewRows    []sqlc.ListInstanceSecretBindingViewsRow
			wideBytes   int64
			narrowBytes int64
		)
		if err := s.WithScopeTx(ctx, Scope{TenantID: fix.tenantID, UserID: userID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateSecret(ctx, sqlc.CreateSecretParams{
				ID: secGeneralID, TenantID: fix.tenantID, Scope: "tenant", ProjectID: "", OwnerID: "",
				Name: "alpha-secret", Type: "env", EnvName: "ALPHA_TOKEN", FileName: "alpha_token",
				Description: "general secret", ValueEnc: bigCipher, Last4: "1111",
				AllowedProjectIds: []string{fix.projectID}, CreatedBy: pgtype.Text{String: userID, Valid: true},
			}); err != nil {
				return err
			}
			if _, err := q.CreateSecret(ctx, sqlc.CreateSecretParams{
				ID: secUserID, TenantID: fix.tenantID, Scope: "user", ProjectID: "", OwnerID: userID,
				Name: "beta-user-secret", Type: "file", EnvName: "", FileName: "beta.pem",
				Description: "personal secret", ValueEnc: bigCipher, Last4: "2222",
				AllowedProjectIds: []string{}, CreatedBy: pgtype.Text{String: userID, Valid: true},
			}); err != nil {
				return err
			}
			if _, err := q.CreateSecret(ctx, sqlc.CreateSecretParams{
				ID: secGatewayID, TenantID: fix.tenantID, Scope: "tenant", ProjectID: "", OwnerID: "",
				Name: "gamma-gateway-secret", Type: "api_key", EnvName: "", FileName: "gamma_key",
				Description: "gateway purpose secret", ValueEnc: bigCipher, Last4: "3333",
				AllowedProjectIds: []string{}, CreatedBy: pgtype.Text{String: userID, Valid: true},
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE secrets SET purpose = 'upstream_credential' WHERE tenant_id = $1 AND id = $2`, fix.tenantID, secGatewayID); err != nil {
				return err
			}
			if err := q.AddInstanceSecretBindings(ctx, sqlc.AddInstanceSecretBindingsParams{
				TenantID: fix.tenantID, InstanceID: fix.instanceID, SecretIds: []string{secGeneralID, secUserID, secGatewayID},
			}); err != nil {
				return err
			}

			var err error
			fullRows, err = q.ListInstanceSecretBindings(ctx, sqlc.ListInstanceSecretBindingsParams{
				TenantID: fix.tenantID, InstanceID: fix.instanceID,
			})
			if err != nil {
				return err
			}
			viewRows, err = q.ListInstanceSecretBindingViews(ctx, sqlc.ListInstanceSecretBindingViewsParams{
				TenantID: fix.tenantID, InstanceID: fix.instanceID,
			})
			if err != nil {
				return err
			}

			if err := tx.QueryRow(ctx, `
				SELECT
				    coalesce(sum(octet_length(row_to_json(s)::text)), 0)::bigint,
				    coalesce(sum(octet_length(row_to_json((SELECT x FROM (
				        SELECT s.id, s.scope, s.project_id, s.owner_id, s.name, s.type, s.env_name, s.file_name,
				               s.description, s.last4, s.allowed_project_ids, s.created_by, s.created_at, s.updated_at, s.purpose
				    ) x))::text)), 0)::bigint
				FROM instance_secret_bindings b
				JOIN secrets s ON s.tenant_id = b.tenant_id AND s.id = b.secret_id
				WHERE b.tenant_id = $1 AND b.instance_id = $2`,
				fix.tenantID, fix.instanceID,
			).Scan(&wideBytes, &narrowBytes); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("R4-03d integration query failed: %v", err)
		}

		if len(fullRows) != 3 || len(viewRows) != 3 {
			t.Fatalf("secret binding counts full=%d view=%d, want 3", len(fullRows), len(viewRows))
		}
		for i := range fullRows {
			f, v := fullRows[i], viewRows[i]
			if !bytes.Equal(f.ValueEnc, bigCipher) {
				t.Errorf("runtime ListInstanceSecretBindings[%d] must preserve full ValueEnc (len=%d)", i, len(f.ValueEnc))
			}
			if v.ID != f.ID || v.Scope != f.Scope || v.ProjectID != f.ProjectID || v.OwnerID != f.OwnerID ||
				v.Name != f.Name || v.Type != f.Type || v.EnvName != f.EnvName || v.FileName != f.FileName ||
				v.Description != f.Description || v.Last4 != f.Last4 ||
				!slices.Equal(v.AllowedProjectIds, f.AllowedProjectIds) ||
				v.CreatedBy != f.CreatedBy || v.CreatedAt != f.CreatedAt || v.UpdatedAt != f.UpdatedAt ||
				v.Purpose != f.Purpose {
				t.Errorf("binding[%d] view diverged from full row:\nview=%+v\nfull=%+v", i, v, f)
			}
		}
		if viewRows[0].Purpose != "general" || viewRows[1].OwnerID != userID || viewRows[2].Purpose != "upstream_credential" {
			t.Errorf("unexpected binding rows in order: %+v", viewRows)
		}
		if narrowBytes >= wideBytes/10 {
			t.Errorf("expected >=90%% row size reduction for R4-03d, got wide=%d narrow=%d", wideBytes, narrowBytes)
		}
		t.Logf("PG18 R4-03d row bytes (3 bound secrets): wide=%d narrow=%d reduction=%.2f%%", wideBytes, narrowBytes, 100*float64(wideBytes-narrowBytes)/float64(wideBytes))
	})
}
