package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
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

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var errImageBuildBatchQueued = errors.New("test: sqlc query queued into image build read batch")

type imageBuildCapturedQuery struct {
	sql  string
	args []any
}

type imageBuildCaptureDBTX struct {
	queries []imageBuildCapturedQuery
}

func (c *imageBuildCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, imageBuildCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errImageBuildBatchQueued
}

func (c *imageBuildCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, imageBuildCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errImageBuildBatchQueued
}

func (c *imageBuildCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, imageBuildCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return imageBuildCaptureRow{}
}

type imageBuildCaptureRow struct{}

func (imageBuildCaptureRow) Scan(_ ...any) error { return errImageBuildBatchQueued }

type imageBuildReplayDBTX struct {
	db       *imageBuildFakeDB
	captured []imageBuildCapturedQuery
	used     int
}

func (r *imageBuildReplayDBTX) nextCaptured() (imageBuildCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return imageBuildCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *imageBuildReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *imageBuildReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *imageBuildReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return imageBuildRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type imageBuildCountingDBTX struct {
	db     *imageBuildFakeDB
	onCall func()
}

func (c *imageBuildCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *imageBuildCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *imageBuildCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type imageBuildRow struct {
	val any
	err error
}

func (r imageBuildRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if b, ok := r.val.(bool); ok {
		if len(dest) != 1 {
			return fmt.Errorf("bool row scan dest len=%d, want 1", len(dest))
		}
		ptr, ok := dest[0].(*bool)
		if !ok {
			return fmt.Errorf("bool row scan dest type=%T, want *bool", dest[0])
		}
		*ptr = b
		return nil
	}
	return scanStructFields(r.val, dest...)
}

type imageBuildLogKey struct {
	buildID string
	seq     int32
}

type recordedAppendChunkCall struct {
	tenantID  string
	buildID   string
	seq       int32
	chunk     []byte
	bytes     int64
	truncated bool
}

type recordedLogBytesCall struct {
	bytes     int64
	truncated bool
	tenantID  string
	buildID   string
}

type recordedQueuedQuery struct {
	platforms       []string
	excludedTenants []string
	afterCreatedAt  pgtype.Timestamptz
	afterID         pgtype.Text
	maxRows         int32
}

type imageBuildFakeDB struct {
	mu          sync.Mutex
	skipHistory bool
	now         time.Time

	builders          []sqlc.ListImageBuilderNodesRow
	listBuildersErr   error
	activeByTenant    []sqlc.CountActiveImageBuildsByTenantRow
	countActiveErr    error
	queuedPages       [][]sqlc.CustomImageBuild
	listQueuedErrAt   map[int]error
	listQueuedPageIdx int

	tenants   map[string]sqlc.Tenant
	plans     map[string]sqlc.Plan
	images    map[string]sqlc.CustomImage
	revisions map[string]sqlc.CustomImageRevision

	builds             map[string]sqlc.CustomImageBuild
	logs               map[imageBuildLogKey][]byte
	platformSettings   sqlc.PlatformSetting
	getBuildErr        error
	platformSettingErr error
	appendChunkErr     error
	insertLogErr       error
	recordBytesErr     error

	lastHeartbeatAfter pgtype.Timestamptz
	queuedQueries      []recordedQueuedQuery
	claimedBuildIDs    []string
	appendChunkCalls   []recordedAppendChunkCall
	recordBytesCalls   []recordedLogBytesCall
	events             []string

	queries          atomic.Int64
	listBuilderCalls atomic.Int64
	countActiveCalls atomic.Int64
	listQueuedCalls  atomic.Int64
	getBuildCalls    atomic.Int64
	settingsCalls    atomic.Int64
	appendCalls      atomic.Int64
	insertLogCalls   atomic.Int64
	recordCalls      atomic.Int64
}

func (d *imageBuildFakeDB) eventSnapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.events...)
}

