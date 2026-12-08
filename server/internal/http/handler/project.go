package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) projectWithStats(ctx context.Context, p service.ProjectView, role string) (gen.Project, error) {
	members, instances, err := a.Projects.Stats(ctx, p.ID)
	if err != nil {
		return gen.Project{}, err
	}
	return projectDTO(p, role, members, instances), nil
}

func (a *API) ListProjects(ctx context.Context, req gen.ListProjectsRequestObject) (gen.ListProjectsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Projects.List(ctx, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListProjects200JSONResponse{
		Items: mapSlice(page.Items, func(item service.ProjectListItem) gen.Project {
			return projectDTO(item.Project, page.Roles[item.Project.ID], item.MemberCount, item.InstanceCount)
		}),
		NextPageToken: optStr(page.NextPageToken),
	}, nil
}

func (a *API) GetProject(ctx context.Context, req gen.GetProjectRequestObject) (gen.GetProjectResponseObject, error) {
	p, role, err := a.Projects.Get(ctx, req.Project)
	if err != nil {
		return nil, err
	}
	dto, err := a.projectWithStats(ctx, p, role)
	if err != nil {
		return nil, err
	}
	return gen.GetProject200JSONResponse(dto), nil
}

func (a *API) UpdateProject(ctx context.Context, req gen.UpdateProjectRequestObject) (gen.UpdateProjectResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.UpdateProjectJSONRequestBody) (service.ProjectView, error) {
		in := service.ProjectUpdate{
			Name: b.Name, Description: b.Description, MemberImageChoice: b.MemberImageChoice,
			StandardImageChoice: b.StandardImageChoice, ModelKeyIssuers: strPtr(b.ModelKeyIssuers),
			ModelGatewayDefaults: defaultModelsFromDTO(b.ModelGatewayDefaults),
		}
		var err error
		if in.DefaultCustomImageID, err = nullableID(b.DefaultCustomImageId, "default_custom_image_id"); err != nil {
			return service.ProjectView{}, err
		}
		return a.Projects.Update(ctx, req.Project, in)
	})
	if err != nil {
		return nil, err
	}
	dto, err := a.projectWithStats(ctx, p, "")
	if err != nil {
		return nil, err
	}
	return gen.UpdateProject200JSONResponse(dto), nil
}

func projectDTO(p service.ProjectView, role string, memberCount, instanceCount int64) gen.Project {
	return gen.Project{
		Id: p.ID, Slug: p.Slug, Name: p.Name, Description: p.Description,
		Status: gen.ProjectStatus(p.Status), CreatedAt: p.CreatedAt,
		MemberCount: memberCount, InstanceCount: instanceCount, MemberImageChoice: &p.MemberImageChoice,
		StandardImageChoice: &p.StandardImageChoice, ModelKeyIssuers: ptr(gen.ProjectModelKeyIssuers(p.ModelKeyIssuers)),
		ModelGatewayDefaults: defaultModelsDTO(p.ModelGatewayDefaults),
		DefaultCustomImageId: optStr(p.DefaultCustomImageID), MyRole: optEnum[gen.ProjectMyRole](role),
	}
}

func (a *API) CreateProject(ctx context.Context, req gen.CreateProjectRequestObject) (gen.CreateProjectResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.CreateProjectRequest) (service.ProjectView, error) {
		return a.Projects.Create(ctx, service.CreateProjectInput{Name: b.Name, Slug: b.Slug, Description: deref(b.Description)})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateProject201JSONResponse(projectDTO(p, "", 0, 0)), nil
}

func (a *API) DeleteProject(ctx context.Context, req gen.DeleteProjectRequestObject) (gen.DeleteProjectResponseObject, error) {
	if err := a.Projects.Delete(ctx, req.Project); err != nil {
		return nil, err
	}
	return gen.DeleteProject204Response{}, nil
}

func (a *API) ArchiveProject(ctx context.Context, req gen.ArchiveProjectRequestObject) (gen.ArchiveProjectResponseObject, error) {
	p, err := a.Projects.ChangeStatus(ctx, req.Project, "archive")
	if err != nil {
		return nil, err
	}
	dto, err := a.projectWithStats(ctx, p, "")
	if err != nil {
		return nil, err
	}
	return gen.ArchiveProject200JSONResponse(dto), nil
}

