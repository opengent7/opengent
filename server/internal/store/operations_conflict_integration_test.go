//go:build integration

package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCreateOperationConflictKeepsTransactionUsable(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	a, _, userID := seedLifecyclePolicyReferences(t, s)

	op := func(status string) sqlc.CreateOperationParams {
		return sqlc.CreateOperationParams{
			ID: ids.New(ids.Operation), TenantID: a.tenantID, ProjectID: a.projectID, InstanceID: a.instanceID,
			Type: "stop", Status: status, ActorType: "system",
		}
	}
	err := s.WithScopeTx(ctx, Scope{TenantID: a.tenantID, UserID: userID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateOperation(ctx, op("pending")); err != nil {
			return err
		}
		if _, err := q.CreateOperation(ctx, op("pending")); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("second active operation: got %v, want ErrNoRows", err)
		}
		_, err := q.CreateOperation(ctx, op("succeeded"))
		return err
	})
	if err != nil {
		t.Fatalf("transaction after a skipped operation: %v", err)
	}
	var active, total int
	if err := s.WithScopeTx(ctx, Scope{TenantID: a.tenantID, UserID: userID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status IN ('pending','running')), count(*) FROM operations WHERE instance_id=$1`,
			a.instanceID).Scan(&active, &total)
	}); err != nil {
		t.Fatal(err)
	}
	if active != 1 || total != 2 {
		t.Fatalf("operations: active=%d total=%d, want 1/2", active, total)
	}
}
