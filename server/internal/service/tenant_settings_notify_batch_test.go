package service

import (
	"context"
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
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type recordedPolicyNotification struct {
	ID        string
	UserID    string
	TenantID  pgtype.Text
	Type      string
	Title     string
	Body      string
	Data      string
	CreatedAt pgtype.Timestamptz
}

type notifyPolicyFakeDB struct {
	mu sync.Mutex

	tenant      sqlc.Tenant
	members     []sqlc.ListActiveTenantMemberContactsRow
	getErr      error
	listErr     error
	insertErr   error
	failOnBatch int

	rttDelay    time.Duration
	skipHistory bool

	sqlExecs     atomic.Int64
	insertCalls  atomic.Int64
	batchSizes   []int
	recordedRows []recordedPolicyNotification
}

func (db *notifyPolicyFakeDB) recordRTT() {
	db.sqlExecs.Add(1)
	if db.rttDelay > 0 {
		time.Sleep(db.rttDelay)
	}
}

func (db *notifyPolicyFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.recordRTT()
	switch {
	case strings.Contains(query, "-- name: CreateNotification :exec"):
		call := int(db.insertCalls.Add(1))
		if db.insertErr != nil && (db.failOnBatch == 0 || call == db.failOnBatch) {
			return pgconn.CommandTag{}, db.insertErr
		}
		if len(args) != 8 {
			return pgconn.CommandTag{}, fmt.Errorf("CreateNotification args len = %d, want 8", len(args))
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.batchSizes = append(db.batchSizes, 1)
			db.recordedRows = append(db.recordedRows, recordedPolicyNotification{
				ID:        args[0].(string),
				UserID:    args[1].(string),
				TenantID:  args[2].(pgtype.Text),
				Type:      args[3].(string),
				Title:     args[4].(string),
				Body:      args[5].(string),
				Data:      string(args[6].([]byte)),
				CreatedAt: args[7].(pgtype.Timestamptz),
			})
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	case strings.Contains(query, "-- name: CreateNotificationsBatch :exec"):
		call := int(db.insertCalls.Add(1))
		if db.insertErr != nil && (db.failOnBatch == 0 || call == db.failOnBatch) {
			return pgconn.CommandTag{}, db.insertErr
		}
		if len(args) != 8 {
			return pgconn.CommandTag{}, fmt.Errorf("CreateNotificationsBatch args len = %d, want 8", len(args))
		}
		idSlice := args[0].([]string)
		userIDs := args[1].([]string)
		tenantID := args[2].(pgtype.Text)
		notifType := args[3].(string)
		titles := args[4].([]string)
		bodies := args[5].([]string)
		createdAt := args[7].(pgtype.Timestamptz)
		if !db.skipHistory {
			var dataStrings []string
			switch d := args[6].(type) {
			case [][]byte:
				dataStrings = make([]string, len(d))
				for i, b := range d {
					dataStrings[i] = string(b)
				}
			case []string:
				dataStrings = d
			default:
				return pgconn.CommandTag{}, fmt.Errorf("unexpected data arg type %T", args[6])
			}
			db.mu.Lock()
			db.batchSizes = append(db.batchSizes, len(idSlice))
			for i := range idSlice {
				db.recordedRows = append(db.recordedRows, recordedPolicyNotification{
					ID:        idSlice[i],
					UserID:    userIDs[i],
					TenantID:  tenantID,
					Type:      notifType,
					Title:     titles[i],
					Body:      bodies[i],
					Data:      dataStrings[i],
					CreatedAt: createdAt,
				})
			}
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", len(idSlice))), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in notifyPolicyFakeDB: %s", query)
	}
}

func (db *notifyPolicyFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.recordRTT()
	switch {
	case strings.Contains(query, "-- name: ListActiveTenantMemberContacts :many"):
		if len(args) != 1 {
			return nil, fmt.Errorf("ListActiveTenantMemberContacts args len = %d, want 1", len(args))
		}
		if db.listErr != nil {
			return nil, db.listErr
		}
		return &structRows[sqlc.ListActiveTenantMemberContactsRow]{
			rows: slices.Clone(db.members),
			idx:  -1,
		}, nil

	default:
		return nil, fmt.Errorf("unexpected Query in notifyPolicyFakeDB: %s", query)
	}
}

func (db *notifyPolicyFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return notifyPolicyRow{err: err}
	}
	db.recordRTT()
	switch {
	case strings.Contains(query, "-- name: GetTenant :one"):
		if len(args) != 1 {
			return notifyPolicyRow{err: fmt.Errorf("GetTenant args len = %d, want 1", len(args))}
		}
		if db.getErr != nil {
			return notifyPolicyRow{err: db.getErr}
		}
		return notifyPolicyRow{val: db.tenant}

	default:
		return notifyPolicyRow{err: fmt.Errorf("unexpected QueryRow in notifyPolicyFakeDB: %s", query)}
	}
}

type notifyPolicyRow struct {
	val any
	err error
}

func (r notifyPolicyRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

func makeBenchmarkMembers(n int) []sqlc.ListActiveTenantMemberContactsRow {
	out := make([]sqlc.ListActiveTenantMemberContactsRow, n)
	for i := range n {
		loc := "en-US"
		if i%2 == 1 {
			loc = "zh-CN"
		}
		out[i] = sqlc.ListActiveTenantMemberContactsRow{
			ID:     fmt.Sprintf("usr_%04d", i),
			Email:  fmt.Sprintf("member-%04d@example.com", i),
			Locale: text(loc),
		}
	}
	return out
}

func BenchmarkNotifyPolicy(b *testing.B) {
	notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	extra := map[string]any{"OwnerApproval": true}

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "rtt_0ms", delay: 0},
		{name: "rtt_2ms", delay: 2 * time.Millisecond},
	} {
		for _, memberCount := range []int{10, 100, 1000} {
			members := makeBenchmarkMembers(memberCount)
			b.Run(fmt.Sprintf("%s/members_%d", rtt.name, memberCount), func(b *testing.B) {
				db := &notifyPolicyFakeDB{
					tenant:      sqlc.Tenant{ID: "tnt_bench", Name: "Bench Corp", Slug: "bench"},
					members:     members,
					rttDelay:    rtt.delay,
					skipHistory: true,
				}
				svc := &TenantService{notifier: notifier, logger: logger}
				q := sqlc.New(db)
				ctx := b.Context()

				db.sqlExecs.Store(0)
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					mails, err := svc.notifyPolicy(ctx, q, "tnt_bench", "break_glass_policy_changed", "break_glass.policy_changed", extra)
					if err != nil {
						b.Fatal(err)
					}
					if len(mails) != memberCount {
						b.Fatalf("mails len = %d, want %d", len(mails), memberCount)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.sqlExecs.Load())/float64(b.N), "sql_execs/op")
			})
		}
	}
}

