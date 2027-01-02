//go:build integration

package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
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

func assertInstanceViewRowMatchesAgentInstance(t *testing.T, label string, got sqlc.GetInstanceViewRow, want sqlc.AgentInstance) {
	t.Helper()
	gotVal := reflect.ValueOf(got)
	gotType := gotVal.Type()
	wantVal := reflect.ValueOf(want)
	for i := range gotType.NumField() {
		name := gotType.Field(i).Name
		wf := wantVal.FieldByName(name)
		if !wf.IsValid() {
			t.Fatalf("%s: AgentInstance missing field %s", label, name)
		}
		if !reflect.DeepEqual(gotVal.Field(i).Interface(), wf.Interface()) {
			t.Errorf("%s: field %s mismatch:\n got=%#v\nwant=%#v", label, name, gotVal.Field(i).Interface(), wf.Interface())
		}
	}
}

func TestInstanceViewProjectionSQLParity(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	fixA, fixB, ownerA := seedLifecyclePolicyReferences(t, s)
	now := time.Now().UTC().Truncate(time.Microsecond)

	otherOwner := ids.New(ids.User)
	projectAdmin := ids.New(ids.User)
	project2ID := ids.New(ids.Project)
	customImgDirectID := ids.New(ids.CustomImage)
	customImgPendingID := ids.New(ids.CustomImage)
	customBuildID := ids.New(ids.CustomImageBuild)

	var runtimeID string
	if err := s.WithScopeTx(ctx, Scope{TenantID: fixA.tenantID, UserID: ownerA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT runtime_version_id FROM agent_instances WHERE tenant_id = $1 AND id = $2`, fixA.tenantID, fixA.instanceID).Scan(&runtimeID)
	}); err != nil {
		t.Fatalf("read seeded runtime_version_id: %v", err)
	}

	if err := s.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		for _, spec := range []struct {
			id, email, name string
		}{
			{id: otherOwner, email: otherOwner + "@example.com", name: "Other Owner"},
			{id: projectAdmin, email: projectAdmin + "@example.com", name: "Project Admin"},
		} {
			if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{
				ID: spec.id, Email: spec.email, Name: spec.name,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("create extra users: %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{TenantID: fixA.tenantID, UserID: ownerA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		for _, uid := range []string{otherOwner, projectAdmin} {
			if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{
				TenantID: fixA.tenantID, UserID: uid, Role: "member",
			}); err != nil {
				return err
			}
		}
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{
			ID: project2ID, TenantID: fixA.tenantID, Slug: "proj-two", Name: "Project Two",
		}); err != nil {
			return err
		}
		if _, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			TenantID: fixA.tenantID, ProjectID: project2ID, UserID: projectAdmin, Role: "project_admin",
		}); err != nil {
			return err
		}
		if _, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			TenantID: fixA.tenantID, ProjectID: project2ID, UserID: otherOwner, Role: "project_member",
		}); err != nil {
			return err
		}
		for _, spec := range []struct {
			id, key, name string
		}{
			{id: customImgDirectID, key: "direct-img", name: "Direct Image"},
			{id: customImgPendingID, key: "pending-img", name: "Pending Image"},
		} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO custom_images (id, tenant_id, project_id, key, name, status)
				VALUES ($1, $2, $3, $4, $5, 'active')`,
				spec.id, fixA.tenantID, fixA.projectID, spec.key, spec.name,
			); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO custom_image_revisions
				(tenant_id, project_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status)
			VALUES ($1, $2, $3, 1, '{}'::jsonb, $4, 'FROM scratch', 'not_required')`,
			fixA.tenantID, fixA.projectID, customImgDirectID, strings.Repeat("b", 64),
		); err != nil {
			return err
		}
		imgDigestRef := "registry.test/base@sha256:" + strings.Repeat("a", 64)
		if _, err := tx.Exec(ctx, `
			INSERT INTO custom_image_builds
				(id, tenant_id, project_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, image_ref)
			VALUES ($1, $2, $3, $4, 1, $5, $6, 'linux/amd64', 'manual', 'succeeded', $6)`,
			customBuildID, fixA.tenantID, fixA.projectID, customImgDirectID, runtimeID, imgDigestRef,
		); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed project/image fixtures: %v", err)
	}

	bigSnapshotKey := bytes.Repeat([]byte("K"), 4096)
	migrations := make([]string, 256)
	for i := range migrations {
		migrations[i] = fmt.Sprintf("%d", i+1)
	}
	bigRecordedMigrations := []byte("[" + strings.Join(migrations, ",") + "]")
	bigDesiredDigest := bytes.Repeat([]byte("D"), 32)
	bigGrants := make([]string, 32)
	for i := range bigGrants {
		bigGrants[i] = fmt.Sprintf("grant-capability-%02d-%s", i, strings.Repeat("x", 64))
	}
	bigEnvKeys := make([]string, 24)
	for i := range bigEnvKeys {
		bigEnvKeys[i] = fmt.Sprintf("DIRECT_MCP_ENV_KEY_%02d_%s", i, strings.Repeat("E", 32))
	}
	policyReceiptJSON := []byte(`{"projection_version":2,"run_op_id":"op_run_1","boot_epoch":"boot_1","config_seq":14,"policy_generation":8,"capability_revision":3,"normalized_digest":"` + strings.Repeat("a", 64) + `","loaded":true}`)
	pendingImgJSON := []byte(fmt.Sprintf(`{"custom_image_id":%q,"when_idle":true}`, customImgPendingID))
	imgWarnJSON := []byte(`{"code":"custom_image_fallback","custom_image_id":"img_1","reason":"missing","occurred_at":"2026-12-26T10:00:00Z"}`)
	egressWarnJSON := []byte(`{"code":"egress_tighten_failed","reason":"tighten_timeout","occurred_at":"2026-12-26T10:01:00Z","target_id":"tgt_1"}`)
	rebuildWarnJSON := []byte(`{"code":"rebuild_data_not_protected","reason":"no_snapshot","occurred_at":"2026-12-26T10:02:00Z"}`)
	agentVersionsJSON := []byte(`{"claude-code":"2.1.0","codex":"0.9.1"}`)
	resolvedAgentVersionsJSON := []byte(`{"claude-code":"2.1.0-resolved","codex":"0.9.1-resolved"}`)

	instRunning := ids.New(ids.Instance)
	instHibernated := ids.New(ids.Instance)
	instDeletePending := ids.New(ids.Instance)
	instArchived := ids.New(ids.Instance)
	instEphemeral := ids.New(ids.Instance)
	instPurged := fixA.instanceID
	instTenantB := ids.New(ids.Instance)

	seedInst := func(tenantID, projectID, ownerID, targetID, id, name, state, dataClass string, createdAt time.Time, directImgID, buildID *string, pendingImg []byte) {
		t.Helper()
		desiredState := "stopped"
		switch state {
		case "running", "hibernated":
			desiredState = state
		}
		if err := s.WithScopeTx(ctx, Scope{TenantID: tenantID, UserID: ownerID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO agent_instances (
					id, tenant_id, project_id, owner_id, name, state, desired_state, target_id,
					instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image,
					sandbox_runtime, actual_state, actual_detail, status_reason, status_message,
					delete_after, pinned, last_active_at, state_changed_at, created_at, updated_at,
					sandbox_level, keep_awake_until, tunnel_cert_serial, snapshot_key,
					archive_expires_at, custom_image_id, custom_image_build_id, pending_image,
					image_warning, session_deadline, session_checked_at, sandbox_image,
					sandbox_runtime_version_id, egress_warning, rebuild_warning,
					model_restart_required_at, agent_versions, environment_id_status,
					capability_restart_required_at, delivered_direct_mcp_env_keys,
					mcp_gateway_unsupported_servers, capability_sync_revision, runtime_run_op_id,
					data_class, resolved_agent_versions, desired_managed_policy_digest,
					applied_managed_policy_digest, policy_restart_required_at,
					t3_migration_config_seq, t3_migration_observed_run_op_id, t3_migration_boot_epoch,
					t3_recorded_migrations, policy_generation, policy_remote_pending,
					policy_receipt, policy_receipt_seq, capability_desired_revision,
					capability_desired_digest, capability_desired_grants, capability_applied_grants,
					tunnel_cert_v1_serial
				) VALUES (
					$1, $2, $3, $4, $5, $6, $39, $7,
					'test', 2000, $8, $9, $10, 'registry.test/runtime:v1',
					'docker', 'running', 'healthy', 'ready_reason', 'ready message',
					$11, $12, $13, $14, $15, $15,
					'standard', $16, 'serial-v0-abcdef0123456789', $17,
					$18, $19, $20, $21,
					$22, $23, $24, 'registry.test/sandbox:v0',
					$10, $25, $26,
					$27, $28, 'applied',
					$29, $30,
					$31, 3, 'op_run_1',
					$32, $33, 'digest-desired',
					'digest-applied', $34,
					14, 'op_run_1', 'boot_1',
					$35, 8, false,
					$36, 14, 3,
					$37, $38, $38,
					'serial-v1-9876543210fedcba'
				)`,
				id, tenantID, projectID, ownerID, name, state, targetID,
				int64(4<<30), int64(20<<30), runtimeID,
				now.Add(24*time.Hour), state == "running", now.Add(-5*time.Minute), now.Add(-15*time.Minute), createdAt,
				now.Add(2*time.Hour), bigSnapshotKey,
				now.Add(48*time.Hour), directImgID, buildID, pendingImg,
				imgWarnJSON, now.Add(3*time.Hour), now.Add(-2*time.Minute),
				egressWarnJSON, rebuildWarnJSON,
				now.Add(-4*time.Minute), agentVersionsJSON,
				now.Add(-3*time.Minute), bigEnvKeys,
				[]string{"legacy-mcp"},
				dataClass, resolvedAgentVersionsJSON,
				now.Add(-1*time.Minute),
				bigRecordedMigrations,
				policyReceiptJSON,
				bigDesiredDigest, bigGrants,
				desiredState,
			)
			return err
		}); err != nil {
			t.Fatalf("insert instance %s: %v", id, err)
		}
	}

	seedInst(fixA.tenantID, fixA.projectID, ownerA, fixA.targetID, instRunning, "alpha-running", "running", "durable", now.Add(-40*time.Minute), &customImgDirectID, &customBuildID, nil)
	seedInst(fixA.tenantID, project2ID, otherOwner, fixA.targetID, instHibernated, "beta-hibernated", "hibernated", "durable", now.Add(-30*time.Minute), nil, nil, pendingImgJSON)
	seedInst(fixA.tenantID, fixA.projectID, ownerA, fixA.targetID, instDeletePending, "gamma-delpending", "delete_pending", "durable", now.Add(-20*time.Minute), nil, nil, nil)
	seedInst(fixA.tenantID, fixA.projectID, ownerA, fixA.targetID, instArchived, "delta-archived", "archived", "durable", now.Add(-10*time.Minute), nil, nil, nil)
	seedInst(fixA.tenantID, fixA.projectID, ownerA, fixA.targetID, instEphemeral, "ephemeral-run", "running", "ephemeral", now.Add(-5*time.Minute), nil, nil, nil)
	seedInst(fixB.tenantID, fixB.projectID, ownerA, fixB.targetID, instTenantB, "tenant-b-inst", "running", "durable", now.Add(-1*time.Minute), nil, nil, nil)

	if err := s.WithScopeTx(ctx, Scope{TenantID: fixA.tenantID, UserID: ownerA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		for _, id := range []string{instRunning, instHibernated, instDeletePending, instArchived, instEphemeral} {
			full, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: fixA.tenantID, ID: id})
			if err != nil {
				return fmt.Errorf("GetInstance(%s): %w", id, err)
			}
			narrow, err := q.GetInstanceView(ctx, sqlc.GetInstanceViewParams{TenantID: fixA.tenantID, ID: id})
			if err != nil {
				return fmt.Errorf("GetInstanceView(%s): %w", id, err)
			}
			if !bytes.Equal(full.SnapshotKey, bigSnapshotKey) {
				t.Errorf("GetInstance(%s) must keep full SnapshotKey", id)
			}
			assertInstanceViewRowMatchesAgentInstance(t, "GetInstanceView("+id+")", narrow, full)
		}

		for _, missingID := range []string{instPurged, instTenantB} {
			if _, err := q.GetInstanceView(ctx, sqlc.GetInstanceViewParams{TenantID: fixA.tenantID, ID: missingID}); !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("GetInstanceView(%s) under tenant A = %v, want ErrNoRows", missingID, err)
			}
			if _, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: fixA.tenantID, ID: missingID}); !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("GetInstance(%s) under tenant A = %v, want ErrNoRows", missingID, err)
			}
		}

		filterCases := []struct {
			name string
			arg  sqlc.ListInstancesPageParams
		}{
			{
				name: "all_durable",
				arg:  sqlc.ListInstancesPageParams{TenantID: fixA.tenantID, PageLimit: 50},
			},
			{
				name: "project_filter",
				arg:  sqlc.ListInstancesPageParams{TenantID: fixA.tenantID, ProjectID: pgtype.Text{String: project2ID, Valid: true}, PageLimit: 50},
			},
			{
				name: "owner_filter",
				arg:  sqlc.ListInstancesPageParams{TenantID: fixA.tenantID, OwnerID: pgtype.Text{String: otherOwner, Valid: true}, PageLimit: 50},
			},
			{
				name: "states_filter",
				arg:  sqlc.ListInstancesPageParams{TenantID: fixA.tenantID, States: []string{"running", "archived"}, PageLimit: 50},
			},
			{
				name: "target_filter",
				arg:  sqlc.ListInstancesPageParams{TenantID: fixA.tenantID, TargetID: pgtype.Text{String: fixA.targetID, Valid: true}, PageLimit: 50},
			},
			{
				name: "custom_image_direct",
				arg:  sqlc.ListInstancesPageParams{TenantID: fixA.tenantID, CustomImageID: pgtype.Text{String: customImgDirectID, Valid: true}, PageLimit: 50},
			},
			{
				name: "custom_image_pending_jsonb",
				arg:  sqlc.ListInstancesPageParams{TenantID: fixA.tenantID, CustomImageID: pgtype.Text{String: customImgPendingID, Valid: true}, PageLimit: 50},
			},
			{
				name: "name_search",
				arg:  sqlc.ListInstancesPageParams{TenantID: fixA.tenantID, Q: pgtype.Text{String: "beta", Valid: true}, PageLimit: 50},
			},
			{
				name: "admin_user_project_admin_visibility",
				arg:  sqlc.ListInstancesPageParams{TenantID: fixA.tenantID, AdminUserID: pgtype.Text{String: projectAdmin, Valid: true}, PageLimit: 50},
			},
			{
				name: "cursor_page_1",
				arg:  sqlc.ListInstancesPageParams{TenantID: fixA.tenantID, PageLimit: 2},
			},
			{
				name: "cursor_page_2",
				arg: sqlc.ListInstancesPageParams{
					TenantID:       fixA.tenantID,
					AfterCreatedAt: pgtype.Timestamptz{Time: now.Add(-30 * time.Minute), Valid: true},
					AfterID:        pgtype.Text{String: instHibernated, Valid: true},
					PageLimit:      2,
				},
			},
		}

		for _, fc := range filterCases {
			fullRows, err := q.ListInstancesPage(ctx, fc.arg)
			if err != nil {
				return fmt.Errorf("ListInstancesPage(%s): %w", fc.name, err)
			}
			narrowRows, err := q.ListInstanceViewsPage(ctx, sqlc.ListInstanceViewsPageParams(fc.arg))
			if err != nil {
				return fmt.Errorf("ListInstanceViewsPage(%s): %w", fc.name, err)
			}
			if len(narrowRows) != len(fullRows) {
				t.Fatalf("%s: narrow len=%d, full len=%d", fc.name, len(narrowRows), len(fullRows))
			}
			for i := range fullRows {
				if fullRows[i].ID == instEphemeral || fullRows[i].ID == instPurged || fullRows[i].ID == instTenantB {
					t.Errorf("%s: leaked excluded instance %s", fc.name, fullRows[i].ID)
				}
				assertInstanceViewRowMatchesAgentInstance(t, fmt.Sprintf("ListInstanceViewsPage(%s)[%d]", fc.name, i), sqlc.GetInstanceViewRow(narrowRows[i]), fullRows[i])
			}
		}

		var wideBytes, narrowBytes int64
		if err := tx.QueryRow(ctx, `
			SELECT
				coalesce(sum(octet_length(row_to_json(i)::text)), 0)::bigint,
				coalesce(sum(octet_length(row_to_json((SELECT x FROM (
					SELECT
						i.id, i.tenant_id, i.project_id, i.owner_id, i.name, i.state, i.desired_state,
						i.target_id, i.node_id, i.instance_class, i.cpu_millis, i.memory_bytes, i.disk_bytes,
						i.runtime_version_id, i.image, i.status_reason, i.status_message, i.delete_after,
						i.pinned, i.last_active_at, i.state_changed_at, i.created_at, i.updated_at,
						i.keep_awake_until, i.archive_expires_at, i.pending_runtime_version_id,
						i.custom_image_id, i.custom_image_build_id, i.pending_image, i.image_warning,
						i.session_deadline, i.session_checked_at, i.sandbox_image, i.sandbox_runtime_version_id,
						i.egress_warning, i.rebuild_warning, i.model_restart_required_at, i.agent_versions,
						i.environment_id_status, i.revision, i.capability_restart_required_at,
						i.mcp_gateway_unsupported_servers, i.capability_sync_revision, i.runtime_run_op_id,
						i.resolved_agent_versions, i.desired_managed_policy_digest, i.applied_managed_policy_digest,
						i.policy_restart_required_at, i.t3_migration_config_seq, i.t3_migration_observed_run_op_id,
						i.t3_migration_boot_epoch, i.policy_generation, i.policy_remote_pending,
						i.policy_receipt, i.policy_receipt_seq, i.capability_desired_revision
				) x))::text)), 0)::bigint
			FROM agent_instances i
			WHERE i.tenant_id = $1 AND i.state <> 'purged' AND i.data_class = 'durable'`,
			fixA.tenantID,
		).Scan(&wideBytes, &narrowBytes); err != nil {
			return err
		}
		if narrowBytes >= wideBytes/2 {
			t.Errorf("expected >50%% PG18 row_to_json byte reduction, got wide=%d narrow=%d", wideBytes, narrowBytes)
		}
		t.Logf("PG18 C14b row_to_json bytes (4 durable instances): wide=%d narrow=%d reduction=%.2f%%",
			wideBytes, narrowBytes, 100*float64(wideBytes-narrowBytes)/float64(wideBytes))
		return nil
	}); err != nil {
		t.Fatalf("TestInstanceViewProjectionSQLParity failed: %v", err)
	}
}
