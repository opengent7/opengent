package service

import (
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

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errAlertReadBatchQueued = errors.New("test: sqlc query queued into alert read batch")

type alertReadCapturedQuery struct {
	sql  string
	args []any
}

type alertReadCaptureDBTX struct {
	queries []alertReadCapturedQuery
}

func (c *alertReadCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, alertReadCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errAlertReadBatchQueued
}

func (c *alertReadCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, alertReadCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errAlertReadBatchQueued
}

func (c *alertReadCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, alertReadCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return alertReadCaptureRow{}
}

type alertReadCaptureRow struct{}

func (alertReadCaptureRow) Scan(_ ...any) error { return errAlertReadBatchQueued }

type alertReadErrorRow struct{ err error }

func (r alertReadErrorRow) Scan(_ ...any) error { return r.err }

type alertReadReplayDBTX struct {
	db       *alertReadFakeDB
	captured []alertReadCapturedQuery
	used     int
}

func (r *alertReadReplayDBTX) nextCaptured() (alertReadCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return alertReadCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *alertReadReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *alertReadReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *alertReadReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return alertReadErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type alertReadCountingDBTX struct {
	db     *alertReadFakeDB
	onCall func()
}

func (c *alertReadCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *alertReadCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *alertReadCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

func scanAlertChannel(row sqlc.AlertChannel, dest []any) error {
	if len(dest) != 11 {
		return fmt.Errorf("alert channel row: got %d scan dests, want 11", len(dest))
	}
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Name
	*dest[3].(*string) = row.ChannelType
	*dest[4].(*bool) = row.Enabled
	if row.Events != nil {
		*dest[5].(*[]string) = slices.Clone(row.Events)
	} else {
		*dest[5].(*[]string) = nil
	}
	if row.ConfigEnc != nil {
		*dest[6].(*[]byte) = append([]byte(nil), row.ConfigEnc...)
	} else {
		*dest[6].(*[]byte) = nil
	}
	if row.ConfigMeta != nil {
		*dest[7].(*[]byte) = append([]byte(nil), row.ConfigMeta...)
	} else {
		*dest[7].(*[]byte) = nil
	}
	*dest[8].(*string) = row.CreatedBy
	*dest[9].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[10].(*pgtype.Timestamptz) = row.UpdatedAt
	return nil
}

type alertChannelRow struct {
	row     sqlc.AlertChannel
	scanErr error
}

func (r alertChannelRow) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanAlertChannel(r.row, dest)
}

type alertChannelRows struct {
	rows    []sqlc.AlertChannel
	idx     int
	rowsErr error
	scanErr error
}

func (*alertChannelRows) Close()                                       {}
func (r *alertChannelRows) Err() error                                 { return r.rowsErr }
func (*alertChannelRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*alertChannelRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*alertChannelRows) RawValues() [][]byte                          { return nil }
func (*alertChannelRows) Conn() *pgx.Conn                              { return nil }
func (*alertChannelRows) TypeMap() *pgtype.Map                         { return nil }
func (*alertChannelRows) Values() ([]any, error)                       { return nil, nil }
func (r *alertChannelRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *alertChannelRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanAlertChannel(r.rows[r.idx-1], dest)
}

func scanAlertChannelListRow(row sqlc.ListAlertChannelsRow, dest []any) error {
	if len(dest) != 10 {
		return fmt.Errorf("alert channel list row: got %d scan dests, want 10", len(dest))
	}
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Name
	*dest[3].(*string) = row.ChannelType
	*dest[4].(*bool) = row.Enabled
	if row.Events != nil {
		*dest[5].(*[]string) = slices.Clone(row.Events)
	} else {
		*dest[5].(*[]string) = nil
	}
	if row.ConfigMeta != nil {
		*dest[6].(*[]byte) = append([]byte(nil), row.ConfigMeta...)
	} else {
		*dest[6].(*[]byte) = nil
	}
	*dest[7].(*string) = row.CreatedBy
	*dest[8].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[9].(*pgtype.Timestamptz) = row.UpdatedAt
	return nil
}

type alertChannelListRows struct {
	rows    []sqlc.ListAlertChannelsRow
	idx     int
	rowsErr error
	scanErr error
}

func (*alertChannelListRows) Close()                                       {}
func (r *alertChannelListRows) Err() error                                 { return r.rowsErr }
func (*alertChannelListRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*alertChannelListRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*alertChannelListRows) RawValues() [][]byte                          { return nil }
func (*alertChannelListRows) Conn() *pgx.Conn                              { return nil }
func (*alertChannelListRows) TypeMap() *pgtype.Map                         { return nil }
func (*alertChannelListRows) Values() ([]any, error)                       { return nil, nil }
func (r *alertChannelListRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *alertChannelListRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanAlertChannelListRow(r.rows[r.idx-1], dest)
}

type alertDeliveryRows struct {
	rows    []sqlc.AlertDelivery
	idx     int
	rowsErr error
	scanErr error
}

func (*alertDeliveryRows) Close()                                       {}
func (r *alertDeliveryRows) Err() error                                 { return r.rowsErr }
func (*alertDeliveryRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*alertDeliveryRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*alertDeliveryRows) RawValues() [][]byte                          { return nil }
func (*alertDeliveryRows) Conn() *pgx.Conn                              { return nil }
func (*alertDeliveryRows) TypeMap() *pgtype.Map                         { return nil }
func (*alertDeliveryRows) Values() ([]any, error)                       { return nil, nil }
func (r *alertDeliveryRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *alertDeliveryRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if len(dest) != 10 {
		return fmt.Errorf("alert delivery row: got %d scan dests, want 10", len(dest))
	}
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.ChannelID
	*dest[3].(*string) = row.EventType
	*dest[4].(*string) = row.Status
	*dest[5].(*int32) = row.StatusCode
	*dest[6].(*string) = row.ErrorClass
	*dest[7].(*int32) = row.AttemptCount
	*dest[8].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[9].(*pgtype.Timestamptz) = row.DeliveredAt
	return nil
}

type alertReadFakeDB struct {
	mu sync.Mutex

	channels   []sqlc.AlertChannel
	deliveries []sqlc.AlertDelivery

	listChannelsErr   error
	getChannelErr     error
	listDeliveriesErr error
	rowsErr           error
	scanErr           error
	skipHistory       bool

	queries            atomic.Int64
	listChannelTenants []string
	getChannelParams   []sqlc.GetAlertChannelParams
	listDeliveryParams []sqlc.ListAlertDeliveriesParams
}

func (db *alertReadFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	return pgconn.CommandTag{}, errors.New("unexpected Exec in alert read test")
}

func (db *alertReadFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: ListAlertChannels :many"):
		if len(args) != 1 {
			return nil, fmt.Errorf("ListAlertChannels: got %d args, want 1", len(args))
		}
		tenantID := args[0].(string)
		if !db.skipHistory {
			db.mu.Lock()
			db.listChannelTenants = append(db.listChannelTenants, tenantID)
			db.mu.Unlock()
		}
		if db.listChannelsErr != nil {
			return nil, db.listChannelsErr
		}
		filtered := make([]sqlc.ListAlertChannelsRow, 0, len(db.channels))
		for _, ch := range db.channels {
			if ch.TenantID == tenantID {
				filtered = append(filtered, sqlc.ListAlertChannelsRow{
					ID:          ch.ID,
					TenantID:    ch.TenantID,
					Name:        ch.Name,
					ChannelType: ch.ChannelType,
					Enabled:     ch.Enabled,
					Events:      ch.Events,
					ConfigMeta:  ch.ConfigMeta,
					CreatedBy:   ch.CreatedBy,
					CreatedAt:   ch.CreatedAt,
					UpdatedAt:   ch.UpdatedAt,
				})
			}
		}
		return &alertChannelListRows{
			rows:    filtered,
			rowsErr: db.rowsErr,
			scanErr: db.scanErr,
		}, nil

	case strings.Contains(query, "-- name: ListAlertDeliveries :many"):
		if len(args) != 3 {
			return nil, fmt.Errorf("ListAlertDeliveries: got %d args, want 3", len(args))
		}
		params := sqlc.ListAlertDeliveriesParams{
			TenantID:  args[0].(string),
			Limit:     args[1].(int32),
			ChannelID: args[2].(pgtype.Text),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.listDeliveryParams = append(db.listDeliveryParams, params)
			db.mu.Unlock()
		}
		if db.listDeliveriesErr != nil {
			return nil, db.listDeliveriesErr
		}
		filtered := make([]sqlc.AlertDelivery, 0, len(db.deliveries))
		for _, d := range db.deliveries {
			if d.TenantID != params.TenantID {
				continue
			}
			if params.ChannelID.Valid && d.ChannelID != params.ChannelID.String {
				continue
			}
			filtered = append(filtered, d)
			if int32(len(filtered)) >= params.Limit { //nolint:gosec // test fixture size is small
				break
			}
		}
		return &alertDeliveryRows{
			rows:    filtered,
			rowsErr: db.rowsErr,
			scanErr: db.scanErr,
		}, nil

	default:
		return nil, fmt.Errorf("unexpected query: %s", query)
	}
}

func (db *alertReadFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return alertReadErrorRow{err: err}
	}
	db.queries.Add(1)
	if strings.Contains(query, "-- name: GetAlertChannel :one") {
		if len(args) != 2 {
			return alertReadErrorRow{err: fmt.Errorf("GetAlertChannel: got %d args, want 2", len(args))}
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
			return alertReadErrorRow{err: db.getChannelErr}
		}
		for _, ch := range db.channels {
			if ch.TenantID == params.TenantID && ch.ID == params.ID {
				return alertChannelRow{row: ch, scanErr: db.scanErr}
			}
		}
		return alertReadErrorRow{err: pgx.ErrNoRows}
	}
	return alertReadErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
}

