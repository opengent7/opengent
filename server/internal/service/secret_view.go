package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SecretView 是 SecretService 返回给 HTTP 层的密钥元数据。只写不读：不包含密文，值只以末 4 位给出。
// 时间为 UTC；没有创建者时 CreatedBy 为空。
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
