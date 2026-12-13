package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
		variantFails: map[string]variantFailState{
			"cib_1": {attempts: 5, firstAttempt: now.Add(-10 * time.Minute), nextRetry: now},
		},
	}
	err := svc.failVariantBuild(context.Background(), sqlc.CustomImageBuild{ID: "cib_1", TenantID: "tnt_1"}, "failed", now)
	if !errors.Is(err, wantErr) {
		t.Fatalf("failVariantBuild err = %v, want %v", err, wantErr)
	}
	fs, ok := svc.variantFails["cib_1"]
	if !ok || fs.attempts != 5 {
		t.Fatalf("variantFails should be preserved after DB failure, got ok=%v state=%+v", ok, fs)
	}
}

func TestRecordVariantFailSkippedAfterConcurrentCancel(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	svc := &ImageBuildService{
		variantFails:    map[string]variantFailState{},
		variantInFlight: map[string]uint64{},
	}
	b := sqlc.CustomImageBuild{ID: "cib_cancel_mid_synth", TenantID: "tnt_1"}
	tok := svc.beginVariantSynth(b.ID)
	defer svc.endVariantSynth(b.ID, tok)

	// CancelBuild runs while synthesis is in flight.
	svc.clearVariantFail(b.ID)

	recorded, cancelled := svc.recordVariantFailIfQueued(context.Background(), b, tok, variantFailState{
		tenantID:     b.TenantID,
		attempts:     1,
		firstAttempt: now,
		nextRetry:    now.Add(30 * time.Second),
	}, now)
	if recorded || !cancelled {
		t.Fatalf("expected cancelled in-flight synthesis not to re-record failure state, got recorded=%v cancelled=%v", recorded, cancelled)
	}
	if _, exists := svc.variantFails[b.ID]; exists {
		t.Fatalf("variantFails should remain empty for cancelled build %s", b.ID)
	}
}

func TestRecordVariantFailDoesNotInsertOnStatusQueryError(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	existing := variantFailState{
		tenantID:     "tnt_1",
		attempts:     2,
		firstAttempt: now.Add(-2 * time.Minute),
		nextRetry:    now.Add(1 * time.Minute),
	}
	svc := &ImageBuildService{
		store:           errStore{err: errors.New("db timeout")},
		variantFails:    map[string]variantFailState{"cib_existing": existing},
		variantInFlight: map[string]uint64{},
	}

	// Unknown status for a build without an entry must NOT insert a new record (prevents cross-replica cancel leak).
	bNew := sqlc.CustomImageBuild{ID: "cib_new", TenantID: "tnt_1"}
	tokNew := svc.beginVariantSynth(bNew.ID)
	defer svc.endVariantSynth(bNew.ID, tokNew)
	recorded, cancelled := svc.recordVariantFailIfQueued(context.Background(), bNew, tokNew, variantFailState{
		tenantID:     bNew.TenantID,
		attempts:     1,
		firstAttempt: now,
		nextRetry:    now.Add(30 * time.Second),
	}, now)
	if recorded || cancelled {
		t.Fatalf("new build on status error: got recorded=%v cancelled=%v, want false/false", recorded, cancelled)
	}
	if _, exists := svc.variantFails[bNew.ID]; exists {
		t.Fatalf("variantFails must not insert entry when queued status could not be confirmed")
	}

	// Unknown status for a build that already has backoff state must preserve the existing state.
	bExisting := sqlc.CustomImageBuild{ID: "cib_existing", TenantID: "tnt_1"}
	tokExisting := svc.beginVariantSynth(bExisting.ID)
	defer svc.endVariantSynth(bExisting.ID, tokExisting)
	recorded, cancelled = svc.recordVariantFailIfQueued(context.Background(), bExisting, tokExisting, variantFailState{
		tenantID:     bExisting.TenantID,
		attempts:     3,
		firstAttempt: existing.firstAttempt,
		nextRetry:    now.Add(5 * time.Minute),
	}, now)
	if recorded || cancelled {
		t.Fatalf("existing build on status error: got recorded=%v cancelled=%v, want false/false", recorded, cancelled)
	}
	got, exists := svc.variantFails[bExisting.ID]
	if !exists || got != existing {
		t.Fatalf("existing backoff state should be preserved on status error, got exists=%v state=%+v want=%+v", exists, got, existing)
	}
}

func TestPruneVariantFailsRemovesExpiredEntriesOnSweep(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	svc := &ImageBuildService{
		variantFails: map[string]variantFailState{
			"cib_old":   {tenantID: "tnt_1", attempts: 2, firstAttempt: now.Add(-25 * time.Hour), nextRetry: now},
			"cib_fresh": {tenantID: "tnt_1", attempts: 1, firstAttempt: now.Add(-10 * time.Minute), nextRetry: now},
		},
		variantInFlight: map[string]uint64{},
	}
	svc.pruneVariantFails(context.Background(), now)
	if _, exists := svc.variantFails["cib_old"]; exists {
		t.Fatalf("expected expired entry cib_old to be pruned on sweep")
	}
	if _, exists := svc.variantFails["cib_fresh"]; !exists {
		t.Fatalf("expected fresh entry cib_fresh to remain")
	}
}
