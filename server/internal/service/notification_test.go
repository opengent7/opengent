package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type notifFakeDB struct {
	mu          sync.Mutex
	rows        []sqlc.Notification
	unreadCount int64
	listErr     error
	countErr    error

	listParams  []sqlc.ListNotificationsPageParams
	countUserID []string
	skipHistory bool
	queries     atomic.Int64
}

func (d *notifFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec")
}

func (d *notifFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	if !strings.Contains(query, "-- name: ListNotificationsPage ") {
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
	param := sqlc.ListNotificationsPageParams{
		UserID:          args[0].(string),
		UnreadOnly:      args[1].(bool),
		BeforeCreatedAt: args[2].(pgtype.Timestamptz),
		BeforeID:        args[3].(pgtype.Text),
		PageLimit:       args[4].(int32),
	}
	d.mu.Lock()
	if !d.skipHistory {
		d.listParams = append(d.listParams, param)
	}
	listErr := d.listErr
	all := append([]sqlc.Notification(nil), d.rows...)
	d.mu.Unlock()
	if listErr != nil {
		return nil, listErr
	}

	filtered := make([]sqlc.Notification, 0, len(all))
	for _, n := range all {
		if n.UserID != param.UserID {
			continue
		}
		if param.UnreadOnly && n.ReadAt.Valid {
			continue
		}
		if param.BeforeCreatedAt.Valid {
			if n.CreatedAt.Time.After(param.BeforeCreatedAt.Time) {
				continue
			}
			if n.CreatedAt.Time.Equal(param.BeforeCreatedAt.Time) && n.ID >= param.BeforeID.String {
				continue
			}
		}
		filtered = append(filtered, n)
		if len(filtered) >= int(param.PageLimit) {
			break
		}
	}
	return newPR9StructRows(filtered), nil
}

func (d *notifFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.queries.Add(1)
	if !strings.Contains(query, "-- name: CountUnreadNotifications ") {
		return fakeSingleRow{scanFn: func(...any) error {
			return fmt.Errorf("unexpected QueryRow: %s", query)
		}}
	}
	uid := args[0].(string)
	d.mu.Lock()
	if !d.skipHistory {
		d.countUserID = append(d.countUserID, uid)
	}
	countErr := d.countErr
	unread := d.unreadCount
	d.mu.Unlock()
	return fakeSingleRow{scanFn: func(dest ...any) error {
		if countErr != nil {
			return countErr
		}
		*dest[0].(*int64) = unread
		return nil
	}}
}

var errTestBatchQueued = errors.New("test: sqlc query queued")

type notifCaptureDBTX struct {
	queued int
}

func (c *notifCaptureDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	c.queued++
	return pgconn.CommandTag{}, errTestBatchQueued
}

func (c *notifCaptureDBTX) Query(context.Context, string, ...any) (pgx.Rows, error) {
	c.queued++
	return nil, errTestBatchQueued
}

func (c *notifCaptureDBTX) QueryRow(context.Context, string, ...any) pgx.Row {
	c.queued++
	return fakeSingleRow{scanFn: func(...any) error { return errTestBatchQueued }}
}

type notifBatchStore struct {
	db *notifFakeDB

	mu             sync.Mutex
	batchScopes    []store.Scope
	batchStepCount []int
	withScopeScope []store.Scope

	batchCalls     atomic.Int64
	withScopeCalls atomic.Int64
	rtts           atomic.Int64
	skipHistory    bool
}

func (s *notifBatchStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *notifBatchStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScope = append(s.withScopeScope, scope)
		s.mu.Unlock()
	}
	s.rtts.Add(1)
	err := fn(sqlc.New(&envGateCountingDBTX{db: s.db, onCall: func() { s.rtts.Add(1) }}))
	if err == nil {
		s.rtts.Add(1)
	}
	return err
}

func (s *notifBatchStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

func (s *notifBatchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *notifBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCount = append(s.batchStepCount, len(steps))
		s.mu.Unlock()
	}

	capDB := &notifCaptureDBTX{}
	capQ := sqlc.New(capDB)
	captured := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("step %d is nil", i)
		}
		before := capDB.queued
		err := step(capQ)
		if err != nil && !errors.Is(err, errTestBatchQueued) {
			return err
		}
		delta := capDB.queued - before
		if delta > 1 {
			return fmt.Errorf("step %d queued %d queries (max 1)", i, delta)
		}
		captured[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.rtts.Add(1)

	var replayCalls int
	repQ := sqlc.New(&envGateCountingDBTX{db: s.db, onCall: func() { replayCalls++ }})
	for i, step := range steps {
		before := replayCalls
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := replayCalls - before; consumed != captured[i] {
			return fmt.Errorf("step %d consumed %d queries on replay, want %d", i, consumed, captured[i])
		}
	}
	return nil
}

