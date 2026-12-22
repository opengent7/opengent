package lifecycle

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type capSyncTestDB struct {
	inst               sqlc.AgentInstance
	clearedCapRestart  bool
	clearedPolRestart  bool
	setManagedPolCalls int
	lastDesiredDigest  string
	lastAppliedDigest  string
	lastClearPolicy    bool
}

func (d *capSyncTestDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "capability_restart_required_at = NULL"):
		d.clearedCapRestart = true
		d.inst.CapabilityRestartRequiredAt = pgtype.Timestamptz{}
	case strings.Contains(query, "policy_restart_required_at = NULL"):
		d.clearedPolRestart = true
		d.inst.PolicyRestartRequiredAt = pgtype.Timestamptz{}
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (*capSyncTestDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, nil
}

func (d *capSyncTestDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "FOR UPDATE"):
		return capSyncInstRow{inst: d.inst}
	case strings.Contains(query, "SET capability_sync_revision"):
		d.inst.CapabilitySyncRevision = args[1].(int64)
		return capSyncInt64Row{v: 1}
	case strings.Contains(query, "SET desired_managed_policy_digest = $1"):
		d.setManagedPolCalls++
		d.lastDesiredDigest, _ = args[0].(string)
		d.lastAppliedDigest, _ = args[1].(string)
		d.lastClearPolicy, _ = args[2].(bool)
		d.inst.DesiredManagedPolicyDigest = d.lastDesiredDigest
		d.inst.AppliedManagedPolicyDigest = d.lastAppliedDigest
		if d.lastClearPolicy {
			d.clearedPolRestart = true
			d.inst.PolicyRestartRequiredAt = pgtype.Timestamptz{}
		}
		return capSyncInstRow{inst: d.inst}
	default:
		return capSyncErrRow{err: pgx.ErrNoRows}
	}
}

type capSyncInstRow struct{ inst sqlc.AgentInstance }

func (r capSyncInstRow) Scan(dest ...any) error {
	v := reflect.ValueOf(r.inst)
	for i := range dest {
		if i < v.NumField() {
			reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
		}
	}
	return nil
}

type capSyncInt64Row struct{ v int64 }

func (r capSyncInt64Row) Scan(dest ...any) error {
	*dest[0].(*int64) = r.v
	return nil
}

type capSyncErrRow struct{ err error }

func (r capSyncErrRow) Scan(...any) error { return r.err }

type capSyncTestStore struct{ db *capSyncTestDB }

func (s *capSyncTestStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *capSyncTestStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestCapabilitySyncNeverClearsPolicyRestartRequired(t *testing.T) {
	now := time.Now().UTC()
	inst := sqlc.AgentInstance{
		ID:                          "ins_cap_1",
		TenantID:                    "tnt_1",
		State:                       string(domain.StateRunning),
		RuntimeRunOpID:              pgtype.Text{String: "op_run_1", Valid: true},
		DeliveredDirectMcpRunOpID:   pgtype.Text{String: "op_run_1", Valid: true},
		CapabilityRestartRequiredAt: pgtype.Timestamptz{Time: now, Valid: true},
		PolicyRestartRequiredAt:     pgtype.Timestamptz{Time: now, Valid: true},
		DesiredManagedPolicyDigest:  "digest_same",
		AppliedManagedPolicyDigest:  "digest_same",
		CapabilitySyncRevision:      1,
	}
	db := &capSyncTestDB{inst: inst}
	c := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:  &capSyncTestStore{db: db},
	})

	restarted, applied, err := c.applyCapabilitySyncResult(
		context.Background(),
		inst,
		2,
		[]string{},
		[]string{},
		ConfigOptions{MCPGateway: true},
		false,
	)
	if err != nil || restarted || !applied {
		t.Fatalf("applyCapabilitySyncResult = (restarted=%v applied=%v err=%v), want (false, true, nil)", restarted, applied, err)
	}
	if !db.clearedCapRestart {
		t.Fatal("expected capability_restart_required_at to be cleared when no capability restart is needed")
	}
	if db.clearedPolRestart || !db.inst.PolicyRestartRequiredAt.Valid {
		t.Fatal("capability sync MUST NEVER clear policy_restart_required_at")
	}
}

