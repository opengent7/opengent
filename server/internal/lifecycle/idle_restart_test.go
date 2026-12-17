package lifecycle

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestIdleCandidate(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	old := pgtype.Timestamptz{Time: now.Add(-domain.ScheduledSnapshotIdle - time.Minute), Valid: true}
	recent := pgtype.Timestamptz{Time: now.Add(-domain.ScheduledSnapshotIdle + time.Minute), Valid: true}
	future := pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}
	past := pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true}

	for _, tc := range []struct {
		name string
		inst sqlc.AgentInstance
		want bool
	}{
		{
			name: "running old state and old activity",
			inst: sqlc.AgentInstance{State: string(domain.StateRunning), StateChangedAt: old, LastActiveAt: old},
			want: true,
		},
		{
			name: "running old state and no activity",
			inst: sqlc.AgentInstance{State: string(domain.StateRunning), StateChangedAt: old},
			want: true,
		},
		{
			name: "keep_awake_until in future is not idle",
			inst: sqlc.AgentInstance{State: string(domain.StateRunning), StateChangedAt: old, LastActiveAt: old, KeepAwakeUntil: future},
			want: false,
		},
		{
			name: "keep_awake_until in past is idle",
			inst: sqlc.AgentInstance{State: string(domain.StateRunning), StateChangedAt: old, LastActiveAt: old, KeepAwakeUntil: past},
			want: true,
		},
		{
			name: "recently woken within idle threshold is not idle even with old last_active_at",
			inst: sqlc.AgentInstance{State: string(domain.StateRunning), StateChangedAt: recent, LastActiveAt: old},
			want: false,
		},
		{
			name: "recently active is not idle",
			inst: sqlc.AgentInstance{State: string(domain.StateRunning), StateChangedAt: old, LastActiveAt: recent},
			want: false,
		},
		{
			name: "pinned is not idle",
			inst: sqlc.AgentInstance{State: string(domain.StateRunning), Pinned: true, StateChangedAt: old, LastActiveAt: old},
			want: false,
		},
		{
			name: "non-running state is not idle",
			inst: sqlc.AgentInstance{State: string(domain.StateStopped), StateChangedAt: old, LastActiveAt: old},
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IdleCandidate(tc.inst, now); got != tc.want {
				t.Fatalf("IdleCandidate = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestActivityInUse(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		a    runtimeagent.Activity
		err  error
		want bool
	}{
		{"idle", runtimeagent.Activity{Known: true}, nil, false},
		{"read failed", runtimeagent.Activity{Known: true}, errors.New("unreachable"), true},
		{"unknown", runtimeagent.Activity{}, nil, true},
		{"active turn", runtimeagent.Activity{Known: true, ActiveRuns: 1}, nil, true},
		{"queued turn", runtimeagent.Activity{Known: true, QueuedRuns: 1}, nil, true},
		{"background task", runtimeagent.Activity{Known: true, BackgroundTasks: 1}, nil, true},
		{"outstanding effect", runtimeagent.Activity{Known: true, OutstandingEffects: 1}, nil, true},
		{"active workflow", runtimeagent.Activity{Known: true, ActiveWorkflows: 1}, nil, true},
		{"active scheduled task", runtimeagent.Activity{Known: true, ActiveScheduledTasks: 1}, nil, true},
		{"pending approval", runtimeagent.Activity{Known: true, PendingApprovalSince: &now}, nil, true},
		{"latest pending approval", runtimeagent.Activity{Known: true, LatestPendingApprovalAt: &now}, nil, true},
		{"terminal process", runtimeagent.Activity{Known: true, TerminalProcesses: 1}, nil, true},
		{"open IDE", runtimeagent.Activity{Known: true, IDEConnections: 1}, nil, true},
	} {
		if got := ActivityInUse(tc.a, tc.err); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestIdleHibernateBusy(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	hold := domain.PlatformLifecycleDefaults()
	hold.PendingApprovalHoldMinutes = 30
	noHold := domain.PlatformLifecycleDefaults()
	recent := now.Add(-10 * time.Minute)
	old := now.Add(-time.Hour)
	soon := now.Add(10 * time.Minute)
	later := now.Add(30 * time.Minute)
	for _, tc := range []struct {
		name   string
		a      runtimeagent.Activity
		err    error
		policy domain.Lifecycle
		want   string
	}{
		{"idle", runtimeagent.Activity{Known: true}, nil, hold, ""},
		{"error", runtimeagent.Activity{Known: true}, errors.New("boom"), hold, "activity_unknown"},
		{"unknown", runtimeagent.Activity{}, nil, hold, "activity_unknown"},
		{"queued run", runtimeagent.Activity{Known: true, QueuedRuns: 1}, nil, noHold, "queued_run"},
		{"background task", runtimeagent.Activity{Known: true, BackgroundTasks: 1}, nil, noHold, "background_task"},
		{"outstanding effect", runtimeagent.Activity{Known: true, OutstandingEffects: 1}, nil, noHold, "outstanding_effect"},
		{"active workflow", runtimeagent.Activity{Known: true, ActiveWorkflows: 1}, nil, noHold, "active_workflow"},
		{"active scheduled task", runtimeagent.Activity{Known: true, ActiveScheduledTasks: 1}, nil, noHold, "active_scheduled_task"},
		{"newer approval still holds when older expired", runtimeagent.Activity{Known: true, PendingApprovalSince: &old, LatestPendingApprovalAt: &recent}, nil, hold, "pending_approval"},
		{"approval does not block when hold is 0", runtimeagent.Activity{Known: true, LatestPendingApprovalAt: &recent}, nil, noHold, ""},
		{"scheduled task soon", runtimeagent.Activity{Known: true, NextScheduledRunAt: &soon}, nil, noHold, "scheduled_task_soon"},
		{"scheduled task later", runtimeagent.Activity{Known: true, NextScheduledRunAt: &later}, nil, noHold, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotBusy, gotReason := IdleHibernateBusy(tc.a, tc.err, tc.policy, now)
			if gotBusy != (tc.want != "") || gotReason != tc.want {
				t.Fatalf("IdleHibernateBusy = (%v, %q), want (%v, %q)", gotBusy, gotReason, tc.want != "", tc.want)
			}
		})
	}
}
