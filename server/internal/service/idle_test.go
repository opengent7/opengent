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

func TestBusy(t *testing.T) {
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	hold := domain.PlatformLifecycleDefaults()
	hold.PendingApprovalHoldMinutes = 30
	noHold := domain.PlatformLifecycleDefaults()
	recent, old := now.Add(-10*time.Minute), now.Add(-time.Hour)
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
		{"terminal", runtimeagent.Activity{Known: true, TerminalProcesses: 1}, nil, hold, "terminal_process"},
		{"ide", runtimeagent.Activity{Known: true, IDEConnections: 2}, nil, hold, "ide_connection"},
		{"recent approval within hold", runtimeagent.Activity{Known: true, PendingApprovalSince: &recent}, nil, hold, "pending_approval"},
		{"approval past hold", runtimeagent.Activity{Known: true, PendingApprovalSince: &old}, nil, hold, ""},
		{"approval does not block by default", runtimeagent.Activity{Known: true, PendingApprovalSince: &recent}, nil, noHold, ""},
	} {
		if got, reason := busy(tc.a, tc.err, tc.policy, now); got != (tc.want != "") || reason != tc.want {
			t.Errorf("%s: busy=%v reason=%q, want %q", tc.name, got, reason, tc.want)
		}
	}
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
