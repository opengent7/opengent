package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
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
