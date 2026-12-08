package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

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
	ModelGatewayDefaults domain.ModelGatewayDefaultModels
	CreatedAt            time.Time
}

func newProjectView(p sqlc.Project) ProjectView {
	defaults, _ := domain.ParseModelGatewayDefaultModels(p.ModelGatewayDefaults)
	return ProjectView{
		ID: p.ID, TenantID: p.TenantID, Name: p.Name, Slug: p.Slug, Description: p.Description, Status: p.Status,
		DefaultCustomImageID: p.DefaultCustomImageID.String, MemberImageChoice: p.MemberImageChoice,
		StandardImageChoice: p.StandardImageChoice, ModelKeyIssuers: p.ModelKeyIssuers,
		ModelGatewayDefaults: defaults,
		CreatedAt:            p.CreatedAt.Time.UTC(),
	}
}
