package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const SnapshotScheduled = "scheduled"

const (
	scheduledSnapshotBatch = 200
	snapshotCheckTimeout   = 30 * time.Second
)

type SnapshotScheduleService struct {
	store        Store
	queue        *lifecycle.Queue
	snapshots    *SnapshotService
	activity     ActivityReader
	drainer      IdleDrainer
	audit        *audit.Recorder
	logger       *slog.Logger
	checkTimeout time.Duration
}

func (s *SnapshotScheduleService) effectiveCheckTimeout() time.Duration {
	if s.checkTimeout > 0 {
		return s.checkTimeout
	}
	return snapshotCheckTimeout
}

func NewSnapshotScheduleService(s Store, q *lifecycle.Queue, snapshots *SnapshotService, rec *audit.Recorder, logger *slog.Logger) *SnapshotScheduleService {
	return &SnapshotScheduleService{store: s, queue: q, snapshots: snapshots, audit: rec, logger: logger}
}

func (s *SnapshotScheduleService) SetActivity(a ActivityReader) { s.activity = a }

func (s *SnapshotScheduleService) SetIdleDrainer(d IdleDrainer) { s.drainer = d }

type snapshotStatsKey struct {
	tenantID   string
	instanceID string
}

type snapshotInstanceStats struct {
	lastCompletedAt pgtype.Timestamptz
	scheduledCount  int64
}

type enabledSnapshotCandidate struct {
	inst   sqlc.AgentInstance
	policy domain.Lifecycle
}

func (s *SnapshotScheduleService) loadBatchSnapshotStats(
	ctx context.Context,
	candidates []enabledSnapshotCandidate,
) (map[snapshotStatsKey]snapshotInstanceStats, bool, error) {
	if len(candidates) == 0 {
		return nil, true, nil
	}
	tenantIDs := make([]string, len(candidates))
	instanceIDs := make([]string, len(candidates))
	for i, c := range candidates {
		tenantIDs[i] = c.inst.TenantID
		instanceIDs[i] = c.inst.ID
	}
	stats := make(map[snapshotStatsKey]snapshotInstanceStats, len(candidates))
	supported := false
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if tx == nil {
			return nil
		}
		supported = true
		rows, qerr := tx.Query(ctx, `
SELECT tenant_id, instance_id,
       max(completed_at)::timestamptz,
       count(*) FILTER (WHERE type = 'scheduled')::bigint
FROM snapshots
WHERE status = 'available'
  AND (tenant_id, instance_id) IN (
      SELECT * FROM unnest($1::text[], $2::text[])
  )
GROUP BY tenant_id, instance_id`,
			tenantIDs, instanceIDs,
		)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var (
				k  snapshotStatsKey
				st snapshotInstanceStats
			)
			if serr := rows.Scan(&k.tenantID, &k.instanceID, &st.lastCompletedAt, &st.scheduledCount); serr != nil {
				return serr
			}
			stats[k] = st
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, fmt.Errorf("load batch snapshot stats: %w", err)
	}
	if !supported {
		return nil, false, nil
	}
	return stats, true, nil
}