func TestNotifyPolicyBatchBoundaryMatrix(t *testing.T) {
	t.Parallel()

	notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("NilNotifierSkipsDB", func(t *testing.T) {
		t.Parallel()
		db := &notifyPolicyFakeDB{
			tenant:  sqlc.Tenant{ID: "tnt_1", Name: "Acme"},
			members: makeBenchmarkMembers(5),
		}
		svc := &TenantService{notifier: nil, logger: logger}
		mails, err := svc.notifyPolicy(t.Context(), sqlc.New(db), "tnt_1", "break_glass_policy_changed", "break_glass.policy_changed", map[string]any{"OwnerApproval": true})
		if err != nil {
			t.Fatalf("notifyPolicy(nil notifier): %v", err)
		}
		if mails != nil {
			t.Fatalf("mails = %v, want nil", mails)
		}
		if got := db.sqlExecs.Load(); got != 0 {
			t.Fatalf("sqlExecs = %d, want 0", got)
		}
	})

	cases := []struct {
		name           string
		memberCount    int
		key            string
		typ            string
		extra          map[string]any
		wantBatchSizes []int
		wantSQLExecs   int64
	}{
		{
			name:           "EmptyMembers",
			memberCount:    0,
			key:            "break_glass_policy_changed",
			typ:            "break_glass.policy_changed",
			extra:          map[string]any{"OwnerApproval": true},
			wantBatchSizes: nil,
			wantSQLExecs:   2,
		},
		{
			name:           "SingleMember",
			memberCount:    1,
			key:            "break_glass_policy_changed",
			typ:            "break_glass.policy_changed",
			extra:          map[string]any{"OwnerApproval": false},
			wantBatchSizes: []int{1},
			wantSQLExecs:   3,
		},
		{
			name:           "ExactChunkBoundary500",
			memberCount:    500,
			key:            "mcp_endpoint_policy_changed",
			typ:            "mcp_endpoint.policy_changed",
			extra:          map[string]any{"Enabled": true},
			wantBatchSizes: []int{500},
			wantSQLExecs:   3,
		},
		{
			name:           "ChunkBoundaryPlusOne501",
			memberCount:    501,
			key:            "mcp_endpoint_policy_changed",
			typ:            "mcp_endpoint.policy_changed",
			extra:          map[string]any{"Enabled": false},
			wantBatchSizes: []int{500, 1},
			wantSQLExecs:   4,
		},
		{
			name:           "MultiChunk1205",
			memberCount:    1205,
			key:            "break_glass_policy_changed",
			typ:            "break_glass.policy_changed",
			extra:          map[string]any{"OwnerApproval": true},
			wantBatchSizes: []int{500, 500, 205},
			wantSQLExecs:   5,
		},
	}

	rawLocales := []pgtype.Text{
		text("en-US"),
		text("zh-CN"),
		{},
		text("en-GB"),
		text("fr-FR"),
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			members := make([]sqlc.ListActiveTenantMemberContactsRow, tc.memberCount)
			for i := range tc.memberCount {
				members[i] = sqlc.ListActiveTenantMemberContactsRow{
					ID:     fmt.Sprintf("usr_%04d", i),
					Email:  fmt.Sprintf("u%04d@example.com", i),
					Locale: rawLocales[i%len(rawLocales)],
				}
			}
			db := &notifyPolicyFakeDB{
				tenant:  sqlc.Tenant{ID: "tnt_1", Name: "Acme Corp"},
				members: members,
			}
			svc := &TenantService{notifier: notifier, logger: logger}

			mails, err := svc.notifyPolicy(t.Context(), sqlc.New(db), "tnt_1", tc.key, tc.typ, tc.extra)
			if err != nil {
				t.Fatalf("notifyPolicy: %v", err)
			}
			if got := db.sqlExecs.Load(); got != tc.wantSQLExecs {
				t.Fatalf("sqlExecs = %d, want %d", got, tc.wantSQLExecs)
			}
			if !slices.Equal(db.batchSizes, tc.wantBatchSizes) {
				t.Fatalf("batchSizes = %v, want %v", db.batchSizes, tc.wantBatchSizes)
			}
			if len(mails) != tc.memberCount {
				t.Fatalf("mails len = %d, want %d", len(mails), tc.memberCount)
			}
			if len(db.recordedRows) != tc.memberCount {
				t.Fatalf("recordedRows len = %d, want %d", len(db.recordedRows), tc.memberCount)
			}

			tplData := map[string]any{"Tenant": "Acme Corp", "URL": "https://console.example.com/"}
			for k, v := range tc.extra {
				tplData[k] = v
			}
			seenIDs := make(map[string]struct{}, tc.memberCount)
			var firstTS pgtype.Timestamptz
			for i, m := range members {
				row := db.recordedRows[i]
				if !ids.Valid(ids.Notification, row.ID) {
					t.Fatalf("row[%d].ID = %q, invalid notification ULID", i, row.ID)
				}
				if _, dup := seenIDs[row.ID]; dup {
					t.Fatalf("duplicate notification ID %q at index %d", row.ID, i)
				}
				seenIDs[row.ID] = struct{}{}

				wantLocale := i18n.Resolve(m.Locale.String)
				wantTitle, wantBody, err := notifier.Render(tc.key, wantLocale, tplData)
				if err != nil {
					t.Fatalf("reference Render: %v", err)
				}
				if row.UserID != m.ID || !row.TenantID.Valid || row.TenantID.String != "tnt_1" || row.Type != tc.typ || row.Data != "{}" {
					t.Fatalf("row[%d] metadata mismatch: %+v", i, row)
				}
				if row.Title != wantTitle || row.Body != wantBody {
					t.Fatalf("row[%d] locale %q rendered (%q, %q), want (%q, %q)", i, wantLocale, row.Title, row.Body, wantTitle, wantBody)
				}
				if i == 0 {
					firstTS = row.CreatedAt
					if !firstTS.Valid || firstTS.Time.IsZero() {
						t.Fatalf("row[0].CreatedAt invalid: %+v", firstTS)
					}
				} else if !row.CreatedAt.Time.Equal(firstTS.Time) {
					t.Fatalf("row[%d].CreatedAt = %v, want consistent %v", i, row.CreatedAt.Time, firstTS.Time)
				}
				if mails[i].to != m.Email || mails[i].locale != wantLocale || mails[i].key != tc.key {
					t.Fatalf("mails[%d] = %+v, want email=%q locale=%q key=%q", i, mails[i], m.Email, wantLocale, tc.key)
				}
			}
		})
	}
}

