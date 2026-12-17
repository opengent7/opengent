package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func TestDecideSessionRestart(t *testing.T) {
	deadline := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	p := SessionRestartPolicy{IdleWindow: 30 * time.Minute, ForceMargin: 5 * time.Minute, IdleQuiet: 10 * time.Minute}
	idle := &SessionActivity{Known: true}
	soon := deadline.Add(-20 * time.Minute)
	overdueRecent := deadline.Add(-25 * time.Minute)
	overdueStale := deadline.Add(-40 * time.Minute)
	later := deadline.Add(time.Hour)
	cases := []struct {
		name       string
		before     time.Duration
		deadline   time.Time
		lastAccess time.Duration
		activity   *SessionActivity
		want       SessionRestartAction
		reason     string
		need       bool
	}{
		{"deadline unknown", time.Minute, time.Time{}, time.Hour, idle, SessionRestartNone, SessionReasonUnknownDeadline, false},
		{"well before the window", 2 * time.Hour, deadline, time.Hour, idle, SessionRestartNone, SessionReasonBeforeWindow, false},
		{"one second before the window", 30*time.Minute + time.Second, deadline, time.Hour, idle, SessionRestartNone, SessionReasonBeforeWindow, false},
		{"window start, idle", 30 * time.Minute, deadline, time.Hour, idle, SessionRestartWhenIdle, SessionReasonIdle, false},
		{"window, activity not read yet", 20 * time.Minute, deadline, time.Hour, nil, SessionRestartNone, SessionReasonNeedActivity, true},
		{"window, accessed just now", 20 * time.Minute, deadline, time.Minute, nil, SessionRestartNone, SessionReasonRecentAccess, false},
		{"window, last access exactly the quiet period ago", 20 * time.Minute, deadline, 10 * time.Minute, idle, SessionRestartWhenIdle, SessionReasonIdle, false},
		{"window, last access one second inside the quiet period", 20 * time.Minute, deadline, 10*time.Minute - time.Second, idle, SessionRestartNone, SessionReasonRecentAccess, false},
		{"window, activity unknown", 20 * time.Minute, deadline, time.Hour, &SessionActivity{}, SessionRestartNone, SessionReasonActivityUnknown, false},
		{"window, active run", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, ActiveRuns: 1}, SessionRestartNone, SessionReasonActiveRun, false},
		{"window, queued run", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, QueuedRuns: 1}, SessionRestartNone, SessionReasonQueuedRun, false},
		{"window, background task", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, BackgroundTasks: 1}, SessionRestartNone, SessionReasonBackgroundTask, false},
		{"window, outstanding effect", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, OutstandingEffects: 1}, SessionRestartNone, SessionReasonOutstandingEffect, false},
		{"window, active workflow", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, ActiveWorkflows: 1}, SessionRestartNone, SessionReasonActiveWorkflow, false},
		{"window, active scheduled task", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, ActiveScheduledTasks: 1}, SessionRestartNone, SessionReasonScheduledRunning, false},
		{"window, terminal process", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, TerminalProcesses: 2}, SessionRestartNone, SessionReasonTerminal, false},
		{"window, IDE open", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, IDEConnections: 1}, SessionRestartNone, SessionReasonIDE, false},
		{"window, pending approval", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, PendingApproval: true}, SessionRestartNone, SessionReasonPendingApproval, false},
		{"window, scheduled task soon", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, NextScheduledRunAt: &soon}, SessionRestartNone, SessionReasonScheduledTask, false},
		{"window, scheduled task recently overdue", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, NextScheduledRunAt: &overdueRecent}, SessionRestartNone, SessionReasonScheduledTask, false},
		{"window, scheduled task stale overdue ignored", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, NextScheduledRunAt: &overdueStale}, SessionRestartWhenIdle, SessionReasonIdle, false},
		{"window, scheduled task much later", 20 * time.Minute, deadline, time.Hour, &SessionActivity{Known: true, NextScheduledRunAt: &later}, SessionRestartWhenIdle, SessionReasonIdle, false},
		{"one second before the forced time, busy", 5*time.Minute + time.Second, deadline, 0, &SessionActivity{Known: true, ActiveRuns: 3}, SessionRestartNone, SessionReasonRecentAccess, false},
		{"forced time exactly, busy", 5 * time.Minute, deadline, 0, &SessionActivity{Known: true, ActiveRuns: 3}, SessionRestartForce, SessionReasonForceWindow, false},
		{"forced window, activity not read", time.Minute, deadline, 0, nil, SessionRestartForce, SessionReasonForceWindow, false},
		{"deadline reached", 0, deadline, 0, nil, SessionRestartForce, SessionReasonDeadlinePassed, false},
		{"deadline passed", -time.Hour, deadline, time.Hour, idle, SessionRestartForce, SessionReasonDeadlinePassed, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := clocktest.New(deadline.Add(-tc.before))
			now := clk.Now()
			got := DecideSessionRestart(p, SessionRestartInput{
				Deadline: tc.deadline, Now: now, Key: "ins_x", LastAccess: now.Add(-tc.lastAccess), Activity: tc.activity,
			})
			if got.Action != tc.want || got.Reason != tc.reason || got.NeedActivity != tc.need {
				t.Fatalf("got %+v, want %s / %s / need=%v", got, tc.want, tc.reason, tc.need)
			}
			if !tc.deadline.IsZero() && (!got.PlannedAt.Equal(deadline.Add(-30*time.Minute)) || !got.ForceAt.Equal(deadline.Add(-5*time.Minute))) {
				t.Fatalf("plan: planned %s, forced %s", got.PlannedAt, got.ForceAt)
			}
		})
	}
}

