package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type envBackfillRecordedInsert struct {
	Args         []EnvironmentProbeArgs
	Kinds        []string
	MaxAttempts  []int16
	Queues       []string
	UniqueKeys   [][]byte
	UniqueStates []int32
}

type envBackfillListCall struct {
	AfterTenantID string
	AfterID       string
	PageLimit     int32
}

type envBackfillVersionRow struct{}

func (envBackfillVersionRow) Scan(dest ...any) error {
	if len(dest) < 2 {
		return fmt.Errorf("unexpected version scan cols: %d", len(dest))
	}
	if s, ok := dest[0].(*string); ok {
		*s = "PostgreSQL 16.4"
	}
	switch v := dest[1].(type) {
	case *int32:
		*v = 160004
	case *int64:
		*v = 160004
	case *string:
		*v = "160004"
	}
	if len(dest) >= 3 {
		if b, ok := dest[2].(*bool); ok {
			*b = false
		}
	}
	return nil
}

type envBackfillStringRow struct {
	val string
	err error
}

func (r envBackfillStringRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("unexpected string row scan cols: %d", len(dest))
	}
	s, ok := dest[0].(*string)
	if !ok {
		return fmt.Errorf("unexpected string row scan dest %T", dest[0])
	}
	*s = r.val
	return nil
}

type envBackfillFakeTx struct {
	pgx.Tx

	mu             sync.Mutex
	rollout        string
	rolloutErr     error
	rows           []sqlc.ListEnvironmentConfirmingInstancesRow
	listErr        error
	insertErr      func(callNum int, batchLen int) error
	rttDelay       time.Duration
	countRTTs      bool
	scopes         []store.Scope
	listCalls      []envBackfillListCall
	inserts        []envBackfillRecordedInsert
	rolloutQueries atomic.Int64
	listQueries    atomic.Int64
	riverQueries   atomic.Int64
	dbRTTs         atomic.Int64
	commits        atomic.Int64
	rollbacks      atomic.Int64
}

func (t *envBackfillFakeTx) sleepRTT() {
	if t.countRTTs {
		t.dbRTTs.Add(1)
	}
	if t.rttDelay > 0 {
		time.Sleep(t.rttDelay)
	}
}

func (t *envBackfillFakeTx) Conn() *pgx.Conn { return nil }

func (t *envBackfillFakeTx) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("SELECT 1"), nil
}

func (t *envBackfillFakeTx) QueryRow(ctx context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "server_version_num") || strings.Contains(query, "version()"):
		return envBackfillVersionRow{}
	case strings.Contains(query, "GetEnvironmentIDRollout"):
		if err := ctx.Err(); err != nil {
			return envBackfillStringRow{err: err}
		}
		t.rolloutQueries.Add(1)
		t.sleepRTT()
		return envBackfillStringRow{val: t.rollout, err: t.rolloutErr}
	default:
		return envBackfillStringRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