func (d *imageBuildFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: InsertImageBuildLog :execrows"):
		d.insertLogCalls.Add(1)
		if len(args) != 4 {
			return pgconn.CommandTag{}, fmt.Errorf("InsertImageBuildLog args len=%d, want 4", len(args))
		}
		buildID, _ := args[1].(string)
		seq, _ := args[2].(int32)
		chunk, _ := args[3].([]byte)
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.skipHistory {
			d.events = append(d.events, "insert_image_build_log")
		}
		if d.insertLogErr != nil {
			return pgconn.CommandTag{}, d.insertLogErr
		}
		if d.logs == nil {
			d.logs = map[imageBuildLogKey][]byte{}
		}
		key := imageBuildLogKey{buildID: buildID, seq: seq}
		if _, exists := d.logs[key]; exists {
			return pgconn.NewCommandTag("INSERT 0 0"), nil
		}
		d.logs[key] = append([]byte(nil), chunk...)
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	case strings.Contains(sql, "name: RecordImageBuildLogBytes :exec"):
		d.recordCalls.Add(1)
		if len(args) != 4 {
			return pgconn.CommandTag{}, fmt.Errorf("RecordImageBuildLogBytes args len=%d, want 4", len(args))
		}
		deltaBytes, _ := args[0].(int64)
		truncated, _ := args[1].(bool)
		tenantID, _ := args[2].(string)
		buildID, _ := args[3].(string)
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.skipHistory {
			d.events = append(d.events, "record_image_build_log_bytes")
			d.recordBytesCalls = append(d.recordBytesCalls, recordedLogBytesCall{
				bytes:     deltaBytes,
				truncated: truncated,
				tenantID:  tenantID,
				buildID:   buildID,
			})
		}
		if d.recordBytesErr != nil {
			return pgconn.CommandTag{}, d.recordBytesErr
		}
		if b, ok := d.builds[buildID]; ok && b.TenantID == tenantID {
			b.LogBytes += deltaBytes
			b.LogTruncated = b.LogTruncated || truncated
			if !d.now.IsZero() {
				b.LastReportAt = ts(d.now)
				b.UpdatedAt = ts(d.now)
			}
			d.builds[buildID] = b
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(sql, "name: InsertAuditLog :exec"):
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *imageBuildFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: ListImageBuilderNodes :many"):
		d.listBuilderCalls.Add(1)
		if len(args) != 1 {
			return nil, fmt.Errorf("ListImageBuilderNodes args len=%d, want 1", len(args))
		}
		hb, _ := args[0].(pgtype.Timestamptz)
		d.mu.Lock()
		if !d.skipHistory {
			d.lastHeartbeatAfter = hb
			d.events = append(d.events, "list_image_builder_nodes")
		}
		err := d.listBuildersErr
		rows := append([]sqlc.ListImageBuilderNodesRow(nil), d.builders...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListImageBuilderNodesRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: CountActiveImageBuildsByTenant :many"):
		d.countActiveCalls.Add(1)
		if len(args) != 0 {
			return nil, fmt.Errorf("CountActiveImageBuildsByTenant args len=%d, want 0", len(args))
		}
		d.mu.Lock()
		if !d.skipHistory {
			d.events = append(d.events, "count_active_image_builds_by_tenant")
		}
		err := d.countActiveErr
		rows := append([]sqlc.CountActiveImageBuildsByTenantRow(nil), d.activeByTenant...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.CountActiveImageBuildsByTenantRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListQueuedImageBuilds :many"):
		callIdx := int(d.listQueuedCalls.Add(1))
		if len(args) != 5 {
			return nil, fmt.Errorf("ListQueuedImageBuilds args len=%d, want 5", len(args))
		}
		platforms, _ := args[0].([]string)
		excluded, _ := args[1].([]string)
		afterCreatedAt, _ := args[2].(pgtype.Timestamptz)
		afterID, _ := args[3].(pgtype.Text)
		maxRows, _ := args[4].(int32)
		d.mu.Lock()
		if !d.skipHistory {
			d.events = append(d.events, fmt.Sprintf("list_queued_image_builds:%d", callIdx))
			d.queuedQueries = append(d.queuedQueries, recordedQueuedQuery{
				platforms:       append([]string(nil), platforms...),
				excludedTenants: append([]string(nil), excluded...),
				afterCreatedAt:  afterCreatedAt,
				afterID:         afterID,
				maxRows:         maxRows,
			})
		}
		if err := d.listQueuedErrAt[callIdx]; err != nil {
			d.mu.Unlock()
			return nil, err
		}
		var rows []sqlc.CustomImageBuild
		if d.listQueuedPageIdx < len(d.queuedPages) {
			rows = append([]sqlc.CustomImageBuild(nil), d.queuedPages[d.listQueuedPageIdx]...)
			d.listQueuedPageIdx++
		}
		d.mu.Unlock()
		return &structRows[sqlc.CustomImageBuild]{rows: rows, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *imageBuildFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetImageBuildOfNode :one"):
		d.getBuildCalls.Add(1)
		if len(args) != 3 {
			return imageBuildRow{err: fmt.Errorf("GetImageBuildOfNode args len=%d, want 3", len(args))}
		}
		tenantID, _ := args[0].(string)
		buildID, _ := args[1].(string)
		nodeID, _ := args[2].(pgtype.Text)
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.skipHistory {
			d.events = append(d.events, "get_build_of_node")
		}
		if d.getBuildErr != nil {
			return imageBuildRow{err: d.getBuildErr}
		}
		b, ok := d.builds[buildID]
		if !ok || b.TenantID != tenantID || b.BuilderNodeID != nodeID {
			return imageBuildRow{err: pgx.ErrNoRows}
		}
		return imageBuildRow{val: b}

	case strings.Contains(sql, "name: GetPlatformSettings :one"):
		d.settingsCalls.Add(1)
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.skipHistory {
			d.events = append(d.events, "get_platform_settings")
		}
		if d.platformSettingErr != nil {
			return imageBuildRow{err: d.platformSettingErr}
		}
		return imageBuildRow{val: d.platformSettings}

	case strings.Contains(sql, "name: AppendImageBuildLogChunk :one"):
		d.appendCalls.Add(1)
		if len(args) != 6 {
			return imageBuildRow{err: fmt.Errorf("AppendImageBuildLogChunk args len=%d, want 6", len(args))}
		}
		tenantID, _ := args[0].(string)
		buildID, _ := args[1].(string)
		seq, _ := args[2].(int32)
		chunk, _ := args[3].([]byte)
		deltaBytes, _ := args[4].(int64)
		truncated, _ := args[5].(bool)
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.skipHistory {
			d.events = append(d.events, "append_image_build_log_chunk")
			d.appendChunkCalls = append(d.appendChunkCalls, recordedAppendChunkCall{
				tenantID:  tenantID,
				buildID:   buildID,
				seq:       seq,
				chunk:     append([]byte(nil), chunk...),
				bytes:     deltaBytes,
				truncated: truncated,
			})
		}
		if d.appendChunkErr != nil {
			return imageBuildRow{err: d.appendChunkErr}
		}
		if d.logs == nil {
			d.logs = map[imageBuildLogKey][]byte{}
		}
		key := imageBuildLogKey{buildID: buildID, seq: seq}
		if _, exists := d.logs[key]; exists {
			return imageBuildRow{val: false}
		}
		d.logs[key] = append([]byte(nil), chunk...)
		if b, ok := d.builds[buildID]; ok && b.TenantID == tenantID {
			b.LogBytes += deltaBytes
			b.LogTruncated = b.LogTruncated || truncated
			if !d.now.IsZero() {
				b.LastReportAt = ts(d.now)
				b.UpdatedAt = ts(d.now)
			}
			d.builds[buildID] = b
		}
		return imageBuildRow{val: true}

	case strings.Contains(sql, "name: GetTenant :one"):
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		defer d.mu.Unlock()
		t, ok := d.tenants[tenantID]
		if !ok {
			return imageBuildRow{err: pgx.ErrNoRows}
		}
		return imageBuildRow{val: t}

	case strings.Contains(sql, "name: GetPlan :one"):
		planID, _ := args[0].(string)
		d.mu.Lock()
		defer d.mu.Unlock()
		p, ok := d.plans[planID]
		if !ok {
			return imageBuildRow{err: pgx.ErrNoRows}
		}
		return imageBuildRow{val: p}

	case strings.Contains(sql, "name: GetCustomImage :one"):
		imageID, _ := args[1].(string)
		d.mu.Lock()
		defer d.mu.Unlock()
		img, ok := d.images[imageID]
		if !ok {
			return imageBuildRow{err: pgx.ErrNoRows}
		}
		return imageBuildRow{val: img}

	case strings.Contains(sql, "name: GetCustomImageRevision :one"):
		imageID, _ := args[1].(string)
		d.mu.Lock()
		defer d.mu.Unlock()
		rev, ok := d.revisions[imageID]
		if !ok {
			return imageBuildRow{err: pgx.ErrNoRows}
		}
		return imageBuildRow{val: rev}

	case strings.Contains(sql, "name: ClaimImageBuild :one"):
		if len(args) != 8 {
			return imageBuildRow{err: fmt.Errorf("ClaimImageBuild args len=%d, want 8", len(args))}
		}
		targetID, _ := args[0].(pgtype.Text)
		nodeID, _ := args[1].(pgtype.Text)
		nowTS, _ := args[2].(pgtype.Timestamptz)
		deadlineTS, _ := args[3].(pgtype.Timestamptz)
		repo, _ := args[4].(string)
		baseRef, _ := args[5].(pgtype.Text)
		tenantID, _ := args[6].(string)
		buildID, _ := args[7].(string)
		d.mu.Lock()
		defer d.mu.Unlock()
		b, ok := d.builds[buildID]
		if !ok || b.TenantID != tenantID || b.Status != domain.BuildQueued {
			return imageBuildRow{err: pgx.ErrNoRows}
		}
		b.Status = domain.BuildPreparing
		b.BuilderTargetID = targetID
		b.BuilderNodeID = nodeID
		b.StartedAt = nowTS
		b.DeadlineAt = deadlineTS
		b.LastReportAt = nowTS
		b.ImageRepository = repo
		if baseRef.Valid {
			b.BaseImageRef = baseRef.String
		}
		d.builds[buildID] = b
		if !d.skipHistory {
			d.claimedBuildIDs = append(d.claimedBuildIDs, buildID)
		}
		return imageBuildRow{val: b}

	default:
		return imageBuildRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type imageBuildBaseStore struct {
	db          *imageBuildFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *imageBuildBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *imageBuildBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *imageBuildBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&imageBuildCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *imageBuildBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&imageBuildCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *imageBuildBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type imageBuildFallbackStore struct {
	imageBuildBaseStore
}

type imageBuildBatchStore struct {
	imageBuildBaseStore
}

func (s *imageBuildBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}

	capDB := &imageBuildCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errImageBuildBatchQueued) {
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
	repDB := &imageBuildReplayDBTX{db: s.db, captured: capDB.queries}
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

type imageBuildStoreMode struct {
	name  string
	batch bool
	make  func(db *imageBuildFakeDB) (Store, *imageBuildBaseStore)
}

func imageBuildStoreModes() []imageBuildStoreMode {
	return []imageBuildStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *imageBuildFakeDB) (Store, *imageBuildBaseStore) {
				st := &imageBuildBatchStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}
				return st, &st.imageBuildBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *imageBuildFakeDB) (Store, *imageBuildBaseStore) {
				st := &imageBuildFallbackStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}
				return st, &st.imageBuildBaseStore
			},
		},
	}
}

type imageBuildFakeClock struct{ t time.Time }

func (c imageBuildFakeClock) Now() time.Time { return c.t }

type sentImageBuildMsg struct {
	nodeID  string
	buildID string
}

type fakeImageBuildNodeControl struct {
	mu   sync.Mutex
	sent []sentImageBuildMsg
	err  error
}

func (f *fakeImageBuildNodeControl) Send(_ context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if run := msg.GetRunImageBuild(); run != nil {
		f.sent = append(f.sent, sentImageBuildMsg{nodeID: nodeID, buildID: run.GetBuildId()})
	}
	return nil
}

func (f *fakeImageBuildNodeControl) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return nil, errors.New("unexpected OpenStream")
}

