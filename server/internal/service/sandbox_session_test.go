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

// TestSessionTimes 覆盖实例响应的 session_deadline / planned_restart_at / forced_restart_at：只对运行中、记录属于当前这次运行的实例给出。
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
	stale.StateChangedAt = ts(base.Add(2 * time.Minute)) // 重启后尚未重新读取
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
	a := sessionActivity(runtimeagent.Activity{Known: true, ActiveRuns: 1, TerminalProcesses: 2, IDEConnections: 3, PendingApprovalSince: &now, NextScheduledRunAt: &now}, nil)
	if !a.Known || a.ActiveRuns != 1 || a.TerminalProcesses != 2 || a.IDEConnections != 3 || !a.PendingApproval || a.NextScheduledRunAt != &now {
		t.Fatalf("mapping: %+v", a)
	}
}
