package lifecycle

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSnapshotResumeStateRespectsDesiredStopped(t *testing.T) {
	got := snapshotResumeState(
		sqlc.Operation{ResumeState: string(domain.StateHibernated)},
		sqlc.AgentInstance{DesiredState: "stopped"},
	)
	if got != domain.StateStopped {
		t.Fatalf("snapshotResumeState(hibernated, desired=stopped) = %q, want %q", got, domain.StateStopped)
	}
	got = snapshotResumeState(
		sqlc.Operation{ResumeState: string(domain.StateHibernated)},
		sqlc.AgentInstance{DesiredState: "hibernated"},
	)
	if got != domain.StateHibernated {
		t.Fatalf("snapshotResumeState(hibernated, desired=hibernated) = %q, want %q", got, domain.StateHibernated)
	}
}
