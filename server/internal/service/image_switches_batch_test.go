package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/proto"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var errNodeSettingsBatchQueued = errors.New("test: sqlc query queued into node settings read batch")

type nodeSettingsCapturedQuery struct {
	sql  string
	args []any
}

type nodeSettingsCaptureDBTX struct {
	queries []nodeSettingsCapturedQuery
}

func (c *nodeSettingsCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, nodeSettingsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errNodeSettingsBatchQueued
}

func (c *nodeSettingsCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, nodeSettingsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errNodeSettingsBatchQueued
}

func (c *nodeSettingsCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, nodeSettingsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nodeSettingsCaptureRow{}
}

type nodeSettingsCaptureRow struct{}

func (nodeSettingsCaptureRow) Scan(_ ...any) error { return errNodeSettingsBatchQueued }

type nodeSettingsRow struct {
	val any
	err error
}

func (r nodeSettingsRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type nodeSettingsRows struct {
	rows    []sqlc.ListNodeSettingsNodesRow
	idx     int
	rowsErr error
	scanErr error
}

func (*nodeSettingsRows) Close()                                       {}
func (r *nodeSettingsRows) Err() error                                 { return r.rowsErr }
func (*nodeSettingsRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*nodeSettingsRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*nodeSettingsRows) RawValues() [][]byte                          { return nil }
func (*nodeSettingsRows) Conn() *pgx.Conn                              { return nil }
func (*nodeSettingsRows) TypeMap() *pgtype.Map                         { return nil }
func (*nodeSettingsRows) Values() ([]any, error)                       { return nil, nil }
func (r *nodeSettingsRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *nodeSettingsRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanStructFields(r.rows[r.idx-1], dest...)
}

type nodeSettingsReplayDBTX struct {
	db       *nodeSettingsFakeDB
	captured []nodeSettingsCapturedQuery
	used     int
}

func (r *nodeSettingsReplayDBTX) nextCaptured() (nodeSettingsCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return nodeSettingsCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *nodeSettingsReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *nodeSettingsReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *nodeSettingsReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return nodeSettingsRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type nodeSettingsCountingDBTX struct {
	db     *nodeSettingsFakeDB
	onCall func()
}

func (c *nodeSettingsCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *nodeSettingsCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *nodeSettingsCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type nodeSettingsBatchUpdateRecord struct {
	Hash      string
	TenantIDs []string
	NodeIDs   []string
}

type nodeSettingsFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	platformSettings sqlc.PlatformSetting
	settingsErr      error

	nodes        []sqlc.ListNodeSettingsNodesRow
	listNodesErr error
	listScanErr  error
	listRowsErr  error

	batchSetErr error

	sqls        []string
	cutoffs     []pgtype.Timestamptz
	writeBatch  []nodeSettingsBatchUpdateRecord
	queries     atomic.Int64
	settingsQ   atomic.Int64
	listNodesQ  atomic.Int64
	batchWriteQ atomic.Int64
}

func (db *nodeSettingsFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.queries.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.sqls = append(db.sqls, query)
		db.mu.Unlock()
	}
	if strings.Contains(query, "-- name: BatchSetNodeSettingsHash :exec") {
		db.batchWriteQ.Add(1)
		if db.batchSetErr != nil {
			return pgconn.CommandTag{}, db.batchSetErr
		}
		if !db.skipHistory {
			rec := nodeSettingsBatchUpdateRecord{
				Hash:      args[0].(string),
				TenantIDs: append([]string(nil), args[1].([]string)...),
				NodeIDs:   append([]string(nil), args[2].([]string)...),
			}
			db.mu.Lock()
			db.writeBatch = append(db.writeBatch, rec)
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("UPDATE"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in NodeSettingsSyncer.SyncNodeSettings: %s", query)
}

func (db *nodeSettingsFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.sqls = append(db.sqls, query)
		if len(args) > 0 {
			if cutoff, ok := args[0].(pgtype.Timestamptz); ok {
				db.cutoffs = append(db.cutoffs, cutoff)
			}
		}
		db.mu.Unlock()
	}
	if strings.Contains(query, "-- name: ListNodeSettingsNodes :many") {
		db.listNodesQ.Add(1)
		if db.listNodesErr != nil {
			return nil, db.listNodesErr
		}
		return &nodeSettingsRows{
			rows:    db.nodes,
			scanErr: db.listScanErr,
			rowsErr: db.listRowsErr,
		}, nil
	}
	return nil, fmt.Errorf("unexpected Query in NodeSettingsSyncer.SyncNodeSettings: %s", query)
}

func (db *nodeSettingsFakeDB) QueryRow(ctx context.Context, query string, _ ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return nodeSettingsRow{err: err}
	}
	db.queries.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.sqls = append(db.sqls, query)
		db.mu.Unlock()
	}
	if strings.Contains(query, "-- name: GetPlatformSettings :one") {
		db.settingsQ.Add(1)
		if db.settingsErr != nil {
			return nodeSettingsRow{err: db.settingsErr}
		}
		return nodeSettingsRow{val: db.platformSettings}
	}
	return nodeSettingsRow{err: fmt.Errorf("unexpected QueryRow in NodeSettingsSyncer.SyncNodeSettings: %s", query)}
}

type nodeSettingsBaseStore struct {
	db          *nodeSettingsFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	withScopeScopes  []store.Scope
	batchScopes      []store.Scope
	batchStepCounts  []int
	batchCapturedSQL [][]string

	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	batchCalls       atomic.Int64
	readRTTs         atomic.Int64
	writeRTTs        atomic.Int64
	rtts             atomic.Int64
}

func (s *nodeSettingsBaseStore) addRTT(readOnly bool, n int64) {
	s.rtts.Add(n)
	if readOnly {
		s.readRTTs.Add(n)
	} else {
		s.writeRTTs.Add(n)
	}
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *nodeSettingsBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *nodeSettingsBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *nodeSettingsBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(scope.ReadOnly, 1)
	err := fn(sqlc.New(&nodeSettingsCountingDBTX{
		db:     s.db,
		onCall: func() { s.addRTT(scope.ReadOnly, 1) },
	}))
	if err != nil {
		return err
	}
	s.addRTT(scope.ReadOnly, 1)
	return nil
}

func (s *nodeSettingsBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	return fn(sqlc.New(s.db), nil)
}

type nodeSettingsFallbackStore struct {
	nodeSettingsBaseStore
}

type nodeSettingsBatchStore struct {
	nodeSettingsBaseStore
}

func (s *nodeSettingsBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &nodeSettingsCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errNodeSettingsBatchQueued) {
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

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.batchCalls.Add(1)
	if !s.skipHistory {
		capturedSQL := make([]string, len(capDB.queries))
		for i, q := range capDB.queries {
			capturedSQL[i] = q.sql
		}
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.batchCapturedSQL = append(s.batchCapturedSQL, capturedSQL)
		s.mu.Unlock()
	}
	s.addRTT(true, 1)

	repDB := &nodeSettingsReplayDBTX{db: s.db, captured: capDB.queries}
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
	if repDB.used != totalQueued {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, totalQueued)
	}
	return nil
}

