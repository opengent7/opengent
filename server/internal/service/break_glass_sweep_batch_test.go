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
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type bgSweepBatchNotif struct {
	ID       string
	UserID   string
	TenantID string
	Type     string
	Title    string
	Body     string
	Data     string
}

type bgSweepBatchAudit struct {
	TenantID     string
	Action       string
	ResourceType string
	ResourceID   string
	Params       map[string]any
}

type bgSweepBatchFakeDB struct {
	mu sync.Mutex

	expiredGrants     []sqlc.BreakGlassGrant
	instancesAnyState map[[2]string]sqlc.AgentInstance
	usersByID         map[string]sqlc.User

	disqualifiedPages     map[string][]sqlc.ListDisqualifiedActiveBreakGlassGrantsRow
	grantsForUpdate       map[[2]string]sqlc.BreakGlassGrant
	membershipsByKey      map[[2]string]sqlc.Membership
	projectMemberRolesMap map[[3]string]string

	getUserCalls       atomic.Int64
	listUsersCalls     atomic.Int64
	createNotifCalls   atomic.Int64
	createNotifBatches atomic.Int64
	insertAuditCalls   atomic.Int64
	insertAuditBatches atomic.Int64
	listUsersArgs      [][]string

	notifs []bgSweepBatchNotif
	audits []bgSweepBatchAudit
}

