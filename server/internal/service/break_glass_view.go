package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type BreakGlassGrantView struct {
	ID                string
	Kind              string
	InstanceID        string
	InstanceName      string
	ProjectID         string
	ProjectName       string
	OwnerID           string
	RequesterID       string
	RequesterName     string
	RequesterEmail    string
	Reason            string
	DurationMinutes   int32
	IncludeFilesystem bool
	ApprovalMode      string
	Status            string
	ApprovalDeadline  *time.Time
	ActivatedAt       *time.Time
	ExpiresAt         *time.Time
	DecidedAt         *time.Time
	DecidedBy         string
	RevokedAt         *time.Time
	RevokedBy         string
	CreatedAt         time.Time
}

func newBreakGlassGrantView(g sqlc.BreakGlassGrant) BreakGlassGrantView {
	return BreakGlassGrantView{
		ID: g.ID, Kind: g.Kind, InstanceID: g.InstanceID, ProjectID: g.ProjectID, OwnerID: g.OwnerID, RequesterID: g.RequesterID,
		Reason: g.Reason, DurationMinutes: g.DurationMinutes, IncludeFilesystem: g.IncludeFilesystem,
		ApprovalMode: g.ApprovalMode, Status: g.Status,
		ApprovalDeadline: utcTimePtr(g.ApprovalDeadline), ActivatedAt: utcTimePtr(g.ActivatedAt), ExpiresAt: utcTimePtr(g.ExpiresAt),
		DecidedAt: utcTimePtr(g.DecidedAt), DecidedBy: g.DecidedBy.String, RevokedAt: utcTimePtr(g.RevokedAt),
		RevokedBy: g.RevokedBy.String, CreatedAt: g.CreatedAt.Time.UTC(),
	}
}
