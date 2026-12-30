package service

import (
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
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type rolloutBatchBenchDB struct {
	mu sync.Mutex

	failedBuilds    []sqlc.ListUnnotifiedFailedAutoBuildsRow
	adminsByTenant  map[string][]sqlc.ListTenantAdminContactsRow
	alreadyNotified map[string]bool
	claimErr        error
	adminErr        error
	insertErr       error
	failOnInsert    int

	rttDelay    time.Duration
	skipHistory bool

	sqlExecs       atomic.Int64
	claimCalls     atomic.Int64
	adminCalls     atomic.Int64
	insertCalls    atomic.Int64
	batchSizes     []int
	claimedLog     []string
	recordedNotifs []recordedPolicyNotification
}

func (db *rolloutBatchBenchDB) recordRTT() {
	db.sqlExecs.Add(1)
	if db.rttDelay > 0 {
		time.Sleep(db.rttDelay)
	}
}

func (db *rolloutBatchBenchDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.recordRTT()
	switch {
	case strings.Contains(query, "-- name: MarkImageBuildFailureNotified :execrows"):
		db.claimCalls.Add(1)
		if db.claimErr != nil {
			return pgconn.CommandTag{}, db.claimErr
		}
		tenantID := args[0].(string)
		buildID := args[1].(string)
		key := tenantID + "/" + buildID
		db.mu.Lock()
		if !db.skipHistory {
			db.claimedLog = append(db.claimedLog, key)
		}
		already := db.alreadyNotified[key]
		db.mu.Unlock()
		if already {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(query, "-- name: CreateNotification :exec"):
		call := int(db.insertCalls.Add(1))
		if db.insertErr != nil && (db.failOnInsert == 0 || call == db.failOnInsert) {
			return pgconn.CommandTag{}, db.insertErr
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.batchSizes = append(db.batchSizes, 1)
			db.recordedNotifs = append(db.recordedNotifs, recordedPolicyNotification{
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
		if db.insertErr != nil && (db.failOnInsert == 0 || call == db.failOnInsert) {
			return pgconn.CommandTag{}, db.insertErr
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
				db.recordedNotifs = append(db.recordedNotifs, recordedPolicyNotification{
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
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in rolloutBatchBenchDB: %s", query)
	}
}

func (db *rolloutBatchBenchDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.recordRTT()
	switch {
	case strings.Contains(query, "-- name: ListUnnotifiedFailedAutoBuilds :many"):
		return &structRows[sqlc.ListUnnotifiedFailedAutoBuildsRow]{
			rows: slices.Clone(db.failedBuilds),
			idx:  -1,
		}, nil

	case strings.Contains(query, "-- name: MarkImageBuildFailuresNotifiedBatch :many"):
		db.claimCalls.Add(1)
		if db.claimErr != nil {
			return nil, db.claimErr
		}
		tenantID := args[1].(string)
		buildIDs := args[2].([]string)
		claimed := make([]string, 0, len(buildIDs))
		db.mu.Lock()
		for _, id := range buildIDs {
			key := tenantID + "/" + id
			if !db.skipHistory {
				db.claimedLog = append(db.claimedLog, key)
			}
			if !db.alreadyNotified[key] {
				claimed = append(claimed, id)
			}
		}
		db.mu.Unlock()
		return &stringRows{rows: claimed, idx: -1}, nil

	case strings.Contains(query, "-- name: ListTenantAdminContacts :many"):
		db.adminCalls.Add(1)
		if db.adminErr != nil {
			return nil, db.adminErr
		}
		tenantID := args[0].(string)
		return &structRows[sqlc.ListTenantAdminContactsRow]{
			rows: slices.Clone(db.adminsByTenant[tenantID]),
			idx:  -1,
		}, nil

	default:
		return nil, fmt.Errorf("unexpected Query in rolloutBatchBenchDB: %s", query)
	}
}

func (db *rolloutBatchBenchDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	db.recordRTT()
	return notifyPolicyRow{err: fmt.Errorf("unexpected QueryRow in rolloutBatchBenchDB: %s", query)}
}

type rolloutBatchBenchStore struct {
	db           *rolloutBatchBenchDB
	committed    atomic.Int64
	rolledBack   atomic.Int64
	tenantScopes []store.Scope
	mu           sync.Mutex
}

func (s *rolloutBatchBenchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *rolloutBatchBenchStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *rolloutBatchBenchStore) WithScope(_ context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	if !s.db.skipHistory && !scope.Platform {
		s.mu.Lock()
		s.tenantScopes = append(s.tenantScopes, scope)
		s.mu.Unlock()
	}
	err := fn(sqlc.New(s.db))
	if err != nil {
		s.rolledBack.Add(1)
		return err
	}
	s.committed.Add(1)
	return nil
}

func (s *rolloutBatchBenchStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

func (s *rolloutBatchBenchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		for _, step := range steps {
			if err := step(q); err != nil {
				return err
			}
		}
		return nil
	})
}

func makeBenchmarkFailedBuilds(n int) []sqlc.ListUnnotifiedFailedAutoBuildsRow {
	out := make([]sqlc.ListUnnotifiedFailedAutoBuildsRow, n)
	for i := range n {
		out[i] = sqlc.ListUnnotifiedFailedAutoBuildsRow{
			ID:               fmt.Sprintf("bld_%04d", i),
			TenantID:         "tnt_bench",
			CustomImageID:    fmt.Sprintf("img_%04d", i),
			Revision:         int32(i + 1),
			RuntimeVersionID: "rtv_bench",
			Platform:         "linux/amd64",
			Status:           "failed",
			ErrorCode:        "BUILD_FAILED",
			ImageName:        fmt.Sprintf("Image-%04d", i),
			RuntimeVersion:   "2.4.0",
		}
	}
	return out
}

func makeBenchmarkAdmins(n int) []sqlc.ListTenantAdminContactsRow {
	out := make([]sqlc.ListTenantAdminContactsRow, n)
	for i := range n {
		loc := "en-US"
		if i%2 == 1 {
			loc = "zh-CN"
		}
		out[i] = sqlc.ListTenantAdminContactsRow{
			ID:     fmt.Sprintf("adm_%04d", i),
			Email:  fmt.Sprintf("admin-%04d@example.com", i),
			Locale: text(loc),
		}
	}
	return out
}

func BenchmarkNotifyFailedAutoBuilds(b *testing.B) {
	notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "rtt_0ms", delay: 0},
		{name: "rtt_2ms", delay: 2 * time.Millisecond},
	} {
		for _, tc := range []struct {
			builds int
			admins int
		}{
			{builds: 1, admins: 2},
			{builds: 20, admins: 3},
			{builds: 100, admins: 10},
		} {
			builds := makeBenchmarkFailedBuilds(tc.builds)
			admins := makeBenchmarkAdmins(tc.admins)
			b.Run(fmt.Sprintf("%s/%dx%d", rtt.name, tc.builds, tc.admins), func(b *testing.B) {
				db := &rolloutBatchBenchDB{
					failedBuilds:   builds,
					adminsByTenant: map[string][]sqlc.ListTenantAdminContactsRow{"tnt_bench": admins},
					rttDelay:       rtt.delay,
					skipHistory:    true,
				}
				st := &rolloutBatchBenchStore{db: db}
				svc := &RuntimeRolloutService{store: st, notifier: notifier, logger: logger}
				ctx := b.Context()

				db.sqlExecs.Store(0)
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					if err := svc.notifyFailedAutoBuilds(ctx, now); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.sqlExecs.Load())/float64(b.N), "sql_execs/op")
			})
		}
	}
}

func TestNotifyFailedAutoBuildsBatchBoundaryMatrix(t *testing.T) {
	t.Parallel()

	notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := time.Date(2026, 12, 30, 8, 30, 0, 0, time.UTC)

	t.Run("EmptyBuilds", func(t *testing.T) {
		t.Parallel()
		db := &rolloutBatchBenchDB{}
		st := &rolloutBatchBenchStore{db: db}
		svc := &RuntimeRolloutService{store: st, notifier: notifier, logger: logger}
		if err := svc.notifyFailedAutoBuilds(t.Context(), now); err != nil {
			t.Fatalf("notifyFailedAutoBuilds: %v", err)
		}
		if got := db.sqlExecs.Load(); got != 1 {
			t.Fatalf("sqlExecs = %d, want 1", got)
		}
		if got := db.claimCalls.Load(); got != 0 {
			t.Fatalf("claimCalls = %d, want 0", got)
		}
	})

	t.Run("ConcurrentPartialClaimAndOrderPreservation", func(t *testing.T) {
		t.Parallel()
		builds := []sqlc.ListUnnotifiedFailedAutoBuildsRow{
			{ID: "bld_1", TenantID: "tnt_a", CustomImageID: "img_1", Revision: 1, RuntimeVersionID: "rtv_1", ErrorCode: "E1", ImageName: "Img1", RuntimeVersion: "1.0.0"},
			{ID: "bld_2", TenantID: "tnt_a", CustomImageID: "img_2", Revision: 2, RuntimeVersionID: "rtv_1", ErrorCode: "E2", ImageName: "Img2", RuntimeVersion: "1.0.0"},
			{ID: "bld_3", TenantID: "tnt_a", CustomImageID: "img_3", Revision: 3, RuntimeVersionID: "rtv_1", ErrorCode: "E3", ImageName: "Img3", RuntimeVersion: "1.0.0"},
			{ID: "bld_3", TenantID: "tnt_a", CustomImageID: "img_3", Revision: 3, RuntimeVersionID: "rtv_1", ErrorCode: "E3", ImageName: "Img3", RuntimeVersion: "1.0.0"},
			{ID: "bld_b1", TenantID: "tnt_b", CustomImageID: "img_b1", Revision: 1, RuntimeVersionID: "rtv_1", ErrorCode: "EB1", ImageName: "ImgB", RuntimeVersion: "1.0.0"},
			{ID: "bld_c1", TenantID: "tnt_c", CustomImageID: "img_c1", Revision: 1, RuntimeVersionID: "rtv_1", ErrorCode: "EC1", ImageName: "ImgC", RuntimeVersion: "1.0.0"},
		}
		db := &rolloutBatchBenchDB{
			failedBuilds: builds,
			alreadyNotified: map[string]bool{
				"tnt_a/bld_2":  true,
				"tnt_b/bld_b1": true,
			},
			adminsByTenant: map[string][]sqlc.ListTenantAdminContactsRow{
				"tnt_a": {
					{ID: "adm_en", Email: "en@example.com", Locale: text("en-US")},
					{ID: "adm_zh", Email: "zh@example.com", Locale: text("zh-CN")},
				},
				"tnt_b": {
					{ID: "adm_b", Email: "b@example.com", Locale: text("en-US")},
				},
				"tnt_c": nil,
			},
		}
		st := &rolloutBatchBenchStore{db: db}
		svc := &RuntimeRolloutService{store: st, notifier: notifier, logger: logger}

		if err := svc.notifyFailedAutoBuilds(t.Context(), now); err != nil {
			t.Fatalf("notifyFailedAutoBuilds: %v", err)
		}
		if got := db.claimCalls.Load(); got != 3 {
			t.Fatalf("claimCalls = %d, want 3 (1 per tenant)", got)
		}
		if got := db.adminCalls.Load(); got != 2 {
			t.Fatalf("adminCalls = %d, want 2 (tnt_b had 0 claimed builds so admin lookup skipped)", got)
		}
		if got := db.insertCalls.Load(); got != 1 {
			t.Fatalf("insertCalls = %d, want 1 (tnt_c had 0 admins)", got)
		}
		if len(db.recordedNotifs) != 4 {
			t.Fatalf("recordedNotifs len = %d, want 4", len(db.recordedNotifs))
		}
		wantOrder := []struct {
			userID  string
			buildID string
			errCode string
			locale  string
			imgName string
			rev     int32
		}{
			{"adm_en", "bld_1", "E1", "en-US", "Img1", 1},
			{"adm_zh", "bld_1", "E1", "zh-CN", "Img1", 1},
			{"adm_en", "bld_3", "E3", "en-US", "Img3", 3},
			{"adm_zh", "bld_3", "E3", "zh-CN", "Img3", 3},
		}
		seenIDs := make(map[string]struct{}, len(db.recordedNotifs))
		for i, want := range wantOrder {
			got := db.recordedNotifs[i]
			if !ids.Valid(ids.Notification, got.ID) {
				t.Fatalf("notif[%d].ID invalid: %q", i, got.ID)
			}
			if _, dup := seenIDs[got.ID]; dup {
				t.Fatalf("duplicate notif ID %q", got.ID)
			}
			seenIDs[got.ID] = struct{}{}
			if got.UserID != want.userID || got.TenantID.String != "tnt_a" || got.Type != "custom_image.build_failed" {
				t.Fatalf("notif[%d] = %+v, want user=%s", i, got, want.userID)
			}
			if !got.CreatedAt.Time.Equal(now) {
				t.Fatalf("notif[%d].CreatedAt = %v, want %v", i, got.CreatedAt.Time, now)
			}
			wantTitle, wantBody, err := notifier.Render("custom_image_build_failed", want.locale, map[string]any{
				"Image": want.imgName, "Revision": want.rev, "Version": "1.0.0",
			})
			if err != nil {
				t.Fatalf("reference Render: %v", err)
			}
			if got.Title != wantTitle || got.Body != wantBody {
				t.Fatalf("notif[%d] rendered (%q, %q), want (%q, %q)", i, got.Title, got.Body, wantTitle, wantBody)
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(got.Data), &payload); err != nil {
				t.Fatalf("notif[%d] invalid json %q: %v", i, got.Data, err)
			}
			if payload["build_id"] != want.buildID || payload["error_code"] != want.errCode {
				t.Fatalf("notif[%d] payload = %+v, want build_id=%s error_code=%s", i, payload, want.buildID, want.errCode)
			}
		}
	})

	t.Run("MultiChunkNotificationsOver500", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name           string
			builds         int
			admins         int
			wantBatchSizes []int
			wantSQLExecs   int64
		}{
			{name: "51x10", builds: 51, admins: 10, wantBatchSizes: []int{500, 10}, wantSQLExecs: 5},
			{name: "100x10", builds: 100, admins: 10, wantBatchSizes: []int{500, 500}, wantSQLExecs: 5},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				db := &rolloutBatchBenchDB{
					failedBuilds:   makeBenchmarkFailedBuilds(tc.builds),
					adminsByTenant: map[string][]sqlc.ListTenantAdminContactsRow{"tnt_bench": makeBenchmarkAdmins(tc.admins)},
				}
				st := &rolloutBatchBenchStore{db: db}
				svc := &RuntimeRolloutService{store: st, notifier: notifier, logger: logger}
				if err := svc.notifyFailedAutoBuilds(t.Context(), now); err != nil {
					t.Fatalf("notifyFailedAutoBuilds: %v", err)
				}
				if !slices.Equal(db.batchSizes, tc.wantBatchSizes) {
					t.Fatalf("batchSizes = %v, want %v", db.batchSizes, tc.wantBatchSizes)
				}
				if got := db.sqlExecs.Load(); got != tc.wantSQLExecs {
					t.Fatalf("sqlExecs = %d, want %d", got, tc.wantSQLExecs)
				}
				if len(db.recordedNotifs) != tc.builds*tc.admins {
					t.Fatalf("recordedNotifs = %d, want %d", len(db.recordedNotifs), tc.builds*tc.admins)
				}
			})
		}
	})

	t.Run("NilNotifierStillClaimsInWritableTx", func(t *testing.T) {
		t.Parallel()
		db := &rolloutBatchBenchDB{
			failedBuilds:   makeBenchmarkFailedBuilds(5),
			adminsByTenant: map[string][]sqlc.ListTenantAdminContactsRow{"tnt_bench": makeBenchmarkAdmins(2)},
		}
		st := &rolloutBatchBenchStore{db: db}
		svc := &RuntimeRolloutService{store: st, notifier: nil, logger: logger}
		if err := svc.notifyFailedAutoBuilds(t.Context(), now); err != nil {
			t.Fatalf("notifyFailedAutoBuilds(nil notifier): %v", err)
		}
		if got := db.claimCalls.Load(); got != 1 {
			t.Fatalf("claimCalls = %d, want 1", got)
		}
		if got := db.adminCalls.Load(); got != 0 {
			t.Fatalf("adminCalls = %d, want 0", got)
		}
		if got := db.insertCalls.Load(); got != 0 {
			t.Fatalf("insertCalls = %d, want 0", got)
		}
		if len(db.claimedLog) != 5 {
			t.Fatalf("claimedLog len = %d, want 5", len(db.claimedLog))
		}
	})
}

