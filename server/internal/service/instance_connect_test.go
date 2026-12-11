package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSkipFreshSandboxRenew(t *testing.T) {
	now := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	mk := func(state domain.InstanceState, age time.Duration, valid bool) sqlc.AgentInstance {
		var changed pgtype.Timestamptz
		if valid {
			changed = pgtype.Timestamptz{Time: now.Add(-age), Valid: true}
		}
		return sqlc.AgentInstance{
			ID:             "ins_test",
			State:          string(state),
			StateChangedAt: changed,
		}
	}

	if !skipFreshSandboxRenew(mk(domain.StateRunning, 5*time.Second, true), now) {
		t.Fatal("expected recently woken running sandbox (5s) to skip redundant renew")
	}
	if skipFreshSandboxRenew(mk(domain.StateRunning, 61*time.Second, true), now) {
		t.Fatal("expected running sandbox older than 60s to renew")
	}
	if skipFreshSandboxRenew(mk(domain.StateRunning, 0, false), now) {
		t.Fatal("expected invalid StateChangedAt not to skip renew")
	}
	if skipFreshSandboxRenew(mk(domain.StateHibernated, 5*time.Second, true), now) {
		t.Fatal("expected non-running state not to skip renew")
	}
}
