package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 仅实例所有者可建（免审批只读）；管理员不得代建，须走受控访问。
func (s *BreakGlassService) CreateShare(ctx context.Context, instanceID string, req domain.ShareRequest) (BreakGlassGrantView, error) {
	req, err := req.Normalize()
	if err != nil {
		field := "note"
		if errors.Is(err, domain.ErrShareDuration) {
			field = "duration_minutes"
		}
		return BreakGlassGrantView{}, invalidArgument(field, err)
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return BreakGlassGrantView{}, err
	}
	var (
		out    sqlc.BreakGlassGrant
		view   BreakGlassGrantView
		notice *pendingNotice
	)
	now := s.clock.Now()
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		if inst.OwnerID != p.UserID {
			return errs.New(errs.CodePermissionDenied, "only the instance owner can share the instance")
		}
		if req.GranteeID == "" || req.GranteeID == p.UserID {
			return invalidArgument("grantee_id", errors.New("share with another member of the project"))
		}
		if err := checkShareGrantee(ctx, q, inst, req.GranteeID); err != nil {
			return err
		}
		status, _, activated, expires := domain.BreakGlassStart(domain.BreakGlassNotify, req.DurationMinutes, now)
		out, err = q.CreateBreakGlassGrant(ctx, sqlc.CreateBreakGlassGrantParams{
			ID: ids.New(ids.BreakGlassGrant), TenantID: sc.TenantID, ProjectID: inst.ProjectID, InstanceID: inst.ID,
			OwnerID: inst.OwnerID, RequesterID: req.GranteeID, Reason: req.Note, DurationMinutes: int32(req.DurationMinutes), //nolint:gosec // 15–10080
			IncludeFilesystem: req.IncludeFilesystem, ApprovalMode: domain.BreakGlassNotify, Status: status,
			ActivatedAt: timePtrTS(activated), ExpiresAt: timePtrTS(expires), Kind: domain.GrantKindShare,
		})
		if err != nil {
			return conflictOr(err, "the member already has an active grant on this instance")
		}
		if notice, err = s.notifyUser(ctx, q, out, inst, req.GranteeID, "share_granted", now); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createInstanceShare", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{
				"grant_id": out.ID, "grantee_id": req.GranteeID, "duration_minutes": req.DurationMinutes,
				"include_filesystem": req.IncludeFilesystem,
			},
		}); err != nil {
			return err
		}
		view = enrichBreakGlassView(ctx, q, sc.TenantID, newBreakGlassGrantView(out))
		return nil
	})
	if err != nil {
		return BreakGlassGrantView{}, fmt.Errorf("share %s: %w", instanceID, err)
	}
	s.sendMail(ctx, notice)
	return view, nil
}

func checkShareGrantee(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, granteeID string) error {
	notMember := invalidArgument("grantee_id", errors.New("the grantee must be an active member of the instance's project"))
	m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: inst.TenantID, UserID: granteeID})
	if errors.Is(err, pgx.ErrNoRows) {
		return notMember
	}
	if err != nil {
		return err
	}
	if m.Status != "active" {
		return notMember
	}
	if u, err := q.GetUser(ctx, granteeID); err != nil {
		return err
	} else if u.Status != "active" || u.Kind != "human" {
		return notMember
	}
	roles, err := q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: inst.TenantID, UserID: granteeID})
	if err != nil {
		return err
	}
	for _, r := range roles {
		if r.ProjectID == inst.ProjectID {
			return nil
		}
	}
	return notMember
}
