package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SnapshotReclaim 是回收前快照的类型（需求文档 §5.3.4）。
const SnapshotReclaim = "reclaim"

// reclaimBatch 是候选分页大小。
const reclaimBatch = 500

// minReclaimRecent：最近这段时间内活跃过的实例不可能到达提醒或回收时间，预筛时跳过（只是为了少读行）。
const minReclaimRecent = time.Hour

// ReclaimService 对长期未用的实例发提醒并发起回收（需求文档 §5.3.4；M4 R1）。回收本身（快照、删除、归档）由生命周期
// 控制器执行。
type ReclaimService struct {
	store     Store
	queue     *lifecycle.Queue
	notifier  *notify.Notifier
	audit     *audit.Recorder
	logger    *slog.Logger
	snapshots bool
	snapshot  *SnapshotService
}

// NewReclaimService 创建 ReclaimService。notifier 为 nil 时不发提醒（到期仍回收，见 PlanReclaim 的提醒规则）。
func NewReclaimService(s Store, q *lifecycle.Queue, n *notify.Notifier, rec *audit.Recorder, logger *slog.Logger) *ReclaimService {
	return &ReclaimService{store: s, queue: q, notifier: n, audit: rec, logger: logger}
}

// EnableSnapshots 表示平台配置了对象存储与主密钥，可以做回收前快照；snap 用于在归档到期、实例清除后删除回收快照。
func (s *ReclaimService) EnableSnapshots(snap *SnapshotService) { s.snapshots, s.snapshot = true, snap }

// SweepReclaim 检查一次：先清除保留期已过的归档，再对休眠或停止、未钉住的实例按生效策略发提醒或开始回收。单个实例的
// 失败只记录日志。
func (s *ReclaimService) SweepReclaim(ctx context.Context, now time.Time) error {
	if err := s.expireArchives(ctx, now); err != nil {
		s.logger.WarnContext(ctx, "expire archived instances", "error", err)
	}
	// 提醒在到期前 reclaim_notice_days 天发出，可能早于 reclaim_after 的下限：预筛只排除最近一小时内活跃过的实例
	// （提醒天数不会超过回收天数），其余由策略判定。
	arg := sqlc.ListReclaimCandidatesParams{Cutoff: ts(now.Add(-minReclaimRecent)), MaxRows: reclaimBatch}
	for {
		var candidates []sqlc.AgentInstance
		err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			candidates, err = q.ListReclaimCandidates(ctx, arg)
			return err
		})
		if err != nil {
			return fmt.Errorf("list reclaim candidates: %w", err)
		}
		for _, inst := range candidates {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.check(ctx, inst, now); err != nil {
				s.logger.WarnContext(ctx, "reclaim check failed", "instance_id", inst.ID, "tenant_id", inst.TenantID, "error", err)
			}
		}
		if len(candidates) < reclaimBatch {
			return nil
		}
		arg.AfterID = text(candidates[len(candidates)-1].ID)
	}
}

func reclaimSince(inst sqlc.AgentInstance) time.Time {
	var last *time.Time
	if inst.LastActiveAt.Valid {
		t := inst.LastActiveAt.Time
		last = &t
	}
	return domain.ReclaimSince(last, inst.CreatedAt.Time)
}

func reclaimNotice(inst sqlc.AgentInstance) domain.ReclaimNotice {
	if !inst.ReclaimNoticeRef.Valid || !inst.ReclaimNoticeAt.Valid || !inst.ReclaimNoticeDay.Valid {
		return domain.ReclaimNotice{}
	}
	return domain.ReclaimNotice{
		Ref: inst.ReclaimNoticeRef.Time.UTC(), Day: int64(inst.ReclaimNoticeDay.Int32), At: inst.ReclaimNoticeAt.Time.UTC(), Set: true,
	}
}

// ReclaimAt 返回按生效策略计算的基础回收时间（实例不在休眠或停止、或被钉住时返回 nil）。
// 此值不包含提醒宽限期；实际回收由 PlanReclaim 判定，提醒晚发时可能晚于此时间。
func ReclaimAt(inst sqlc.AgentInstance, policy domain.Lifecycle) *time.Time {
	if inst.Pinned || (inst.State != string(domain.StateHibernated) && inst.State != string(domain.StateStopped)) {
		return nil
	}
	at := reclaimSince(inst).Add(time.Duration(policy.ReclaimAfterDays) * 24 * time.Hour)
	return &at
}

