//go:build integration

package service

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type vkCountingStore struct {
	*store.Store
	reads atomic.Int64
}

func (c *vkCountingStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(*sqlc.Queries) error) error {
	c.reads.Add(1)
	return c.Store.WithScopeReadBatch(ctx, scope, steps...)
}

func TestModelVirtualKeyAuthLivePGPubSubInvalidationAndFailClosed(t *testing.T) {
	ctx := context.Background()
	db, _ := openIntegrationDB(t)
	cs := &vkCountingStore{Store: db}

	logger := slog.New(slog.DiscardHandler)
	bus := pubsub.NewPostgres(db.Pool(), logger)
	defer bus.Close()

	clk := clock.Real{}
	rec := audit.NewRecorder(clk)

	authSvc := NewModelVirtualKeyAuthService(cs, clk, logger).WithAudit(rec)
	authSvc.ignoreLocalBus.Store(true)
	defer func() { _ = authSvc.Close() }()
	authSvc.AttachPubSub(bus, logger)
	readyCtx, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if err := authSvc.WaitPubSubReady(readyCtx); err != nil {
		t.Fatalf("WaitPubSubReady: %v", err)
	}

	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	adminID := ids.New(ids.User)
	memberID := ids.New(ids.User)
	otherMemberID := ids.New(ids.User)
	instID := ids.New(ids.Instance)
	rtID := ids.New(ids.RuntimeVersion)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, u := range []struct {
			id    string
			email string
			super bool
		}{
			{adminID, "vk-admin@example.test", true},
			{memberID, "vk-member@example.test", false},
			{otherMemberID, "vk-other@example.test", false},
		} {
			if _, err := tx.Exec(ctx,
				`INSERT INTO users (id, email, name, kind, status, is_super_admin) VALUES ($1, $2, $3, 'human', 'active', $4)`,
				u.id, u.email, u.id, u.super,
			); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO tenants (id, name, slug, status, plan_id, default_locale, default_timezone, security_policy)
			 VALUES ($1, 'vk-live', 'vk-live', 'active', 'pln_default', 'zh-CN', 'Asia/Shanghai', '{"allow_model_virtual_keys":true}')`,
			tenantID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES
			 ($1, $2, 'tenant_admin', 'active'),
			 ($1, $3, 'member', 'active'),
			 ($1, $4, 'member', 'active')`,
			tenantID, adminID, memberID, otherMemberID,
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
			`INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES
			 ($1, $2, $3, 'project_admin'),
			 ($1, $2, $4, 'project_member'),
			 ($1, $2, $5, 'project_member')`,
			projectID, tenantID, adminID, memberID, otherMemberID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, 'v-vk-test', 'ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '1.0.0', 'published')`,
			rtID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
			 VALUES ($1, $2, $3, $4, 'bound-inst', 'running', 'running', 'standard', 1000, 1073741824, 10737418240, $5, 'opengent-runtime:test')`,
			instID, tenantID, projectID, memberID, rtID,
		); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed live pg virtual key test: %v", err)
	}

	queue, err := lifecycle.NewInsertOnlyQueue(db.Pool(), logger)
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	vkSvc := NewModelVirtualKeyService(db, rec, clk, true, "https://models.example.test")
	tenantSvc := NewTenantService(db, rec, nil, queue)
	projectSvc := NewProjectService(db, rec, queue, nil)
	memberSvc := NewMemberService(db, rec, nil, clk, nil, queue, nil, logger)
	platformSvc := NewPlatformService(db, rec, DeploymentInfo{})

	memberCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: memberID}),
		tenant.Scope{TenantID: tenantID, Slug: "vk-live", Status: domain.TenantActive, Role: authz.Member},
	)
	adminCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: adminID, IsSuperAdmin: true}),
		tenant.Scope{TenantID: tenantID, Slug: "vk-live", Status: domain.TenantActive, Role: authz.TenantAdmin, SuperAdmin: true},
	)

	waitSeqAdvance := func(label string, before uint64) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if authSvc.invalidationSeq.Load() > before {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s: expected PG NOTIFY invalidationSeq > %d", label, before)
	}

	seqBeforeCreate := authSvc.invalidationSeq.Load()
	issued, err := vkSvc.CreateMine(memberCtx, CreateModelVirtualKeyInput{
		ProjectID:     projectID,
		Name:          "live-key",
		InstanceID:    instID,
		ModelPatterns: []string{"claude-*"},
	})
	if err != nil {
		t.Fatalf("CreateMine: %v", err)
	}
	waitSeqAdvance("CreateMine", seqBeforeCreate)

	waitEvicted := func(label, keyID string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			authSvc.cacheMu.Lock()
			_, ok := authSvc.cache[keyID]
			authSvc.cacheMu.Unlock()
			if !ok {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s: expected key %s to be evicted via PG NOTIFY", label, keyID)
	}

	c1, err := authSvc.AuthenticateVirtualKey(ctx, issued.Token)
	if err != nil {
		t.Fatalf("initial auth: %v", err)
	}
	if c1.VirtualKeyID != issued.ID || c1.InstanceID != instID {
		t.Fatalf("unexpected caller: %+v", c1)
	}
	readsAfterMiss := cs.reads.Load()
	if _, err := authSvc.AuthenticateVirtualKey(ctx, issued.Token); err != nil {
		t.Fatalf("warm cached auth: %v", err)
	}
	if cs.reads.Load() != readsAfterMiss {
		t.Fatalf("expected warm cache hit with 0 DB reads, got %d -> %d", readsAfterMiss, cs.reads.Load())
	}

	rotated, err := vkSvc.RotateMine(memberCtx, issued.ID, nil)
	if err != nil {
		t.Fatalf("RotateMine: %v", err)
	}
	waitEvicted("RotateMine", issued.ID)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, issued.Token); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("old token after RotateMine must be denied, got %v", err)
	}
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); err != nil {
		t.Fatalf("new token after RotateMine failed: %v", err)
	}

	newPatterns := []string{"gpt-5*"}
	if _, err := vkSvc.UpdateMine(memberCtx, issued.ID, UpdateModelVirtualKeyInput{ModelPatterns: &newPatterns}); err != nil {
		t.Fatalf("UpdateMine: %v", err)
	}
	waitEvicted("UpdateMine", issued.ID)
	cUpdated, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token)
	if err != nil {
		t.Fatalf("auth after UpdateMine: %v", err)
	}
	if len(cUpdated.ModelPatterns) != 1 || cUpdated.ModelPatterns[0] != "gpt-5*" {
		t.Fatalf("expected updated model_patterns, got %v", cUpdated.ModelPatterns)
	}

	auditOn := true
	if _, err := platformSvc.UpdateModelGatewaySettings(adminCtx, ModelGatewaySettingsUpdate{AuditVirtualKeyRequests: &auditOn}); err != nil {
		t.Fatalf("UpdateModelGatewaySettings: %v", err)
	}
	waitEvicted("UpdateModelGatewaySettings", issued.ID)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); err != nil {
		t.Fatalf("audited auth miss: %v", err)
	}
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); err != nil {
		t.Fatalf("audited auth cache hit: %v", err)
	}
	var auditCount int64
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'modelVirtualKeyRequest' AND resource_id = $2`, tenantID, issued.ID).Scan(&auditCount)
	}); err != nil {
		t.Fatalf("count audit_logs: %v", err)
	}
	if auditCount != 2 {
		t.Fatalf("expected 2 modelVirtualKeyRequest audit rows (miss + cached hit), got %d", auditCount)
	}

	if _, err := tenantSvc.ChangeStatus(adminCtx, "suspend", "security"); err != nil {
		t.Fatalf("suspend tenant: %v", err)
	}
	waitEvicted("suspend tenant", issued.ID)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("auth while tenant suspended must be denied, got %v", err)
	}
	if _, err := tenantSvc.ChangeStatus(adminCtx, "resume", "restored"); err != nil {
		t.Fatalf("resume tenant: %v", err)
	}
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); err != nil {
		t.Fatalf("auth after tenant reactivate: %v", err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'stopped' WHERE tenant_id = $1 AND id = $2`, tenantID, instID); err != nil {
			return err
		}
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instID})
		if err != nil {
			return err
		}
		_, _, err = lifecycle.Complete(ctx, q, inst, lifecycle.OpDelete, domain.StateDeletePending, lifecycle.Actor{UserID: adminID}, "")
		return err
	}); err != nil {
		t.Fatalf("lifecycle.Complete delete_pending: %v", err)
	}
	waitEvicted("instance delete_pending", issued.ID)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("auth with delete_pending bound instance must be denied, got %v", err)
	}

	ephInstID := ids.New(ids.Instance)
	ephLeaseID := ids.New(ids.EphemeralLease)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, data_class)
			 VALUES ($1, $2, $3, $4, 'eph-bound-inst', 'running', 'running', 'standard', 1000, 1073741824, 10737418240, $5, 'opengent-runtime:test', 'ephemeral')`,
			ephInstID, tenantID, projectID, memberID, rtID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, state, expires_at, delete_requested_at, provider_handle, target_id, data_generation, current_delete_attempt_id, verified_delete_attempt_id)
			 VALUES ($1, $2, $3, 'runtime_verification', 'ver_1', 'deleting', now() + interval '1 hour', now(), 'sbx_1', '', 0, 'op_eph.1', 'op_eph.1')`,
			ephLeaseID, tenantID, ephInstID,
		)
		return err
	}); err != nil {
		t.Fatalf("seed ephemeral bound instance: %v", err)
	}
	seqBeforeBind := authSvc.invalidationSeq.Load()
	if _, err := vkSvc.UpdateMine(memberCtx, issued.ID, UpdateModelVirtualKeyInput{InstanceID: &ephInstID}); err != nil {
		t.Fatalf("bind ephemeral instance: %v", err)
	}
	waitSeqAdvance("bind ephemeral instance", seqBeforeBind)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); err != nil {
		t.Fatalf("warm auth on ephemeral-bound key: %v", err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, committed, err := lifecycle.CommitVerifiedEphemeralPurgeInTx(ctx, q, lifecycle.EphemeralPurgeCommitParams{
			TenantID:       tenantID,
			InstanceID:     ephInstID,
			TargetID:       "",
			ProviderHandle: "sbx_1",
			DataGeneration: 0,
			AttemptID:      "op_eph.1",
		})
		if err != nil {
			return err
		}
		if !committed {
			return errors.New("expected CommitVerifiedEphemeralPurgeInTx to commit")
		}
		return nil
	}); err != nil {
		t.Fatalf("CommitVerifiedEphemeralPurgeInTx: %v", err)
	}
	waitEvicted("CommitVerifiedEphemeralPurgeInTx", issued.ID)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("auth after CommitVerifiedEphemeralPurgeInTx must be denied immediately, got %v", err)
	}

	rtPurgeInstID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
			 VALUES ($1, $2, $3, $4, 'rt-purge-inst', 'running', 'running', 'standard', 1000, 1073741824, 10737418240, $5, 'opengent-runtime:test')`,
			rtPurgeInstID, tenantID, projectID, memberID, rtID,
		)
		return err
	}); err != nil {
		t.Fatalf("seed runtime-purge instance: %v", err)
	}
	seqBeforeBind2 := authSvc.invalidationSeq.Load()
	if _, err := vkSvc.UpdateMine(memberCtx, issued.ID, UpdateModelVirtualKeyInput{InstanceID: &rtPurgeInstID}); err != nil {
		t.Fatalf("bind runtime-purge instance: %v", err)
	}
	waitSeqAdvance("bind runtime-purge instance", seqBeforeBind2)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); err != nil {
		t.Fatalf("warm auth on runtime-purge key: %v", err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: tenantID, ID: rtPurgeInstID, State: string(domain.StatePurged),
		}); err != nil {
			return err
		}
		return q.NotifyModelGatewayCache(ctx, tenantID)
	}); err != nil {
		t.Fatalf("direct runtime-state purge: %v", err)
	}
	waitEvicted("direct runtime-state purge", issued.ID)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("auth after direct runtime-state purge must be denied immediately, got %v", err)
	}

	emptyInst := ""
	seqBeforeUnbind := authSvc.invalidationSeq.Load()
	if _, err := vkSvc.UpdateMine(memberCtx, issued.ID, UpdateModelVirtualKeyInput{InstanceID: &emptyInst}); err != nil {
		t.Fatalf("unbind instance: %v", err)
	}
	waitSeqAdvance("unbind instance", seqBeforeUnbind)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); err != nil {
		t.Fatalf("auth after unbinding instance: %v", err)
	}

	if err := projectSvc.RemoveMember(adminCtx, projectID, memberID); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	waitEvicted("RemoveMember", issued.ID)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, rotated.Token); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("auth after RemoveMember must be denied, got %v", err)
	}

	if _, err := projectSvc.AddMember(adminCtx, projectID, memberID, authz.ProjectMember); err != nil {
		t.Fatalf("AddMember: %v", err)
	}
	seqBeforeCreate2 := authSvc.invalidationSeq.Load()
	issued2, err := vkSvc.CreateMine(memberCtx, CreateModelVirtualKeyInput{ProjectID: projectID, Name: "live-key-2"})
	if err != nil {
		t.Fatalf("CreateMine 2: %v", err)
	}
	waitSeqAdvance("CreateMine 2", seqBeforeCreate2)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, issued2.Token); err != nil {
		t.Fatalf("warm key 2: %v", err)
	}
	disabled := "disabled"
	if _, err := memberSvc.Update(adminCtx, memberID, MemberUpdate{Status: &disabled}); err != nil {
		t.Fatalf("disable member: %v", err)
	}
	waitEvicted("disable member", issued2.ID)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, issued2.Token); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("auth after member disabled must be denied, got %v", err)
	}

	active := "active"
	if _, err := memberSvc.Update(adminCtx, memberID, MemberUpdate{Status: &active}); err != nil {
		t.Fatalf("re-enable member: %v", err)
	}
	seqBeforeCreate3 := authSvc.invalidationSeq.Load()
	issued3, err := vkSvc.CreateMine(memberCtx, CreateModelVirtualKeyInput{ProjectID: projectID, Name: "live-key-3"})
	if err != nil {
		t.Fatalf("CreateMine 3: %v", err)
	}
	waitSeqAdvance("CreateMine 3", seqBeforeCreate3)
	if _, err := authSvc.AuthenticateVirtualKey(ctx, issued3.Token); err != nil {
		t.Fatalf("warm key 3: %v", err)
	}

	bus.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && authSvc.PubSubLive() {
		time.Sleep(10 * time.Millisecond)
	}
	if authSvc.PubSubLive() {
		t.Fatal("expected PubSubLive()==false after bus.Close()")
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_virtual_keys SET revoked_at = now(), revoked_reason = 'owner' WHERE tenant_id = $1 AND id = $2`, tenantID, issued3.ID)
		return err
	}); err != nil {
		t.Fatalf("direct sql revoke: %v", err)
	}
	if _, err := authSvc.AuthenticateVirtualKey(ctx, issued3.Token); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("fail-closed disconnect must bypass cache and immediately deny SQL-revoked key, got %v", err)
	}
}

func seedModelVirtualKeyWireFixture(tb testing.TB, simRTT time.Duration) (*store.Store, *svcTCPDelayProxy, *ModelVirtualKeyAuthService, string, string) {
	tb.Helper()
	ctx := context.Background()
	_, rawURL := openIntegrationDB(tb)
	proxiedURL, proxy := startServiceTCPDelayProxy(tb, rawURL, simRTT)

	db, err := store.Open(ctx, proxiedURL, 2, "opengent_app")
	if err != nil {
		tb.Fatalf("open via delay proxy: %v", err)
	}
	tb.Cleanup(db.Close)

	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	keyID := ids.New(ids.ModelVirtualKey)
	tok, hash, last4, err := auth.NewVirtualKeyToken(keyID)
	if err != nil {
		tb.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status) VALUES ($1, 'vkb@t.test', 'VKB', 'human', 'active')`, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id, default_locale, default_timezone, security_policy) VALUES ($1, 'vkb', 'vkb', 'active', 'pln_default', 'zh-CN', 'Asia/Shanghai', '{"allow_model_virtual_keys":true}')`, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, tenantID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug, status) VALUES ($1, $2, 'default', 'default', 'active')`, projectID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`, projectID, tenantID, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO model_virtual_keys (id, tenant_id, user_id, project_id, name, route_group_ids, model_patterns, secret_hash, last4, expires_at) VALUES ($1, $2, $3, $4, 'bench', '{}', '{}', $5, $6, now() + interval '1 day')`,
			keyID, tenantID, userID, projectID, hash, last4)
		return err
	}); err != nil {
		tb.Fatalf("seed vk bench: %v", err)
	}

	clk := clock.Real{}
	logger := slog.New(slog.DiscardHandler)
	authSvc := NewModelVirtualKeyAuthService(db, clk, logger).WithAudit(audit.NewRecorder(clk))
	tb.Cleanup(func() { _ = authSvc.Close() })

	if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
		tb.Fatal(err)
	}
	return db, proxy, authSvc, tok, keyID
}

