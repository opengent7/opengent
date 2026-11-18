package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SAView 是服务账号及其项目范围、Key 统计。时间为 UTC；CreatedBy 为空表示没有记录创建人，LastUsedAt 为 nil 表示 Key 从未使用。
type SAView struct {
	ID          string
	TenantID    string
	Name        string
	Description string
	Role        string
	Scopes      []string
	Status      string
	CreatedBy   string
	ProjectIDs  []string
	KeyCount    int64
	LastUsedAt  *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func newSAView(r sqlc.ListServiceAccountsRow) SAView {
	return SAView{
		ID: r.ID, TenantID: r.TenantID, Name: r.Name, Description: r.Description, Role: r.Role, Scopes: r.Scopes,
		Status: r.Status, CreatedBy: r.CreatedBy.String, ProjectIDs: r.ProjectIds, KeyCount: r.KeyCount,
		LastUsedAt: utcTimePtr(r.LastUsedAt), CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
	}
}