func TestSessionRestartFollowsTheClock(t *testing.T) {
	deadline := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	p := DefaultSessionRestartPolicy()
	p.Jitter = 0
	clk := clocktest.New(deadline.Add(-24 * time.Hour))
	busy := &SessionActivity{Known: true, ActiveRuns: 1}
	at := func(a *SessionActivity) SessionRestartAction {
		return DecideSessionRestart(p, SessionRestartInput{Deadline: deadline, Now: clk.Now(), Key: "k", LastAccess: deadline.Add(-24 * time.Hour), Activity: a}).Action
	}
	if at(nil) != SessionRestartNone {
		t.Fatal("restart a day before the deadline")
	}
	clk.Advance(23*time.Hour + 30*time.Minute)
	if at(busy) != SessionRestartNone || at(&SessionActivity{Known: true}) != SessionRestartWhenIdle {
		t.Fatal("window start")
	}
	clk.Advance(25 * time.Minute)
	if at(busy) != SessionRestartForce {
		t.Fatal("forced restart")
	}
}

func TestSessionRestartPlanJitter(t *testing.T) {
	deadline := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	p := DefaultSessionRestartPolicy()
	seen := map[time.Time]bool{}
	for _, key := range []string{"ins_a", "ins_b", "ins_c", "ins_d", "ins_e", "ins_f", "ins_g", "ins_h"} {
		planned, forced := p.Plan(deadline, key)
		again, _ := p.Plan(deadline, key)
		if !planned.Equal(again) {
			t.Fatalf("jitter must be deterministic for %s", key)
		}
		if planned.Before(deadline.Add(-p.IdleWindow)) || !planned.Before(deadline.Add(-p.IdleWindow+p.Jitter)) || !forced.Equal(deadline.Add(-p.ForceMargin)) {
			t.Fatalf("%s: planned %s, forced %s", key, planned, forced)
		}
		seen[planned] = true
	}
	if len(seen) < 2 {
		t.Fatal("jitter does not spread instances")
	}
	odd := SessionRestartPolicy{IdleWindow: 6 * time.Minute, ForceMargin: 5 * time.Minute, Jitter: time.Hour}
	for _, key := range []string{"a", "b", "c", "d"} {
		if planned, forced := odd.Plan(deadline, key); planned.After(forced) {
			t.Fatalf("planned %s after forced %s", planned, forced)
		}
	}
}

func TestSessionRestartPolicyValidate(t *testing.T) {
	if err := DefaultSessionRestartPolicy().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]SessionRestartPolicy{
		"margin too small":     {IdleWindow: 30 * time.Minute, ForceMargin: 30 * time.Second},
		"window not longer":    {IdleWindow: 15 * time.Minute, ForceMargin: 5 * time.Minute, Jitter: 10 * time.Minute},
		"negative quiet":       {IdleWindow: 30 * time.Minute, ForceMargin: 5 * time.Minute, IdleQuiet: -time.Minute},
		"window equals margin": {IdleWindow: 5 * time.Minute, ForceMargin: 5 * time.Minute},
	} {
		if err := p.Validate(); !errors.Is(err, ErrInvalidSessionRestartPolicy) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
