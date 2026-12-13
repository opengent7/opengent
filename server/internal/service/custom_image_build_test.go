package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/service/variantretry"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type errStore struct{ err error }

func (s errStore) Queries() *sqlc.Queries { return nil }
func (s errStore) WithTx(context.Context, func(q *sqlc.Queries) error) error {
	return s.err
}

func (s errStore) WithScope(context.Context, store.Scope, func(q *sqlc.Queries) error) error {
	return s.err
}

func (s errStore) WithScopeTx(context.Context, store.Scope, func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.err
}

func TestImageBuildServiceNilCancelDoesNotPanic(_ *testing.T) {
	var svc *ImageBuildService
	svc.Cancel(context.Background(), "nod_1", "cib_1")
	svc.clearVariantFail("cib_1")
}

func TestFailVariantBuildPreservesRetryStateOnDBError(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	wantErr := errors.New("db write timeout")
	svc := &ImageBuildService{
		store: errStore{err: wantErr},
	}
	svc.variantRetries.Seed("cib_1", variantretry.State{Attempts: 5, FirstAttempt: now.Add(-10 * time.Minute), NextRetry: now})
	err := svc.failVariantBuild(context.Background(), sqlc.CustomImageBuild{ID: "cib_1", TenantID: "tnt_1"}, "failed", now)
	if !errors.Is(err, wantErr) {
		t.Fatalf("failVariantBuild err = %v, want %v", err, wantErr)
	}
	fs, ok := svc.variantRetries.Lookup("cib_1")
	if !ok || fs.Attempts != 5 {
		t.Fatalf("variantRetries should be preserved after DB failure, got ok=%v state=%+v", ok, fs)
	}
}

func TestRecordVariantFailSkippedAfterConcurrentCancel(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	svc := &ImageBuildService{}
	b := sqlc.CustomImageBuild{ID: "cib_cancel_mid_synth", TenantID: "tnt_1"}
	tok := svc.variantRetries.Begin(b.ID)
	defer svc.variantRetries.End(b.ID, tok)

	// CancelBuild runs while synthesis is in flight.
	svc.clearVariantFail(b.ID)

	outcome := svc.recordVariantFailIfQueued(context.Background(), b, tok, variantretry.State{
		TenantID:     b.TenantID,
		Attempts:     1,
		FirstAttempt: now,
		NextRetry:    now.Add(30 * time.Second),
	}, now)
	if outcome != variantretry.OutcomeCancelled {
		t.Fatalf("expected cancelled in-flight synthesis not to re-record failure state, got outcome=%v", outcome)
	}
	if _, exists := svc.variantRetries.Lookup(b.ID); exists {
		t.Fatalf("variantRetries should remain empty for cancelled build %s", b.ID)
	}
}

func TestRecordVariantFailDoesNotInsertOnStatusQueryError(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	existing := variantretry.State{
		TenantID:     "tnt_1",
		Attempts:     2,
		FirstAttempt: now.Add(-2 * time.Minute),
		NextRetry:    now.Add(1 * time.Minute),
	}
	svc := &ImageBuildService{
		store: errStore{err: errors.New("db timeout")},
	}
	svc.variantRetries.Seed("cib_existing", existing)

	// Unknown status for a build without an entry must NOT insert a new record (prevents cross-replica cancel leak).
	bNew := sqlc.CustomImageBuild{ID: "cib_new", TenantID: "tnt_1"}
	tokNew := svc.variantRetries.Begin(bNew.ID)
	defer svc.variantRetries.End(bNew.ID, tokNew)
	outcome := svc.recordVariantFailIfQueued(context.Background(), bNew, tokNew, variantretry.State{
		TenantID:     bNew.TenantID,
		Attempts:     1,
		FirstAttempt: now,
		NextRetry:    now.Add(30 * time.Second),
	}, now)
	if outcome != variantretry.OutcomeUnknownStatus {
		t.Fatalf("new build on status error: got outcome=%v, want OutcomeUnknownStatus", outcome)
	}
	if _, exists := svc.variantRetries.Lookup(bNew.ID); exists {
		t.Fatalf("variantRetries must not insert entry when queued status could not be confirmed")
	}

	// Unknown status for a build that already has backoff state must preserve the existing state.
	bExisting := sqlc.CustomImageBuild{ID: "cib_existing", TenantID: "tnt_1"}
	tokExisting := svc.variantRetries.Begin(bExisting.ID)
	defer svc.variantRetries.End(bExisting.ID, tokExisting)
	outcome = svc.recordVariantFailIfQueued(context.Background(), bExisting, tokExisting, variantretry.State{
		TenantID:     bExisting.TenantID,
		Attempts:     3,
		FirstAttempt: existing.FirstAttempt,
		NextRetry:    now.Add(5 * time.Minute),
	}, now)
	if outcome != variantretry.OutcomeUnknownStatus {
		t.Fatalf("existing build on status error: got outcome=%v, want OutcomeUnknownStatus", outcome)
	}
	got, exists := svc.variantRetries.Lookup(bExisting.ID)
	if !exists || got != existing {
		t.Fatalf("existing backoff state should be preserved on status error, got exists=%v state=%+v want=%+v", exists, got, existing)
	}
}

func TestPruneVariantFailsRemovesExpiredEntriesOnSweep(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	svc := &ImageBuildService{}
	svc.variantRetries.Seed("cib_old", variantretry.State{TenantID: "tnt_1", Attempts: 2, FirstAttempt: now.Add(-25 * time.Hour), NextRetry: now})
	svc.variantRetries.Seed("cib_fresh", variantretry.State{TenantID: "tnt_1", Attempts: 1, FirstAttempt: now.Add(-10 * time.Minute), NextRetry: now})
	svc.pruneVariantFails(context.Background(), now)
	if _, exists := svc.variantRetries.Lookup("cib_old"); exists {
		t.Fatalf("expected expired entry cib_old to be pruned on sweep")
	}
	if _, exists := svc.variantRetries.Lookup("cib_fresh"); !exists {
		t.Fatalf("expected fresh entry cib_fresh to remain")
	}
}
