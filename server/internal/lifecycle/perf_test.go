package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type capFanoutFakeRows struct {
	pgx.Rows
	idx  int
	rows [][]any
}

func (r *capFanoutFakeRows) Close()                                       {}
func (r *capFanoutFakeRows) Err() error                                   { return nil }
func (r *capFanoutFakeRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (r *capFanoutFakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *capFanoutFakeRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *capFanoutFakeRows) Scan(dest ...any) error {
	cur := r.rows[r.idx-1]
	for i := range dest {
		if cur[i] == nil {
			continue
		}
		dst := reflect.ValueOf(dest[i]).Elem()
		src := reflect.ValueOf(cur[i])
		if src.Type().AssignableTo(dst.Type()) {
			dst.Set(src)
		} else if src.Type().ConvertibleTo(dst.Type()) {
			dst.Set(src.Convert(dst.Type()))
		} else if dst.Kind() == reflect.Pointer && src.Type().AssignableTo(dst.Type().Elem()) {
			ptr := reflect.New(dst.Type().Elem())
			ptr.Elem().Set(src)
			dst.Set(ptr)
		} else {
			return fmt.Errorf("unsupported scan dest %T from %T at col %d", dest[i], cur[i], i)
		}
	}
	return nil
}
func (r *capFanoutFakeRows) Values() ([]any, error) { return r.rows[r.idx-1], nil }
func (r *capFanoutFakeRows) RawValues() [][]byte    { return nil }
func (r *capFanoutFakeRows) Conn() *pgx.Conn        { return nil }

type capFanoutFakeTx struct {
	pgx.Tx
	instances      []sqlc.ListCapabilitySyncInstancesRow
	holders        []sqlc.CapabilityDrainHolder
	insertDelay    time.Duration
	riverQueries   atomic.Int64
	insertedCount  atomic.Int64
	chunkSizes     []int
	recordedArgs   [][]byte
	recordedKinds  []string
	recordedUKeys  [][]byte
	recordedQueues []string
}

func (t *capFanoutFakeTx) Conn() *pgx.Conn { return nil }

func (t *capFanoutFakeTx) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("SELECT 1"), nil
}

func (t *capFanoutFakeTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "server_version_num") || strings.Contains(sql, "version()") {
		return capFanoutVersionRow{}
	}
	return capSyncErrRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
}

type capFanoutVersionRow struct{}

func (capFanoutVersionRow) Scan(dest ...any) error {
	if len(dest) >= 2 {
		if s, ok := dest[0].(*string); ok {
			*s = "PostgreSQL 16.4"
		}
		if n, ok := dest[1].(*int32); ok {
			*n = 160004
		} else if n64, ok := dest[1].(*int64); ok {
			*n64 = 160004
		} else if s, ok := dest[1].(*string); ok {
			*s = "160004"
		}
		return nil
	}
	return fmt.Errorf("unexpected version scan cols: %d", len(dest))
}