func (t *envBackfillFakeTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "ListEnvironmentConfirmingInstances"):
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		t.listQueries.Add(1)
		t.sleepRTT()
		if t.listErr != nil {
			return nil, t.listErr
		}
		afterTenant, _ := args[0].(string)
		afterID, _ := args[1].(string)
		limit, _ := args[2].(int32)

		t.mu.Lock()
		t.listCalls = append(t.listCalls, envBackfillListCall{
			AfterTenantID: afterTenant,
			AfterID:       afterID,
			PageLimit:     limit,
		})
		var page [][]any
		for _, r := range t.rows {
			if r.TenantID > afterTenant || (r.TenantID == afterTenant && r.ID > afterID) {
				page = append(page, []any{r.TenantID, r.ID, r.RunID})
				if len(page) >= int(limit) {
					break
				}
			}
		}
		t.mu.Unlock()
		return &capFanoutFakeRows{rows: page}, nil

	case strings.Contains(query, "river_job"):
		callNum := int(t.riverQueries.Add(1))
		t.sleepRTT()
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// River's JobInsertFastMany parameter positions:
		// 0: ID, 1: Args, 2: CreatedAt, 3: Kind, 4: MaxAttempts, 5: Metadata,
		// 6: Priority, 7: Queue, 8: ScheduledAt, 9: State, 10: Tags,
		// 11: UniqueKey, 12: UniqueStates.
		rawArgs, _ := args[1].([][]byte)
		kinds, _ := args[3].([]string)
		maxAttempts, _ := args[4].([]int16)
		queues, _ := args[7].([]string)
		uniqueKeys, _ := args[11].([][]byte)
		uniqueStates, _ := args[12].([]int32)

		if t.insertErr != nil {
			if err := t.insertErr(callNum, len(kinds)); err != nil {
				return nil, err
			}
		}

		decoded := make([]EnvironmentProbeArgs, len(rawArgs))
		for i, raw := range rawArgs {
			if err := json.Unmarshal(raw, &decoded[i]); err != nil {
				return nil, fmt.Errorf("unmarshal probe args[%d]: %w", i, err)
			}
		}
		copiedKeys := make([][]byte, len(uniqueKeys))
		for i, k := range uniqueKeys {
			copiedKeys[i] = slices.Clone(k)
		}

		t.mu.Lock()
		t.inserts = append(t.inserts, envBackfillRecordedInsert{
			Args:         decoded,
			Kinds:        slices.Clone(kinds),
			MaxAttempts:  slices.Clone(maxAttempts),
			Queues:       slices.Clone(queues),
			UniqueKeys:   copiedKeys,
			UniqueStates: slices.Clone(uniqueStates),
		})
		t.mu.Unlock()

		now := time.Now().UTC()
		rows := make([][]any, len(kinds))
		for i := range kinds {
			argBytes := []byte(`{}`)
			if i < len(rawArgs) {
				argBytes = rawArgs[i]
			}
			ma := int16(environmentProbeAttempts)
			if i < len(maxAttempts) {
				ma = maxAttempts[i]
			}
			qName := river.QueueDefault
			if i < len(queues) {
				qName = queues[i]
			}
			rows[i] = []any{
				int64(i + 1), argBytes, int16(0), nil, nil, now, nil, nil,
				kinds[i], ma, []byte(`{}`), int16(1), qName, "available", now, nil, nil, nil, false,
			}
		}
		return &capFanoutFakeRows{rows: rows}, nil

	default:
		return nil, fmt.Errorf("unexpected query: %s", query)
	}
}

type envBackfillFakeStore struct {
	tx *envBackfillFakeTx
}

func (s *envBackfillFakeStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.tx))
}

func (s *envBackfillFakeStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.tx.mu.Lock()
	s.tx.scopes = append(s.tx.scopes, scope)
	s.tx.mu.Unlock()

	// Model the same BEGIN + SET LOCAL + COMMIT/ROLLBACK RTTs as store.WithScopeTx.
	s.tx.sleepRTT() // BEGIN
	s.tx.sleepRTT() // SET LOCAL scope
	err := fn(sqlc.New(s.tx), s.tx)
	s.tx.sleepRTT() // COMMIT or ROLLBACK
	if err != nil {
		s.tx.rollbacks.Add(1)
		return err
	}
	s.tx.commits.Add(1)
	return nil
}

func newTestRiverQueue(tb testing.TB) *Queue {
	tb.Helper()
	client, err := river.NewClient(riverpgxv5.New(nil), &river.Config{})
	if err != nil {
		tb.Fatalf("river.NewClient: %v", err)
	}
	return &Queue{
		client: client,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func newTestBackfillController(st Store, q *Queue) *Controller {
	ctrl := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:  st,
	})
	ctrl.queue = q
	return ctrl
}

func makeConfirmingRows(n int) []sqlc.ListEnvironmentConfirmingInstancesRow {
	rows := make([]sqlc.ListEnvironmentConfirmingInstancesRow, n)
	for i := range n {
		rows[i] = sqlc.ListEnvironmentConfirmingInstancesRow{
			TenantID: fmt.Sprintf("tnt_%02d", i/100),
			ID:       fmt.Sprintf("ins_%04d", i),
			RunID:    fmt.Sprintf("op_run_%04d", i),
		}
	}
	return rows
}

