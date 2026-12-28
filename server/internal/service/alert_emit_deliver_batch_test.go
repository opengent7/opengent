package service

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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errAlertFlowBatchQueued = errors.New("test: sqlc query queued into alert flow read batch")

type alertFlowFixedClock struct{ now time.Time }

func (c alertFlowFixedClock) Now() time.Time { return c.now }

type alertFlowCapturedQuery struct {
	sql  string
	args []any
}

type alertFlowCaptureDBTX struct {
	queries []alertFlowCapturedQuery
}

func (c *alertFlowCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, alertFlowCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errAlertFlowBatchQueued
}

func (c *alertFlowCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, alertFlowCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errAlertFlowBatchQueued
}

func (c *alertFlowCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, alertFlowCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return alertFlowCaptureRow{}
}

type alertFlowCaptureRow struct{}

func (alertFlowCaptureRow) Scan(_ ...any) error { return errAlertFlowBatchQueued }

type alertFlowErrorRow struct{ err error }

func (r alertFlowErrorRow) Scan(_ ...any) error { return r.err }

type alertFlowDeliveryRow struct {
	row sqlc.AlertDelivery
}

func (r alertFlowDeliveryRow) Scan(dest ...any) error {
	if len(dest) != 10 {
		return fmt.Errorf("alert delivery row: got %d scan dests, want 10", len(dest))
	}
	*dest[0].(*string) = r.row.ID
	*dest[1].(*string) = r.row.TenantID
	*dest[2].(*string) = r.row.ChannelID
	*dest[3].(*string) = r.row.EventType
	*dest[4].(*string) = r.row.Status
	*dest[5].(*int32) = r.row.StatusCode
	*dest[6].(*string) = r.row.ErrorClass
	*dest[7].(*int32) = r.row.AttemptCount
	*dest[8].(*pgtype.Timestamptz) = r.row.CreatedAt
	*dest[9].(*pgtype.Timestamptz) = r.row.DeliveredAt
	return nil
}

type alertFlowReplayDBTX struct {
	db       *alertFlowFakeDB
	captured []alertFlowCapturedQuery
	used     int
}