func newTestImageBuildRegistry(t testing.TB, now time.Time) *RegistryService {
	t.Helper()
	keyPEM, certPEM, err := registry.GenerateKeyPair("test", time.Hour, now)
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	signer, err := registry.NewSigner(keyPEM, certPEM, "opengent", "opengent-registry", imageBuildFakeClock{t: now})
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	return NewRegistryService(nil, nil, nil, imageBuildFakeClock{t: now}, RegistryConfig{
		Enabled:   true,
		Host:      "registry.example.test",
		Namespace: "opengent",
	}, signer, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func makeTestBuilderRow(id, targetID, arch string, cpuMillis, memoryBytes int64, active, activeAMD64, activeARM64 int32) sqlc.ListImageBuilderNodesRow {
	capJSON, _ := json.Marshal(resourceJSON{CPUMillis: cpuMillis, MemoryBytes: memoryBytes})
	return sqlc.ListImageBuilderNodesRow{
		ID:                id,
		TenantID:          ids.PoolTenant,
		TargetID:          targetID,
		Arch:              arch,
		SandboxRuntimes:   []string{"runsc"},
		Capacity:          capJSON,
		TargetType:        "docker",
		Role:              "builder",
		BuildEnabled:      true,
		ActiveBuilds:      active,
		ActiveAmd64Builds: activeAMD64,
		ActiveArm64Builds: activeARM64,
	}
}

func TestImageBuildDispatchZeroBuildersShortCircuit(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	settings := domain.DefaultImageBuildSettings()

	type modeOutcome struct {
		events []string
	}
	results := map[string]modeOutcome{}

	for _, mode := range imageBuildStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &imageBuildFakeDB{
				builders: nil,
				activeByTenant: []sqlc.CountActiveImageBuildsByTenantRow{
					{TenantID: "tnt_a", Active: 1},
				},
			}
			st, base := mode.make(db)
			svc := NewImageBuildService(st, nil, imageBuildFakeClock{t: now}, ImageBuildConfig{}, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

			if err := svc.dispatch(t.Context(), settings, now); err != nil {
				t.Fatalf("dispatch: %v", err)
			}

			if got := db.listBuilderCalls.Load(); got != 1 {
				t.Fatalf("listBuilderCalls = %d, want 1", got)
			}
			if got := db.countActiveCalls.Load(); got != 0 {
				t.Fatalf("countActiveCalls = %d, want 0 (strict short-circuit with 0 builders)", got)
			}
			if got := db.listQueuedCalls.Load(); got != 0 {
				t.Fatalf("listQueuedCalls = %d, want 0", got)
			}
			wantHeartbeat := now.Add(-nodeHeartbeatGrace)
			if !db.lastHeartbeatAfter.Valid || !db.lastHeartbeatAfter.Time.Equal(wantHeartbeat) {
				t.Fatalf("heartbeatAfter = %+v, want %v", db.lastHeartbeatAfter, wantHeartbeat)
			}

			wantScopes := []store.Scope{{Platform: true, ReadOnly: true}}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("withScopeCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 1 {
					t.Fatalf("rtts = %d, want 1 (3->1 RTT short-circuit)", got)
				}
				if !reflect.DeepEqual(base.batchScopes, wantScopes) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantScopes)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
				if got := base.rtts.Load(); got != 3 {
					t.Fatalf("rtts = %d, want 3", got)
				}
				if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
				}
			}

			results[mode.name] = modeOutcome{events: db.eventSnapshot()}
		})
	}

	if len(results) == 2 {
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("dual-mode mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	}
}

func TestImageBuildDispatchSaturatedBuildersSkipQueue(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	settings := domain.DefaultImageBuildSettings()
	settings.MaxConcurrentPerTenant = 2
	cpuMillis := int64(settings.CPUCores) * 1000
	memBytes := int64(settings.MemoryGiB) << 30

	type modeOutcome struct {
		events []string
	}
	results := map[string]modeOutcome{}

	for _, mode := range imageBuildStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &imageBuildFakeDB{
				builders: []sqlc.ListImageBuilderNodesRow{
					makeTestBuilderRow("nod_amd64", "tgt_1", "amd64", cpuMillis, memBytes, 1, 1, 0),
					makeTestBuilderRow("nod_arm64", "tgt_2", "arm64", cpuMillis, memBytes, 1, 0, 1),
				},
				activeByTenant: []sqlc.CountActiveImageBuildsByTenantRow{
					{TenantID: "tnt_a", Active: 1},
				},
			}
			st, base := mode.make(db)
			svc := NewImageBuildService(st, nil, imageBuildFakeClock{t: now}, ImageBuildConfig{}, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

			if err := svc.dispatch(t.Context(), settings, now); err != nil {
				t.Fatalf("dispatch: %v", err)
			}

			if got := db.listBuilderCalls.Load(); got != 1 {
				t.Fatalf("listBuilderCalls = %d, want 1", got)
			}
			if got := db.countActiveCalls.Load(); got != 1 {
				t.Fatalf("countActiveCalls = %d, want 1", got)
			}
			if got := db.listQueuedCalls.Load(); got != 0 {
				t.Fatalf("listQueuedCalls = %d, want 0 (all arches saturated)", got)
			}

			wantScopes := []store.Scope{
				{Platform: true, ReadOnly: true},
				{Platform: true, ReadOnly: true},
			}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 2 {
					t.Fatalf("batchCalls = %d, want 2", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("withScopeCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 2 {
					t.Fatalf("rtts = %d, want 2", got)
				}
				if !reflect.DeepEqual(base.batchScopes, wantScopes) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantScopes)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 2 {
					t.Fatalf("withScopeCalls = %d, want 2", got)
				}
				if got := base.rtts.Load(); got != 6 {
					t.Fatalf("rtts = %d, want 6", got)
				}
				if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
				}
			}

			results[mode.name] = modeOutcome{events: db.eventSnapshot()}
		})
	}

	if len(results) == 2 {
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("dual-mode mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	}
}

func TestImageBuildDispatchFirstPageReadRTTs(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	settings := domain.DefaultImageBuildSettings()
	settings.MaxConcurrentPerTenant = 2
	cpuMillis := int64(settings.CPUCores) * 1000
	memBytes := int64(settings.MemoryGiB) << 30

	type modeOutcome struct {
		events        []string
		queuedQueries []recordedQueuedQuery
	}
	results := map[string]modeOutcome{}

	for _, mode := range imageBuildStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &imageBuildFakeDB{
				builders: []sqlc.ListImageBuilderNodesRow{
					makeTestBuilderRow("nod_amd64", "tgt_1", "amd64", cpuMillis*2, memBytes*2, 0, 0, 0),
				},
				activeByTenant: []sqlc.CountActiveImageBuildsByTenantRow{
					{TenantID: "tnt_z", Active: 2},
					{TenantID: "tnt_a", Active: 3},
					{TenantID: "tnt_ok", Active: 1},
				},
				queuedPages: [][]sqlc.CustomImageBuild{nil},
			}
			st, base := mode.make(db)
			svc := NewImageBuildService(st, nil, imageBuildFakeClock{t: now}, ImageBuildConfig{}, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

			if err := svc.dispatch(t.Context(), settings, now); err != nil {
				t.Fatalf("dispatch: %v", err)
			}

			if len(db.queuedQueries) != 1 {
				t.Fatalf("queuedQueries len = %d, want 1", len(db.queuedQueries))
			}
			q0 := db.queuedQueries[0]
			if !reflect.DeepEqual(q0.platforms, []string{domain.PlatformAMD64}) {
				t.Fatalf("platforms = %v, want [%s]", q0.platforms, domain.PlatformAMD64)
			}
			if !reflect.DeepEqual(q0.excludedTenants, []string{"tnt_a", "tnt_z"}) {
				t.Fatalf("excludedTenants = %v, want [tnt_a tnt_z]", q0.excludedTenants)
			}
			if q0.afterCreatedAt.Valid || q0.afterID.Valid || q0.maxRows != imageBuildDispatchBatch {
				t.Fatalf("cursor/limit = (%+v, %+v, %d), want (invalid, invalid, %d)", q0.afterCreatedAt, q0.afterID, q0.maxRows, imageBuildDispatchBatch)
			}

			wantScopes := []store.Scope{
				{Platform: true, ReadOnly: true},
				{Platform: true, ReadOnly: true},
				{Platform: true, ReadOnly: true},
			}
			if mode.batch {
				if got := base.batchCalls.Load(); got != 3 {
					t.Fatalf("batchCalls = %d, want 3", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("withScopeCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 3 {
					t.Fatalf("rtts = %d, want 3 (7->3 RTTs)", got)
				}
				if !reflect.DeepEqual(base.batchScopes, wantScopes) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantScopes)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 3 {
					t.Fatalf("withScopeCalls = %d, want 3", got)
				}
				if got := base.rtts.Load(); got != 9 {
					t.Fatalf("rtts = %d, want 9", got)
				}
				if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
				}
			}

			results[mode.name] = modeOutcome{
				events:        db.eventSnapshot(),
				queuedQueries: append([]recordedQueuedQuery(nil), db.queuedQueries...),
			}
		})
	}

	if len(results) == 2 {
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("dual-mode mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	}
}

func TestImageBuildDispatchMultiPageAndClaimParity(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	settings := domain.DefaultImageBuildSettings()
	settings.MaxConcurrentPerTenant = 2
	cpuMillis := int64(settings.CPUCores) * 1000
	memBytes := int64(settings.MemoryGiB) << 30
	regSvc := newTestImageBuildRegistry(t, now)

	const (
		tntOne     = "tnt_00000000000000000000000001"
		tntArm     = "tnt_00000000000000000000000002"
		tntArmWait = "tnt_00000000000000000000000003"
		tntB       = "tnt_00000000000000000000000004"
		tntC       = "tnt_00000000000000000000000005"
		tntSat     = "tnt_00000000000000000000000009"
	)

	makeFixture := func() *imageBuildFakeDB {
		baseTime := now.Add(-10 * time.Minute)
		plan := sqlc.Plan{
			ID:            "pln_default",
			DefaultQuotas: []byte(`{}`),
			ImageQuotas:   []byte(`{}`),
		}
		tenants := map[string]sqlc.Tenant{}
		images := map[string]sqlc.CustomImage{}
		revisions := map[string]sqlc.CustomImageRevision{}
		builds := map[string]sqlc.CustomImageBuild{}

		addTenant := func(tid string) {
			if _, ok := tenants[tid]; ok {
				return
			}
			tenants[tid] = sqlc.Tenant{
				ID:             tid,
				PlanID:         plan.ID,
				QuotaOverrides: []byte(`{}`),
				Branding:       []byte(`{}`),
				SecurityPolicy: []byte(`{}`),
				Status:         domain.TenantActive,
			}
			imgID := "cim_" + tid
			images[imgID] = sqlc.CustomImage{ID: imgID, TenantID: tid, Key: "app"}
			revisions[imgID] = sqlc.CustomImageRevision{
				TenantID:      tid,
				CustomImageID: imgID,
				Revision:      1,
				Spec:          []byte(`{}`),
				Dockerfile:    "FROM scratch\n",
			}
		}

		makeBuild := func(id, tid, platform string, offset time.Duration) sqlc.CustomImageBuild {
			addTenant(tid)
			tDir, err := domain.RegistryTenantDir(tid)
			if err != nil {
				t.Fatalf("RegistryTenantDir(%s): %v", tid, err)
			}
			b := sqlc.CustomImageBuild{
				ID:            id,
				TenantID:      tid,
				CustomImageID: "cim_" + tid,
				Revision:      1,
				BaseImageRef:  "ghcr.io/opengent/runtime@sha256:" + strings.Repeat("a", 64),
				ImageRef:      "registry.example.test/opengent/" + tDir + "/app@sha256:" + strings.Repeat("b", 64),
				Platform:      platform,
				Trigger:       domain.BuildTriggerRescan,
				Status:        domain.BuildQueued,
				CreatedAt:     ts(baseTime.Add(offset)),
			}
			builds[id] = b
			return b
		}

		page1 := make([]sqlc.CustomImageBuild, 0, imageBuildDispatchBatch)
		page1 = append(page1, makeBuild("cib_p1_00", tntOne, domain.PlatformAMD64, 0))
		page1 = append(page1, makeBuild("cib_p1_01", tntOne, domain.PlatformAMD64, time.Second))
		page1 = append(page1, makeBuild("cib_p1_02", tntArm, domain.PlatformARM64, 2*time.Second))
		for i := 3; i < imageBuildDispatchBatch; i++ {
			page1 = append(page1, makeBuild(fmt.Sprintf("cib_p1_%02d", i), tntArmWait, domain.PlatformARM64, time.Duration(i)*time.Second))
		}

		page2 := []sqlc.CustomImageBuild{
			makeBuild("cib_p2_00", tntB, domain.PlatformAMD64, 100*time.Second),
			makeBuild("cib_p2_01", tntC, domain.PlatformAMD64, 101*time.Second),
		}

		return &imageBuildFakeDB{
			builders: []sqlc.ListImageBuilderNodesRow{
				makeTestBuilderRow("nod_amd64", "tgt_amd64", "amd64", cpuMillis*2, memBytes*2, 0, 0, 0),
				makeTestBuilderRow("nod_arm64", "tgt_arm64", "arm64", cpuMillis, memBytes, 0, 0, 0),
			},
			activeByTenant: []sqlc.CountActiveImageBuildsByTenantRow{
				{TenantID: tntSat, Active: 2},
				{TenantID: tntOne, Active: 1},
			},
			queuedPages: [][]sqlc.CustomImageBuild{page1, page2},
			tenants:     tenants,
			plans:       map[string]sqlc.Plan{plan.ID: plan},
			images:      images,
			revisions:   revisions,
			builds:      builds,
		}
	}

	type modeOutcome struct {
		claimed       []string
		sent          []sentImageBuildMsg
		queuedQueries []recordedQueuedQuery
		events        []string
	}
	results := map[string]modeOutcome{}

	for _, mode := range imageBuildStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeFixture()
			st, base := mode.make(db)
			nodes := &fakeImageBuildNodeControl{}
			rec := audit.NewRecorder(imageBuildFakeClock{t: now})
			var logBuf bytes.Buffer
			svc := NewImageBuildService(st, rec, imageBuildFakeClock{t: now}, ImageBuildConfig{}, nodes, regSvc, nil, slog.New(slog.NewTextHandler(&logBuf, nil)))

			if err := svc.dispatch(t.Context(), settings, now); err != nil {
				t.Fatalf("dispatch: %v (logs: %s)", err, logBuf.String())
			}

			wantClaimed := []string{"cib_p1_00", "cib_p1_02", "cib_p2_00"}
			if !reflect.DeepEqual(db.claimedBuildIDs, wantClaimed) {
				t.Fatalf("claimedBuildIDs = %v, want %v (logs: %s)", db.claimedBuildIDs, wantClaimed, logBuf.String())
			}
			wantSent := []sentImageBuildMsg{
				{nodeID: "nod_amd64", buildID: "cib_p1_00"},
				{nodeID: "nod_arm64", buildID: "cib_p1_02"},
				{nodeID: "nod_amd64", buildID: "cib_p2_00"},
			}
			if !reflect.DeepEqual(nodes.sent, wantSent) {
				t.Fatalf("sent = %+v, want %+v", nodes.sent, wantSent)
			}

			if len(db.queuedQueries) != 2 {
				t.Fatalf("queuedQueries len = %d, want 2", len(db.queuedQueries))
			}
			q0 := db.queuedQueries[0]
			if !reflect.DeepEqual(q0.platforms, []string{domain.PlatformAMD64, domain.PlatformARM64}) {
				t.Fatalf("page1 platforms = %v, want [amd64 arm64]", q0.platforms)
			}
			if !reflect.DeepEqual(q0.excludedTenants, []string{tntSat}) {
				t.Fatalf("page1 excludedTenants = %v, want [%s]", q0.excludedTenants, tntSat)
			}
			if q0.afterCreatedAt.Valid || q0.afterID.Valid {
				t.Fatalf("page1 cursor should be empty, got (%+v, %+v)", q0.afterCreatedAt, q0.afterID)
			}
			q1 := db.queuedQueries[1]
			if !reflect.DeepEqual(q1.platforms, []string{domain.PlatformAMD64}) {
				t.Fatalf("page2 platforms = %v, want [amd64]", q1.platforms)
			}
			if !reflect.DeepEqual(q1.excludedTenants, []string{tntOne, tntSat}) {
				t.Fatalf("page2 excludedTenants = %v, want [%s %s]", q1.excludedTenants, tntOne, tntSat)
			}
			lastP1 := db.queuedPages[0][imageBuildDispatchBatch-1]
			if !q1.afterCreatedAt.Valid || !q1.afterCreatedAt.Time.Equal(lastP1.CreatedAt.Time) || q1.afterID.String != lastP1.ID {
				t.Fatalf("page2 cursor = (%+v, %+v), want (%v, %s)", q1.afterCreatedAt, q1.afterID, lastP1.CreatedAt.Time, lastP1.ID)
			}

			if mode.batch {
				if got := base.batchCalls.Load(); got != 4 {
					t.Fatalf("batchCalls = %d, want 4", got)
				}
				if got := base.withScopeCalls.Load(); got != 3 {
					t.Fatalf("withScopeCalls = %d, want 3 (one per claimed build)", got)
				}
				wantReadScopes := []store.Scope{
					{Platform: true, ReadOnly: true},
					{Platform: true, ReadOnly: true},
					{Platform: true, ReadOnly: true},
					{Platform: true, ReadOnly: true},
				}
				if !reflect.DeepEqual(base.batchScopes, wantReadScopes) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantReadScopes)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 7 {
					t.Fatalf("withScopeCalls = %d, want 7", got)
				}
			}

			results[mode.name] = modeOutcome{
				claimed:       append([]string(nil), db.claimedBuildIDs...),
				sent:          append([]sentImageBuildMsg(nil), nodes.sent...),
				queuedQueries: append([]recordedQueuedQuery(nil), db.queuedQueries...),
				events:        db.eventSnapshot(),
			}
		})
	}

	if len(results) == 2 {
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("dual-mode mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	}
}

func TestImageBuildDispatchErrorPropagation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	settings := domain.DefaultImageBuildSettings()
	settings.MaxConcurrentPerTenant = 2
	cpuMillis := int64(settings.CPUCores) * 1000
	memBytes := int64(settings.MemoryGiB) << 30

	buildersErr := errors.New("builders query failed")
	activeErr := errors.New("active count failed")
	queuePage1Err := errors.New("queue page 1 failed")
	queuePage2Err := errors.New("queue page 2 failed")

	type errCase struct {
		name             string
		makeDB           func() *imageBuildFakeDB
		wantErr          error
		wantPrefix       string
		wantBuilderCalls int64
		wantActiveCalls  int64
		wantQueuedCalls  int64
	}

	cases := []errCase{
		{
			name: "ListImageBuilderNodes",
			makeDB: func() *imageBuildFakeDB {
				return &imageBuildFakeDB{listBuildersErr: buildersErr}
			},
			wantErr:          buildersErr,
			wantPrefix:       "load image builders:",
			wantBuilderCalls: 1,
			wantActiveCalls:  0,
			wantQueuedCalls:  0,
		},
		{
			name: "CountActiveImageBuildsByTenant",
			makeDB: func() *imageBuildFakeDB {
				return &imageBuildFakeDB{
					builders:       []sqlc.ListImageBuilderNodesRow{makeTestBuilderRow("nod_1", "tgt_1", "amd64", cpuMillis, memBytes, 0, 0, 0)},
					countActiveErr: activeErr,
				}
			},
			wantErr:          activeErr,
			wantPrefix:       "load image builders:",
			wantBuilderCalls: 1,
			wantActiveCalls:  1,
			wantQueuedCalls:  0,
		},
		{
			name: "ListQueuedImageBuildsPage1",
			makeDB: func() *imageBuildFakeDB {
				return &imageBuildFakeDB{
					builders:        []sqlc.ListImageBuilderNodesRow{makeTestBuilderRow("nod_1", "tgt_1", "amd64", cpuMillis, memBytes, 0, 0, 0)},
					listQueuedErrAt: map[int]error{1: queuePage1Err},
				}
			},
			wantErr:          queuePage1Err,
			wantPrefix:       "load image build queue:",
			wantBuilderCalls: 1,
			wantActiveCalls:  1,
			wantQueuedCalls:  1,
		},
		{
			name: "ListQueuedImageBuildsPage2",
			makeDB: func() *imageBuildFakeDB {
				page1 := make([]sqlc.CustomImageBuild, imageBuildDispatchBatch)
				for i := range page1 {
					page1[i] = sqlc.CustomImageBuild{
						ID:        fmt.Sprintf("cib_%02d", i),
						TenantID:  "tnt_sat",
						Platform:  domain.PlatformAMD64,
						Status:    domain.BuildQueued,
						CreatedAt: ts(now.Add(time.Duration(i) * time.Second)),
					}
				}
				return &imageBuildFakeDB{
					builders: []sqlc.ListImageBuilderNodesRow{makeTestBuilderRow("nod_1", "tgt_1", "amd64", cpuMillis, memBytes, 0, 0, 0)},
					activeByTenant: []sqlc.CountActiveImageBuildsByTenantRow{
						{TenantID: "tnt_sat", Active: 2},
					},
					queuedPages:     [][]sqlc.CustomImageBuild{page1},
					listQueuedErrAt: map[int]error{2: queuePage2Err},
				}
			},
			wantErr:          queuePage2Err,
			wantPrefix:       "load image build queue:",
			wantBuilderCalls: 1,
			wantActiveCalls:  1,
			wantQueuedCalls:  2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			results := map[string]string{}
			for _, mode := range imageBuildStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.makeDB()
					st, _ := mode.make(db)
					svc := NewImageBuildService(st, nil, imageBuildFakeClock{t: now}, ImageBuildConfig{}, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

					err := svc.dispatch(t.Context(), settings, now)
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("dispatch err = %v, want errors.Is(%v)", err, tc.wantErr)
					}
					if !strings.Contains(err.Error(), tc.wantPrefix) {
						t.Fatalf("dispatch err = %q, want substring %q", err.Error(), tc.wantPrefix)
					}
					if db.listBuilderCalls.Load() != tc.wantBuilderCalls ||
						db.countActiveCalls.Load() != tc.wantActiveCalls ||
						db.listQueuedCalls.Load() != tc.wantQueuedCalls {
						t.Fatalf("calls = (%d, %d, %d), want (%d, %d, %d)",
							db.listBuilderCalls.Load(), db.countActiveCalls.Load(), db.listQueuedCalls.Load(),
							tc.wantBuilderCalls, tc.wantActiveCalls, tc.wantQueuedCalls)
					}
					results[mode.name] = err.Error()
				})
			}
			if len(results) == 2 && results["WithScopeReadBatch"] != results["FallbackWithScope"] {
				t.Fatalf("error string mismatch: batch=%q fallback=%q", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}
}

