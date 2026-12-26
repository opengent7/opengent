package handler

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

type projectGetHandlerStub struct {
	ProjectService
	getWithStatsCalls int
	getCalls          int
	statsCalls        int
	gotProjectID      string
	result            service.ProjectWithStats
	err               error
}

func (s *projectGetHandlerStub) GetWithStats(_ context.Context, projectID string) (service.ProjectWithStats, error) {
	s.getWithStatsCalls++
	s.gotProjectID = projectID
	if s.err != nil {
		return service.ProjectWithStats{}, s.err
	}
	return s.result, nil
}

func (s *projectGetHandlerStub) Get(context.Context, string) (service.ProjectView, string, error) {
	s.getCalls++
	return service.ProjectView{}, "", nil
}

func (s *projectGetHandlerStub) Stats(context.Context, string) (int64, int64, error) {
	s.statsCalls++
	return 0, 0, nil
}

func TestGetProjectUsesSingleGetWithStatsAndPreservesDTOParity(t *testing.T) {
	t.Parallel()
	createdAt := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	t.Run("active_project_with_role_and_counts", func(t *testing.T) {
		t.Parallel()
		view := service.ProjectView{
			ID:                   "prj_1",
			TenantID:             "tnt_1",
			Name:                 "Alpha",
			Slug:                 "alpha",
			Description:          "Primary project",
			Status:               domain.ProjectActive,
			DefaultCustomImageID: "img_1",
			MemberImageChoice:    true,
			StandardImageChoice:  true,
			ModelKeyIssuers:      domain.ModelKeyIssuersAllMembers,
			ModelGatewayDefaults: domain.ModelGatewayDefaultModels{
				ClaudeCode: "claude-sonnet-4-6",
				Codex:      "gpt-5",
			},
			CreatedAt: createdAt,
		}
		stub := &projectGetHandlerStub{
			result: service.ProjectWithStats{
				Project:       view,
				Role:          "project_admin",
				MemberCount:   4,
				InstanceCount: 7,
			},
		}
		api := &API{Projects: stub}

		resp, err := api.GetProject(context.Background(), gen.GetProjectRequestObject{Project: "prj_1"})
		require.NoError(t, err)
		require.Equal(t, 1, stub.getWithStatsCalls)
		require.Equal(t, 0, stub.getCalls, "GetProject must not call legacy Get")
		require.Equal(t, 0, stub.statsCalls, "GetProject must not call separate Stats")
		require.Equal(t, "prj_1", stub.gotProjectID)

		got, ok := resp.(gen.GetProject200JSONResponse)
		require.True(t, ok)
		want := gen.GetProject200JSONResponse(projectDTO(view, "project_admin", 4, 7))
		require.Equal(t, want, got)
		require.NotNil(t, got.MyRole)
		require.Equal(t, gen.ProjectMyRole("project_admin"), *got.MyRole)
		require.Equal(t, int64(4), got.MemberCount)
		require.Equal(t, int64(7), got.InstanceCount)
	})

	t.Run("archived_project_without_project_role", func(t *testing.T) {
		t.Parallel()
		view := service.ProjectView{
			ID:        "prj_arch",
			TenantID:  "tnt_1",
			Name:      "Archived",
			Slug:      "archived",
			Status:    domain.ProjectArchived,
			CreatedAt: createdAt,
		}
		stub := &projectGetHandlerStub{
			result: service.ProjectWithStats{
				Project:       view,
				Role:          "",
				MemberCount:   2,
				InstanceCount: 1,
			},
		}
		api := &API{Projects: stub}

		resp, err := api.GetProject(context.Background(), gen.GetProjectRequestObject{Project: "prj_arch"})
		require.NoError(t, err)
		got, ok := resp.(gen.GetProject200JSONResponse)
		require.True(t, ok)
		require.Equal(t, gen.ProjectStatus("archived"), got.Status)
		require.Nil(t, got.MyRole)
		require.Equal(t, int64(2), got.MemberCount)
		require.Equal(t, int64(1), got.InstanceCount)
	})

	t.Run("not_found_and_forbidden_errors_propagate", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			err  error
			code errs.Code
		}{
			{name: "not_found", err: errs.NotFound("project"), code: errs.CodeNotFound},
			{name: "forbidden", err: errs.New(errs.CodePermissionDenied, "permission denied"), code: errs.CodePermissionDenied},
		} {
			stub := &projectGetHandlerStub{err: tc.err}
			api := &API{Projects: stub}
			resp, err := api.GetProject(context.Background(), gen.GetProjectRequestObject{Project: "prj_x"})
			require.Nil(t, resp)
			require.Error(t, err)
			require.Equal(t, tc.code, errs.From(err).Code)
			require.Equal(t, 1, stub.getWithStatsCalls)
			require.Equal(t, 0, stub.statsCalls)
		}
	})
}