func (s *ReclaimService) check(ctx context.Context, inst sqlc.AgentInstance, now time.Time) error {
	scope := store.Scope{TenantID: inst.TenantID}
	var mail *pendingMail
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.Pinned || (cur.State != string(domain.StateHibernated) && cur.State != string(domain.StateStopped)) {
			return nil
		}
		policy, err := instanceLifecycle(ctx, q, cur)
		if err != nil {
			return err
		}
		since := reclaimSince(cur)
		step, day := domain.PlanReclaim(since, policy, reclaimNotice(cur), now)
		switch step {
		case domain.ReclaimNotify:
			if mail, err = s.notify(ctx, q, cur, policy, since, day, now); err != nil {
				return err
			}
			return q.SetReclaimNotice(ctx, sqlc.SetReclaimNoticeParams{
				TenantID: cur.TenantID, ID: cur.ID, Ref: ts(since), At: ts(now),
				Day: pgtype.Int4{Int32: int32(min(day, 1<<30)), Valid: true}, //nolint:gosec // 已限制范围
			})
		case domain.ReclaimNow:
			return s.begin(ctx, q, tx, cur, policy, now)
		}
		return nil
	})
	if err == nil && mail != nil {
		if merr := s.notifier.SendTemplate(ctx, mail.to, mail.locale, mail.key, mail.data); merr != nil {
			s.logger.DebugContext(ctx, "reclaim notice mail not sent", "instance_id", inst.ID, "error", merr)
		}
	}
	return err
}

// notify 给所有者写站内信，返回提交后要发送的邮件。
func (s *ReclaimService) notify(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, policy domain.Lifecycle,
	since time.Time, day int64, now time.Time,
) (*pendingMail, error) {
	if s.notifier == nil {
		return nil, nil
	}
	owner, err := q.GetUser(ctx, inst.OwnerID)
	if err != nil {
		return nil, err
	}
	// 回收不早于到期时间，也不早于本次提醒后 day 天（PlanReclaim 的提醒规则）。
	at := since.Add(time.Duration(policy.ReclaimAfterDays) * 24 * time.Hour)
	if earliest := now.Add(time.Duration(day) * 24 * time.Hour); earliest.After(at) {
		at = earliest
	}
	locale := i18n.Resolve(owner.Locale.String)
	data := map[string]any{
		"Instance": inst.Name, "Days": day, "ReclaimAt": at.UTC().Format("2006-01-02 15:04 UTC"),
		"Snapshot": policy.SnapshotOnReclaim, "RetentionDays": policy.ArchiveRetentionDays, "URL": s.notifier.Link("/"),
	}
	title, body, err := s.notifier.Render("instance_reclaim_notice", locale, data)
	if err != nil {
		return nil, err
	}
	ref, err := json.Marshal(map[string]string{"instance_id": inst.ID})
	if err != nil {
		return nil, err
	}
	if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
		ID: ids.New(ids.Notification), UserID: owner.ID, TenantID: text(inst.TenantID), Type: "instance.reclaim.notice",
		Title: title, Body: body, Data: ref, CreatedAt: ts(now),
	}); err != nil {
		return nil, err
	}
	return &pendingMail{to: owner.Email, locale: locale, key: "instance_reclaim_notice", data: data}, nil
}

// begin 在同一事务中开始回收操作：策略要求快照时登记回收快照（平台没有对象存储时不回收，避免在没有快照的情况下删除数据）。
func (s *ReclaimService) begin(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, policy domain.Lifecycle, now time.Time) error {
	if policy.SnapshotOnReclaim && !s.snapshots {
		s.logger.WarnContext(ctx, "reclaim skipped: the policy requires a snapshot but object storage is not configured", "instance_id", inst.ID)
		return nil
	}
	op, inst, snapID, err := startReclaim(ctx, q, tx, s.queue, inst, policy.SnapshotOnReclaim, policy.ArchiveRetentionDays,
		lifecycle.Actor{System: true}, "", now)
	if errors.Is(err, domain.ErrOperationInProgress) {
		return nil
	}
	if err != nil {
		return err
	}
	resume := op.ResumeState
	s.logger.InfoContext(ctx, "reclaiming unused instance", "instance_id", inst.ID, "operation_id", op.ID, "snapshot_id", snapID)
	return s.audit.Record(ctx, q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system",
		Action: "reclaimInstance", ResourceType: "instance", ResourceID: inst.ID,
		Params: map[string]any{
			"operation_id": op.ID, "snapshot_id": snapID, "from_state": resume,
			"reclaim_after_days": policy.ReclaimAfterDays, "archive_retention_days": policy.ArchiveRetentionDays,
		},
	})
}

