package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 始终先保存回收快照，不受 snapshot_on_reclaim 开关影响。
func (s *InstanceService) Archive(ctx context.Context, instanceID, reason, idempotencyKey string) (*InstanceOp, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 500 {
		return nil, invalidArgument("reason", errors.New("reason is required (at most 500 characters)"))
	}
	if err := validIdempotencyKey(idempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
		Reason     string
	}{instanceID, domain.ActionArchive, reason})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, idempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, "archiveInstance", out)
		}
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionArchive)
		if err != nil {
			return err
		}
		if err := s.requireSnapshots(); err != nil {
			return err
		}
		policy, err := instanceLifecycle(ctx, q, inst)
		if err != nil {
			return err
		}
		op, inst, snapID, err := startReclaim(ctx, q, tx, s.queue, inst, true, policy.ArchiveRetentionDays,
			lifecycle.Actor{UserID: p.UserID}, p.UserID, s.clock.Now().UTC())
		if err != nil {
			return err
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "archiveInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{
				"operation_id": op.ID, "snapshot_id": snapID, "reason": reason, "from_state": op.ResumeState,
				"archive_retention_days": policy.ArchiveRetentionDays,
			},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("archive instance %s: %w", instanceID, instanceErr(err))
	}
	return out, nil
}

