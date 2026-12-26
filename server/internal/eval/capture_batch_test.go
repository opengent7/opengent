package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/telemetry"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errCaptureReadBatchQueued = errors.New("test: sqlc query queued into eval capture read batch")

func captureSQLName(query string) string {
	const prefix = "-- name: "
	idx := strings.Index(query, prefix)
	if idx < 0 {
		return strings.TrimSpace(query)
	}
	rest := query[idx+len(prefix):]
	if sp := strings.IndexAny(rest, " \t\r\n"); sp >= 0 {
		return rest[:sp]
	}
	return strings.TrimSpace(rest)
}

func scanEvalSuiteDest(s sqlc.EvalSuite, dest []any) error {
	*dest[0].(*string) = s.ID
	*dest[1].(*string) = s.TenantID
	*dest[2].(*string) = s.ProjectID
	*dest[3].(*string) = s.Name
	*dest[4].(*string) = s.Description
	*dest[5].(*string) = s.SeedKind
	*dest[6].(*string) = s.SeedRef
	*dest[7].(*string) = s.SeedDigest
	*dest[8].(*[]byte) = s.VerifyRecipe
	*dest[9].(*bool) = s.CaptureEnabled
	*dest[10].(*int64) = s.CaptureEpoch
	*dest[11].(*string) = s.CreatedBy
	*dest[12].(*pgtype.Timestamptz) = s.CreatedAt
	*dest[13].(*pgtype.Timestamptz) = s.UpdatedAt
	return nil
}

func scanEvalTrialPayloadDest(p sqlc.EvalTrialPayload, dest []any) error {
	*dest[0].(*string) = p.ID
	*dest[1].(*string) = p.TenantID
	*dest[2].(*string) = p.SuiteID
	*dest[3].(*string) = p.RunID
	*dest[4].(*string) = p.TrialID
	*dest[5].(*string) = p.RequestID
	*dest[6].(*[]byte) = p.EncryptedRequestBody
	*dest[7].(*[]byte) = p.EncryptedResponseBody
	*dest[8].(*[]byte) = p.EncryptedJudgeRationale
	*dest[9].(*pgtype.Float8) = p.JudgeScore
	*dest[10].(*bool) = p.Truncated
	*dest[11].(*pgtype.Timestamptz) = p.OccurredAt
	*dest[12].(*pgtype.Timestamptz) = p.ExpiresAt
	*dest[13].(*pgtype.Timestamptz) = p.CreatedAt
	return nil
}

type captureFakeRow struct {
	scan func(dest ...any) error
}

func (r captureFakeRow) Scan(dest ...any) error { return r.scan(dest...) }

type capturePayloadRows struct {
	pgx.Rows
	rows []sqlc.EvalTrialPayload
	idx  int
}

func (r *capturePayloadRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *capturePayloadRows) Scan(dest ...any) error {
	return scanEvalTrialPayloadDest(r.rows[r.idx-1], dest)
}

func (*capturePayloadRows) Close()                                       {}
func (*capturePayloadRows) Err() error                                   { return nil }
func (*capturePayloadRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*capturePayloadRows) FieldDescriptions() []pgconn.FieldDescription { return nil }

type captureAuditRecord struct {
	Action       string
	ResourceType string
	ResourceID   string
	ParamsDigest []byte
}

type captureFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	lockPlatformErr error
	lockTenantErr   error
	lockSuiteErr    error

	platformSettingsRaw []byte
	platformSettingsErr error

	tenantPolicyRaw []byte
	tenantPolicyErr error

	suiteRow *sqlc.EvalSuite
	suiteErr error

	setCaptureErr error
	purgeCount    int64
	purgeErr      error

	trialRow *sqlc.EvalTrial
	trialErr error

	insertPayloadErr error
	payloadRows      []sqlc.EvalTrialPayload
	listPayloadsErr  error
	auditErr         error

	executedNames   []string
	gotSuiteIDs     []string
	insertedRows    []sqlc.InsertEvalTrialPayloadParams
	auditRecords    []captureAuditRecord
	queries         atomic.Int64
	lockPlatformQ   atomic.Int64
	lockTenantQ     atomic.Int64
	lockSuiteQ      atomic.Int64
	platformQ       atomic.Int64
	tenantQ         atomic.Int64
	getSuiteQ       atomic.Int64
	setCaptureQ     atomic.Int64
	purgeQ          atomic.Int64
	getTrialQ       atomic.Int64
	insertPayloadQ  atomic.Int64
	listPayloadsQ   atomic.Int64
	insertAuditLogQ atomic.Int64
}

func (db *captureFakeDB) recordExec(name string) {
	db.queries.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.executedNames = append(db.executedNames, name)
		db.mu.Unlock()
	}
}

