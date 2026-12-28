package service

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeCredBatchDB struct {
	mu      sync.Mutex
	rows    map[string]sqlc.GetInstanceCredentialIdentityRow
	queries int
}

func (db *fakeCredBatchDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (db *fakeCredBatchDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}

func (db *fakeCredBatchDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()
	if !strings.Contains(query, "-- name: GetInstanceCredentialIdentity ") {
		return &fakeCredRow{err: pgx.ErrNoRows}
	}
	db.queries++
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
	*dest[0].(*string) = r.row.ID
	*dest[1].(*string) = r.row.TenantID
	*dest[2].(*string) = r.row.ProjectID
	*dest[3].(*string) = r.row.OwnerID
	*dest[4].(*pgtype.Text) = r.row.TargetID
	*dest[5].(*pgtype.Text) = r.row.NodeID
	*dest[6].(*string) = r.row.State
	*dest[7].(*int32) = r.row.DataGeneration
	*dest[8].(*string) = r.row.TunnelCertSerial
	*dest[9].(*string) = r.row.TunnelCertV1Serial
	*dest[10].(*bool) = r.row.CapabilityRevocationPending
	*dest[11].(*string) = r.row.TenantStatus
	*dest[12].(*string) = r.row.ProjectStatus
	*dest[13].(*string) = r.row.UserStatus
	*dest[14].(*string) = r.row.MembershipStatus
	*dest[15].(*bool) = r.row.OwnerInProject
	*dest[16].(*bool) = r.row.OnPool
	return nil
}

type fakeCredBatchStore struct {
	db      *fakeCredBatchDB
	txCount int
}

func (s *fakeCredBatchStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeCredBatchStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeCredBatchStore) WithScopeTx(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if !sc.Platform || !sc.ReadOnly {
		return pgx.ErrTxClosed
	}
	s.txCount++
	return fn(sqlc.New(s.db), nil)
}

func (s *fakeCredBatchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func TestCredentialServiceResolveCallersBatch(t *testing.T) {
	activeRow := func(id, serial string) sqlc.GetInstanceCredentialIdentityRow {
		return sqlc.GetInstanceCredentialIdentityRow{
			ID: id, TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_1",
			State: "running", TunnelCertSerial: serial,
			TenantStatus: "active", ProjectStatus: "active", UserStatus: "active",
			MembershipStatus: "active", OwnerInProject: true,
		}
	}
	stopped := activeRow("ins_stopped", "s_stopped")
	stopped.State = "stopped"
	revoked := activeRow("ins_revoked", "s_revoked")
	revoked.CapabilityRevocationPending = true

	db := &fakeCredBatchDB{rows: map[string]sqlc.GetInstanceCredentialIdentityRow{
		"ins_ok":      activeRow("ins_ok", "s_cur"),
		"ins_stopped": stopped,
		"ins_revoked": revoked,
	}}
	st := &fakeCredBatchStore{db: db}
	svc := NewCredentialService(st, nil)

	callers := []gateway.CredentialCaller{
		{InstanceID: "ins_ok", CertSerial: "s_cur"},
		{InstanceID: "ins_ok", CertSerial: "s_old"},
		{InstanceID: "ins_stopped", CertSerial: "s_stopped"},
		{InstanceID: "ins_revoked", CertSerial: "s_revoked"},
		{InstanceID: "ins_missing", CertSerial: "s_missing"},
	}
	got, err := svc.ResolveCallers(t.Context(), callers)
	if err != nil {
		t.Fatalf("ResolveCallers: %v", err)
	}
	if st.txCount != 1 {
		t.Fatalf("txCount = %d, want 1", st.txCount)
	}
	if db.queries != 4 {
		t.Fatalf("queries = %d, want 4 deduplicated instance lookups", db.queries)
	}
	want := map[gateway.CredentialCaller]bool{
		callers[0]: true,
		callers[1]: false,
		callers[2]: false,
		callers[3]: false,
		callers[4]: false,
	}
	for c, w := range want {
		if got[c] != w {
			t.Errorf("caller %+v: got %v, want %v", c, got[c], w)
		}
	}
}