func TestAppendImageBuildLogNormalChunkAtomicCTE(t *testing.T) {
	t.Parallel()

	tenantID := ids.New(ids.Tenant)
	buildID := ids.New(ids.CustomImageBuild)
	nodeID := "nod_builder_1"
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Second)
	chunk := []byte("step 1: installing dependencies\n")

	db := &imageBuildFakeDB{
		now: t1,
		builds: map[string]sqlc.CustomImageBuild{
			buildID: {
				ID:            buildID,
				TenantID:      tenantID,
				BuilderNodeID: text(nodeID),
				LogBytes:      100,
				LogTruncated:  false,
				LastReportAt:  ts(t0),
				UpdatedAt:     ts(t0),
			},
		},
		platformSettings: sqlc.PlatformSetting{
			ID:         "default",
			ImageBuild: []byte(`{"log_mib":1}`),
		},
	}
	st := &imageBuildBatchStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}

	err := appendImageBuildLog(t.Context(), st, nodeID, &tunnelv1.ImageBuildLog{
		TenantId:  tenantID,
		BuildId:   buildID,
		Seq:       1,
		Data:      chunk,
		Truncated: false,
	})
	if err != nil {
		t.Fatalf("appendImageBuildLog: %v", err)
	}

	wantEvents := []string{"get_build_of_node", "get_platform_settings", "append_image_build_log_chunk"}
	if got := db.eventSnapshot(); !reflect.DeepEqual(got, wantEvents) {
		t.Fatalf("events = %v, want %v", got, wantEvents)
	}
	if db.insertLogCalls.Load() != 0 || db.recordCalls.Load() != 0 || db.appendCalls.Load() != 1 {
		t.Fatalf("write calls (insert=%d, record=%d, appendCTE=%d), want (0, 0, 1)",
			db.insertLogCalls.Load(), db.recordCalls.Load(), db.appendCalls.Load())
	}
	if got := st.rtts.Load(); got != 5 {
		t.Fatalf("rtts = %d, want 5 (down from legacy 6)", got)
	}
	if !reflect.DeepEqual(st.withScopeScopes, []store.Scope{{TenantID: tenantID}}) {
		t.Fatalf("withScopeScopes = %+v, want [{TenantID:%s ReadOnly:false}]", st.withScopeScopes, tenantID)
	}
	if len(db.appendChunkCalls) != 1 {
		t.Fatalf("appendChunkCalls len = %d, want 1", len(db.appendChunkCalls))
	}
	call := db.appendChunkCalls[0]
	if call.tenantID != tenantID || call.buildID != buildID || call.seq != 1 ||
		!slices.Equal(call.chunk, chunk) || call.bytes != int64(len(chunk)) || call.truncated {
		t.Fatalf("appendChunkCall = %+v, want tenant=%s build=%s seq=1 bytes=%d truncated=false",
			call, tenantID, buildID, len(chunk))
	}

	b := db.builds[buildID]
	if b.LogBytes != 100+int64(len(chunk)) || b.LogTruncated {
		t.Fatalf("build after append: log_bytes=%d log_truncated=%v, want %d false", b.LogBytes, b.LogTruncated, 100+len(chunk))
	}
	if !b.UpdatedAt.Time.Equal(t1) || !b.LastReportAt.Time.Equal(t1) {
		t.Fatalf("timestamps = (updated=%v, last_report=%v), want %v", b.UpdatedAt.Time, b.LastReportAt.Time, t1)
	}
	if got := db.logs[imageBuildLogKey{buildID: buildID, seq: 1}]; !slices.Equal(got, chunk) {
		t.Fatalf("stored chunk = %q, want %q", got, chunk)
	}
}

