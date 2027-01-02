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
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ActivityReader interface {
	Activity(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error)
}

type IdleDrainer interface {
	AcquireIdleDrain(ctx context.Context, inst sqlc.AgentInstance) (lifecycle.IdleDrainResult, error)
	AcquireIdleRestartDrain(ctx context.Context, inst sqlc.AgentInstance, kind string) (lifecycle.IdleDrainResult, error)
	ReleaseIdleDrain(ctx context.Context, inst sqlc.AgentInstance, holder, runOpID, pendingOpID string, commitErr error) error
}

var errIdleDrainHolderLost = errors.New("idle drain holder ownership lost")

const (
	idleBatch        = 500
	idleCheckTimeout = 30 * time.Second
)

type IdleService struct {
	store        Store
	queue        *lifecycle.Queue
	activity     ActivityReader
	drainer      IdleDrainer
	audit        *audit.Recorder
	logger       *slog.Logger
	waker        ScheduledWaker
	checkTimeout time.Duration
}

func (s *IdleService) effectiveCheckTimeout() time.Duration {
	if s.checkTimeout > 0 {
		return s.checkTimeout
	}
	return idleCheckTimeout
}

func NewIdleService(s Store, q *lifecycle.Queue, a ActivityReader, rec *audit.Recorder, logger *slog.Logger) *IdleService {
	return &IdleService{store: s, queue: q, activity: a, audit: rec, logger: logger}
}

func (s *IdleService) SetIdleDrainer(d IdleDrainer) { s.drainer = d }

func idleSinceValues(stateChangedAt, lastActiveAt, keepAwakeUntil pgtype.Timestamptz) time.Time {
	t := stateChangedAt.Time
	for _, v := range []pgtype.Timestamptz{lastActiveAt, keepAwakeUntil} {
		if v.Valid && v.Time.After(t) {
			t = v.Time
		}
	}
	return t.UTC()
}

func idleSince(inst sqlc.AgentInstance) time.Time {
	return idleSinceValues(inst.StateChangedAt, inst.LastActiveAt, inst.KeepAwakeUntil)
}

func hibernateAtValues(state string, stateChangedAt, lastActiveAt, keepAwakeUntil pgtype.Timestamptz, policy domain.Lifecycle) *time.Time {
	if state != string(domain.StateRunning) || policy.IdleTimeoutMinutes == domain.NeverHibernate {
		return nil
	}
	at := idleSinceValues(stateChangedAt, lastActiveAt, keepAwakeUntil).Add(time.Duration(policy.IdleTimeoutMinutes) * time.Minute)
	return &at
}

func HibernateAt(inst sqlc.AgentInstance, policy domain.Lifecycle) *time.Time {
	return hibernateAtValues(inst.State, inst.StateChangedAt, inst.LastActiveAt, inst.KeepAwakeUntil, policy)
}

const scheduledWakeLead = 3 * time.Minute

type ScheduledWaker interface {
	WakeForSchedule(ctx context.Context, tenantID, instanceID string) error
}

func (s *IdleService) SetScheduledWaker(w ScheduledWaker) { s.waker = w }

func (s *IdleService) SweepIdle(ctx context.Context, now time.Time) error {
	var (
		wakeErr      error
		firstPage    []sqlc.AgentInstance
		hasFirstPage bool
	)
	arg := sqlc.ListIdleCandidatesParams{
		Cutoff: ts(now.Add(-domain.MinIdleTimeoutMinutes * time.Minute)), MaxRows: idleBatch,
	}
	if s.waker != nil {
		wakeBefore := ts(now.Add(scheduledWakeLead))
		var due []sqlc.ListScheduledWakesRow
		if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true},
			func(q *sqlc.Queries) error {
				var err error
				due, err = q.ListScheduledWakes(ctx, wakeBefore)
				return err
			},
			func(q *sqlc.Queries) error {
				var err error
				firstPage, err = q.ListIdleCandidates(ctx, arg)
				return err
			},
		); err != nil {
			wakeErr = s.wakeScheduled(ctx, now)
		} else if len(due) > 0 {
			s.runScheduledWakes(ctx, due)
			firstPage = nil
		} else {
			hasFirstPage = true
		}
	}
	cache := newSweepLifecycleCache(s.store)
	for {
		var candidates []sqlc.AgentInstance
		if hasFirstPage {
			candidates = firstPage
			firstPage = nil
			hasFirstPage = false
		} else {
			pageArg := arg
			err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
				var err error
				candidates, err = q.ListIdleCandidates(ctx, pageArg)
				return err
			})
			if err != nil {
				return errors.Join(wakeErr, fmt.Errorf("list idle candidates: %w", err))
			}
		}
		var g errgroup.Group
		g.SetLimit(sweeperConcurrency)
		for _, inst := range candidates {
			if ctx.Err() != nil {
				break
			}
			if domain.IsEphemeral(inst.DataClass) {
				continue
			}
			g.Go(func() error {
				ictx, cancel := context.WithTimeout(ctx, s.effectiveCheckTimeout())
				defer cancel()
				if err := s.checkWithCache(ictx, inst, now, cache); err != nil {
					s.logger.WarnContext(ctx, "idle check failed", "instance_id", inst.ID, "tenant_id", inst.TenantID, "error", err)
				}
				return nil
			})
		}
		_ = g.Wait()
		if err := ctx.Err(); err != nil {
			return errors.Join(wakeErr, err)
		}
		if len(candidates) < idleBatch {
			return wakeErr
		}
		last := candidates[len(candidates)-1]
		arg.AfterStateChangedAt, arg.AfterID = last.StateChangedAt, last.ID
	}
}