func (r *alertFlowReplayDBTX) nextCaptured() (alertFlowCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return alertFlowCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *alertFlowReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *alertFlowReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *alertFlowReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return alertFlowErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type alertFlowTxDBTX struct {
	db     *alertFlowFakeDB
	onCall func()

	channels   []sqlc.AlertChannel
	deliveries []sqlc.AlertDelivery
	audits     []sqlc.InsertAuditLogParams
	updates    []sqlc.UpdateAlertDeliveryResultParams
	mutated    bool
}

func (tx *alertFlowTxDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if tx.onCall != nil {
		tx.onCall()
	}
	return tx.db.execOnState(ctx, tx, query, args...)
}

func (tx *alertFlowTxDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if tx.onCall != nil {
		tx.onCall()
	}
	return tx.db.queryOnState(ctx, tx, query, args...)
}

func (tx *alertFlowTxDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if tx.onCall != nil {
		tx.onCall()
	}
	return tx.db.queryRowOnState(ctx, tx, query, args...)
}

type alertFlowFakeDB struct {
	mu sync.Mutex

	channels        []sqlc.AlertChannel
	deliveries      []sqlc.AlertDelivery
	audits          []sqlc.InsertAuditLogParams
	deliveryUpdates []sqlc.UpdateAlertDeliveryResultParams

	listEnabledErr        error
	getChannelErr         error
	createChannelErr      error
	updateChannelErr      error
	deleteChannelErr      error
	insertDeliveryErrByCh map[string]error
	insertDeliveryErr     error
	updateDeliveryErr     error
	insertAuditErr        error

	onUpdateDelivery func(params sqlc.UpdateAlertDeliveryResultParams)
	skipHistory      bool

	queries           atomic.Int64
	listEnabledParams []sqlc.ListEnabledAlertChannelsForEventParams
	getChannelParams  []sqlc.GetAlertChannelParams
}

func (db *alertFlowFakeDB) beginTx(onCall func()) *alertFlowTxDBTX {
	db.mu.Lock()
	defer db.mu.Unlock()
	return &alertFlowTxDBTX{
		db:         db,
		onCall:     onCall,
		channels:   slices.Clone(db.channels),
		deliveries: slices.Clone(db.deliveries),
	}
}

func (db *alertFlowFakeDB) commitTx(tx *alertFlowTxDBTX) {
	if !tx.mutated {
		return
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	db.channels = tx.channels
	db.deliveries = tx.deliveries
	if !db.skipHistory {
		db.audits = append(db.audits, tx.audits...)
		db.deliveryUpdates = append(db.deliveryUpdates, tx.updates...)
	}
}

func (db *alertFlowFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	tx := db.beginTx(nil)
	tag, err := db.execOnState(ctx, tx, query, args...)
	if err == nil {
		db.commitTx(tx)
	}
	return tag, err
}

func (db *alertFlowFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	tx := db.beginTx(nil)
	return db.queryOnState(ctx, tx, query, args...)
}

func (db *alertFlowFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	tx := db.beginTx(nil)
	row := db.queryRowOnState(ctx, tx, query, args...)
	db.commitTx(tx)
	return row
}

func (db *alertFlowFakeDB) execOnState(ctx context.Context, tx *alertFlowTxDBTX, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: DeleteAlertChannel :execrows"):
		if len(args) != 2 {
			return pgconn.CommandTag{}, fmt.Errorf("DeleteAlertChannel: got %d args, want 2", len(args))
		}
		if db.deleteChannelErr != nil {
			return pgconn.CommandTag{}, db.deleteChannelErr
		}
		tenantID := args[0].(string)
		id := args[1].(string)
		kept := tx.channels[:0]
		var deleted int64
		for _, ch := range tx.channels {
			if ch.TenantID == tenantID && ch.ID == id {
				deleted++
				continue
			}
			kept = append(kept, ch)
		}
		tx.channels = kept
		tx.mutated = true
		return pgconn.NewCommandTag(fmt.Sprintf("DELETE %d", deleted)), nil

	case strings.Contains(query, "-- name: UpdateAlertDeliveryResult :exec"):
		if len(args) != 7 {
			return pgconn.CommandTag{}, fmt.Errorf("UpdateAlertDeliveryResult: got %d args, want 7", len(args))
		}
		params := sqlc.UpdateAlertDeliveryResultParams{
			TenantID:     args[0].(string),
			ID:           args[1].(string),
			Status:       args[2].(string),
			StatusCode:   args[3].(int32),
			ErrorClass:   args[4].(string),
			AttemptCount: args[5].(int32),
			DeliveredAt:  args[6].(pgtype.Timestamptz),
		}
		if db.onUpdateDelivery != nil {
			db.onUpdateDelivery(params)
		}
		if db.updateDeliveryErr != nil {
			return pgconn.CommandTag{}, db.updateDeliveryErr
		}
		for i := range tx.deliveries {
			if tx.deliveries[i].TenantID == params.TenantID && tx.deliveries[i].ID == params.ID {
				tx.deliveries[i].Status = params.Status
				tx.deliveries[i].StatusCode = params.StatusCode
				tx.deliveries[i].ErrorClass = params.ErrorClass
				tx.deliveries[i].AttemptCount = params.AttemptCount
				tx.deliveries[i].DeliveredAt = params.DeliveredAt
			}
		}
		tx.updates = append(tx.updates, params)
		tx.mutated = true
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(query, "-- name: InsertAuditLog :exec"):
		if len(args) != 13 {
			return pgconn.CommandTag{}, fmt.Errorf("InsertAuditLog: got %d args, want 13", len(args))
		}
		if db.insertAuditErr != nil {
			return pgconn.CommandTag{}, db.insertAuditErr
		}
		params := sqlc.InsertAuditLogParams{
			ID:           args[0].(string),
			TenantID:     args[1].(pgtype.Text),
			ActorType:    args[2].(string),
			ActorID:      args[3].(string),
			ActorRole:    args[4].(string),
			Ip:           args[5].(string),
			UserAgent:    args[6].(string),
			Action:       args[7].(string),
			ResourceType: args[8].(string),
			ResourceID:   args[9].(string),
			ParamsDigest: append([]byte(nil), args[10].([]byte)...),
			Result:       args[11].(string),
			CreatedAt:    args[12].(pgtype.Timestamptz),
		}
		tx.audits = append(tx.audits, params)
		tx.mutated = true
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
	}
}

func (db *alertFlowFakeDB) queryOnState(ctx context.Context, tx *alertFlowTxDBTX, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	if strings.Contains(query, "-- name: ListEnabledAlertChannelsForEvent :many") {
		if len(args) != 2 {
			return nil, fmt.Errorf("ListEnabledAlertChannelsForEvent: got %d args, want 2", len(args))
		}
		params := sqlc.ListEnabledAlertChannelsForEventParams{
			TenantID: args[0].(string),
			Column2:  args[1].(string),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.listEnabledParams = append(db.listEnabledParams, params)
			db.mu.Unlock()
		}
		if db.listEnabledErr != nil {
			return nil, db.listEnabledErr
		}
		filtered := make([]sqlc.AlertChannel, 0, len(tx.channels))
		for _, ch := range tx.channels {
			if ch.TenantID != params.TenantID || !ch.Enabled {
				continue
			}
			if len(ch.Events) == 0 || slices.Contains(ch.Events, params.Column2) {
				filtered = append(filtered, ch)
			}
		}
		return &alertChannelRows{rows: filtered}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (db *alertFlowFakeDB) queryRowOnState(ctx context.Context, tx *alertFlowTxDBTX, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return alertFlowErrorRow{err: err}
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetAlertChannel :one"):
		if len(args) != 2 {
			return alertFlowErrorRow{err: fmt.Errorf("GetAlertChannel: got %d args, want 2", len(args))}
		}
		params := sqlc.GetAlertChannelParams{
			TenantID: args[0].(string),
			ID:       args[1].(string),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.getChannelParams = append(db.getChannelParams, params)
			db.mu.Unlock()
		}
		if db.getChannelErr != nil {
			return alertFlowErrorRow{err: db.getChannelErr}
		}
		for _, ch := range tx.channels {
			if ch.TenantID == params.TenantID && ch.ID == params.ID {
				return alertChannelRow{row: ch}
			}
		}
		return alertFlowErrorRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: CreateAlertChannel :one"):
		if len(args) != 9 {
			return alertFlowErrorRow{err: fmt.Errorf("CreateAlertChannel: got %d args, want 9", len(args))}
		}
		if db.createChannelErr != nil {
			return alertFlowErrorRow{err: db.createChannelErr}
		}
		now := pgtype.Timestamptz{Time: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC), Valid: true}
		ch := sqlc.AlertChannel{
			ID:          args[0].(string),
			TenantID:    args[1].(string),
			Name:        args[2].(string),
			ChannelType: args[3].(string),
			Enabled:     args[4].(bool),
			Events:      slices.Clone(args[5].([]string)),
			ConfigEnc:   append([]byte(nil), args[6].([]byte)...),
			ConfigMeta:  append([]byte(nil), args[7].([]byte)...),
			CreatedBy:   args[8].(string),
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		for _, existing := range tx.channels {
			if existing.TenantID == ch.TenantID && existing.Name == ch.Name {
				return alertFlowErrorRow{err: &pgconn.PgError{Code: "23505", Message: "duplicate alert channel name"}}
			}
		}
		tx.channels = append(tx.channels, ch)
		tx.mutated = true
		return alertChannelRow{row: ch}

	case strings.Contains(query, "-- name: UpdateAlertChannel :one"):
		if len(args) != 7 {
			return alertFlowErrorRow{err: fmt.Errorf("UpdateAlertChannel: got %d args, want 7", len(args))}
		}
		if db.updateChannelErr != nil {
			return alertFlowErrorRow{err: db.updateChannelErr}
		}
		tenantID := args[0].(string)
		id := args[1].(string)
		name := args[2].(string)
		enabled := args[3].(bool)
		events := slices.Clone(args[4].([]string))
		cfgEnc := append([]byte(nil), args[5].([]byte)...)
		cfgMeta := append([]byte(nil), args[6].([]byte)...)
		for _, existing := range tx.channels {
			if existing.TenantID == tenantID && existing.ID != id && existing.Name == name {
				return alertFlowErrorRow{err: &pgconn.PgError{Code: "23505", Message: "duplicate alert channel name"}}
			}
		}
		for i := range tx.channels {
			if tx.channels[i].TenantID == tenantID && tx.channels[i].ID == id {
				tx.channels[i].Name = name
				tx.channels[i].Enabled = enabled
				tx.channels[i].Events = events
				tx.channels[i].ConfigEnc = cfgEnc
				tx.channels[i].ConfigMeta = cfgMeta
				tx.channels[i].UpdatedAt = pgtype.Timestamptz{Time: time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC), Valid: true}
				tx.mutated = true
				return alertChannelRow{row: tx.channels[i]}
			}
		}
		return alertFlowErrorRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: InsertAlertDelivery :one"):
		if len(args) != 9 {
			return alertFlowErrorRow{err: fmt.Errorf("InsertAlertDelivery: got %d args, want 9", len(args))}
		}
		channelID := args[2].(string)
		if db.insertDeliveryErrByCh != nil {
			if cerr := db.insertDeliveryErrByCh[channelID]; cerr != nil {
				return alertFlowErrorRow{err: cerr}
			}
		}
		if db.insertDeliveryErr != nil {
			return alertFlowErrorRow{err: db.insertDeliveryErr}
		}
		d := sqlc.AlertDelivery{
			ID:           args[0].(string),
			TenantID:     args[1].(string),
			ChannelID:    channelID,
			EventType:    args[3].(string),
			Status:       args[4].(string),
			StatusCode:   args[5].(int32),
			ErrorClass:   args[6].(string),
			AttemptCount: args[7].(int32),
			CreatedAt:    pgtype.Timestamptz{Time: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC), Valid: true},
			DeliveredAt:  args[8].(pgtype.Timestamptz),
		}
		if !db.skipHistory {
			tx.deliveries = append(tx.deliveries, d)
			tx.mutated = true
		}
		return alertFlowDeliveryRow{row: d}

	default:
		return alertFlowErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type alertFlowBaseStore struct {
	db            *alertFlowFakeDB
	rttDelay      time.Duration
	extraWriteRTT int64
	skipHistory   bool

	mu                sync.Mutex
	withScopeScopes   []store.Scope
	withScopeTxScopes []store.Scope
	batchScopes       []store.Scope
	batchStepCounts   []int

	inBatch          atomic.Bool
	batchCompleted   atomic.Bool
	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	batchCalls       atomic.Int64
	batchStepRuns    atomic.Int64
	rtts             atomic.Int64
}

func (s *alertFlowBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *alertFlowBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *alertFlowBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *alertFlowBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	beginRTTs := int64(1)
	if !scope.ReadOnly && s.extraWriteRTT > 0 {
		beginRTTs += s.extraWriteRTT
	}
	s.addRTT(beginRTTs)
	tx := s.db.beginTx(func() { s.addRTT(1) })
	if err := fn(sqlc.New(tx)); err != nil {
		// Real store.WithScope rolls back the open tx on error (1 RTT).
		s.addRTT(1)
		return err
	}
	s.addRTT(1)
	s.db.commitTx(tx)
	return nil
}

func (s *alertFlowBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScopes = append(s.withScopeTxScopes, scope)
		s.mu.Unlock()
	}
	// WithScopeTx uses BeginTx + set_config as two separate RTTs before fn, plus Commit/Rollback after.
	s.addRTT(2)
	tx := s.db.beginTx(func() { s.addRTT(1) })
	if err := fn(sqlc.New(tx), nil); err != nil {
		s.addRTT(1)
		return err
	}
	s.addRTT(1)
	s.db.commitTx(tx)
	return nil
}

type alertFlowFallbackStore struct {
	alertFlowBaseStore
}

type alertFlowBatchStore struct {
	alertFlowBaseStore
}

func (s *alertFlowBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.inBatch.Store(true)
	defer func() {
		s.inBatch.Store(false)
		s.batchCompleted.Store(true)
	}()

	capDB := &alertFlowCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		s.batchStepRuns.Add(1)
		err := step(capQ)
		if err != nil && !errors.Is(err, errAlertFlowBatchQueued) {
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
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &alertFlowReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		s.batchStepRuns.Add(1)
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	return nil
}

type alertFlowStoreMode struct {
	name         string
	usesBatch    bool
	wantReadRTTs int64
	make         func(db *alertFlowFakeDB) (Store, *alertFlowBaseStore)
}

func alertFlowStoreModes() []alertFlowStoreMode {
	return []alertFlowStoreMode{
		{
			name:         "WithScopeReadBatch",
			usesBatch:    true,
			wantReadRTTs: 1,
			make: func(db *alertFlowFakeDB) (Store, *alertFlowBaseStore) {
				st := &alertFlowBatchStore{alertFlowBaseStore: alertFlowBaseStore{db: db}}
				return st, &st.alertFlowBaseStore
			},
		},
		{
			name:         "FallbackWithScope",
			usesBatch:    false,
			wantReadRTTs: 3,
			make: func(db *alertFlowFakeDB) (Store, *alertFlowBaseStore) {
				st := &alertFlowFallbackStore{alertFlowBaseStore: alertFlowBaseStore{db: db}}
				return st, &st.alertFlowBaseStore
			},
		},
	}
}

type alertFlowEnqueued struct {
	TenantID     string
	ChannelID    string
	DeliveryID   string
	EventType    string
	Severity     string
	Title        string
	Summary      string
	MetadataJSON string
	OccurredAt   time.Time
}

type alertFlowFakeQueue struct {
	mu       sync.Mutex
	errByCh  map[string]error
	enqueued []alertFlowEnqueued
}

func (q *alertFlowFakeQueue) EnqueueAlertDelivery(
	_ context.Context,
	tenantID, channelID, deliveryID, eventType, severity, title, summary, metadataJSON string,
	occurredAt time.Time,
) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.errByCh != nil {
		if err := q.errByCh[channelID]; err != nil {
			return err
		}
	}
	q.enqueued = append(q.enqueued, alertFlowEnqueued{
		TenantID:     tenantID,
		ChannelID:    channelID,
		DeliveryID:   deliveryID,
		EventType:    eventType,
		Severity:     severity,
		Title:        title,
		Summary:      summary,
		MetadataJSON: metadataJSON,
		OccurredAt:   occurredAt,
	})
	return nil
}

type alertFlowFakeMailer struct {
	mu      sync.Mutex
	err     error
	onSend  func(msg notify.Message)
	sent    []notify.Message
	sentCh  chan notify.Message
	skipLog bool
}

func (m *alertFlowFakeMailer) Send(_ context.Context, msg notify.Message) error {
	if m.onSend != nil {
		m.onSend(msg)
	}
	if m.err != nil {
		return m.err
	}
	if !m.skipLog {
		m.mu.Lock()
		m.sent = append(m.sent, msg)
		m.mu.Unlock()
	}
	if m.sentCh != nil {
		select {
		case m.sentCh <- msg:
		default:
		}
	}
	return nil
}

func mustAlertTestBox(t testing.TB) *secret.Box {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := secret.New(key)
	if err != nil {
		t.Fatalf("secret.New: %v", err)
	}
	return box
}

func mustSealedEmailChannel(t testing.TB, box *secret.Box, tenantID, channelID, name string, enabled bool, events []string, recipients []string) sqlc.AlertChannel {
	t.Helper()
	cfg := domain.AlertChannelConfig{Recipients: recipients}
	raw, err := json.Marshal(cfg) //nolint:gosec // test fixture immediately sealed via box.Seal
	if err != nil {
		t.Fatalf("marshal email config: %v", err)
	}
	enc, err := box.Seal(raw, alertChannelPurpose(tenantID, channelID))
	if err != nil {
		t.Fatalf("seal email config: %v", err)
	}
	meta := mustAlertChannelMetaJSON(t, domain.AlertChannelMeta{Recipients: recipients})
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC), Valid: true}
	return sqlc.AlertChannel{
		ID:          channelID,
		TenantID:    tenantID,
		Name:        name,
		ChannelType: domain.AlertChannelEmail,
		Enabled:     enabled,
		Events:      events,
		ConfigEnc:   enc,
		ConfigMeta:  meta,
		CreatedBy:   "usr_creator",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

func TestAlertServiceEmitAlertSync_ReadBatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const tenantID = "tnt_emit_sync"
	occurredAt := time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC)
	payload := notify.AlertPayload{
		EventType:  domain.AlertEventBudgetExceeded,
		Severity:   "critical",
		Title:      "Budget exceeded",
		Summary:    "Tenant exceeded monthly cap.",
		Metadata:   map[string]any{"provider_id": "prv_1"},
		OccurredAt: occurredAt,
	}

	t.Run("zero_matching_channels", func(t *testing.T) {
		t.Parallel()
		type snap struct {
			queries   int64
			inserts   int
			enqueued  int
			readScope store.Scope
		}
		var results []snap
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{channels: nil}
				st, base := mode.make(db)
				q := &alertFlowFakeQueue{}
				svc := NewAlertService(st, nil, nil, nil, q, slog.New(slog.NewTextHandler(io.Discard, nil)))

				svc.emitAlertSync(context.Background(), tenantID, payload)

				if base.rtts.Load() != mode.wantReadRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantReadRTTs)
				}
				if db.queries.Load() != 1 {
					t.Fatalf("queries = %d, want 1", db.queries.Load())
				}
				if len(db.deliveries) != 0 {
					t.Fatalf("expected 0 deliveries inserted, got %d", len(db.deliveries))
				}
				if len(q.enqueued) != 0 {
					t.Fatalf("expected 0 enqueued deliveries, got %d", len(q.enqueued))
				}
				if base.withScopeTxCalls.Load() != 0 {
					t.Fatalf("withScopeTxCalls = %d, want 0", base.withScopeTxCalls.Load())
				}
				wantScope := store.Scope{TenantID: tenantID, ReadOnly: true}
				var gotScope store.Scope
				if mode.usesBatch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					gotScope = base.batchScopes[0]
				} else {
					if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
						t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
					}
					gotScope = base.withScopeScopes[0]
				}
				if gotScope != wantScope {
					t.Fatalf("read scope = %+v, want %+v", gotScope, wantScope)
				}
				wantParams := []sqlc.ListEnabledAlertChannelsForEventParams{{TenantID: tenantID, Column2: payload.EventType}}
				if !reflect.DeepEqual(db.listEnabledParams, wantParams) {
					t.Fatalf("listEnabledParams = %+v, want %+v", db.listEnabledParams, wantParams)
				}
				results = append(results, snap{
					queries:   db.queries.Load(),
					inserts:   len(db.deliveries),
					enqueued:  len(q.enqueued),
					readScope: gotScope,
				})
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("multiple_channels_middle_fk_error_preserves_siblings", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		channels := []sqlc.AlertChannel{
			mustSealedEmailChannel(t, box, tenantID, "ach_a", "Channel A", true, []string{domain.AlertEventBudgetExceeded}, []string{"a@example.com"}),
			mustSealedEmailChannel(t, box, tenantID, "ach_b", "Channel B", true, []string{domain.AlertEventBudgetExceeded}, []string{"b@example.com"}),
			mustSealedEmailChannel(t, box, tenantID, "ach_c", "Channel C", true, nil, []string{"c@example.com"}),
		}
		fkErr := &pgconn.PgError{Code: "23503", Message: "insert or update on table alert_deliveries violates foreign key constraint"}

		type snap struct {
			insertedChannelIDs []string
			enqueuedChannelIDs []string
			enqueuedMeta       []string
			queries            int64
		}
		var results []snap
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{
					channels:              slices.Clone(channels),
					insertDeliveryErrByCh: map[string]error{"ach_b": fkErr},
				}
				st, base := mode.make(db)
				q := &alertFlowFakeQueue{}
				svc := NewAlertService(st, nil, box, nil, q, slog.New(slog.NewTextHandler(io.Discard, nil)))

				svc.emitAlertSync(context.Background(), tenantID, payload)

				// Read (1 or 3 RTTs) + Insert A (3 RTTs) + Insert B failed+rollback (3 RTTs) + Insert C (3 RTTs).
				wantRTTs := mode.wantReadRTTs + 3 + 3 + 3
				if base.rtts.Load() != wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
				}
				if db.queries.Load() != 4 {
					t.Fatalf("queries = %d, want 4 (1 read + 3 per-channel inserts)", db.queries.Load())
				}
				if mode.usesBatch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 3 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/3", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
				} else {
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 4 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 0/4", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
				}
				var insertedIDs []string
				for _, d := range db.deliveries {
					insertedIDs = append(insertedIDs, d.ChannelID)
					if d.Status != "pending" || d.EventType != payload.EventType {
						t.Fatalf("unexpected delivery row: %+v", d)
					}
				}
				var enqueuedIDs, enqueuedMeta []string
				for _, e := range q.enqueued {
					enqueuedIDs = append(enqueuedIDs, e.ChannelID)
					enqueuedMeta = append(enqueuedMeta, e.MetadataJSON)
				}
				wantIDs := []string{"ach_a", "ach_c"}
				if !reflect.DeepEqual(insertedIDs, wantIDs) {
					t.Fatalf("inserted channels = %v, want %v", insertedIDs, wantIDs)
				}
				if !reflect.DeepEqual(enqueuedIDs, wantIDs) {
					t.Fatalf("enqueued channels = %v, want %v", enqueuedIDs, wantIDs)
				}
				results = append(results, snap{
					insertedChannelIDs: insertedIDs,
					enqueuedChannelIDs: enqueuedIDs,
					enqueuedMeta:       enqueuedMeta,
					queries:            db.queries.Load(),
				})
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("enqueue_error_marks_enqueue_failed", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		channels := []sqlc.AlertChannel{
			mustSealedEmailChannel(t, box, tenantID, "ach_enq_fail", "Enqueue Fail", true, []string{domain.AlertEventBudgetExceeded}, []string{"a@example.com"}),
			mustSealedEmailChannel(t, box, tenantID, "ach_enq_ok", "Enqueue OK", true, []string{domain.AlertEventBudgetExceeded}, []string{"b@example.com"}),
		}
		type snap struct {
			statuses   []string
			errClasses []string
			enqueued   []string
		}
		var results []snap
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{channels: slices.Clone(channels)}
				st, _ := mode.make(db)
				q := &alertFlowFakeQueue{errByCh: map[string]error{"ach_enq_fail": errors.New("river unavailable")}}
				svc := NewAlertService(st, nil, box, nil, q, slog.New(slog.NewTextHandler(io.Discard, nil)))

				svc.emitAlertSync(context.Background(), tenantID, payload)

				if len(db.deliveries) != 2 {
					t.Fatalf("len(deliveries) = %d, want 2", len(db.deliveries))
				}
				if db.deliveries[0].Status != "failed" || db.deliveries[0].ErrorClass != "enqueue_failed" {
					t.Fatalf("first delivery = %+v, want failed/enqueue_failed", db.deliveries[0])
				}
				if db.deliveries[1].Status != "pending" || db.deliveries[1].ErrorClass != "" {
					t.Fatalf("second delivery = %+v, want pending/empty", db.deliveries[1])
				}
				if len(q.enqueued) != 1 || q.enqueued[0].ChannelID != "ach_enq_ok" {
					t.Fatalf("enqueued = %+v, want [ach_enq_ok]", q.enqueued)
				}
				results = append(results, snap{
					statuses:   []string{db.deliveries[0].Status, db.deliveries[1].Status},
					errClasses: []string{db.deliveries[0].ErrorClass, db.deliveries[1].ErrorClass},
					enqueued:   []string{q.enqueued[0].ChannelID},
				})
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("query_error_no_inserts", func(t *testing.T) {
		t.Parallel()
		var results []int64
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{listEnabledErr: errors.New("db unreachable")}
				st, base := mode.make(db)
				q := &alertFlowFakeQueue{}
				svc := NewAlertService(st, nil, nil, nil, q, slog.New(slog.NewTextHandler(io.Discard, nil)))

				svc.emitAlertSync(context.Background(), tenantID, payload)

				if db.queries.Load() != 1 {
					t.Fatalf("queries = %d, want 1", db.queries.Load())
				}
				if len(db.deliveries) != 0 || len(q.enqueued) != 0 {
					t.Fatalf("expected 0 deliveries/enqueues on read error, got %d/%d", len(db.deliveries), len(q.enqueued))
				}
				if mode.usesBatch && base.batchCalls.Load() != 1 {
					t.Fatalf("batchCalls = %d, want 1", base.batchCalls.Load())
				}
				results = append(results, db.queries.Load())
			})
		}
		if len(results) == 2 && results[0] != results[1] {
			t.Fatalf("batch vs fallback query count mismatch: %v", results)
		}
	})

	t.Run("nil_queue_async_direct_delivery", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		ch := mustSealedEmailChannel(t, box, tenantID, "ach_async", "Async Email", true, []string{domain.AlertEventBudgetExceeded}, []string{"ops@example.com"})

		var results []string
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				done := make(chan sqlc.UpdateAlertDeliveryResultParams, 1)
				db := &alertFlowFakeDB{
					channels: []sqlc.AlertChannel{ch},
					onUpdateDelivery: func(p sqlc.UpdateAlertDeliveryResultParams) {
						select {
						case done <- p:
						default:
						}
					},
				}
				st, _ := mode.make(db)
				mailer := &alertFlowFakeMailer{sentCh: make(chan notify.Message, 1)}
				svc := NewAlertService(st, nil, box, mailer, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

				svc.emitAlertSync(context.Background(), tenantID, payload)

				select {
				case msg := <-mailer.sentCh:
					if msg.To != "ops@example.com" {
						t.Fatalf("mail To = %q, want ops@example.com", msg.To)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("timed out waiting for async email delivery")
				}
				select {
				case upd := <-done:
					if upd.Status != "delivered" || upd.StatusCode != 200 {
						t.Fatalf("delivery update = %+v, want delivered/200", upd)
					}
					results = append(results, upd.Status)
				case <-time.After(3 * time.Second):
					t.Fatal("timed out waiting for delivery result update")
				}
			})
		}
		if len(results) == 2 && results[0] != results[1] {
			t.Fatalf("batch vs fallback async status mismatch: %v", results)
		}
	})
}

