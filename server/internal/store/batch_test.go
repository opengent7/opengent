package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeBatchTx struct {
	pgx.Tx
	sentBatches int
	lastBatch   *pgx.Batch
	results     *fakeBatchResults
}

func (f *fakeBatchTx) SendBatch(_ context.Context, b *pgx.Batch) pgx.BatchResults {
	f.sentBatches++
	f.lastBatch = b
	return f.results
}

type fakeBatchResults struct {
	pgx.BatchResults
	rows   []pgx.Row
	idx    int
	closed bool
}

func (f *fakeBatchResults) QueryRow() pgx.Row {
	row := f.rows[f.idx]
	f.idx++
	return row
}

func (f *fakeBatchResults) Close() error {
	f.closed = true
	return nil
}

type fakeRow struct {
	val []byte
	err error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*[]byte) = r.val
	return nil
}

func TestBatchPipelinesSingleRoundTrip(t *testing.T) {
	results := &fakeBatchResults{
		rows: []pgx.Row{
			fakeRow{val: []byte(`{"effort_rounding":"down"}`)},
			fakeRow{val: []byte(`{"pii_masking":true}`)},
		},
	}
	tx := &fakeBatchTx{results: results}

	var gotSettings, gotPolicy []byte
	err := Batch(context.Background(), tx, nil,
		func(q *sqlc.Queries) error {
			raw, err := q.GetModelGatewaySettings(context.Background())
			if err != nil {
				return fmt.Errorf("settings: %w", err)
			}
			gotSettings = raw
			return nil
		},
		func(q *sqlc.Queries) error {
			raw, err := q.GetTenantSecurityPolicy(context.Background(), "t_1")
			if err != nil {
				return fmt.Errorf("policy: %w", err)
			}
			gotPolicy = raw
			return nil
		},
	)
	if err != nil {
		t.Fatalf("Batch failed: %v", err)
	}
	if tx.sentBatches != 1 {
		t.Fatalf("sentBatches=%d, want 1", tx.sentBatches)
	}
	if tx.lastBatch.Len() != 2 {
		t.Fatalf("batch.Len()=%d, want 2", tx.lastBatch.Len())
	}
	if !results.closed {
		t.Fatalf("expected BatchResults to be closed")
	}
	if string(gotSettings) != `{"effort_rounding":"down"}` || string(gotPolicy) != `{"pii_masking":true}` {
		t.Fatalf("unexpected scanned values: %q %q", gotSettings, gotPolicy)
	}
}

func TestBatchPropagatesErrorAndCloses(t *testing.T) {
	boom := errors.New("boom")
	results := &fakeBatchResults{
		rows: []pgx.Row{
			fakeRow{err: boom},
			fakeRow{val: []byte(`{}`)},
		},
	}
	tx := &fakeBatchTx{results: results}

	err := Batch(context.Background(), tx, nil,
		func(q *sqlc.Queries) error {
			_, err := q.GetModelGatewaySettings(context.Background())
			return err
		},
		func(q *sqlc.Queries) error {
			_, err := q.GetTenantSecurityPolicy(context.Background(), "t_1")
			return err
		},
	)
	if !errors.Is(err, boom) {
		t.Fatalf("err=%v, want %v", err, boom)
	}
	if !results.closed {
		t.Fatalf("expected BatchResults to be closed on error")
	}
}

type fakeSeqDB struct {
	calls int
}

func (f *fakeSeqDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (f *fakeSeqDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, nil
}

func (f *fakeSeqDB) QueryRow(context.Context, string, ...any) pgx.Row {
	f.calls++
	return fakeRow{val: []byte(`{}`)}
}

func TestBatchFallsBackWhenTxNil(t *testing.T) {
	db := &fakeSeqDB{}
	q := sqlc.New(db)
	err := Batch(context.Background(), nil, q,
		func(q *sqlc.Queries) error {
			_, err := q.GetModelGatewaySettings(context.Background())
			return err
		},
		func(q *sqlc.Queries) error {
			_, err := q.GetTenantSecurityPolicy(context.Background(), "t_1")
			return err
		},
	)
	if err != nil {
		t.Fatalf("Batch fallback failed: %v", err)
	}
	if db.calls != 2 {
		t.Fatalf("calls=%d, want 2", db.calls)
	}
}

func TestWithScopeReadBatchRejectsNilStep(t *testing.T) {
	s := &Store{}
	if err := s.WithScopeReadBatch(context.Background(), Scope{}, nil); err == nil {
		t.Fatal("expected error for nil step / nil pool")
	}
}