func (db *captureFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	name := captureSQLName(query)
	db.recordExec(name)
	switch name {
	case "LockPlatformD129RetentionShared":
		db.lockPlatformQ.Add(1)
		if db.lockPlatformErr != nil {
			return pgconn.CommandTag{}, db.lockPlatformErr
		}
		return pgconn.NewCommandTag("SELECT 1"), nil
	case "LockTenantD129RetentionShared":
		db.lockTenantQ.Add(1)
		if db.lockTenantErr != nil {
			return pgconn.CommandTag{}, db.lockTenantErr
		}
		return pgconn.NewCommandTag("SELECT 1"), nil
	case "DeleteEvalTrialPayloadsBySuite":
		db.purgeQ.Add(1)
		if db.purgeErr != nil {
			return pgconn.CommandTag{}, db.purgeErr
		}
		return pgconn.NewCommandTag(fmt.Sprintf("DELETE %d", db.purgeCount)), nil
	case "InsertAuditLog":
		db.insertAuditLogQ.Add(1)
		if db.auditErr != nil {
			return pgconn.CommandTag{}, db.auditErr
		}
		if !db.skipHistory {
			rec := captureAuditRecord{
				Action:       args[7].(string),
				ResourceType: args[8].(string),
				ResourceID:   args[9].(string),
				ParamsDigest: append([]byte(nil), args[10].([]byte)...),
			}
			db.mu.Lock()
			db.auditRecords = append(db.auditRecords, rec)
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec query: %s", name)
	}
}

func (db *captureFakeDB) Query(ctx context.Context, query string, _ ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := captureSQLName(query)
	db.recordExec(name)
	switch name {
	case "ListEvalTrialPayloadsByTrial":
		db.listPayloadsQ.Add(1)
		if db.listPayloadsErr != nil {
			return nil, db.listPayloadsErr
		}
		rows := append([]sqlc.EvalTrialPayload(nil), db.payloadRows...)
		return &capturePayloadRows{rows: rows}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", name)
	}
}

func (db *captureFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return captureFakeRow{scan: func(...any) error { return err }}
	}
	name := captureSQLName(query)
	db.recordExec(name)
	switch name {
	case "LockEvalSuiteForCapture":
		db.lockSuiteQ.Add(1)
		if db.lockSuiteErr != nil {
			err := db.lockSuiteErr
			return captureFakeRow{scan: func(...any) error { return err }}
		}
		if db.suiteRow == nil {
			return captureFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		row := *db.suiteRow
		return captureFakeRow{scan: func(dest ...any) error { return scanEvalSuiteDest(row, dest) }}
	case "GetModelGatewaySettings":
		db.platformQ.Add(1)
		if db.platformSettingsErr != nil {
			err := db.platformSettingsErr
			return captureFakeRow{scan: func(...any) error { return err }}
		}
		raw := append([]byte(nil), db.platformSettingsRaw...)
		return captureFakeRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}
	case "GetTenantSecurityPolicy":
		db.tenantQ.Add(1)
		if db.tenantPolicyErr != nil {
			err := db.tenantPolicyErr
			return captureFakeRow{scan: func(...any) error { return err }}
		}
		raw := append([]byte(nil), db.tenantPolicyRaw...)
		return captureFakeRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}
	case "GetEvalSuite":
		db.getSuiteQ.Add(1)
		if !db.skipHistory && len(args) > 1 {
			if sid, ok := args[1].(string); ok {
				db.mu.Lock()
				db.gotSuiteIDs = append(db.gotSuiteIDs, sid)
				db.mu.Unlock()
			}
		}
		if db.suiteErr != nil {
			err := db.suiteErr
			return captureFakeRow{scan: func(...any) error { return err }}
		}
		if db.suiteRow == nil {
			return captureFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		row := *db.suiteRow
		return captureFakeRow{scan: func(dest ...any) error { return scanEvalSuiteDest(row, dest) }}
	case "SetEvalSuiteCaptureEnabled":
		db.setCaptureQ.Add(1)
		if db.setCaptureErr != nil {
			err := db.setCaptureErr
			return captureFakeRow{scan: func(...any) error { return err }}
		}
		if db.suiteRow == nil {
			return captureFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		enabled := args[0].(bool)
		updated := *db.suiteRow
		if updated.CaptureEnabled && !enabled {
			updated.CaptureEpoch++
		}
		updated.CaptureEnabled = enabled
		return captureFakeRow{scan: func(dest ...any) error { return scanEvalSuiteDest(updated, dest) }}
	case "GetEvalTrial":
		db.getTrialQ.Add(1)
		if db.trialErr != nil {
			err := db.trialErr
			return captureFakeRow{scan: func(...any) error { return err }}
		}
		if db.trialRow == nil {
			return captureFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		row := *db.trialRow
		return captureFakeRow{scan: func(dest ...any) error { return scanEvalTrialDest(row, dest) }}
	case "InsertEvalTrialPayload":
		db.insertPayloadQ.Add(1)
		if db.insertPayloadErr != nil {
			err := db.insertPayloadErr
			return captureFakeRow{scan: func(...any) error { return err }}
		}
		p := sqlc.InsertEvalTrialPayloadParams{
			ID:                      args[0].(string),
			TenantID:                args[1].(string),
			SuiteID:                 args[2].(string),
			RunID:                   args[3].(string),
			TrialID:                 args[4].(string),
			RequestID:               args[5].(string),
			EncryptedRequestBody:    append([]byte(nil), args[6].([]byte)...),
			EncryptedResponseBody:   append([]byte(nil), args[7].([]byte)...),
			EncryptedJudgeRationale: append([]byte(nil), args[8].([]byte)...),
			JudgeScore:              args[9].(pgtype.Float8),
			Truncated:               args[10].(bool),
			OccurredAt:              args[11].(pgtype.Timestamptz),
			ExpiresAt:               args[12].(pgtype.Timestamptz),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.insertedRows = append(db.insertedRows, p)
			db.mu.Unlock()
		}
		ret := sqlc.EvalTrialPayload{
			ID:                      p.ID,
			TenantID:                p.TenantID,
			SuiteID:                 p.SuiteID,
			RunID:                   p.RunID,
			TrialID:                 p.TrialID,
			RequestID:               p.RequestID,
			EncryptedRequestBody:    p.EncryptedRequestBody,
			EncryptedResponseBody:   p.EncryptedResponseBody,
			EncryptedJudgeRationale: p.EncryptedJudgeRationale,
			JudgeScore:              p.JudgeScore,
			Truncated:               p.Truncated,
			OccurredAt:              p.OccurredAt,
			ExpiresAt:               p.ExpiresAt,
			CreatedAt:               p.OccurredAt,
		}
		return captureFakeRow{scan: func(dest ...any) error { return scanEvalTrialPayloadDest(ret, dest) }}
	default:
		return captureFakeRow{scan: func(...any) error { return fmt.Errorf("unexpected QueryRow: %s", name) }}
	}
}

type captureDirectDBTX struct {
	store *captureTestBaseStore
}

func (d *captureDirectDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.store.addRTT(1)
	return d.store.db.Exec(ctx, query, args...)
}

func (d *captureDirectDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	d.store.addRTT(1)
	return d.store.db.Query(ctx, query, args...)
}

func (d *captureDirectDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	d.store.addRTT(1)
	return d.store.db.QueryRow(ctx, query, args...)
}

type captureBatchTx struct {
	pgx.Tx
	store *captureTestBaseStore
}

func (t *captureBatchTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return (&captureDirectDBTX{store: t.store}).Exec(ctx, query, args...)
}

func (t *captureBatchTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return (&captureDirectDBTX{store: t.store}).Query(ctx, query, args...)
}

func (t *captureBatchTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return (&captureDirectDBTX{store: t.store}).QueryRow(ctx, query, args...)
}

func (t *captureBatchTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.store.sentBatches.Add(1)
	t.store.openBatches.Add(1)
	t.store.addRTT(1)
	if !t.store.skipHistory {
		names := make([]string, 0, len(b.QueuedQueries))
		for _, qq := range b.QueuedQueries {
			names = append(names, captureSQLName(qq.SQL))
		}
		t.store.mu.Lock()
		t.store.batchQueryNames = append(t.store.batchQueryNames, names)
		t.store.mu.Unlock()
	}
	return &captureBatchResults{
		ctx:     ctx,
		store:   t.store,
		queries: b.QueuedQueries,
	}
}

type captureBatchResults struct {
	pgx.BatchResults
	ctx     context.Context
	store   *captureTestBaseStore
	queries []*pgx.QueuedQuery
	idx     int
	closed  bool
}

func (r *captureBatchResults) nextQuery() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch replay consumed more queries than queued (%d)", len(r.queries))
	}
	qq := r.queries[r.idx]
	r.idx++
	return qq, nil
}

