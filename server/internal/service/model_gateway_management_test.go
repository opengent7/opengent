package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeManager struct{ calls int }

// ManageModelConnection records whether access checks allowed a Gateway call.
func (f *fakeManager) ManageModelConnection(context.Context, gateway.ManagementRequest) (gateway.ManagementResult, error) {
	f.calls++
	return gateway.ManagementResult{OK: true}, nil
}

type managementProbeContextStore struct {
	scopeStore
	hasDeadline bool
}

// WithScope simulates a missing probe credential while respecting cancellation.
func (s *managementProbeContextStore) WithScope(ctx context.Context, _ store.Scope, _ func(*sqlc.Queries) error) error {
	_, s.hasDeadline = ctx.Deadline()
	if err := ctx.Err(); err != nil {
		return err
	}
	return pgx.ErrNoRows
}

func TestModelGatewayManagementProbeCancellation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		strict  bool
		wantErr error
	}{
		{name: "explicit recheck follows cancellation", strict: true, wantErr: context.Canceled},
		{name: "committed save completes its probe", strict: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			st := &managementProbeContextStore{}
			s := NewModelGatewayService(st, nil, nil)
			err := s.probeManagement(ctx, store.Scope{TenantID: "tnt_a"}, "tnt_a", "mgw_1", tc.strict)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("probe error %v, want %v", err, tc.wantErr)
			}
			if !st.hasDeadline {
				t.Fatal("probe has no deadline")
			}
		})
	}
}

// TestModelGatewayExternalReadAccess 覆盖后端上报读取的服务层前置：只有租户管理员（成员 403、非成员 404，不查库、不调用 Gateway）；
// 连接不在当前租户为 404 且不调用 Gateway；用量的日期范围不合法为 INVALID_ARGUMENT（不查库）。能力计算与审计由集成测试覆盖。
func TestModelGatewayExternalReadAccess(t *testing.T) {
	today := time.Now().UTC()
	future := today.AddDate(0, 0, 1)
	for _, tc := range []struct {
		name     string
		role     string
		storeErr error
		read     func(*ModelGatewayService, context.Context) error
		code     errs.Code
	}{
		{"member quota", authz.ProjectMember, nil, func(s *ModelGatewayService, ctx context.Context) error {
			_, err := s.ExternalQuota(ctx, "mgw_1")
			return err
		}, errs.CodePermissionDenied},
		{"outsider pricing", "", nil, func(s *ModelGatewayService, ctx context.Context) error {
			_, err := s.ExternalPricing(ctx, "mgw_1")
			return err
		}, errs.CodeNotFound},
		{"member capabilities", authz.ProjectMember, nil, func(s *ModelGatewayService, ctx context.Context) error {
			_, err := s.ProviderCapabilities(ctx, "mgw_1")
			return err
		}, errs.CodePermissionDenied},
		{"other tenant's connection", authz.TenantAdmin, errs.NotFound("model gateway provider"), func(s *ModelGatewayService, ctx context.Context) error {
			_, err := s.ExternalQuota(ctx, "mgw_1")
			return err
		}, errs.CodeNotFound},
		{"usage in the future", authz.TenantAdmin, nil, func(s *ModelGatewayService, ctx context.Context) error {
			_, err := s.ExternalUsage(ctx, "mgw_1", nil, &future, ExternalUsageFilter{})
			return err
		}, errs.CodeInvalidArgument},
		{"usage filtered by a request ID with a space", authz.TenantAdmin, nil, func(s *ModelGatewayService, ctx context.Context) error {
			_, err := s.ExternalUsage(ctx, "mgw_1", nil, nil, ExternalUsageFilter{RequestID: "req 1"})
			return err
		}, errs.CodeInvalidArgument},
		{"usage filtered by a token name too long", authz.TenantAdmin, nil, func(s *ModelGatewayService, ctx context.Context) error {
			_, err := s.ExternalUsage(ctx, "mgw_1", nil, nil, ExternalUsageFilter{TokenName: strings.Repeat("t", 129)})
			return err
		}, errs.CodeInvalidArgument},
		{"member routes", authz.ProjectMember, nil, func(s *ModelGatewayService, ctx context.Context) error {
			_, err := s.ExternalRoutes(ctx, "mgw_1")
			return err
		}, errs.CodePermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &scopeStore{err: tc.storeErr}
			m := &fakeManager{}
			s := NewModelGatewayService(st, nil, nil).WithManagementReader(m)
			if got := errCode(tc.read(s, gatewayCtx(tc.role))); got != tc.code {
				t.Fatalf("error code %s, want %s", got, tc.code)
			}
			if m.calls != 0 {
				t.Fatal("the Gateway was called")
			}
			if tc.role != authz.TenantAdmin && len(st.scopes) != 0 {
				t.Fatalf("denied caller reached the store: %+v", st.scopes)
			}
		})
	}
}

