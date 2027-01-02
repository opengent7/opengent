package lifecycle

import (
	"context"
	"errors"
	"testing"
)

func TestQueueBatchMethodsNilQueueAndEmptyInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var nilQueue *Queue
	unstartedQueue := &Queue{}

	queues := []struct {
		name string
		q    *Queue
	}{
		{name: "nil_queue", q: nilQueue},
		{name: "nil_client", q: unstartedQueue},
	}

	for _, tc := range queues {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.q.EnqueueTargetMigrations(ctx, nil); err != nil {
				t.Fatalf("EnqueueTargetMigrations(empty) = %v, want nil", err)
			}
			if err := tc.q.EnqueueTargetMigrations(ctx, []TargetMigrationArgs{}); err != nil {
				t.Fatalf("EnqueueTargetMigrations(zero-len) = %v, want nil", err)
			}
			if err := tc.q.EnqueueTargetMigrations(ctx, []TargetMigrationArgs{{TenantID: "tnt_1", MigrationID: "mig_1"}}); !errors.Is(err, ErrQueueNotStarted) {
				t.Fatalf("EnqueueTargetMigrations(non-empty) = %v, want ErrQueueNotStarted", err)
			}

			if err := tc.q.EnqueueCapabilityDrainReleaseMany(ctx, nil); err != nil {
				t.Fatalf("EnqueueCapabilityDrainReleaseMany(empty) = %v, want nil", err)
			}
			if err := tc.q.EnqueueCapabilityDrainReleaseMany(ctx, []CapabilityDrainReleaseArgs{{TenantID: "tnt_1", InstanceID: "ins_1", Holder: "h1"}}); !errors.Is(err, ErrQueueNotStarted) {
				t.Fatalf("EnqueueCapabilityDrainReleaseMany(non-empty) = %v, want ErrQueueNotStarted", err)
			}

			if err := tc.q.EnqueueEvalTrialDrives(ctx, nil, nil); err != nil {
				t.Fatalf("EnqueueEvalTrialDrives(empty) = %v, want nil", err)
			}
			if err := tc.q.EnqueueEvalTrialDrives(ctx, []string{"tnt_1"}, []string{"evt_1"}); !errors.Is(err, ErrQueueNotStarted) {
				t.Fatalf("EnqueueEvalTrialDrives(non-empty) = %v, want ErrQueueNotStarted", err)
			}
			if err := tc.q.EnqueueEvalTrialDrives(ctx, []string{"tnt_1"}, nil); err == nil {
				t.Fatal("EnqueueEvalTrialDrives(mismatched lengths) = nil, want error")
			}
		})
	}
}