func TestAppendImageBuildLogDuplicateSeqNoOp(t *testing.T) {
	t.Parallel()

	tenantID := ids.New(ids.Tenant)
	buildID := ids.New(ids.CustomImageBuild)
	nodeID := "nod_builder_1"
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Second)
	t2 := t0.Add(20 * time.Second)
	origChunk := []byte("first delivery")

	db := &imageBuildFakeDB{
		now: t1,
		builds: map[string]sqlc.CustomImageBuild{
			buildID: {
				ID:            buildID,
				TenantID:      tenantID,
				BuilderNodeID: text(nodeID),
				LogBytes:      50,
				LogTruncated:  false,
				LastReportAt:  ts(t0),
				UpdatedAt:     ts(t0),
			},
		},
		platformSettings: sqlc.PlatformSetting{
			ID:         "default",
			ImageBuild: []byte(`{"log_mib":1}`),
		},
	}
	st := &imageBuildBatchStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}

	if err := appendImageBuildLog(t.Context(), st, nodeID, &tunnelv1.ImageBuildLog{
		TenantId:  tenantID,
		BuildId:   buildID,
		Seq:       7,
		Data:      origChunk,
		Truncated: false,
	}); err != nil {
		t.Fatalf("first appendImageBuildLog: %v", err)
	}

	db.now = t2
	if err := appendImageBuildLog(t.Context(), st, nodeID, &tunnelv1.ImageBuildLog{
		TenantId:  tenantID,
		BuildId:   buildID,
		Seq:       7,
		Data:      []byte("duplicate delivery"),
		Truncated: true,
	}); err != nil {
		t.Fatalf("duplicate appendImageBuildLog: %v", err)
	}

	b := db.builds[buildID]
	wantBytes := int64(50 + len(origChunk))
	if b.LogBytes != wantBytes {
		t.Fatalf("log_bytes = %d, want %d (duplicate seq must not increment)", b.LogBytes, wantBytes)
	}
	if b.LogTruncated {
		t.Fatalf("log_truncated = true, want false (duplicate seq must not flip log_truncated)")
	}
	if !b.UpdatedAt.Time.Equal(t1) || !b.LastReportAt.Time.Equal(t1) {
		t.Fatalf("duplicate seq mutated timestamps: updated=%v last_report=%v, want %v", b.UpdatedAt.Time, b.LastReportAt.Time, t1)
	}
	if got := db.logs[imageBuildLogKey{buildID: buildID, seq: 7}]; !slices.Equal(got, origChunk) {
		t.Fatalf("stored chunk = %q, want original %q", got, origChunk)
	}
	if db.appendCalls.Load() != 2 || db.recordCalls.Load() != 0 {
		t.Fatalf("calls (append=%d, record=%d), want (2, 0)", db.appendCalls.Load(), db.recordCalls.Load())
	}
}

