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

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type tenantDeletionNotifyFakeDB struct {
	mu           sync.Mutex
	admins       []sqlc.ListTenantAdminContactsRow
	insertCalls  atomic.Int64
	batchSizes   []int
	recordedRows []recordedPolicyNotification
}

func (db *tenantDeletionNotifyFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "-- name: CreateNotificationsBatch :exec"):
		db.insertCalls.Add(1)
		idSlice := args[0].([]string)
		userIDs := args[1].([]string)
		tenantID := args[2].(pgtype.Text)
		notifType := args[3].(string)
		titles := args[4].([]string)
		bodies := args[5].([]string)
		dataSlices := args[6].([][]byte)
		createdAt := args[7].(pgtype.Timestamptz)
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
				Data:      string(dataSlices[i]),
				CreatedAt: createdAt,
			})
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", len(idSlice))), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
	}
}

func (db *tenantDeletionNotifyFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "-- name: ListTenantAdminContacts :many") {
		return &structRows[sqlc.ListTenantAdminContactsRow]{rows: slices.Clone(db.admins), idx: -1}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (db *tenantDeletionNotifyFakeDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	return notifyPolicyRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
}

type tenantDelBatchMailer struct {
	mu      sync.Mutex
	batches []struct {
		recipients []string
		subject    string
		body       string
	}
	sendCalls int
}

func (m *tenantDelBatchMailer) Send(_ context.Context, _ notify.Message) error {
	m.mu.Lock()
	m.sendCalls++
	m.mu.Unlock()
	return nil
}

func (m *tenantDelBatchMailer) SendMany(_ context.Context, recipients []string, subject, body string) (int, int, error) {
	m.mu.Lock()
	m.batches = append(m.batches, struct {
		recipients []string
		subject    string
		body       string
	}{recipients: slices.Clone(recipients), subject: subject, body: body})
	m.mu.Unlock()
	return len(recipients), 0, nil
}

func TestTenantDeletionNotifyAdminsAndSendBatch(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	deleteAfter := now.Add(30 * 24 * time.Hour)
	ten := sqlc.Tenant{ID: "tnt_del", Name: "Acme Corp", DeleteAfter: ts(deleteAfter)}

	t.Run("BatchesNotificationsAcrossChunksAndBatchesMailPerLocale", func(t *testing.T) {
		t.Parallel()
		const adminCount = 505
		admins := make([]sqlc.ListTenantAdminContactsRow, adminCount)
		for i := range adminCount {
			loc := "en-US"
			if i%2 == 1 {
				loc = "zh-CN"
			}
			admins[i] = sqlc.ListTenantAdminContactsRow{
				ID:     fmt.Sprintf("usr_%04d", i),
				Email:  fmt.Sprintf("admin-%04d@acme.test", i),
				Locale: text(loc),
			}
		}
		db := &tenantDeletionNotifyFakeDB{admins: admins}
		bm := &tenantDelBatchMailer{}
		notifier := notify.New(bm, i18n.MustNew(), "https://console.example.test")
		svc := &TenantDeletionService{
			notifier: notifier,
			logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		}

		mails, err := svc.notifyAdmins(t.Context(), sqlc.New(db), ten, "tenant_deletion_scheduled", now)
		if err != nil {
			t.Fatalf("notifyAdmins: %v", err)
		}
		if got := db.insertCalls.Load(); got != 2 {
			t.Fatalf("CreateNotificationsBatch calls = %d, want 2", got)
		}
		if !slices.Equal(db.batchSizes, []int{500, 5}) {
			t.Fatalf("batchSizes = %v, want [500 5]", db.batchSizes)
		}
		if len(db.recordedRows) != adminCount || len(mails) != adminCount {
			t.Fatalf("rows=%d mails=%d, want %d", len(db.recordedRows), len(mails), adminCount)
		}
		if db.recordedRows[0].Type != "tenant.tenant_deletion_scheduled" {
			t.Fatalf("notif type = %q", db.recordedRows[0].Type)
		}

		svc.send(t.Context(), mails)
		if bm.sendCalls != 0 {
			t.Fatalf("single Send calls = %d, want 0", bm.sendCalls)
		}
		if len(bm.batches) != 2 {
			t.Fatalf("SendMany batches = %d, want 2 (1 per locale)", len(bm.batches))
		}
		if len(bm.batches[0].recipients)+len(bm.batches[1].recipients) != adminCount {
			t.Fatalf("total mail recipients = %d, want %d", len(bm.batches[0].recipients)+len(bm.batches[1].recipients), adminCount)
		}
	})

	t.Run("EmptyAdminsSkipsInserts", func(t *testing.T) {
		t.Parallel()
		db := &tenantDeletionNotifyFakeDB{}
		notifier := notify.New(&tenantDelBatchMailer{}, i18n.MustNew(), "https://console.example.test")
		svc := &TenantDeletionService{notifier: notifier}
		mails, err := svc.notifyAdmins(t.Context(), sqlc.New(db), ten, "tenant_deletion_cancelled", now)
		if err != nil {
			t.Fatalf("notifyAdmins(empty): %v", err)
		}
		if len(mails) != 0 || db.insertCalls.Load() != 0 {
			t.Fatalf("mails=%d inserts=%d, want 0/0", len(mails), db.insertCalls.Load())
		}
	})
}

func TestTenantDeletionPurgeEliminatesDuplicateListAndParallelizesInstances(t *testing.T) {
	t.Parallel()
	const instCount = 16
	insts := make([]sqlc.AgentInstance, instCount)
	for i := range instCount {
		insts[i] = sqlc.AgentInstance{
			ID:       fmt.Sprintf("ins_%02d", i),
			TenantID: "tnt_1",
			State:    string(domain.StateDeleting),
		}
	}
	var (
		listCalls   atomic.Int64
		lockCalls   atomic.Int64
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
	)
	q := sqlc.New(mockQueryDB{
		query: func(query string, _ ...any) (pgx.Rows, error) {
			if strings.Contains(query, "-- name: ListUnpurgedTenantInstances ") {
				listCalls.Add(1)
				return &structRows[sqlc.AgentInstance]{rows: slices.Clone(insts), idx: -1}, nil
			}
			return nil, fmt.Errorf("unexpected Query: %s", query)
		},
		queryRow: func(query string, args ...any) pgx.Row {
			if strings.Contains(query, "-- name: LockInstance ") {
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(10 * time.Millisecond)
				inFlight.Add(-1)
				lockCalls.Add(1)
				id := args[1].(string)
				if id == "ins_03" {
					return instanceErrorRow{err: errors.New("transient lock timeout")}
				}
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = id
					*dest[1].(*string) = "tnt_1"
					*dest[5].(*string) = string(domain.StateDeleting)
					return nil
				}}
			}
			return instanceErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
		},
	})
	svc := NewTenantDeletionService(
		bothScopeMockStore{q: q}, nil, fixedClock(time.Now()),
		nil, nil, nil, nil, nil, DefaultTenantDeletionGrace,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)

	if err := svc.purge(t.Context(), sqlc.Tenant{ID: "tnt_1", Slug: "acme", Name: "Acme"}); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if got := listCalls.Load(); got != 1 {
		t.Fatalf("ListUnpurgedTenantInstances calls = %d, want 1 (no duplicate listing)", got)
	}
	if got := lockCalls.Load(); got != instCount {
		t.Fatalf("LockInstance calls = %d, want %d (single failure must not abort peers)", got, instCount)
	}
	if got := maxInFlight.Load(); got < 2 || got > tenantPurgeInstanceConcurrency {
		t.Fatalf("maxInFlight = %d, want in [2, %d]", got, tenantPurgeInstanceConcurrency)
	}
}