type nodeSettingsSentMsg struct {
	NodeID string
	Msg    *tunnelv1.ControlMessage
}

type nodeSettingsRecordingSender struct {
	mu      sync.Mutex
	failIDs map[string]error
	sent    []nodeSettingsSentMsg
	calls   atomic.Int64
}

func (s *nodeSettingsRecordingSender) SendControl(_ context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	s.calls.Add(1)
	if err, fail := s.failIDs[nodeID]; fail {
		return err
	}
	cloned := proto.Clone(msg).(*tunnelv1.ControlMessage)
	s.mu.Lock()
	s.sent = append(s.sent, nodeSettingsSentMsg{NodeID: nodeID, Msg: cloned})
	s.mu.Unlock()
	return nil
}

type nodeSettingsStoreMode struct {
	name         string
	usesBatch    bool
	wantReadRTTs int64
	make         func(db *nodeSettingsFakeDB) (Store, *nodeSettingsBaseStore)
}

func nodeSettingsStoreModes() []nodeSettingsStoreMode {
	return []nodeSettingsStoreMode{
		{
			name:         "WithScopeReadBatch",
			usesBatch:    true,
			wantReadRTTs: 1,
			make: func(db *nodeSettingsFakeDB) (Store, *nodeSettingsBaseStore) {
				st := &nodeSettingsBatchStore{nodeSettingsBaseStore: nodeSettingsBaseStore{db: db}}
				return st, &st.nodeSettingsBaseStore
			},
		},
		{
			name:         "FallbackWithScope",
			usesBatch:    false,
			wantReadRTTs: 4,
			make: func(db *nodeSettingsFakeDB) (Store, *nodeSettingsBaseStore) {
				st := &nodeSettingsFallbackStore{nodeSettingsBaseStore: nodeSettingsBaseStore{db: db}}
				return st, &st.nodeSettingsBaseStore
			},
		},
	}
}

func newNodeSettingsTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func assertNodeSettingsReadPhase(t *testing.T, base *nodeSettingsBaseStore, mode nodeSettingsStoreMode, wantWriteTxs int64) {
	t.Helper()
	wantReadScope := store.Scope{Platform: true, ReadOnly: true}
	wantWriteScope := store.Scope{Platform: true}

	if mode.usesBatch {
		if base.batchCalls.Load() != 1 {
			t.Fatalf("batchCalls = %d, want 1", base.batchCalls.Load())
		}
		if base.withScopeCalls.Load() != wantWriteTxs {
			t.Fatalf("withScopeCalls = %d, want %d (write txs only)", base.withScopeCalls.Load(), wantWriteTxs)
		}
		if len(base.batchScopes) != 1 || base.batchScopes[0] != wantReadScope {
			t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantReadScope)
		}
		if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 2 {
			t.Fatalf("batchStepCounts = %v, want [2]", base.batchStepCounts)
		}
		if len(base.batchCapturedSQL) != 1 || len(base.batchCapturedSQL[0]) != 2 {
			t.Fatalf("batchCapturedSQL = %v, want 2 SQL statements", base.batchCapturedSQL)
		}
		if !strings.Contains(base.batchCapturedSQL[0][0], "-- name: GetPlatformSettings :one") {
			t.Fatalf("step 1 SQL = %q, want GetPlatformSettings", base.batchCapturedSQL[0][0])
		}
		if !strings.Contains(base.batchCapturedSQL[0][1], "-- name: ListNodeSettingsNodes :many") {
			t.Fatalf("step 2 SQL = %q, want ListNodeSettingsNodes", base.batchCapturedSQL[0][1])
		}
		if len(base.withScopeScopes) != int(wantWriteTxs) {
			t.Fatalf("len(withScopeScopes) = %d, want %d", len(base.withScopeScopes), wantWriteTxs)
		}
		for i, sc := range base.withScopeScopes {
			if sc != wantWriteScope {
				t.Fatalf("write withScopeScopes[%d] = %+v, want %+v", i, sc, wantWriteScope)
			}
		}
		return
	}

	if base.batchCalls.Load() != 0 {
		t.Fatalf("batchCalls = %d, want 0", base.batchCalls.Load())
	}
	wantWithScope := 1 + wantWriteTxs
	if base.withScopeCalls.Load() != wantWithScope {
		t.Fatalf("withScopeCalls = %d, want %d", base.withScopeCalls.Load(), wantWithScope)
	}
	if len(base.withScopeScopes) != int(wantWithScope) {
		t.Fatalf("len(withScopeScopes) = %d, want %d", len(base.withScopeScopes), wantWithScope)
	}
	if base.withScopeScopes[0] != wantReadScope {
		t.Fatalf("read withScopeScopes[0] = %+v, want %+v", base.withScopeScopes[0], wantReadScope)
	}
	for i := 1; i < len(base.withScopeScopes); i++ {
		if base.withScopeScopes[i] != wantWriteScope {
			t.Fatalf("write withScopeScopes[%d] = %+v, want %+v", i, base.withScopeScopes[i], wantWriteScope)
		}
	}
}

