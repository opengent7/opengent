package storetest

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var ErrBatchQueued = errors.New("storetest: sqlc query queued into read batch")

type QueryKind string

const (
	QueryKindExec     QueryKind = "exec"
	QueryKindQuery    QueryKind = "query"
	QueryKindQueryRow QueryKind = "query_row"
)

type CapturedQuery struct {
	Kind QueryKind
	SQL  string
	Args []any
}

type CaptureDBTX struct {
	Queries []CapturedQuery
}

func (c *CaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.Queries = append(c.Queries, CapturedQuery{Kind: QueryKindExec, SQL: sql, Args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, ErrBatchQueued
}

func (c *CaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.Queries = append(c.Queries, CapturedQuery{Kind: QueryKindQuery, SQL: sql, Args: append([]any(nil), args...)})
	return nil, ErrBatchQueued
}

func (c *CaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.Queries = append(c.Queries, CapturedQuery{Kind: QueryKindQueryRow, SQL: sql, Args: append([]any(nil), args...)})
	return captureRow{}
}

type captureRow struct{}

func (captureRow) Scan(_ ...any) error { return ErrBatchQueued }

type ReplayDBTX struct {
	DB       sqlc.DBTX
	Captured []CapturedQuery
	Used     int

	hasStepLimit bool
	stepLimit    int
	stepIdx      int
	stepExpected int
}

func (r *ReplayDBTX) nextCaptured(kind QueryKind, sql string) (CapturedQuery, error) {
	if r.hasStepLimit && r.Used >= r.stepLimit {
		return CapturedQuery{}, fmt.Errorf("store.WithScopeReadBatch: step %d issued more queries on replay than captured (%d)", r.stepIdx, r.stepExpected)
	}
	if r.Used >= len(r.Captured) {
		return CapturedQuery{}, fmt.Errorf("store.WithScopeReadBatch: replay issued more queries than captured (%d)", len(r.Captured))
	}
	q := r.Captured[r.Used]
	r.Used++
	if q.Kind != "" && q.Kind != kind {
		return CapturedQuery{}, fmt.Errorf("store.WithScopeReadBatch: replay query kind mismatch: got %q, want %q", kind, q.Kind)
	}
	if sql != "" && q.SQL != sql {
		return CapturedQuery{}, fmt.Errorf("store.WithScopeReadBatch: replay SQL mismatch: got %q, want %q", sql, q.SQL)
	}
	return q, nil
}

func (r *ReplayDBTX) Exec(ctx context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured(QueryKindExec, sql)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.DB.Exec(ctx, q.SQL, q.Args...)
}

func (r *ReplayDBTX) Query(ctx context.Context, sql string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured(QueryKindQuery, sql)
	if err != nil {
		return nil, err
	}
	return r.DB.Query(ctx, q.SQL, q.Args...)
}

func (r *ReplayDBTX) QueryRow(ctx context.Context, sql string, _ ...any) pgx.Row {
	q, err := r.nextCaptured(QueryKindQueryRow, sql)
	if err != nil {
		return replayErrorRow{err: err}
	}
	return r.DB.QueryRow(ctx, q.SQL, q.Args...)
}

type replayErrorRow struct{ err error }

func (r replayErrorRow) Scan(_ ...any) error { return r.err }

type CountingDBTX struct {
	DB     sqlc.DBTX
	OnCall func()
}

func (c *CountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if c.OnCall != nil {
		c.OnCall()
	}
	return c.DB.Exec(ctx, sql, args...)
}

func (c *CountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if c.OnCall != nil {
		c.OnCall()
	}
	return c.DB.Query(ctx, sql, args...)
}

func (c *CountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if c.OnCall != nil {
		c.OnCall()
	}
	return c.DB.QueryRow(ctx, sql, args...)
}

func RunReadBatch(db sqlc.DBTX, onDispatch func(captured []CapturedQuery) error, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}

	capDB := &CaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.Queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, ErrBatchQueued) {
			return err
		}
		delta := len(capDB.Queries) - before
		if delta > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	if onDispatch != nil {
		if err := onDispatch(capDB.Queries); err != nil {
			return err
		}
	}

	repDB := &ReplayDBTX{
		DB:           db,
		Captured:     capDB.Queries,
		hasStepLimit: true,
	}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.Used
		repDB.stepIdx = i
		repDB.stepExpected = capturedCounts[i]
		repDB.stepLimit = usedBefore + capturedCounts[i]
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.Used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	if repDB.Used != totalQueued {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.Used, totalQueued)
	}
	return nil
}