func (s *SnapshotScheduleService) SweepSnapshots(ctx context.Context, now time.Time) error {
	if s.snapshots == nil {
		return nil
	}
	cache := newSweepLifecycleCache(s.store)
	arg := sqlc.ListScheduledSnapshotCandidatesParams{
		CreatedBefore: ts(now.Add(-domain.MinSnapshotIntervalHours * time.Hour)), MaxRows: scheduledSnapshotBatch,
	}
	for {
		var candidates []sqlc.AgentInstance
		err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			candidates, err = q.ListScheduledSnapshotCandidates(ctx, arg)
			return err
		})
		if err != nil {
			return fmt.Errorf("list scheduled snapshot candidates: %w", err)
		}
		enabled := make([]enabledSnapshotCandidate, 0, len(candidates))
		for _, inst := range candidates {
			if ctx.Err() != nil {
				break
			}
			if domain.IsEphemeral(inst.DataClass) {
				continue
			}
			cachedPolicy, cerr := cache.forInstance(ctx, inst)
			if cerr != nil {
				s.logger.WarnContext(ctx, "scheduled snapshot check failed", "instance_id", inst.ID, "tenant_id", inst.TenantID, "error", cerr)
				continue
			}
			if cachedPolicy.SnapshotIntervalHours <= 0 {
				continue
			}
			enabled = append(enabled, enabledSnapshotCandidate{inst: inst, policy: cachedPolicy})
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var (
			statsByInst map[snapshotStatsKey]snapshotInstanceStats
			hasStats    bool
		)
		if len(enabled) > 0 {
			statsByInst, hasStats, err = s.loadBatchSnapshotStats(ctx, enabled)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if s.logger != nil {
					s.logger.WarnContext(ctx, "batch snapshot stats pre-filter failed; falling back to per-instance checks", "count", len(enabled), "error", err)
				}
				statsByInst = nil
				hasStats = false
			}
		}
		var g errgroup.Group
		g.SetLimit(sweeperConcurrency)
		for _, c := range enabled {
			if ctx.Err() != nil {
				break
			}
			var preStats *snapshotInstanceStats
			if hasStats {
				st := statsByInst[snapshotStatsKey{tenantID: c.inst.TenantID, instanceID: c.inst.ID}]
				overRetention := c.policy.SnapshotRetain > 0 && st.scheduledCount > c.policy.SnapshotRetain
				if !overRetention && !snapshotScheduleDue(c.inst, c.policy, st.lastCompletedAt, now) {
					continue
				}
				preStats = &st
			}
			inst := c.inst
			g.Go(func() error {
				ictx, cancel := context.WithTimeout(ctx, s.effectiveCheckTimeout())
				defer cancel()
				if err := s.checkWithCacheStats(ictx, inst, now, cache, preStats); err != nil {
					s.logger.WarnContext(ctx, "scheduled snapshot check failed", "instance_id", inst.ID, "tenant_id", inst.TenantID, "error", err)
				}
				return nil
			})
		}
		_ = g.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(candidates) < scheduledSnapshotBatch {
			return nil
		}
		arg.AfterID = text(candidates[len(candidates)-1].ID)
	}
}

func (s *SnapshotScheduleService) check(ctx context.Context, inst sqlc.AgentInstance, now time.Time) error {
	return s.checkWithCacheStats(ctx, inst, now, nil, nil)
}

func mergeLifecyclePolicyRows(rows []sqlc.LifecyclePolicy) (domain.Lifecycle, error) {
	byLevel := make(map[domain.PolicyLevel]sqlc.LifecyclePolicy, len(rows))
	for _, r := range rows {
		if r.ScopeID != "" {
			byLevel[domain.PolicyLevel(r.Level)] = r
		}
	}
	var layers []domain.PolicyLayer
	for _, lv := range domain.PolicyLevels {
		r, ok := byLevel[lv]
		if !ok {
			continue
		}
		s, err := domain.ParseLifecycleSettings(r.Settings)
		if err != nil {
			return domain.Lifecycle{}, fmt.Errorf("policy %s: %w", r.ID, err)
		}
		layers = append(layers, domain.PolicyLayer{Level: lv, Settings: s, Bounded: r.Bounded})
	}
	return domain.MergeLifecycle(layers), nil
}

func (s *SnapshotScheduleService) checkWithCache(ctx context.Context, inst sqlc.AgentInstance, now time.Time, cache *sweepLifecycleCache) error {
	return s.checkWithCacheStats(ctx, inst, now, cache, nil)
}