func (s *IdleService) touchActivity(ctx context.Context, scope store.Scope, tenantID, instanceID string, at time.Time) error {
	return s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return q.TouchInstanceActivity(ctx, sqlc.TouchInstanceActivityParams{TenantID: tenantID, ID: instanceID, At: ts(at.UTC())})
	})
}

func (s *IdleService) advanceIdleFromLastWork(ctx context.Context, scope store.Scope, inst sqlc.AgentInstance,
	lastWorkEndedAt *time.Time, base time.Time, idleTimeout time.Duration, now time.Time,
) (ended time.Time, deferred bool, err error) {
	if lastWorkEndedAt == nil {
		return time.Time{}, false, nil
	}
	ended = lastWorkEndedAt.UTC()
	if ended.After(now) {
		ended = now
	}
	if !ended.After(base) {
		return time.Time{}, false, nil
	}
	if err := s.touchActivity(ctx, scope, inst.TenantID, inst.ID, ended); err != nil {
		return time.Time{}, false, err
	}
	if ended.Add(idleTimeout).After(now) {
		s.logger.DebugContext(ctx, "instance idle since last work ended below timeout",
			"instance_id", inst.ID, "last_work_ended_at", ended, "idle_timeout", idleTimeout)
		return ended, true, nil
	}
	return ended, false, nil
}

func (s *IdleService) check(ctx context.Context, inst sqlc.AgentInstance, now time.Time) error {
	return s.checkWithCache(ctx, inst, now, nil)
}