func (r *captureBatchResults) Exec() (pgconn.CommandTag, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.store.db.Exec(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *captureBatchResults) Query() (pgx.Rows, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return nil, err
	}
	return r.store.db.Query(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *captureBatchResults) QueryRow() pgx.Row {
	qq, err := r.nextQuery()
	if err != nil {
		return captureFakeRow{scan: func(...any) error { return err }}
	}
	return r.store.db.QueryRow(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *captureBatchResults) Close() error {
	if !r.closed {
		r.closed = true
		r.store.closedBatches.Add(1)
	}
	return nil
}

type captureCapturedQuery struct {
	sql  string
	args []any
}

type captureReadCaptureDBTX struct {
	queries []captureCapturedQuery
}

func (c *captureReadCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, captureCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errCaptureReadBatchQueued
}

func (c *captureReadCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, captureCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errCaptureReadBatchQueued
}

func (c *captureReadCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, captureCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return captureReadCaptureRow{}
}

type captureReadCaptureRow struct{}

func (captureReadCaptureRow) Scan(_ ...any) error { return errCaptureReadBatchQueued }

type captureReadReplayDBTX struct {
	db       *captureFakeDB
	captured []captureCapturedQuery
	used     int
}

func (r *captureReadReplayDBTX) nextCaptured() (captureCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return captureCapturedQuery{}, fmt.Errorf("read batch replay consumed more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *captureReadReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *captureReadReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *captureReadReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return captureFakeRow{scan: func(...any) error { return err }}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type captureTestBaseStore struct {
	db          *captureFakeDB
	pipelineTx  bool
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	withScopeScopes  []store.Scope
	readBatchScopes  []store.Scope
	batchQueryNames  [][]string
	readBatchNames   [][]string
	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	readBatchCalls   atomic.Int64
	sentBatches      atomic.Int64
	openBatches      atomic.Int64
	closedBatches    atomic.Int64
	rtts             atomic.Int64
}

func (s *captureTestBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *captureTestBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	// Real store.WithScope pipelines BEGIN + set_scope into 1 RTT, then 1 RTT per query, then 1 RTT for COMMIT.
	s.addRTT(1)
	err := fn(sqlc.New(&captureDirectDBTX{store: s}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *captureTestBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	// Real store.WithScopeTx runs BeginTx (1 RTT) + setScope (1 RTT) + fn + Commit (1 RTT).
	s.addRTT(2)
	var tx pgx.Tx
	if s.pipelineTx {
		tx = &captureBatchTx{store: s}
	}
	err := fn(sqlc.New(&captureDirectDBTX{store: s}), tx)
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

type captureFallbackStore struct {
	captureTestBaseStore
}

type captureReadBatchStore struct {
	captureTestBaseStore
}

func (s *captureReadBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	scope.ReadOnly = true
	s.readBatchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.readBatchScopes = append(s.readBatchScopes, scope)
		s.mu.Unlock()
	}

	capDB := &captureReadCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errCaptureReadBatchQueued) {
			return err
		}
		after := len(capDB.queries)
		if after-before > 1 {
			return fmt.Errorf("WithScopeReadBatch: step %d queued %d queries (max 1)", i, after-before)
		}
		capturedCounts[i] = after - before
	}
	if len(capDB.queries) == 0 {
		return nil
	}
	if !s.skipHistory {
		names := make([]string, 0, len(capDB.queries))
		for _, q := range capDB.queries {
			names = append(names, captureSQLName(q.sql))
		}
		s.mu.Lock()
		s.readBatchNames = append(s.readBatchNames, names)
		s.mu.Unlock()
	}

	// Real store.WithScopeReadBatch pipelines BEGIN + set_scope + all read steps + COMMIT into 1 RTT.
	s.addRTT(1)

	repDB := &captureReadReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		before := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - before; consumed != capturedCounts[i] {
			return fmt.Errorf("WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	if repDB.used != len(capDB.queries) {
		return fmt.Errorf("WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, len(capDB.queries))
	}
	return nil
}

type captureTxMode struct {
	name       string
	pipelineTx bool
}

func captureTxModes() []captureTxMode {
	return []captureTxMode{
		{name: "PipelineTx", pipelineTx: true},
		{name: "Fallback", pipelineTx: false},
	}
}

type captureReadMode struct {
	name      string
	readBatch bool
	makeStore func(db *captureFakeDB) (Store, *captureTestBaseStore)
}

func captureReadModes() []captureReadMode {
	return []captureReadMode{
		{
			name:      "WithScopeReadBatch",
			readBatch: true,
			makeStore: func(db *captureFakeDB) (Store, *captureTestBaseStore) {
				st := &captureReadBatchStore{captureTestBaseStore: captureTestBaseStore{db: db}}
				return st, &st.captureTestBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			readBatch: false,
			makeStore: func(db *captureFakeDB) (Store, *captureTestBaseStore) {
				st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db}}
				return st, &st.captureTestBaseStore
			},
		},
	}
}

func newCaptureTestBox(tb testing.TB) *secret.Box {
	tb.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := secret.New(key)
	if err != nil {
		tb.Fatalf("secret.New failed: %v", err)
	}
	return box
}

func mustCaptureJSON(tb testing.TB, v any) []byte {
	tb.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		tb.Fatalf("marshal json: %v", err)
	}
	return raw
}

func newHappyCaptureFakeDB(tb testing.TB, suiteCaptureEnabled bool) *captureFakeDB {
	tb.Helper()
	plat := domain.DefaultModelGatewaySettings()
	plat.AllowBodyCapture = true
	plat.BodyCaptureEpoch = 7

	sec := domain.SecurityPolicy{
		ModelGatewayD129Switches: domain.ModelGatewayD129Switches{
			EvalBodyCapture:      true,
			EvalBodyCaptureEpoch: 11,
		},
	}

	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC), Valid: true}
	return &captureFakeDB{
		platformSettingsRaw: mustCaptureJSON(tb, plat),
		tenantPolicyRaw:     mustCaptureJSON(tb, sec),
		suiteRow: &sqlc.EvalSuite{
			ID:             "evs_1",
			TenantID:       "tnt_1",
			ProjectID:      "prj_1",
			Name:           "Suite 1",
			SeedKind:       SeedKindGitRef,
			SeedRef:        "main",
			VerifyRecipe:   []byte(`{}`),
			CaptureEnabled: suiteCaptureEnabled,
			CaptureEpoch:   13,
			CreatedBy:      "usr_1",
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		trialRow: &sqlc.EvalTrial{
			ID:        "evt_1",
			TenantID:  "tnt_1",
			RunID:     "evr_1",
			SuiteID:   "evs_1",
			RunKind:   RunKindAgentEval,
			Status:    TrialStatusRunning,
			CreatedAt: now,
			UpdatedAt: now,
		},
	}
}

func TestRecordEvalTrialPayload_BatchAndFallback(t *testing.T) {
	t.Parallel()
	fixedNow := time.Date(2026, 12, 26, 12, 30, 0, 0, time.UTC)
	score := 0.95
	validInput := RecordEvalPayloadInput{
		TenantID:   "tnt_1",
		SuiteID:    "evs_1",
		RunID:      "evr_1",
		TrialID:    "evt_1",
		RequestID:  "req_1",
		CallerKind: domain.LLMCallerInstance,
		Snapshot: CaptureEpochSnapshot{
			PlatformBodyCaptureEpoch:   7,
			TenantEvalBodyCaptureEpoch: 11,
			SuiteCaptureEpoch:          13,
		},
		RequestBody:    "prompt with OPENGENT_SYNTH_SECRET_UNIT99",
		ResponseBody:   "assistant response text",
		JudgeRationale: "clean pass",
		JudgeScore:     &score,
		OccurredAt:     fixedNow,
	}

	t.Run("success_inserts_payload_in_exact_d142_order", func(t *testing.T) {
		t.Parallel()
		type result struct {
			recorded  bool
			truncated bool
		}
		var results []result
		wantBatch := []string{
			"LockPlatformD129RetentionShared",
			"LockTenantD129RetentionShared",
			"GetModelGatewaySettings",
			"GetTenantSecurityPolicy",
			"GetEvalSuite",
		}
		wantExec := append(append([]string(nil), wantBatch...), "GetEvalTrial", "InsertEvalTrialPayload")

		for _, mode := range captureTxModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newHappyCaptureFakeDB(t, true)
				st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
				box := newCaptureTestBox(t)
				svc := NewService(Options{Store: st, Box: box, Now: func() time.Time { return fixedNow }})

				recorded, err := svc.RecordEvalTrialPayload(context.Background(), validInput)
				if err != nil {
					t.Fatalf("RecordEvalTrialPayload failed: %v", err)
				}
				if !recorded {
					t.Fatal("expected recorded=true")
				}
				if !slices.Equal(db.executedNames, wantExec) {
					t.Fatalf("executed order = %v, want %v", db.executedNames, wantExec)
				}
				if db.insertPayloadQ.Load() != 1 || len(db.insertedRows) != 1 {
					t.Fatalf("InsertEvalTrialPayload count = %d, want 1", db.insertPayloadQ.Load())
				}

				inserted := db.insertedRows[0]
				if bytes.Contains(inserted.EncryptedRequestBody, []byte("OPENGENT_SYNTH_SECRET_UNIT99")) {
					t.Fatal("encrypted request body leaked raw synthetic marker")
				}
				plainReq, err := box.Open(inserted.EncryptedRequestBody, evalPayloadPurpose("tnt_1", "evt_1", "req_1", "req"))
				if err != nil {
					t.Fatalf("decrypt request body failed: %v", err)
				}
				if string(plainReq) != "prompt with [REDACTED:synthetic_secret_marker]" {
					t.Fatalf("decrypted scrubbed request body mismatch (len=%d)", len(plainReq))
				}

				if mode.pipelineTx {
					if st.sentBatches.Load() != 1 || st.closedBatches.Load() != 1 {
						t.Fatalf("batches sent=%d closed=%d, want 1/1", st.sentBatches.Load(), st.closedBatches.Load())
					}
					if len(st.batchQueryNames) != 1 || !slices.Equal(st.batchQueryNames[0], wantBatch) {
						t.Fatalf("batch queries = %v, want %v", st.batchQueryNames, wantBatch)
					}
					if st.rtts.Load() != 6 {
						t.Fatalf("PipelineTx RTTs = %d, want 6", st.rtts.Load())
					}
				} else {
					if st.sentBatches.Load() != 0 {
						t.Fatalf("Fallback sentBatches = %d, want 0", st.sentBatches.Load())
					}
					if st.rtts.Load() != 10 {
						t.Fatalf("Fallback RTTs = %d, want 10", st.rtts.Load())
					}
				}
				results = append(results, result{recorded: recorded, truncated: inserted.Truncated})
			})
		}
		if len(results) == 2 && results[0] != results[1] {
			t.Fatalf("PipelineTx vs Fallback mismatch: %+v vs %+v", results[0], results[1])
		}
	})

	t.Run("missing_suite_short_circuits_before_trial", func(t *testing.T) {
		t.Parallel()
		trialSentinelErr := errors.New("trial query must not run when suite is missing")
		var results []bool
		for _, mode := range captureTxModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newHappyCaptureFakeDB(t, true)
				db.suiteRow = nil
				db.trialErr = trialSentinelErr
				st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
				svc := NewService(Options{Store: st, Box: newCaptureTestBox(t)})

				recorded, err := svc.RecordEvalTrialPayload(context.Background(), validInput)
				if err != nil {
					t.Fatalf("expected (false, nil) on missing suite, got err=%v", err)
				}
				if recorded {
					t.Fatal("expected recorded=false on missing suite")
				}
				if db.getTrialQ.Load() != 0 {
					t.Fatalf("GetEvalTrial count = %d, want 0", db.getTrialQ.Load())
				}
				if db.insertPayloadQ.Load() != 0 {
					t.Fatalf("InsertEvalTrialPayload count = %d, want 0", db.insertPayloadQ.Load())
				}
				if mode.pipelineTx && (st.sentBatches.Load() != 1 || st.closedBatches.Load() != 1) {
					t.Fatalf("batches sent=%d closed=%d, want 1/1", st.sentBatches.Load(), st.closedBatches.Load())
				}
				results = append(results, recorded)
			})
		}
		if len(results) == 2 && results[0] != results[1] {
			t.Fatalf("PipelineTx vs Fallback mismatch: %v vs %v", results[0], results[1])
		}
	})

	t.Run("missing_trial_and_runtime_verification_skip_insert", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name   string
			mutate func(db *captureFakeDB)
		}{
			{
				name:   "missing_trial",
				mutate: func(db *captureFakeDB) { db.trialRow = nil },
			},
			{
				name:   "runtime_verification",
				mutate: func(db *captureFakeDB) { db.trialRow.RunKind = RunKindRuntimeVerification },
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var results []bool
				for _, mode := range captureTxModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newHappyCaptureFakeDB(t, true)
						tc.mutate(db)
						st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
						svc := NewService(Options{Store: st, Box: newCaptureTestBox(t)})

						recorded, err := svc.RecordEvalTrialPayload(context.Background(), validInput)
						if err != nil {
							t.Fatalf("expected nil error, got %v", err)
						}
						if recorded {
							t.Fatal("expected recorded=false")
						}
						if db.getTrialQ.Load() != 1 {
							t.Fatalf("GetEvalTrial count = %d, want 1", db.getTrialQ.Load())
						}
						if db.insertPayloadQ.Load() != 0 {
							t.Fatalf("InsertEvalTrialPayload count = %d, want 0", db.insertPayloadQ.Load())
						}
						results = append(results, recorded)
					})
				}
				if len(results) == 2 && results[0] != results[1] {
					t.Fatalf("PipelineTx vs Fallback mismatch: %v vs %v", results[0], results[1])
				}
			})
		}
	})

	t.Run("epoch_mismatch_and_gate_closed_skip_insert_and_inc_invariant", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name   string
			mutate func(db *captureFakeDB, in *RecordEvalPayloadInput)
		}{
			{
				name: "platform_epoch_mismatch",
				mutate: func(_ *captureFakeDB, in *RecordEvalPayloadInput) {
					in.Snapshot.PlatformBodyCaptureEpoch = 999
				},
			},
			{
				name: "tenant_epoch_mismatch",
				mutate: func(_ *captureFakeDB, in *RecordEvalPayloadInput) {
					in.Snapshot.TenantEvalBodyCaptureEpoch = 999
				},
			},
			{
				name: "suite_epoch_mismatch",
				mutate: func(_ *captureFakeDB, in *RecordEvalPayloadInput) {
					in.Snapshot.SuiteCaptureEpoch = 999
				},
			},
			{
				name: "suite_capture_disabled",
				mutate: func(db *captureFakeDB, _ *RecordEvalPayloadInput) {
					db.suiteRow.CaptureEnabled = false
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var results []bool
				for _, mode := range captureTxModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newHappyCaptureFakeDB(t, true)
						in := validInput
						tc.mutate(db, &in)
						inv := telemetry.NewInvariantMetrics()
						st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
						svc := NewService(Options{Store: st, Box: newCaptureTestBox(t), Invariants: inv})

						recorded, err := svc.RecordEvalTrialPayload(context.Background(), in)
						if err != nil {
							t.Fatalf("expected nil error, got %v", err)
						}
						if recorded {
							t.Fatal("expected recorded=false")
						}
						if db.insertPayloadQ.Load() != 0 {
							t.Fatalf("InsertEvalTrialPayload count = %d, want 0", db.insertPayloadQ.Load())
						}
						if got := testutil.ToFloat64(inv.Counter(telemetry.InvariantBodyCaptureEpochFence)); got != 1 {
							t.Fatalf("InvariantBodyCaptureEpochFence = %v, want 1", got)
						}
						results = append(results, recorded)
					})
				}
				if len(results) == 2 && results[0] != results[1] {
					t.Fatalf("PipelineTx vs Fallback mismatch: %v vs %v", results[0], results[1])
				}
			})
		}
	})

	t.Run("error_precedence_matrix", func(t *testing.T) {
		t.Parallel()
		lockPlatErr := errors.New("lock platform err")
		lockTenErr := errors.New("lock tenant err")
		platDBErr := errors.New("platform db err")
		tenDBErr := errors.New("tenant db err")
		suiteDBErr := errors.New("suite db err")
		trialDBErr := errors.New("trial db err")

		cases := []struct {
			name        string
			mutate      func(db *captureFakeDB)
			wantErr     error
			wantNotErr  error
			wantMsgPart string
		}{
			{
				name: "platform_lock_over_tenant_lock",
				mutate: func(db *captureFakeDB) {
					db.lockPlatformErr = lockPlatErr
					db.lockTenantErr = lockTenErr
				},
				wantErr:    lockPlatErr,
				wantNotErr: lockTenErr,
			},
			{
				name: "tenant_lock_over_platform_settings",
				mutate: func(db *captureFakeDB) {
					db.lockTenantErr = lockTenErr
					db.platformSettingsErr = platDBErr
				},
				wantErr:    lockTenErr,
				wantNotErr: platDBErr,
			},
			{
				name: "platform_json_over_tenant_query_err",
				mutate: func(db *captureFakeDB) {
					db.platformSettingsRaw = []byte(`{invalid-json`)
					db.tenantPolicyErr = tenDBErr
					db.suiteErr = suiteDBErr
				},
				wantNotErr:  tenDBErr,
				wantMsgPart: "invalid character",
			},
			{
				name: "platform_err_no_rows_over_tenant_query_err",
				mutate: func(db *captureFakeDB) {
					db.platformSettingsErr = pgx.ErrNoRows
					db.tenantPolicyErr = tenDBErr
				},
				wantErr:    pgx.ErrNoRows,
				wantNotErr: tenDBErr,
			},
			{
				name: "tenant_json_over_suite_query_err",
				mutate: func(db *captureFakeDB) {
					db.tenantPolicyRaw = []byte(`{invalid-json`)
					db.suiteErr = suiteDBErr
				},
				wantNotErr:  suiteDBErr,
				wantMsgPart: "invalid character",
			},
			{
				name: "suite_db_err_over_trial_err",
				mutate: func(db *captureFakeDB) {
					db.suiteErr = suiteDBErr
					db.trialErr = trialDBErr
				},
				wantErr:    suiteDBErr,
				wantNotErr: trialDBErr,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range captureTxModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newHappyCaptureFakeDB(t, true)
						tc.mutate(db)
						st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
						svc := NewService(Options{Store: st, Box: newCaptureTestBox(t)})

						recorded, err := svc.RecordEvalTrialPayload(context.Background(), validInput)
						if err == nil {
							t.Fatal("expected error, got nil")
						}
						if recorded {
							t.Fatal("expected recorded=false on error")
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("got err=%v, want errors.Is(%v)", err, tc.wantErr)
						}
						if tc.wantNotErr != nil && errors.Is(err, tc.wantNotErr) {
							t.Fatalf("later step error %v masked earlier error: %v", tc.wantNotErr, err)
						}
						if tc.wantMsgPart != "" && !strings.Contains(err.Error(), tc.wantMsgPart) {
							t.Fatalf("error %q missing %q", err.Error(), tc.wantMsgPart)
						}
						if db.getTrialQ.Load() != 0 {
							t.Fatalf("GetEvalTrial count = %d, want 0", db.getTrialQ.Load())
						}
						if db.insertPayloadQ.Load() != 0 {
							t.Fatalf("InsertEvalTrialPayload count = %d, want 0", db.insertPayloadQ.Load())
						}
						if mode.pipelineTx && st.openBatches.Load() != st.closedBatches.Load() {
							t.Fatalf("unclosed batch results: open=%d closed=%d", st.openBatches.Load(), st.closedBatches.Load())
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("PipelineTx vs Fallback error parity mismatch:\npipeline: %q\nfallback: %q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})

	t.Run("pre_db_guards_bypass_store", func(t *testing.T) {
		t.Parallel()
		db := newHappyCaptureFakeDB(t, true)
		st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: true}}

		svcNoBox := NewService(Options{Store: st})
		if _, err := svcNoBox.RecordEvalTrialPayload(context.Background(), validInput); errs.From(err).Code != errs.CodeUnavailable {
			t.Fatalf("code = %s, want UNAVAILABLE", errs.From(err).Code)
		}

		svc := NewService(Options{Store: st, Box: newCaptureTestBox(t)})
		nonInst := validInput
		nonInst.CallerKind = "other"
		if recorded, err := svc.RecordEvalTrialPayload(context.Background(), nonInst); err != nil || recorded {
			t.Fatalf("non-instance caller got (%v, %v), want (false, nil)", recorded, err)
		}

		noReqID := validInput
		noReqID.RequestID = "   "
		if _, err := svc.RecordEvalTrialPayload(context.Background(), noReqID); errs.From(err).Code != errs.CodeInvalidArgument {
			t.Fatalf("code = %s, want INVALID_ARGUMENT", errs.From(err).Code)
		}
		if st.withScopeTxCalls.Load() != 0 || db.queries.Load() != 0 {
			t.Fatalf("pre-DB guards hit store: txCalls=%d queries=%d", st.withScopeTxCalls.Load(), db.queries.Load())
		}
	})
}

func TestSetSuiteCaptureEnabled_BatchAndFallback(t *testing.T) {
	t.Parallel()
	wantBatch := []string{
		"LockPlatformD129RetentionShared",
		"LockTenantD129RetentionShared",
		"LockEvalSuiteForCapture",
		"GetModelGatewaySettings",
		"GetTenantSecurityPolicy",
	}

	t.Run("enable_success_exact_5_step_order", func(t *testing.T) {
		t.Parallel()
		type result struct {
			suite  Suite
			purged int64
		}
		var results []result
		wantExec := append(append([]string(nil), wantBatch...), "SetEvalSuiteCaptureEnabled", "InsertAuditLog")

		for _, mode := range captureTxModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newHappyCaptureFakeDB(t, false)
				st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
				svc := NewService(Options{Store: st, Audit: audit.NewRecorder(clock.Real{})})

				suite, purged, err := svc.SetSuiteCaptureEnabled(context.Background(), "tnt_1", "evs_1", "usr_1", true)
				if err != nil {
					t.Fatalf("SetSuiteCaptureEnabled failed: %v", err)
				}
				if !suite.CaptureEnabled || purged != 0 {
					t.Fatalf("got enabled=%v purged=%d, want true/0", suite.CaptureEnabled, purged)
				}
				if !slices.Equal(db.executedNames, wantExec) {
					t.Fatalf("executed order = %v, want %v", db.executedNames, wantExec)
				}
				if db.purgeQ.Load() != 0 {
					t.Fatalf("DeleteEvalTrialPayloadsBySuite count = %d, want 0", db.purgeQ.Load())
				}
				if len(db.auditRecords) != 1 || db.auditRecords[0].Action != "setEvalSuiteCaptureEnabled" {
					t.Fatalf("audit records = %+v, want setEvalSuiteCaptureEnabled", db.auditRecords)
				}
				if mode.pipelineTx {
					if st.sentBatches.Load() != 1 || st.closedBatches.Load() != 1 {
						t.Fatalf("batches sent=%d closed=%d, want 1/1", st.sentBatches.Load(), st.closedBatches.Load())
					}
					if len(st.batchQueryNames) != 1 || !slices.Equal(st.batchQueryNames[0], wantBatch) {
						t.Fatalf("batch queries = %v, want %v", st.batchQueryNames, wantBatch)
					}
					if st.rtts.Load() != 6 {
						t.Fatalf("PipelineTx RTTs = %d, want 6", st.rtts.Load())
					}
				} else if st.rtts.Load() != 10 {
					t.Fatalf("Fallback RTTs = %d, want 10", st.rtts.Load())
				}
				results = append(results, result{suite: suite, purged: purged})
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("PipelineTx vs Fallback mismatch: %+v vs %+v", results[0], results[1])
		}
	})

	t.Run("disable_from_enabled_triggers_purge_and_audit", func(t *testing.T) {
		t.Parallel()
		type result struct {
			suite  Suite
			purged int64
		}
		var results []result
		wantExec := append(append([]string(nil), wantBatch...), "SetEvalSuiteCaptureEnabled", "DeleteEvalTrialPayloadsBySuite", "InsertAuditLog")

		for _, mode := range captureTxModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newHappyCaptureFakeDB(t, true)
				db.purgeCount = 3
				st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
				svc := NewService(Options{Store: st, Audit: audit.NewRecorder(clock.Real{})})

				suite, purged, err := svc.SetSuiteCaptureEnabled(context.Background(), "tnt_1", "evs_1", "usr_1", false)
				if err != nil {
					t.Fatalf("SetSuiteCaptureEnabled(false) failed: %v", err)
				}
				if suite.CaptureEnabled || suite.CaptureEpoch != 14 || purged != 3 {
					t.Fatalf("got enabled=%v epoch=%d purged=%d, want false/14/3", suite.CaptureEnabled, suite.CaptureEpoch, purged)
				}
				if !slices.Equal(db.executedNames, wantExec) {
					t.Fatalf("executed order = %v, want %v", db.executedNames, wantExec)
				}
				if len(db.auditRecords) != 1 || db.auditRecords[0].Action != "setEvalSuiteCaptureEnabled" {
					t.Fatalf("audit records = %+v, want 1 record", db.auditRecords)
				}
				var params map[string]any
				if err := json.Unmarshal(db.auditRecords[0].ParamsDigest, &params); err != nil {
					t.Fatalf("unmarshal audit params: %v", err)
				}
				if params["purged_eval_payload_rows"] != float64(3) || params["capture_epoch"] != float64(14) {
					t.Fatalf("unexpected audit params: %v", params)
				}
				if mode.pipelineTx && st.rtts.Load() != 7 {
					t.Fatalf("PipelineTx RTTs = %d, want 7", st.rtts.Load())
				}
				if !mode.pipelineTx && st.rtts.Load() != 11 {
					t.Fatalf("Fallback RTTs = %d, want 11", st.rtts.Load())
				}
				results = append(results, result{suite: suite, purged: purged})
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("PipelineTx vs Fallback mismatch: %+v vs %+v", results[0], results[1])
		}
	})

	t.Run("disable_from_disabled_skips_purge", func(t *testing.T) {
		t.Parallel()
		for _, mode := range captureTxModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newHappyCaptureFakeDB(t, false)
				db.purgeCount = 5
				st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
				svc := NewService(Options{Store: st, Audit: audit.NewRecorder(clock.Real{})})

				suite, purged, err := svc.SetSuiteCaptureEnabled(context.Background(), "tnt_1", "evs_1", "usr_1", false)
				if err != nil {
					t.Fatalf("SetSuiteCaptureEnabled(false) failed: %v", err)
				}
				if suite.CaptureEnabled || purged != 0 || db.purgeQ.Load() != 0 {
					t.Fatalf("got enabled=%v purged=%d purgeQ=%d, want false/0/0", suite.CaptureEnabled, purged, db.purgeQ.Load())
				}
				if db.platformQ.Load() != 1 || db.tenantQ.Load() != 1 {
					t.Fatalf("expected settings reads even when disabling: plat=%d tenant=%d", db.platformQ.Load(), db.tenantQ.Load())
				}
			})
		}
	})

	t.Run("missing_suite_and_gate_and_precedence_errors", func(t *testing.T) {
		t.Parallel()
		platErr := errors.New("platform err")
		tenErr := errors.New("tenant err")
		cases := []struct {
			name       string
			enabled    bool
			mutate     func(db *captureFakeDB)
			wantCode   errs.Code
			wantReason string
			wantNotErr error
		}{
			{
				name:    "missing_suite_not_found_over_settings_errors",
				enabled: true,
				mutate: func(db *captureFakeDB) {
					db.suiteRow = nil
					db.platformSettingsErr = platErr
					db.tenantPolicyErr = tenErr
				},
				wantCode:   errs.CodeNotFound,
				wantNotErr: platErr,
			},
			{
				name:    "platform_gate_disabled",
				enabled: true,
				mutate: func(db *captureFakeDB) {
					plat := domain.DefaultModelGatewaySettings()
					plat.AllowBodyCapture = false
					db.platformSettingsRaw = mustCaptureJSON(t, plat)
				},
				wantCode:   errs.CodeInvalidState,
				wantReason: "eval_capture_platform_disabled",
			},
			{
				name:    "tenant_gate_disabled",
				enabled: true,
				mutate: func(db *captureFakeDB) {
					sec := domain.SecurityPolicy{
						ModelGatewayD129Switches: domain.ModelGatewayD129Switches{EvalBodyCapture: false},
					}
					db.tenantPolicyRaw = mustCaptureJSON(t, sec)
				},
				wantCode:   errs.CodeInvalidState,
				wantReason: "eval_capture_tenant_disabled",
			},
			{
				name:    "platform_json_err_over_tenant_err",
				enabled: true,
				mutate: func(db *captureFakeDB) {
					db.platformSettingsRaw = []byte(`{bad`)
					db.tenantPolicyErr = tenErr
				},
				wantNotErr: tenErr,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range captureTxModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newHappyCaptureFakeDB(t, false)
						tc.mutate(db)
						st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
						svc := NewService(Options{Store: st, Audit: audit.NewRecorder(clock.Real{})})

						_, _, err := svc.SetSuiteCaptureEnabled(context.Background(), "tnt_1", "evs_1", "usr_1", tc.enabled)
						if err == nil {
							t.Fatal("expected error, got nil")
						}
						if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %s, want %s (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if tc.wantReason != "" && errs.From(err).Details["reason"] != tc.wantReason {
							t.Fatalf("reason = %v, want %q", errs.From(err).Details["reason"], tc.wantReason)
						}
						if tc.wantNotErr != nil && errors.Is(err, tc.wantNotErr) {
							t.Fatalf("later error %v masked earlier error: %v", tc.wantNotErr, err)
						}
						if db.setCaptureQ.Load() != 0 || db.purgeQ.Load() != 0 || db.insertAuditLogQ.Load() != 0 {
							t.Fatalf("unexpected writes on error: set=%d purge=%d audit=%d",
								db.setCaptureQ.Load(), db.purgeQ.Load(), db.insertAuditLogQ.Load())
						}
						if mode.pipelineTx && st.openBatches.Load() != st.closedBatches.Load() {
							t.Fatalf("unclosed batch results: open=%d closed=%d", st.openBatches.Load(), st.closedBatches.Load())
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("PipelineTx vs Fallback error parity mismatch:\npipeline: %q\nfallback: %q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})
}

func TestSnapshotCaptureEpochs_BatchAndFallback(t *testing.T) {
	t.Parallel()
	wantOrder := []string{
		"GetModelGatewaySettings",
		"GetTenantSecurityPolicy",
		"GetEvalSuite",
	}

	t.Run("parity_and_5_to_1_rtt", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name        string
			suiteOn     bool
			wantAllowed bool
		}{
			{name: "allowed_true", suiteOn: true, wantAllowed: true},
			{name: "allowed_false", suiteOn: false, wantAllowed: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				type result struct {
					allowed bool
					snap    CaptureEpochSnapshot
				}
				var results []result
				for _, mode := range captureReadModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newHappyCaptureFakeDB(t, tc.suiteOn)
						st, base := mode.makeStore(db)
						svc := NewService(Options{Store: st})

						allowed, snap, err := svc.SnapshotCaptureEpochs(context.Background(), "tnt_1", "evs_1")
						if err != nil {
							t.Fatalf("SnapshotCaptureEpochs failed: %v", err)
						}
						wantSnap := CaptureEpochSnapshot{
							PlatformBodyCaptureEpoch:   7,
							TenantEvalBodyCaptureEpoch: 11,
							SuiteCaptureEpoch:          13,
						}
						if allowed != tc.wantAllowed || snap != wantSnap {
							t.Fatalf("got (%v, %+v), want (%v, %+v)", allowed, snap, tc.wantAllowed, wantSnap)
						}
						if !slices.Equal(db.executedNames, wantOrder) {
							t.Fatalf("executed order = %v, want %v", db.executedNames, wantOrder)
						}
						if mode.readBatch {
							if base.readBatchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
								t.Fatalf("readBatch=%d withScope=%d, want 1/0", base.readBatchCalls.Load(), base.withScopeCalls.Load())
							}
							if base.rtts.Load() != 1 {
								t.Fatalf("WithScopeReadBatch RTTs = %d, want 1", base.rtts.Load())
							}
							if len(base.readBatchScopes) != 1 || !base.readBatchScopes[0].ReadOnly || base.readBatchScopes[0].TenantID != "tnt_1" {
								t.Fatalf("unexpected readBatchScopes: %+v", base.readBatchScopes)
							}
							if len(base.readBatchNames) != 1 || !slices.Equal(base.readBatchNames[0], wantOrder) {
								t.Fatalf("readBatchNames = %v, want %v", base.readBatchNames, wantOrder)
							}
						} else {
							if base.withScopeCalls.Load() != 1 || base.readBatchCalls.Load() != 0 {
								t.Fatalf("withScope=%d readBatch=%d, want 1/0", base.withScopeCalls.Load(), base.readBatchCalls.Load())
							}
							if base.rtts.Load() != 5 {
								t.Fatalf("FallbackWithScope RTTs = %d, want 5", base.rtts.Load())
							}
							if len(base.withScopeScopes) != 1 || !base.withScopeScopes[0].ReadOnly || base.withScopeScopes[0].TenantID != "tnt_1" {
								t.Fatalf("unexpected withScopeScopes: %+v", base.withScopeScopes)
							}
						}
						results = append(results, result{allowed: allowed, snap: snap})
					})
				}
				if len(results) == 2 && results[0] != results[1] {
					t.Fatalf("WithScopeReadBatch vs FallbackWithScope mismatch: %+v vs %+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("error_precedence_and_no_rows", func(t *testing.T) {
		t.Parallel()
		tenErr := errors.New("tenant err")
		suiteErr := errors.New("suite err")
		cases := []struct {
			name        string
			mutate      func(db *captureFakeDB)
			wantErr     error
			wantNotErr  error
			wantMsgPart string
		}{
			{
				name: "platform_no_rows_over_tenant_and_suite",
				mutate: func(db *captureFakeDB) {
					db.platformSettingsErr = pgx.ErrNoRows
					db.tenantPolicyErr = tenErr
					db.suiteErr = suiteErr
				},
				wantErr:    pgx.ErrNoRows,
				wantNotErr: tenErr,
			},
			{
				name: "platform_json_err_over_tenant_and_suite",
				mutate: func(db *captureFakeDB) {
					db.platformSettingsRaw = []byte(`{invalid`)
					db.tenantPolicyErr = tenErr
					db.suiteErr = suiteErr
				},
				wantNotErr:  tenErr,
				wantMsgPart: "invalid character",
			},
			{
				name: "tenant_json_err_over_suite",
				mutate: func(db *captureFakeDB) {
					db.tenantPolicyRaw = []byte(`{invalid`)
					db.suiteErr = suiteErr
				},
				wantNotErr:  suiteErr,
				wantMsgPart: "invalid character",
			},
			{
				name: "suite_no_rows",
				mutate: func(db *captureFakeDB) {
					db.suiteRow = nil
				},
				wantErr: pgx.ErrNoRows,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range captureReadModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newHappyCaptureFakeDB(t, true)
						tc.mutate(db)
						st, _ := mode.makeStore(db)
						svc := NewService(Options{Store: st})

						allowed, snap, err := svc.SnapshotCaptureEpochs(context.Background(), "tnt_1", "evs_1")
						if err == nil {
							t.Fatal("expected error, got nil")
						}
						if allowed || snap != (CaptureEpochSnapshot{}) {
							t.Fatalf("expected zero values on error, got (%v, %+v)", allowed, snap)
						}
						if errors.Is(err, errCaptureReadBatchQueued) {
							t.Fatalf("internal batch-queued sentinel leaked: %v", err)
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("got err=%v, want errors.Is(%v)", err, tc.wantErr)
						}
						if tc.wantNotErr != nil && errors.Is(err, tc.wantNotErr) {
							t.Fatalf("later error %v masked earlier error: %v", tc.wantNotErr, err)
						}
						if tc.wantMsgPart != "" && !strings.Contains(err.Error(), tc.wantMsgPart) {
							t.Fatalf("error %q missing %q", err.Error(), tc.wantMsgPart)
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("WithScopeReadBatch vs FallbackWithScope error parity mismatch:\nbatch:    %q\nfallback: %q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})
}

func TestReadTrialPayloads_BatchAndFallback(t *testing.T) {
	t.Parallel()
	fixedNow := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	fixedExp := fixedNow.AddDate(0, 0, 7)

	makeSeededDB := func(tb testing.TB, box *secret.Box) (*captureFakeDB, string, string, string) {
		tb.Helper()
		const (
			reqPlain   = "sample eval request payload"
			respPlain  = "sample eval response payload"
			judgePlain = "sample judge rationale"
		)
		encReq, err := box.Seal([]byte(reqPlain), evalPayloadPurpose("tnt_1", "evt_1", "req_1", "req"))
		if err != nil {
			tb.Fatalf("seal req: %v", err)
		}
		encResp, err := box.Seal([]byte(respPlain), evalPayloadPurpose("tnt_1", "evt_1", "req_1", "resp"))
		if err != nil {
			tb.Fatalf("seal resp: %v", err)
		}
		encJudge, err := box.Seal([]byte(judgePlain), evalPayloadPurpose("tnt_1", "evt_1", "req_1", "judge"))
		if err != nil {
			tb.Fatalf("seal judge: %v", err)
		}
		db := newHappyCaptureFakeDB(tb, true)
		db.trialRow.SuiteID = "evs_from_trial"
		db.suiteRow.ID = "evs_from_trial"
		db.payloadRows = []sqlc.EvalTrialPayload{
			{
				ID:                      "etp_1",
				TenantID:                "tnt_1",
				SuiteID:                 "evs_from_trial",
				RunID:                   "evr_1",
				TrialID:                 "evt_1",
				RequestID:               "req_1",
				EncryptedRequestBody:    encReq,
				EncryptedResponseBody:   encResp,
				EncryptedJudgeRationale: encJudge,
				JudgeScore:              pgtype.Float8{Float64: 0.85, Valid: true},
				Truncated:               false,
				OccurredAt:              pgtype.Timestamptz{Time: fixedNow, Valid: true},
				ExpiresAt:               pgtype.Timestamptz{Time: fixedExp, Valid: true},
			},
		}
		return db, reqPlain, respPlain, judgePlain
	}

	t.Run("success_decrypts_and_audits", func(t *testing.T) {
		t.Parallel()
		type viewMeta struct {
			id         string
			trialID    string
			requestID  string
			reqLen     int
			respLen    int
			judgeLen   int
			truncated  bool
			score      float64
			occurredAt time.Time
			expiresAt  time.Time
		}
		var results []viewMeta
		wantBatch := []string{
			"GetEvalSuite",
			"GetModelGatewaySettings",
			"GetTenantSecurityPolicy",
		}
		wantExec := []string{
			"GetEvalTrial",
			"GetEvalSuite",
			"GetModelGatewaySettings",
			"GetTenantSecurityPolicy",
			"ListEvalTrialPayloadsByTrial",
			"InsertAuditLog",
		}

		for _, mode := range captureTxModes() {
			t.Run(mode.name, func(t *testing.T) {
				box := newCaptureTestBox(t)
				db, wantReq, wantResp, wantJudge := makeSeededDB(t, box)
				st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
				svc := NewService(Options{Store: st, Box: box, Audit: audit.NewRecorder(clock.Real{})})

				views, err := svc.ReadTrialPayloads(context.Background(), "tnt_1", "evt_1", "usr_1")
				if err != nil {
					t.Fatalf("ReadTrialPayloads failed: %v", err)
				}
				if len(views) != 1 {
					t.Fatalf("len(views) = %d, want 1", len(views))
				}
				v := views[0]
				if v.RequestBody != wantReq {
					t.Fatalf("decrypted request body mismatch (got_len=%d want_len=%d)", len(v.RequestBody), len(wantReq))
				}
				if v.ResponseBody != wantResp {
					t.Fatalf("decrypted response body mismatch (got_len=%d want_len=%d)", len(v.ResponseBody), len(wantResp))
				}
				if v.JudgeRationale != wantJudge {
					t.Fatalf("decrypted judge rationale mismatch (got_len=%d want_len=%d)", len(v.JudgeRationale), len(wantJudge))
				}
				if v.JudgeScore == nil || *v.JudgeScore != 0.85 {
					t.Fatalf("judge_score mismatch: valid=%v", v.JudgeScore != nil)
				}
				if !slices.Equal(db.executedNames, wantExec) {
					t.Fatalf("executed order = %v, want %v", db.executedNames, wantExec)
				}
				if len(db.gotSuiteIDs) != 1 || db.gotSuiteIDs[0] != "evs_from_trial" {
					t.Fatalf("GetEvalSuite IDs = %v, want [evs_from_trial]", db.gotSuiteIDs)
				}
				if len(db.auditRecords) != 1 || db.auditRecords[0].Action != "readEvalTrialPayloads" || db.auditRecords[0].ResourceID != "evt_1" {
					t.Fatalf("audit records = %+v, want readEvalTrialPayloads/evt_1", db.auditRecords)
				}
				if mode.pipelineTx {
					if st.sentBatches.Load() != 1 || st.closedBatches.Load() != 1 {
						t.Fatalf("batches sent=%d closed=%d, want 1/1", st.sentBatches.Load(), st.closedBatches.Load())
					}
					if len(st.batchQueryNames) != 1 || !slices.Equal(st.batchQueryNames[0], wantBatch) {
						t.Fatalf("batch queries = %v, want %v", st.batchQueryNames, wantBatch)
					}
					if st.rtts.Load() != 7 {
						t.Fatalf("PipelineTx RTTs = %d, want 7", st.rtts.Load())
					}
				} else if st.rtts.Load() != 9 {
					t.Fatalf("Fallback RTTs = %d, want 9", st.rtts.Load())
				}
				results = append(results, viewMeta{
					id:         v.ID,
					trialID:    v.TrialID,
					requestID:  v.RequestID,
					reqLen:     len(v.RequestBody),
					respLen:    len(v.ResponseBody),
					judgeLen:   len(v.JudgeRationale),
					truncated:  v.Truncated,
					score:      *v.JudgeScore,
					occurredAt: v.OccurredAt,
					expiresAt:  v.ExpiresAt,
				})
			})
		}
		if len(results) == 2 && results[0] != results[1] {
			t.Fatalf("PipelineTx vs Fallback metadata mismatch: %+v vs %+v", results[0], results[1])
		}
	})

	t.Run("missing_trial_returns_not_found_with_zero_suite_or_settings_queries", func(t *testing.T) {
		t.Parallel()
		var errMsgs []string
		for _, mode := range captureTxModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newHappyCaptureFakeDB(t, true)
				db.trialRow = nil
				db.suiteErr = errors.New("suite must not be queried")
				db.platformSettingsErr = errors.New("platform must not be queried")
				db.tenantPolicyErr = errors.New("tenant must not be queried")
				st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
				svc := NewService(Options{Store: st, Box: newCaptureTestBox(t), Audit: audit.NewRecorder(clock.Real{})})

				_, err := svc.ReadTrialPayloads(context.Background(), "tnt_1", "evt_missing", "usr_1")
				if err == nil {
					t.Fatal("expected NotFound error, got nil")
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("code = %s, want NOT_FOUND (err=%v)", errs.From(err).Code, err)
				}
				if db.getSuiteQ.Load() != 0 || db.platformQ.Load() != 0 || db.tenantQ.Load() != 0 ||
					db.listPayloadsQ.Load() != 0 || db.insertAuditLogQ.Load() != 0 || st.sentBatches.Load() != 0 {
					t.Fatalf("unexpected queries after missing trial: suite=%d plat=%d ten=%d list=%d audit=%d batches=%d",
						db.getSuiteQ.Load(), db.platformQ.Load(), db.tenantQ.Load(),
						db.listPayloadsQ.Load(), db.insertAuditLogQ.Load(), st.sentBatches.Load())
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("PipelineTx vs Fallback error parity mismatch:\npipeline: %q\nfallback: %q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("error_precedence_suite_platform_tenant_and_gate_check", func(t *testing.T) {
		t.Parallel()
		suiteErr := errors.New("suite err")
		platErr := errors.New("platform err")
		tenErr := errors.New("tenant err")
		listErr := errors.New("list payloads must not run")

		cases := []struct {
			name        string
			mutate      func(db *captureFakeDB)
			wantCode    errs.Code
			wantErr     error
			wantNotErr  error
			wantMsgPart string
		}{
			{
				name: "suite_err_over_platform_and_tenant",
				mutate: func(db *captureFakeDB) {
					db.suiteErr = suiteErr
					db.platformSettingsErr = platErr
					db.tenantPolicyErr = tenErr
					db.listPayloadsErr = listErr
				},
				wantErr:    suiteErr,
				wantNotErr: platErr,
			},
			{
				name: "platform_json_err_over_tenant",
				mutate: func(db *captureFakeDB) {
					db.platformSettingsRaw = []byte(`{invalid`)
					db.tenantPolicyErr = tenErr
					db.listPayloadsErr = listErr
				},
				wantNotErr:  tenErr,
				wantMsgPart: "invalid character",
			},
			{
				name: "platform_no_rows_over_tenant",
				mutate: func(db *captureFakeDB) {
					db.platformSettingsErr = pgx.ErrNoRows
					db.tenantPolicyErr = tenErr
					db.listPayloadsErr = listErr
				},
				wantErr:    pgx.ErrNoRows,
				wantNotErr: tenErr,
			},
			{
				name: "tenant_err_before_list",
				mutate: func(db *captureFakeDB) {
					db.tenantPolicyErr = tenErr
					db.listPayloadsErr = listErr
				},
				wantErr:    tenErr,
				wantNotErr: listErr,
			},
			{
				name: "gate_disabled_before_list_and_audit",
				mutate: func(db *captureFakeDB) {
					db.suiteRow.CaptureEnabled = false
					db.listPayloadsErr = listErr
				},
				wantCode:   errs.CodeNotFound,
				wantNotErr: listErr,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range captureTxModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newHappyCaptureFakeDB(t, true)
						tc.mutate(db)
						st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: mode.pipelineTx}}
						svc := NewService(Options{Store: st, Box: newCaptureTestBox(t), Audit: audit.NewRecorder(clock.Real{})})

						_, err := svc.ReadTrialPayloads(context.Background(), "tnt_1", "evt_1", "usr_1")
						if err == nil {
							t.Fatal("expected error, got nil")
						}
						if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %s, want %s (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("got err=%v, want errors.Is(%v)", err, tc.wantErr)
						}
						if tc.wantNotErr != nil && errors.Is(err, tc.wantNotErr) {
							t.Fatalf("later error %v masked earlier error: %v", tc.wantNotErr, err)
						}
						if tc.wantMsgPart != "" && !strings.Contains(err.Error(), tc.wantMsgPart) {
							t.Fatalf("error %q missing %q", err.Error(), tc.wantMsgPart)
						}
						if db.listPayloadsQ.Load() != 0 || db.insertAuditLogQ.Load() != 0 {
							t.Fatalf("unexpected post-gate queries: list=%d audit=%d", db.listPayloadsQ.Load(), db.insertAuditLogQ.Load())
						}
						if mode.pipelineTx && st.openBatches.Load() != st.closedBatches.Load() {
							t.Fatalf("unclosed batch results: open=%d closed=%d", st.openBatches.Load(), st.closedBatches.Load())
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("PipelineTx vs Fallback error parity mismatch:\npipeline: %q\nfallback: %q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})

	t.Run("authz_and_box_guards_run_before_db", func(t *testing.T) {
		t.Parallel()
		db := newHappyCaptureFakeDB(t, true)
		st := &captureFallbackStore{captureTestBaseStore: captureTestBaseStore{db: db, pipelineTx: true}}
		svcNoBox := NewService(Options{Store: st})

		memberCtx := tenant.With(
			auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_member"}),
			tenant.Scope{TenantID: "tnt_1", Role: authz.Member},
		)
		if _, err := svcNoBox.TenantReadTrialPayloads(memberCtx, "evt_1"); errs.From(err).Code != errs.CodePermissionDenied {
			t.Fatalf("member authz code = %s, want PERMISSION_DENIED (err=%v)", errs.From(err).Code, err)
		}

		adminCtx := tenant.With(
			auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"}),
			tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin},
		)
		if _, err := svcNoBox.TenantReadTrialPayloads(adminCtx, "evt_1"); errs.From(err).Code != errs.CodeUnavailable {
			t.Fatalf("missing box code = %s, want UNAVAILABLE (err=%v)", errs.From(err).Code, err)
		}
		if st.withScopeTxCalls.Load() != 0 || db.queries.Load() != 0 {
			t.Fatalf("guards hit store: txCalls=%d queries=%d", st.withScopeTxCalls.Load(), db.queries.Load())
		}
	})
}

func BenchmarkEvalCapture_RecordEvalTrialPayload(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	ctx := context.Background()
	fixedNow := time.Date(2026, 12, 26, 12, 30, 0, 0, time.UTC)
	box := newCaptureTestBox(b)
	in := RecordEvalPayloadInput{
		TenantID:   "tnt_1",
		SuiteID:    "evs_1",
		RunID:      "evr_1",
		TrialID:    "evt_1",
		RequestID:  "req_bench",
		CallerKind: domain.LLMCallerInstance,
		Snapshot: CaptureEpochSnapshot{
			PlatformBodyCaptureEpoch:   7,
			TenantEvalBodyCaptureEpoch: 11,
			SuiteCaptureEpoch:          13,
		},
		RequestBody:  "benchmark request body text",
		ResponseBody: "benchmark response body text",
		OccurredAt:   fixedNow,
	}

	b.Run("5msRTT", func(b *testing.B) {
		for _, tc := range []struct {
			name       string
			pipelineTx bool
		}{
			{name: "Before_Sequential_10RTTs", pipelineTx: false},
			{name: "After_PipelineTx_6RTTs", pipelineTx: true},
		} {
			b.Run(tc.name, func(b *testing.B) {
				db := newHappyCaptureFakeDB(b, true)
				db.skipHistory = true
				st := &captureFallbackStore{
					captureTestBaseStore: captureTestBaseStore{
						db:          db,
						pipelineTx:  tc.pipelineTx,
						rttDelay:    rttDelay,
						skipHistory: true,
					},
				}
				svc := NewService(Options{Store: st, Box: box, Now: func() time.Time { return fixedNow }})

				b.ResetTimer()
				for range b.N {
					ok, err := svc.RecordEvalTrialPayload(ctx, in)
					if err != nil || !ok {
						b.Fatalf("RecordEvalTrialPayload: ok=%v err=%v", ok, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
				b.ReportMetric(float64(st.sentBatches.Load())/float64(b.N), "batches/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})
		}
	})
}

func BenchmarkEvalCapture_SetSuiteCaptureEnabled(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	ctx := context.Background()

	b.Run("5msRTT", func(b *testing.B) {
		for _, tc := range []struct {
			name       string
			pipelineTx bool
		}{
			{name: "Before_Sequential_10RTTs", pipelineTx: false},
			{name: "After_PipelineTx_6RTTs", pipelineTx: true},
		} {
			b.Run(tc.name, func(b *testing.B) {
				db := newHappyCaptureFakeDB(b, false)
				db.skipHistory = true
				st := &captureFallbackStore{
					captureTestBaseStore: captureTestBaseStore{
						db:          db,
						pipelineTx:  tc.pipelineTx,
						rttDelay:    rttDelay,
						skipHistory: true,
					},
				}
				svc := NewService(Options{Store: st, Audit: audit.NewRecorder(clock.Real{})})

				b.ResetTimer()
				for range b.N {
					if _, _, err := svc.SetSuiteCaptureEnabled(ctx, "tnt_1", "evs_1", "usr_1", true); err != nil {
						b.Fatalf("SetSuiteCaptureEnabled: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
				b.ReportMetric(float64(st.sentBatches.Load())/float64(b.N), "batches/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})
		}
	})
}

func BenchmarkEvalCapture_SnapshotCaptureEpochs(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	ctx := context.Background()

	b.Run("5msRTT", func(b *testing.B) {
		b.Run("Before_WithScope_5RTTs", func(b *testing.B) {
			db := newHappyCaptureFakeDB(b, true)
			db.skipHistory = true
			st := &captureFallbackStore{
				captureTestBaseStore: captureTestBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewService(Options{Store: st})

			b.ResetTimer()
			for range b.N {
				allowed, _, err := svc.SnapshotCaptureEpochs(ctx, "tnt_1", "evs_1")
				if err != nil || !allowed {
					b.Fatalf("SnapshotCaptureEpochs: allowed=%v err=%v", allowed, err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readBatchCalls.Load())/float64(b.N), "batches/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := newHappyCaptureFakeDB(b, true)
			db.skipHistory = true
			st := &captureReadBatchStore{
				captureTestBaseStore: captureTestBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewService(Options{Store: st})

			b.ResetTimer()
			for range b.N {
				allowed, _, err := svc.SnapshotCaptureEpochs(ctx, "tnt_1", "evs_1")
				if err != nil || !allowed {
					b.Fatalf("SnapshotCaptureEpochs: allowed=%v err=%v", allowed, err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readBatchCalls.Load())/float64(b.N), "batches/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}

func BenchmarkEvalCapture_ReadTrialPayloads(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	ctx := context.Background()
	box := newCaptureTestBox(b)
	fixedNow := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	fixedExp := fixedNow.AddDate(0, 0, 7)
	encReq, err := box.Seal([]byte("benchmark request payload"), evalPayloadPurpose("tnt_1", "evt_1", "req_1", "req"))
	if err != nil {
		b.Fatalf("seal req: %v", err)
	}
	encResp, err := box.Seal([]byte("benchmark response payload"), evalPayloadPurpose("tnt_1", "evt_1", "req_1", "resp"))
	if err != nil {
		b.Fatalf("seal resp: %v", err)
	}
	seededRows := []sqlc.EvalTrialPayload{
		{
			ID:                    "etp_1",
			TenantID:              "tnt_1",
			SuiteID:               "evs_1",
			RunID:                 "evr_1",
			TrialID:               "evt_1",
			RequestID:             "req_1",
			EncryptedRequestBody:  encReq,
			EncryptedResponseBody: encResp,
			OccurredAt:            pgtype.Timestamptz{Time: fixedNow, Valid: true},
			ExpiresAt:             pgtype.Timestamptz{Time: fixedExp, Valid: true},
		},
	}

	b.Run("5msRTT", func(b *testing.B) {
		for _, tc := range []struct {
			name       string
			pipelineTx bool
		}{
			{name: "Before_Sequential_9RTTs", pipelineTx: false},
			{name: "After_PipelineTx_7RTTs", pipelineTx: true},
		} {
			b.Run(tc.name, func(b *testing.B) {
				db := newHappyCaptureFakeDB(b, true)
				db.skipHistory = true
				db.payloadRows = seededRows
				st := &captureFallbackStore{
					captureTestBaseStore: captureTestBaseStore{
						db:          db,
						pipelineTx:  tc.pipelineTx,
						rttDelay:    rttDelay,
						skipHistory: true,
					},
				}
				svc := NewService(Options{Store: st, Box: box, Audit: audit.NewRecorder(clock.Real{})})

				b.ResetTimer()
				for range b.N {
					views, err := svc.ReadTrialPayloads(ctx, "tnt_1", "evt_1", "usr_1")
					if err != nil || len(views) != 1 {
						b.Fatalf("ReadTrialPayloads: len=%d err=%v", len(views), err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
				b.ReportMetric(float64(st.sentBatches.Load())/float64(b.N), "batches/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})
		}
	})
}