type alertReadBaseStore struct {
	db          *alertReadFakeDB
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

func (s *alertReadBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *alertReadBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *alertReadBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *alertReadBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&alertReadCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *alertReadBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	return fn(sqlc.New(s.db), nil)
}

type alertReadFallbackStore struct {
	alertReadBaseStore
}

type alertReadBatchStore struct {
	alertReadBaseStore
}

func (s *alertReadBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &alertReadCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errAlertReadBatchQueued) {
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

	repDB := &alertReadReplayDBTX{db: s.db, captured: capDB.queries}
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

type alertReadStoreMode struct {
	name      string
	usesBatch bool
	wantRTTs  int64
	make      func(db *alertReadFakeDB) (Store, *alertReadBaseStore)
}

func alertReadStoreModes() []alertReadStoreMode {
	return []alertReadStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			wantRTTs:  1,
			make: func(db *alertReadFakeDB) (Store, *alertReadBaseStore) {
				st := &alertReadBatchStore{alertReadBaseStore: alertReadBaseStore{db: db}}
				return st, &st.alertReadBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			wantRTTs:  3,
			make: func(db *alertReadFakeDB) (Store, *alertReadBaseStore) {
				st := &alertReadFallbackStore{alertReadBaseStore: alertReadBaseStore{db: db}}
				return st, &st.alertReadBaseStore
			},
		},
	}
}

func alertReadCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     "active",
		Role:       role,
		SuperAdmin: superAdmin,
	})
}

