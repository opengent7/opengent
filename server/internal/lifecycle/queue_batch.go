package lifecycle

import (
	"context"
	"fmt"

	"github.com/riverqueue/river"
)

func (q *Queue) enqueueManyChunked(ctx context.Context, params []river.InsertManyParams, label string) error {
	if q == nil || q.client == nil {
		return ErrQueueNotStarted
	}
	if len(params) == 0 {
		return nil
	}
	for start := 0; start < len(params); start += insertManyChunkSize {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		end := min(start+insertManyChunkSize, len(params))
		if _, err := q.client.InsertMany(ctx, params[start:end]); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
	}
	return nil
}

func (q *Queue) EnqueueCapabilityDrainReleaseMany(ctx context.Context, items []CapabilityDrainReleaseArgs) error {
	if len(items) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, len(items))
	for i, item := range items {
		params[i] = river.InsertManyParams{Args: item}
	}
	return q.enqueueManyChunked(ctx, params, "enqueue capability drain release")
}

func (q *Queue) EnqueueTargetMigrations(ctx context.Context, items []TargetMigrationArgs) error {
	if q == nil || q.client == nil || len(items) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, len(items))
	for i, item := range items {
		params[i] = river.InsertManyParams{Args: item}
	}
	return q.enqueueManyChunked(ctx, params, "enqueue target migrations")
}

func (q *Queue) EnqueueEvalTrialDrives(ctx context.Context, tenantIDs, trialIDs []string) error {
	if len(tenantIDs) != len(trialIDs) {
		return fmt.Errorf("enqueue eval trial drives: mismatched slice lengths (%d != %d)", len(tenantIDs), len(trialIDs))
	}
	if len(trialIDs) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, len(trialIDs))
	for i := range trialIDs {
		params[i] = river.InsertManyParams{
			Args: EvalTrialDriveArgs{TenantID: tenantIDs[i], TrialID: trialIDs[i]},
		}
	}
	return q.enqueueManyChunked(ctx, params, "enqueue eval trial drives")
}