func (s *InstanceService) Transfer(ctx context.Context, instanceID, ownerID string) (InstanceView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return InstanceView{}, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return InstanceView{}, err
	}
	if strings.TrimSpace(ownerID) == "" {
		return InstanceView{}, invalidArgument("owner_id", errors.New("owner_id is required"))
	}
	var (
		out          sqlc.AgentInstance
		deniedReason string
		deniedInstID string
		deniedFrom   string
	)
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionTransfer)
		if err != nil {
			return err
		}
		if err := authz.CanTenant(p, authz.MemberManage); err != nil {
			return err
		}
		if ownerID == inst.OwnerID {
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "transferInstance", ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"owner_id": ownerID, "noop": true},
			}); err != nil {
				return err
			}
			out = inst
			return nil
		}
		// AUTHZ-03: 管理员不可将他人实例转给自己，也不可在原所有者仍为项目活跃成员时单方面强制转移（防借傀儡账号绕过成员私有性与 Break-glass）。
		if ownerID == p.UserID {
			deniedReason, deniedInstID, deniedFrom = "self_transfer_forbidden", inst.ID, inst.OwnerID
			return errs.New(errs.CodePermissionDenied, "cannot transfer another member's instance to yourself; use Break-glass for temporary access").
				WithDetails(map[string]any{"reason": "self_transfer_forbidden"})
		}
		if p.UserID != inst.OwnerID {
			curOwnerActive := false
			if curMem, merr := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: inst.TenantID, UserID: inst.OwnerID}); merr == nil && curMem.Status == "active" {
				if _, perr := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
					TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: inst.OwnerID,
				}); perr == nil {
					curOwnerActive = true
				} else if !errors.Is(perr, pgx.ErrNoRows) {
					return perr
				}
			} else if merr != nil && !errors.Is(merr, pgx.ErrNoRows) {
				return merr
			}
			if curOwnerActive {
				deniedReason, deniedInstID, deniedFrom = "active_owner_transfer_forbidden", inst.ID, inst.OwnerID
				return errs.New(errs.CodePermissionDenied, "cannot transfer an instance owned by an active project member; offboard the owner first or use Break-glass for temporary access").
					WithDetails(map[string]any{"reason": "active_owner_transfer_forbidden"})
			}
		}
		if _, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: ownerID}); err != nil {
			return notFoundOr(err, "project member")
		}
		m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: inst.TenantID, UserID: ownerID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && m.Status != "active") || ids.IsServiceAccount(ownerID) {
			return errs.NotFound("project member")
		}
		if err != nil {
			return err
		}
		if err := q.LockTenantInstances(ctx, inst.TenantID); err != nil {
			return err
		}
		project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		if err != nil {
			return err
		}
		limits, err := loadLimits(ctx, q, project, ownerID)
		if err != nil {
			return err
		}
		if err := q.DeleteInstanceUserSecretBindings(ctx, sqlc.DeleteInstanceUserSecretBindingsParams{
			TenantID: inst.TenantID, InstanceID: inst.ID, OwnerID: inst.OwnerID,
		}); err != nil {
			return err
		}
		out, err = q.TransferInstance(ctx, sqlc.TransferInstanceParams{TenantID: inst.TenantID, ID: inst.ID, OwnerID: ownerID})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "the new owner already has an instance with this name in the project").
				WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		// 同一事务转移快照索引和全部 pack 的计费所有者，GC 待删除的 pack 也仍占用存储。
		if err := q.TransferInstanceSnapshots(ctx, sqlc.TransferInstanceSnapshotsParams{TenantID: inst.TenantID, InstanceID: inst.ID, OwnerID: ownerID}); err != nil {
			return err
		}
		// 校验转移后新所有者的成员级实例数与存储配额（转移仅允许非运行态，不校验运行配额）。
		u, err := instanceUsage(ctx, q, inst.TenantID, inst.ProjectID, ownerID)
		if err != nil {
			return err
		}
		if limits.member.Instances != nil && domain.InstanceState(inst.State).CountsAsInstance() && u.Member.Instances > *limits.member.Instances {
			qe := &domain.QuotaExceededError{Scope: "member", Quota: "instances", Limit: *limits.member.Instances}
			return errs.New(errs.CodeQuotaExceeded, qe.Error()).
				WithDetails(map[string]any{"scope": qe.Scope, "quota": qe.Quota, "limit": qe.Limit})
		}
		if limits.member.StorageGiB != nil && domain.ImageStorageExceeded(u.Member.DiskBytes, 0, limits.member.StorageGiB) {
			qe := &domain.QuotaExceededError{Scope: "member", Quota: "storage_gib", Limit: *limits.member.StorageGiB}
			return errs.New(errs.CodeQuotaExceeded, qe.Error()).
				WithDetails(map[string]any{"scope": qe.Scope, "quota": qe.Quota, "limit": qe.Limit})
		}
		// 同事务吊销该实例上所有待审批或生效中的受控访问与只读分享授权。
		now := ts(s.clock.Now())
		revokedGrants := 0
		for _, status := range []string{domain.BreakGlassPending, domain.BreakGlassActive} {
			for {
				grants, err := q.ListBreakGlassGrants(ctx, sqlc.ListBreakGlassGrantsParams{
					TenantID: inst.TenantID, All: true, InstanceID: text(inst.ID), Status: text(status), PageLimit: 100,
				})
				if err != nil {
					return err
				}
				if len(grants) == 0 {
					break
				}
				revokedInBatch := 0
				for _, g := range grants {
					if _, err := q.RevokeBreakGlassGrant(ctx, sqlc.RevokeBreakGlassGrantParams{
						Now: now, RevokedBy: text(p.UserID), TenantID: inst.TenantID, ID: g.ID,
					}); err != nil {
						if errors.Is(err, pgx.ErrNoRows) {
							continue
						}
						return err
					}
					revokedGrants++
					revokedInBatch++
				}
				if len(grants) < 100 || revokedInBatch == 0 {
					break
				}
			}
		}
		params := map[string]any{"from_owner_id": inst.OwnerID, "to_owner_id": ownerID}
		if revokedGrants > 0 {
			params["grants_revoked"] = revokedGrants
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "transferInstance", ResourceType: "instance", ResourceID: inst.ID, Params: params,
		})
	})
	if err != nil {
		if deniedReason != "" && s.audit != nil {
			_ = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
				return s.audit.Record(ctx, q, audit.Entry{
					Action: "transferInstance", ResourceType: "instance", ResourceID: deniedInstID,
					Result: audit.ResultFailure,
					Params: map[string]any{"from_owner_id": deniedFrom, "to_owner_id": ownerID, "reason": deniedReason},
				})
			})
		}
		return InstanceView{}, fmt.Errorf("transfer instance %s: %w", instanceID, instanceErr(err))
	}
	return newInstanceView(out), nil
}
