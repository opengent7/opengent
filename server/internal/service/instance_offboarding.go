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

// Archive 由管理员立即回收实例（需求文档 §5.3.5 成员离职后的"归档"；M4 O1）：总是先保存回收快照（不受
// snapshot_on_reclaim 影响），保留期按生效策略。原因写入审计。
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

// Transfer 把实例转给同一项目的其他成员（需求文档 §5.3.5；M4 O2），只有租户管理员可以操作。原所有者立即失去访问
// （Gateway 按所有者授权），实例中的 T3 会话在下次启动前清除，原所有者的个人密钥绑定解除，快照随实例转移。
func (s *InstanceService) Transfer(ctx context.Context, instanceID, ownerID string) (InstanceView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return InstanceView{}, err
	}
	if strings.TrimSpace(ownerID) == "" {
		return InstanceView{}, invalidArgument("owner_id", errors.New("owner_id is required"))
	}
	var out sqlc.AgentInstance
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionTransfer)
		if err != nil {
			return err
		}
		if err := authz.CanTenant(p, authz.MemberManage); err != nil {
			return err
		}
		if ownerID == inst.OwnerID {
			out = inst
			return nil
		}
		// 新所有者必须是该项目的成员，且账号在租户中未停用。
		if _, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: ownerID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("project member")
			}
			return err
		}
		m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: inst.TenantID, UserID: ownerID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && m.Status != "active") || ids.IsServiceAccount(ownerID) {
			return errs.NotFound("project member")
		}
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
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "transferInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"from_owner_id": inst.OwnerID, "to_owner_id": ownerID},
		})
	})
	if err != nil {
		return InstanceView{}, fmt.Errorf("transfer instance %s: %w", instanceID, instanceErr(err))
	}
	return newInstanceView(out), nil
}
