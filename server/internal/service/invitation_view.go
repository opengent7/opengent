package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// InvitationView 是 MemberService 返回给 HTTP 层的邀请。不包含令牌哈希（令牌只在发邀请邮件时出现在内存中）。时间为 UTC。
type InvitationView struct {
	ID         string
	Email      string
	Role       string
	ProjectIDs []string
	ExpiresAt  time.Time
	CreatedAt  time.Time
}

func newInvitationView(inv sqlc.TenantInvitation) InvitationView {
	return InvitationView{
		ID: inv.ID, Email: inv.Email, Role: inv.Role, ProjectIDs: inv.ProjectIds,
		ExpiresAt: inv.ExpiresAt.Time.UTC(), CreatedAt: inv.CreatedAt.Time.UTC(),
	}
}