func (t *capFanoutFakeTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "FROM agent_instances"):
		rows := make([][]any, len(t.instances))
		for i, inst := range t.instances {
			rows[i] = []any{inst.TenantID, inst.ID}
		}
		return &capFanoutFakeRows{rows: rows}, nil
	case strings.Contains(sql, "FROM capability_drain_holders"):
		rows := make([][]any, len(t.holders))
		for i, h := range t.holders {
			rows[i] = []any{
				h.Holder, h.TenantID, h.InstanceID, h.RunOpID, h.RestartOpID,
				h.ReleaseToken, h.UnackedStopAttempt, h.ReleaseRequestedAt, h.CreatedAt,
			}
		}
		return &capFanoutFakeRows{rows: rows}, nil
	case strings.Contains(sql, "river_job"):
		t.riverQueries.Add(1)
		if t.insertDelay > 0 {
			time.Sleep(t.insertDelay)
		}
		var kinds []string
		var queues []string
		var rawArgs [][]byte
		var ukeys [][]byte
		for _, a := range args {
			switch v := a.(type) {
			case []string:
				if len(v) > 0 && (v[0] == "capability_sync" || v[0] == "capability_drain_release") {
					kinds = v
				} else if len(v) > 0 && (v[0] == "default" || v[0] == QueueCapabilityAutoRestart) {
					queues = v
				}
			case [][]byte:
				if len(v) > 0 && len(v[0]) > 0 && v[0][0] == '{' {
					rawArgs = v
				} else if len(v) > 0 {
					allNonJSON := true
					for _, b := range v {
						if len(b) > 0 && json.Valid(b) {
							allNonJSON = false
							break
						}
					}
					if allNonJSON && ukeys == nil {
						ukeys = v
					}
				}
			}
		}
		n := len(kinds)
		if n == 0 {
			n = 1
		}
		t.insertedCount.Add(int64(n))
		t.chunkSizes = append(t.chunkSizes, n)
		t.recordedKinds = append(t.recordedKinds, kinds...)
		t.recordedQueues = append(t.recordedQueues, queues...)
		t.recordedArgs = append(t.recordedArgs, rawArgs...)
		t.recordedUKeys = append(t.recordedUKeys, ukeys...)

		now := time.Now().UTC()
		rows := make([][]any, n)
		for i := range n {
			kind := "capability_sync"
			if i < len(kinds) {
				kind = kinds[i]
			}
			queue := "default"
			if i < len(queues) {
				queue = queues[i]
			}
			argBytes := []byte(`{}`)
			if i < len(rawArgs) {
				argBytes = rawArgs[i]
			}
			rows[i] = []any{
				int64(i + 1), argBytes, int16(0), nil, nil, now, nil, nil,
				kind, int16(3), []byte(`{}`), int16(1), queue, "available", now, nil, nil, nil, false,
			}
		}
		return &capFanoutFakeRows{rows: rows}, nil
	default:
		return nil, fmt.Errorf("unexpected query: %s", sql)
	}
}

type capFanoutFakeStore struct {
	tx *capFanoutFakeTx
}

func (s *capFanoutFakeStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.tx))
}

func (s *capFanoutFakeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.tx), s.tx)
}

func BenchmarkCapabilitySyncFanout1000(b *testing.B) {
	riverClient, err := river.NewClient(riverpgxv5.New(nil), &river.Config{})
	if err != nil {
		b.Fatal(err)
	}
	instances := make([]sqlc.ListCapabilitySyncInstancesRow, 1000)
	holders := make([]sqlc.CapabilityDrainHolder, 1000)
	for i := range 1000 {
		id := fmt.Sprintf("ins_%04d", i)
		instances[i] = sqlc.ListCapabilitySyncInstancesRow{ID: id, TenantID: "tnt_bench"}
		holders[i] = sqlc.CapabilityDrainHolder{
			TenantID: "tnt_bench", InstanceID: id, RunOpID: fmt.Sprintf("op_run_%04d", i), Holder: "h1",
		}
	}
	tx := &capFanoutFakeTx{
		instances:   instances,
		holders:     holders,
		insertDelay: 50 * time.Microsecond,
	}
	q := &Queue{client: riverClient, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctrl := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:  &capFanoutFakeStore{tx: tx},
	})
	ctrl.queue = q
	ctrl.SetCapabilitySource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (*runtimeagent.Capabilities, error) {
		return nil, nil
	})

	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		tx.chunkSizes = nil
		tx.recordedKinds = nil
		tx.recordedQueues = nil
		tx.recordedArgs = nil
		tx.recordedUKeys = nil
		if err := ctrl.syncCapabilities(ctx, "", ""); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(tx.riverQueries.Load())/float64(b.N), "sql_queries/op")
}

