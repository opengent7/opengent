package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

var errTunnelBatchQueued = errors.New("test: tunnel batch query queued")

type tunnelBatchFakeDB struct {
	mu               sync.Mutex
	instances        map[string]sqlc.GetInstanceTunnelIdentityRow
	activePlacements map[string]sqlc.GetActiveSandboxPlacementForInstanceRow
	errOnCall        int64
	queryErr         error
	skipHistory      bool

	queries       atomic.Int64
	chunkSizes    []int
	queriedChunks [][]string
}

func (db *tunnelBatchFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
}

func (db *tunnelBatchFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	call := db.queries.Add(1)
	if !strings.Contains(query, "-- name: ListInstanceTunnelIdentitiesByIDs ") {
		return nil, errors.New("unexpected query: " + query)
	}
	idsArg := args[0].([]string)
	db.mu.Lock()
	defer db.mu.Unlock()
	if !db.skipHistory {
		db.chunkSizes = append(db.chunkSizes, len(idsArg))
		cp := append([]string(nil), idsArg...)
		db.queriedChunks = append(db.queriedChunks, cp)
	}
	if db.errOnCall > 0 && call == db.errOnCall {
		return nil, db.queryErr
	}
	rows := make([]sqlc.ListInstanceTunnelIdentitiesByIDsRow, 0, len(idsArg))
	for _, id := range idsArg {
		if inst, ok := db.instances[id]; ok {
			row := sqlc.ListInstanceTunnelIdentitiesByIDsRow{
				ID:                 inst.ID,
				TargetID:           inst.TargetID,
				NodeID:             inst.NodeID,
				State:              inst.State,
				DataGeneration:     inst.DataGeneration,
				TunnelCertSerial:   inst.TunnelCertSerial,
				TunnelCertV1Serial: inst.TunnelCertV1Serial,
			}
			if plm, ok := db.activePlacements[id]; ok {
				row.ActivePlacementID = pgtype.Text{String: plm.ID, Valid: true}
				row.ActivePlacementTargetID = pgtype.Text{String: plm.TargetID, Valid: true}
				row.ActivePlacementDataGeneration = pgtype.Int4{Int32: plm.DataGeneration, Valid: true}
			}
			rows = append(rows, row)
		}
	}
	return &tunnelIdentityBatchRows{rows: rows, idx: -1}, nil
}

func (db *tunnelBatchFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	call := db.queries.Add(1)
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.errOnCall > 0 && call == db.errOnCall {
		return errRow{err: db.queryErr}
	}
	switch {
	case strings.Contains(query, "-- name: GetInstanceTunnelIdentity "):
		id := args[0].(string)
		inst, ok := db.instances[id]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		cp := inst
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = cp.ID
			*dest[1].(*string) = cp.TenantID
			*dest[2].(*pgtype.Text) = cp.TargetID
			*dest[3].(*pgtype.Text) = cp.NodeID
			*dest[4].(*string) = cp.State
			*dest[5].(*int32) = cp.DataGeneration
			*dest[6].(*string) = cp.TunnelCertSerial
			*dest[7].(*string) = cp.TunnelCertV1Serial
			*dest[8].(*pgtype.Text) = cp.ActiveMigrationID
			return nil
		}}
	case strings.Contains(query, "-- name: GetActiveSandboxPlacementForInstance "):
		id := args[0].(string)
		plm, ok := db.activePlacements[id]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		cp := plm
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = cp.ID
			*dest[1].(*string) = cp.TenantID
			*dest[2].(*string) = cp.InstanceID
			*dest[3].(*string) = cp.TargetID
			*dest[4].(*int32) = cp.DataGeneration
			*dest[5].(*string) = cp.ProviderHandle
			*dest[6].(*bool) = cp.LegacyUntagged
			*dest[7].(*bool) = cp.PeerPlacementIssued
			*dest[8].(*pgtype.Timestamptz) = cp.CandidateIdentityPurgedAt
			*dest[9].(*pgtype.Timestamptz) = cp.CreatedAt
			*dest[10].(*pgtype.Timestamptz) = cp.UpdatedAt
			return nil
		}}
	default:
		return errRow{err: errors.New("unexpected queryrow: " + query)}
	}
}

