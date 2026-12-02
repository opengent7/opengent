package http

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type stubTenantResolver struct {
	tenants map[string]tenant.Scope
}

func (r stubTenantResolver) Resolve(_ context.Context, _ auth.Identity, ref string) (tenant.Scope, error) {
	sc, ok := r.tenants[ref]
	if !ok {
		return tenant.Scope{}, errs.NotFound("tenant")
	}
	return sc, nil
}

type fakeInstancesForOps struct {
	handler.InstanceService
	lastFilter service.OperationFilter
	page       *service.OperationPage
}

func (f *fakeInstancesForOps) ListTenantOperations(ctx context.Context, filter service.OperationFilter, _ int, _ string) (*service.OperationPage, error) {
	sc, ok := tenant.FromContext(ctx)
	if !ok {
		return nil, errs.New(errs.CodeUnauthenticated, "no tenant")
	}
	if sc.Role == authz.Auditor || sc.Role == authz.Member {
		return nil, errs.New(errs.CodePermissionDenied, "permission denied")
	}
	if err := filter.Validate(); err != nil {
		return nil, err
	}
	f.lastFilter = filter
	return f.page, nil
}

type fakePlatformForOverview struct {
	handler.PlatformService
	lastDays int
	lastTZ   string
}

func (f *fakePlatformForOverview) Overview(ctx context.Context, days int, tz string, now time.Time) (*service.PlatformOverviewView, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return nil, errs.New(errs.CodeUnauthenticated, "unauthenticated")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformOverview); err != nil {
		return nil, err
	}
	f.lastDays = days
	f.lastTZ = tz
	return &service.PlatformOverviewView{
		Counts:    service.PlatformOverviewCountsView{TenantsTotal: 2, TenantsActive: 1, TenantsSuspended: 1, ProjectsTotal: 3, UsersTotal: 5},
		Instances: service.PlatformOverviewInstancesView{Total: 4, ByState: map[string]int{"running": 2, "stopped": 2}, RunningCPUMillis: 4000, RunningMemoryBytes: 8 << 30},
		Daily:     []service.DailyUsage{{Date: now, InstanceRunningSeconds: 3600}},
		TopTenants: []service.PlatformTenantUsageView{{
			ID: "tnt_acme", Slug: "acme", Name: "Acme", Status: "active", ProjectsCount: 2, InstancesTotal: 3, RunningInstances: 2, CreatedAt: now,
		}},
		SystemStatus: service.SystemStatusView{
			Status:    service.ComponentStatusOK,
			Items:     []service.SystemStatusItemView{{Key: "database", Status: service.ComponentStatusOK}},
			CheckedAt: now,
		},
	}, nil
}

type stubClock struct{ t time.Time }

func (c stubClock) Now() time.Time { return c.t }

