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
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const SnapshotReclaim = "reclaim"

const (
	reclaimBatch        = 500
	minReclaimRecent    = time.Hour
	reclaimCheckTimeout = 30 * time.Second
)

type ReclaimService struct {
	store        Store
	queue        *lifecycle.Queue
	notifier     *notify.Notifier
	audit        *audit.Recorder
	logger       *slog.Logger
	snapshots    bool
	snapshot     *SnapshotService
	checkTimeout time.Duration
}

func (s *ReclaimService) effectiveCheckTimeout() time.Duration {
	if s.checkTimeout > 0 {
		return s.checkTimeout
	}
	return reclaimCheckTimeout
}

func NewReclaimService(s Store, q *lifecycle.Queue, n *notify.Notifier, rec *audit.Recorder, logger *slog.Logger) *ReclaimService {
	return &ReclaimService{store: s, queue: q, notifier: n, audit: rec, logger: logger}
}

func (s *ReclaimService) EnableSnapshots(snap *SnapshotService) { s.snapshots, s.snapshot = true, snap }

func (s *ReclaimService) SweepReclaim(ctx context.Context, now time.Time) error {
	if err := s.expireArchives(ctx, now); err != nil {
		s.logger.WarnContext(ctx, "expire archived instances", "error", err)
	}
	cache := newSweepLifecycleCache(s.store)
	arg := sqlc.ListReclaimCandidatesParams{Cutoff: ts(now.Add(-minReclaimRecent)), MaxRows: reclaimBatch}
	for {
		pageArg := arg
		var candidates []sqlc.AgentInstance
		err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			listed, err := q.ListReclaimCandidates(ctx, pageArg)
			if err != nil {
				return err
			}
			candidates = listed
			return nil
		})
		if err != nil {
			return fmt.Errorf("list reclaim candidates: %w", err)
		}
		var g errgroup.Group
		g.SetLimit(sweeperConcurrency)
		for _, inst := range candidates {
			if ctx.Err() != nil {
				break
			}
			g.Go(func() error {
				ictx, cancel := context.WithTimeout(ctx, s.effectiveCheckTimeout())
				defer cancel()
				if err := s.checkWithCache(ictx, inst, now, cache); err != nil {
					s.logger.WarnContext(ctx, "reclaim check failed", "instance_id", inst.ID, "tenant_id", inst.TenantID, "error", err)
				}
				return nil
			})
		}
		_ = g.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(candidates) < reclaimBatch {
			return nil
		}
		arg.AfterID = text(candidates[len(candidates)-1].ID)
	}
}

func reclaimSinceValues(lastActiveAt, createdAt pgtype.Timestamptz) time.Time {
	var last *time.Time
	if lastActiveAt.Valid {
		t := lastActiveAt.Time
		last = &t
	}
	return domain.ReclaimSince(last, createdAt.Time)
}

func reclaimSince(inst sqlc.AgentInstance) time.Time {
	return reclaimSinceValues(inst.LastActiveAt, inst.CreatedAt)
}

func reclaimNotice(inst sqlc.AgentInstance) domain.ReclaimNotice {
	if !inst.ReclaimNoticeRef.Valid || !inst.ReclaimNoticeAt.Valid || !inst.ReclaimNoticeDay.Valid {
		return domain.ReclaimNotice{}
	}
	return domain.ReclaimNotice{
		Ref: inst.ReclaimNoticeRef.Time.UTC(), Day: int64(inst.ReclaimNoticeDay.Int32), At: inst.ReclaimNoticeAt.Time.UTC(), Set: true,
	}
}

func reclaimAtValues(state string, pinned bool, lastActiveAt, createdAt pgtype.Timestamptz, policy domain.Lifecycle) *time.Time {
	if pinned || (state != string(domain.StateHibernated) && state != string(domain.StateStopped)) {
		return nil
	}
	at := reclaimSinceValues(lastActiveAt, createdAt).Add(time.Duration(policy.ReclaimAfterDays) * 24 * time.Hour)
	return &at
}

func ReclaimAt(inst sqlc.AgentInstance, policy domain.Lifecycle) *time.Time {
	return reclaimAtValues(inst.State, inst.Pinned, inst.LastActiveAt, inst.CreatedAt, policy)
}

func (s *ReclaimService) check(ctx context.Context, inst sqlc.AgentInstance, now time.Time) error {
	return s.checkWithCache(ctx, inst, now, nil)
}

func (s *ReclaimService) checkWithCache(ctx context.Context, inst sqlc.AgentInstance, now time.Time, cache *sweepLifecycleCache) error {
	if cache != nil {
		if inst.Pinned || (inst.State != string(domain.StateHibernated) && inst.State != string(domain.StateStopped)) {
			return nil
		}
		cachedPolicy, err := cache.forInstance(ctx, inst)
		if err != nil {
			return err
		}
		if step, _ := domain.PlanReclaim(reclaimSince(inst), cachedPolicy, reclaimNotice(inst), now); step == domain.ReclaimNone {
			return nil
		}
	}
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

func (s *ReclaimService) expireArchives(ctx context.Context, now time.Time) error {
	nowTS := ts(now)
	var rows []sqlc.AgentInstance
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		listed, err := q.ListExpiredArchives(ctx, nowTS)
		if err != nil {
			return err
		}
		rows = listed
		return nil
	}); err != nil {
		return fmt.Errorf("list expired archives: %w", err)
	}
	var g errgroup.Group
	g.SetLimit(sweeperConcurrency)
	for _, inst := range rows {
		if ctx.Err() != nil {
			break
		}
		g.Go(func() error {
			ectx, cancel := context.WithTimeout(ctx, s.effectiveCheckTimeout())
			defer cancel()
			if inst.State == string(domain.StateArchived) {
				purged, err := s.purgeArchive(ectx, inst)
				if err != nil {
					s.logger.WarnContext(ctx, "purge expired archive", "instance_id", inst.ID, "error", err)
					return nil
				}
				if !purged {
					return nil
				}
			}
			if inst.ArchiveSnapshotID.Valid && s.snapshot != nil {
				if err := s.snapshot.RemoveSystem(ectx, inst.TenantID, inst.ArchiveSnapshotID.String, "archive_expired"); err != nil {
					s.logger.WarnContext(ctx, "delete reclaim snapshot", "instance_id", inst.ID, "snapshot_id", inst.ArchiveSnapshotID.String, "error", err)
				}
			}
			return nil
		})
	}
	_ = g.Wait()
	return ctx.Err()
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
		if cur.ArchiveSnapshotID != inst.ArchiveSnapshotID {
			return nil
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
