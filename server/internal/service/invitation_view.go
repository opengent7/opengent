package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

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
