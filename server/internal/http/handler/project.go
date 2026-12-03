package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// ListProjects 返回调用者可见的项目。
func (a *API) ListProjects(ctx context.Context, req gen.ListProjectsRequestObject) (gen.ListProjectsResponseObject, error) {
	size, token := 0, ""
	if req.Params.PageSize != nil {
		size = *req.Params.PageSize
	}
	if req.Params.PageToken != nil {
		token = *req.Params.PageToken
	}
	page, err := a.Projects.List(ctx, size, token)
	if err != nil {
		return nil, err
	}
	resp := gen.ListProjects200JSONResponse{Items: make([]gen.Project, 0, len(page.Items))}
	for _, item := range page.Items {
		resp.Items = append(resp.Items, projectDTO(item.Project, page.Roles[item.Project.ID], item.MemberCount, item.InstanceCount))
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// GetProject 返回项目详情。
func (a *API) GetProject(ctx context.Context, req gen.GetProjectRequestObject) (gen.GetProjectResponseObject, error) {
	p, role, err := a.Projects.Get(ctx, req.Project)
	if err != nil {
		return nil, err
	}
	members, instances, err := a.Projects.Stats(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	return gen.GetProject200JSONResponse(projectDTO(p, role, members, instances)), nil
}

// UpdateProject 修改项目。
func (a *API) UpdateProject(ctx context.Context, req gen.UpdateProjectRequestObject) (gen.UpdateProjectResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	in := service.ProjectUpdate{
		Name: req.Body.Name, Description: req.Body.Description, MemberImageChoice: req.Body.MemberImageChoice,
		StandardImageChoice: req.Body.StandardImageChoice, ModelKeyIssuers: strPtr(req.Body.ModelKeyIssuers),
	}
	var err error
	if in.DefaultCustomImageID, err = nullableID(req.Body.DefaultCustomImageId, "default_custom_image_id"); err != nil {
		return nil, err
	}
	p, err := a.Projects.Update(ctx, req.Project, in)
	if err != nil {
		return nil, err
	}
	members, instances, err := a.Projects.Stats(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	return gen.UpdateProject200JSONResponse(projectDTO(p, "", members, instances)), nil
}

// projectDTO 转换项目；role 是调用者在项目中的角色（空表示不是成员）。
func projectDTO(p service.ProjectView, role string, memberCount, instanceCount int64) gen.Project {
	out := gen.Project{
		Id: p.ID, Slug: p.Slug, Name: p.Name, Description: p.Description,
		Status: gen.ProjectStatus(p.Status), CreatedAt: p.CreatedAt,
		MemberCount: memberCount, InstanceCount: instanceCount, MemberImageChoice: &p.MemberImageChoice,
		StandardImageChoice: &p.StandardImageChoice, ModelKeyIssuers: enumPtr(gen.ProjectModelKeyIssuers(p.ModelKeyIssuers)),
		DefaultCustomImageId: optString(p.DefaultCustomImageID),
	}
	if role != "" {
		r := gen.ProjectMyRole(role)
		out.MyRole = &r
	}
	return out
}

// CreateProject 创建项目。
func (a *API) CreateProject(ctx context.Context, req gen.CreateProjectRequestObject) (gen.CreateProjectResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	p, err := a.Projects.Create(ctx, service.CreateProjectInput{
		Name: req.Body.Name, Slug: req.Body.Slug, Description: deref(req.Body.Description),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateProject201JSONResponse(projectDTO(p, "", 0, 0)), nil
}

// DeleteProject 删除项目。
func (a *API) DeleteProject(ctx context.Context, req gen.DeleteProjectRequestObject) (gen.DeleteProjectResponseObject, error) {
	if err := a.Projects.Delete(ctx, req.Project); err != nil {
		return nil, err
	}
	return gen.DeleteProject204Response{}, nil
}

// ArchiveProject 归档项目。
func (a *API) ArchiveProject(ctx context.Context, req gen.ArchiveProjectRequestObject) (gen.ArchiveProjectResponseObject, error) {
	p, err := a.Projects.ChangeStatus(ctx, req.Project, "archive")
	if err != nil {
		return nil, err
	}
	members, instances, err := a.Projects.Stats(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	return gen.ArchiveProject200JSONResponse(projectDTO(p, "", members, instances)), nil
}

// UnarchiveProject 恢复项目。
func (a *API) UnarchiveProject(ctx context.Context, req gen.UnarchiveProjectRequestObject) (gen.UnarchiveProjectResponseObject, error) {
	p, err := a.Projects.ChangeStatus(ctx, req.Project, "unarchive")
	if err != nil {
		return nil, err
	}
	members, instances, err := a.Projects.Stats(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	return gen.UnarchiveProject200JSONResponse(projectDTO(p, "", members, instances)), nil
}

// ListProjectMembers 返回项目成员。
func (a *API) ListProjectMembers(ctx context.Context, req gen.ListProjectMembersRequestObject) (gen.ListProjectMembersResponseObject, error) {
	userIDs := deref(req.Params.UserId)
	if len(userIDs) > 200 {
		return nil, errs.New(errs.CodeInvalidArgument, "at most 200 user_id values are allowed").WithDetails(map[string]any{"field": "user_id"})
	}
	page, err := a.Projects.ListMembers(ctx, req.Project, deref(req.Params.Q), userIDs, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListProjectMembers200JSONResponse{Items: make([]gen.ProjectMember, 0, len(page.Items))}
	for _, m := range page.Items {
		resp.Items = append(resp.Items, projectMemberDTO(m))
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// AddProjectMember 添加项目成员。
func (a *API) AddProjectMember(ctx context.Context, req gen.AddProjectMemberRequestObject) (gen.AddProjectMemberResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	m, err := a.Projects.AddMember(ctx, req.Project, req.Body.UserId, string(req.Body.Role))
	if err != nil {
		return nil, err
	}
	return gen.AddProjectMember201JSONResponse(projectMemberDTO(*m)), nil
}

// UpdateProjectMember 修改项目内角色。
func (a *API) UpdateProjectMember(ctx context.Context, req gen.UpdateProjectMemberRequestObject) (gen.UpdateProjectMemberResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	if err := a.Projects.UpdateMemberRole(ctx, req.Project, req.User, string(req.Body.Role)); err != nil {
		return nil, err
	}
	return gen.UpdateProjectMember204Response{}, nil
}

// RemoveProjectMember 移出项目。
func (a *API) RemoveProjectMember(ctx context.Context, req gen.RemoveProjectMemberRequestObject) (gen.RemoveProjectMemberResponseObject, error) {
	if err := a.Projects.RemoveMember(ctx, req.Project, req.User); err != nil {
		return nil, err
	}
	return gen.RemoveProjectMember204Response{}, nil
}

func projectMemberDTO(m service.ProjectMember) gen.ProjectMember {
	return gen.ProjectMember{UserId: m.UserID, Email: m.Email, Name: m.Name, Role: gen.ProjectMemberRole(m.Role), AddedAt: m.AddedAt}
}