func (s *SnapshotScheduleService) checkWithCacheStats(
	ctx context.Context,
	inst sqlc.AgentInstance,
	now time.Time,
	cache *sweepLifecycleCache,
	preStats *snapshotInstanceStats,
) error {
	if cache != nil {
		if domain.IsEphemeral(inst.DataClass) {
			return nil
		}
		cachedPolicy, err := cache.forInstance(ctx, inst)
		if err != nil {
			return err
		}
		if cachedPolicy.SnapshotIntervalHours <= 0 {
			return nil
		}
		if preStats != nil {
			overRetention := cachedPolicy.SnapshotRetain > 0 && preStats.scheduledCount > cachedPolicy.SnapshotRetain
			if !overRetention && !snapshotScheduleDue(inst, cachedPolicy, preStats.lastCompletedAt, now) {
				return nil
			}
		}
	}
	readScope := store.Scope{TenantID: inst.TenantID, ReadOnly: true, RepeatableRead: true}
	var (
		curInst      sqlc.AgentInstance
		policyRows   []sqlc.LifecyclePolicy
		schedSnapIDs []string
		lastSnap     pgtype.Timestamptz
		found        bool
	)
	if err := withScopeReadBatch(ctx, s.store, readScope,
		func(q *sqlc.Queries) error {
			var err error
			curInst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			if errors.Is(err, pgx.ErrNoRows) {
				found = false
				return nil
			}
			if err != nil {
				return err
			}
			found = true
			return nil
		},
		func(q *sqlc.Queries) error {
			var err error
			policyRows, err = q.ListInstanceLifecyclePolicyLayersByInstanceID(ctx, sqlc.ListInstanceLifecyclePolicyLayersByInstanceIDParams{
				TenantID: inst.TenantID, InstanceID: inst.ID,
			})
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			schedSnapIDs, err = q.ListAvailableScheduledSnapshotIDs(ctx, sqlc.ListAvailableScheduledSnapshotIDsParams{
				TenantID: inst.TenantID, InstanceID: inst.ID,
			})
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			lastSnap, err = q.GetLatestSnapshotCompletedAt(ctx, sqlc.GetLatestSnapshotCompletedAtParams{
				TenantID: inst.TenantID, InstanceID: inst.ID,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				lastSnap = pgtype.Timestamptz{}
				return nil
			}
			return err
		},
	); err != nil {
		return err
	}
	if !found {
		return nil
	}
	curPolicy, err := mergeLifecyclePolicyRows(policyRows)
	if err != nil {
		return err
	}
	if curPolicy.SnapshotIntervalHours <= 0 {
		return nil
	}
	if curPolicy.SnapshotRetain > 0 && int64(len(schedSnapIDs)) > curPolicy.SnapshotRetain {
		for _, snapID := range schedSnapIDs[curPolicy.SnapshotRetain:] {
			if err := s.snapshots.RemoveSystem(ctx, curInst.TenantID, snapID, "scheduled snapshot retention"); err != nil {
				s.logger.WarnContext(ctx, "delete expired scheduled snapshot", "snapshot_id", snapID, "instance_id", curInst.ID, "error", err)
			}
		}
	}
	if !snapshotScheduleDue(curInst, curPolicy, lastSnap, now) {
		return nil
	}

	var (
		holder             string
		runOpID            string
		checkedRunningIdle bool
	)
	if curInst.State == string(domain.StateRunning) {
		if s.activity != nil {
			a, aerr := s.activity.Activity(ctx, curInst)
			if lifecycle.ActivityInUse(a, aerr) || recentWorkWithin(a.LastWorkEndedAt, domain.ScheduledSnapshotIdle, now) {
				s.logger.DebugContext(ctx, "scheduled snapshot deferred: running instance is active", "instance_id", curInst.ID)
				return nil
			}
			checkedRunningIdle = true
		}
		if s.drainer != nil {
			drainRes, derr := s.drainer.AcquireIdleDrain(ctx, curInst)
			if derr != nil {
				return derr
			}
			if !drainRes.Drained {
				s.logger.DebugContext(ctx, "scheduled snapshot deferred during conditional drain",
					"instance_id", curInst.ID, "reason", drainRes.Reason)
				return nil
			}
			if lifecycle.ActivityInUse(drainRes.Activity, nil) || recentWorkWithin(drainRes.Activity.LastWorkEndedAt, domain.ScheduledSnapshotIdle, now) {
				_ = s.drainer.ReleaseIdleDrain(ctx, curInst, drainRes.Holder, drainRes.RunOpID, "", nil)
				s.logger.DebugContext(ctx, "scheduled snapshot deferred: running instance became active after drain", "instance_id", curInst.ID)
				return nil
			}
			holder = drainRes.Holder
			runOpID = drainRes.RunOpID
			checkedRunningIdle = true
		}
	}

	scope := store.Scope{TenantID: inst.TenantID}
	var attemptedOpID string
	txErr := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		attemptedOpID = ""
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.State == string(domain.StateRunning) {
			if (s.activity != nil || s.drainer != nil) && !checkedRunningIdle {
				return nil
			}
			if !lifecycle.SameRuntimeRun(curInst, cur, runOpID) {
				return nil
			}
		}
		policy, err := instanceLifecycle(ctx, q, cur)
		if err != nil {
			return err
		}
		op, err := s.maybeStart(ctx, q, tx, cur, policy, now)
		if err != nil || op == nil {
			return err
		}
		if holder != "" && cur.State == string(domain.StateRunning) {
			claimed, cerr := q.ClaimCapabilityDrainHolderForRestart(ctx, sqlc.ClaimCapabilityDrainHolderForRestartParams{
				TenantID:    cur.TenantID,
				Holder:      holder,
				RestartOpID: op.ID,
			})
			if cerr != nil {
				return cerr
			}
			if claimed != 1 {
				return errIdleDrainHolderLost
			}
			attemptedOpID = op.ID
		}
		return nil
	})
	if errors.Is(txErr, errIdleDrainHolderLost) {
		return nil
	}
	if holder != "" && (txErr != nil || attemptedOpID == "") {
		if rerr := s.drainer.ReleaseIdleDrain(ctx, curInst, holder, runOpID, attemptedOpID, txErr); rerr != nil && txErr == nil {
			return rerr
		}
	}
	return txErr
}