func TestNodeSettingsSyncer_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	wantCutoff := ts(now.Add(-2 * time.Minute))

	imageBuildJSON := []byte(`{"node_image_gc":{"min_idle_minutes":45,"max_idle_hours":72,"max_cache_gib":64,"rootfs_unreferenced_hours":12}}`)
	parsedCfg, err := domain.ParseImageBuildSettings(imageBuildJSON)
	if err != nil {
		t.Fatalf("ParseImageBuildSettings: %v", err)
	}
	wantMsg, wantVersion, err := nodeSettingsMessage(parsedCfg)
	if err != nil {
		t.Fatalf("nodeSettingsMessage: %v", err)
	}

	nodes := []sqlc.ListNodeSettingsNodesRow{
		{ID: "nod_current_1", TenantID: "tnt_a", NodeSettingsHash: wantVersion},
		{ID: "nod_stale_1", TenantID: "tnt_a", NodeSettingsHash: "old_hash"},
		{ID: "nod_stale_2", TenantID: "tnt_b", NodeSettingsHash: ""},
		{ID: "nod_offline_1", TenantID: "tnt_b", NodeSettingsHash: "older_hash"},
		{ID: "nod_current_2", TenantID: "tnt_c", NodeSettingsHash: wantVersion},
	}

	type modeOutcome struct {
		sentNodeIDs   []string
		sentPayload   []byte
		writeRecords  []nodeSettingsBatchUpdateRecord
		recordedTotal int64
	}
	var results []modeOutcome

	for _, mode := range nodeSettingsStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &nodeSettingsFakeDB{
				platformSettings: sqlc.PlatformSetting{
					ID:         "default",
					ImageBuild: imageBuildJSON,
				},
				nodes: nodes,
			}
			st, base := mode.make(db)
			sender := &nodeSettingsRecordingSender{
				failIDs: map[string]error{"nod_offline_1": errors.New("node disconnected")},
			}
			syncer := NewNodeSettingsSyncer(st, sender, newNodeSettingsTestLogger())

			if err := syncer.SyncNodeSettings(context.Background(), now); err != nil {
				t.Fatalf("SyncNodeSettings: %v", err)
			}

			assertNodeSettingsReadPhase(t, base, mode, 1)
			if base.readRTTs.Load() != mode.wantReadRTTs {
				t.Fatalf("readRTTs = %d, want %d", base.readRTTs.Load(), mode.wantReadRTTs)
			}
			if base.writeRTTs.Load() != 3 {
				t.Fatalf("writeRTTs = %d, want 3 (BEGIN + BatchSetNodeSettingsHash + COMMIT)", base.writeRTTs.Load())
			}
			if db.settingsQ.Load() != 1 || db.listNodesQ.Load() != 1 || db.batchWriteQ.Load() != 1 {
				t.Fatalf("query counts settings=%d listNodes=%d batchWrite=%d, want 1/1/1",
					db.settingsQ.Load(), db.listNodesQ.Load(), db.batchWriteQ.Load())
			}
			if len(db.cutoffs) != 1 || !db.cutoffs[0].Valid || !db.cutoffs[0].Time.Equal(wantCutoff.Time) {
				t.Fatalf("cutoffs = %+v, want [%+v]", db.cutoffs, wantCutoff)
			}

			if sender.calls.Load() != 3 {
				t.Fatalf("SendControl calls = %d, want 3", sender.calls.Load())
			}
			sentIDs := make([]string, 0, len(sender.sent))
			wantCtrl := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_NodeSettings{NodeSettings: wantMsg}}
			wantBytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(wantCtrl)
			if err != nil {
				t.Fatalf("marshal wantCtrl: %v", err)
			}
			var samplePayload []byte
			for _, rec := range sender.sent {
				sentIDs = append(sentIDs, rec.NodeID)
				gotBytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(rec.Msg)
				if err != nil {
					t.Fatalf("marshal sent ctrl for %s: %v", rec.NodeID, err)
				}
				if !slices.Equal(gotBytes, wantBytes) {
					t.Fatalf("control payload for %s mismatch:\ngot:  %v\nwant: %v", rec.NodeID, rec.Msg, wantCtrl)
				}
				ns := rec.Msg.GetNodeSettings()
				if ns.GetVersion() != wantVersion {
					t.Fatalf("sent version = %q, want %q", ns.GetVersion(), wantVersion)
				}
				if gc := ns.GetImageGc(); gc.GetMinIdleSeconds() != 45*60 || gc.GetMaxIdleSeconds() != 72*3600 ||
					gc.GetMaxCacheBytes() != 64<<30 || gc.GetRootfsUnreferencedSeconds() != 12*3600 {
					t.Fatalf("unexpected image_gc payload: %+v", gc)
				}
				samplePayload = gotBytes
			}
			slices.Sort(sentIDs)
			wantSentIDs := []string{"nod_stale_1", "nod_stale_2"}
			if !slices.Equal(sentIDs, wantSentIDs) {
				t.Fatalf("delivered node IDs = %v, want %v", sentIDs, wantSentIDs)
			}

			if len(db.writeBatch) != 1 {
				t.Fatalf("writeBatch len = %d, want 1", len(db.writeBatch))
			}
			wb := db.writeBatch[0]
			if wb.Hash != wantVersion {
				t.Fatalf("writeBatch hash = %q, want %q", wb.Hash, wantVersion)
			}
			if !slices.Equal(wb.NodeIDs, []string{"nod_stale_1", "nod_stale_2"}) {
				t.Fatalf("writeBatch nodeIDs = %v, want [nod_stale_1 nod_stale_2]", wb.NodeIDs)
			}
			if !slices.Equal(wb.TenantIDs, []string{"tnt_a", "tnt_b"}) {
				t.Fatalf("writeBatch tenantIDs = %v, want [tnt_a tnt_b]", wb.TenantIDs)
			}

			results = append(results, modeOutcome{
				sentNodeIDs:   sentIDs,
				sentPayload:   samplePayload,
				writeRecords:  db.writeBatch,
				recordedTotal: db.batchWriteQ.Load(),
			})
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback parity mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
	}
}

