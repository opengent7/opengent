package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// BreakGlassGrantView 是 BreakGlassService 返回给 HTTP 层的受控访问授权或只读分享（AGENTS.md §3.2）。
// 时间为 UTC；可空的时间为 nil，可空的用户 ID 以空字符串表示没有。
type BreakGlassGrantView struct {
	ID                string
	Kind              string
	InstanceID        string
	ProjectID         string
	OwnerID           string
	RequesterID       string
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