func TestAlertServiceDeliverAlertJob_ReadBatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID   = "tnt_deliver_job"
		deliveryID = "adl_deliver_1"
	)
	occurredAt := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)

	t.Run("missing_channel_no_rows_zero_decrypts", func(t *testing.T) {
		t.Parallel()
		var results []error
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{channels: nil}
				st, base := mode.make(db)
				// nil box guarantees any decrypt attempt would panic.
				svc := NewAlertService(st, nil, nil, nil, nil, nil)

				err := svc.DeliverAlertJob(context.Background(), tenantID, "ach_missing", deliveryID, domain.AlertEventBudgetExceeded, "critical", "Title", "Summary", "", occurredAt, 1)
				if err != nil {
					t.Fatalf("DeliverAlertJob(missing) = %v, want nil", err)
				}
				if base.rtts.Load() != mode.wantReadRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantReadRTTs)
				}
				if db.queries.Load() != 1 {
					t.Fatalf("queries = %d, want 1", db.queries.Load())
				}
				if len(db.deliveryUpdates) != 0 {
					t.Fatalf("expected 0 delivery updates, got %d", len(db.deliveryUpdates))
				}
				wantScope := store.Scope{TenantID: tenantID, ReadOnly: true}
				if mode.usesBatch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if base.batchScopes[0] != wantScope {
						t.Fatalf("batch scope = %+v, want %+v", base.batchScopes[0], wantScope)
					}
				} else {
					if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
						t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
					}
					if base.withScopeScopes[0] != wantScope {
						t.Fatalf("withScope scope = %+v, want %+v", base.withScopeScopes[0], wantScope)
					}
				}
				results = append(results, err)
			})
		}
		if len(results) == 2 && (results[0] != nil || results[1] != nil) {
			t.Fatalf("batch vs fallback mismatch: %v", results)
		}
	})

	t.Run("db_error_propagated_zero_decrypts", func(t *testing.T) {
		t.Parallel()
		dbErr := errors.New("get alert channel db timeout")
		var results []string
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{getChannelErr: dbErr}
				st, base := mode.make(db)
				// nil box guarantees any decrypt attempt would panic.
				svc := NewAlertService(st, nil, nil, nil, nil, nil)

				err := svc.DeliverAlertJob(context.Background(), tenantID, "ach_1", deliveryID, domain.AlertEventBudgetExceeded, "critical", "Title", "Summary", "", occurredAt, 1)
				if !errors.Is(err, dbErr) {
					t.Fatalf("expected errors.Is(err, dbErr), got %v", err)
				}
				if errors.Is(err, errAlertFlowBatchQueued) {
					t.Fatalf("internal batch sentinel leaked: %v", err)
				}
				if len(db.deliveryUpdates) != 0 {
					t.Fatalf("expected 0 delivery updates on DB error, got %d", len(db.deliveryUpdates))
				}
				if mode.usesBatch && base.batchCalls.Load() != 1 {
					t.Fatalf("batchCalls = %d, want 1", base.batchCalls.Load())
				}
				results = append(results, err.Error())
			})
		}
		if len(results) == 2 && results[0] != results[1] {
			t.Fatalf("batch vs fallback error mismatch: batch=%q fallback=%q", results[0], results[1])
		}
	})

	t.Run("corrupt_ciphertext_decrypt_failed_strictly_outside_batch", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		corruptCh := sqlc.AlertChannel{
			ID:          "ach_corrupt",
			TenantID:    tenantID,
			Name:        "Corrupt Cipher",
			ChannelType: domain.AlertChannelEmail,
			Enabled:     true,
			Events:      []string{domain.AlertEventBudgetExceeded},
			ConfigEnc:   []byte("not-valid-ciphertext"),
		}
		type snap struct {
			errMsg string
			update sqlc.UpdateAlertDeliveryResultParams
		}
		var results []snap
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				var (
					updateCount     atomic.Int64
					calledInBatch   atomic.Bool
					completedBefore atomic.Bool
				)
				var baseRef *alertFlowBaseStore
				db := &alertFlowFakeDB{
					channels: []sqlc.AlertChannel{corruptCh},
					onUpdateDelivery: func(sqlc.UpdateAlertDeliveryResultParams) {
						updateCount.Add(1)
						if baseRef.inBatch.Load() {
							calledInBatch.Store(true)
						}
						if baseRef.batchCompleted.Load() {
							completedBefore.Store(true)
						}
					},
				}
				st, base := mode.make(db)
				baseRef = base
				svc := NewAlertService(st, nil, box, nil, nil, nil)

				err := svc.DeliverAlertJob(context.Background(), tenantID, corruptCh.ID, deliveryID, domain.AlertEventBudgetExceeded, "critical", "Title", "Summary", "", occurredAt, 0)
				if !errors.Is(err, notify.ErrAlertPermanent) {
					t.Fatalf("expected notify.ErrAlertPermanent, got %v", err)
				}
				if !strings.Contains(err.Error(), "decrypt_failed") {
					t.Fatalf("expected decrypt_failed in error, got %v", err)
				}
				if updateCount.Load() != 1 {
					t.Fatalf("updateCount = %d, want 1 (decrypt must run strictly once outside capture/replay)", updateCount.Load())
				}
				if calledInBatch.Load() {
					t.Fatal("UpdateAlertDeliveryResult was called while inside WithScopeReadBatch")
				}
				if mode.usesBatch {
					if !completedBefore.Load() {
						t.Fatal("expected WithScopeReadBatch to complete before decrypt_failed result update")
					}
					if base.batchStepRuns.Load() != 2 {
						t.Fatalf("batchStepRuns = %d, want 2 (1 capture + 1 replay)", base.batchStepRuns.Load())
					}
				}
				if len(db.deliveryUpdates) != 1 {
					t.Fatalf("len(deliveryUpdates) = %d, want 1", len(db.deliveryUpdates))
				}
				got := db.deliveryUpdates[0]
				if got.Status != "failed" || got.ErrorClass != "decrypt_failed" || got.AttemptCount != 1 {
					t.Fatalf("delivery update = %+v, want failed/decrypt_failed/attempt=1", got)
				}
				results = append(results, snap{errMsg: err.Error(), update: got})
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("corrupt_json_decrypt_failed_strictly_outside_batch", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		badJSONEnc, err := box.Seal([]byte("{invalid-json"), alertChannelPurpose(tenantID, "ach_badjson"))
		if err != nil {
			t.Fatalf("box.Seal: %v", err)
		}
		ch := sqlc.AlertChannel{
			ID:          "ach_badjson",
			TenantID:    tenantID,
			Name:        "Bad JSON",
			ChannelType: domain.AlertChannelEmail,
			Enabled:     true,
			ConfigEnc:   badJSONEnc,
		}
		var results []sqlc.UpdateAlertDeliveryResultParams
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{channels: []sqlc.AlertChannel{ch}}
				st, base := mode.make(db)
				svc := NewAlertService(st, nil, box, nil, nil, nil)

				err := svc.DeliverAlertJob(context.Background(), tenantID, ch.ID, deliveryID, domain.AlertEventBudgetExceeded, "critical", "Title", "Summary", "", occurredAt, 3)
				if !errors.Is(err, notify.ErrAlertPermanent) {
					t.Fatalf("expected notify.ErrAlertPermanent, got %v", err)
				}
				if mode.usesBatch && base.inBatch.Load() {
					t.Fatal("inBatch should be false")
				}
				if len(db.deliveryUpdates) != 1 {
					t.Fatalf("len(deliveryUpdates) = %d, want 1", len(db.deliveryUpdates))
				}
				if db.deliveryUpdates[0].ErrorClass != "decrypt_failed" || db.deliveryUpdates[0].AttemptCount != 3 {
					t.Fatalf("delivery update = %+v, want decrypt_failed/attempt=3", db.deliveryUpdates[0])
				}
				results = append(results, db.deliveryUpdates[0])
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	for _, tc := range []struct {
		name           string
		enabled        bool
		events         []string
		wantErrClass   string
		eventToDeliver string
	}{
		{
			name:           "disabled_channel",
			enabled:        false,
			events:         []string{domain.AlertEventBudgetExceeded},
			wantErrClass:   "channel_disabled",
			eventToDeliver: domain.AlertEventBudgetExceeded,
		},
		{
			name:           "unsubscribed_event",
			enabled:        true,
			events:         []string{domain.AlertEventBudgetExceeded},
			wantErrClass:   "event_unsubscribed",
			eventToDeliver: domain.AlertEventProviderCooldown,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			box := mustAlertTestBox(t)
			ch := mustSealedEmailChannel(t, box, tenantID, "ach_"+tc.name, "Email", tc.enabled, tc.events, []string{"ops@example.com"})
			var results []sqlc.UpdateAlertDeliveryResultParams
			for _, mode := range alertFlowStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &alertFlowFakeDB{channels: []sqlc.AlertChannel{ch}}
					st, _ := mode.make(db)
					mailer := &alertFlowFakeMailer{}
					svc := NewAlertService(st, nil, box, mailer, nil, nil)

					err := svc.DeliverAlertJob(context.Background(), tenantID, ch.ID, deliveryID, tc.eventToDeliver, "warning", "Title", "Summary", "", occurredAt, 2)
					if err != nil {
						t.Fatalf("DeliverAlertJob = %v, want nil", err)
					}
					if len(mailer.sent) != 0 {
						t.Fatalf("expected 0 emails sent, got %d", len(mailer.sent))
					}
					if len(db.deliveryUpdates) != 1 {
						t.Fatalf("len(deliveryUpdates) = %d, want 1", len(db.deliveryUpdates))
					}
					upd := db.deliveryUpdates[0]
					if upd.Status != "failed" || upd.ErrorClass != tc.wantErrClass || upd.AttemptCount != 2 {
						t.Fatalf("delivery update = %+v, want failed/%s/attempt=2", upd, tc.wantErrClass)
					}
					results = append(results, upd)
				})
			}
			if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
				t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
			}
		})
	}

	t.Run("happy_path_email_delivery", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		ch := mustSealedEmailChannel(t, box, tenantID, "ach_happy", "On-Call Email", true, []string{domain.AlertEventBudgetExceeded}, []string{"oncall@example.com"})

		type snap struct {
			sentTo     string
			status     string
			statusCode int32
			errClass   string
			attempts   int32
			delivered  bool
		}
		var results []snap
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				var mailerInBatch atomic.Bool
				var mailerAfterBatch atomic.Bool
				db := &alertFlowFakeDB{channels: []sqlc.AlertChannel{ch}}
				st, base := mode.make(db)
				mailer := &alertFlowFakeMailer{
					onSend: func(notify.Message) {
						if base.inBatch.Load() {
							mailerInBatch.Store(true)
						}
						if base.batchCompleted.Load() {
							mailerAfterBatch.Store(true)
						}
					},
				}
				svc := NewAlertService(st, nil, box, mailer, nil, nil)

				err := svc.DeliverAlertJob(context.Background(), tenantID, ch.ID, deliveryID, domain.AlertEventBudgetExceeded, "critical", "Budget Cap", "Hit 100%", `{"provider_id":"prv_1"}`, occurredAt, 1)
				if err != nil {
					t.Fatalf("DeliverAlertJob = %v, want nil", err)
				}
				if mailerInBatch.Load() {
					t.Fatal("mailer.Send called while inside WithScopeReadBatch")
				}
				if mode.usesBatch && !mailerAfterBatch.Load() {
					t.Fatal("expected WithScopeReadBatch to complete before mailer.Send")
				}
				// Read (1 or 3 RTTs) + UpdateAlertDeliveryResult via WithScope (3 RTTs).
				if wantRTTs := mode.wantReadRTTs + 3; base.rtts.Load() != wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
				}
				if base.withScopeTxCalls.Load() != 0 {
					t.Fatalf("withScopeTxCalls = %d, want 0", base.withScopeTxCalls.Load())
				}
				if len(mailer.sent) != 1 || mailer.sent[0].To != "oncall@example.com" {
					t.Fatalf("sent = %+v, want 1 email to oncall@example.com", mailer.sent)
				}
				if len(db.deliveryUpdates) != 1 {
					t.Fatalf("len(deliveryUpdates) = %d, want 1", len(db.deliveryUpdates))
				}
				upd := db.deliveryUpdates[0]
				if upd.Status != "delivered" || upd.StatusCode != 200 || upd.ErrorClass != "" || !upd.DeliveredAt.Valid {
					t.Fatalf("delivery update = %+v, want delivered/200/valid DeliveredAt", upd)
				}
				results = append(results, snap{
					sentTo:     mailer.sent[0].To,
					status:     upd.Status,
					statusCode: upd.StatusCode,
					errClass:   upd.ErrorClass,
					attempts:   upd.AttemptCount,
					delivered:  upd.DeliveredAt.Valid,
				})
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})
}