type notifFallbackOnlyStore struct {
	db     *notifFakeDB
	scopes []store.Scope
}

func (s *notifFallbackOnlyStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *notifFallbackOnlyStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.scopes = append(s.scopes, scope)
	return fn(sqlc.New(s.db))
}

func (s *notifFallbackOnlyStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

func (s *notifFallbackOnlyStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func sampleNotifications(base time.Time) []sqlc.Notification {
	return []sqlc.Notification{
		{
			ID:        "ntf_3",
			UserID:    "usr_1",
			TenantID:  text("ten_1"),
			Type:      "instance.ready",
			Title:     "Newest",
			Body:      "Body 3",
			Data:      []byte(`{"seq":3}`),
			CreatedAt: ts(base.Add(3 * time.Minute)),
		},
		{
			ID:        "ntf_2",
			UserID:    "usr_1",
			TenantID:  text("ten_1"),
			Type:      "instance.stopped",
			Title:     "Middle",
			Body:      "Body 2",
			Data:      []byte(`{"seq":2}`),
			ReadAt:    ts(base.Add(2*time.Minute + 30*time.Second)),
			CreatedAt: ts(base.Add(2 * time.Minute)),
		},
		{
			ID:        "ntf_1",
			UserID:    "usr_1",
			TenantID:  text("ten_2"),
			Type:      "member.joined",
			Title:     "Oldest",
			Body:      "Body 1",
			Data:      []byte(`{"seq":1}`),
			CreatedAt: ts(base.Add(1 * time.Minute)),
		},
		{
			ID:        "ntf_other",
			UserID:    "usr_other",
			TenantID:  text("ten_1"),
			Type:      "member.joined",
			Title:     "Other user",
			Body:      "Must not leak",
			Data:      []byte(`{}`),
			CreatedAt: ts(base.Add(4 * time.Minute)),
		},
	}
}

func TestNotificationServiceListPipelinesReadBatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db := &notifFakeDB{
		rows:        sampleNotifications(base),
		unreadCount: 2,
	}
	st := &notifBatchStore{db: db}
	svc := NewNotificationService(st, nil, clocktest.New(base))
	id := auth.Identity{UserID: "usr_1"}

	page1, err := svc.List(context.Background(), id, false, 2, "")
	require.NoError(t, err)
	require.Equal(t, int64(1), st.batchCalls.Load(), "NotificationService.List must use WithScopeReadBatch")
	require.Equal(t, int64(0), st.withScopeCalls.Load(), "NotificationService.List must not open sequential WithScope")
	require.Equal(t, int64(1), st.rtts.Load(), "NotificationService.List must complete in 1 DB RTT (down from 4)")
	require.Equal(t, int64(2), db.queries.Load())
	require.Equal(t, []store.Scope{{UserID: "usr_1", ReadOnly: true}}, st.batchScopes)
	require.Equal(t, []int{2}, st.batchStepCount)

	require.Equal(t, int64(2), page1.UnreadCount)
	require.NotEmpty(t, page1.NextPageToken)
	require.Len(t, page1.Items, 2)
	require.Equal(t, "ntf_3", page1.Items[0].ID)
	require.Equal(t, float64(3), page1.Items[0].Data["seq"])
	require.Nil(t, page1.Items[0].ReadAt)
	require.Equal(t, "ntf_2", page1.Items[1].ID)
	require.NotNil(t, page1.Items[1].ReadAt)
	require.Equal(t, base.Add(2*time.Minute+30*time.Second), *page1.Items[1].ReadAt)
	require.Equal(t, []string{"usr_1"}, db.countUserID)
	require.Len(t, db.listParams, 1)
	require.Equal(t, "usr_1", db.listParams[0].UserID)
	require.False(t, db.listParams[0].UnreadOnly)
	require.Equal(t, int32(3), db.listParams[0].PageLimit)

	page2, err := svc.List(context.Background(), id, false, 2, page1.NextPageToken)
	require.NoError(t, err)
	require.Equal(t, int64(2), st.batchCalls.Load())
	require.Equal(t, int64(2), st.rtts.Load())
	require.Empty(t, page2.NextPageToken)
	require.Equal(t, int64(2), page2.UnreadCount)
	require.Len(t, page2.Items, 1)
	require.Equal(t, "ntf_1", page2.Items[0].ID)
	require.Equal(t, "ten_2", page2.Items[0].TenantID)
	require.True(t, db.listParams[1].BeforeCreatedAt.Valid)
	require.Equal(t, base.Add(2*time.Minute), db.listParams[1].BeforeCreatedAt.Time)
	require.Equal(t, "ntf_2", db.listParams[1].BeforeID.String)

	unreadPage, err := svc.List(context.Background(), id, true, 10, "")
	require.NoError(t, err)
	require.Len(t, unreadPage.Items, 2)
	require.Equal(t, "ntf_3", unreadPage.Items[0].ID)
	require.Equal(t, "ntf_1", unreadPage.Items[1].ID)
	require.True(t, db.listParams[2].UnreadOnly)
	require.Equal(t, int64(2), unreadPage.UnreadCount)

	db.unreadCount = 0
	emptyPage, err := svc.List(context.Background(), auth.Identity{UserID: "usr_empty"}, false, 10, "")
	require.NoError(t, err)
	require.NotNil(t, emptyPage.Items)
	require.Empty(t, emptyPage.Items)
	require.Empty(t, emptyPage.NextPageToken)
	require.Equal(t, int64(0), emptyPage.UnreadCount)
	require.Equal(t, store.Scope{UserID: "usr_empty", ReadOnly: true}, st.batchScopes[len(st.batchScopes)-1])
}

func TestNotificationServiceListFallbackWithoutReadBatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db := &notifFakeDB{
		rows:        sampleNotifications(base),
		unreadCount: 2,
	}
	st := &notifFallbackOnlyStore{db: db}
	svc := NewNotificationService(st, nil, clocktest.New(base))

	page, err := svc.List(context.Background(), auth.Identity{UserID: "usr_1"}, false, 10, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 3)
	require.Equal(t, int64(2), page.UnreadCount)
	require.Equal(t, []store.Scope{{UserID: "usr_1", ReadOnly: true}}, st.scopes)
}