func TestCapabilitySyncFanout1000BatchChunkingAndUniqueOpts(t *testing.T) {
	riverClient, err := river.NewClient(riverpgxv5.New(nil), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	instances := make([]sqlc.ListCapabilitySyncInstancesRow, 1001)
	for i := range instances {
		instances[i] = sqlc.ListCapabilitySyncInstancesRow{ID: fmt.Sprintf("ins_%04d", i), TenantID: "tnt_batch"}
	}
	holders := make([]sqlc.CapabilityDrainHolder, 1000)
	for i := range holders {
		holders[i] = sqlc.CapabilityDrainHolder{
			TenantID:    "tnt_batch",
			InstanceID:  fmt.Sprintf("ins_%04d", i),
			RunOpID:     fmt.Sprintf("op_run_%04d", i),
			Holder:      "holder-1",
			RestartOpID: fmt.Sprintf("op_rst_%04d", i),
		}
	}
	tx := &capFanoutFakeTx{instances: instances, holders: holders}
	q := &Queue{client: riverClient, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctrl := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:  &capFanoutFakeStore{tx: tx},
	})
	ctrl.queue = q
	ctrl.SetCapabilitySource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (*runtimeagent.Capabilities, error) {
		return nil, nil
	})

	if err := ctrl.syncCapabilities(context.Background(), "", ""); err != nil {
		t.Fatalf("syncCapabilities: %v", err)
	}
	wantChunks := []int{500, 500, 1, 500, 500}
	if !slices.Equal(tx.chunkSizes, wantChunks) {
		t.Fatalf("chunkSizes = %v, want %v", tx.chunkSizes, wantChunks)
	}
	if got := tx.riverQueries.Load(); got != 5 {
		t.Fatalf("river SQL queries = %d, want 5", got)
	}
	if got := tx.insertedCount.Load(); got != 2001 {
		t.Fatalf("inserted rows = %d, want 2001", got)
	}
	drainCount := 0
	for i, kind := range tx.recordedKinds {
		if kind == (CapabilityDrainReleaseArgs{}).Kind() {
			drainCount++
			if tx.recordedQueues[i] != QueueCapabilityAutoRestart {
				t.Fatalf("drain job %d queue = %q, want %q", i, tx.recordedQueues[i], QueueCapabilityAutoRestart)
			}
		}
	}
	if drainCount != 1000 {
		t.Fatalf("recorded drain release jobs = %d, want 1000", drainCount)
	}
	nonEmptyUniqueKeys := 0
	for _, uk := range tx.recordedUKeys {
		if len(uk) > 0 {
			nonEmptyUniqueKeys++
		}
	}
	if nonEmptyUniqueKeys != 1000 {
		t.Fatalf("non-empty UniqueKeys = %d, want 1000 (UniqueOpts preserved for every drain release job)", nonEmptyUniqueKeys)
	}

	var nilQ *Queue
	if err := nilQ.EnqueueCapabilitySyncManyTx(context.Background(), tx, nil); err != nil {
		t.Fatalf("nil queue empty sync slice: %v", err)
	}
	if err := nilQ.EnqueueCapabilityDrainReleaseManyTx(context.Background(), tx, nil); err != nil {
		t.Fatalf("nil queue empty drain slice: %v", err)
	}
	if err := nilQ.EnqueueCapabilitySyncManyTx(context.Background(), tx, []CapabilitySyncArgs{{TenantID: "t", InstanceID: "i"}}); !errors.Is(err, ErrQueueNotStarted) {
		t.Fatalf("nil queue non-empty sync slice err = %v, want ErrQueueNotStarted", err)
	}
	if err := nilQ.EnqueueCapabilityDrainReleaseManyTx(context.Background(), tx, []CapabilityDrainReleaseArgs{{TenantID: "t", InstanceID: "i"}}); !errors.Is(err, ErrQueueNotStarted) {
		t.Fatalf("nil queue non-empty drain slice err = %v, want ErrQueueNotStarted", err)
	}
}