func TestAlertServiceTestChannel_ReadBatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_test_channel"
		userID   = "usr_alert_admin"
	)
	fixedNow := time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC)

	t.Run("missing_channel_not_found", func(t *testing.T) {
		t.Parallel()
		var errMsgs []string
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{channels: nil}
				st, base := mode.make(db)
				// nil box proves 0 decrypt attempts on missing channel.
				svc := NewAlertService(st, audit.NewRecorder(alertFlowFixedClock{now: fixedNow}), nil, nil, nil, nil)

				got, err := svc.TestChannel(alertReadCtx(tenantID, userID, authz.TenantAdmin, false), "ach_missing")
				if err == nil {
					t.Fatalf("expected NotFound error, got %+v", got)
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("error code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
				}
				if !strings.HasPrefix(err.Error(), "test alert channel: ") {
					t.Fatalf("error %q missing prefix %q", err.Error(), "test alert channel: ")
				}
				if errors.Is(err, errAlertFlowBatchQueued) {
					t.Fatalf("internal batch sentinel leaked: %v", err)
				}
				if base.withScopeTxCalls.Load() != 0 {
					t.Fatalf("withScopeTxCalls = %d, want 0", base.withScopeTxCalls.Load())
				}
				if base.rtts.Load() != mode.wantReadRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantReadRTTs)
				}
				if len(db.deliveries) != 0 || len(db.audits) != 0 {
					t.Fatalf("expected 0 deliveries/audits, got %d/%d", len(db.deliveries), len(db.audits))
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback NotFound error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("db_error_wrapping", func(t *testing.T) {
		t.Parallel()
		dbErr := errors.New("get alert channel failed")
		var errMsgs []string
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{getChannelErr: dbErr}
				st, base := mode.make(db)
				svc := NewAlertService(st, audit.NewRecorder(alertFlowFixedClock{now: fixedNow}), nil, nil, nil, nil)

				_, err := svc.TestChannel(alertReadCtx(tenantID, userID, authz.TenantAdmin, false), "ach_1")
				if err == nil {
					t.Fatal("expected error")
				}
				if !errors.Is(err, dbErr) {
					t.Fatalf("expected errors.Is(err, dbErr), got %v", err)
				}
				if !strings.HasPrefix(err.Error(), "test alert channel: ") {
					t.Fatalf("error %q missing prefix %q", err.Error(), "test alert channel: ")
				}
				if base.withScopeTxCalls.Load() != 0 {
					t.Fatalf("withScopeTxCalls = %d, want 0", base.withScopeTxCalls.Load())
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback DB error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("decrypt_error_outside_batch", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		corruptCh := sqlc.AlertChannel{
			ID:          "ach_corrupt_test",
			TenantID:    tenantID,
			Name:        "Corrupt Test",
			ChannelType: domain.AlertChannelEmail,
			Enabled:     true,
			ConfigEnc:   []byte("bad-cipher"),
		}
		var errMsgs []string
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{channels: []sqlc.AlertChannel{corruptCh}}
				st, base := mode.make(db)
				svc := NewAlertService(st, audit.NewRecorder(alertFlowFixedClock{now: fixedNow}), box, nil, nil, nil)

				_, err := svc.TestChannel(alertReadCtx(tenantID, userID, authz.TenantAdmin, false), corruptCh.ID)
				if err == nil {
					t.Fatal("expected decrypt error")
				}
				if !errors.Is(err, secret.ErrDecrypt) {
					t.Fatalf("expected errors.Is(err, secret.ErrDecrypt), got %v", err)
				}
				wantPrefix := fmt.Sprintf("test alert channel: decrypt alert channel %s: ", corruptCh.ID)
				if !strings.HasPrefix(err.Error(), wantPrefix) {
					t.Fatalf("error %q missing prefix %q", err.Error(), wantPrefix)
				}
				if mode.usesBatch && !base.batchCompleted.Load() {
					t.Fatal("expected WithScopeReadBatch to finish before decrypt")
				}
				if len(db.deliveries) != 0 || len(db.audits) != 0 {
					t.Fatalf("expected 0 deliveries/audits on decrypt error, got %d/%d", len(db.deliveries), len(db.audits))
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback decrypt error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
		}
	})

	t.Run("happy_path_read_batch_and_with_scope_write_audit", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		ch := mustSealedEmailChannel(t, box, tenantID, "ach_test_ok", "Ops Email", true, []string{domain.AlertEventBudgetExceeded}, []string{"ops@example.com"})

		type snap struct {
			ok             bool
			statusCode     int
			errClass       string
			deliveryStatus string
			auditAction    string
			auditResource  string
		}
		var results []snap
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				var mailerInBatch atomic.Bool
				var mailerAfterBatch atomic.Bool
				db := &alertFlowFakeDB{channels: []sqlc.AlertChannel{ch}}
				st, base := mode.make(db)
				mailer := &alertFlowFakeMailer{
					onSend: func(notify.Message) {
						if base.inBatch.Load() {
							mailerInBatch.Store(true)
						}
						if base.batchCompleted.Load() {
							mailerAfterBatch.Store(true)
						}
					},
				}
				svc := NewAlertService(st, audit.NewRecorder(alertFlowFixedClock{now: fixedNow}), box, mailer, nil, nil)

				res, err := svc.TestChannel(alertReadCtx(tenantID, userID, authz.TenantAdmin, false), ch.ID)
				if err != nil {
					t.Fatalf("TestChannel: %v", err)
				}
				if !res.OK || res.StatusCode != 200 || res.ErrorClass != "" {
					t.Fatalf("TestChannel result = %+v, want OK/200/empty", res)
				}
				if mailerInBatch.Load() {
					t.Fatal("mailer.Send called while inside WithScopeReadBatch")
				}
				if mode.usesBatch && !mailerAfterBatch.Load() {
					t.Fatal("expected WithScopeReadBatch to complete before mailer.Send")
				}
				if base.withScopeTxCalls.Load() != 0 {
					t.Fatalf("withScopeTxCalls = %d, want 0 (TestChannel write must use WithScope)", base.withScopeTxCalls.Load())
				}
				// Read (1 or 3 RTTs) + Write+Audit via WithScope (1 begin+scope + 2 queries + 1 commit = 4 RTTs).
				if wantRTTs := mode.wantReadRTTs + 4; base.rtts.Load() != wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
				}
				wantReadScope := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}
				wantWriteScope := store.Scope{TenantID: tenantID, UserID: userID}
				if mode.usesBatch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 1 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/1", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if base.batchScopes[0] != wantReadScope {
						t.Fatalf("read scope = %+v, want %+v", base.batchScopes[0], wantReadScope)
					}
					if base.withScopeScopes[0] != wantWriteScope {
						t.Fatalf("write scope = %+v, want %+v", base.withScopeScopes[0], wantWriteScope)
					}
				} else {
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 2 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 0/2", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if base.withScopeScopes[0] != wantReadScope || base.withScopeScopes[1] != wantWriteScope {
						t.Fatalf("withScopeScopes = %+v, want [%+v %+v]", base.withScopeScopes, wantReadScope, wantWriteScope)
					}
				}
				if len(db.deliveries) != 1 || db.deliveries[0].Status != "delivered" || db.deliveries[0].EventType != domain.AlertEventTest {
					t.Fatalf("deliveries = %+v, want 1 delivered test delivery", db.deliveries)
				}
				if len(db.audits) != 1 || db.audits[0].Action != "testAlertChannel" || db.audits[0].ResourceID != ch.ID {
					t.Fatalf("audits = %+v, want 1 testAlertChannel audit for %s", db.audits, ch.ID)
				}
				results = append(results, snap{
					ok:             res.OK,
					statusCode:     res.StatusCode,
					errClass:       res.ErrorClass,
					deliveryStatus: db.deliveries[0].Status,
					auditAction:    db.audits[0].Action,
					auditResource:  db.audits[0].ResourceID,
				})
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("write_audit_atomicity_rollback", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		ch := mustSealedEmailChannel(t, box, tenantID, "ach_test_rb", "Ops Email", true, nil, []string{"ops@example.com"})
		auditErr := errors.New("audit insert failed")

		var errMsgs []string
		for _, mode := range alertFlowStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertFlowFakeDB{
					channels:       []sqlc.AlertChannel{ch},
					insertAuditErr: auditErr,
				}
				st, base := mode.make(db)
				mailer := &alertFlowFakeMailer{}
				svc := NewAlertService(st, audit.NewRecorder(alertFlowFixedClock{now: fixedNow}), box, mailer, nil, nil)

				_, err := svc.TestChannel(alertReadCtx(tenantID, userID, authz.TenantAdmin, false), ch.ID)
				if !errors.Is(err, auditErr) {
					t.Fatalf("expected errors.Is(err, auditErr), got %v", err)
				}
				if !strings.HasPrefix(err.Error(), fmt.Sprintf("record alert channel test %s: ", ch.ID)) {
					t.Fatalf("unexpected error wrap: %v", err)
				}
				if base.withScopeTxCalls.Load() != 0 {
					t.Fatalf("withScopeTxCalls = %d, want 0", base.withScopeTxCalls.Load())
				}
				// Transaction rolled back: neither delivery nor audit persisted.
				if len(db.deliveries) != 0 || len(db.audits) != 0 {
					t.Fatalf("expected rollback with 0 deliveries/audits, got %d/%d", len(db.deliveries), len(db.audits))
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback rollback error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
		}
	})
}

