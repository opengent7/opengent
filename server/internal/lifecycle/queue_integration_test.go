//go:build integration

package lifecycle

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

func TestPeriodicCapabilitySyncDeduplicatesOnlyActiveJobs(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	url, terminate, err := storetest.StartPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(terminate)
	if err := store.Migrate(ctx, url, logger); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, url, 5, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	queue, _, err := NewQueue(db.Pool(), NewController(Options{Logger: logger}), 0, logger)
	if err != nil {
		t.Fatal(err)
	}

	insert := func() *rivertype.JobInsertResult {
		t.Helper()
		args, opts := periodicCapabilitySyncJob()
		result, err := queue.client.Insert(ctx, args, opts)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	legacy, err := queue.client.Insert(ctx, CapabilitySyncArgs{}, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state='completed', finalized_at=now() WHERE id=$1`, legacy.Job.ID); err != nil {
		t.Fatal(err)
	}
	first := insert()
	if first.UniqueSkippedAsDuplicate || first.Job.MaxAttempts != 3 {
		t.Fatalf("first insert after a legacy completed job: duplicate=%v max_attempts=%d", first.UniqueSkippedAsDuplicate, first.Job.MaxAttempts)
	}
	waitingDuplicate := insert()
	if !waitingDuplicate.UniqueSkippedAsDuplicate || waitingDuplicate.Job.ID != first.Job.ID {
		t.Fatalf("waiting duplicate: skipped=%v ids=%d/%d", waitingDuplicate.UniqueSkippedAsDuplicate, first.Job.ID, waitingDuplicate.Job.ID)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state='running' WHERE id=$1`, first.Job.ID); err != nil {
		t.Fatal(err)
	}
	runningDuplicate := insert()
	if !runningDuplicate.UniqueSkippedAsDuplicate || runningDuplicate.Job.ID != first.Job.ID {
		t.Fatalf("running duplicate: skipped=%v ids=%d/%d", runningDuplicate.UniqueSkippedAsDuplicate, first.Job.ID, runningDuplicate.Job.ID)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state='completed', finalized_at=now() WHERE id=$1`, first.Job.ID); err != nil {
		t.Fatal(err)
	}
	afterCompletion := insert()
	if afterCompletion.UniqueSkippedAsDuplicate || afterCompletion.Job.ID == first.Job.ID {
		t.Fatalf("insert after completion: skipped=%v ids=%d/%d", afterCompletion.UniqueSkippedAsDuplicate, first.Job.ID, afterCompletion.Job.ID)
	}
}