func TestShouldClearPolicyRestartRequiredMatrix(t *testing.T) {
	cases := []struct {
		name                 string
		expectedRunOpID      string
		appliedPolicyRunOpID string
		desiredDigest        string
		appliedDigest        string
		want                 bool
	}{
		{
			name:                 "exact active op and matching digest clears",
			expectedRunOpID:      "op_active_1",
			appliedPolicyRunOpID: "op_active_1",
			desiredDigest:        "sha_v2",
			appliedDigest:        "sha_v2",
			want:                 true,
		},
		{
			name:                 "warm adopt run id and matching digest clears",
			expectedRunOpID:      "op_warm_prev",
			appliedPolicyRunOpID: "op_warm_prev",
			desiredDigest:        "sha_v1",
			appliedDigest:        "sha_v1",
			want:                 true,
		},
		{
			name:                 "initial empty desired digest with matching op clears",
			expectedRunOpID:      "op_active_1",
			appliedPolicyRunOpID: "op_active_1",
			desiredDigest:        "",
			appliedDigest:        "sha_v1",
			want:                 true,
		},
		{
			name:                 "matching op but mismatched digest does NOT clear",
			expectedRunOpID:      "op_active_1",
			appliedPolicyRunOpID: "op_active_1",
			desiredDigest:        "sha_v2",
			appliedDigest:        "sha_v1",
			want:                 false,
		},
		{
			name:                 "stale previous run op id with matching digest does NOT clear",
			expectedRunOpID:      "op_active_2",
			appliedPolicyRunOpID: "op_old_1",
			desiredDigest:        "sha_v2",
			appliedDigest:        "sha_v2",
			want:                 false,
		},
		{
			name:                 "empty appliedPolicyRunOpID does NOT clear",
			expectedRunOpID:      "op_active_1",
			appliedPolicyRunOpID: "",
			desiredDigest:        "sha_v1",
			appliedDigest:        "sha_v1",
			want:                 false,
		},
		{
			name:                 "empty expectedRunOpID does NOT clear",
			expectedRunOpID:      "",
			appliedPolicyRunOpID: "op_active_1",
			desiredDigest:        "sha_v1",
			appliedDigest:        "sha_v1",
			want:                 false,
		},
		{
			name:                 "boot prefix appliedPolicyRunOpID rejected",
			expectedRunOpID:      oginit.BootRunPrefix + "123",
			appliedPolicyRunOpID: oginit.BootRunPrefix + "123",
			desiredDigest:        "sha_v1",
			appliedDigest:        "sha_v1",
			want:                 false,
		},
		{
			name:                 "empty appliedDigest does NOT clear",
			expectedRunOpID:      "op_active_1",
			appliedPolicyRunOpID: "op_active_1",
			desiredDigest:        "sha_v1",
			appliedDigest:        "",
			want:                 false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldClearPolicyRestartRequired(tc.expectedRunOpID, tc.appliedPolicyRunOpID, tc.desiredDigest, tc.appliedDigest); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConfirmAppliedPolicyStateTx(t *testing.T) {
	now := time.Now().UTC()

	t.Run("stale generation does not touch DB", func(t *testing.T) {
		db := &capSyncTestDB{inst: sqlc.AgentInstance{
			ID: "ins_1", TenantID: "tnt_1",
			DesiredManagedPolicyDigest: "sha_v2",
			AppliedManagedPolicyDigest: "sha_v1",
			PolicyRestartRequiredAt:    pgtype.Timestamptz{Time: now, Valid: true},
		}}
		cleared, err := confirmAppliedPolicyStateTx(context.Background(), sqlc.New(db), db.inst, "op_new", "op_stale", "sha_v2")
		if err != nil || cleared || db.setManagedPolCalls != 0 || !db.inst.PolicyRestartRequiredAt.Valid {
			t.Fatalf("stale generation must not update or clear: cleared=%v calls=%d err=%v", cleared, db.setManagedPolCalls, err)
		}
	})

	t.Run("matching generation with mismatched digest updates applied without clearing restart", func(t *testing.T) {
		db := &capSyncTestDB{inst: sqlc.AgentInstance{
			ID: "ins_1", TenantID: "tnt_1",
			DesiredManagedPolicyDigest: "sha_v3",
			AppliedManagedPolicyDigest: "sha_v1",
			PolicyRestartRequiredAt:    pgtype.Timestamptz{Time: now, Valid: true},
		}}
		cleared, err := confirmAppliedPolicyStateTx(context.Background(), sqlc.New(db), db.inst, "op_run_2", "op_run_2", "sha_v2")
		if err != nil || cleared || db.setManagedPolCalls != 1 || db.lastAppliedDigest != "sha_v2" || !db.inst.PolicyRestartRequiredAt.Valid {
			t.Fatalf("mismatched digest must keep restart required: cleared=%v calls=%d inst=%+v err=%v", cleared, db.setManagedPolCalls, db.inst, err)
		}
	})

	t.Run("matching generation and matching digest clears restart required", func(t *testing.T) {
		db := &capSyncTestDB{inst: sqlc.AgentInstance{
			ID: "ins_1", TenantID: "tnt_1",
			DesiredManagedPolicyDigest: "sha_v2",
			AppliedManagedPolicyDigest: "sha_v1",
			PolicyRestartRequiredAt:    pgtype.Timestamptz{Time: now, Valid: true},
		}}
		cleared, err := confirmAppliedPolicyStateTx(context.Background(), sqlc.New(db), db.inst, "op_run_2", "op_run_2", "sha_v2")
		if err != nil || !cleared || db.setManagedPolCalls != 1 || db.inst.PolicyRestartRequiredAt.Valid {
			t.Fatalf("matching generation + digest must clear restart required: cleared=%v calls=%d inst=%+v err=%v", cleared, db.setManagedPolCalls, db.inst, err)
		}
	})
}
