package service

import (
	"context"
	"time"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// PruneRequestState removes expired encrypted responses and one-time login challenges.
func PruneRequestState(ctx context.Context, s Store, now time.Time) error {
	return s.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		if _, err := q.PruneExpiredHTTPIdempotency(ctx, ts(now)); err != nil {
			return err
		}
		if err := q.PruneExpiredOIDCStates(ctx, ts(now)); err != nil {
			return err
		}
		return q.PruneOIDCVerifications(ctx, ts(now))
	})
}