func assertAlertReadScope(t *testing.T, base *alertReadBaseStore, mode alertReadStoreMode, wantTenantID, wantUserID string) {
	t.Helper()
	wantScope := store.Scope{TenantID: wantTenantID, UserID: wantUserID, ReadOnly: true}
	if mode.usesBatch {
		if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
			t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
		}
		if len(base.batchScopes) != 1 {
			t.Fatalf("len(batchScopes)=%d, want 1", len(base.batchScopes))
		}
		if got := base.batchScopes[0]; got != wantScope {
			t.Fatalf("batch scope = %+v, want %+v", got, wantScope)
		}
		if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 1 {
			t.Fatalf("batchStepCounts = %v, want [1]", base.batchStepCounts)
		}
		return
	}
	if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
		t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
	}
	if len(base.withScopeScopes) != 1 {
		t.Fatalf("len(withScopeScopes)=%d, want 1", len(base.withScopeScopes))
	}
	if got := base.withScopeScopes[0]; got != wantScope {
		t.Fatalf("withScope scope = %+v, want %+v", got, wantScope)
	}
}

func mustAlertChannelMetaJSON(t testing.TB, meta domain.AlertChannelMeta) []byte {
	t.Helper()
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal alert channel meta: %v", err)
	}
	return raw
}

func sampleAlertChannels(t testing.TB, tenantID string) []sqlc.AlertChannel {
	t.Helper()
	loc := time.FixedZone("UTC+8", 8*3600)
	t1 := time.Date(2026, 12, 26, 18, 0, 0, 0, loc)
	t2 := time.Date(2026, 12, 26, 19, 30, 0, 0, loc)
	return []sqlc.AlertChannel{
		{
			ID:          "ach_webhook_1",
			TenantID:    tenantID,
			Name:        "Ops Webhook",
			ChannelType: domain.AlertChannelWebhook,
			Enabled:     true,
			Events:      []string{"budget.exceeded", "provider.unhealthy"},
			ConfigEnc:   []byte("opaque-ciphertext-never-decrypted"),
			ConfigMeta: mustAlertChannelMetaJSON(t, domain.AlertChannelMeta{
				URLHost:     "hooks.example.com",
				HasSecret:   true,
				HeaderNames: []string{"X-Env", "X-Team"},
			}),
			CreatedBy: "usr_creator_1",
			CreatedAt: pgtype.Timestamptz{Time: t1, Valid: true},
			UpdatedAt: pgtype.Timestamptz{Time: t2, Valid: true},
		},
		{
			ID:          "ach_email_2",
			TenantID:    tenantID,
			Name:        "On-Call Email",
			ChannelType: domain.AlertChannelEmail,
			Enabled:     false,
			Events:      nil,
			ConfigEnc:   []byte("opaque-ciphertext-email"),
			ConfigMeta: mustAlertChannelMetaJSON(t, domain.AlertChannelMeta{
				Recipients: []string{"oncall@example.com", "sec@example.com"},
			}),
			CreatedBy: "usr_creator_2",
			CreatedAt: pgtype.Timestamptz{Time: t1.Add(-time.Hour), Valid: true},
			UpdatedAt: pgtype.Timestamptz{Time: t1.Add(-30 * time.Minute), Valid: true},
		},
		{
			ID:          "ach_other_tenant",
			TenantID:    "tnt_other",
			Name:        "Other Tenant Channel",
			ChannelType: domain.AlertChannelWebhook,
			Enabled:     true,
			Events:      []string{"budget.exceeded"},
			ConfigEnc:   []byte("other-tenant-secret"),
			ConfigMeta:  mustAlertChannelMetaJSON(t, domain.AlertChannelMeta{URLHost: "other.example.com"}),
			CreatedBy:   "usr_other",
			CreatedAt:   pgtype.Timestamptz{Time: t1, Valid: true},
			UpdatedAt:   pgtype.Timestamptz{Time: t1, Valid: true},
		},
	}
}

