package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

type fakeManager struct{ calls int }

func (f *fakeManager) ManageModelConnection(context.Context, gateway.ManagementRequest) (gateway.ManagementResult, error) {
	f.calls++
	return gateway.ManagementResult{OK: true}, nil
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
			_, err := s.ExternalUsage(ctx, "mgw_1", nil, &future)
			return err
		}, errs.CodeInvalidArgument},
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
}
