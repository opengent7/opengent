package lifecycle

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type structRow struct {
	vals []any
}

func (r structRow) Scan(dest ...any) error {
	if len(dest) != len(r.vals) {
		return errors.New("column count mismatch")
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(r.vals[i]))
	}
	return nil
}

func structValues(v any) []any {
	rv := reflect.ValueOf(v)
	out := make([]any, rv.NumField())
	for i := range rv.NumField() {
		out[i] = rv.Field(i).Interface()
	}
	return out
}

type fakeEphemeralPurgeDB struct {
	inst    sqlc.AgentInstance
	lease   sqlc.EphemeralInstanceLease
	mutated bool
}

func (f *fakeEphemeralPurgeDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	f.mutated = true
	return pgconn.CommandTag{}, errors.New("unexpected Exec on stale proof")
}

func (f *fakeEphemeralPurgeDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (f *fakeEphemeralPurgeDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM agent_instances"):
		return structRow{vals: structValues(f.inst)}
	case strings.Contains(sql, "FROM ephemeral_instance_leases"):
		return structRow{vals: structValues(f.lease)}
	default:
		f.mutated = true
		return structRow{}
	}
}

func TestCommitVerifiedEphemeralPurgeInTxRejectsStaleInstanceIdentity(t *testing.T) {
	cases := []struct {
		name          string
		instTarget    string
		instGen       int32
		leaseTarget   string
		leaseGen      int32
		leaseHandle   string
		proofTarget   string
		proofGen      int32
		proofHandle   string
		wantErrSubstr string
	}{
		{
			name:          "stale proof target vs locked instance",
			instTarget:    "tgt_B",
			instGen:       1,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_A",
			proofGen:      1,
			wantErrSubstr: "target mismatch",
		},
		{
			name:          "stale proof generation vs locked instance",
			instTarget:    "tgt_A",
			instGen:       2,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_A",
			proofGen:      1,
			wantErrSubstr: "generation mismatch",
		},
		{
			name:          "stale lease target vs locked instance",
			instTarget:    "tgt_B",
			instGen:       1,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_B",
			proofGen:      1,
			wantErrSubstr: "stale target",
		},
		{
			name:          "stale lease generation vs locked instance",
			instTarget:    "tgt_A",
			instGen:       2,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_A",
			proofGen:      2,
			wantErrSubstr: "stale generation",
		},
		{
			name:          "mismatched provider handle",
			instTarget:    "tgt_A",
			instGen:       1,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			leaseHandle:   "sbx_old",
			proofTarget:   "tgt_A",
			proofGen:      1,
			proofHandle:   "sbx_new",
			wantErrSubstr: "provider handle mismatch",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeEphemeralPurgeDB{
				inst: sqlc.AgentInstance{
					ID:             "ins_1",
					TenantID:       "tnt_1",
					State:          string(domain.StateDeleting),
					TargetID:       pgtype.Text{String: tc.instTarget, Valid: tc.instTarget != ""},
					DataGeneration: tc.instGen,
				},
				lease: sqlc.EphemeralInstanceLease{
					ID:                      "epl_1",
					TenantID:                "tnt_1",
					InstanceID:              "ins_1",
					OwnerKind:               domain.EphemeralOwnerRuntimeVerification,
					OwnerRefID:              "ver_1",
					State:                   domain.EphemeralLeaseDeleting,
					ProviderHandle:          tc.leaseHandle,
					TargetID:                tc.leaseTarget,
					DataGeneration:          tc.leaseGen,
					CurrentDeleteAttemptID:  "op_1.1",
					VerifiedDeleteAttemptID: "op_1.1",
				},
			}

			q := sqlc.New(db)
			_, committed, err := CommitVerifiedEphemeralPurgeInTx(context.Background(), q, EphemeralPurgeCommitParams{
				TenantID:       "tnt_1",
				InstanceID:     "ins_1",
				TargetID:       tc.proofTarget,
				ProviderHandle: tc.proofHandle,
				DataGeneration: tc.proofGen,
				AttemptID:      "op_1.1",
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErrSubstr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErrSubstr)
			}
			if committed {
				t.Fatal("stale proof must never report committed=true")
			}
			if db.mutated {
				t.Fatal("stale proof must not issue any lease or instance mutation")
			}
		})
	}
}