func sampleAlertDeliveries(tenantID string) []sqlc.AlertDelivery {
	loc := time.FixedZone("UTC+8", 8*3600)
	t1 := time.Date(2026, 12, 26, 20, 0, 0, 0, loc)
	t2 := time.Date(2026, 12, 26, 20, 0, 2, 0, loc)
	return []sqlc.AlertDelivery{
		{
			ID:           "adl_1",
			TenantID:     tenantID,
			ChannelID:    "ach_webhook_1",
			EventType:    "budget.exceeded",
			Status:       "delivered",
			StatusCode:   200,
			ErrorClass:   "",
			AttemptCount: 1,
			CreatedAt:    pgtype.Timestamptz{Time: t1, Valid: true},
			DeliveredAt:  pgtype.Timestamptz{Time: t2, Valid: true},
		},
		{
			ID:           "adl_2",
			TenantID:     tenantID,
			ChannelID:    "ach_email_2",
			EventType:    "provider.unhealthy",
			Status:       "failed",
			StatusCode:   502,
			ErrorClass:   "upstream_5xx",
			AttemptCount: 3,
			CreatedAt:    pgtype.Timestamptz{Time: t1.Add(-10 * time.Minute), Valid: true},
			DeliveredAt:  pgtype.Timestamptz{},
		},
		{
			ID:           "adl_other",
			TenantID:     "tnt_other",
			ChannelID:    "ach_other_tenant",
			EventType:    "budget.exceeded",
			Status:       "delivered",
			StatusCode:   200,
			AttemptCount: 1,
			CreatedAt:    pgtype.Timestamptz{Time: t1, Valid: true},
			DeliveredAt:  pgtype.Timestamptz{Time: t2, Valid: true},
		},
	}
}

func TestAlertServiceListChannels_ReadBatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_alert_list"
		userID   = "usr_alert_admin"
	)
	channels := sampleAlertChannels(t, tenantID)
	want := []AlertChannelView{
		{
			ID:          "ach_webhook_1",
			Name:        "Ops Webhook",
			ChannelType: domain.AlertChannelWebhook,
			Enabled:     true,
			Events:      []string{"budget.exceeded", "provider.unhealthy"},
			URLHost:     "hooks.example.com",
			HasSecret:   true,
			HeaderNames: []string{"X-Env", "X-Team"},
			Recipients:  []string{},
			CreatedBy:   "usr_creator_1",
			CreatedAt:   channels[0].CreatedAt.Time.UTC(),
			UpdatedAt:   channels[0].UpdatedAt.Time.UTC(),
		},
		{
			ID:          "ach_email_2",
			Name:        "On-Call Email",
			ChannelType: domain.AlertChannelEmail,
			Enabled:     false,
			Events:      []string{},
			URLHost:     "",
			HasSecret:   false,
			HeaderNames: []string{},
			Recipients:  []string{"oncall@example.com", "sec@example.com"},
			CreatedBy:   "usr_creator_2",
			CreatedAt:   channels[1].CreatedAt.Time.UTC(),
			UpdatedAt:   channels[1].UpdatedAt.Time.UTC(),
		},
	}

	t.Run("populated", func(t *testing.T) {
		t.Parallel()
		var results [][]AlertChannelView
		for _, mode := range alertReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertReadFakeDB{channels: channels}
				st, base := mode.make(db)
				svc := NewAlertService(st, nil, nil, nil, nil, nil)

				got, err := svc.ListChannels(alertReadCtx(tenantID, userID, authz.TenantAdmin, false))
				if err != nil {
					t.Fatalf("ListChannels: %v", err)
				}
				assertAlertReadScope(t, base, mode, tenantID, userID)
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}
				if db.queries.Load() != 1 {
					t.Fatalf("queries = %d, want 1", db.queries.Load())
				}
				if !reflect.DeepEqual(db.listChannelTenants, []string{tenantID}) {
					t.Fatalf("listChannelTenants = %v, want [%s]", db.listChannelTenants, tenantID)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("channels = %+v, want %+v", got, want)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback output parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("empty_non_nil_slice", func(t *testing.T) {
		t.Parallel()
		var results [][]AlertChannelView
		for _, mode := range alertReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertReadFakeDB{channels: nil}
				st, base := mode.make(db)
				svc := NewAlertService(st, nil, nil, nil, nil, nil)

				got, err := svc.ListChannels(alertReadCtx(tenantID, userID, authz.TenantAdmin, false))
				if err != nil {
					t.Fatalf("ListChannels: %v", err)
				}
				assertAlertReadScope(t, base, mode, tenantID, userID)
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}
				if got == nil || len(got) != 0 {
					t.Fatalf("got = %#v, want non-nil empty slice", got)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback empty output mismatch: batch=%#v fallback=%#v", results[0], results[1])
		}
	})
}

