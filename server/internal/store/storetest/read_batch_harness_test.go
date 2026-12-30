package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type harnessFakeRow struct {
	val []byte
	err error
}

func (r harnessFakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*[]byte) = r.val
	return nil
}

type harnessFakeDB struct {
	results map[string][]byte
	calls   []string
	err     error
}

func (d *harnessFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.calls = append(d.calls, sql)
	return pgconn.CommandTag{}, d.err
}

func (d *harnessFakeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	d.calls = append(d.calls, sql)
	return nil, d.err
}

func (d *harnessFakeDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	d.calls = append(d.calls, sql)
	if d.err != nil {
		return harnessFakeRow{err: d.err}
	}
	for k, v := range d.results {
		if strings.Contains(sql, k) {
			return harnessFakeRow{val: v}
		}
	}
	return harnessFakeRow{err: pgx.ErrNoRows}
}

func TestRunReadBatchCaptureDispatchReplay(t *testing.T) {
	db := &harnessFakeDB{
		results: map[string][]byte{
			"GetModelGatewaySettings": []byte(`{"a":1}`),
			"GetTenantSecurityPolicy": []byte(`{"b":2}`),
		},
	}
	dispatched := 0
	countCalls := 0
	counting := &CountingDBTX{DB: db, OnCall: func() { countCalls++ }}

	var gotSettings, gotPolicy []byte
	err := RunReadBatch(counting, func(captured []CapturedQuery) error {
		dispatched = len(captured)
		return nil
	},
		func(q *sqlc.Queries) error {
			raw, err := q.GetModelGatewaySettings(context.Background())
			if err != nil {
				return err
			}
			gotSettings = raw
			return nil
		},
		func(q *sqlc.Queries) error {
			raw, err := q.GetTenantSecurityPolicy(context.Background(), "tnt_1")
			if err != nil {
				return err
			}
			gotPolicy = raw
			return nil
		},
	)
	if err != nil {
		t.Fatalf("RunReadBatch failed: %v", err)
	}
	if dispatched != 2 || countCalls != 2 || len(db.calls) != 2 {
		t.Fatalf("dispatched=%d countCalls=%d dbCalls=%d, want 2/2/2", dispatched, countCalls, len(db.calls))
	}
	if string(gotSettings) != `{"a":1}` || string(gotPolicy) != `{"b":2}` {
		t.Fatalf("unexpected values: %q %q", gotSettings, gotPolicy)
	}
}

func TestRunReadBatchGuards(t *testing.T) {
	t.Run("empty_steps_skips_dispatch", func(t *testing.T) {
		called := false
		if err := RunReadBatch(&harnessFakeDB{}, func([]CapturedQuery) error { called = true; return nil }); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if called {
			t.Fatal("onDispatch should not run for empty steps")
		}
	})

	t.Run("zero_queued_steps_skips_dispatch", func(t *testing.T) {
		called := false
		err := RunReadBatch(&harnessFakeDB{}, func([]CapturedQuery) error { called = true; return nil }, func(*sqlc.Queries) error { return nil })
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if called {
			t.Fatal("onDispatch should not run when 0 queries queued")
		}
	})

	t.Run("nil_step_rejected", func(t *testing.T) {
		err := RunReadBatch(&harnessFakeDB{}, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "step 0 is nil") {
			t.Fatalf("got %v, want step 0 is nil", err)
		}
	})

	t.Run("multi_query_step_rejected", func(t *testing.T) {
		err := RunReadBatch(&harnessFakeDB{}, nil, func(q *sqlc.Queries) error {
			_, _ = q.GetModelGatewaySettings(context.Background())
			_, _ = q.GetTenantSecurityPolicy(context.Background(), "tnt_1")
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "queued 2 queries (max 1)") {
			t.Fatalf("got %v, want queued 2 queries error", err)
		}
	})

	t.Run("dispatch_error_aborts_replay", func(t *testing.T) {
		boom := errors.New("begin tx: canceled")
		db := &harnessFakeDB{}
		err := RunReadBatch(db, func([]CapturedQuery) error { return boom }, func(q *sqlc.Queries) error {
			_, err := q.GetModelGatewaySettings(context.Background())
			return err
		})
		if !errors.Is(err, boom) {
			t.Fatalf("got %v, want %v", err, boom)
		}
		if len(db.calls) != 0 {
			t.Fatalf("db should not be called when dispatch fails, got %d calls", len(db.calls))
		}
	})

	t.Run("replay_nondeterministic_step_rejected", func(t *testing.T) {
		db := &harnessFakeDB{results: map[string][]byte{"GetModelGatewaySettings": []byte(`{}`)}}
		pass := 0
		err := RunReadBatch(db, nil, func(q *sqlc.Queries) error {
			pass++
			if pass == 1 {
				_, err := q.GetModelGatewaySettings(context.Background())
				return err
			}
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "consumed 0 queries on replay, want 1") {
			t.Fatalf("got %v, want replay consumption mismatch", err)
		}
	})

	t.Run("replay_sql_mismatch_rejected", func(t *testing.T) {
		db := &harnessFakeDB{results: map[string][]byte{"GetTenantSecurityPolicy": []byte(`{}`)}}
		pass := 0
		err := RunReadBatch(db, nil, func(q *sqlc.Queries) error {
			pass++
			if pass == 1 {
				_, err := q.GetModelGatewaySettings(context.Background())
				return err
			}
			_, err := q.GetTenantSecurityPolicy(context.Background(), "tnt_1")
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "replay SQL mismatch") {
			t.Fatalf("got %v, want replay SQL mismatch", err)
		}
	})
}
