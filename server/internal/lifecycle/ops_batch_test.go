package lifecycle

import (
	"context"
	"errors"
	"testing"
)

func TestQueueEnqueueOperationsTxNilQueueAndEmptyInput(t *testing.T) {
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
			if err := tc.q.EnqueueOperationsTx(ctx, nil, "tnt_1", nil); err != nil {
				t.Fatalf("EnqueueOperationsTx(nil) = %v, want nil", err)
			}
			if err := tc.q.EnqueueOperationsTx(ctx, nil, "tnt_1", []string{}); err != nil {
				t.Fatalf("EnqueueOperationsTx(empty) = %v, want nil", err)
			}
			if err := tc.q.EnqueueOperationsTx(ctx, nil, "tnt_1", []string{"op_1", "op_2"}); !errors.Is(err, ErrQueueNotStarted) {
				t.Fatalf("EnqueueOperationsTx(non-empty) = %v, want ErrQueueNotStarted", err)
			}
		})
	}
}