func TestNodeSettingsSyncer_EmptyAndUpToDate(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	_, defaultVersion, err := nodeSettingsMessage(domain.DefaultImageBuildSettings())
	if err != nil {
		t.Fatalf("nodeSettingsMessage: %v", err)
	}

	cases := []struct {
		name  string
		nodes []sqlc.ListNodeSettingsNodesRow
	}{
		{
			name:  "empty_node_list",
			nodes: nil,
		},
		{
			name: "all_nodes_already_synced",
			nodes: []sqlc.ListNodeSettingsNodesRow{
				{ID: "nod_1", TenantID: "tnt_a", NodeSettingsHash: defaultVersion},
				{ID: "nod_2", TenantID: "tnt_b", NodeSettingsHash: defaultVersion},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var results []int64
			for _, mode := range nodeSettingsStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &nodeSettingsFakeDB{
						platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{}`)},
						nodes:            tc.nodes,
					}
					st, base := mode.make(db)
					sender := &nodeSettingsRecordingSender{}
					syncer := NewNodeSettingsSyncer(st, sender, newNodeSettingsTestLogger())

					if err := syncer.SyncNodeSettings(context.Background(), now); err != nil {
						t.Fatalf("SyncNodeSettings: %v", err)
					}
					assertNodeSettingsReadPhase(t, base, mode, 0)
					if base.readRTTs.Load() != mode.wantReadRTTs {
						t.Fatalf("readRTTs = %d, want %d", base.readRTTs.Load(), mode.wantReadRTTs)
					}
					if base.writeRTTs.Load() != 0 {
						t.Fatalf("writeRTTs = %d, want 0", base.writeRTTs.Load())
					}
					if sender.calls.Load() != 0 {
						t.Fatalf("SendControl calls = %d, want 0", sender.calls.Load())
					}
					if db.batchWriteQ.Load() != 0 {
						t.Fatalf("batchWriteQ = %d, want 0", db.batchWriteQ.Load())
					}
					results = append(results, sender.calls.Load())
				})
			}
			if len(results) == 2 && results[0] != results[1] {
				t.Fatalf("batch vs fallback mismatch: %v", results)
			}
		})
	}
}

func TestNodeSettingsSyncer_ReadBatchErrorsAndPrecedence(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	step1DBErr := errors.New("platform_settings connection reset")
	step2DBErr := errors.New("target_nodes read timeout")
	step2ScanErr := errors.New("target_nodes scan failed")
	step2RowsErr := errors.New("target_nodes stream interrupted")

	sampleNodes := []sqlc.ListNodeSettingsNodesRow{
		{ID: "nod_1", TenantID: "tnt_a", NodeSettingsHash: "stale"},
	}

	cases := []struct {
		name           string
		makeDB         func() *nodeSettingsFakeDB
		wantErr        error
		wantNotErr     error
		wantMsgContain string
	}{
		{
			name: "missing_platform_settings_row_ErrNoRows",
			makeDB: func() *nodeSettingsFakeDB {
				return &nodeSettingsFakeDB{
					settingsErr: pgx.ErrNoRows,
					nodes:       sampleNodes,
				}
			},
			wantErr:        pgx.ErrNoRows,
			wantMsgContain: "list nodes for settings: get platform image build settings:",
		},
		{
			name: "invalid_platform_settings_json",
			makeDB: func() *nodeSettingsFakeDB {
				return &nodeSettingsFakeDB{
					platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{invalid`)},
					nodes:            sampleNodes,
				}
			},
			wantMsgContain: "list nodes for settings: decode platform image build settings:",
		},
		{
			name: "list_nodes_query_error",
			makeDB: func() *nodeSettingsFakeDB {
				return &nodeSettingsFakeDB{
					platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{}`)},
					listNodesErr:     step2DBErr,
				}
			},
			wantErr:        step2DBErr,
			wantMsgContain: "list nodes for settings:",
		},
		{
			name: "list_nodes_scan_error",
			makeDB: func() *nodeSettingsFakeDB {
				return &nodeSettingsFakeDB{
					platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{}`)},
					nodes:            sampleNodes,
					listScanErr:      step2ScanErr,
				}
			},
			wantErr:        step2ScanErr,
			wantMsgContain: "list nodes for settings:",
		},
		{
			name: "list_nodes_rows_error",
			makeDB: func() *nodeSettingsFakeDB {
				return &nodeSettingsFakeDB{
					platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{}`)},
					nodes:            sampleNodes,
					listRowsErr:      step2RowsErr,
				}
			},
			wantErr:        step2RowsErr,
			wantMsgContain: "list nodes for settings:",
		},
		{
			name: "step1_err_takes_precedence_over_step2_err",
			makeDB: func() *nodeSettingsFakeDB {
				return &nodeSettingsFakeDB{
					settingsErr:  step1DBErr,
					listNodesErr: step2DBErr,
				}
			},
			wantErr:        step1DBErr,
			wantNotErr:     step2DBErr,
			wantMsgContain: "list nodes for settings: get platform image build settings:",
		},
		{
			name: "step1_ErrNoRows_takes_precedence_over_step2_err",
			makeDB: func() *nodeSettingsFakeDB {
				return &nodeSettingsFakeDB{
					settingsErr:  pgx.ErrNoRows,
					listNodesErr: step2DBErr,
				}
			},
			wantErr:        pgx.ErrNoRows,
			wantNotErr:     step2DBErr,
			wantMsgContain: "list nodes for settings: get platform image build settings:",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range nodeSettingsStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.makeDB()
					st, base := mode.make(db)
					sender := &nodeSettingsRecordingSender{}
					syncer := NewNodeSettingsSyncer(st, sender, newNodeSettingsTestLogger())

					err := syncer.SyncNodeSettings(context.Background(), now)
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
						t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
					}
					if tc.wantNotErr != nil && errors.Is(err, tc.wantNotErr) {
						t.Fatalf("step 2 error %v must not override step 1 error, got %v", tc.wantNotErr, err)
					}
					if errors.Is(err, errNodeSettingsBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					if tc.wantMsgContain != "" && !strings.Contains(err.Error(), tc.wantMsgContain) {
						t.Fatalf("error %q missing substring %q", err.Error(), tc.wantMsgContain)
					}
					if sender.calls.Load() != 0 {
						t.Fatalf("SendControl calls = %d, want 0 on read error", sender.calls.Load())
					}
					if db.batchWriteQ.Load() != 0 {
						t.Fatalf("batchWriteQ = %d, want 0 on read error", db.batchWriteQ.Load())
					}
					assertNodeSettingsReadPhase(t, base, mode, 0)
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback error parity mismatch:\nbatch:    %q\nfallback: %q", errMsgs[0], errMsgs[1])
			}
		})
	}
}

func TestNodeSettingsSyncer_ContextCanceled(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var errMsgs []string
	for _, mode := range nodeSettingsStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &nodeSettingsFakeDB{
				platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{}`)},
				nodes:            []sqlc.ListNodeSettingsNodesRow{{ID: "nod_1", TenantID: "tnt_a", NodeSettingsHash: "stale"}},
			}
			st, base := mode.make(db)
			sender := &nodeSettingsRecordingSender{}
			syncer := NewNodeSettingsSyncer(st, sender, newNodeSettingsTestLogger())

			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			err := syncer.SyncNodeSettings(ctx, now)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if db.queries.Load() != 0 {
				t.Fatalf("queries = %d, want 0 on canceled context", db.queries.Load())
			}
			if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
				t.Fatalf("expected 0 store calls on canceled context, got batch=%d withScope=%d",
					base.batchCalls.Load(), base.withScopeCalls.Load())
			}
			if sender.calls.Load() != 0 {
				t.Fatalf("SendControl calls = %d, want 0", sender.calls.Load())
			}
			errMsgs = append(errMsgs, err.Error())
		})
	}
	if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
		t.Fatalf("batch vs fallback canceled error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
	}
}