func TestModelVirtualKeyAuthLivePGWireRTTCap(t *testing.T) {
	ctx := context.Background()
	db, proxy, authSvc, tok, _ := seedModelVirtualKeyWireFixture(t, 0)
	const iters = 3

	proxy.turns.Store(0)
	for range iters {
		if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
			t.Fatal(err)
		}
	}
	if missRTTs := float64(proxy.turns.Load()) / float64(iters); missRTTs > 1.1 {
		t.Fatalf("expected 1-RTT miss path, got %.2f", missRTTs)
	}

	authSvc.EnableSingleProcessCache()
	if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
		t.Fatal(err)
	}
	proxy.turns.Store(0)
	for range 10 {
		if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
			t.Fatal(err)
		}
	}
	if hitRTTs := float64(proxy.turns.Load()) / 10.0; hitRTTs != 0 {
		t.Fatalf("expected 0-RTT cache hit, got %.2f", hitRTTs)
	}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE platform_settings SET model_gateway = '{"audit_virtual_key_requests":true}'::jsonb WHERE id = 'default'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	authSvc.InvalidateAll()
	if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
		t.Fatal(err)
	}
	proxy.turns.Store(0)
	for range iters {
		if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
			t.Fatal(err)
		}
	}
	if auditHitRTTs := float64(proxy.turns.Load()) / float64(iters); auditHitRTTs > 1.1 {
		t.Fatalf("expected 1-RTT audited cache hit, got %.2f", auditHitRTTs)
	}
}