func TestAlertServiceChannelWriteMethods_UseWithScopeAndAtomicity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_alert_writes"
		userID   = "usr_alert_admin"
	)
	fixedNow := time.Date(2026, 12, 27, 4, 0, 0, 0, time.UTC)
	ctx := alertReadCtx(tenantID, userID, authz.TenantAdmin, false)

	t.Run("CreateChannel_uses_WithScope_and_audits_atomically", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		db := &alertFlowFakeDB{}
		st := &alertFlowBatchStore{alertFlowBaseStore: alertFlowBaseStore{db: db}}
		svc := NewAlertService(st, audit.NewRecorder(alertFlowFixedClock{now: fixedNow}), box, nil, nil, nil)

		name := "Primary Email"
		enabled := true
		events := []string{domain.AlertEventBudgetExceeded}
		got, err := svc.CreateChannel(ctx, AlertChannelInput{
			Name:        &name,
			ChannelType: domain.AlertChannelEmail,
			Enabled:     &enabled,
			Events:      &events,
			Config:      &domain.AlertChannelConfig{Recipients: []string{"alerts@example.com"}},
		})
		if err != nil {
			t.Fatalf("CreateChannel: %v", err)
		}
		if st.withScopeCalls.Load() != 1 || st.withScopeTxCalls.Load() != 0 || st.batchCalls.Load() != 0 {
			t.Fatalf("calls: withScope=%d withScopeTx=%d batch=%d, want 1/0/0",
				st.withScopeCalls.Load(), st.withScopeTxCalls.Load(), st.batchCalls.Load())
		}
		// 1 begin+scope + 2 queries (CreateAlertChannel + InsertAuditLog) + 1 commit = 4 RTTs.
		if st.rtts.Load() != 4 {
			t.Fatalf("rtts = %d, want 4", st.rtts.Load())
		}
		if len(db.channels) != 1 || db.channels[0].ID != got.ID {
			t.Fatalf("persisted channels = %+v, want ID=%s", db.channels, got.ID)
		}
		if len(db.audits) != 1 || db.audits[0].Action != "createAlertChannel" || db.audits[0].ResourceID != got.ID {
			t.Fatalf("audits = %+v, want createAlertChannel for %s", db.audits, got.ID)
		}

		// Duplicate name -> Conflict error, no extra channel or audit.
		_, err = svc.CreateChannel(ctx, AlertChannelInput{
			Name:        &name,
			ChannelType: domain.AlertChannelEmail,
			Enabled:     &enabled,
			Events:      &events,
			Config:      &domain.AlertChannelConfig{Recipients: []string{"alerts@example.com"}},
		})
		if errs.From(err).Code != errs.CodeConflict {
			t.Fatalf("duplicate CreateChannel error code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeConflict, err)
		}
		if len(db.channels) != 1 || len(db.audits) != 1 {
			t.Fatalf("duplicate should not persist channel or audit: channels=%d audits=%d", len(db.channels), len(db.audits))
		}

		// Audit failure rolls back channel creation atomically.
		auditErr := errors.New("audit write failure")
		db.insertAuditErr = auditErr
		name2 := "Rolled Back Channel"
		_, err = svc.CreateChannel(ctx, AlertChannelInput{
			Name:        &name2,
			ChannelType: domain.AlertChannelEmail,
			Enabled:     &enabled,
			Events:      &events,
			Config:      &domain.AlertChannelConfig{Recipients: []string{"rb@example.com"}},
		})
		if !errors.Is(err, auditErr) {
			t.Fatalf("expected auditErr, got %v", err)
		}
		if st.withScopeTxCalls.Load() != 0 {
			t.Fatalf("withScopeTxCalls = %d, want 0", st.withScopeTxCalls.Load())
		}
		if len(db.channels) != 1 {
			t.Fatalf("expected rollback on audit error, channels=%d want 1", len(db.channels))
		}
	})

	t.Run("UpdateChannel_uses_WithScope_and_audits_atomically", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		orig := mustSealedEmailChannel(t, box, tenantID, "ach_upd_1", "Original Name", true, []string{domain.AlertEventBudgetExceeded}, []string{"old@example.com"})
		db := &alertFlowFakeDB{channels: []sqlc.AlertChannel{orig}}
		st := &alertFlowBatchStore{alertFlowBaseStore: alertFlowBaseStore{db: db}}
		svc := NewAlertService(st, audit.NewRecorder(alertFlowFixedClock{now: fixedNow}), box, nil, nil, nil)

		newName := "Updated Name"
		newEnabled := false
		got, err := svc.UpdateChannel(ctx, orig.ID, AlertChannelInput{
			Name:    &newName,
			Enabled: &newEnabled,
			Config:  &domain.AlertChannelConfig{Recipients: []string{"new@example.com"}},
		})
		if err != nil {
			t.Fatalf("UpdateChannel: %v", err)
		}
		if st.withScopeCalls.Load() != 1 || st.withScopeTxCalls.Load() != 0 || st.batchCalls.Load() != 0 {
			t.Fatalf("calls: withScope=%d withScopeTx=%d batch=%d, want 1/0/0",
				st.withScopeCalls.Load(), st.withScopeTxCalls.Load(), st.batchCalls.Load())
		}
		// 1 begin+scope + 3 queries (GetAlertChannel + UpdateAlertChannel + InsertAuditLog) + 1 commit = 5 RTTs.
		if st.rtts.Load() != 5 {
			t.Fatalf("rtts = %d, want 5", st.rtts.Load())
		}
		if got.Name != newName || got.Enabled != newEnabled || !reflect.DeepEqual(got.Recipients, []string{"new@example.com"}) {
			t.Fatalf("updated view = %+v", got)
		}
		if len(db.audits) != 1 || db.audits[0].Action != "updateAlertChannel" || db.audits[0].ResourceID != orig.ID {
			t.Fatalf("audits = %+v, want updateAlertChannel", db.audits)
		}

		// Missing channel -> NotFound.
		_, err = svc.UpdateChannel(ctx, "ach_missing", AlertChannelInput{Name: &newName})
		if errs.From(err).Code != errs.CodeNotFound {
			t.Fatalf("missing UpdateChannel code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
		}

		// Audit failure rolls back update atomically.
		auditErr := errors.New("audit update failure")
		db.insertAuditErr = auditErr
		rollbackName := "Should Not Persist"
		_, err = svc.UpdateChannel(ctx, orig.ID, AlertChannelInput{Name: &rollbackName})
		if !errors.Is(err, auditErr) {
			t.Fatalf("expected auditErr, got %v", err)
		}
		if st.withScopeTxCalls.Load() != 0 {
			t.Fatalf("withScopeTxCalls = %d, want 0", st.withScopeTxCalls.Load())
		}
		if db.channels[0].Name != newName {
			t.Fatalf("channel name = %q after rollback, want %q", db.channels[0].Name, newName)
		}
	})

	t.Run("DeleteChannel_uses_WithScope_and_audits_atomically", func(t *testing.T) {
		t.Parallel()
		box := mustAlertTestBox(t)
		orig := mustSealedEmailChannel(t, box, tenantID, "ach_del_1", "Delete Me", true, nil, []string{"ops@example.com"})

		// Audit failure rolls back deletion atomically.
		auditErr := errors.New("audit delete failure")
		db := &alertFlowFakeDB{
			channels:       []sqlc.AlertChannel{orig},
			insertAuditErr: auditErr,
		}
		st := &alertFlowBatchStore{alertFlowBaseStore: alertFlowBaseStore{db: db}}
		svc := NewAlertService(st, audit.NewRecorder(alertFlowFixedClock{now: fixedNow}), box, nil, nil, nil)

		err := svc.DeleteChannel(ctx, orig.ID)
		if !errors.Is(err, auditErr) {
			t.Fatalf("expected auditErr, got %v", err)
		}
		if st.withScopeCalls.Load() != 1 || st.withScopeTxCalls.Load() != 0 {
			t.Fatalf("calls: withScope=%d withScopeTx=%d, want 1/0", st.withScopeCalls.Load(), st.withScopeTxCalls.Load())
		}
		if len(db.channels) != 1 {
			t.Fatalf("expected rollback on audit failure, channels=%d want 1", len(db.channels))
		}

		// Succeeding delete uses WithScope (5 RTTs) and records deleteAlertChannel audit.
		db.insertAuditErr = nil
		st.rtts.Store(0)
		if err := svc.DeleteChannel(ctx, orig.ID); err != nil {
			t.Fatalf("DeleteChannel: %v", err)
		}
		if st.withScopeTxCalls.Load() != 0 {
			t.Fatalf("withScopeTxCalls = %d, want 0", st.withScopeTxCalls.Load())
		}
		// 1 begin+scope + 3 queries (GetAlertChannel + DeleteAlertChannel + InsertAuditLog) + 1 commit = 5 RTTs.
		if st.rtts.Load() != 5 {
			t.Fatalf("rtts = %d, want 5", st.rtts.Load())
		}
		if len(db.channels) != 0 {
			t.Fatalf("expected channel deleted, remaining=%d", len(db.channels))
		}
		if len(db.audits) != 1 || db.audits[0].Action != "deleteAlertChannel" || db.audits[0].ResourceID != orig.ID {
			t.Fatalf("audits = %+v, want deleteAlertChannel", db.audits)
		}

		// Second delete -> NotFound.
		if err := svc.DeleteChannel(ctx, orig.ID); errs.From(err).Code != errs.CodeNotFound {
			t.Fatalf("second DeleteChannel code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
		}
	})
}

