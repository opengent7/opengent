package service

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type sandboxRenewTestDB struct {
	inst sqlc.AgentInstance
}

func (*sandboxRenewTestDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (*sandboxRenewTestDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &secretEmptyRows{}, nil
}

func (d *sandboxRenewTestDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	if strings.Contains(query, "agent_instances") {
		return sandboxRenewInstanceRow{inst: d.inst}
	}
	return secretSingleRow{err: pgx.ErrNoRows}
}

type sandboxRenewInstanceRow struct {
	inst sqlc.AgentInstance
}

func (r sandboxRenewInstanceRow) Scan(dest ...any) error {
	v := reflect.ValueOf(r.inst)
	for i := range dest {
		if i < v.NumField() {
			reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
		}
	}
	return nil
}

type sandboxRenewTestStore struct{ db *sandboxRenewTestDB }

func (s *sandboxRenewTestStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *sandboxRenewTestStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *sandboxRenewTestStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *sandboxRenewTestStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestSandboxRenewerPassesDataClassAndProjectID(t *testing.T) {
	inst := sqlc.AgentInstance{
		ID:        "ins_eph_1",
		TenantID:  "tnt_1",
		ProjectID: "prj_1",
		State:     string(domain.StateRunning),
		DataClass: domain.DataClassEphemeral,
	}
	var got provider.Instance
	renewer := NewSandboxRenewer(
		&sandboxRenewTestStore{db: &sandboxRenewTestDB{inst: inst}},
		[]string{domain.SandboxDriverVercel},
		func(_ context.Context, p provider.Instance) error {
			got = p
			return nil
		},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	renewer.renewRow(context.Background(), sqlc.ListRenewableSandboxInstancesRow{
		ID:       inst.ID,
		TenantID: inst.TenantID,
		TargetID: "tgt_vercel_1",
	})
	if got.ID != inst.ID || got.TenantID != inst.TenantID || got.ProjectID != inst.ProjectID ||
		got.TargetID != "tgt_vercel_1" || got.DataClass != domain.DataClassEphemeral {
		t.Fatalf("renew received %+v, want DataClass=%q ProjectID=%q", got, domain.DataClassEphemeral, inst.ProjectID)
	}
}