func TestAlertServiceGetChannel_ReadBatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_alert_get"
		userID   = "usr_alert_admin"
	)
	channels := sampleAlertChannels(t, tenantID)
	want := AlertChannelView{
		ID:          "ach_webhook_1",
		Name:        "Ops Webhook",
		ChannelType: domain.AlertChannelWebhook,
		Enabled:     true,
		Events:      []string{"budget.exceeded", "provider.unhealthy"},
		URLHost:     "hooks.example.com",
		HasSecret:   true,
		HeaderNames: []string{"X-Env", "X-Team"},
		Recipients:  []string{},
		CreatedBy:   "usr_creator_1",
		CreatedAt:   channels[0].CreatedAt.Time.UTC(),
		UpdatedAt:   channels[0].UpdatedAt.Time.UTC(),
	}

	t.Run("hit", func(t *testing.T) {
		t.Parallel()
		var results []AlertChannelView
		for _, mode := range alertReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &alertReadFakeDB{channels: channels}
				st, base := mode.make(db)
				svc := NewAlertService(st, nil, nil, nil, nil, nil)

				got, err := svc.GetChannel(alertReadCtx(tenantID, userID, authz.TenantAdmin, false), "ach_webhook_1")
				if err != nil {
					t.Fatalf("GetChannel: %v", err)
				}
				assertAlertReadScope(t, base, mode, tenantID, userID)
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}
				if db.queries.Load() != 1 {
					t.Fatalf("queries = %d, want 1", db.queries.Load())
				}
				wantParams := []sqlc.GetAlertChannelParams{{TenantID: tenantID, ID: "ach_webhook_1"}}
				if !reflect.DeepEqual(db.getChannelParams, wantParams) {
					t.Fatalf("getChannelParams = %+v, want %+v", db.getChannelParams, wantParams)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("channel = %+v, want %+v", got, want)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback output parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	for _, tc := range []struct {
		name      string
		channelID string
	}{
		{name: "not_found_missing_id", channelID: "ach_missing"},
		{name: "not_found_other_tenant", channelID: "ach_other_tenant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range alertReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &alertReadFakeDB{channels: channels}
					st, base := mode.make(db)
					svc := NewAlertService(st, nil, nil, nil, nil, nil)

					got, err := svc.GetChannel(alertReadCtx(tenantID, userID, authz.TenantAdmin, false), tc.channelID)
					if err == nil {
						t.Fatalf("expected NotFound error, got channel=%+v", got)
					}
					if !reflect.DeepEqual(got, AlertChannelView{}) {
						t.Fatalf("expected zero AlertChannelView on NotFound, got %+v", got)
					}
					if errs.From(err).Code != errs.CodeNotFound {
						t.Fatalf("error code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
					}
					if errors.Is(err, errAlertReadBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					if !strings.HasPrefix(err.Error(), "get alert channel: ") {
						t.Fatalf("error %q missing prefix %q", err.Error(), "get alert channel: ")
					}
					assertAlertReadScope(t, base, mode, tenantID, userID)
					if db.queries.Load() != 1 {
						t.Fatalf("queries = %d, want 1", db.queries.Load())
					}
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback NotFound error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
			}
		})
	}
}

func TestAlertServiceListDeliveries_ReadBatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_alert_deliveries"
		userID   = "usr_alert_admin"
	)
	deliveries := sampleAlertDeliveries(tenantID)
	deliveredAt1 := deliveries[0].DeliveredAt.Time.UTC()

	wantAll := []AlertDeliveryView{
		{
			ID:           "adl_1",
			ChannelID:    "ach_webhook_1",
			EventType:    "budget.exceeded",
			Status:       "delivered",
			StatusCode:   200,
			ErrorClass:   "",
			AttemptCount: 1,
			CreatedAt:    deliveries[0].CreatedAt.Time.UTC(),
			DeliveredAt:  &deliveredAt1,
		},
		{
			ID:           "adl_2",
			ChannelID:    "ach_email_2",
			EventType:    "provider.unhealthy",
			Status:       "failed",
			StatusCode:   502,
			ErrorClass:   "upstream_5xx",
			AttemptCount: 3,
			CreatedAt:    deliveries[1].CreatedAt.Time.UTC(),
			DeliveredAt:  nil,
		},
	}
	wantFiltered := wantAll[:1]

	cases := []struct {
		name          string
		channelID     string
		limit         int
		fixture       []sqlc.AlertDelivery
		wantChannelID pgtype.Text
		wantLimit     int32
		wantOut       []AlertDeliveryView
	}{
		{
			name:          "without_channel_explicit_limit",
			channelID:     "",
			limit:         25,
			fixture:       deliveries,
			wantChannelID: pgtype.Text{},
			wantLimit:     25,
			wantOut:       wantAll,
		},
		{
			name:          "with_channel_filter",
			channelID:     "ach_webhook_1",
			limit:         10,
			fixture:       deliveries,
			wantChannelID: pgtype.Text{String: "ach_webhook_1", Valid: true},
			wantLimit:     10,
			wantOut:       wantFiltered,
		},
		{
			name:          "limit_zero_fallback_50",
			channelID:     "",
			limit:         0,
			fixture:       deliveries,
			wantChannelID: pgtype.Text{},
			wantLimit:     50,
			wantOut:       wantAll,
		},
		{
			name:          "limit_negative_fallback_50",
			channelID:     "",
			limit:         -10,
			fixture:       deliveries,
			wantChannelID: pgtype.Text{},
			wantLimit:     50,
			wantOut:       wantAll,
		},
		{
			name:          "limit_over_200_fallback_50",
			channelID:     "",
			limit:         201,
			fixture:       deliveries,
			wantChannelID: pgtype.Text{},
			wantLimit:     50,
			wantOut:       wantAll,
		},
		{
			name:          "limit_boundary_1",
			channelID:     "",
			limit:         1,
			fixture:       deliveries,
			wantChannelID: pgtype.Text{},
			wantLimit:     1,
			wantOut:       wantAll[:1],
		},
		{
			name:          "limit_boundary_200",
			channelID:     "",
			limit:         200,
			fixture:       deliveries,
			wantChannelID: pgtype.Text{},
			wantLimit:     200,
			wantOut:       wantAll,
		},
		{
			name:          "empty_result_non_nil_slice",
			channelID:     "ach_no_deliveries",
			limit:         50,
			fixture:       deliveries,
			wantChannelID: pgtype.Text{String: "ach_no_deliveries", Valid: true},
			wantLimit:     50,
			wantOut:       []AlertDeliveryView{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var results [][]AlertDeliveryView
			for _, mode := range alertReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &alertReadFakeDB{deliveries: tc.fixture}
					st, base := mode.make(db)
					svc := NewAlertService(st, nil, nil, nil, nil, nil)

					got, err := svc.ListDeliveries(alertReadCtx(tenantID, userID, authz.TenantAdmin, false), tc.channelID, tc.limit)
					if err != nil {
						t.Fatalf("ListDeliveries: %v", err)
					}
					assertAlertReadScope(t, base, mode, tenantID, userID)
					if base.rtts.Load() != mode.wantRTTs {
						t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
					}
					if db.queries.Load() != 1 {
						t.Fatalf("queries = %d, want 1", db.queries.Load())
					}
					wantParams := []sqlc.ListAlertDeliveriesParams{{
						TenantID:  tenantID,
						ChannelID: tc.wantChannelID,
						Limit:     tc.wantLimit,
					}}
					if !reflect.DeepEqual(db.listDeliveryParams, wantParams) {
						t.Fatalf("listDeliveryParams = %+v, want %+v", db.listDeliveryParams, wantParams)
					}
					if got == nil {
						t.Fatalf("expected non-nil []AlertDeliveryView")
					}
					if !reflect.DeepEqual(got, tc.wantOut) {
						t.Fatalf("deliveries = %+v, want %+v", got, tc.wantOut)
					}
					results = append(results, got)
				})
			}
			if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
				t.Fatalf("batch vs fallback output parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
			}
		})
	}
}