func BenchmarkAlertEmitSync_ZeroChannels(b *testing.B) {
	const (
		tenantID = "tnt_bench_emit"
		rttDelay = 5 * time.Millisecond
	)
	payload := notify.AlertPayload{
		EventType:  domain.AlertEventBudgetExceeded,
		Severity:   "critical",
		Title:      "Budget exceeded",
		Summary:    "Monthly cap exceeded.",
		OccurredAt: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
	}
	ctx := context.Background()

	b.Run("5msRTT", func(b *testing.B) {
		b.Run("Before_WithScope_3RTTs", func(b *testing.B) {
			db := &alertFlowFakeDB{skipHistory: true}
			st := &alertFlowFallbackStore{
				alertFlowBaseStore: alertFlowBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewAlertService(st, nil, nil, nil, nil, nil)

			b.ResetTimer()
			for range b.N {
				svc.emitAlertSync(ctx, tenantID, payload)
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := &alertFlowFakeDB{skipHistory: true}
			st := &alertFlowBatchStore{
				alertFlowBaseStore: alertFlowBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewAlertService(st, nil, nil, nil, nil, nil)

			b.ResetTimer()
			for range b.N {
				svc.emitAlertSync(ctx, tenantID, payload)
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}

func BenchmarkAlertDeliverJob_Read(b *testing.B) {
	const (
		tenantID = "tnt_bench_deliver"
		rttDelay = 5 * time.Millisecond
	)
	occurredAt := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()

	b.Run("5msRTT", func(b *testing.B) {
		b.Run("Before_WithScope_3RTTs", func(b *testing.B) {
			db := &alertFlowFakeDB{skipHistory: true}
			st := &alertFlowFallbackStore{
				alertFlowBaseStore: alertFlowBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewAlertService(st, nil, nil, nil, nil, nil)

			b.ResetTimer()
			for range b.N {
				if err := svc.DeliverAlertJob(ctx, tenantID, "ach_missing", "adl_1", domain.AlertEventBudgetExceeded, "critical", "Title", "Summary", "", occurredAt, 1); err != nil {
					b.Fatalf("DeliverAlertJob: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := &alertFlowFakeDB{skipHistory: true}
			st := &alertFlowBatchStore{
				alertFlowBaseStore: alertFlowBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewAlertService(st, nil, nil, nil, nil, nil)

			b.ResetTimer()
			for range b.N {
				if err := svc.DeliverAlertJob(ctx, tenantID, "ach_missing", "adl_1", domain.AlertEventBudgetExceeded, "critical", "Title", "Summary", "", occurredAt, 1); err != nil {
					b.Fatalf("DeliverAlertJob: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}

func BenchmarkAlertTestChannel_ReadAndWrite(b *testing.B) {
	const (
		tenantID = "tnt_bench_test_ch"
		userID   = "usr_bench_admin"
		rttDelay = 5 * time.Millisecond
	)
	box := mustAlertTestBox(b)
	ch := mustSealedEmailChannel(b, box, tenantID, "ach_bench_1", "Bench Email", true, []string{domain.AlertEventBudgetExceeded}, []string{"bench@example.com"})
	ctx := alertReadCtx(tenantID, userID, authz.TenantAdmin, false)
	rec := audit.NewRecorder(alertFlowFixedClock{now: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)})

	b.Run("5msRTT", func(b *testing.B) {
		b.Run("Before_WithScopeRead_WithScopeTxWrite_8RTTs", func(b *testing.B) {
			db := &alertFlowFakeDB{channels: []sqlc.AlertChannel{ch}, skipHistory: true}
			st := &alertFlowFallbackStore{
				alertFlowBaseStore: alertFlowBaseStore{
					db:            db,
					rttDelay:      rttDelay,
					extraWriteRTT: 1, // simulates legacy WithScopeTx unbatched BeginTx + set_config (+1 RTT)
					skipHistory:   true,
				},
			}
			mailer := &alertFlowFakeMailer{skipLog: true}
			svc := NewAlertService(st, rec, box, mailer, nil, nil)

			b.ResetTimer()
			for range b.N {
				svc.testMu.Lock()
				clear(svc.testHits)
				svc.testMu.Unlock()
				res, err := svc.TestChannel(ctx, ch.ID)
				if err != nil || !res.OK {
					b.Fatalf("TestChannel: res=%+v err=%v", res, err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_WithScopeWrite_5RTTs", func(b *testing.B) {
			db := &alertFlowFakeDB{channels: []sqlc.AlertChannel{ch}, skipHistory: true}
			st := &alertFlowBatchStore{
				alertFlowBaseStore: alertFlowBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			mailer := &alertFlowFakeMailer{skipLog: true}
			svc := NewAlertService(st, rec, box, mailer, nil, nil)

			b.ResetTimer()
			for range b.N {
				svc.testMu.Lock()
				clear(svc.testHits)
				svc.testMu.Unlock()
				res, err := svc.TestChannel(ctx, ch.ID)
				if err != nil || !res.OK {
					b.Fatalf("TestChannel: res=%+v err=%v", res, err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}
