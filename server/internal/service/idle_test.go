package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var (
	_ ActivityReader                                                      = (*lifecycle.Controller)(nil)
	_ IdleDrainer                                                         = (*lifecycle.Controller)(nil)
	_ func(context.Context, sqlc.AgentInstance) (domain.Lifecycle, error) = (*LifecyclePolicyService)(nil).LifecyclePolicy
	_ func(IdleDrainer)                                                   = (*RuntimeRolloutService)(nil).SetIdleDrainer
	_ func(IdleDrainer)                                                   = (*SandboxSessionService)(nil).SetIdleDrainer
)

func TestBusy(t *testing.T) {
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	hold := domain.PlatformLifecycleDefaults()
	hold.PendingApprovalHoldMinutes = 30
	noHold := domain.PlatformLifecycleDefaults()
	recent, old := now.Add(-10*time.Minute), now.Add(-time.Hour)
	soon, later := now.Add(5*time.Minute), now.Add(30*time.Minute)
	overdueRecent, overdueStale := now.Add(-5*time.Minute), now.Add(-20*time.Minute)
	for _, tc := range []struct {
		name   string
		a      runtimeagent.Activity
		err    error
		policy domain.Lifecycle
		want   string
	}{
		{"idle", runtimeagent.Activity{Known: true}, nil, hold, ""},
		{"unreachable", runtimeagent.Activity{}, errors.New("timeout"), hold, "activity_unknown"},
		{"unknown", runtimeagent.Activity{Known: false}, nil, hold, "activity_unknown"},
		{"run", runtimeagent.Activity{Known: true, ActiveRuns: 1}, nil, hold, "active_run"},
		{"queued run", runtimeagent.Activity{Known: true, QueuedRuns: 1}, nil, noHold, "queued_run"},
		{"background task", runtimeagent.Activity{Known: true, BackgroundTasks: 1}, nil, noHold, "background_task"},
		{"outstanding effect", runtimeagent.Activity{Known: true, OutstandingEffects: 1}, nil, noHold, "outstanding_effect"},
		{"active workflow", runtimeagent.Activity{Known: true, ActiveWorkflows: 1}, nil, noHold, "active_workflow"},
		{"active scheduled task", runtimeagent.Activity{Known: true, ActiveScheduledTasks: 1}, nil, noHold, "active_scheduled_task"},
		{"terminal", runtimeagent.Activity{Known: true, TerminalProcesses: 1}, nil, hold, "terminal_process"},
		{"ide", runtimeagent.Activity{Known: true, IDEConnections: 2}, nil, hold, "ide_connection"},
		{"recent approval within hold", runtimeagent.Activity{Known: true, PendingApprovalSince: &recent}, nil, hold, "pending_approval"},
		{"newer approval within hold beats expired oldest", runtimeagent.Activity{Known: true, PendingApprovalSince: &old, LatestPendingApprovalAt: &recent}, nil, hold, "pending_approval"},
		{"approval past hold", runtimeagent.Activity{Known: true, PendingApprovalSince: &old}, nil, hold, ""},
		{"approval does not block by default", runtimeagent.Activity{Known: true, PendingApprovalSince: &recent}, nil, noHold, ""},
		{"scheduled task soon", runtimeagent.Activity{Known: true, NextScheduledRunAt: &soon}, nil, noHold, "scheduled_task_soon"},
		{"scheduled task recently due", runtimeagent.Activity{Known: true, NextScheduledRunAt: &overdueRecent}, nil, noHold, "scheduled_task_soon"},
		{"scheduled task stale overdue ignored", runtimeagent.Activity{Known: true, NextScheduledRunAt: &overdueStale}, nil, noHold, ""},
		{"scheduled task later", runtimeagent.Activity{Known: true, NextScheduledRunAt: &later}, nil, noHold, ""},
	} {
		if got, reason := lifecycle.IdleHibernateBusy(tc.a, tc.err, tc.policy, now); got != (tc.want != "") || reason != tc.want {
			t.Errorf("%s: busy=%v reason=%q, want %q", tc.name, got, reason, tc.want)
		}
	}
}

type fakeIdleActivity struct {
	act   runtimeagent.Activity
	err   error
	calls int
}

func (f *fakeIdleActivity) Activity(context.Context, sqlc.AgentInstance) (runtimeagent.Activity, error) {
	f.calls++
	return f.act, f.err
}

type fakeIdleDrainer struct {
	res      lifecycle.IdleDrainResult
	acquireN int
	releaseN int
}

func (f *fakeIdleDrainer) AcquireIdleDrain(context.Context, sqlc.AgentInstance) (lifecycle.IdleDrainResult, error) {
	f.acquireN++
	return f.res, nil
}

func (f *fakeIdleDrainer) AcquireIdleRestartDrain(context.Context, sqlc.AgentInstance, string) (lifecycle.IdleDrainResult, error) {
	f.acquireN++
	return f.res, nil
}

func (f *fakeIdleDrainer) ReleaseIdleDrain(context.Context, sqlc.AgentInstance, string, string, string, error) error {
	f.releaseN++
	return nil
}

type idleEmptyRows struct {
	pgx.Rows
}

func (idleEmptyRows) Close()     {}
func (idleEmptyRows) Err() error { return nil }
func (idleEmptyRows) Next() bool { return false }

