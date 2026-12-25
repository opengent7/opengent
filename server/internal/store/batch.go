package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errBatchQueued = errors.New("store: sqlc query queued into pgx.Batch")

// external: sqlc methods cannot construct a pgx.Batch directly, so WithScopeReadBatch executes each step twice (capture then replay); steps must be non-nil, deterministic, and side-effect-free during capture.
func (s *Store) WithScopeReadBatch(ctx context.Context, scope Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	if s == nil || s.pool == nil {
		return errors.New("store pool is nil")
	}
	scope.ReadOnly = true

	batch := &pgx.Batch{}
	batch.Queue(scopeBeginSQL(scope))
	batch.Queue(setScopeSQL, scope.TenantID, scope.UserID, scopePlatformArg(scope))

	capDB := &batchCaptureDBTX{batch: batch}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	queryCount := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := batch.Len()
		err := step(capQ)
		if err != nil && !errors.Is(err, errBatchQueued) {
			return err
		}
		after := batch.Len()
		if after-before > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, after-before)
		}
		capturedCounts[i] = after - before
		queryCount += after - before
	}
	if queryCount == 0 {
		return nil
	}
	batch.Queue("commit")

	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer conn.Release()

	pgxConn := conn.Conn()
	br := pgxConn.SendBatch(ctx, batch)
	brClosed := false
	defer func() {
		if !brClosed {
			_ = br.Close()
		}
		cleanupTxConn(ctx, pgxConn)
	}()

	if _, err := br.Exec(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	if _, err := br.Exec(); err != nil {
		return fmt.Errorf("set scope: %w", err)
	}

	repDB := &batchReplayDBTX{br: br, limit: queryCount}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		repDB.stepIdx = i
		repDB.stepExpected = capturedCounts[i]
		repDB.stepLimit = usedBefore + capturedCounts[i]
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	if repDB.used != queryCount {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, queryCount)
	}

	tag, commitErr := br.Exec()
	closeErr := br.Close()
	brClosed = true
	if commitErr != nil {
		return fmt.Errorf("commit tx: %w", commitErr)
	}
	if tag.String() == "ROLLBACK" {
		return fmt.Errorf("commit tx: %w", pgx.ErrTxCommitRollback)
	}
	if tag.String() != "COMMIT" {
		return fmt.Errorf("commit tx: unexpected command tag %q", tag.String())
	}
	if closeErr != nil {
		return fmt.Errorf("close scope read batch: %w", closeErr)
	}
	return nil
}

func Batch(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	if tx == nil || len(steps) == 1 {
		for _, step := range steps {
			if err := step(q); err != nil {
				return err
			}
		}
		return nil
	}
	batch := &pgx.Batch{}
	capDB := &batchCaptureDBTX{batch: batch}
	capQ := sqlc.New(capDB)
	stepQueued := make([]bool, len(steps))
	for i, step := range steps {
		before := batch.Len()
		err := step(capQ)
		if err != nil && !errors.Is(err, errBatchQueued) {
			return err
		}
		after := batch.Len()
		if after-before > 1 {
			return fmt.Errorf("store.Batch: step %d queued %d queries (max 1)", i, after-before)
		}
		stepQueued[i] = after > before
	}
	if batch.Len() == 0 {
		return nil
	}
	br := tx.SendBatch(ctx, batch)
	repDB := &batchReplayDBTX{br: br, limit: batch.Len(), stepLimit: -1}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		if !stepQueued[i] {
			continue
		}
		if err := step(repQ); err != nil {
			_ = br.Close()
			return err
		}
	}
	return br.Close()
}

type batchCaptureDBTX struct {
	batch *pgx.Batch
}

func (c *batchCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.batch.Queue(sql, args...)
	return pgconn.CommandTag{}, errBatchQueued
}

func (c *batchCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.batch.Queue(sql, args...)
	return nil, errBatchQueued
}

func (c *batchCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.batch.Queue(sql, args...)
	return batchCaptureRow{}
}

type batchCaptureRow struct{}

func (batchCaptureRow) Scan(_ ...any) error { return errBatchQueued }

type batchReplayDBTX struct {
	br           pgx.BatchResults
	used         int
	limit        int
	stepLimit    int
	stepIdx      int
	stepExpected int
}

func (r *batchReplayDBTX) consume() error {
	if r.stepLimit >= 0 && r.used >= r.stepLimit {
		return fmt.Errorf("store.Batch: step %d issued more queries on replay than captured (%d)", r.stepIdx, r.stepExpected)
	}
	if r.used >= r.limit {
		return fmt.Errorf("store.Batch: step issued more queries than queued (%d)", r.limit)
	}
	r.used++
	return nil
}

func (r *batchReplayDBTX) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	if err := r.consume(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.br.Exec()
}

func (r *batchReplayDBTX) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	if err := r.consume(); err != nil {
		return nil, err
	}
	return r.br.Query()
}

func (r *batchReplayDBTX) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	if err := r.consume(); err != nil {
		return batchErrorRow{err: err}
	}
	return r.br.QueryRow()
}

type batchErrorRow struct{ err error }

func (r batchErrorRow) Scan(_ ...any) error { return r.err }