func TestAppendImageBuildLogOverLimitBeforeDedup(t *testing.T) {
	t.Parallel()

	tenantID := ids.New(ids.Tenant)
	buildID := ids.New(ids.CustomImageBuild)
	nodeID := "nod_builder_1"
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Second)
	limitBytes := int64(1) << 20

	db := &imageBuildFakeDB{
		now: t1,
		builds: map[string]sqlc.CustomImageBuild{
			buildID: {
				ID:            buildID,
				TenantID:      tenantID,
				BuilderNodeID: text(nodeID),
				LogBytes:      limitBytes - 4,
				LogTruncated:  false,
				LastReportAt:  ts(t0),
				UpdatedAt:     ts(t0),
			},
		},
		logs: map[imageBuildLogKey][]byte{
			{buildID: buildID, seq: 3}: []byte("existing"),
		},
		platformSettings: sqlc.PlatformSetting{
			ID:         "default",
			ImageBuild: []byte(`{"log_mib":1}`),
		},
	}
	st := &imageBuildBatchStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}

	err := appendImageBuildLog(t.Context(), st, nodeID, &tunnelv1.ImageBuildLog{
		TenantId:  tenantID,
		BuildId:   buildID,
		Seq:       3,
		Data:      []byte("12345"),
		Truncated: false,
	})
	if err != nil {
		t.Fatalf("appendImageBuildLog over-limit: %v", err)
	}

	if db.appendCalls.Load() != 0 || db.insertLogCalls.Load() != 0 || db.recordCalls.Load() != 1 {
		t.Fatalf("calls (append=%d, insert=%d, record=%d), want (0, 0, 1)",
			db.appendCalls.Load(), db.insertLogCalls.Load(), db.recordCalls.Load())
	}
	if len(db.recordBytesCalls) != 1 || db.recordBytesCalls[0] != (recordedLogBytesCall{
		bytes:     0,
		truncated: true,
		tenantID:  tenantID,
		buildID:   buildID,
	}) {
		t.Fatalf("recordBytesCalls = %+v, want single (bytes=0, truncated=true)", db.recordBytesCalls)
	}
	b := db.builds[buildID]
	if b.LogBytes != limitBytes-4 || !b.LogTruncated {
		t.Fatalf("build = (log_bytes=%d, truncated=%v), want (%d, true)", b.LogBytes, b.LogTruncated, limitBytes-4)
	}
}