func BenchmarkNodeSettingsSyncer_SyncNodeSettings_Latency(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	_, currentVersion, err := nodeSettingsMessage(domain.DefaultImageBuildSettings())
	if err != nil {
		b.Fatalf("nodeSettingsMessage: %v", err)
	}

	upToDateNodes := make([]sqlc.ListNodeSettingsNodesRow, 16)
	for i := range upToDateNodes {
		upToDateNodes[i] = sqlc.ListNodeSettingsNodesRow{
			ID:               fmt.Sprintf("nod_%02d", i),
			TenantID:         fmt.Sprintf("tnt_%02d", i%4),
			NodeSettingsHash: currentVersion,
		}
	}

	b.Run("5msRTT", func(b *testing.B) {
		b.Run("Before_WithScope_4RTTs", func(b *testing.B) {
			db := &nodeSettingsFakeDB{
				skipHistory:      true,
				platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{}`)},
				nodes:            upToDateNodes,
			}
			st := &nodeSettingsFallbackStore{
				nodeSettingsBaseStore: nodeSettingsBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			syncer := NewNodeSettingsSyncer(st, &nodeSettingsRecordingSender{}, newNodeSettingsTestLogger())

			b.ResetTimer()
			for range b.N {
				if err := syncer.SyncNodeSettings(ctx, now); err != nil {
					b.Fatalf("SyncNodeSettings: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "read_rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := &nodeSettingsFakeDB{
				skipHistory:      true,
				platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{}`)},
				nodes:            upToDateNodes,
			}
			st := &nodeSettingsBatchStore{
				nodeSettingsBaseStore: nodeSettingsBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			syncer := NewNodeSettingsSyncer(st, &nodeSettingsRecordingSender{}, newNodeSettingsTestLogger())

			b.ResetTimer()
			for range b.N {
				if err := syncer.SyncNodeSettings(ctx, now); err != nil {
					b.Fatalf("SyncNodeSettings: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "read_rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}