func TestBackfillEnvironmentRolloutNotReadySkipsListAndEnqueue(t *testing.T) {
	cases := []struct {
		name  string
		queue func(*testing.T) *Queue
	}{
		{name: "active_queue", queue: func(t *testing.T) *Queue { return newTestRiverQueue(t) }},
		{name: "nil_queue", queue: func(*testing.T) *Queue { return nil }},
		{name: "unstarted_queue", queue: func(*testing.T) *Queue { return &Queue{} }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := &envBackfillFakeTx{
				rollout: "pending",
				rows:    makeConfirmingRows(3),
			}
			ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, tc.queue(t))

			if err := ctrl.backfillEnvironment(context.Background()); err != nil {
				t.Fatalf("backfillEnvironment: %v", err)
			}
			if got := tx.rolloutQueries.Load(); got != 1 {
				t.Fatalf("rolloutQueries = %d, want 1", got)
			}
			if got := tx.listQueries.Load(); got != 0 {
				t.Fatalf("listQueries = %d, want 0", got)
			}
			if got := tx.riverQueries.Load(); got != 0 {
				t.Fatalf("riverQueries = %d, want 0", got)
			}
			if got := tx.commits.Load(); got != 1 {
				t.Fatalf("commits = %d, want 1", got)
			}
			if got := tx.rollbacks.Load(); got != 0 {
				t.Fatalf("rollbacks = %d, want 0", got)
			}
			if len(tx.scopes) != 1 || !tx.scopes[0].Platform || tx.scopes[0].ReadOnly {
				t.Fatalf("scopes = %+v, want single writable Platform:true scope", tx.scopes)
			}
		})
	}
}

func TestBackfillEnvironmentEmptyPageSkipsEnqueue(t *testing.T) {
	cases := []struct {
		name  string
		queue func(*testing.T) *Queue
	}{
		{name: "active_queue", queue: func(t *testing.T) *Queue { return newTestRiverQueue(t) }},
		{name: "nil_queue", queue: func(*testing.T) *Queue { return nil }},
		{name: "unstarted_queue", queue: func(*testing.T) *Queue { return &Queue{} }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := &envBackfillFakeTx{
				rollout: domain.EnvironmentIDRolloutComplete,
				rows:    nil,
			}
			ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, tc.queue(t))

			if err := ctrl.backfillEnvironment(context.Background()); err != nil {
				t.Fatalf("backfillEnvironment on empty page returned unexpected error: %v", err)
			}
			if got := tx.rolloutQueries.Load(); got != 1 {
				t.Fatalf("rolloutQueries = %d, want 1", got)
			}
			if got := tx.listQueries.Load(); got != 1 {
				t.Fatalf("listQueries = %d, want 1", got)
			}
			if got := tx.riverQueries.Load(); got != 0 {
				t.Fatalf("riverQueries = %d, want 0", got)
			}
			if got := tx.commits.Load(); got != 1 {
				t.Fatalf("commits = %d, want 1", got)
			}
			if got := tx.rollbacks.Load(); got != 0 {
				t.Fatalf("rollbacks = %d, want 0", got)
			}
		})
	}
}

