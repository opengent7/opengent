package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

// scopeStore records the scopes it was asked for and fails them with err; it never runs fn (the queries
// themselves are covered by the integration test).
type scopeStore struct {
	scopes []store.Scope
	err    error
}

func (s *scopeStore) WithTx(context.Context, func(q *sqlc.Queries) error) error { return s.err }

func (s *scopeStore) WithScope(_ context.Context, sc store.Scope, _ func(q *sqlc.Queries) error) error {
	s.scopes = append(s.scopes, sc)
	return s.err
}

func (s *scopeStore) WithScopeTx(_ context.Context, sc store.Scope, _ func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.scopes = append(s.scopes, sc)
	return s.err
}

func (s *scopeStore) Queries() *sqlc.Queries { return nil }

type fakeTester struct {
	calls            int
	tenant, provider string
	res              gateway.ConnectionTestResult
	err              error
}

func (f *fakeTester) TestModelConnection(_ context.Context, tenantID, providerID string) (gateway.ConnectionTestResult, error) {
	f.calls++
	f.tenant, f.provider = tenantID, providerID
	return f.res, f.err
}

func gatewayCtx(role string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_a"})
	return tenant.With(ctx, tenant.Scope{TenantID: "tnt_a", Slug: "a", Role: role})
}

func errCode(err error) errs.Code {
	var e *errs.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// TestModelGatewayTestProvider 覆盖 `:test` 的服务层：只有租户管理员（成员 403、非成员 404，不查库、不调用 Gateway）；没有注入测试方
// （部署未开启模型网关或没有 tunnel.credential_addr）为 UNAVAILABLE；连接不在当前租户为 404，不调用 Gateway；Gateway 报告
// 连接不存在为 404、不可达为 UNAVAILABLE；成功时在当前租户作用域内调用 Gateway 并原样返回分类结果。
func TestModelGatewayTestProvider(t *testing.T) {
	ok := gateway.ConnectionTestResult{OK: false, ErrorClass: "auth", LatencyMS: 12, CheckedAt: time.Now().UTC()}
	cases := []struct {
		name      string
		role      string
		noTester  bool
		storeErr  error
		testerErr error
		code      errs.Code
		calls     int
	}{
		{name: "member", role: authz.ProjectMember, code: errs.CodePermissionDenied},
		{name: "not a tenant member", role: "", code: errs.CodeNotFound},
		{name: "model gateway disabled", role: authz.TenantAdmin, noTester: true, code: errs.CodeUnavailable},
		{name: "other tenant's connection", role: authz.TenantAdmin, storeErr: errs.NotFound("model gateway provider"), code: errs.CodeNotFound},
		{name: "deleted meanwhile", role: authz.TenantAdmin, testerErr: gateway.ErrModelConnectionNotFound, code: errs.CodeNotFound, calls: 1},
		{name: "gateway unreachable", role: authz.TenantAdmin, testerErr: gateway.ErrModelGatewayUnavailable, code: errs.CodeUnavailable, calls: 1},
		{name: "tested", role: authz.TenantAdmin, calls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &scopeStore{err: tc.storeErr}
			tester := &fakeTester{res: ok, err: tc.testerErr}
			s := NewModelGatewayService(st, nil, nil)
			if !tc.noTester {
				s.WithConnectionTester(tester)
			}
			res, err := s.TestProvider(gatewayCtx(tc.role), "mgw_1")
			if got := errCode(err); got != tc.code {
				t.Fatalf("error %v, want %s", err, tc.code)
			}
			if tester.calls != tc.calls {
				t.Fatalf("gateway calls %d, want %d", tester.calls, tc.calls)
			}
			if tc.role != authz.TenantAdmin && len(st.scopes) != 0 {
				t.Fatalf("denied caller reached the store: %+v", st.scopes)
			}
			if tc.calls > 0 && (tester.tenant != "tnt_a" || tester.provider != "mgw_1") {
				t.Fatalf("gateway asked for %s/%s", tester.tenant, tester.provider)
			}
			if tc.code == "" {
				if res != ok {
					t.Fatalf("result %+v", res)
				}
				// the existence check and the audit entry, both in the caller's tenant scope
				if len(st.scopes) != 2 || st.scopes[0].TenantID != "tnt_a" || st.scopes[1].TenantID != "tnt_a" {
					t.Fatalf("scopes %+v", st.scopes)
				}
			}
		})
	}
}