func BenchmarkModelVirtualKeyAuthLivePG1msRTTWire(b *testing.B) {
	ctx := context.Background()
	db, proxy, authSvc, tok, keyID := seedModelVirtualKeyWireFixture(b, time.Millisecond)

	iters := max(1, b.N)

	proxy.turns.Store(0)
	t0 := time.Now()
	for range iters {
		tx1, err := db.Pool().BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := tx1.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true), set_config('app.user_id', $2, true), set_config('app.platform_scope', $3, true)", "", "", "on"); err != nil {
			_ = tx1.Rollback(ctx)
			b.Fatal(err)
		}
		loc, err := sqlc.New(tx1).LocateModelVirtualKey(ctx, keyID)
		if err != nil {
			_ = tx1.Rollback(ctx)
			b.Fatal(err)
		}
		if err := tx1.Commit(ctx); err != nil {
			b.Fatal(err)
		}

		tx2, err := db.Pool().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := tx2.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true), set_config('app.user_id', $2, true), set_config('app.platform_scope', $3, true)", loc.TenantID, "", ""); err != nil {
			_ = tx2.Rollback(ctx)
			b.Fatal(err)
		}
		q2 := sqlc.New(tx2)
		if _, err := q2.GetModelVirtualKeyAuth(ctx, sqlc.GetModelVirtualKeyAuthParams{TenantID: loc.TenantID, ID: keyID}); err != nil {
			_ = tx2.Rollback(ctx)
			b.Fatal(err)
		}
		if _, err := q2.GetModelGatewaySettings(ctx); err != nil {
			_ = tx2.Rollback(ctx)
			b.Fatal(err)
		}
		if err := tx2.Commit(ctx); err != nil {
			b.Fatal(err)
		}
	}
	legacyDur := time.Since(t0) / time.Duration(iters)
	legacyRTTs := float64(proxy.turns.Load()) / float64(iters)

	proxy.turns.Store(0)
	b.ResetTimer()
	t1 := time.Now()
	for range iters {
		if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	missDur := time.Since(t1) / time.Duration(iters)
	missRTTs := float64(proxy.turns.Load()) / float64(iters)

	authSvc.EnableSingleProcessCache()
	if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
		b.Fatal(err)
	}
	proxy.turns.Store(0)
	t2 := time.Now()
	for range 1000 {
		if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
			b.Fatal(err)
		}
	}
	hitDur := time.Since(t2) / 1000
	hitRTTs := float64(proxy.turns.Load()) / 1000.0

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE platform_settings SET model_gateway = '{"audit_virtual_key_requests":true}'::jsonb WHERE id = 'default'`)
		return err
	}); err != nil {
		b.Fatal(err)
	}
	authSvc.InvalidateAll()
	if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
		b.Fatal(err)
	}
	proxy.turns.Store(0)
	t3 := time.Now()
	for range iters {
		if _, err := authSvc.AuthenticateVirtualKey(ctx, tok); err != nil {
			b.Fatal(err)
		}
	}
	auditHitDur := time.Since(t3) / time.Duration(iters)
	auditHitRTTs := float64(proxy.turns.Load()) / float64(iters)

	b.Logf("1ms-RTT ModelVirtualKeyAuth live PG 18: legacy=%.2fms (%.1f RTTs) | miss=%.2fms (%.1f RTTs, %.1fx) | cached-hit=%.4fms (%.1f RTTs, %.0fx) | audited-hit=%.2fms (%.1f RTTs)",
		float64(legacyDur.Microseconds())/1000.0, legacyRTTs,
		float64(missDur.Microseconds())/1000.0, missRTTs, float64(legacyDur)/float64(missDur),
		float64(hitDur.Nanoseconds())/1e6, hitRTTs, float64(legacyDur)/float64(hitDur),
		float64(auditHitDur.Microseconds())/1000.0, auditHitRTTs,
	)

	if missRTTs > 1.1 {
		b.Fatalf("expected 1-RTT miss path, got %.2f", missRTTs)
	}
	if hitRTTs != 0 {
		b.Fatalf("expected 0-RTT cache hit, got %.2f", hitRTTs)
	}
	if auditHitRTTs > 1.1 {
		b.Fatalf("expected 1-RTT audited cache hit, got %.2f", auditHitRTTs)
	}
}