// TestExternalReadParams：审计参数只有能力、结果分类、版本是否不同与数量，不含读取到的数字、模型名与版本号。
func TestExternalReadParams(t *testing.T) {
	usage := &modelgateway.BackendUsage{
		ReportMeta: modelgateway.ReportMeta{BackendVersion: "0.2.99", Warnings: []string{modelgateway.WarningVersionMismatch}},
		Daily:      []modelgateway.UsageDay{{Date: "2026-10-25"}}, Models: []modelgateway.UsageModel{{Model: "SECRET-MODEL"}},
		Totals: []modelgateway.UsageTotal{{UsageFigures: modelgateway.UsageFigures{Costs: []modelgateway.BackendCost{{Basis: "actual", Amount: "123.45"}}}}},
	}
	p := externalReadParams("usage.read", gateway.ManagementResult{OK: true, Usage: usage})
	if p["capability"] != "usage.read" || p["days"] != 1 || p["models"] != 1 || p["version_mismatch"] != true || p["ok"] != true {
		t.Fatalf("params %v", p)
	}
	all := fmt.Sprint(p)
	for _, s := range []string{"SECRET", "123.45", "0.2.99"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q in audit params %v", s, p)
		}
	}
	p = externalReadParams("quota.read", gateway.ManagementResult{ErrorClass: "management_forbidden"})
	if p["error_class"] != "management_forbidden" || p["ok"] != false {
		t.Fatalf("params %v", p)
	}
	// self-tier reads: request IDs, group and model names, the wallet figures never reach the audit
	usage.Requests = []modelgateway.UsageRequest{{RequestID: "SECRET-REQ", Model: "SECRET-MODEL", Quota: "77.7"}}
	routes := &modelgateway.BackendRoutes{Groups: []modelgateway.RouteGroup{{Name: "SECRET-GROUP", Ratio: "1.5"}}, Models: []string{"SECRET-MODEL"}}
	quota := &modelgateway.BackendQuota{Scope: "balance", Remaining: "123.45"}
	for _, res := range []gateway.ManagementResult{
		{OK: true, Usage: usage}, {OK: true, Routes: routes}, {OK: true, Quota: quota, UserQuota: quota}, {OK: true, Quota: quota, UserQuotaErrorClass: "management_forbidden"},
	} {
		p = externalReadParams("x", res)
		all := fmt.Sprint(p)
		for _, s := range []string{"SECRET", "123.45", "77.7", "1.5"} {
			if strings.Contains(all, s) {
				t.Fatalf("%q in audit params %v", s, p)
			}
		}
	}
	if p := externalReadParams("routes.read", gateway.ManagementResult{OK: true, Routes: routes}); p["groups"] != 1 || p["models"] != 1 {
		t.Fatalf("routes params %v", p)
	}
	if p := externalReadParams("usage.read", gateway.ManagementResult{OK: true, Usage: usage}); p["requests"] != 1 {
		t.Fatalf("usage params %v", p)
	}
	if p := externalReadParams("quota.read", gateway.ManagementResult{OK: true, Quota: quota, UserQuotaErrorClass: "management_forbidden"}); p["user_quota_error_class"] != "management_forbidden" {
		t.Fatalf("quota params %v", p)
	}
}
