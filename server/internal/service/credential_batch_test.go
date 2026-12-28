package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errFakeReadBatchQueued = errors.New("fake: query queued in read batch")

type fakeCaptureDBTX struct {
	queued int
}

func (c *fakeCaptureDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	c.queued++
	return pgconn.CommandTag{}, errFakeReadBatchQueued
}

func (c *fakeCaptureDBTX) Query(context.Context, string, ...any) (pgx.Rows, error) {
	c.queued++
	return nil, errFakeReadBatchQueued
}

func (c *fakeCaptureDBTX) QueryRow(context.Context, string, ...any) pgx.Row {
	c.queued++
	return fakeCaptureRow{}
}

type fakeCaptureRow struct{}

func (fakeCaptureRow) Scan(...any) error { return errFakeReadBatchQueued }

type fakeCredBatchDB struct {
	mu             sync.Mutex
	rows           map[string]sqlc.GetInstanceCredentialIdentityRow
	getQueries     int
	listQueries    int
	listBatchSizes []int
	queryErr       error
	queryRowErr    error
}

func (db *fakeCredBatchDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (db *fakeCredBatchDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if !strings.Contains(query, "-- name: ListInstanceCredentialIdentitiesByIDs ") {
		return nil, fmt.Errorf("unexpected query: %s", query)
	}
	db.listQueries++
	if db.queryErr != nil {
		return nil, db.queryErr
	}
	ids := args[0].([]string)
	db.listBatchSizes = append(db.listBatchSizes, len(ids))
	out := make([]sqlc.GetInstanceCredentialIdentityRow, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if row, ok := db.rows[id]; ok {
			out = append(out, row)
		}
	}
	return &fakeCredRows{rows: out, idx: -1}, nil
}

func (db *fakeCredBatchDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()
	if !strings.Contains(query, "-- name: GetInstanceCredentialIdentity ") {
		return &fakeCredRow{err: fmt.Errorf("unexpected queryrow: %s", query)}
	}
	db.getQueries++
	if db.queryRowErr != nil {
		return &fakeCredRow{err: db.queryRowErr}
	}
	id := args[0].(string)
	row, ok := db.rows[id]
	if !ok {
		return &fakeCredRow{err: pgx.ErrNoRows}
	}
	return &fakeCredRow{row: row}
}

type fakeCredRow struct {
	row sqlc.GetInstanceCredentialIdentityRow
	err error
}

func (r *fakeCredRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	scanCredIdentityRow(r.row, dest...)
	return nil
}

type fakeCredRows struct {
	pgx.Rows
	rows   []sqlc.GetInstanceCredentialIdentityRow
	idx    int
	closed bool
}

func (r *fakeCredRows) Close()     { r.closed = true }
func (r *fakeCredRows) Err() error { return nil }
func (r *fakeCredRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *fakeCredRows) Scan(dest ...any) error {
	scanCredIdentityRow(r.rows[r.idx], dest...)
	return nil
}

func scanCredIdentityRow(row sqlc.GetInstanceCredentialIdentityRow, dest ...any) {
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.ProjectID
	*dest[3].(*string) = row.OwnerID
	*dest[4].(*pgtype.Text) = row.TargetID
	*dest[5].(*pgtype.Text) = row.NodeID
	*dest[6].(*string) = row.State
	*dest[7].(*int32) = row.DataGeneration
	*dest[8].(*string) = row.TunnelCertSerial
	*dest[9].(*string) = row.TunnelCertV1Serial
	*dest[10].(*bool) = row.CapabilityRevocationPending
	*dest[11].(*string) = row.TenantStatus
	*dest[12].(*string) = row.ProjectStatus
	*dest[13].(*string) = row.UserStatus
	*dest[14].(*string) = row.MembershipStatus
	*dest[15].(*bool) = row.OwnerInProject
	*dest[16].(*bool) = row.OnPool
}

type fakeCredBatchStore struct {
	db               *fakeCredBatchDB
	withScopeCount   int
	withScopeTxCount int
	readBatchCount   int
	scopes           []store.Scope
}

func (s *fakeCredBatchStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeCredBatchStore) WithScope(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCount++
	s.scopes = append(s.scopes, sc)
	return fn(sqlc.New(s.db))
}

func (s *fakeCredBatchStore) WithScopeTx(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCount++
	s.scopes = append(s.scopes, sc)
	return fn(sqlc.New(s.db), nil)
}

func (s *fakeCredBatchStore) WithScopeReadBatch(_ context.Context, sc store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if !sc.Platform || !sc.ReadOnly {
		return fmt.Errorf("unexpected scope for read batch: %+v", sc)
	}
	capDB := &fakeCaptureDBTX{}
	capQ := sqlc.New(capDB)
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("step %d is nil", i)
		}
		before := capDB.queued
		err := step(capQ)
		if err != nil && !errors.Is(err, errFakeReadBatchQueued) {
			return err
		}
		if capDB.queued-before > 1 {
			return fmt.Errorf("step %d queued %d queries (max 1)", i, capDB.queued-before)
		}
	}
	s.readBatchCount++
	s.scopes = append(s.scopes, sc)
	repQ := sqlc.New(s.db)
	for _, step := range steps {
		if err := step(repQ); err != nil {
			return err
		}
	}
	return nil
}