func TestBackfillEnvironmentSingleAndMultiPageBatch(t *testing.T) {
	t.Run("single_page_3_rows", func(t *testing.T) {
		rows := []sqlc.ListEnvironmentConfirmingInstancesRow{
			{TenantID: "tnt_a", ID: "ins_1", RunID: "op_1"},
			{TenantID: "tnt_a", ID: "ins_2", RunID: "op_2"},
			{TenantID: "tnt_b", ID: "ins_3", RunID: "op_3"},
		}
		tx := &envBackfillFakeTx{
			rollout: domain.EnvironmentIDRolloutComplete,
			rows:    rows,
		}
		ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, newTestRiverQueue(t))

		if err := ctrl.backfillEnvironment(context.Background()); err != nil {
			t.Fatalf("backfillEnvironment: %v", err)
		}
		if got := tx.commits.Load(); got != 1 {
			t.Fatalf("commits = %d, want 1", got)
		}
		if got := tx.riverQueries.Load(); got != 1 {
			t.Fatalf("riverQueries = %d, want 1", got)
		}
		if len(tx.listCalls) != 1 || tx.listCalls[0] != (envBackfillListCall{AfterTenantID: "", AfterID: "", PageLimit: environmentBackfillBatch}) {
			t.Fatalf("listCalls = %+v", tx.listCalls)
		}
		if len(tx.inserts) != 1 || len(tx.inserts[0].Args) != 3 {
			t.Fatalf("inserts = %+v, want 1 batch of 3", tx.inserts)
		}
		for i, r := range rows {
			want := EnvironmentProbeArgs{TenantID: r.TenantID, InstanceID: r.ID, RunID: r.RunID}
			if tx.inserts[0].Args[i] != want {
				t.Fatalf("args[%d] = %+v, want %+v", i, tx.inserts[0].Args[i], want)
			}
			if tx.inserts[0].Kinds[i] != (EnvironmentProbeArgs{}).Kind() {
				t.Fatalf("kinds[%d] = %q, want %q", i, tx.inserts[0].Kinds[i], (EnvironmentProbeArgs{}).Kind())
			}
			if tx.inserts[0].MaxAttempts[i] != environmentProbeAttempts {
				t.Fatalf("maxAttempts[%d] = %d, want %d", i, tx.inserts[0].MaxAttempts[i], environmentProbeAttempts)
			}
			if len(tx.inserts[0].UniqueKeys[i]) == 0 {
				t.Fatalf("uniqueKeys[%d] is empty, want non-empty ByArgs unique key", i)
			}
			if tx.inserts[0].UniqueStates[i] == 0 {
				t.Fatalf("uniqueStates[%d] = 0, want non-zero unique states bitmask", i)
			}
		}
	})

	t.Run("multi_page_502_rows", func(t *testing.T) {
		rows := makeConfirmingRows(502)
		tx := &envBackfillFakeTx{
			rollout: domain.EnvironmentIDRolloutComplete,
			rows:    rows,
		}
		ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, newTestRiverQueue(t))

		if err := ctrl.backfillEnvironment(context.Background()); err != nil {
			t.Fatalf("backfillEnvironment: %v", err)
		}
		if got := tx.commits.Load(); got != 2 {
			t.Fatalf("commits = %d, want 2", got)
		}
		if got := tx.rollbacks.Load(); got != 0 {
			t.Fatalf("rollbacks = %d, want 0", got)
		}
		if got := tx.riverQueries.Load(); got != 2 {
			t.Fatalf("riverQueries = %d, want 2", got)
		}
		wantListCalls := []envBackfillListCall{
			{AfterTenantID: "", AfterID: "", PageLimit: environmentBackfillBatch},
			{AfterTenantID: rows[499].TenantID, AfterID: rows[499].ID, PageLimit: environmentBackfillBatch},
		}
		if !slices.Equal(tx.listCalls, wantListCalls) {
			t.Fatalf("listCalls = %+v, want %+v", tx.listCalls, wantListCalls)
		}
		if len(tx.inserts) != 2 {
			t.Fatalf("len(inserts) = %d, want 2", len(tx.inserts))
		}
		if len(tx.inserts[0].Args) != 500 || len(tx.inserts[1].Args) != 2 {
			t.Fatalf("batch sizes = [%d, %d], want [500, 2]", len(tx.inserts[0].Args), len(tx.inserts[1].Args))
		}
		allArgs := append(slices.Clone(tx.inserts[0].Args), tx.inserts[1].Args...)
		for i, r := range rows {
			want := EnvironmentProbeArgs{TenantID: r.TenantID, InstanceID: r.ID, RunID: r.RunID}
			if allArgs[i] != want {
				t.Fatalf("allArgs[%d] = %+v, want %+v", i, allArgs[i], want)
			}
		}
	})

	t.Run("exact_page_boundary_500_rows", func(t *testing.T) {
		rows := makeConfirmingRows(500)
		tx := &envBackfillFakeTx{
			rollout: domain.EnvironmentIDRolloutComplete,
			rows:    rows,
		}
		ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, newTestRiverQueue(t))

		if err := ctrl.backfillEnvironment(context.Background()); err != nil {
			t.Fatalf("backfillEnvironment: %v", err)
		}
		if got := tx.commits.Load(); got != 2 {
			t.Fatalf("commits = %d, want 2 (full page + empty terminating page)", got)
		}
		if got := tx.riverQueries.Load(); got != 1 {
			t.Fatalf("riverQueries = %d, want 1 (empty second page must not hit river)", got)
		}
		wantListCalls := []envBackfillListCall{
			{AfterTenantID: "", AfterID: "", PageLimit: environmentBackfillBatch},
			{AfterTenantID: rows[499].TenantID, AfterID: rows[499].ID, PageLimit: environmentBackfillBatch},
		}
		if !slices.Equal(tx.listCalls, wantListCalls) {
			t.Fatalf("listCalls = %+v, want %+v", tx.listCalls, wantListCalls)
		}
	})
}