type tunnelIdentityBatchRows struct {
	pgx.Rows
	rows []sqlc.ListInstanceTunnelIdentitiesByIDsRow
	idx  int
}

func (*tunnelIdentityBatchRows) Close()     {}
func (*tunnelIdentityBatchRows) Err() error { return nil }
func (r *tunnelIdentityBatchRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *tunnelIdentityBatchRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	*dest[0].(*string) = row.ID
	*dest[1].(*pgtype.Text) = row.TargetID
	*dest[2].(*pgtype.Text) = row.NodeID
	*dest[3].(*string) = row.State
	*dest[4].(*int32) = row.DataGeneration
	*dest[5].(*string) = row.TunnelCertSerial
	*dest[6].(*string) = row.TunnelCertV1Serial
	*dest[7].(*pgtype.Text) = row.ActivePlacementID
	*dest[8].(*pgtype.Text) = row.ActivePlacementTargetID
	*dest[9].(*pgtype.Int4) = row.ActivePlacementDataGeneration
	return nil
}

type tunnelBatchCaptureDBTX struct {
	queries []struct {
		query string
		args  []any
	}
}

func (c *tunnelBatchCaptureDBTX) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, struct {
		query string
		args  []any
	}{query: query, args: args})
	return pgconn.CommandTag{}, errTunnelBatchQueued
}

func (c *tunnelBatchCaptureDBTX) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, struct {
		query string
		args  []any
	}{query: query, args: args})
	return nil, errTunnelBatchQueued
}

func (c *tunnelBatchCaptureDBTX) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	c.queries = append(c.queries, struct {
		query string
		args  []any
	}{query: query, args: args})
	return errRow{err: errTunnelBatchQueued}
}

type tunnelBatchReplayDBTX struct {
	db       *tunnelBatchFakeDB
	captured []struct {
		query string
		args  []any
	}
	used int
}

func (r *tunnelBatchReplayDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	r.used++
	return r.db.Exec(ctx, query, args...)
}

func (r *tunnelBatchReplayDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	r.used++
	return r.db.Query(ctx, query, args...)
}

func (r *tunnelBatchReplayDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	r.used++
	return r.db.QueryRow(ctx, query, args...)
}

type tunnelBatchCountingDBTX struct {
	db     *tunnelBatchFakeDB
	onCall func()
}

func (c *tunnelBatchCountingDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, query, args...)
}

func (c *tunnelBatchCountingDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, query, args...)
}

func (c *tunnelBatchCountingDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, query, args...)
}

type tunnelBatchBaseStore struct {
	db          *tunnelBatchFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu     sync.Mutex
	scopes []store.Scope

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	txs            atomic.Int64
	rtts           atomic.Int64
}

