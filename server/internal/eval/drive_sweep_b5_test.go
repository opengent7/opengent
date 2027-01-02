package eval

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeBatchDriveQueue struct {
	batchCalls    int
	singleCalls   int
	gotTenantIDs  []string
	gotTrialIDs   []string
	batchErr      error
	onBatchCalled func()
}

func (*fakeBatchDriveQueue) EnqueueEvalTrialDriveTx(context.Context, pgx.Tx, string, string) error {
	return nil
}

func (q *fakeBatchDriveQueue) EnqueueEvalTrialDrive(context.Context, string, string) error {
	q.singleCalls++
	return nil
}

func (q *fakeBatchDriveQueue) EnqueueEvalTrialDrives(_ context.Context, tenantIDs, trialIDs []string) error {
	q.batchCalls++
	if q.onBatchCalled != nil {
		q.onBatchCalled()
	}
	q.gotTenantIDs = append([]string(nil), tenantIDs...)
	q.gotTrialIDs = append([]string(nil), trialIDs...)
	return q.batchErr
}

func TestSweepPendingAsyncDrives_UsesBatchEnqueuerWhenSupported(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	t.Run("non_empty_calls_batch_once_outside_read_tx", func(t *testing.T) {
		pending := []sqlc.ListPendingAsyncEvalTrialsRow{
			{TenantID: "tnt_1", ID: "evt_1"},
			{TenantID: "tnt_2", ID: "evt_2"},
			{TenantID: "tnt_1", ID: "evt_3"},
		}
		for _, mode := range evalStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &evalReadFakeDB{pending: pending}
				st, base := mode.make(db)
				q := &fakeBatchDriveQueue{
					onBatchCalled: func() {
						if base.inBatch.Load() {
							t.Errorf("EnqueueEvalTrialDrives invoked inside read-batch callback")
						}
					},
				}
				svc := NewService(Options{Store: st, DriveQueue: q})
				if err := svc.SweepPendingAsyncDrives(context.Background(), now); err != nil {
					t.Fatalf("SweepPendingAsyncDrives: %v", err)
				}
				if q.batchCalls != 1 || q.singleCalls != 0 {
					t.Fatalf("batchCalls=%d singleCalls=%d, want 1/0", q.batchCalls, q.singleCalls)
				}
				if !reflect.DeepEqual(q.gotTenantIDs, []string{"tnt_1", "tnt_2", "tnt_1"}) ||
					!reflect.DeepEqual(q.gotTrialIDs, []string{"evt_1", "evt_2", "evt_3"}) {
					t.Fatalf("got tenants=%v trials=%v", q.gotTenantIDs, q.gotTrialIDs)
				}
			})
		}
	})

	t.Run("empty_skips_batch_call", func(t *testing.T) {
		db := &evalReadFakeDB{pending: nil}
		st, _ := evalStoreModes()[0].make(db)
		q := &fakeBatchDriveQueue{}
		svc := NewService(Options{Store: st, DriveQueue: q})
		if err := svc.SweepPendingAsyncDrives(context.Background(), now); err != nil {
			t.Fatalf("SweepPendingAsyncDrives empty: %v", err)
		}
		if q.batchCalls != 0 || q.singleCalls != 0 {
			t.Fatalf("expected 0 enqueue calls on empty list, got batch=%d single=%d", q.batchCalls, q.singleCalls)
		}
	})

	t.Run("batch_error_propagated", func(t *testing.T) {
		boom := errors.New("river insert many failed")
		db := &evalReadFakeDB{pending: []sqlc.ListPendingAsyncEvalTrialsRow{{TenantID: "tnt_1", ID: "evt_1"}}}
		st, _ := evalStoreModes()[0].make(db)
		q := &fakeBatchDriveQueue{batchErr: boom}
		svc := NewService(Options{Store: st, DriveQueue: q})
		if err := svc.SweepPendingAsyncDrives(context.Background(), now); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})
}
