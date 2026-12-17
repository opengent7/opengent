package service

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSessionTimes(t *testing.T) {
	base := time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC)
	deadline := base.Add(24 * time.Hour)
	p := domain.DefaultSessionRestartPolicy()
	p.Jitter = 0
	inst := sqlc.AgentInstance{
		ID: "ins_a", State: "running", StateChangedAt: ts(base),
		SessionDeadline: ts(deadline), SessionCheckedAt: ts(base.Add(time.Minute)),
	}
	d, planned, forced := SessionTimes(inst, p)
	if d == nil || planned == nil || !d.Equal(deadline) || !planned.Equal(deadline.Add(-30*time.Minute)) {
		t.Fatalf("running: %v %v", d, planned)
	}
	if forced == nil || !forced.Equal(deadline.Add(-5*time.Minute)) {
		t.Fatalf("forced restart = deadline - force margin: %v", forced)
	}
	custom := p
	custom.ForceMargin = 12 * time.Minute
	if _, _, forced := SessionTimes(inst, custom); forced == nil || !forced.Equal(deadline.Add(-12*time.Minute)) {
		t.Fatalf("the configured force margin applies: %v", forced)
	}
	stale := inst
	stale.StateChangedAt = ts(base.Add(2 * time.Minute))
	if d, _, _ := SessionTimes(stale, p); d != nil {
		t.Fatalf("a deadline of the previous run must not be shown: %v", d)
	}
	hibernated := inst
	hibernated.State = "hibernated"
	if d, _, _ := SessionTimes(hibernated, p); d != nil {
		t.Fatal("only running instances have a session")
	}
	none := inst
	none.SessionDeadline = pgtype.Timestamptz{}
	if d, _, _ := SessionTimes(none, p); d != nil {
		t.Fatal("no deadline reported")
	}
}

func TestSessionActivityMapping(t *testing.T) {
	now := time.Now()
	if a := sessionActivity(runtimeagent.Activity{Known: true}, errors.New("unreachable")); a.Known {
		t.Fatal("an unreadable activity counts as busy")
	}
	a := sessionActivity(runtimeagent.Activity{
		Known: true, ActiveRuns: 1, QueuedRuns: 2, BackgroundTasks: 3, OutstandingEffects: 4,
		ActiveWorkflows: 5, ActiveScheduledTasks: 6, TerminalProcesses: 7, IDEConnections: 8,
		LatestPendingApprovalAt: &now, NextScheduledRunAt: &now,
	}, nil)
	if !a.Known || a.ActiveRuns != 1 || a.QueuedRuns != 2 || a.BackgroundTasks != 3 ||
		a.OutstandingEffects != 4 || a.ActiveWorkflows != 5 || a.ActiveScheduledTasks != 6 ||
		a.TerminalProcesses != 7 || a.IDEConnections != 8 || !a.PendingApproval || a.NextScheduledRunAt != &now {
		t.Fatalf("mapping: %+v", a)
	}
}