func TestNotifyPolicyBatchErrors(t *testing.T) {
	t.Parallel()

	notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("GetTenantErrorStopsImmediately", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("get tenant failed")
		db := &notifyPolicyFakeDB{getErr: boom, members: makeBenchmarkMembers(5)}
		svc := &TenantService{notifier: notifier, logger: logger}
		_, err := svc.notifyPolicy(t.Context(), sqlc.New(db), "tnt_1", "break_glass_policy_changed", "break_glass.policy_changed", nil)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if got := db.sqlExecs.Load(); got != 1 {
			t.Fatalf("sqlExecs = %d, want 1", got)
		}
	})

	t.Run("ListMembersErrorSkipsInserts", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("list members failed")
		db := &notifyPolicyFakeDB{tenant: sqlc.Tenant{ID: "tnt_1", Name: "Acme"}, listErr: boom}
		svc := &TenantService{notifier: notifier, logger: logger}
		_, err := svc.notifyPolicy(t.Context(), sqlc.New(db), "tnt_1", "break_glass_policy_changed", "break_glass.policy_changed", nil)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if got := db.insertCalls.Load(); got != 0 {
			t.Fatalf("insertCalls = %d, want 0", got)
		}
	})

	t.Run("RenderErrorSkipsAllInserts", func(t *testing.T) {
		t.Parallel()
		db := &notifyPolicyFakeDB{
			tenant:  sqlc.Tenant{ID: "tnt_1", Name: "Acme"},
			members: makeBenchmarkMembers(10),
		}
		svc := &TenantService{notifier: notifier, logger: logger}
		_, err := svc.notifyPolicy(t.Context(), sqlc.New(db), "tnt_1", "nonexistent_template_key", "test.bad", nil)
		if err == nil {
			t.Fatal("expected render error")
		}
		if got := db.insertCalls.Load(); got != 0 {
			t.Fatalf("insertCalls = %d, want 0 (no writes before render succeeds)", got)
		}
	})

	t.Run("SecondChunkInsertFailurePropagates", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("chunk 2 insert failed")
		db := &notifyPolicyFakeDB{
			tenant:      sqlc.Tenant{ID: "tnt_1", Name: "Acme"},
			members:     makeBenchmarkMembers(750),
			insertErr:   boom,
			failOnBatch: 2,
		}
		svc := &TenantService{notifier: notifier, logger: logger}
		mails, err := svc.notifyPolicy(t.Context(), sqlc.New(db), "tnt_1", "break_glass_policy_changed", "break_glass.policy_changed", map[string]any{"OwnerApproval": true})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if mails != nil {
			t.Fatalf("mails = %v, want nil on error", mails)
		}
		if got := db.insertCalls.Load(); got != 2 {
			t.Fatalf("insertCalls = %d, want 2", got)
		}
	})
}