func (s *IdleService) checkWithCache(ctx context.Context, inst sqlc.AgentInstance, now time.Time, cache *sweepLifecycleCache) error {
	if domain.IsEphemeral(inst.DataClass) {
		return nil
	}
	scope := store.Scope{TenantID: inst.TenantID}
	var (
		policy domain.Lifecycle
		err    error
	)
	if cache != nil {
		policy, err = cache.forInstance(ctx, inst)
	} else {
		err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var perr error
			policy, perr = instanceLifecycle(ctx, q, inst)
			return perr
		})
	}
	if err != nil {
		return err
	}
	at := HibernateAt(inst, policy)
	if at == nil || now.Before(*at) {
		return nil
	}
	a, aerr := s.activity.Activity(ctx, inst)
	if isBusy, reason := lifecycle.IdleHibernateBusy(a, aerr, policy, now); isBusy {
		s.logger.DebugContext(ctx, "instance idle by access but still active", "instance_id", inst.ID, "reason", reason)
		return s.touchActivity(ctx, scope, inst.TenantID, inst.ID, now)
	}
	expectedIdleSince := idleSince(inst)
	idleTimeout := time.Duration(policy.IdleTimeoutMinutes) * time.Minute
	if ended, deferred, err := s.advanceIdleFromLastWork(ctx, scope, inst, a.LastWorkEndedAt, expectedIdleSince, idleTimeout, now); err != nil {
		return err
	} else if deferred {
		return nil
	} else if ended.After(expectedIdleSince) {
		expectedIdleSince = ended
	}

	var (
		holder  string
		runOpID string
		postAct = a
	)
	if s.drainer != nil {
		drainRes, derr := s.drainer.AcquireIdleDrain(ctx, inst)
		if derr != nil {
			return derr
		}
		if !drainRes.Drained {
			s.logger.DebugContext(ctx, "idle hibernation deferred during conditional drain",
				"instance_id", inst.ID, "reason", drainRes.Reason)
			if drainRes.Activity.Known {
				if isBusy, _ := lifecycle.IdleHibernateBusy(drainRes.Activity, nil, policy, now); isBusy {
					return s.touchActivity(ctx, scope, inst.TenantID, inst.ID, now)
				}
				if _, _, err := s.advanceIdleFromLastWork(ctx, scope, inst, drainRes.Activity.LastWorkEndedAt, expectedIdleSince, idleTimeout, now); err != nil {
					return err
				}
			}
			return nil
		}
		holder = drainRes.Holder
		runOpID = drainRes.RunOpID
		postAct = drainRes.Activity
		if isBusy, reason := lifecycle.IdleHibernateBusy(postAct, nil, policy, now); isBusy {
			s.logger.DebugContext(ctx, "instance became active after idle drain gate closed", "instance_id", inst.ID, "reason", reason)
			_ = s.drainer.ReleaseIdleDrain(ctx, inst, holder, runOpID, "", nil)
			return s.touchActivity(ctx, scope, inst.TenantID, inst.ID, now)
		}
		if ended, deferred, err := s.advanceIdleFromLastWork(ctx, scope, inst, postAct.LastWorkEndedAt, expectedIdleSince, idleTimeout, now); err != nil {
			_ = s.drainer.ReleaseIdleDrain(ctx, inst, holder, runOpID, "", nil)
			return err
		} else if deferred {
			_ = s.drainer.ReleaseIdleDrain(ctx, inst, holder, runOpID, "", nil)
			return nil
		} else if ended.After(expectedIdleSince) {
			expectedIdleSince = ended
		}
	}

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
		if domain.IsEphemeral(cur.DataClass) ||
			cur.State != string(domain.StateRunning) ||
			cur.DesiredState != "running" ||
			idleSince(cur).After(expectedIdleSince) {
			return nil
		}
		if !lifecycle.SameRuntimeRun(inst, cur, runOpID) {
			return nil
		}
		curPolicy, err := instanceLifecycle(ctx, q, cur)
		if err != nil {
			return err
		}
		curAt := HibernateAt(cur, curPolicy)
		if curAt == nil || now.Before(*curAt) {
			return nil
		}
		op, _, err := lifecycle.Begin(ctx, q, tx, s.queue, cur, lifecycle.OpHibernate, domain.StateHibernating, lifecycle.Actor{System: true}, "")
		if errors.Is(err, domain.ErrOperationInProgress) || errors.Is(err, domain.ErrInvalidState) {
			return nil
		}
		if err != nil {
			return err
		}
		if holder != "" {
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
		}
		s.logger.InfoContext(ctx, "hibernating idle instance", "instance_id", inst.ID, "idle_since", idleSince(cur), "operation_id", op.ID)
		if err := q.SetInstanceNextScheduledRun(ctx, sqlc.SetInstanceNextScheduledRunParams{
			TenantID: inst.TenantID, ID: inst.ID, At: optTimePtr(postAct.NextScheduledRunAt),
		}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system",
			Action: "hibernateInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"reason": "idle", "operation_id": op.ID, "idle_timeout_minutes": curPolicy.IdleTimeoutMinutes},
		}); err != nil {
			return err
		}
		attemptedOpID = op.ID
		return nil
	})
	if errors.Is(txErr, errIdleDrainHolderLost) {
		return nil
	}
	if holder != "" && (txErr != nil || attemptedOpID == "") {
		if rerr := s.drainer.ReleaseIdleDrain(ctx, inst, holder, runOpID, attemptedOpID, txErr); rerr != nil && txErr == nil {
			return rerr
		}
	}
	return txErr
}

func (s *IdleService) wakeScheduled(ctx context.Context, now time.Time) error {
	if s.waker == nil {
		return nil
	}
	wakeBefore := ts(now.Add(scheduledWakeLead))
	var due []sqlc.ListScheduledWakesRow
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		due, err = q.ListScheduledWakes(ctx, wakeBefore)
		return err
	}); err != nil {
		return fmt.Errorf("list scheduled wakes: %w", err)
	}
	s.runScheduledWakes(ctx, due)
	return nil
}

func (s *IdleService) runScheduledWakes(ctx context.Context, due []sqlc.ListScheduledWakesRow) {
	var g errgroup.Group
	g.SetLimit(sweeperConcurrency)
	for _, d := range due {
		if ctx.Err() != nil {
			break
		}
		g.Go(func() error {
			wctx, cancel := context.WithTimeout(ctx, s.effectiveCheckTimeout())
			defer cancel()
			if err := s.waker.WakeForSchedule(wctx, d.TenantID, d.ID); err != nil {
				s.logger.WarnContext(ctx, "scheduled wake failed", "instance_id", d.ID, "tenant_id", d.TenantID, "error", err)
				return nil
			}
			s.logger.InfoContext(ctx, "woke instance for a scheduled task", "instance_id", d.ID, "tenant_id", d.TenantID)
			return nil
		})
	}
	_ = g.Wait()
}

func optTimePtr(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return ts(*t)
}
