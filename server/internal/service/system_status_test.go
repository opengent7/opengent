package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type stubDBPinger struct{ err error }

func (p stubDBPinger) Ping(context.Context) error { return p.err }

type stubQueueChecker struct{ status string }

func (q stubQueueChecker) QueueStatus(context.Context, time.Time) string { return q.status }

type stubTargetStatusLister struct {
	targets []*TargetView
	err     error
}

func (l stubTargetStatusLister) List(context.Context, string) ([]*TargetView, error) {
	return l.targets, l.err
}

func systemStatusCtx(userID string, superAdmin bool, tenantID, role string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, IsSuperAdmin: superAdmin})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Slug: "acme", Status: "active", Role: role, SuperAdmin: superAdmin})
}

func TestSystemStatusStrictTenantIsolation(t *testing.T) {
	now := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	targets := stubTargetStatusLister{targets: []*TargetView{
		{ID: "tgt_1", Status: "ready", Nodes: []NodeInfo{{ID: "nod_1", FirewallStatus: "healthy"}}},
		{ID: "tgt_2", Status: "ready", Nodes: []NodeInfo{{ID: "nod_2", FirewallStatus: "healthy"}}},
	}}
	svc := NewSystemStatusService(stubDBPinger{}, stubQueueChecker{status: ComponentStatusOK}, targets, SystemStatusConfig{
		ModelGatewayEnabled: true,
	})

	wantItems := []string{"platform:ok", "targets:ok", "model_gateway:ok", "egress:ok"}
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"tenant admin", systemStatusCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)},
		{"super admin in tenant view", systemStatusCtx("usr_root", true, "tnt_acme", "")},
	} {
		got, err := svc.Get(tc.ctx, now)
		if err != nil {
			t.Fatalf("%s Get: %v", tc.name, err)
		}
		if got.Status != ComponentStatusOK {
			t.Fatalf("%s overall status = %q, want ok", tc.name, got.Status)
		}
		keys := make([]string, 0, len(got.Items))
		for _, it := range got.Items {
			keys = append(keys, it.Key+":"+it.Status)
		}
		if len(keys) != len(wantItems) {
			t.Fatalf("%s items = %v, want %v", tc.name, keys, wantItems)
		}
		for i := range wantItems {
			if keys[i] != wantItems[i] {
				t.Fatalf("%s items[%d] = %q, want %q", tc.name, i, keys[i], wantItems[i])
			}
		}
		if got.Items[1].ReadyCount == nil || *got.Items[1].ReadyCount != 2 || got.Items[1].TotalCount == nil || *got.Items[1].TotalCount != 2 {
			t.Fatalf("%s targets counts = %+v", tc.name, got.Items[1])
		}
	}
}

func TestSystemStatusDegradedAndDisabledStates(t *testing.T) {
	now := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	svc := NewSystemStatusService(
		stubDBPinger{err: errors.New("db timeout")},
		stubQueueChecker{status: ComponentStatusOK},
		stubTargetStatusLister{targets: []*TargetView{
			{ID: "tgt_1", Status: "ready", Nodes: []NodeInfo{{ID: "nod_1", FirewallStatus: "unhealthy"}}},
			{ID: "tgt_2", Status: "not_ready"},
		}},
		SystemStatusConfig{ModelGatewayEnabled: false},
	)

	got, err := svc.Get(systemStatusCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin), now)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != ComponentStatusDegraded {
		t.Fatalf("overall = %q, want degraded", got.Status)
	}
	byKey := map[string]SystemStatusItemView{}
	for _, it := range got.Items {
		byKey[it.Key] = it
	}
	if byKey["platform"].Status != ComponentStatusDegraded {
		t.Fatalf("platform = %+v", byKey["platform"])
	}
	if byKey["targets"].Status != ComponentStatusDegraded || *byKey["targets"].ReadyCount != 1 || *byKey["targets"].TotalCount != 2 {
		t.Fatalf("targets = %+v", byKey["targets"])
	}
	if byKey["model_gateway"].Status != ComponentStatusDisabled {
		t.Fatalf("model_gateway = %+v", byKey["model_gateway"])
	}
	if byKey["egress"].Status != ComponentStatusDegraded {
		t.Fatalf("egress = %+v", byKey["egress"])
	}
}

func TestSystemStatusRejectsNonTenantAdmins(t *testing.T) {
	now := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	svc := NewSystemStatusService(stubDBPinger{}, stubQueueChecker{status: ComponentStatusOK}, stubTargetStatusLister{}, SystemStatusConfig{})
	for _, role := range []string{authz.Member, authz.Auditor} {
		_, err := svc.Get(systemStatusCtx("usr_1", false, "tnt_acme", role), now)
		if errs.From(err).Code != errs.CodePermissionDenied {
			t.Fatalf("role %s: err = %v, want PERMISSION_DENIED", role, err)
		}
	}
}