func TestNotifyFailedAutoBuildsBatchErrorsAndAtomicity(t *testing.T) {
	t.Parallel()

	notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := time.Date(2026, 12, 30, 8, 30, 0, 0, time.UTC)

	t.Run("ClaimErrorRollsBack", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("claim failed")
		db := &rolloutBatchBenchDB{
			failedBuilds:   makeBenchmarkFailedBuilds(3),
			adminsByTenant: map[string][]sqlc.ListTenantAdminContactsRow{"tnt_bench": makeBenchmarkAdmins(2)},
			claimErr:       boom,
		}
		st := &rolloutBatchBenchStore{db: db}
		svc := &RuntimeRolloutService{store: st, notifier: notifier, logger: logger}
		err := svc.notifyFailedAutoBuilds(t.Context(), now)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if got := st.rolledBack.Load(); got != 1 {
			t.Fatalf("rolledBack = %d, want 1", got)
		}
		if got := db.adminCalls.Load(); got != 0 || db.insertCalls.Load() != 0 {
			t.Fatalf("adminCalls=%d insertCalls=%d, want 0/0", db.adminCalls.Load(), db.insertCalls.Load())
		}
	})

	t.Run("AdminLookupErrorRollsBack", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("admin query failed")
		db := &rolloutBatchBenchDB{
			failedBuilds: makeBenchmarkFailedBuilds(3),
			adminErr:     boom,
		}
		st := &rolloutBatchBenchStore{db: db}
		svc := &RuntimeRolloutService{store: st, notifier: notifier, logger: logger}
		err := svc.notifyFailedAutoBuilds(t.Context(), now)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if got := st.rolledBack.Load(); got != 1 {
			t.Fatalf("rolledBack = %d, want 1", got)
		}
		if got := db.insertCalls.Load(); got != 0 {
			t.Fatalf("insertCalls = %d, want 0", got)
		}
	})

	t.Run("Chunk2NotificationErrorRollsBackEntireTenantTx", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("chunk 2 insert failed")
		db := &rolloutBatchBenchDB{
			failedBuilds:   makeBenchmarkFailedBuilds(75),
			adminsByTenant: map[string][]sqlc.ListTenantAdminContactsRow{"tnt_bench": makeBenchmarkAdmins(10)},
			insertErr:      boom,
			failOnInsert:   2,
		}
		st := &rolloutBatchBenchStore{db: db}
		svc := &RuntimeRolloutService{store: st, notifier: notifier, logger: logger}
		err := svc.notifyFailedAutoBuilds(t.Context(), now)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if got := st.rolledBack.Load(); got != 1 {
			t.Fatalf("rolledBack = %d, want 1 (claim + chunk 1 must roll back atomically)", got)
		}
		if got := db.insertCalls.Load(); got != 2 {
			t.Fatalf("insertCalls = %d, want 2", got)
		}
	})
}
