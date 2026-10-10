package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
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
	for _, p := range page.Items {
		resp.Items = append(resp.Items, projectDTO(p))
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// GetProject 返回项目详情。
func (a *API) GetProject(ctx context.Context, req gen.GetProjectRequestObject) (gen.GetProjectResponseObject, error) {
	p, err := a.Projects.Get(ctx, req.Project)
	if err != nil {
		return nil, err
	}
	return gen.GetProject200JSONResponse(projectDTO(p)), nil
}

// UpdateProject 修改项目。
func (a *API) UpdateProject(ctx context.Context, req gen.UpdateProjectRequestObject) (gen.UpdateProjectResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	p, err := a.Projects.Update(ctx, req.Project, service.ProjectUpdate{Name: req.Body.Name, Description: req.Body.Description})
	if err != nil {
		return nil, err
	}
	return gen.UpdateProject200JSONResponse(projectDTO(p)), nil
}

func projectDTO(p sqlc.Project) gen.Project {
	return gen.Project{
		Id: p.ID, Slug: p.Slug, Name: p.Name, Description: p.Description,
		Status: gen.ProjectStatus(p.Status), CreatedAt: p.CreatedAt.Time,
	}
}
