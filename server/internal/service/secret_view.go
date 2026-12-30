package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type SecretView struct {
	ID                string
	Scope             string
	ProjectID         string
	OwnerID           string
	Name              string
	Type              string
	EnvName           string
	FileName          string
	Description       string
	Last4             string
	AllowedProjectIDs []string
	CreatedBy         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

func newSecretView(s sqlc.Secret) SecretView {
	return SecretView{
		ID: s.ID, Scope: s.Scope, ProjectID: s.ProjectID, OwnerID: s.OwnerID, Name: s.Name, Type: s.Type,
		EnvName: s.EnvName, FileName: s.FileName, Description: s.Description, Last4: s.Last4,
		AllowedProjectIDs: s.AllowedProjectIds, CreatedBy: s.CreatedBy.String,
		CreatedAt: s.CreatedAt.Time.UTC(), UpdatedAt: s.UpdatedAt.Time.UTC(),
	}
}

func newSecretBindingView(s sqlc.ListInstanceSecretBindingViewsRow) SecretView {
	return SecretView{
		ID: s.ID, Scope: s.Scope, ProjectID: s.ProjectID, OwnerID: s.OwnerID, Name: s.Name, Type: s.Type,
		EnvName: s.EnvName, FileName: s.FileName, Description: s.Description, Last4: s.Last4,
		AllowedProjectIDs: s.AllowedProjectIds, CreatedBy: s.CreatedBy.String,
		CreatedAt: s.CreatedAt.Time.UTC(), UpdatedAt: s.UpdatedAt.Time.UTC(),
	}
}
