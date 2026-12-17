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
	if err := requireHumanSession(ctx); err != nil {
		return BreakGlassGrantView{}, err
	}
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
		// 先无锁预读定位项目与所有者，再按固定顺序加共享锁：memberships(user_id 升序) -> project_members(user_id 升序) -> agent_instances，
		// 既与成员禁用/移除项目的行锁严格串行（防止并发建分享逃逸离职吊销），又杜绝双向互享产生死锁。
		peek, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if _, err := instanceAccess(ctx, q, peek, p); err != nil {
			return err
		}
		if peek.OwnerID != p.UserID {
			return errs.New(errs.CodePermissionDenied, "only the instance owner can share the instance")
		}
		if req.GranteeID == "" || req.GranteeID == p.UserID {
			return invalidArgument("grantee_id", errors.New("share with another member of the project"))
		}
		lockedUsers := []string{p.UserID, req.GranteeID}
		if lockedUsers[0] > lockedUsers[1] {
			lockedUsers[0], lockedUsers[1] = lockedUsers[1], lockedUsers[0]
		}
		members := make(map[string]sqlc.Membership, 2)
		for _, uid := range lockedUsers {
			m, merr := q.GetMembershipForShare(ctx, sqlc.GetMembershipForShareParams{TenantID: sc.TenantID, UserID: uid})
			if errors.Is(merr, pgx.ErrNoRows) {
				continue
			}
			if merr != nil {
				return merr
			}
			members[uid] = m
		}
		projMember := make(map[string]bool, 2)
		for _, uid := range lockedUsers {
			_, perr := q.GetProjectMemberRoleForShare(ctx, sqlc.GetProjectMemberRoleForShareParams{
				TenantID: sc.TenantID, ProjectID: peek.ProjectID, UserID: uid,
			})
			if errors.Is(perr, pgx.ErrNoRows) {
				continue
			}
			if perr != nil {
				return perr
			}
			projMember[uid] = true
		}
		inst, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if inst.OwnerID != p.UserID {
			return errs.New(errs.CodePermissionDenied, "only the instance owner can share the instance")
		}
		ownerMem, ok := members[p.UserID]
		if !ok || ownerMem.Status != "active" || !projMember[p.UserID] {
			return errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
		}
		if err := checkShareGranteeLocked(ctx, q, inst, req.GranteeID, members[req.GranteeID], projMember[req.GranteeID]); err != nil {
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

func checkShareGranteeLocked(ctx context.Context, q *sqlc.Queries, _ sqlc.AgentInstance, granteeID string, m sqlc.Membership, inProject bool) error {
	notMember := invalidArgument("grantee_id", errors.New("the grantee must be an active member of the instance's project"))
	if m.UserID == "" || m.Status != "active" || !inProject {
		return notMember
	}
	u, err := q.GetUser(ctx, granteeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return notMember
	}
	if err != nil {
		return err
	}
	if u.Status != "active" || u.Kind != "human" {
		return notMember
	}
	return nil
}