func TestSystemStatusAndListOperationsHTTP(t *testing.T) {
	fixedNow := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	sysSvc := service.NewSystemStatusService(
		fakeDB{},
		nil,
		nil,
		service.SystemStatusConfig{ModelGatewayEnabled: true},
	)
	platformFake := &fakePlatformForOverview{}
	opsFake := &fakeInstancesForOps{
		page: &service.OperationPage{
			Items: []service.OperationView{{
				ID:           "op_1",
				ProjectID:    "prj_web",
				InstanceID:   "ins_1",
				InstanceName: "dev-box",
				Type:         "wake",
				Status:       "succeeded",
				ActorType:    "user",
				RequestedBy:  "usr_1",
				CreatedAt:    fixedNow,
			}},
		},
	}

	makeServer := func(role string, superAdmin bool) http.Handler {
		h, err := NewHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), &handler.API{
			DB:           fakeDB{},
			Clock:        stubClock{t: fixedNow},
			Instances:    opsFake,
			SystemStatus: sysSvc,
			Platform:     platformFake,
		}, Options{
			Authenticator: fakeAuthn{id: auth.Identity{UserID: "usr_1", IsSuperAdmin: superAdmin}},
			Tenants: stubTenantResolver{tenants: map[string]tenant.Scope{
				"acme": {TenantID: "tnt_acme", Slug: "acme", Status: domain.TenantActive, Role: role, SuperAdmin: superAdmin},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}

	for _, endpoint := range []string{"/api/v1/system-status", "/api/v1/operations?status=succeeded&actor_type=user"} {
		t.Run(endpoint, func(t *testing.T) {
			// 1. 未认证 -> 401
			h := makeServer(authz.TenantAdmin, false)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, endpoint, nil)
			req.Header.Set(TenantHeader, "acme")
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
			}

			// 2. 跨租户 -> 404（不泄露其他租户是否存在）
			rec = httptest.NewRecorder()
			req = httptest.NewRequest(http.MethodGet, endpoint, nil)
			req.Header.Set("Authorization", "Bearer good")
			req.Header.Set(TenantHeader, "other-tenant")
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("cross-tenant status = %d, want 404", rec.Code)
			}

			// 3. 同租户无权限角色 -> 403
			hForbidden := makeServer(authz.Auditor, false)
			rec = httptest.NewRecorder()
			req = httptest.NewRequest(http.MethodGet, endpoint, nil)
			req.Header.Set("Authorization", "Bearer good")
			req.Header.Set(TenantHeader, "acme")
			hForbidden.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("forbidden role status = %d, want 403 (%s)", rec.Code, rec.Body.String())
			}

			// 4. 租户管理员成功 -> 200
			rec = httptest.NewRecorder()
			req = httptest.NewRequest(http.MethodGet, endpoint, nil)
			req.Header.Set("Authorization", "Bearer good")
			req.Header.Set(TenantHeader, "acme")
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("tenant admin status = %d, want 200 (%s)", rec.Code, rec.Body.String())
			}
		})
	}

	// 校验 listOperations 响应字段与查询参数绑定。
	h := makeServer(authz.TenantAdmin, false)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/operations?status=succeeded&actor_type=user&project_id=prj_web", nil)
	req.Header.Set("Authorization", "Bearer good")
	req.Header.Set(TenantHeader, "acme")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("listOperations status = %d: %s", rec.Code, rec.Body.String())
	}
	if opsFake.lastFilter.Status != "succeeded" || opsFake.lastFilter.ActorType != "user" || opsFake.lastFilter.ProjectID != "prj_web" {
		t.Fatalf("bound filter = %+v", opsFake.lastFilter)
	}
	var list gen.OperationList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].InstanceName == nil || *list.Items[0].InstanceName != "dev-box" ||
		list.Items[0].ProjectId == nil || *list.Items[0].ProjectId != "prj_web" {
		t.Fatalf("unexpected operations payload: %s", rec.Body.String())
	}

	// 非法枚举参数 -> 400 INVALID_ARGUMENT
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/operations?actor_type=invalid", nil)
	req.Header.Set("Authorization", "Bearer good")
	req.Header.Set(TenantHeader, "acme")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid enum status = %d, want 400", rec.Code)
	}

	// 平台概览：未认证 -> 401，普通租户管理员 -> 403，超级管理员 -> 200。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/platform/overview?days=30&tz=Asia/Shanghai", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("platform overview unauthenticated = %d, want 401", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/platform/overview?days=30&tz=Asia/Shanghai", nil)
	req.Header.Set("Authorization", "Bearer good")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("platform overview tenant admin = %d, want 403", rec.Code)
	}

	hSuper := makeServer(authz.TenantAdmin, true)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/platform/overview?days=30&tz=Asia/Shanghai", nil)
	req.Header.Set("Authorization", "Bearer good")
	hSuper.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("platform overview super admin = %d: %s", rec.Code, rec.Body.String())
	}
	if platformFake.lastDays != 30 || platformFake.lastTZ != "Asia/Shanghai" {
		t.Fatalf("platform overview bound params = days=%d tz=%q", platformFake.lastDays, platformFake.lastTZ)
	}
}