func TestAppendImageBuildLogEmptyChunkPaths(t *testing.T) {
	t.Parallel()

	tenantID := ids.New(ids.Tenant)
	buildID := ids.New(ids.CustomImageBuild)
	nodeID := "nod_builder_1"
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Second)

	t.Run("EmptyNotTruncatedNoWrite", func(t *testing.T) {
		t.Parallel()
		db := &imageBuildFakeDB{
			now: t1,
			builds: map[string]sqlc.CustomImageBuild{
				buildID: {
					ID:            buildID,
					TenantID:      tenantID,
					BuilderNodeID: text(nodeID),
					LogBytes:      42,
					LogTruncated:  false,
					LastReportAt:  ts(t0),
					UpdatedAt:     ts(t0),
				},
			},
			platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{"log_mib":1}`)},
		}
		st := &imageBuildBatchStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}

		if err := appendImageBuildLog(t.Context(), st, nodeID, &tunnelv1.ImageBuildLog{
			TenantId:  tenantID,
			BuildId:   buildID,
			Seq:       0,
			Data:      nil,
			Truncated: false,
		}); err != nil {
			t.Fatalf("appendImageBuildLog empty: %v", err)
		}
		if db.appendCalls.Load() != 0 || db.recordCalls.Load() != 0 || db.insertLogCalls.Load() != 0 {
			t.Fatalf("expected 0 writes on empty non-truncated chunk")
		}
		if db.builds[buildID].LogTruncated || db.builds[buildID].LogBytes != 42 {
			t.Fatalf("build unexpectedly modified: %+v", db.builds[buildID])
		}
	})

	t.Run("EmptyTruncatedMarksTruncated", func(t *testing.T) {
		t.Parallel()
		db := &imageBuildFakeDB{
			now: t1,
			builds: map[string]sqlc.CustomImageBuild{
				buildID: {
					ID:            buildID,
					TenantID:      tenantID,
					BuilderNodeID: text(nodeID),
					LogBytes:      42,
					LogTruncated:  false,
					LastReportAt:  ts(t0),
					UpdatedAt:     ts(t0),
				},
			},
			platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{"log_mib":1}`)},
		}
		st := &imageBuildBatchStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}

		if err := appendImageBuildLog(t.Context(), st, nodeID, &tunnelv1.ImageBuildLog{
			TenantId:  tenantID,
			BuildId:   buildID,
			Seq:       0,
			Data:      nil,
			Truncated: true,
		}); err != nil {
			t.Fatalf("appendImageBuildLog empty truncated: %v", err)
		}
		if db.appendCalls.Load() != 0 || db.recordCalls.Load() != 1 {
			t.Fatalf("calls (append=%d, record=%d), want (0, 1)", db.appendCalls.Load(), db.recordCalls.Load())
		}
		if !db.builds[buildID].LogTruncated || db.builds[buildID].LogBytes != 42 {
			t.Fatalf("build = (log_bytes=%d, truncated=%v), want (42, true)", db.builds[buildID].LogBytes, db.builds[buildID].LogTruncated)
		}
	})
}

func TestAppendImageBuildLogErrorsAndGuards(t *testing.T) {
	t.Parallel()

	tenantID := ids.New(ids.Tenant)
	buildID := ids.New(ids.CustomImageBuild)
	nodeID := "nod_builder_1"

	t.Run("MissingBuildSilentNil", func(t *testing.T) {
		t.Parallel()
		db := &imageBuildFakeDB{
			builds:           map[string]sqlc.CustomImageBuild{},
			platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{"log_mib":1}`)},
		}
		st := &imageBuildBatchStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}

		if err := appendImageBuildLog(t.Context(), st, nodeID, &tunnelv1.ImageBuildLog{
			TenantId: tenantID,
			BuildId:  buildID,
			Seq:      1,
			Data:     []byte("hello"),
		}); err != nil {
			t.Fatalf("missing build err = %v, want nil", err)
		}
		if db.getBuildCalls.Load() != 1 || db.settingsCalls.Load() != 0 || db.appendCalls.Load() != 0 {
			t.Fatalf("calls = (build=%d, settings=%d, append=%d), want (1, 0, 0)",
				db.getBuildCalls.Load(), db.settingsCalls.Load(), db.appendCalls.Load())
		}
	})

	t.Run("MissingSettingsWrapsErrNoRows", func(t *testing.T) {
		t.Parallel()
		db := &imageBuildFakeDB{
			builds: map[string]sqlc.CustomImageBuild{
				buildID: {ID: buildID, TenantID: tenantID, BuilderNodeID: text(nodeID)},
			},
			platformSettingErr: pgx.ErrNoRows,
		}
		st := &imageBuildBatchStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}

		err := appendImageBuildLog(t.Context(), st, nodeID, &tunnelv1.ImageBuildLog{
			TenantId: tenantID,
			BuildId:  buildID,
			Seq:      1,
			Data:     []byte("hello"),
		})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("missing settings err = %v, want errors.Is(pgx.ErrNoRows)", err)
		}
		if !strings.Contains(err.Error(), "get platform image build settings:") {
			t.Fatalf("missing settings err = %q, want wrapped prefix", err.Error())
		}
		if db.appendCalls.Load() != 0 || db.recordCalls.Load() != 0 {
			t.Fatalf("expected 0 write calls when settings lookup fails")
		}
	})

	t.Run("AppendCTEErrorPropagates", func(t *testing.T) {
		t.Parallel()
		cteErr := errors.New("cte write failed")
		db := &imageBuildFakeDB{
			builds: map[string]sqlc.CustomImageBuild{
				buildID: {ID: buildID, TenantID: tenantID, BuilderNodeID: text(nodeID)},
			},
			platformSettings: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{"log_mib":1}`)},
			appendChunkErr:   cteErr,
		}
		st := &imageBuildBatchStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}

		err := appendImageBuildLog(t.Context(), st, nodeID, &tunnelv1.ImageBuildLog{
			TenantId: tenantID,
			BuildId:  buildID,
			Seq:      1,
			Data:     []byte("hello"),
		})
		if !errors.Is(err, cteErr) {
			t.Fatalf("err = %v, want errors.Is(%v)", err, cteErr)
		}
	})

	t.Run("InvalidInputsSkipDB", func(t *testing.T) {
		t.Parallel()
		db := &imageBuildFakeDB{}
		st := &imageBuildBatchStore{imageBuildBaseStore: imageBuildBaseStore{db: db}}
		invalidMsgs := []*tunnelv1.ImageBuildLog{
			{TenantId: "bad", BuildId: buildID, Seq: 0, Data: []byte("a")},
			{TenantId: tenantID, BuildId: "bad", Seq: 0, Data: []byte("a")},
			{TenantId: tenantID, BuildId: buildID, Seq: -1, Data: []byte("a")},
			{TenantId: tenantID, BuildId: buildID, Seq: 0, Data: make([]byte, domain.MaxBuildLogChunk+1)},
		}
		for i, msg := range invalidMsgs {
			if err := appendImageBuildLog(t.Context(), st, nodeID, msg); err != nil {
				t.Fatalf("case %d err = %v, want nil", i, err)
			}
		}
		if st.withScopeCalls.Load() != 0 || st.rtts.Load() != 0 {
			t.Fatalf("invalid inputs touched DB: withScope=%d rtts=%d", st.withScopeCalls.Load(), st.rtts.Load())
		}
	})
}

func dispatchLegacyBefore(ctx context.Context, s *ImageBuildService, settings domain.ImageBuildSettings, now time.Time) error {
	var (
		active []sqlc.CountActiveImageBuildsByTenantRow
		rows   []sqlc.ListImageBuilderNodesRow
	)
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		if rows, err = q.ListImageBuilderNodes(ctx, ts(now.Add(-nodeHeartbeatGrace))); err != nil || len(rows) == 0 {
			return err
		}
		active, err = q.CountActiveImageBuildsByTenant(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("load image builders: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	perTenant := map[string]int{}
	for _, a := range active {
		perTenant[a.TenantID] = int(a.Active)
	}
	nodes := make([]domain.BuilderNode, 0, len(rows))
	for _, r := range rows {
		var capacity resourceJSON
		_ = json.Unmarshal(r.Capacity, &capacity)
		nodes = append(nodes, domain.BuilderNode{
			ID: r.ID, TenantID: r.TenantID, TargetID: r.TargetID, TargetType: r.TargetType,
			Arch: strings.Join(lifecycle.CandidateArches(r.Arch, r.Cluster), ","), SandboxRuntimes: r.SandboxRuntimes,
			CPUMillis: capacity.CPUMillis, MemoryBytes: capacity.MemoryBytes,
			Members: lifecycle.ClusterBuilderMembers(r.Cluster),
			Role:    r.Role, BuildEnabled: r.BuildEnabled, ActiveBuilds: int(r.ActiveBuilds),
			ActiveByPlatform: map[string]int{
				domain.PlatformAMD64: int(r.ActiveAmd64Builds),
				domain.PlatformARM64: int(r.ActiveArm64Builds),
			},
		})
	}
	cpuMillis := int64(settings.CPUCores) * 1000
	memoryBytes := int64(settings.MemoryGiB) << 30
	availablePlatforms := func() []string {
		var out []string
		for _, p := range []string{domain.PlatformAMD64, domain.PlatformARM64} {
			if domain.BuilderPlatformHasSlot(nodes, p, ids.PoolTenant, cpuMillis, memoryBytes, s.cfg.RequireSandbox, s.cfg.AllowTenantBuilders) {
				out = append(out, p)
			}
		}
		return out
	}
	saturatedTenants := func() []string {
		out := []string{}
		for tenantID, n := range perTenant {
			if n >= settings.MaxConcurrentPerTenant {
				out = append(out, tenantID)
			}
		}
		slices.Sort(out)
		return out
	}

	var (
		afterCreatedAt pgtype.Timestamptz
		afterID        pgtype.Text
	)
	for {
		platforms := availablePlatforms()
		if len(platforms) == 0 {
			return nil
		}
		excluded := saturatedTenants()
		var queued []sqlc.CustomImageBuild
		if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			queued, err = q.ListQueuedImageBuilds(ctx, sqlc.ListQueuedImageBuildsParams{
				Platforms:       platforms,
				ExcludedTenants: excluded,
				AfterCreatedAt:  afterCreatedAt,
				AfterID:         afterID,
				MaxRows:         imageBuildDispatchBatch,
			})
			return err
		}); err != nil {
			return fmt.Errorf("load image build queue: %w", err)
		}
		if len(queued) == 0 {
			return nil
		}
		for _, b := range queued {
			afterCreatedAt = b.CreatedAt
			afterID = text(b.ID)
			if perTenant[b.TenantID] >= settings.MaxConcurrentPerTenant {
				continue
			}
		}
		if len(queued) < imageBuildDispatchBatch {
			return nil
		}
	}
}

