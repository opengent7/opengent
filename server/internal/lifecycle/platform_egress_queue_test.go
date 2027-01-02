package lifecycle

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

func TestQueueInsertManyGuardsAndPlatformInstanceOpts(t *testing.T) {
	var nilQ *Queue
	if err := nilQ.insertMany(t.Context(), nil, "test"); !errors.Is(err, ErrQueueNotStarted) {
		t.Fatalf("nil queue err = %v, want ErrQueueNotStarted", err)
	}

	client, err := river.NewClient(riverpgxv5.New(nil), &river.Config{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	q := &Queue{client: client, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	if err := q.insertMany(t.Context(), nil, "empty"); err != nil {
		t.Fatalf("empty insertMany err = %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	params := []river.InsertManyParams{{Args: PlatformInstanceEgressSyncArgs{TenantID: "tnt_1", InstanceID: "ins_1"}}}
	if err := q.insertMany(ctx, params, "canceled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled insertMany err = %v, want context.Canceled", err)
	}

	opts := PlatformInstanceEgressSyncArgs{}.InsertOpts()
	if opts.Queue != QueuePlatformEgress || opts.MaxAttempts != 5 {
		t.Fatalf("InsertOpts = %+v", opts)
	}
	if len(opts.UniqueOpts.ByState) != 0 {
		t.Fatalf("PlatformInstanceEgressSyncArgs must not set River UniqueOpts.ByState (River v0.49 forces running state): %+v", opts.UniqueOpts)
	}
}