func (s *tunnelBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *tunnelBatchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *tunnelBatchBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	s.addRTT(1)
	err := fn(sqlc.New(&tunnelBatchCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *tunnelBatchBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.txs.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.scopes = append(s.scopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&tunnelBatchCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *tunnelBatchBaseStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.txs.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.scopes = append(s.scopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(2)
	err := fn(sqlc.New(&tunnelBatchCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

type tunnelFallbackStore struct {
	tunnelBatchBaseStore
}

type tunnelBatchStore struct {
	tunnelBatchBaseStore
}

func (s *tunnelBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	s.txs.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.scopes = append(s.scopes, scope)
		s.mu.Unlock()
	}

	capDB := &tunnelBatchCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errTunnelBatchQueued) {
			return err
		}
		delta := len(capDB.queries) - before
		if delta > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.addRTT(1)

	repDB := &tunnelBatchReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	return nil
}

func newBatchStoreModes(db *tunnelBatchFakeDB) []struct {
	name      string
	store     Store
	base      *tunnelBatchBaseStore
	wantBatch bool
} {
	bs := &tunnelBatchStore{tunnelBatchBaseStore: tunnelBatchBaseStore{db: db}}
	fs := &tunnelFallbackStore{tunnelBatchBaseStore: tunnelBatchBaseStore{db: db}}
	return []struct {
		name      string
		store     Store
		base      *tunnelBatchBaseStore
		wantBatch bool
	}{
		{name: "WithScopeReadBatch", store: bs, base: &bs.tunnelBatchBaseStore, wantBatch: true},
		{name: "FallbackWithScope", store: fs, base: &fs.tunnelBatchBaseStore, wantBatch: false},
	}
}

func TestValidateInstanceTunnelsEmptyChecks(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, mode := range newBatchStoreModes(&tunnelBatchFakeDB{instances: map[string]sqlc.GetInstanceTunnelIdentityRow{}}) {
		t.Run(mode.name, func(t *testing.T) {
			svc := NewInstanceTunnelService(mode.store, clock.Real{}, InstallInfo{}, discard)
			got, err := svc.ValidateInstanceTunnels(t.Context(), nil)
			if err != nil {
				t.Fatalf("nil checks: %v", err)
			}
			if got == nil || len(got) != 0 {
				t.Fatalf("nil checks = %#v, want empty non-nil map", got)
			}

			got, err = svc.ValidateInstanceTunnels(t.Context(), []tunnel.InstanceTunnelCheck{})
			if err != nil {
				t.Fatalf("empty checks: %v", err)
			}
			if got == nil || len(got) != 0 {
				t.Fatalf("empty checks = %#v, want empty non-nil map", got)
			}

			emptyID := tunnel.InstanceTunnelCheck{ID: "", Serial: "ser1"}
			got, err = svc.ValidateInstanceTunnels(t.Context(), []tunnel.InstanceTunnelCheck{emptyID})
			if err != nil {
				t.Fatalf("empty ID check: %v", err)
			}
			val, exists := got[emptyID]
			if !exists || val {
				t.Fatalf("empty ID result = (%v, exists=%v), want (false, exists=true)", val, exists)
			}

			if mode.base.batchCalls.Load() != 0 || mode.base.withScopeCalls.Load() != 0 || mode.base.db.queries.Load() != 0 {
				t.Fatalf("expected 0 DB calls, got batch=%d withScope=%d queries=%d",
					mode.base.batchCalls.Load(), mode.base.withScopeCalls.Load(), mode.base.db.queries.Load())
			}
		})
	}
}

func TestValidateInstanceTunnelsChunkingAndMixedStates(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	const totalUnique = 300

	instances := make(map[string]sqlc.GetInstanceTunnelIdentityRow, totalUnique)
	checks := make([]tunnel.InstanceTunnelCheck, 0, totalUnique+2)
	want := make(map[tunnel.InstanceTunnelCheck]bool, totalUnique+2)

	for i := range totalUnique {
		id := fmt.Sprintf("ins_%03d", i)
		serial := fmt.Sprintf("ser_%03d", i)
		switch i % 7 {
		case 0:
			instances[id] = sqlc.GetInstanceTunnelIdentityRow{ID: id, TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: serial}
			c := tunnel.InstanceTunnelCheck{ID: id, Serial: serial}
			checks = append(checks, c)
			want[c] = true
		case 1:
			instances[id] = sqlc.GetInstanceTunnelIdentityRow{ID: id, TenantID: "tnt_1", State: string(domain.StateStopped), TunnelCertSerial: serial}
			c := tunnel.InstanceTunnelCheck{ID: id, Serial: serial}
			checks = append(checks, c)
			want[c] = true
		case 2:
			instances[id] = sqlc.GetInstanceTunnelIdentityRow{ID: id, TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "other_" + serial}
			c := tunnel.InstanceTunnelCheck{ID: id, Serial: serial}
			checks = append(checks, c)
			want[c] = false
		case 3:
			instances[id] = sqlc.GetInstanceTunnelIdentityRow{ID: id, TenantID: "tnt_1", State: string(domain.StateDeletePending), TunnelCertSerial: serial}
			c := tunnel.InstanceTunnelCheck{ID: id, Serial: serial}
			checks = append(checks, c)
			want[c] = false
		case 4:
			instances[id] = sqlc.GetInstanceTunnelIdentityRow{ID: id, TenantID: "tnt_1", State: string(domain.StateDeleting), TunnelCertSerial: serial}
			c := tunnel.InstanceTunnelCheck{ID: id, Serial: serial}
			checks = append(checks, c)
			want[c] = false
		case 5:
			instances[id] = sqlc.GetInstanceTunnelIdentityRow{ID: id, TenantID: "tnt_1", State: string(domain.StatePurged), TunnelCertSerial: serial}
			c := tunnel.InstanceTunnelCheck{ID: id, Serial: serial}
			checks = append(checks, c)
			want[c] = false
		case 6:
			c := tunnel.InstanceTunnelCheck{ID: id, Serial: serial}
			checks = append(checks, c)
			want[c] = false
		}
	}

	dupWrong := tunnel.InstanceTunnelCheck{ID: "ins_000", Serial: "wrong_serial"}
	dupEmpty := tunnel.InstanceTunnelCheck{ID: "ins_000", Serial: ""}
	checks = append(checks, dupWrong, dupEmpty)
	want[dupWrong] = false
	want[dupEmpty] = false

	for _, mode := range newBatchStoreModes(&tunnelBatchFakeDB{instances: instances}) {
		t.Run(mode.name, func(t *testing.T) {
			db := &tunnelBatchFakeDB{instances: instances}
			mode.base.db = db
			svc := NewInstanceTunnelService(mode.store, clock.Real{}, InstallInfo{}, discard)

			got, err := svc.ValidateInstanceTunnels(t.Context(), checks)
			if err != nil {
				t.Fatalf("ValidateInstanceTunnels: %v", err)
			}
			if len(got) != len(want) {
				t.Fatalf("result map len = %d, want %d (explicit false keys required)", len(got), len(want))
			}
			for c, wantValid := range want {
				gotValid, exists := got[c]
				if !exists {
					t.Fatalf("missing key %+v in result map", c)
				}
				if gotValid != wantValid {
					t.Fatalf("check %+v = %v, want %v", c, gotValid, wantValid)
				}
			}

			if gotQ := db.queries.Load(); gotQ != 2 {
				t.Fatalf("DB queries = %d, want 2 (256 + 44)", gotQ)
			}
			if len(db.chunkSizes) != 2 || db.chunkSizes[0] != 256 || db.chunkSizes[1] != 44 {
				t.Fatalf("chunk sizes = %v, want [256 44]", db.chunkSizes)
			}
			if mode.wantBatch {
				if mode.base.batchCalls.Load() != 2 || mode.base.withScopeCalls.Load() != 0 {
					t.Fatalf("batch=%d withScope=%d, want 2/0", mode.base.batchCalls.Load(), mode.base.withScopeCalls.Load())
				}
			} else {
				if mode.base.batchCalls.Load() != 0 || mode.base.withScopeCalls.Load() != 2 {
					t.Fatalf("batch=%d withScope=%d, want 0/2", mode.base.batchCalls.Load(), mode.base.withScopeCalls.Load())
				}
			}
			wantScope := store.Scope{Platform: true, ReadOnly: true}
			for i, sc := range mode.base.scopes {
				if sc != wantScope {
					t.Fatalf("scope[%d] = %+v, want %+v", i, sc, wantScope)
				}
			}
		})
	}
}

func TestValidateInstanceTunnelsDBErrorFailsClosed(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	boom := errors.New("postgres unavailable")

	checks := make([]tunnel.InstanceTunnelCheck, 260)
	instances := make(map[string]sqlc.GetInstanceTunnelIdentityRow, 260)
	for i := range checks {
		id := fmt.Sprintf("ins_%03d", i)
		ser := fmt.Sprintf("ser_%03d", i)
		instances[id] = sqlc.GetInstanceTunnelIdentityRow{ID: id, TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: ser}
		checks[i] = tunnel.InstanceTunnelCheck{ID: id, Serial: ser}
	}

	for _, errCall := range []int64{1, 2} {
		t.Run(fmt.Sprintf("chunk_%d_fails", errCall), func(t *testing.T) {
			for _, mode := range newBatchStoreModes(&tunnelBatchFakeDB{}) {
				t.Run(mode.name, func(t *testing.T) {
					db := &tunnelBatchFakeDB{
						instances: instances,
						errOnCall: errCall,
						queryErr:  boom,
					}
					mode.base.db = db
					svc := NewInstanceTunnelService(mode.store, clock.Real{}, InstallInfo{}, discard)
					got, err := svc.ValidateInstanceTunnels(t.Context(), checks)
					if !errors.Is(err, boom) {
						t.Fatalf("err = %v, want %v", err, boom)
					}
					if got != nil {
						t.Fatalf("result on DB error = %#v, want nil (fail closed)", got)
					}
					if db.queries.Load() != errCall {
						t.Fatalf("queries = %d, want %d (must stop on error)", db.queries.Load(), errCall)
					}
				})
			}
		})
	}
}

func TestValidateInstanceTunnelsParityWithSingle(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	instances := make(map[string]sqlc.GetInstanceTunnelIdentityRow)
	checks := make([]tunnel.InstanceTunnelCheck, 0)
	idx := 0
	for _, st := range domain.AllInstanceStates {
		for _, dbSerial := range []string{"", "ser-current"} {
			id := fmt.Sprintf("ins_%03d", idx)
			idx++
			instances[id] = sqlc.GetInstanceTunnelIdentityRow{
				ID:               id,
				TenantID:         "tnt_1",
				State:            string(st),
				TunnelCertSerial: dbSerial,
			}
			for _, wantSerial := range []string{"", "ser-current", "ser-other"} {
				checks = append(checks, tunnel.InstanceTunnelCheck{ID: id, Serial: wantSerial})
			}
		}
	}
	activePlacements := map[string]sqlc.GetActiveSandboxPlacementForInstanceRow{
		"ins_plm_ok":    {ID: "plm_1", TenantID: "tnt_1", InstanceID: "ins_plm_ok", TargetID: "tgt_1", DataGeneration: 2},
		"ins_plm_drift": {ID: "plm_2", TenantID: "tnt_1", InstanceID: "ins_plm_drift", TargetID: "tgt_old", DataGeneration: 2},
		"ins_plm_gen":   {ID: "plm_3", TenantID: "tnt_1", InstanceID: "ins_plm_gen", TargetID: "tgt_1", DataGeneration: 1},
	}
	instances["ins_v1_node"] = sqlc.GetInstanceTunnelIdentityRow{
		ID: "ins_v1_node", TenantID: "tnt_1",
		TargetID: pgtype.Text{String: "tgt_1", Valid: true}, NodeID: pgtype.Text{String: "nod_1", Valid: true},
		State: string(domain.StateRunning), DataGeneration: 2,
		TunnelCertSerial: "ser-v1", TunnelCertV1Serial: "ser-v1",
	}
	instances["ins_plm_ok"] = sqlc.GetInstanceTunnelIdentityRow{
		ID: "ins_plm_ok", TenantID: "tnt_1",
		TargetID: pgtype.Text{String: "tgt_1", Valid: true},
		State:    string(domain.StateRunning), DataGeneration: 2,
		TunnelCertSerial: "ser-plm", TunnelCertV1Serial: "ser-plm",
	}
	instances["ins_plm_drift"] = sqlc.GetInstanceTunnelIdentityRow{
		ID: "ins_plm_drift", TenantID: "tnt_1",
		TargetID: pgtype.Text{String: "tgt_1", Valid: true},
		State:    string(domain.StateRunning), DataGeneration: 2,
		TunnelCertSerial: "ser-plm", TunnelCertV1Serial: "ser-plm",
	}
	instances["ins_plm_gen"] = sqlc.GetInstanceTunnelIdentityRow{
		ID: "ins_plm_gen", TenantID: "tnt_1",
		TargetID: pgtype.Text{String: "tgt_1", Valid: true},
		State:    string(domain.StateRunning), DataGeneration: 2,
		TunnelCertSerial: "ser-plm", TunnelCertV1Serial: "ser-plm",
	}
	for _, claim := range []string{"", "node:tgt_1:nod_1:2", "node:tgt_1:nod_old:2", "node:tgt_1:nod_1:1", "plm:plm_1", "unknown:x"} {
		checks = append(checks,
			tunnel.InstanceTunnelCheck{ID: "ins_v1_node", Serial: "ser-v1", BindingClaim: claim},
			tunnel.InstanceTunnelCheck{ID: "ins_plm_ok", Serial: "ser-plm", BindingClaim: claim},
			tunnel.InstanceTunnelCheck{ID: "ins_plm_drift", Serial: "ser-plm", BindingClaim: claim},
			tunnel.InstanceTunnelCheck{ID: "ins_plm_gen", Serial: "ser-plm", BindingClaim: claim},
		)
	}
	for _, wantSerial := range []string{"", "ser-current"} {
		checks = append(checks, tunnel.InstanceTunnelCheck{ID: "ins_missing", Serial: wantSerial})
	}

	db := &tunnelBatchFakeDB{instances: instances, activePlacements: activePlacements}
	st := &tunnelBatchStore{tunnelBatchBaseStore: tunnelBatchBaseStore{db: db}}
	svc := NewInstanceTunnelService(st, clock.Real{}, InstallInfo{}, discard)

	batchRes, err := svc.ValidateInstanceTunnels(t.Context(), checks)
	if err != nil {
		t.Fatalf("ValidateInstanceTunnels: %v", err)
	}
	for _, c := range checks {
		singleErr := svc.ValidateInstanceTunnelWithBinding(t.Context(), c.ID, c.Serial, c.BindingClaim)
		singleValid := singleErr == nil
		batchValid, exists := batchRes[c]
		if !exists {
			t.Fatalf("missing key %+v in batch result", c)
		}
		if batchValid != singleValid {
			t.Fatalf("parity mismatch for %+v (row=%+v): single=%v (err=%v) batch=%v",
				c, instances[c.ID], singleValid, singleErr, batchValid)
		}
	}
}

func BenchmarkValidateInstanceTunnels(b *testing.B) {
	const numSessions = 256
	instances := make(map[string]sqlc.GetInstanceTunnelIdentityRow, numSessions)
	checks := make([]tunnel.InstanceTunnelCheck, numSessions)
	for i := range numSessions {
		id := fmt.Sprintf("ins_%04d", i)
		ser := fmt.Sprintf("ser_%04d", i)
		instances[id] = sqlc.GetInstanceTunnelIdentityRow{
			ID:               id,
			TenantID:         "tnt_1",
			State:            string(domain.StateRunning),
			TunnelCertSerial: ser,
		}
		checks[i] = tunnel.InstanceTunnelCheck{ID: id, Serial: ser}
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_256xValidateInstanceTunnel", func(b *testing.B) {
				db := &tunnelBatchFakeDB{instances: instances, skipHistory: true}
				st := &tunnelFallbackStore{
					tunnelBatchBaseStore: tunnelBatchBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewInstanceTunnelService(st, clock.Real{}, InstallInfo{}, discard)

				b.ResetTimer()
				for range b.N {
					for _, c := range checks {
						if err := svc.ValidateInstanceTunnel(ctx, c.ID, c.Serial); err != nil {
							b.Fatalf("ValidateInstanceTunnel(%s): %v", c.ID, err)
						}
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				if rtt.delay > 0 {
					b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				}
			})

			b.Run("After_1xValidateInstanceTunnels", func(b *testing.B) {
				db := &tunnelBatchFakeDB{instances: instances, skipHistory: true}
				st := &tunnelBatchStore{
					tunnelBatchBaseStore: tunnelBatchBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewInstanceTunnelService(st, clock.Real{}, InstallInfo{}, discard)

				b.ResetTimer()
				for range b.N {
					got, err := svc.ValidateInstanceTunnels(ctx, checks)
					if err != nil {
						b.Fatalf("ValidateInstanceTunnels: %v", err)
					}
					if len(got) != numSessions {
						b.Fatalf("len(got) = %d, want %d", len(got), numSessions)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				if rtt.delay > 0 {
					b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				}
			})
		})
	}
}
