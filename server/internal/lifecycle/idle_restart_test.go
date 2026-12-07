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
		{"pending approval", runtimeagent.Activity{Known: true, PendingApprovalSince: &now}, nil, true},
		{"terminal process", runtimeagent.Activity{Known: true, TerminalProcesses: 1}, nil, true},
		{"open IDE", runtimeagent.Activity{Known: true, IDEConnections: 1}, nil, true},
	} {
		if got := ActivityInUse(tc.a, tc.err); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