func (s *fakeCredBatchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

type fakeCredFallbackStore struct {
	db             *fakeCredBatchDB
	withScopeCount int
}

func (s *fakeCredFallbackStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeCredFallbackStore) WithScope(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries) error) error {
	if !sc.Platform || !sc.ReadOnly {
		return fmt.Errorf("unexpected scope: %+v", sc)
	}
	s.withScopeCount++
	return fn(sqlc.New(s.db))
}

func (s *fakeCredFallbackStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func (s *fakeCredFallbackStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func activeCredIdentityRow(id, serial string) sqlc.GetInstanceCredentialIdentityRow {
	return sqlc.GetInstanceCredentialIdentityRow{
		ID: id, TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_1",
		State: string(domain.StateRunning), TunnelCertSerial: serial,
		TenantStatus: "active", ProjectStatus: "active", UserStatus: "active",
		MembershipStatus: "active", OwnerInProject: true,
	}
}

func TestCredentialServiceResolveCallersBatch(t *testing.T) {
	stopped := activeCredIdentityRow("ins_stopped", "s_stopped")
	stopped.State = string(domain.StateStopped)
	stopping := activeCredIdentityRow("ins_stopping", "s_stopping")
	stopping.State = string(domain.StateStopping)
	revoked := activeCredIdentityRow("ins_revoked", "s_revoked")
	revoked.CapabilityRevocationPending = true
	suspendedTenant := activeCredIdentityRow("ins_tenant_susp", "s_tenant_susp")
	suspendedTenant.TenantStatus = "suspended"
	archivedProject := activeCredIdentityRow("ins_proj_arch", "s_proj_arch")
	archivedProject.ProjectStatus = "archived"
	disabledUser := activeCredIdentityRow("ins_user_off", "s_user_off")
	disabledUser.UserStatus = "disabled"
	inactiveMember := activeCredIdentityRow("ins_mem_off", "s_mem_off")
	inactiveMember.MembershipStatus = "removed"
	notInProject := activeCredIdentityRow("ins_no_proj", "s_no_proj")
	notInProject.OwnerInProject = false

	db := &fakeCredBatchDB{rows: map[string]sqlc.GetInstanceCredentialIdentityRow{
		"ins_ok":          activeCredIdentityRow("ins_ok", "s_cur"),
		"ins_stopped":     stopped,
		"ins_stopping":    stopping,
		"ins_revoked":     revoked,
		"ins_tenant_susp": suspendedTenant,
		"ins_proj_arch":   archivedProject,
		"ins_user_off":    disabledUser,
		"ins_mem_off":     inactiveMember,
		"ins_no_proj":     notInProject,
	}}
	st := &fakeCredBatchStore{db: db}
	svc := NewCredentialService(st, nil)

	callers := []gateway.CredentialCaller{
		{InstanceID: "ins_ok", CertSerial: "s_cur"},
		{InstanceID: "ins_ok", CertSerial: "s_old"},
		{InstanceID: "ins_stopped", CertSerial: "s_stopped"},
		{InstanceID: "ins_stopping", CertSerial: "s_stopping"},
		{InstanceID: "ins_revoked", CertSerial: "s_revoked"},
		{InstanceID: "ins_tenant_susp", CertSerial: "s_tenant_susp"},
		{InstanceID: "ins_proj_arch", CertSerial: "s_proj_arch"},
		{InstanceID: "ins_user_off", CertSerial: "s_user_off"},
		{InstanceID: "ins_mem_off", CertSerial: "s_mem_off"},
		{InstanceID: "ins_no_proj", CertSerial: "s_no_proj"},
		{InstanceID: "ins_missing", CertSerial: "s_missing"},
	}
	got, err := svc.ResolveCallers(t.Context(), callers)
	if err != nil {
		t.Fatalf("ResolveCallers: %v", err)
	}
	if st.readBatchCount != 1 || st.withScopeTxCount != 0 || st.withScopeCount != 0 {
		t.Fatalf("store calls: readBatch=%d withScopeTx=%d withScope=%d, want 1/0/0",
			st.readBatchCount, st.withScopeTxCount, st.withScopeCount)
	}
	if db.listQueries != 1 || db.getQueries != 0 {
		t.Fatalf("SQL queries: list=%d get=%d, want 1/0", db.listQueries, db.getQueries)
	}
	if len(db.listBatchSizes) != 1 || db.listBatchSizes[0] != 10 {
		t.Fatalf("listBatchSizes = %v, want [10] deduplicated IDs", db.listBatchSizes)
	}
	want := map[gateway.CredentialCaller]bool{
		callers[0]:  true,
		callers[1]:  false,
		callers[2]:  false,
		callers[3]:  false,
		callers[4]:  false,
		callers[5]:  false,
		callers[6]:  false,
		callers[7]:  false,
		callers[8]:  false,
		callers[9]:  false,
		callers[10]: false,
	}
	for c, w := range want {
		if got[c] != w {
			t.Errorf("caller %+v: got %v, want %v", c, got[c], w)
		}
	}
}

func TestCredentialServiceResolveCallersBatch256AndChunking(t *testing.T) {
	t.Run("256_distinct_ids_single_query_single_rtt", func(t *testing.T) {
		rows := make(map[string]sqlc.GetInstanceCredentialIdentityRow, 256)
		callers := make([]gateway.CredentialCaller, 0, 260)
		want := make(map[gateway.CredentialCaller]bool, 260)

		for i := range 256 {
			id := fmt.Sprintf("ins_%03d", i)
			serial := fmt.Sprintf("ser_%03d", i)
			c := gateway.CredentialCaller{InstanceID: id, CertSerial: serial}

			switch i % 16 {
			case 1:
				want[c] = false
			case 2:
				rows[id] = activeCredIdentityRow(id, serial+"_rotated")
				want[c] = false
			case 3:
				r := activeCredIdentityRow(id, serial)
				r.CapabilityRevocationPending = true
				rows[id] = r
				want[c] = false
			case 4:
				r := activeCredIdentityRow(id, serial)
				r.TenantStatus = "suspended"
				rows[id] = r
				want[c] = false
			case 5:
				r := activeCredIdentityRow(id, serial)
				r.State = string(domain.StateStopped)
				rows[id] = r
				want[c] = false
			default:
				rows[id] = activeCredIdentityRow(id, serial)
				want[c] = true
			}
			callers = append(callers, c)
		}
		for _, dupIdx := range []int{0, 6, 12, 255} {
			dup := gateway.CredentialCaller{
				InstanceID: fmt.Sprintf("ins_%03d", dupIdx),
				CertSerial: "ser_stale",
			}
			callers = append(callers, dup)
			want[dup] = false
		}

		db := &fakeCredBatchDB{rows: rows}
		st := &fakeCredBatchStore{db: db}
		svc := NewCredentialService(st, nil)

		got, err := svc.ResolveCallers(t.Context(), callers)
		if err != nil {
			t.Fatalf("ResolveCallers(256): %v", err)
		}
		if db.listQueries != 1 || db.getQueries != 0 {
			t.Fatalf("SQL queries: list=%d get=%d, want 1/0", db.listQueries, db.getQueries)
		}
		if st.readBatchCount != 1 || st.withScopeTxCount != 0 || st.withScopeCount != 0 {
			t.Fatalf("RTT/scope calls: readBatch=%d withScopeTx=%d withScope=%d, want 1/0/0",
				st.readBatchCount, st.withScopeTxCount, st.withScopeCount)
		}
		if len(db.listBatchSizes) != 1 || db.listBatchSizes[0] != 256 {
			t.Fatalf("listBatchSizes = %v, want [256]", db.listBatchSizes)
		}
		for c, w := range want {
			if got[c] != w {
				t.Errorf("caller %+v: got %v, want %v", c, got[c], w)
			}
		}
	})

	t.Run("over_256_chunking", func(t *testing.T) {
		const total = 520
		rows := make(map[string]sqlc.GetInstanceCredentialIdentityRow, total)
		callers := make([]gateway.CredentialCaller, 0, total)
		want := make(map[gateway.CredentialCaller]bool, total)

		for i := range total {
			id := fmt.Sprintf("ins_%04d", i)
			serial := fmt.Sprintf("ser_%04d", i)
			c := gateway.CredentialCaller{InstanceID: id, CertSerial: serial}
			switch i {
			case 0, 255, 256, 511, 512, 519:
				switch i {
				case 0:
					want[c] = false
				case 255:
					r := activeCredIdentityRow(id, serial)
					r.CapabilityRevocationPending = true
					rows[id] = r
					want[c] = false
				case 256:
					rows[id] = activeCredIdentityRow(id, "other_serial")
					want[c] = false
				case 511:
					r := activeCredIdentityRow(id, serial)
					r.TenantStatus = "suspended"
					rows[id] = r
					want[c] = false
				case 512:
					r := activeCredIdentityRow(id, serial)
					r.OwnerInProject = false
					rows[id] = r
					want[c] = false
				case 519:
					rows[id] = activeCredIdentityRow(id, serial)
					want[c] = true
				}
			default:
				rows[id] = activeCredIdentityRow(id, serial)
				want[c] = true
			}
			callers = append(callers, c)
		}

		db := &fakeCredBatchDB{rows: rows}
		st := &fakeCredBatchStore{db: db}
		svc := NewCredentialService(st, nil)

		got, err := svc.ResolveCallers(t.Context(), callers)
		if err != nil {
			t.Fatalf("ResolveCallers(%d): %v", total, err)
		}
		if db.listQueries != 3 || db.getQueries != 0 {
			t.Fatalf("SQL queries: list=%d get=%d, want 3/0", db.listQueries, db.getQueries)
		}
		if st.readBatchCount != 3 || st.withScopeTxCount != 0 || st.withScopeCount != 0 {
			t.Fatalf("store calls: readBatch=%d withScopeTx=%d withScope=%d, want 3/0/0",
				st.readBatchCount, st.withScopeTxCount, st.withScopeCount)
		}
		wantSizes := []int{256, 256, 8}
		if len(db.listBatchSizes) != len(wantSizes) {
			t.Fatalf("listBatchSizes = %v, want %v", db.listBatchSizes, wantSizes)
		}
		for i, w := range wantSizes {
			if db.listBatchSizes[i] != w {
				t.Fatalf("chunk %d size = %d, want %d (all=%v)", i, db.listBatchSizes[i], w, db.listBatchSizes)
			}
		}
		for c, w := range want {
			if got[c] != w {
				t.Errorf("caller %+v: got %v, want %v", c, got[c], w)
			}
		}
	})

	t.Run("empty_callers", func(t *testing.T) {
		db := &fakeCredBatchDB{rows: map[string]sqlc.GetInstanceCredentialIdentityRow{}}
		st := &fakeCredBatchStore{db: db}
		svc := NewCredentialService(st, nil)

		got, err := svc.ResolveCallers(t.Context(), nil)
		if err != nil || got != nil {
			t.Fatalf("ResolveCallers(nil) = (%v, %v), want (nil, nil)", got, err)
		}
		if st.readBatchCount != 0 || db.listQueries != 0 {
			t.Fatalf("expected 0 DB calls, got readBatch=%d listQueries=%d", st.readBatchCount, db.listQueries)
		}
	})

	t.Run("db_error_fails_closed", func(t *testing.T) {
		boom := errors.New("postgres unavailable")
		db := &fakeCredBatchDB{queryErr: boom}
		st := &fakeCredBatchStore{db: db}
		svc := NewCredentialService(st, nil)

		got, err := svc.ResolveCallers(t.Context(), []gateway.CredentialCaller{{InstanceID: "ins_1", CertSerial: "s1"}})
		if !errors.Is(err, boom) || got != nil {
			t.Fatalf("ResolveCallers(error) = (%v, %v), want (nil, %v)", got, err, boom)
		}
	})
}

func TestCredentialServiceResolveCallerReadBatch(t *testing.T) {
	t.Run("active_tenant_and_pool_targets", func(t *testing.T) {
		poolRow := activeCredIdentityRow("ins_pool", "s_pool")
		poolRow.OnPool = true
		db := &fakeCredBatchDB{rows: map[string]sqlc.GetInstanceCredentialIdentityRow{
			"ins_tenant": activeCredIdentityRow("ins_tenant", "s_tenant"),
			"ins_pool":   poolRow,
		}}
		st := &fakeCredBatchStore{db: db}
		svc := NewCredentialService(st, nil)

		up, err := svc.ResolveCaller(t.Context(), "ins_tenant", "s_tenant")
		if err != nil {
			t.Fatalf("ResolveCaller(tenant): %v", err)
		}
		if up.TenantID != "tnt_1" || up.ProjectID != "prj_1" || up.UserID != "usr_1" || up.TargetScope != domain.LLMTargetTenant {
			t.Fatalf("unexpected tenant upstream: %+v", up)
		}

		upPool, err := svc.ResolveCaller(t.Context(), "ins_pool", "s_pool")
		if err != nil {
			t.Fatalf("ResolveCaller(pool): %v", err)
		}
		if upPool.TargetScope != domain.LLMTargetPlatform {
			t.Fatalf("pool target scope = %q, want %q", upPool.TargetScope, domain.LLMTargetPlatform)
		}

		if st.readBatchCount != 2 || st.withScopeCount != 0 || st.withScopeTxCount != 0 {
			t.Fatalf("store calls: readBatch=%d withScope=%d withScopeTx=%d, want 2/0/0",
				st.readBatchCount, st.withScopeCount, st.withScopeTxCount)
		}
		if db.getQueries != 2 || db.listQueries != 0 {
			t.Fatalf("SQL queries: get=%d list=%d, want 2/0", db.getQueries, db.listQueries)
		}
	})

	dbBoom := errors.New("connection reset")
	failCases := []struct {
		name      string
		row       *sqlc.GetInstanceCredentialIdentityRow
		serial    string
		dbErr     error
		wantErr   error
		notDenied bool
	}{
		{
			name:    "missing_instance",
			serial:  "s_cur",
			wantErr: gateway.ErrCredentialDenied,
		},
		{
			name:      "db_error_propagated",
			serial:    "s_cur",
			dbErr:     dbBoom,
			wantErr:   dbBoom,
			notDenied: true,
		},
		{
			name: "mismatched_serial",
			row: func() *sqlc.GetInstanceCredentialIdentityRow {
				r := activeCredIdentityRow("ins_1", "s_cur")
				return &r
			}(),
			serial:  "s_old",
			wantErr: gateway.ErrCredentialDenied,
		},
		{
			name: "empty_stored_serial",
			row: func() *sqlc.GetInstanceCredentialIdentityRow {
				r := activeCredIdentityRow("ins_1", "")
				return &r
			}(),
			serial:  "",
			wantErr: gateway.ErrCredentialDenied,
		},
		{
			name: "capability_revocation_pending",
			row: func() *sqlc.GetInstanceCredentialIdentityRow {
				r := activeCredIdentityRow("ins_1", "s_cur")
				r.CapabilityRevocationPending = true
				return &r
			}(),
			serial:  "s_cur",
			wantErr: gateway.ErrCredentialDenied,
		},
		{
			name: "state_stopping",
			row: func() *sqlc.GetInstanceCredentialIdentityRow {
				r := activeCredIdentityRow("ins_1", "s_cur")
				r.State = string(domain.StateStopping)
				return &r
			}(),
			serial:  "s_cur",
			wantErr: gateway.ErrCredentialDenied,
		},
		{
			name: "state_stopped",
			row: func() *sqlc.GetInstanceCredentialIdentityRow {
				r := activeCredIdentityRow("ins_1", "s_cur")
				r.State = string(domain.StateStopped)
				return &r
			}(),
			serial:  "s_cur",
			wantErr: gateway.ErrCredentialDenied,
		},
		{
			name: "tenant_suspended",
			row: func() *sqlc.GetInstanceCredentialIdentityRow {
				r := activeCredIdentityRow("ins_1", "s_cur")
				r.TenantStatus = "suspended"
				return &r
			}(),
			serial:  "s_cur",
			wantErr: gateway.ErrCredentialDenied,
		},
		{
			name: "project_archived",
			row: func() *sqlc.GetInstanceCredentialIdentityRow {
				r := activeCredIdentityRow("ins_1", "s_cur")
				r.ProjectStatus = "archived"
				return &r
			}(),
			serial:  "s_cur",
			wantErr: gateway.ErrCredentialDenied,
		},
		{
			name: "user_disabled",
			row: func() *sqlc.GetInstanceCredentialIdentityRow {
				r := activeCredIdentityRow("ins_1", "s_cur")
				r.UserStatus = "disabled"
				return &r
			}(),
			serial:  "s_cur",
			wantErr: gateway.ErrCredentialDenied,
		},
		{
			name: "membership_inactive",
			row: func() *sqlc.GetInstanceCredentialIdentityRow {
				r := activeCredIdentityRow("ins_1", "s_cur")
				r.MembershipStatus = "removed"
				return &r
			}(),
			serial:  "s_cur",
			wantErr: gateway.ErrCredentialDenied,
		},
		{
			name: "owner_not_in_project",
			row: func() *sqlc.GetInstanceCredentialIdentityRow {
				r := activeCredIdentityRow("ins_1", "s_cur")
				r.OwnerInProject = false
				return &r
			}(),
			serial:  "s_cur",
			wantErr: gateway.ErrCredentialDenied,
		},
	}

	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			rows := map[string]sqlc.GetInstanceCredentialIdentityRow{}
			if tc.row != nil {
				rows[tc.row.ID] = *tc.row
			}
			db := &fakeCredBatchDB{rows: rows, queryRowErr: tc.dbErr}
			st := &fakeCredBatchStore{db: db}
			svc := NewCredentialService(st, nil)

			_, err := svc.ResolveCaller(t.Context(), "ins_1", tc.serial)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ResolveCaller error = %v, want %v", err, tc.wantErr)
			}
			if tc.notDenied && errors.Is(err, gateway.ErrCredentialDenied) {
				t.Fatalf("DB error must not be masked as ErrCredentialDenied: %v", err)
			}
			if st.readBatchCount != 1 || st.withScopeCount != 0 || st.withScopeTxCount != 0 {
				t.Fatalf("store calls: readBatch=%d withScope=%d withScopeTx=%d, want 1/0/0",
					st.readBatchCount, st.withScopeCount, st.withScopeTxCount)
			}
			if db.getQueries != 1 {
				t.Fatalf("getQueries = %d, want 1", db.getQueries)
			}
		})
	}
}

func TestCredentialServiceFallbackStoreWithoutReadBatcher(t *testing.T) {
	db := &fakeCredBatchDB{rows: map[string]sqlc.GetInstanceCredentialIdentityRow{
		"ins_1": activeCredIdentityRow("ins_1", "s_1"),
	}}
	st := &fakeCredFallbackStore{db: db}
	svc := NewCredentialService(st, nil)

	if _, err := svc.ResolveCaller(t.Context(), "ins_1", "s_1"); err != nil {
		t.Fatalf("ResolveCaller fallback: %v", err)
	}
	got, err := svc.ResolveCallers(t.Context(), []gateway.CredentialCaller{{InstanceID: "ins_1", CertSerial: "s_1"}})
	if err != nil {
		t.Fatalf("ResolveCallers fallback: %v", err)
	}
	if !got[gateway.CredentialCaller{InstanceID: "ins_1", CertSerial: "s_1"}] {
		t.Fatalf("expected caller valid via fallback store, got %+v", got)
	}
	if st.withScopeCount != 2 {
		t.Fatalf("withScopeCount = %d, want 2", st.withScopeCount)
	}
}