// expireArchives 清除保留期已过的归档实例，并删除已清除实例留下的回收快照（M4 R4）。对象存储暂时不可用时快照保留为
// deleting，下次检查重试。
func (s *ReclaimService) expireArchives(ctx context.Context, now time.Time) error {
	var rows []sqlc.AgentInstance
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListExpiredArchives(ctx, ts(now))
		return err
	}); err != nil {
		return fmt.Errorf("list expired archives: %w", err)
	}
	for _, inst := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if inst.State == string(domain.StateArchived) {
			purged, err := s.purgeArchive(ctx, inst)
			if err != nil {
				s.logger.WarnContext(ctx, "purge expired archive", "instance_id", inst.ID, "error", err)
				continue
			}
			if !purged {
				continue // 候选查询后已恢复或延长保留期；旧的快照 ID 不能再用于删除。
			}
		}
		if inst.ArchiveSnapshotID.Valid && s.snapshot != nil {
			if err := s.snapshot.RemoveSystem(ctx, inst.TenantID, inst.ArchiveSnapshotID.String, "archive_expired"); err != nil {
				s.logger.WarnContext(ctx, "delete reclaim snapshot", "instance_id", inst.ID, "snapshot_id", inst.ArchiveSnapshotID.String, "error", err)
			}
		}
	}
	return nil
}

func (s *ReclaimService) purgeArchive(ctx context.Context, inst sqlc.AgentInstance) (bool, error) {
	purged := false
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.State == string(domain.StatePurged) {
			purged = true
			return nil
		}
		if cur.State != string(domain.StateArchived) || !cur.ArchiveExpiresAt.Valid || cur.ArchiveExpiresAt.Time.After(inst.ArchiveExpiresAt.Time) {
			return nil
		}
		if _, _, err := lifecycle.Complete(ctx, q, cur, lifecycle.OpPurge, domain.StatePurged, lifecycle.Actor{System: true}, ""); err != nil {
			return err
		}
		purged = true
		s.logger.InfoContext(ctx, "archived instance expired", "instance_id", inst.ID)
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system",
			Action: "purgeInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"reason": "archive_expired", "snapshot_id": cur.ArchiveSnapshotID.String},
		})
	})
	return purged && err == nil, err
}

// startReclaim 在调用方的事务中开始回收操作（自动回收与管理员归档共用）：snapshot 为 true 时登记回收快照并按保留天数
// 写入归档截止时间。
func startReclaim(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *lifecycle.Queue, inst sqlc.AgentInstance, snapshot bool,
	retentionDays int64, actor lifecycle.Actor, userID string, now time.Time,
) (sqlc.Operation, sqlc.AgentInstance, string, error) {
	resume := inst.State
	op, inst, err := lifecycle.Begin(ctx, q, tx, queue, inst, lifecycle.OpReclaim, domain.StateReclaiming, actor, "")
	if err != nil {
		return op, inst, "", err
	}
	var snapID string
	expires := pgtype.Timestamptz{}
	if snapshot {
		snap, err := newSnapshot(ctx, q, inst, SnapshotReclaim, op.ID, userID)
		if err != nil {
			return op, inst, "", err
		}
		snapID = snap.ID
		// 保留期从回收开始起算（回收本身只需几分钟）；不快照时没有归档。
		expires = ts(now.Add(time.Duration(retentionDays) * 24 * time.Hour))
	}
	if err := q.SetArchiveExpiry(ctx, sqlc.SetArchiveExpiryParams{TenantID: inst.TenantID, ID: inst.ID, ExpiresAt: expires}); err != nil {
		return op, inst, "", err
	}
	op, err = q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
		TenantID: op.TenantID, ID: op.ID, SnapshotID: optText(snapID), ResumeState: resume,
	})
	return op, inst, snapID, err
}