type gatedBatchMailer struct {
	mu          sync.Mutex
	started     chan struct{}
	startOnce   sync.Once
	gate        chan struct{}
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	batches     int
	recipients  int
	err         error
}

func (m *gatedBatchMailer) Send(_ context.Context, _ notify.Message) error { return nil }

func (m *gatedBatchMailer) SendMany(ctx context.Context, recipients []string, _, _ string) (int, int, error) {
	cur := m.inFlight.Add(1)
	for {
		prev := m.maxInFlight.Load()
		if cur <= prev || m.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer m.inFlight.Add(-1)
	if m.started != nil {
		m.startOnce.Do(func() { close(m.started) })
	}
	if m.gate != nil {
		select {
		case <-m.gate:
		case <-ctx.Done():
			return 0, len(recipients), ctx.Err()
		}
	}
	m.mu.Lock()
	m.batches++
	m.recipients += len(recipients)
	err := m.err
	m.mu.Unlock()
	if err != nil {
		return 0, len(recipients), err
	}
	return len(recipients), 0, nil
}

func TestDispatchPolicyNotificationsAsyncBoundaryMatrix(t *testing.T) {
	tr := i18n.MustNew()

	t.Run("NonBlockingAndSurvivesCallerCancelAndCleansTracker", func(t *testing.T) {
		gate := make(chan struct{})
		started := make(chan struct{})
		bm := &gatedBatchMailer{gate: gate, started: started}
		svc := &TenantService{
			notifier: notify.New(bm, tr, "https://console.example.test"),
			logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		shared := map[string]any{"Tenant": "Acme", "URL": "https://console.example.test/", "OwnerApproval": true}
		mails := make([]pendingNotice, 20)
		for i := range mails {
			loc := "en-US"
			if i%2 == 1 {
				loc = "zh-CN"
			}
			mails[i] = pendingNotice{
				to: fmt.Sprintf("u%02d@example.test", i), locale: loc, key: "break_glass_policy_changed", data: shared,
			}
		}

		reqCtx, cancelReq := context.WithCancel(t.Context())
		start := time.Now()
		svc.dispatchPolicyNotifications(reqCtx, "tnt_async", mails)
		if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
			t.Fatalf("dispatchPolicyNotifications blocked for %v", elapsed)
		}
		cancelReq()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("async mailer never started")
		}

		shortCtx, shortCancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer shortCancel()
		if err := svc.WaitPolicyNotifications(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WaitPolicyNotifications(shortCtx) = %v, want DeadlineExceeded while gated", err)
		}

		close(gate)
		if err := svc.WaitPolicyNotifications(t.Context()); err != nil {
			t.Fatalf("WaitPolicyNotifications: %v", err)
		}
		bm.mu.Lock()
		gotBatches, gotRecipients := bm.batches, bm.recipients
		bm.mu.Unlock()
		if gotBatches != 2 || gotRecipients != 20 {
			t.Fatalf("got batches=%d recipients=%d, want 2/20", gotBatches, gotRecipients)
		}
		policyMailDispatcher.mu.Lock()
		_, stillTracked := policyMailDispatcher.active[svc]
		policyMailDispatcher.mu.Unlock()
		if stillTracked {
			t.Fatal("tracker entry must be cleaned up after completion")
		}
	})

	t.Run("EmptyMailsOrNilNotifierOrNilLoggerSafe", func(t *testing.T) {
		svc := &TenantService{notifier: notify.New(&gatedBatchMailer{err: errors.New("smtp err")}, tr, "https://x"), logger: nil}
		svc.dispatchPolicyNotifications(t.Context(), "tnt_1", nil)
		if err := svc.WaitPolicyNotifications(t.Context()); err != nil {
			t.Fatalf("WaitPolicyNotifications(empty): %v", err)
		}
		svc.dispatchPolicyNotifications(t.Context(), "tnt_1", []pendingNotice{{
			to: "u@example.test", locale: "en-US", key: "break_glass_policy_changed",
			data: map[string]any{"Tenant": "Acme", "URL": "https://x", "OwnerApproval": true},
		}})
		if err := svc.WaitPolicyNotifications(t.Context()); err != nil {
			t.Fatalf("WaitPolicyNotifications(nil logger): %v", err)
		}
	})

	t.Run("BoundedConcurrencyAndMultiBatchFlush", func(t *testing.T) {
		gate := make(chan struct{})
		bm := &gatedBatchMailer{gate: gate}
		svc := &TenantService{
			notifier: notify.New(bm, tr, "https://console.example.test"),
			logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		notice := []pendingNotice{{
			to: "u@example.test", locale: "en-US", key: "break_glass_policy_changed",
			data: map[string]any{"Tenant": "Acme", "URL": "https://x", "OwnerApproval": true},
		}}
		for range 8 {
			svc.dispatchPolicyNotifications(t.Context(), "tnt_bound", notice)
		}
		time.Sleep(30 * time.Millisecond)
		if got := bm.maxInFlight.Load(); got > policyMailAsyncConcurrency {
			t.Fatalf("maxInFlight = %d, exceeds concurrency cap %d", got, policyMailAsyncConcurrency)
		}
		close(gate)
		if err := svc.WaitPolicyNotifications(t.Context()); err != nil {
			t.Fatalf("WaitPolicyNotifications: %v", err)
		}
		bm.mu.Lock()
		gotBatches := bm.batches
		bm.mu.Unlock()
		if gotBatches != 8 {
			t.Fatalf("batches = %d, want 8", gotBatches)
		}
	})
}
