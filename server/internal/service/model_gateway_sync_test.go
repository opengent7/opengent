package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// TestModelGatewaySyncModels 覆盖 `:sync-models` 的服务层（比对与停用规则在 domain.PlanModelSync 的测试中，写库在集成测试中）：
// 只有租户管理员；部署未开启模型网关为 UNAVAILABLE；连接不在当前租户为 404，不调用 Gateway；Gateway 报告连接不存在为 404 且不记录；
// Gateway 不可达时先在租户作用域内记录 gateway_unavailable，再返回 UNAVAILABLE。
func TestModelGatewaySyncModels(t *testing.T) {
	cases := []struct {
		name      string
		role      string
		noTester  bool
		storeErr  error
		testerErr error
		code      errs.Code
		calls     int
		scopes    int
	}{
		{name: "member", role: authz.ProjectMember, code: errs.CodePermissionDenied},
		{name: "not a tenant member", role: "", code: errs.CodeNotFound},
		{name: "model gateway disabled", role: authz.TenantAdmin, noTester: true, code: errs.CodeUnavailable},
		{name: "other tenant's connection", role: authz.TenantAdmin, storeErr: errs.NotFound("model gateway provider"), code: errs.CodeNotFound, scopes: 1},
		{name: "deleted meanwhile", role: authz.TenantAdmin, testerErr: gateway.ErrModelConnectionNotFound, code: errs.CodeNotFound, calls: 1, scopes: 1},
		{name: "gateway unreachable is recorded", role: authz.TenantAdmin, testerErr: gateway.ErrModelGatewayUnavailable, code: errs.CodeUnavailable, calls: 1, scopes: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &scopeStore{err: tc.storeErr}
			tester := &fakeTester{err: tc.testerErr}
			s := NewModelGatewayService(st, nil, nil)
			if !tc.noTester {
				s.WithConnectionTester(tester)
			}
			_, err := s.SyncModels(gatewayCtx(tc.role), "mgw_1")
			if got := errCode(err); got != tc.code {
				t.Fatalf("error %v, want %s", err, tc.code)
			}
			if tester.calls != tc.calls || len(st.scopes) != tc.scopes {
				t.Fatalf("gateway calls %d, scopes %+v", tester.calls, st.scopes)
			}
			for _, sc := range st.scopes {
				if sc.TenantID != "tnt_a" || sc.Platform {
					t.Fatalf("scope %+v", sc)
				}
			}
		})
	}
}

// TestModelGatewaySweepModelSync：部署未开启模型网关时周期任务什么也不做；否则在平台作用域内挑选到期的连接。
func TestModelGatewaySweepModelSync(t *testing.T) {
	st := &scopeStore{}
	s := NewModelGatewayService(st, nil, nil)
	if err := s.SweepModelSync(context.Background(), time.Now()); err != nil || len(st.scopes) != 0 {
		t.Fatalf("without a tester: %v %+v", err, st.scopes)
	}
	st.err = errors.New("boom")
	s.WithConnectionTester(&fakeTester{})
	if err := s.SweepModelSync(context.Background(), time.Now()); err == nil || len(st.scopes) != 1 || !st.scopes[0].Platform {
		t.Fatalf("sweep: %v %+v", err, st.scopes)
	}
}