func TestBackfillEnvironmentErrorsAndRollback(t *testing.T) {
	sentinelErr := errors.New("synthetic river insert failure")

	t.Run("page1_enqueue_error_rolls_back_and_stops", func(t *testing.T) {
		rows := makeConfirmingRows(502)
		tx := &envBackfillFakeTx{
			rollout: domain.EnvironmentIDRolloutComplete,
			rows:    rows,
			insertErr: func(callNum int, _ int) error {
				if callNum == 1 {
					return sentinelErr
				}
				return nil
			},
		}
		ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, newTestRiverQueue(t))

		err := ctrl.backfillEnvironment(context.Background())
		if !errors.Is(err, sentinelErr) {
			t.Fatalf("err = %v, want wrapped %v", err, sentinelErr)
		}
		for _, wantSub := range []string{"500", rows[0].ID, rows[499].ID} {
			if !strings.Contains(err.Error(), wantSub) {
				t.Fatalf("err = %q, want page context containing %q", err.Error(), wantSub)
			}
		}
		if got := tx.rollbacks.Load(); got != 1 {
			t.Fatalf("rollbacks = %d, want 1", got)
		}
		if got := tx.commits.Load(); got != 0 {
			t.Fatalf("commits = %d, want 0", got)
		}
		if got := tx.listQueries.Load(); got != 1 {
			t.Fatalf("listQueries = %d, want 1 (must not advance to page 2)", got)
		}
	})

	t.Run("page2_enqueue_error_rolls_back_page2_only", func(t *testing.T) {
		rows := makeConfirmingRows(502)
		tx := &envBackfillFakeTx{
			rollout: domain.EnvironmentIDRolloutComplete,
			rows:    rows,
			insertErr: func(callNum int, _ int) error {
				if callNum == 2 {
					return sentinelErr
				}
				return nil
			},
		}
		ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, newTestRiverQueue(t))

		err := ctrl.backfillEnvironment(context.Background())
		if !errors.Is(err, sentinelErr) {
			t.Fatalf("err = %v, want wrapped %v", err, sentinelErr)
		}
		for _, wantSub := range []string{"2", rows[500].ID, rows[501].ID} {
			if !strings.Contains(err.Error(), wantSub) {
				t.Fatalf("err = %q, want page context containing %q", err.Error(), wantSub)
			}
		}
		if got := tx.commits.Load(); got != 1 {
			t.Fatalf("commits = %d, want 1", got)
		}
		if got := tx.rollbacks.Load(); got != 1 {
			t.Fatalf("rollbacks = %d, want 1", got)
		}
	})

	t.Run("single_row_enqueue_error_wraps_with_instance_id", func(t *testing.T) {
		rows := makeConfirmingRows(1)
		tx := &envBackfillFakeTx{
			rollout: domain.EnvironmentIDRolloutComplete,
			rows:    rows,
			insertErr: func(int, int) error {
				return sentinelErr
			},
		}
		ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, newTestRiverQueue(t))

		err := ctrl.backfillEnvironment(context.Background())
		if !errors.Is(err, sentinelErr) {
			t.Fatalf("err = %v, want wrapped %v", err, sentinelErr)
		}
		if !strings.Contains(err.Error(), rows[0].ID) {
			t.Fatalf("err = %q, want instance ID %q", err.Error(), rows[0].ID)
		}
		if got := tx.rollbacks.Load(); got != 1 {
			t.Fatalf("rollbacks = %d, want 1", got)
		}
	})

	t.Run("context_canceled_rolls_back_and_stops", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		rows := makeConfirmingRows(502)
		tx := &envBackfillFakeTx{
			rollout: domain.EnvironmentIDRolloutComplete,
			rows:    rows,
			insertErr: func(int, int) error {
				cancel()
				return ctx.Err()
			},
		}
		ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, newTestRiverQueue(t))

		err := ctrl.backfillEnvironment(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want wrapped context.Canceled", err)
		}
		if got := tx.rollbacks.Load(); got != 1 {
			t.Fatalf("rollbacks = %d, want 1", got)
		}
		if got := tx.commits.Load(); got != 0 {
			t.Fatalf("commits = %d, want 0", got)
		}
		if got := tx.listQueries.Load(); got != 1 {
			t.Fatalf("listQueries = %d, want 1 (must not advance after cancel)", got)
		}
	})

	t.Run("nil_and_unstarted_queue_fail_nonempty_page_with_ErrQueueNotStarted", func(t *testing.T) {
		for _, q := range []*Queue{nil, {}} {
			tx := &envBackfillFakeTx{
				rollout: domain.EnvironmentIDRolloutComplete,
				rows:    makeConfirmingRows(502),
			}
			ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, q)

			err := ctrl.backfillEnvironment(context.Background())
			if !errors.Is(err, ErrQueueNotStarted) {
				t.Fatalf("err = %v, want ErrQueueNotStarted", err)
			}
			if got := tx.rollbacks.Load(); got != 1 {
				t.Fatalf("rollbacks = %d, want 1", got)
			}
			if got := tx.commits.Load(); got != 0 {
				t.Fatalf("commits = %d, want 0", got)
			}
			if got := tx.listQueries.Load(); got != 1 {
				t.Fatalf("listQueries = %d, want 1", got)
			}
		}
	})
}

