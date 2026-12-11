package service

import (
	"context"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func PruneRequestState(ctx context.Context, s Store, now time.Time) error {
	if _, err := pruneBatched(ctx, s, store.Scope{Platform: true}, func(q *sqlc.Queries) (int64, error) {
		return q.PruneExpiredHTTPIdempotency(ctx, ts(now))
	}); err != nil {
		return fmt.Errorf("prune expired http idempotency responses: %w", err)
	}
	return s.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		if err := q.PruneExpiredOIDCStates(ctx, ts(now)); err != nil {
			return fmt.Errorf("prune expired oidc states: %w", err)
		}
		if err := q.PruneOIDCVerifications(ctx, ts(now)); err != nil {
			return fmt.Errorf("prune oidc verifications: %w", err)
		}
		return nil
	})
}
