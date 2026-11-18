package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ProjectView 是 ProjectService 返回给 HTTP 层的项目。时间为 UTC；没有默认镜像时 DefaultCustomImageID 为空。
type ProjectView struct {
	ID                   string
	TenantID             string
	Name                 string
	Slug                 string
	Description          string
	Status               string
	DefaultCustomImageID string
	MemberImageChoice    bool
	StandardImageChoice  bool
	ModelKeyIssuers      string
	CreatedAt            time.Time
}

func newProjectView(p sqlc.Project) ProjectView {
	return ProjectView{
		ID: p.ID, TenantID: p.TenantID, Name: p.Name, Slug: p.Slug, Description: p.Description, Status: p.Status,
		DefaultCustomImageID: p.DefaultCustomImageID.String, MemberImageChoice: p.MemberImageChoice,
		StandardImageChoice: p.StandardImageChoice, ModelKeyIssuers: p.ModelKeyIssuers,
		CreatedAt: p.CreatedAt.Time.UTC(),
	}
}
