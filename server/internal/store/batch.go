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

// Batch pipelines independent single-query sqlc steps into one pgx.Batch round-trip when tx != nil.
// When tx == nil (for example in unit tests backed by mock stores) or only one step is given,
// steps execute sequentially against q.
//
// Each step MUST issue at most one query against its *sqlc.Queries argument, and any error
// wrapping must preserve the underlying query error (e.g. fmt.Errorf("...: %w", err)).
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
	repDB := &batchReplayDBTX{br: br, limit: batch.Len()}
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
	br    pgx.BatchResults
	used  int
	limit int
}

func (r *batchReplayDBTX) consume() error {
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
