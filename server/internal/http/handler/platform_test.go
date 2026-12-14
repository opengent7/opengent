package handler

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

type planUpdateCapture struct {
	PlatformService
	input service.PlanUpdate
	err   error
}

func (s *planUpdateCapture) UpdatePlan(_ context.Context, _ string, in service.PlanUpdate) (service.PlanView, error) {
	s.input = in
	return service.PlanView{}, s.err
}

func TestUpdatePlanMaxProjectsDoesNotWrap(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("overflow inputs require a 64-bit int")
	}
	for _, tc := range []struct {
		name  string
		value int64
		want  int32
	}{
		{name: "negative wraps to unlimited", value: -1 << 32, want: -1},
		{name: "negative wraps to positive", value: -(1 << 32) + 10, want: -1},
		{name: "negative remains invalid", value: -1, want: -1},
		{name: "unlimited", value: 0, want: 0},
		{name: "positive", value: 20, want: 20},
		{name: "positive retains existing cap", value: 1 << 32, want: 1 << 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopped := errors.New("stop after input capture")
			platform := &planUpdateCapture{err: stopped}
			api := &API{Platform: platform}
			value := int(tc.value)
			_, err := api.UpdatePlan(context.Background(), gen.UpdatePlanRequestObject{
				Body: &gen.PlanUpdate{MaxProjects: &value},
			})
			if !errors.Is(err, stopped) {
				t.Fatalf("UpdatePlan error = %v, want service error", err)
			}
			if platform.input.MaxProjects == nil || *platform.input.MaxProjects != tc.want {
				t.Fatalf("service max_projects = %v, want %d", platform.input.MaxProjects, tc.want)
			}
		})
	}
}

type platformListCapture struct {
	PlatformService
	tenantID     string
	status       string
	query        string
	isSuperAdmin *bool
}

func (s *platformListCapture) ListProjects(_ context.Context, tenantID, status, query string, _ int, _ string) (*service.PlatformProjectPage, error) {
	s.tenantID, s.status, s.query = tenantID, status, query
	return &service.PlatformProjectPage{}, nil
}

func (s *platformListCapture) ListUsers(_ context.Context, query, status string, isSuperAdmin *bool, _ int, _ string) (*service.PlatformUserPage, error) {
	s.query, s.status, s.isSuperAdmin = query, status, isSuperAdmin
	return &service.PlatformUserPage{}, nil
}

func TestPlatformListFilterValidationAndForwarding(t *testing.T) {
	t.Run("ListPlatformProjects rejects invalid status and forwards valid status", func(t *testing.T) {
		capture := &platformListCapture{}
		api := &API{Platform: capture}
		bad := gen.ListPlatformProjectsParamsStatus("bogus")
		if _, err := api.ListPlatformProjects(context.Background(), gen.ListPlatformProjectsRequestObject{
			Params: gen.ListPlatformProjectsParams{Status: &bad},
		}); errs.From(err).Code != errs.CodeInvalidArgument {
			t.Fatalf("invalid status error = %v, want INVALID_ARGUMENT", err)
		}
		good := gen.ListPlatformProjectsParamsStatusArchived
		tenantID := "tnt_1"
		if _, err := api.ListPlatformProjects(context.Background(), gen.ListPlatformProjectsRequestObject{
			Params: gen.ListPlatformProjectsParams{TenantId: &tenantID, Status: &good},
		}); err != nil {
			t.Fatalf("valid status error = %v", err)
		}
		if capture.tenantID != "tnt_1" || capture.status != "archived" {
			t.Fatalf("captured = (%q, %q), want (tnt_1, archived)", capture.tenantID, capture.status)
		}
	})

	t.Run("ListPlatformUsers rejects invalid status and forwards status and is_super_admin", func(t *testing.T) {
		capture := &platformListCapture{}
		api := &API{Platform: capture}
		bad := gen.ListPlatformUsersParamsStatus("bogus")
		if _, err := api.ListPlatformUsers(context.Background(), gen.ListPlatformUsersRequestObject{
			Params: gen.ListPlatformUsersParams{Status: &bad},
		}); errs.From(err).Code != errs.CodeInvalidArgument {
			t.Fatalf("invalid status error = %v, want INVALID_ARGUMENT", err)
		}
		good := gen.ListPlatformUsersParamsStatusDisabled
		isSuper := true
		if _, err := api.ListPlatformUsers(context.Background(), gen.ListPlatformUsersRequestObject{
			Params: gen.ListPlatformUsersParams{Status: &good, IsSuperAdmin: &isSuper},
		}); err != nil {
			t.Fatalf("valid params error = %v", err)
		}
		if capture.status != "disabled" || capture.isSuperAdmin == nil || !*capture.isSuperAdmin {
			t.Fatalf("captured = (%q, %v), want (disabled, true)", capture.status, capture.isSuperAdmin)
		}
	})
}
