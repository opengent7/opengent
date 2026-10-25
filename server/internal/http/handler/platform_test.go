package handler

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type planUpdateCapture struct {
	PlatformService
	input service.PlanUpdate
	err   error
}

func (s *planUpdateCapture) UpdatePlan(_ context.Context, _ string, in service.PlanUpdate) (sqlc.Plan, error) {
	s.input = in
	return sqlc.Plan{}, s.err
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