func TestAlertServiceReadBatch_AuthzBeforeDB(t *testing.T) {
	t.Parallel()

	authCases := []struct {
		name     string
		ctx      context.Context
		wantCode errs.Code
	}{
		{
			name: "missing_tenant_scope",
			ctx:  context.Background(),
		},
		{
			name:     "member_forbidden",
			ctx:      alertReadCtx("tnt_authz", "usr_member", authz.Member, false),
			wantCode: errs.CodePermissionDenied,
		},
		{
			name:     "auditor_forbidden",
			ctx:      alertReadCtx("tnt_authz", "usr_auditor", authz.Auditor, false),
			wantCode: errs.CodePermissionDenied,
		},
		{
			name:     "outsider_not_found",
			ctx:      alertReadCtx("tnt_authz", "usr_outsider", "", false),
			wantCode: errs.CodeNotFound,
		},
	}

	methods := []struct {
		name string
		call func(svc *AlertService, ctx context.Context) error
	}{
		{
			name: "ListChannels",
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.ListChannels(ctx)
				if err == nil && got != nil {
					return nil
				}
				if got != nil {
					return fmt.Errorf("expected nil slice on authz failure, got %+v", got)
				}
				return err
			},
		},
		{
			name: "GetChannel",
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.GetChannel(ctx, "ach_webhook_1")
				if err == nil {
					return nil
				}
				if !reflect.DeepEqual(got, AlertChannelView{}) {
					return fmt.Errorf("expected zero AlertChannelView on authz failure, got %+v", got)
				}
				return err
			},
		},
		{
			name: "ListDeliveries",
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.ListDeliveries(ctx, "", 50)
				if err == nil && got != nil {
					return nil
				}
				if got != nil {
					return fmt.Errorf("expected nil slice on authz failure, got %+v", got)
				}
				return err
			},
		},
	}

	channels := sampleAlertChannels(t, "tnt_authz")
	deliveries := sampleAlertDeliveries("tnt_authz")

	for _, method := range methods {
		t.Run(method.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range authCases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var errMsgs []string
					for _, mode := range alertReadStoreModes() {
						t.Run(mode.name, func(t *testing.T) {
							db := &alertReadFakeDB{channels: channels, deliveries: deliveries}
							st, base := mode.make(db)
							svc := NewAlertService(st, nil, nil, nil, nil, nil)

							err := method.call(svc, tc.ctx)
							if err == nil {
								t.Fatalf("expected authz error")
							}
							if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
								t.Fatalf("error code = %q, want %q (err=%v)", errs.From(err).Code, tc.wantCode, err)
							}
							if db.queries.Load() != 0 {
								t.Fatalf("expected 0 DB queries on authz failure, got %d", db.queries.Load())
							}
							if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 0 {
								t.Fatalf("expected 0 store calls/RTTs on authz failure, got batch=%d withScope=%d rtts=%d",
									base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
							}
							errMsgs = append(errMsgs, err.Error())
						})
					}
					if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
						t.Fatalf("batch vs fallback authz error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
					}
				})
			}
		})
	}
}