func (a *API) UnarchiveProject(ctx context.Context, req gen.UnarchiveProjectRequestObject) (gen.UnarchiveProjectResponseObject, error) {
	p, err := a.Projects.ChangeStatus(ctx, req.Project, "unarchive")
	if err != nil {
		return nil, err
	}
	dto, err := a.projectWithStats(ctx, p, "")
	if err != nil {
		return nil, err
	}
	return gen.UnarchiveProject200JSONResponse(dto), nil
}

func (a *API) ListProjectMembers(ctx context.Context, req gen.ListProjectMembersRequestObject) (gen.ListProjectMembersResponseObject, error) {
	userIDs := deref(req.Params.UserId)
	if len(userIDs) > 200 {
		return nil, errs.New(errs.CodeInvalidArgument, "at most 200 user_id values are allowed").WithDetails(map[string]any{"field": "user_id"})
	}
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Projects.ListMembers(ctx, req.Project, deref(req.Params.Q), userIDs, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListProjectMembers200JSONResponse{Items: mapSlice(page.Items, projectMemberDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) AddProjectMember(ctx context.Context, req gen.AddProjectMemberRequestObject) (gen.AddProjectMemberResponseObject, error) {
	m, err := requireBody(req.Body, func(b *gen.AddProjectMemberRequest) (*service.ProjectMember, error) {
		return a.Projects.AddMember(ctx, req.Project, b.UserId, string(b.Role))
	})
	if err != nil {
		return nil, err
	}
	return gen.AddProjectMember201JSONResponse(projectMemberDTO(*m)), nil
}

func (a *API) UpdateProjectMember(ctx context.Context, req gen.UpdateProjectMemberRequestObject) (gen.UpdateProjectMemberResponseObject, error) {
	if err := requireBodyErr(req.Body, func(b *gen.UpdateProjectMemberRequest) error {
		return a.Projects.UpdateMemberRole(ctx, req.Project, req.User, string(b.Role))
	}); err != nil {
		return nil, err
	}
	return gen.UpdateProjectMember204Response{}, nil
}

func (a *API) RemoveProjectMember(ctx context.Context, req gen.RemoveProjectMemberRequestObject) (gen.RemoveProjectMemberResponseObject, error) {
	if err := a.Projects.RemoveMember(ctx, req.Project, req.User); err != nil {
		return nil, err
	}
	return gen.RemoveProjectMember204Response{}, nil
}

func projectMemberDTO(m service.ProjectMember) gen.ProjectMember {
	return gen.ProjectMember{UserId: m.UserID, Email: m.Email, Name: m.Name, Role: gen.ProjectMemberRole(m.Role), AddedAt: m.AddedAt}
}

func projectLLMBudgetDTO(b service.ProjectLLMBudgetView) gen.ProjectLlmBudget {
	return gen.ProjectLlmBudget{
		ProjectId:         b.ProjectID,
		BudgetUsdDaily:    b.BudgetUSDDaily,
		BudgetUsdMonthly:  b.BudgetUSDMonthly,
		BudgetTokensDaily: b.BudgetTokensDaily,
		UsageUsdDaily:     b.UsageUSDDaily,
		UsageUsdMonthly:   b.UsageUSDMonthly,
		UsageTokensDaily:  b.UsageTokensDaily,
		UpdatedAt:         b.UpdatedAt,
	}
}

func (a *API) GetProjectLlmBudget(ctx context.Context, req gen.GetProjectLlmBudgetRequestObject) (gen.GetProjectLlmBudgetResponseObject, error) {
	b, err := a.Projects.GetLLMBudget(ctx, req.Project)
	if err != nil {
		return nil, err
	}
	return gen.GetProjectLlmBudget200JSONResponse(projectLLMBudgetDTO(b)), nil
}

func (a *API) UpdateProjectLlmBudget(ctx context.Context, req gen.UpdateProjectLlmBudgetRequestObject) (gen.UpdateProjectLlmBudgetResponseObject, error) {
	b, err := requireBody(req.Body, func(body *gen.UpdateProjectLlmBudgetRequest) (service.ProjectLLMBudgetView, error) {
		return a.Projects.UpdateLLMBudget(ctx, req.Project, service.UpdateProjectLLMBudgetInput{
			BudgetUSDDaily:    body.BudgetUsdDaily,
			BudgetUSDMonthly:  body.BudgetUsdMonthly,
			BudgetTokensDaily: body.BudgetTokensDaily,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateProjectLlmBudget200JSONResponse(projectLLMBudgetDTO(b)), nil
}
