//go:build integration

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestBatchCatalogAuditAndVirtualKeyRevokeLivePG18(t *testing.T) {
	ctx := context.Background()
	db, _ := openIntegrationDB(t)

	now := time.Unix(1_800_000_000, 0).UTC()
	clk := clocktest.New(now)
	rec := audit.NewRecorder(clk)

	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	adminID := ids.New(ids.User)
	memberID := ids.New(ids.User)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, u := range []struct {
			id    string
			email string
		}{
			{adminID, "batch-admin@example.test"},
			{memberID, "batch-member@example.test"},
		} {
			if _, err := tx.Exec(ctx,
				`INSERT INTO users (id, email, name, kind, status, is_super_admin) VALUES ($1, $2, $3, 'human', 'active', false)`,
				u.id, u.email, u.id,
			); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO tenants (id, name, slug, status, plan_id, default_locale, default_timezone, security_policy)
			 VALUES ($1, 'batch-live', 'batch-live', 'active', 'pln_default', 'zh-CN', 'Asia/Shanghai', '{"allow_model_virtual_keys":true}')`,
			tenantID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active'), ($1, $3, 'member', 'active')`,
			tenantID, adminID, memberID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO projects (id, tenant_id, name, slug, status) VALUES ($1, $2, 'default', 'default', 'active')`,
			projectID, tenantID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $2, $3, 'project_admin'), ($1, $2, $4, 'project_member')`,
			projectID, tenantID, adminID, memberID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO model_gateway_plugins (id, plugin_key, platform_status, tenant_default_status)
			 VALUES ('mgp_opengent_batch', 'opengent', 'allowed', 'enabled')
			 ON CONFLICT (plugin_key) DO UPDATE SET platform_status = 'allowed', tenant_default_status = 'enabled'`,
		); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed PG18 test: %v", err)
	}

	adminCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: adminID}),
		tenant.Scope{TenantID: tenantID, Slug: "batch-live", Status: domain.TenantActive, Role: authz.TenantAdmin},
	)

	baseURL := "https://api.openai.com/v1"
	provName := "Live PG18 Native"
	autoDisable := true
	modelSync := domain.ModelSyncOn
	disabledFlag := false
	tok128k := int64(128000)
	multiProto := []string{domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolGemini}
	anthProto := []string{domain.GatewayProtocolAnthropic}
	price := &domain.ModelPrice{Currency: "USD", InputPerMTok: "1.25", OutputPerMTok: "5.0"}
	s1, s2, s3 := "pg-m1", "pg-m2", "pg-m3"

	svc := NewModelGatewayService(db, rec, nil).
		WithConnectionTester(&perf10WHSyncTester{
			res: gateway.ModelDiscoveryResult{
				Models: []modelgateway.UpstreamModel{{ID: "pg-m1"}},
			},
		}).
		WithModelSync(nil, clk, DefaultModelSyncInterval, nil)

	prov, err := svc.CreateProvider(adminCtx, GatewayProviderInput{
		PluginKey:          domain.GatewayPluginOpenGent,
		UpstreamProvider:   domain.UpstreamOpenAI,
		Name:               &provName,
		UpstreamBaseURL:    &baseURL,
		ModelSync:          &modelSync,
		AutoDisableMissing: &autoDisable,
		Models: []CatalogEntryInput{
			{BackendModel: "pg-m1", ModelSlug: &s1, Protocols: &multiProto, ContextTokens: &tok128k, Price: price},
			{BackendModel: "pg-m2", ModelSlug: &s2, Protocols: &anthProto},
			{BackendModel: "pg-m3", ModelSlug: &s3, Enabled: &disabledFlag},
		},
	})
	if err != nil {
		t.Fatalf("CreateProvider live PG18: %v", err)
	}

	var entries []sqlc.ModelCatalogEntry
	var createAudits []sqlc.AuditLog
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var qerr error
		if entries, qerr = q.ListModelCatalogEntries(ctx, sqlc.ListModelCatalogEntriesParams{
			TenantID: tenantID, ProviderID: prov.ID, PageLimit: 20,
		}); qerr != nil {
			return qerr
		}
		createAudits, qerr = q.ListAuditLogsPage(ctx, sqlc.ListAuditLogsPageParams{
			TenantID:  text(tenantID),
			Action:    pgtype.Text{String: "createModelCatalogEntry", Valid: true},
			PageLimit: 20,
		})
		return qerr
	}); err != nil {
		t.Fatalf("read catalog entries & audits: %v", err)
	}

	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
	byModel := make(map[string]sqlc.ModelCatalogEntry, 3)
	for _, e := range entries {
		byModel[e.BackendModel] = e
	}
	if m1 := byModel["pg-m1"]; !slices.Equal(m1.Protocols, []string{"chat", "gemini", "responses"}) || !m1.ContextTokens.Valid || m1.ContextTokens.Int32 != 128000 || len(m1.PriceSnapshot) == 0 || !m1.Enabled {
		t.Fatalf("pg-m1 mismatch: %+v", m1)
	}
	if m2 := byModel["pg-m2"]; !slices.Equal(m2.Protocols, []string{"anthropic"}) || m2.ContextTokens.Valid || len(m2.PriceSnapshot) != 0 || !m2.Enabled {
		t.Fatalf("pg-m2 mismatch: %+v", m2)
	}
	if m3 := byModel["pg-m3"]; m3.Enabled {
		t.Fatalf("pg-m3 must be disabled: %+v", m3)
	}
	if len(createAudits) != 3 {
		t.Fatalf("createModelCatalogEntry audits = %d, want 3", len(createAudits))
	}

	dupErr := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return q.CreateModelCatalogEntriesBatch(ctx, sqlc.CreateModelCatalogEntriesBatchParams{
			Ids:              []string{ids.New(ids.ModelCatalogEntry)},
			TenantID:         tenantID,
			ProviderID:       prov.ID,
			BackendModels:    []string{"pg-m1"},
			BackendRouteRefs: []string{""},
			ModelSlugs:       []string{"pg-m1"},
			DisplayNames:     []string{""},
			ProtocolsCsv:     []string{"chat"},
			ContextTokens:    []int32{0},
			Source:           "manual",
			Enableds:         []bool{true},
			CreatedBy:        text(adminID),
			PriceSnapshots:   []string{""},
			PriceSources:     []string{domain.PriceSourceManual},
		})
	})
	if errCode(conflictOr(dupErr, "dup", "backend_model")) != errs.CodeConflict {
		t.Fatalf("expected 23505 conflict on duplicate catalog entry, got %v", dupErr)
	}

	syncOut, err := svc.syncProvider(adminCtx, tenantID, prov.ID, store.Scope{TenantID: tenantID}, false)
	if err != nil {
		t.Fatalf("syncProvider live PG18: %v", err)
	}
	if len(syncOut.Disabled) != 1 || syncOut.Disabled[0].BackendModel != "pg-m2" {
		t.Fatalf("syncOut.Disabled = %+v, want [pg-m2]", syncOut.Disabled)
	}

	var autoDisableAudits []sqlc.AuditLog
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var qerr error
		autoDisableAudits, qerr = q.ListAuditLogsPage(ctx, sqlc.ListAuditLogsPageParams{
			TenantID:  text(tenantID),
			Action:    pgtype.Text{String: "autoDisableModelCatalogEntry", Valid: true},
			PageLimit: 20,
		})
		return qerr
	}); err != nil {
		t.Fatalf("list autoDisable audits: %v", err)
	}
	if len(autoDisableAudits) != 1 || autoDisableAudits[0].ResourceID != byModel["pg-m2"].ID || autoDisableAudits[0].ActorType != audit.ActorSystem {
		t.Fatalf("unexpected autoDisable audits: %+v", autoDisableAudits)
	}

	if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		return rec.RecordBatch(ctx, q, []audit.Entry{
			{TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "batch-test", Action: "createModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: "r1", Params: map[string]any{"k": "v1"}},
			{ActorType: audit.ActorSystem, ActorID: "batch-test", Action: "createModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: "r2", Params: map[string]any{"k": "v2"}},
		})
	}); err != nil {
		t.Fatalf("RecordBatch with null tenant_id live PG18: %v", err)
	}
	var nullTenantCount int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE actor_id = 'batch-test' AND resource_id = 'r2' AND tenant_id IS NULL`).Scan(&nullTenantCount)
	}); err != nil {
		t.Fatalf("verify null tenant_id audit row: %v", err)
	}
	if nullTenantCount != 1 {
		t.Fatalf("null tenant_id audit row count = %d, want 1", nullTenantCount)
	}

	keyIDs := []string{ids.New(ids.ModelVirtualKey), ids.New(ids.ModelVirtualKey), ids.New(ids.ModelVirtualKey)}
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		for i, kid := range keyIDs {
			if _, err := q.CreateModelVirtualKey(ctx, sqlc.CreateModelVirtualKeyParams{
				ID: kid, TenantID: tenantID, UserID: memberID, ProjectID: projectID,
				Name: fmt.Sprintf("vk-batch-%d", i), RouteGroupIds: []string{}, ModelPatterns: []string{},
				SecretHash: fmt.Sprintf("%02x%s", i+1, strings.Repeat("ab", 31)), Last4: "1234",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(24 * time.Hour), Valid: true},
				Now:       pgtype.Timestamptz{Time: now, Valid: true},
			}); err != nil {
				return err
			}
		}
		revokedCount, err := RevokeModelVirtualKeysFor(ctx, q, tenantID, projectID, memberID, domain.VirtualKeyRevokedProjectRemoval, adminID)
		if err != nil {
			return err
		}
		if revokedCount != 3 {
			t.Fatalf("revokedCount = %d, want 3", revokedCount)
		}
		revokedAgain, err := RevokeModelVirtualKeysFor(ctx, q, tenantID, projectID, memberID, domain.VirtualKeyRevokedProjectRemoval, adminID)
		if err != nil {
			return err
		}
		if revokedAgain != 0 {
			t.Fatalf("second revoke count = %d, want 0", revokedAgain)
		}
		return nil
	}); err != nil {
		t.Fatalf("virtual key bulk revoke live PG18: %v", err)
	}

	var gotKeyIDs []string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			`SELECT virtual_key_id, action, actor_id, reason FROM model_virtual_key_events WHERE tenant_id = $1 ORDER BY virtual_key_id`,
			tenantID,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var vkID, act, actor, reason string
			if err := rows.Scan(&vkID, &act, &actor, &reason); err != nil {
				return err
			}
			if act != "revoke" || actor != adminID || reason != domain.VirtualKeyRevokedProjectRemoval {
				t.Fatalf("unexpected vk event row: (%s,%s,%s,%s)", vkID, act, actor, reason)
			}
			gotKeyIDs = append(gotKeyIDs, vkID)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read model_virtual_key_events: %v", err)
	}
	wantKeyIDs := slices.Clone(keyIDs)
	slices.Sort(wantKeyIDs)
	if !reflect.DeepEqual(gotKeyIDs, wantKeyIDs) {
		t.Fatalf("event virtual_key_ids = %v, want %v", gotKeyIDs, wantKeyIDs)
	}

	var digest map[string]any
	if err := json.Unmarshal(autoDisableAudits[0].ParamsDigest, &digest); err != nil {
		t.Fatalf("unmarshal autoDisable digest: %v", err)
	}
	if digest["backend_model"] != "pg-m2" || digest["reason"] != domain.CatalogDisabledUpstreamMissing {
		t.Fatalf("autoDisable digest = %v", digest)
	}
}