type fakeIdleStore struct {
	Store
	touched []time.Time
	txCalls int
}

func (s *fakeIdleStore) Queries() *sqlc.Queries { return sqlc.New(s) }

func (s *fakeIdleStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s))
}

func (s *fakeIdleStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.txCalls++
	return fn(sqlc.New(s), nil)
}

func (s *fakeIdleStore) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "TouchInstanceActivity") && len(args) >= 1 {
		if t, ok := args[0].(pgtype.Timestamptz); ok && t.Valid {
			s.touched = append(s.touched, t.Time)
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (s *fakeIdleStore) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "ListLifecyclePolicyLayers") {
		return idleEmptyRows{}, nil
	}
	return nil, errors.New("unexpected query: " + query)
}

func (s *fakeIdleStore) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return idleErrRow{err: pgx.ErrNoRows}
}

type idleErrRow struct{ err error }

func (r idleErrRow) Scan(...any) error { return r.err }

func TestIdleCheckSkipsEphemeralAndDefersRecentLastWorkEnded(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	old := pgtype.Timestamptz{Time: now.Add(-3 * time.Hour), Valid: true}

	t.Run("ephemeral instance never probed", func(t *testing.T) {
		st := &fakeIdleStore{}
		act := &fakeIdleActivity{act: runtimeagent.Activity{Known: true}}
		dr := &fakeIdleDrainer{}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		svc.SetIdleDrainer(dr)
		inst := sqlc.AgentInstance{
			ID: "ins_eph", TenantID: "tnt_1", State: string(domain.StateRunning),
			DataClass: domain.DataClassEphemeral, StateChangedAt: old,
		}
		if err := svc.check(context.Background(), inst, now); err != nil {
			t.Fatal(err)
		}
		if act.calls != 0 || dr.acquireN != 0 || st.txCalls != 0 {
			t.Fatalf("ephemeral instance must be skipped before probing: act=%d drain=%d tx=%d", act.calls, dr.acquireN, st.txCalls)
		}
	})

	t.Run("recent last_work_ended_at advances idle clock and defers without draining", func(t *testing.T) {
		st := &fakeIdleStore{}
		ended := now.Add(-15 * time.Minute)
		act := &fakeIdleActivity{act: runtimeagent.Activity{Known: true, LastWorkEndedAt: &ended}}
		dr := &fakeIdleDrainer{}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		svc.SetIdleDrainer(dr)
		inst := sqlc.AgentInstance{
			ID: "ins_recent", TenantID: "tnt_1", State: string(domain.StateRunning),
			DataClass: domain.DataClassDurable, StateChangedAt: old,
		}
		if err := svc.check(context.Background(), inst, now); err != nil {
			t.Fatal(err)
		}
		if len(st.touched) != 1 || !st.touched[0].Equal(ended) {
			t.Fatalf("touched = %v, want [%v]", st.touched, ended)
		}
		if dr.acquireN != 0 || st.txCalls != 0 {
			t.Fatalf("recent last_work_ended_at must defer before draining: drain=%d tx=%d", dr.acquireN, st.txCalls)
		}
	})

	t.Run("post-drain imminent scheduled task releases drain holder and aborts", func(t *testing.T) {
		st := &fakeIdleStore{}
		soon := now.Add(5 * time.Minute)
		act := &fakeIdleActivity{act: runtimeagent.Activity{Known: true}}
		dr := &fakeIdleDrainer{res: lifecycle.IdleDrainResult{
			Drained:  true,
			Holder:   "idle:op_1",
			RunOpID:  "op_run",
			Activity: runtimeagent.Activity{Known: true, NextScheduledRunAt: &soon},
		}}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		svc.SetIdleDrainer(dr)
		inst := sqlc.AgentInstance{
			ID: "ins_sched", TenantID: "tnt_1", State: string(domain.StateRunning),
			DataClass: domain.DataClassDurable, StateChangedAt: old,
		}
		if err := svc.check(context.Background(), inst, now); err != nil {
			t.Fatal(err)
		}
		if dr.acquireN != 1 || dr.releaseN != 1 || st.txCalls != 0 {
			t.Fatalf("post-drain policy block must release holder without starting tx: acquire=%d release=%d tx=%d", dr.acquireN, dr.releaseN, st.txCalls)
		}
	})
}

func TestHibernateAt(t *testing.T) {
	base := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	tsv := func(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
	inst := sqlc.AgentInstance{State: "running", StateChangedAt: tsv(base), LastActiveAt: tsv(base.Add(time.Minute))}
	p := domain.PlatformLifecycleDefaults()
	if at := HibernateAt(inst, p); at == nil || !at.Equal(base.Add(121*time.Minute)) {
		t.Fatalf("from last activity: %v", at)
	}
	inst.KeepAwakeUntil = tsv(base.Add(5 * time.Hour))
	if at := HibernateAt(inst, p); at == nil || !at.Equal(base.Add(7*time.Hour)) {
		t.Fatalf("after keep-awake: %v", at)
	}
	p.IdleTimeoutMinutes = domain.NeverHibernate
	if HibernateAt(inst, p) != nil {
		t.Fatal("never hibernate")
	}
	p.IdleTimeoutMinutes = 60
	inst.State = "stopped"
	if HibernateAt(inst, p) != nil {
		t.Fatal("only running instances hibernate")
	}
}