func (d *bgSweepBatchFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "-- name: CreateNotification :exec"):
		d.createNotifCalls.Add(1)
		d.mu.Lock()
		d.notifs = append(d.notifs, bgSweepBatchNotif{
			ID:       args[0].(string),
			UserID:   args[1].(string),
			TenantID: args[2].(pgtype.Text).String,
			Type:     args[3].(string),
			Title:    args[4].(string),
			Body:     args[5].(string),
			Data:     string(args[6].([]byte)),
		})
		d.mu.Unlock()
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	case strings.Contains(sql, "-- name: CreateNotificationsBatch :exec"):
		d.createNotifBatches.Add(1)
		idSlice := args[0].([]string)
		userIDs := args[1].([]string)
		tenantID := args[2].(pgtype.Text).String
		typ := args[3].(string)
		titles := args[4].([]string)
		bodies := args[5].([]string)
		dataSlice := args[6].([][]byte)
		d.mu.Lock()
		for i := range idSlice {
			d.notifs = append(d.notifs, bgSweepBatchNotif{
				ID:       idSlice[i],
				UserID:   userIDs[i],
				TenantID: tenantID,
				Type:     typ,
				Title:    titles[i],
				Body:     bodies[i],
				Data:     string(dataSlice[i]),
			})
		}
		d.mu.Unlock()
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", len(idSlice))), nil

	case strings.Contains(sql, "-- name: InsertAuditLog :exec"):
		d.insertAuditCalls.Add(1)
		var params map[string]any
		_ = json.Unmarshal(args[10].([]byte), &params)
		d.mu.Lock()
		d.audits = append(d.audits, bgSweepBatchAudit{
			TenantID:     args[1].(pgtype.Text).String,
			Action:       args[7].(string),
			ResourceType: args[8].(string),
			ResourceID:   args[9].(string),
			Params:       params,
		})
		d.mu.Unlock()
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	case strings.Contains(sql, "-- name: InsertAuditLogsBatch :exec"):
		d.insertAuditBatches.Add(1)
		idsList := args[0].([]string)
		tenants := args[1].([]string)
		actions := args[7].([]string)
		resTypes := args[8].([]string)
		resIDs := args[9].([]string)
		digests := args[10].([]string)
		d.mu.Lock()
		for i := range idsList {
			var params map[string]any
			_ = json.Unmarshal([]byte(digests[i]), &params)
			d.audits = append(d.audits, bgSweepBatchAudit{
				TenantID:     tenants[i],
				Action:       actions[i],
				ResourceType: resTypes[i],
				ResourceID:   resIDs[i],
				Params:       params,
			})
		}
		d.mu.Unlock()
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", len(idsList))), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *bgSweepBatchFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "-- name: ExpireBreakGlassGrants :many"):
		return &structRows[sqlc.BreakGlassGrant]{rows: slices.Clone(d.expiredGrants), idx: -1}, nil
	case strings.Contains(sql, "-- name: ListInstancesAnyStateByTenantAndIDs :many"):
		tids := args[0].([]string)
		iids := args[1].([]string)
		out := make([]sqlc.AgentInstance, 0, len(tids))
		for i := range tids {
			if inst, ok := d.instancesAnyState[[2]string{tids[i], iids[i]}]; ok {
				out = append(out, inst)
			}
		}
		return &structRows[sqlc.AgentInstance]{rows: out, idx: -1}, nil
	case strings.Contains(sql, "-- name: ListUsersByIDs :many"):
		d.listUsersCalls.Add(1)
		idsArg := args[0].([]string)
		d.mu.Lock()
		d.listUsersArgs = append(d.listUsersArgs, slices.Clone(idsArg))
		d.mu.Unlock()
		out := make([]sqlc.User, 0, len(idsArg))
		for _, id := range idsArg {
			if u, ok := d.usersByID[id]; ok {
				out = append(out, u)
			}
		}
		return &structRows[sqlc.User]{rows: out, idx: -1}, nil
	case strings.Contains(sql, "-- name: ListDisqualifiedActiveBreakGlassGrants :many"):
		afterID := args[1].(string)
		return &structRows[sqlc.ListDisqualifiedActiveBreakGlassGrantsRow]{rows: slices.Clone(d.disqualifiedPages[afterID]), idx: -1}, nil
	case strings.Contains(sql, "-- name: ListBreakGlassSessionsToRevoke :many"):
		return &structRows[sqlc.BreakGlassGrant]{idx: -1}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *bgSweepBatchFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "-- name: GetUser :one"):
		d.getUserCalls.Add(1)
		if u, ok := d.usersByID[args[0].(string)]; ok {
			return breakGlassScanRow{val: u}
		}
		return breakGlassScanRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "-- name: GetBreakGlassGrantForUpdate :one"):
		if g, ok := d.grantsForUpdate[[2]string{args[0].(string), args[1].(string)}]; ok {
			return breakGlassScanRow{val: g}
		}
		return breakGlassScanRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "-- name: GetInstanceAnyState :one"):
		if inst, ok := d.instancesAnyState[[2]string{args[0].(string), args[1].(string)}]; ok {
			return breakGlassScanRow{val: inst}
		}
		return breakGlassScanRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "-- name: GetMembership :one"):
		if m, ok := d.membershipsByKey[[2]string{args[0].(string), args[1].(string)}]; ok {
			return breakGlassScanRow{val: m}
		}
		return breakGlassScanRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "-- name: GetProjectMemberRole :one"):
		if role, ok := d.projectMemberRolesMap[[3]string{args[0].(string), args[1].(string), args[2].(string)}]; ok {
			return funcRow{scan: func(dest ...any) error { *dest[0].(*string) = role; return nil }}
		}
		return breakGlassScanRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "-- name: RevokeBreakGlassGrant :one"):
		g := d.grantsForUpdate[[2]string{args[2].(string), args[3].(string)}]
		g.Status = domain.BreakGlassRevoked
		return breakGlassScanRow{val: g}
	default:
		return breakGlassScanRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func TestBreakGlassSweepExpiredBatchBoundaryMatrix(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	tr := i18n.MustNew()

	t.Run("BatchesUsersNotificationsAuditsAndEmailsAcrossMixedGrants", func(t *testing.T) {
		t.Parallel()
		g1 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh1", "tnt_1", "prj_1", "ins_1", "usr_o1", "usr_r1", domain.BreakGlassExpired, now.Add(-time.Hour))
		g2 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh2", "tnt_1", "prj_1", "ins_2", "usr_o1", "usr_r1", domain.BreakGlassDenied, now.Add(-time.Hour))
		g2.ApprovalDeadline = ts(now.Add(-5 * time.Minute))
		g3 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh3", "tnt_1", "prj_1", "ins_1", "usr_o2", "usr_r2", domain.BreakGlassExpired, now.Add(-time.Hour))
		g3.Kind = domain.GrantKindShare
		g4 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh4", "tnt_2", "prj_2", "ins_missing", "usr_o3", "usr_r1", domain.BreakGlassExpired, now.Add(-time.Hour))

		db := &bgSweepBatchFakeDB{
			expiredGrants: []sqlc.BreakGlassGrant{g1, g2, g3, g4},
			instancesAnyState: map[[2]string]sqlc.AgentInstance{
				{"tnt_1", "ins_1"}: {ID: "ins_1", TenantID: "tnt_1", Name: "alpha-box", State: string(domain.StateRunning)},
				{"tnt_1", "ins_2"}: {ID: "ins_2", TenantID: "tnt_1", Name: "beta-box", State: string(domain.StateRunning)},
			},
			usersByID: map[string]sqlc.User{
				"usr_r1": {ID: "usr_r1", Name: "Alice", Email: "alice@example.test", Locale: text("en-US")},
				"usr_r2": {ID: "usr_r2", Name: "Bob", Email: "bob@example.test", Locale: text("zh-CN")},
				"usr_o2": {ID: "usr_o2", Name: "Carol Owner", Email: "carol@example.test", Locale: text("en-US")},
			},
		}
		bm := &tenantDelBatchMailer{}
		notifier := notify.New(bm, tr, "https://console.example.test")
		svc := NewBreakGlassService(
			bothScopeMockStore{q: sqlc.New(db)},
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			notifier, nil, nil,
			slog.New(slog.NewTextHandler(io.Discard, nil)),
		)

		if err := svc.Sweep(t.Context(), now); err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		if db.getUserCalls.Load() != 0 {
			t.Fatalf("GetUser calls = %d, want 0", db.getUserCalls.Load())
		}
		if db.listUsersCalls.Load() != 1 {
			t.Fatalf("ListUsersByIDs calls = %d, want 1", db.listUsersCalls.Load())
		}
		gotUserArg := slices.Clone(db.listUsersArgs[0])
		slices.Sort(gotUserArg)
		if !reflect.DeepEqual(gotUserArg, []string{"usr_o2", "usr_r1", "usr_r2"}) {
			t.Fatalf("ListUsersByIDs arg = %v, want [usr_o2 usr_r1 usr_r2] (deduplicated)", gotUserArg)
		}
		if db.createNotifCalls.Load() != 0 {
			t.Fatalf("single CreateNotification calls = %d, want 0", db.createNotifCalls.Load())
		}
		if db.createNotifBatches.Load() != 4 {
			t.Fatalf("CreateNotificationsBatch calls = %d, want 4 distinct (tenant,type) groups", db.createNotifBatches.Load())
		}
		if db.insertAuditCalls.Load() != 0 || db.insertAuditBatches.Load() != 1 {
			t.Fatalf("audit single=%d batch=%d, want 0/1", db.insertAuditCalls.Load(), db.insertAuditBatches.Load())
		}
		if len(db.notifs) != 4 || len(db.audits) != 4 {
			t.Fatalf("notifs=%d audits=%d, want 4/4", len(db.notifs), len(db.audits))
		}
		if db.audits[0].Action != "expireBreakGlassGrant" || db.audits[1].Action != "timeoutBreakGlassGrant" ||
			db.audits[2].Action != "expireBreakGlassGrant" || db.audits[3].Action != "expireBreakGlassGrant" {
			t.Fatalf("unexpected audit actions: %+v", db.audits)
		}
		if db.notifs[2].Type != "break_glass.share_expired" || !strings.Contains(db.notifs[2].Body, "alpha-box") {
			t.Fatalf("share notification mismatch: %+v", db.notifs[2])
		}
		if db.notifs[0].Type != "break_glass.break_glass_expired" || db.notifs[1].Type != "break_glass.break_glass_approval_timeout" {
			t.Fatalf("unexpected notification types: [0]=%q [1]=%q", db.notifs[0].Type, db.notifs[1].Type)
		}
		totalSent := 0
		for _, b := range bm.batches {
			totalSent += len(b.recipients)
		}
		if totalSent != 4 {
			t.Fatalf("post-commit emails sent = %d, want 4", totalSent)
		}
	})

	t.Run("MissingUserAbortsTxBeforeWritingNotificationsOrAudits", func(t *testing.T) {
		t.Parallel()
		g1 := makeTestBreakGlassGrant("bkg_01m905xemfyzgvfw5b4q8gkjh1", "tnt_1", "prj_1", "ins_1", "usr_o1", "usr_missing", domain.BreakGlassExpired, now.Add(-time.Hour))
		db := &bgSweepBatchFakeDB{
			expiredGrants: []sqlc.BreakGlassGrant{g1},
			instancesAnyState: map[[2]string]sqlc.AgentInstance{
				{"tnt_1", "ins_1"}: {ID: "ins_1", TenantID: "tnt_1", Name: "alpha"},
			},
			usersByID: map[string]sqlc.User{},
		}
		bm := &tenantDelBatchMailer{}
		svc := NewBreakGlassService(
			bothScopeMockStore{q: sqlc.New(db)},
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			notify.New(bm, tr, "https://console.example.test"),
			nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)),
		)
		err := svc.Sweep(t.Context(), now)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("Sweep err = %v, want pgx.ErrNoRows", err)
		}
		if db.createNotifBatches.Load() != 0 || db.insertAuditBatches.Load() != 0 || len(bm.batches) != 0 {
			t.Fatalf("expected zero side effects on missing user: notifs=%d audits=%d mails=%d",
				db.createNotifBatches.Load(), db.insertAuditBatches.Load(), len(bm.batches))
		}
	})

	t.Run("QualificationSweepReusesFetchedUsersWithoutDuplicateGetUser", func(t *testing.T) {
		t.Parallel()
		const gid = "bkg_01m905xemfyzgvfw5b4q8gkjh8"
		g := makeTestBreakGlassGrant(gid, "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req", domain.BreakGlassActive, now.Add(-5*time.Minute))
		g.Kind = domain.GrantKindShare
		db := &bgSweepBatchFakeDB{
			disqualifiedPages: map[string][]sqlc.ListDisqualifiedActiveBreakGlassGrantsRow{
				"": {{TenantID: "tnt_1", ID: gid}},
			},
			grantsForUpdate: map[[2]string]sqlc.BreakGlassGrant{
				{"tnt_1", gid}: g,
			},
			instancesAnyState: map[[2]string]sqlc.AgentInstance{
				{"tnt_1", "ins_1"}: {ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_owner", Name: "alpha", State: string(domain.StateRunning)},
			},
			usersByID: map[string]sqlc.User{
				"usr_req":   {ID: "usr_req", Name: "Req", Email: "req@example.test", Status: "active", Kind: "human", Locale: text("en-US")},
				"usr_owner": {ID: "usr_owner", Name: "Owner", Email: "owner@example.test", Status: "disabled", Kind: "human", Locale: text("en-US")},
			},
			membershipsByKey: map[[2]string]sqlc.Membership{
				{"tnt_1", "usr_req"}: {TenantID: "tnt_1", UserID: "usr_req", Role: "member", Status: "active"},
			},
			projectMemberRolesMap: map[[3]string]string{
				{"tnt_1", "prj_1", "usr_req"}: "project_member",
			},
		}
		bm := &tenantDelBatchMailer{}
		svc := NewBreakGlassService(
			bothScopeMockStore{q: sqlc.New(db)},
			audit.NewRecorder(fixedClock(now)),
			fixedClock(now),
			notify.New(bm, tr, "https://console.example.test"),
			nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)),
		)
		if err := svc.Sweep(t.Context(), now); err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		if got := db.getUserCalls.Load(); got != 2 {
			t.Fatalf("GetUser calls = %d, want 2 (requester + owner fetched once each, reused in notifyUser)", got)
		}
		if len(db.notifs) != 1 || db.notifs[0].Type != "break_glass.share_revoked" || !strings.Contains(db.notifs[0].Body, "alpha") || !strings.Contains(db.notifs[0].Body, "Req") {
			t.Fatalf("unexpected notification: %+v", db.notifs)
		}
	})
}