func TestPlatformOverviewValidationAndComponents(t *testing.T) {
	now := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	svc := NewPlatformService(nil, nil, DeploymentInfo{}).SetComponentStatus(PlatformComponentConfig{
		DB:                  stubDBPinger{},
		Queue:               stubQueueChecker{status: ComponentStatusOK},
		TunnelConfigured:    true,
		ModelGatewayEnabled: true,
		ObjectStoreEnabled:  true,
		RegistryEnabled:     true,
		ImageBuildEnabled:   false,
	})

	if _, err := svc.Overview(context.Background(), 7, "UTC", now); errs.From(err).Code != errs.CodeUnauthenticated {
		t.Fatalf("unauthenticated: %v", err)
	}
	nonSuper := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin", IsSuperAdmin: false})
	if _, err := svc.Overview(nonSuper, 7, "UTC", now); errs.From(err).Code != errs.CodePermissionDenied {
		t.Fatalf("non-super-admin: %v", err)
	}
	superCtx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_root", IsSuperAdmin: true})
	if _, err := svc.Overview(superCtx, 91, "UTC", now); errs.From(err).Code != errs.CodeInvalidArgument {
		t.Fatalf("days > 90: %v", err)
	}
	if _, err := svc.Overview(superCtx, 7, "Invalid/Zone", now); errs.From(err).Code != errs.CodeInvalidArgument {
		t.Fatalf("invalid tz: %v", err)
	}

	targetSummary := summarizePlatformTargets(
		[]sqlc.ListPlatformTargetHealthRowsRow{
			{ID: "tgt_docker", TenantID: "tnt_acme", Type: "docker", AccessMode: "agent"},
			{ID: "tgt_k8s_bad", TenantID: "tnt_acme", Type: "kubernetes", AccessMode: "api", K8sHealthy: false},
			{ID: "tgt_sbx", TenantID: "tnt_globex", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1234", SandboxHealthy: true},
			{ID: "tgt_pool", TenantID: ids.PoolTenant, Type: "docker", AccessMode: "agent"},
		},
		[]sqlc.ListPlatformNodeHealthRowsRow{
			{ID: "nod_1", TenantID: "tnt_acme", TargetID: "tgt_docker", LastHeartbeatAt: pgtype.Timestamptz{Time: now.Add(-30 * time.Second), Valid: true}},
			{ID: "nod_2", TenantID: "tnt_acme", TargetID: "tgt_k8s_bad", LastHeartbeatAt: pgtype.Timestamptz{Time: now.Add(-30 * time.Second), Valid: true}},
			{ID: "nod_pool", TenantID: ids.PoolTenant, TargetID: "tgt_pool", LastHeartbeatAt: pgtype.Timestamptz{Time: now.Add(-10 * time.Second), Valid: true}},
		},
		now,
	)
	if targetSummary.TenantTargetsTotal != 3 || targetSummary.TenantTargetsReady != 2 ||
		targetSummary.TenantNodesTotal != 2 || targetSummary.TenantNodesReady != 2 ||
		targetSummary.PoolTargetsTotal != 1 || targetSummary.PoolTargetsReady != 1 ||
		targetSummary.PoolNodesTotal != 1 || targetSummary.PoolNodesReady != 1 {
		t.Fatalf("unexpected target summary: %+v", targetSummary)
	}

	st := svc.platformSystemStatus(superCtx, now, 1, 2)
	if st.Status != ComponentStatusDegraded {
		t.Fatalf("platform status with degraded pool = %q, want degraded", st.Status)
	}
	byKey := map[string]SystemStatusItemView{}
	for _, it := range st.Items {
		byKey[it.Key] = it
	}
	if byKey["database"].Status != ComponentStatusOK || byKey["queue"].Status != ComponentStatusOK ||
		byKey["tunnel"].Status != ComponentStatusOK || byKey["model_gateway"].Status != ComponentStatusOK ||
		byKey["object_store"].Status != ComponentStatusOK || byKey["registry"].Status != ComponentStatusOK ||
		byKey["image_build"].Status != ComponentStatusDisabled || byKey["pool_targets"].Status != ComponentStatusDegraded {
		t.Fatalf("unexpected platform component items: %+v", st.Items)
	}
}

func TestListTenantOperationsFilterValidation(t *testing.T) {
	svc := &InstanceService{}
	ctx := systemStatusCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)

	if _, err := svc.ListTenantOperations(ctx, OperationFilter{Status: "bogus"}, 20, ""); errs.From(err).Code != errs.CodeInvalidArgument {
		t.Fatalf("invalid status: %v", err)
	}
	if _, err := svc.ListTenantOperations(ctx, OperationFilter{ActorType: "robot"}, 20, ""); errs.From(err).Code != errs.CodeInvalidArgument {
		t.Fatalf("invalid actor_type: %v", err)
	}
	if _, err := svc.ListTenantOperations(ctx, OperationFilter{}, 20, "!!!not-base64!!!"); errs.From(err).Code != errs.CodeInvalidArgument {
		t.Fatalf("invalid page_token: %v", err)
	}
}