func appendImageBuildLogLegacyBefore(ctx context.Context, st Store, nodeID string, m *tunnelv1.ImageBuildLog) error {
	if !ids.Valid(ids.Tenant, m.GetTenantId()) || !ids.Valid(ids.CustomImageBuild, m.GetBuildId()) || m.GetSeq() < 0 ||
		len(m.GetData()) > domain.MaxBuildLogChunk {
		return nil
	}
	return st.WithScope(ctx, store.Scope{TenantID: m.GetTenantId()}, func(q *sqlc.Queries) error {
		b, err := q.GetImageBuildOfNode(ctx, sqlc.GetImageBuildOfNodeParams{TenantID: m.GetTenantId(), ID: m.GetBuildId(), BuilderNodeID: text(nodeID)})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		settings, err := imageBuildSettings(ctx, q)
		if err != nil {
			return err
		}
		size := int64(len(m.GetData()))
		if size == 0 || b.LogBytes+size > settings.LogLimitBytes() {
			if m.GetTruncated() || size > 0 {
				return q.RecordImageBuildLogBytes(ctx, sqlc.RecordImageBuildLogBytesParams{Bytes: 0, Truncated: true, TenantID: b.TenantID, ID: b.ID})
			}
			return nil
		}
		n, err := q.InsertImageBuildLog(ctx, sqlc.InsertImageBuildLogParams{TenantID: b.TenantID, BuildID: b.ID, Seq: m.GetSeq(), Chunk: m.GetData()})
		if err != nil || n == 0 {
			return err
		}
		return q.RecordImageBuildLogBytes(ctx, sqlc.RecordImageBuildLogBytesParams{Bytes: size, Truncated: m.GetTruncated(), TenantID: b.TenantID, ID: b.ID})
	})
}

func BenchmarkImageBuildDispatch(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	settings := domain.DefaultImageBuildSettings()
	settings.MaxConcurrentPerTenant = 2
	cpuMillis := int64(settings.CPUCores) * 1000
	memBytes := int64(settings.MemoryGiB) << 30
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	builders := []sqlc.ListImageBuilderNodesRow{
		makeTestBuilderRow("nod_amd64", "tgt_1", "amd64", cpuMillis*2, memBytes*2, 0, 0, 0),
		makeTestBuilderRow("nod_arm64", "tgt_2", "arm64", cpuMillis*2, memBytes*2, 0, 0, 0),
	}
	active := []sqlc.CountActiveImageBuildsByTenantRow{
		{TenantID: "tnt_sat", Active: 2},
		{TenantID: "tnt_busy", Active: 1},
	}

	type benchCase struct {
		name           string
		beforeLabel    string
		afterLabel     string
		builders       []sqlc.ListImageBuilderNodesRow
		activeByTenant []sqlc.CountActiveImageBuildsByTenantRow
	}

	cases := []benchCase{
		{
			name:        "ZeroBuilders_5msRTT",
			beforeLabel: "Before_LegacyWithScope_3RTTs",
			afterLabel:  "After_WithScopeReadBatch_1RTT",
		},
		{
			name:           "WithBuilders_5msRTT",
			beforeLabel:    "Before_LegacyWithScope_7RTTs",
			afterLabel:     "After_WithScopeReadBatch_3RTTs",
			builders:       builders,
			activeByTenant: active,
		},
	}

	for _, sc := range cases {
		b.Run(sc.name, func(b *testing.B) {
			b.Run(sc.beforeLabel, func(b *testing.B) {
				db := &imageBuildFakeDB{
					skipHistory:    true,
					builders:       sc.builders,
					activeByTenant: sc.activeByTenant,
				}
				st := &imageBuildFallbackStore{
					imageBuildBaseStore: imageBuildBaseStore{
						db:          db,
						rttDelay:    rttDelay,
						skipHistory: true,
					},
				}
				svc := NewImageBuildService(st, nil, imageBuildFakeClock{t: now}, ImageBuildConfig{}, nil, nil, nil, logger)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					if err := dispatchLegacyBefore(ctx, svc, settings, now); err != nil {
						b.Fatalf("dispatchLegacyBefore: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})

			b.Run(sc.afterLabel, func(b *testing.B) {
				db := &imageBuildFakeDB{
					skipHistory:    true,
					builders:       sc.builders,
					activeByTenant: sc.activeByTenant,
				}
				st := &imageBuildBatchStore{
					imageBuildBaseStore: imageBuildBaseStore{
						db:          db,
						rttDelay:    rttDelay,
						skipHistory: true,
					},
				}
				svc := NewImageBuildService(st, nil, imageBuildFakeClock{t: now}, ImageBuildConfig{}, nil, nil, nil, logger)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					if err := svc.dispatch(ctx, settings, now); err != nil {
						b.Fatalf("dispatch: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})
		})
	}
}

func BenchmarkAppendImageBuildLog(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	tenantID := ids.New(ids.Tenant)
	buildID := ids.New(ids.CustomImageBuild)
	nodeID := "nod_builder_bench"
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	chunk := []byte("step 2/4: building container image layer...\n")

	newBenchDB := func() *imageBuildFakeDB {
		return &imageBuildFakeDB{
			skipHistory: true,
			now:         now,
			builds: map[string]sqlc.CustomImageBuild{
				buildID: {
					ID:            buildID,
					TenantID:      tenantID,
					BuilderNodeID: text(nodeID),
					LogBytes:      0,
					LogTruncated:  false,
					LastReportAt:  ts(now),
					UpdatedAt:     ts(now),
				},
			},
			platformSettings: sqlc.PlatformSetting{
				ID:         "default",
				ImageBuild: []byte(`{"log_mib":1024}`),
			},
		}
	}

	b.Run("5msRTT/Before_LegacyTwoWrites_6RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &imageBuildFallbackStore{
			imageBuildBaseStore: imageBuildBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		ctx := context.Background()

		b.ResetTimer()
		for i := range b.N {
			msg := &tunnelv1.ImageBuildLog{
				TenantId:  tenantID,
				BuildId:   buildID,
				Seq:       int32(i),
				Data:      chunk,
				Truncated: false,
			}
			if err := appendImageBuildLogLegacyBefore(ctx, st, nodeID, msg); err != nil {
				b.Fatalf("appendImageBuildLogLegacyBefore: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
		b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})

	b.Run("5msRTT/After_AtomicCTE_5RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &imageBuildBatchStore{
			imageBuildBaseStore: imageBuildBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		ctx := context.Background()

		b.ResetTimer()
		for i := range b.N {
			msg := &tunnelv1.ImageBuildLog{
				TenantId:  tenantID,
				BuildId:   buildID,
				Seq:       int32(i),
				Data:      chunk,
				Truncated: false,
			}
			if err := appendImageBuildLog(ctx, st, nodeID, msg); err != nil {
				b.Fatalf("appendImageBuildLog: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
		b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})
}