func TestNotificationServiceListErrors(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	id := auth.Identity{UserID: "usr_1"}

	t.Run("invalid_page_token_short_circuits", func(t *testing.T) {
		t.Parallel()
		st := &notifBatchStore{db: &notifFakeDB{}}
		svc := NewNotificationService(st, nil, clocktest.New(base))

		_, err := svc.List(context.Background(), id, false, 10, "not-a-valid-cursor")
		require.Error(t, err)
		require.Equal(t, errs.CodeInvalidArgument, errs.From(err).Code)
		require.Equal(t, int64(0), st.batchCalls.Load())
		require.Equal(t, int64(0), st.withScopeCalls.Load())
	})

	t.Run("step1_list_error_propagates", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("list notifications timeout")
		st := &notifBatchStore{db: &notifFakeDB{listErr: boom}}
		svc := NewNotificationService(st, nil, clocktest.New(base))

		_, err := svc.List(context.Background(), id, false, 10, "")
		require.Error(t, err)
		require.ErrorIs(t, err, boom)
		require.Contains(t, err.Error(), "list notifications for usr_1")
	})

	t.Run("step2_count_error_propagates", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("count unread failed")
		st := &notifBatchStore{db: &notifFakeDB{
			rows:     sampleNotifications(base),
			countErr: boom,
		}}
		svc := NewNotificationService(st, nil, clocktest.New(base))

		_, err := svc.List(context.Background(), id, false, 10, "")
		require.Error(t, err)
		require.ErrorIs(t, err, boom)
		require.Contains(t, err.Error(), "list notifications for usr_1")
	})

	t.Run("malformed_notification_json_propagates", func(t *testing.T) {
		t.Parallel()
		badRow := sampleNotifications(base)[0]
		badRow.Data = []byte(`{invalid-json`)
		st := &notifBatchStore{db: &notifFakeDB{
			rows:        []sqlc.Notification{badRow},
			unreadCount: 1,
		}}
		svc := NewNotificationService(st, nil, clocktest.New(base))

		_, err := svc.List(context.Background(), id, false, 10, "")
		require.Error(t, err)
		require.Contains(t, err.Error(), "list notifications for usr_1")
		require.Contains(t, err.Error(), "decode notification ntf_3 data")
	})
}

func BenchmarkNotificationServiceList(b *testing.B) {
	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db := &notifFakeDB{
		rows:        sampleNotifications(base),
		unreadCount: 2,
		skipHistory: true,
	}
	st := &notifBatchStore{db: db, skipHistory: true}
	svc := NewNotificationService(st, nil, clocktest.New(base))
	ctx := context.Background()
	id := auth.Identity{UserID: "usr_1"}

	b.ResetTimer()
	for range b.N {
		if _, err := svc.List(ctx, id, false, 20, ""); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
	b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "read_batches/op")
	b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "seq_txs/op")
	b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
}