func TestEnvironmentProbeInsertOptsParityThroughInsertManyTx(t *testing.T) {
	opts := (EnvironmentProbeArgs{}).InsertOpts()
	if opts.MaxAttempts != 8 {
		t.Fatalf("InsertOpts().MaxAttempts = %d, want 8", opts.MaxAttempts)
	}
	if !opts.UniqueOpts.ByArgs {
		t.Fatal("InsertOpts().UniqueOpts.ByArgs = false, want true")
	}
	wantByState := []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
		rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}
	if !slices.Equal(opts.UniqueOpts.ByState, wantByState) {
		t.Fatalf("InsertOpts().UniqueOpts.ByState = %v, want %v", opts.UniqueOpts.ByState, wantByState)
	}

	probeA := EnvironmentProbeArgs{TenantID: "tnt_1", InstanceID: "ins_1", RunID: "run_1"}
	probeADup := EnvironmentProbeArgs{TenantID: "tnt_1", InstanceID: "ins_1", RunID: "run_1"}
	probeB := EnvironmentProbeArgs{TenantID: "tnt_1", InstanceID: "ins_2", RunID: "run_1"}
	probeDiffRun := EnvironmentProbeArgs{TenantID: "tnt_1", InstanceID: "ins_1", RunID: "run_2"}

	singleTx := &envBackfillFakeTx{}
	q := newTestRiverQueue(t)
	if err := q.EnqueueEnvironmentProbe(context.Background(), singleTx, probeA.TenantID, probeA.InstanceID, probeA.RunID); err != nil {
		t.Fatalf("EnqueueEnvironmentProbe: %v", err)
	}

	batchTx := &envBackfillFakeTx{}
	if err := q.EnqueueEnvironmentProbes(context.Background(), batchTx, []EnvironmentProbeArgs{probeA, probeADup, probeB, probeDiffRun}); err != nil {
		t.Fatalf("EnqueueEnvironmentProbes: %v", err)
	}

	if len(singleTx.inserts) != 1 || len(batchTx.inserts) != 1 {
		t.Fatalf("single inserts=%d, batch inserts=%d, want 1 each", len(singleTx.inserts), len(batchTx.inserts))
	}
	single := singleTx.inserts[0]
	batch := batchTx.inserts[0]

	if batch.Kinds[0] != single.Kinds[0] {
		t.Fatalf("Kind mismatch: batch=%q single=%q", batch.Kinds[0], single.Kinds[0])
	}
	if batch.MaxAttempts[0] != single.MaxAttempts[0] || batch.MaxAttempts[0] != 8 {
		t.Fatalf("MaxAttempts mismatch: batch=%d single=%d", batch.MaxAttempts[0], single.MaxAttempts[0])
	}
	if batch.Queues[0] != single.Queues[0] {
		t.Fatalf("Queue mismatch: batch=%q single=%q", batch.Queues[0], single.Queues[0])
	}
	if batch.UniqueStates[0] != single.UniqueStates[0] || batch.UniqueStates[0] == 0 {
		t.Fatalf("UniqueStates mismatch: batch=%d single=%d", batch.UniqueStates[0], single.UniqueStates[0])
	}
	if !bytes.Equal(batch.UniqueKeys[0], single.UniqueKeys[0]) || len(batch.UniqueKeys[0]) == 0 {
		t.Fatalf("UniqueKey mismatch for probeA: batch=%x single=%x", batch.UniqueKeys[0], single.UniqueKeys[0])
	}
	if !bytes.Equal(batch.UniqueKeys[0], batch.UniqueKeys[1]) {
		t.Fatalf("duplicate args produced different UniqueKeys: %x vs %x", batch.UniqueKeys[0], batch.UniqueKeys[1])
	}
	if bytes.Equal(batch.UniqueKeys[0], batch.UniqueKeys[2]) {
		t.Fatalf("different InstanceID produced identical UniqueKey: %x", batch.UniqueKeys[0])
	}
	if bytes.Equal(batch.UniqueKeys[0], batch.UniqueKeys[3]) {
		t.Fatalf("different RunID produced identical UniqueKey: %x", batch.UniqueKeys[0])
	}

	var nilQ *Queue
	if err := nilQ.EnqueueEnvironmentProbes(context.Background(), batchTx, nil); err != nil {
		t.Fatalf("nil queue empty slice err = %v, want nil", err)
	}
	if err := nilQ.EnqueueEnvironmentProbes(context.Background(), batchTx, []EnvironmentProbeArgs{probeA}); !errors.Is(err, ErrQueueNotStarted) {
		t.Fatalf("nil queue non-empty slice err = %v, want ErrQueueNotStarted", err)
	}

	// Verify insertManyTx chunks >500 probes cleanly when called directly.
	chunkTx := &envBackfillFakeTx{}
	many := make([]EnvironmentProbeArgs, 502)
	for i := range many {
		many[i] = EnvironmentProbeArgs{TenantID: "tnt_chunk", InstanceID: fmt.Sprintf("ins_%04d", i), RunID: "run_1"}
	}
	if err := q.EnqueueEnvironmentProbes(context.Background(), chunkTx, many); err != nil {
		t.Fatalf("EnqueueEnvironmentProbes(502): %v", err)
	}
	if len(chunkTx.inserts) != 2 || len(chunkTx.inserts[0].Args) != insertManyChunkSize || len(chunkTx.inserts[1].Args) != 2 {
		t.Fatalf("chunked batch sizes = %d batches, want [500, 2]", len(chunkTx.inserts))
	}
}