func TestAlertServiceReadBatch_ErrorPropagationAndContextCanceled(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_alert_err"
		userID   = "usr_alert_admin"
	)
	channels := sampleAlertChannels(t, tenantID)
	deliveries := sampleAlertDeliveries(tenantID)

	listChErr := errors.New("list alert channels db timeout")
	getChErr := errors.New("get alert channel db timeout")
	listDelErr := errors.New("list alert deliveries db timeout")
	scanErr := errors.New("row scan failed")
	rowsErr := errors.New("rows stream interrupted")

	errCases := []struct {
		name       string
		wantPrefix string
		wantErr    error
		db         func() *alertReadFakeDB
		call       func(svc *AlertService, ctx context.Context) error
	}{
		{
			name:       "ListChannels_query_error",
			wantPrefix: "list alert channels: ",
			wantErr:    listChErr,
			db:         func() *alertReadFakeDB { return &alertReadFakeDB{listChannelsErr: listChErr} },
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.ListChannels(ctx)
				if got != nil {
					t.Errorf("expected nil channels on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "ListChannels_scan_error",
			wantPrefix: "list alert channels: ",
			wantErr:    scanErr,
			db:         func() *alertReadFakeDB { return &alertReadFakeDB{channels: channels, scanErr: scanErr} },
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.ListChannels(ctx)
				if got != nil {
					t.Errorf("expected nil channels on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "ListChannels_rows_err",
			wantPrefix: "list alert channels: ",
			wantErr:    rowsErr,
			db:         func() *alertReadFakeDB { return &alertReadFakeDB{channels: channels, rowsErr: rowsErr} },
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.ListChannels(ctx)
				if got != nil {
					t.Errorf("expected nil channels on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "GetChannel_query_error",
			wantPrefix: "get alert channel: ",
			wantErr:    getChErr,
			db:         func() *alertReadFakeDB { return &alertReadFakeDB{getChannelErr: getChErr} },
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.GetChannel(ctx, "ach_webhook_1")
				if !reflect.DeepEqual(got, AlertChannelView{}) {
					t.Errorf("expected zero channel on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "GetChannel_scan_error",
			wantPrefix: "get alert channel: ",
			wantErr:    scanErr,
			db:         func() *alertReadFakeDB { return &alertReadFakeDB{channels: channels, scanErr: scanErr} },
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.GetChannel(ctx, "ach_webhook_1")
				if !reflect.DeepEqual(got, AlertChannelView{}) {
					t.Errorf("expected zero channel on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "ListDeliveries_query_error",
			wantPrefix: "list alert deliveries: ",
			wantErr:    listDelErr,
			db:         func() *alertReadFakeDB { return &alertReadFakeDB{listDeliveriesErr: listDelErr} },
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.ListDeliveries(ctx, "", 50)
				if got != nil {
					t.Errorf("expected nil deliveries on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "ListDeliveries_scan_error",
			wantPrefix: "list alert deliveries: ",
			wantErr:    scanErr,
			db:         func() *alertReadFakeDB { return &alertReadFakeDB{deliveries: deliveries, scanErr: scanErr} },
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.ListDeliveries(ctx, "", 50)
				if got != nil {
					t.Errorf("expected nil deliveries on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "ListDeliveries_rows_err",
			wantPrefix: "list alert deliveries: ",
			wantErr:    rowsErr,
			db:         func() *alertReadFakeDB { return &alertReadFakeDB{deliveries: deliveries, rowsErr: rowsErr} },
			call: func(svc *AlertService, ctx context.Context) error {
				got, err := svc.ListDeliveries(ctx, "", 50)
				if got != nil {
					t.Errorf("expected nil deliveries on error, got %+v", got)
				}
				return err
			},
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range alertReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.db()
					st, base := mode.make(db)
					svc := NewAlertService(st, nil, nil, nil, nil, nil)

					err := tc.call(svc, alertReadCtx(tenantID, userID, authz.TenantAdmin, false))
					if err == nil {
						t.Fatalf("expected error")
					}
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
					}
					if errors.Is(err, errAlertReadBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					if !strings.HasPrefix(err.Error(), tc.wantPrefix) {
						t.Fatalf("error %q missing prefix %q", err.Error(), tc.wantPrefix)
					}
					assertAlertReadScope(t, base, mode, tenantID, userID)
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback error string mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
			}
		})
	}

	cancelMethods := []struct {
		name string
		call func(svc *AlertService, ctx context.Context) error
	}{
		{
			name: "ListChannels",
			call: func(svc *AlertService, ctx context.Context) error {
				_, err := svc.ListChannels(ctx)
				return err
			},
		},
		{
			name: "GetChannel",
			call: func(svc *AlertService, ctx context.Context) error {
				_, err := svc.GetChannel(ctx, "ach_webhook_1")
				return err
			},
		},
		{
			name: "ListDeliveries",
			call: func(svc *AlertService, ctx context.Context) error {
				_, err := svc.ListDeliveries(ctx, "", 50)
				return err
			},
		},
	}

	for _, method := range cancelMethods {
		t.Run("context_canceled/"+method.name, func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range alertReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &alertReadFakeDB{channels: channels, deliveries: deliveries}
					st, base := mode.make(db)
					svc := NewAlertService(st, nil, nil, nil, nil, nil)

					ctx, cancel := context.WithCancel(alertReadCtx(tenantID, userID, authz.TenantAdmin, false))
					cancel()

					err := method.call(svc, ctx)
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("expected context.Canceled, got %v", err)
					}
					if db.queries.Load() != 0 {
						t.Fatalf("expected 0 DB queries on canceled context, got %d", db.queries.Load())
					}
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("expected 0 store calls on canceled context, got batch=%d withScope=%d",
							base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback canceled error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
			}
		})
	}
}

func benchmarkAlertReadModes(b *testing.B, dbFixture func() *alertReadFakeDB, invoke func(svc *AlertService) error) {
	b.Helper()
	const rttDelay = 5 * time.Millisecond

	b.Run("5msRTT", func(b *testing.B) {
		b.Run("Before_WithScope_3RTTs", func(b *testing.B) {
			db := dbFixture()
			db.skipHistory = true
			st := &alertReadFallbackStore{
				alertReadBaseStore: alertReadBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewAlertService(st, nil, nil, nil, nil, nil)

			b.ResetTimer()
			for range b.N {
				if err := invoke(svc); err != nil {
					b.Fatalf("benchmark invocation failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := dbFixture()
			db.skipHistory = true
			st := &alertReadBatchStore{
				alertReadBaseStore: alertReadBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewAlertService(st, nil, nil, nil, nil, nil)

			b.ResetTimer()
			for range b.N {
				if err := invoke(svc); err != nil {
					b.Fatalf("benchmark invocation failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}

func BenchmarkAlertServiceListChannels(b *testing.B) {
	const (
		tenantID = "tnt_alert_bench"
		userID   = "usr_alert_bench"
	)
	channels := sampleAlertChannels(b, tenantID)
	ctx := alertReadCtx(tenantID, userID, authz.TenantAdmin, false)

	benchmarkAlertReadModes(b,
		func() *alertReadFakeDB { return &alertReadFakeDB{channels: channels} },
		func(svc *AlertService) error {
			_, err := svc.ListChannels(ctx)
			return err
		},
	)
}

func BenchmarkAlertServiceGetChannel(b *testing.B) {
	const (
		tenantID = "tnt_alert_bench"
		userID   = "usr_alert_bench"
	)
	channels := sampleAlertChannels(b, tenantID)
	ctx := alertReadCtx(tenantID, userID, authz.TenantAdmin, false)

	benchmarkAlertReadModes(b,
		func() *alertReadFakeDB { return &alertReadFakeDB{channels: channels} },
		func(svc *AlertService) error {
			_, err := svc.GetChannel(ctx, "ach_webhook_1")
			return err
		},
	)
}

func BenchmarkAlertServiceListDeliveries(b *testing.B) {
	const (
		tenantID = "tnt_alert_bench"
		userID   = "usr_alert_bench"
	)
	deliveries := sampleAlertDeliveries(tenantID)
	ctx := alertReadCtx(tenantID, userID, authz.TenantAdmin, false)

	benchmarkAlertReadModes(b,
		func() *alertReadFakeDB { return &alertReadFakeDB{deliveries: deliveries} },
		func(svc *AlertService) error {
			_, err := svc.ListDeliveries(ctx, "ach_webhook_1", 50)
			return err
		},
	)
}