func snapshotScheduleDue(inst sqlc.AgentInstance, policy domain.Lifecycle, last pgtype.Timestamptz, now time.Time) bool {
	if domain.IsEphemeral(inst.DataClass) ||
		policy.SnapshotIntervalHours <= 0 ||
		domain.CheckAction(domain.InstanceState(inst.State), domain.ActionSnapshot, true) != nil ||
		inst.State == string(domain.StateFailed) {
		return false
	}
	in := domain.ScheduledSnapshotInput{
		IntervalHours: policy.SnapshotIntervalHours, Running: inst.State == string(domain.StateRunning), Created: inst.CreatedAt.Time,
	}
	if last.Valid {
		t := last.Time
		in.LastSnapshot = &t
	}
	if inst.LastActiveAt.Valid {
		t := inst.LastActiveAt.Time
		in.LastActive = &t
	}
	return domain.ScheduledSnapshotDue(in, now)
}

func recentWorkWithin(lastWorkEndedAt *time.Time, window time.Duration, now time.Time) bool {
	if lastWorkEndedAt == nil {
		return false
	}
	ended := lastWorkEndedAt.UTC()
	if ended.After(now) {
		ended = now
	}
	return now.Sub(ended) < window
}

func (s *SnapshotScheduleService) maybeStart(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance,
	policy domain.Lifecycle, now time.Time,
) (*sqlc.Operation, error) {
	if domain.IsEphemeral(inst.DataClass) ||
		policy.SnapshotIntervalHours <= 0 ||
		domain.CheckAction(domain.InstanceState(inst.State), domain.ActionSnapshot, true) != nil ||
		inst.State == string(domain.StateFailed) {
		return nil, nil
	}
	last, err := q.GetLatestSnapshotCompletedAt(ctx, sqlc.GetLatestSnapshotCompletedAtParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return nil, err
	}
	if !snapshotScheduleDue(inst, policy, last, now) {
		return nil, nil
	}
	placed, err := instancePlaced(ctx, q, inst)
	if err != nil || !placed {
		return nil, err
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
	if err != nil {
		return nil, err
	}
	if err := checkSnapshotQuota(ctx, q, project, inst.OwnerID); err != nil {
		s.logger.InfoContext(ctx, "scheduled snapshot skipped", "instance_id", inst.ID, "reason", err.Error())
		return nil, nil
	}
	resume := inst.State
	op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpSnapshot, domain.StateSnapshotting, lifecycle.Actor{System: true}, "")
	if errors.Is(err, domain.ErrOperationInProgress) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	snap, err := newSnapshot(ctx, q, inst, SnapshotScheduled, op.ID, "")
	if err != nil {
		return nil, err
	}
	if _, err := q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
		TenantID: op.TenantID, ID: op.ID, SnapshotID: text(snap.ID), ResumeState: resume,
	}); err != nil {
		return nil, err
	}
	s.logger.InfoContext(ctx, "scheduled snapshot started", "instance_id", inst.ID, "operation_id", op.ID, "snapshot_id", snap.ID)
	if err := s.audit.Record(ctx, q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system",
		Action: "scheduledSnapshot", ResourceType: "instance", ResourceID: inst.ID,
		Params: map[string]any{
			"operation_id": op.ID, "snapshot_id": snap.ID, "from_state": resume, "interval_hours": policy.SnapshotIntervalHours,
		},
	}); err != nil {
		return nil, err
	}
	return &op, nil
}