// backfillEnvironmentLegacy mirrors the pre-optimization backfillEnvironment loop
// (per-row InsertTx inside the same WithScopeTx boundary) for symmetric benchmarking.
func backfillEnvironmentLegacy(ctx context.Context, c *Controller) error {
	var afterTenant, afterID string
	for {
		var n int
		err := c.o.Store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			rollout, err := q.GetEnvironmentIDRollout(ctx)
			if err != nil {
				return err
			}
			if rollout != domain.EnvironmentIDRolloutComplete {
				return nil
			}
			rows, err := q.ListEnvironmentConfirmingInstances(ctx, sqlc.ListEnvironmentConfirmingInstancesParams{
				AfterTenantID: afterTenant, AfterID: afterID, PageLimit: environmentBackfillBatch,
			})
			if err != nil {
				return fmt.Errorf("list instances to confirm environment id: %w", err)
			}
			for _, r := range rows {
				if err := c.queue.EnqueueEnvironmentProbe(ctx, tx, r.TenantID, r.ID, r.RunID); err != nil {
					return err
				}
				afterTenant, afterID = r.TenantID, r.ID
			}
			n = len(rows)
			return nil
		})
		if err != nil || n < environmentBackfillBatch {
			return err
		}
	}
}

func BenchmarkBackfillEnvironment(b *testing.B) {
	const simulatedRTT = 5 * time.Millisecond

	for _, n := range []int{50, 500} {
		rows := makeConfirmingRows(n)

		b.Run(fmt.Sprintf("N=%d/before_loop_InsertTx", n), func(b *testing.B) {
			q := newTestRiverQueue(b)
			// Warm River driver's one-time PGGetProductAndVersion capability probe.
			if err := q.EnqueueEnvironmentProbe(context.Background(), &envBackfillFakeTx{}, "t", "i", "r"); err != nil {
				b.Fatal(err)
			}
			tx := &envBackfillFakeTx{
				rollout:   domain.EnvironmentIDRolloutComplete,
				rows:      rows,
				rttDelay:  simulatedRTT,
				countRTTs: true,
			}
			ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, q)
			ctx := context.Background()

			b.ResetTimer()
			for range b.N {
				tx.mu.Lock()
				tx.scopes = nil
				tx.listCalls = nil
				tx.inserts = nil
				tx.mu.Unlock()
				if err := backfillEnvironmentLegacy(ctx, ctrl); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(tx.riverQueries.Load())/float64(b.N), "river_queries/op")
			b.ReportMetric(float64(tx.dbRTTs.Load())/float64(b.N), "db_rtts/op")
		})

		b.Run(fmt.Sprintf("N=%d/after_batch_InsertManyTx", n), func(b *testing.B) {
			q := newTestRiverQueue(b)
			if err := q.EnqueueEnvironmentProbe(context.Background(), &envBackfillFakeTx{}, "t", "i", "r"); err != nil {
				b.Fatal(err)
			}
			tx := &envBackfillFakeTx{
				rollout:   domain.EnvironmentIDRolloutComplete,
				rows:      rows,
				rttDelay:  simulatedRTT,
				countRTTs: true,
			}
			ctrl := newTestBackfillController(&envBackfillFakeStore{tx: tx}, q)
			ctx := context.Background()

			b.ResetTimer()
			for range b.N {
				tx.mu.Lock()
				tx.scopes = nil
				tx.listCalls = nil
				tx.inserts = nil
				tx.mu.Unlock()
				if err := ctrl.backfillEnvironment(ctx); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(tx.riverQueries.Load())/float64(b.N), "river_queries/op")
			b.ReportMetric(float64(tx.dbRTTs.Load())/float64(b.N), "db_rtts/op")
		})
	}
}
