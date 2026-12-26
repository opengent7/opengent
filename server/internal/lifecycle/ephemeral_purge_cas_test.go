package lifecycle

import (
	"context"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type structRow struct {
	vals []any
	err  error
}

func (r structRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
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
	inst               sqlc.AgentInstance
	lease              sqlc.EphemeralInstanceLease
	leaseMissing       bool
	instanceUpdated    bool
	leasePurgeUpdated  bool
	cacheNotified      bool
	unexpectedMutation bool
}

func (f *fakeEphemeralPurgeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "pg_notify") {
		f.cacheNotified = true
		return pgconn.CommandTag{}, nil
	}
	f.unexpectedMutation = true
	return pgconn.CommandTag{}, errors.New("unexpected Exec")
}

func (f *fakeEphemeralPurgeDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (f *fakeEphemeralPurgeDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "UPDATE agent_instances"):
		f.instanceUpdated = true
		updated := f.inst
		updated.State = string(domain.StatePurged)
		return structRow{vals: structValues(updated)}
	case strings.Contains(sql, "UPDATE ephemeral_instance_leases"):
		f.leasePurgeUpdated = true
		updated := f.lease
		updated.State = domain.EphemeralLeasePurged
		return structRow{vals: structValues(updated)}
	case strings.Contains(sql, "FROM agent_instances"):
		return structRow{vals: structValues(f.inst)}
	case strings.Contains(sql, "FROM ephemeral_instance_leases"):
		if f.leaseMissing {
			return structRow{err: pgx.ErrNoRows}
		}
		return structRow{vals: structValues(f.lease)}
	default:
		f.unexpectedMutation = true
		return structRow{err: errors.New("unexpected query: " + sql)}
	}
}

func TestCommitVerifiedEphemeralPurgeInTxBoundaryMatrix(t *testing.T) {
	cases := []struct {
		name               string
		instState          domain.InstanceState
		instTarget         string
		instGen            int32
		leaseMissing       bool
		leaseState         string
		leaseTarget        string
		leaseGen           int32
		leaseHandle        string
		proofTarget        string
		proofGen           int32
		proofHandle        string
		wantErrSubstr      string
		wantCommitted      bool
		wantInstanceUpdate bool
		wantLeaseUpdate    bool
	}{
		{
			name:          "deleting lease: stale proof target vs locked instance",
			instState:     domain.StateDeleting,
			instTarget:    "tgt_B",
			instGen:       1,
			leaseState:    domain.EphemeralLeaseDeleting,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_A",
			proofGen:      1,
			wantErrSubstr: "target mismatch",
		},
		{
			name:          "deleting lease: stale proof generation vs locked instance",
			instState:     domain.StateDeleting,
			instTarget:    "tgt_A",
			instGen:       2,
			leaseState:    domain.EphemeralLeaseDeleting,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_A",
			proofGen:      1,
			wantErrSubstr: "generation mismatch",
		},
		{
			name:          "deleting lease: stale lease target vs locked instance",
			instState:     domain.StateDeleting,
			instTarget:    "tgt_B",
			instGen:       1,
			leaseState:    domain.EphemeralLeaseDeleting,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_B",
			proofGen:      1,
			wantErrSubstr: "stale target",
		},
		{
			name:          "deleting lease: stale lease generation vs locked instance",
			instState:     domain.StateDeleting,
			instTarget:    "tgt_A",
			instGen:       2,
			leaseState:    domain.EphemeralLeaseDeleting,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_A",
			proofGen:      2,
			wantErrSubstr: "stale generation",
		},
		{
			name:          "deleting lease: mismatched provider handle",
			instState:     domain.StateDeleting,
			instTarget:    "tgt_A",
			instGen:       1,
			leaseState:    domain.EphemeralLeaseDeleting,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			leaseHandle:   "sbx_old",
			proofTarget:   "tgt_A",
			proofGen:      1,
			proofHandle:   "sbx_new",
			wantErrSubstr: "provider handle mismatch",
		},
		{
			name:          "missing lease: stale proof target rejected before write",
			instState:     domain.StateDeleting,
			instTarget:    "tgt_B",
			instGen:       2,
			leaseMissing:  true,
			proofTarget:   "tgt_A",
			proofGen:      1,
			wantErrSubstr: "target mismatch",
		},
		{
			name:          "missing lease: placed instance rejected fail-closed",
			instState:     domain.StateDeleting,
			instTarget:    "tgt_A",
			instGen:       1,
			leaseMissing:  true,
			proofTarget:   "tgt_A",
			proofGen:      1,
			wantErrSubstr: "ephemeral lease missing for placed instance",
		},
		{
			name:               "missing lease: unplaced instance allowed to purge",
			instState:          domain.StateDeleting,
			instTarget:         "",
			instGen:            0,
			leaseMissing:       true,
			proofTarget:        "",
			proofGen:           0,
			wantInstanceUpdate: true,
		},
		{
			name:          "purged lease: stale proof target rejected before instance backfill",
			instState:     domain.StateDeleting,
			instTarget:    "tgt_B",
			instGen:       2,
			leaseState:    domain.EphemeralLeasePurged,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_A",
			proofGen:      1,
			wantErrSubstr: "target mismatch",
		},
		{
			name:          "purged lease: stale lease generation rejected before instance backfill",
			instState:     domain.StateDeleting,
			instTarget:    "tgt_A",
			instGen:       2,
			leaseState:    domain.EphemeralLeasePurged,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_A",
			proofGen:      2,
			wantErrSubstr: "stale generation",
		},
		{
			name:               "purged lease: matching target and generation backfills instance purged",
			instState:          domain.StateDeleting,
			instTarget:         "tgt_A",
			instGen:            1,
			leaseState:         domain.EphemeralLeasePurged,
			leaseTarget:        "tgt_A",
			leaseGen:           1,
			leaseHandle:        "sbx_1",
			proofTarget:        "tgt_A",
			proofGen:           1,
			proofHandle:        "sbx_1",
			wantInstanceUpdate: true,
		},
		{
			name:          "cleanup_required lease: rejected without marking instance purged",
			instState:     domain.StateDeleting,
			instTarget:    "tgt_A",
			instGen:       1,
			leaseState:    domain.EphemeralLeaseCleanupRequired,
			leaseTarget:   "tgt_A",
			leaseGen:      1,
			proofTarget:   "tgt_A",
			proofGen:      1,
			wantErrSubstr: "requires manual cleanup",
		},
		{
			name:               "deleting lease: matching target, generation, and handle commits purge",
			instState:          domain.StateDeleting,
			instTarget:         "tgt_A",
			instGen:            1,
			leaseState:         domain.EphemeralLeaseDeleting,
			leaseTarget:        "tgt_A",
			leaseGen:           1,
			leaseHandle:        "sbx_1",
			proofTarget:        "tgt_A",
			proofGen:           1,
			proofHandle:        "sbx_1",
			wantCommitted:      true,
			wantInstanceUpdate: true,
			wantLeaseUpdate:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeEphemeralPurgeDB{
				inst: sqlc.AgentInstance{
					ID:             "ins_1",
					TenantID:       "tnt_1",
					State:          string(tc.instState),
					TargetID:       pgtype.Text{String: tc.instTarget, Valid: tc.instTarget != ""},
					DataGeneration: tc.instGen,
				},
				leaseMissing: tc.leaseMissing,
				lease: sqlc.EphemeralInstanceLease{
					ID:                      "epl_1",
					TenantID:                "tnt_1",
					InstanceID:              "ins_1",
					OwnerKind:               domain.EphemeralOwnerRuntimeVerification,
					OwnerRefID:              "ver_1",
					State:                   tc.leaseState,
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
			if tc.wantErrSubstr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrSubstr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErrSubstr)
				}
			} else if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if committed != tc.wantCommitted {
				t.Fatalf("committed = %v, want %v", committed, tc.wantCommitted)
			}
			if db.instanceUpdated != tc.wantInstanceUpdate {
				t.Fatalf("instanceUpdated = %v, want %v", db.instanceUpdated, tc.wantInstanceUpdate)
			}
			if db.leasePurgeUpdated != tc.wantLeaseUpdate {
				t.Fatalf("leasePurgeUpdated = %v, want %v", db.leasePurgeUpdated, tc.wantLeaseUpdate)
			}
			if db.cacheNotified != tc.wantInstanceUpdate {
				t.Fatalf("cacheNotified = %v, want %v", db.cacheNotified, tc.wantInstanceUpdate)
			}
			if db.unexpectedMutation {
				t.Fatal("unexpected database mutation")
			}
		})
	}
}

type nodeCapOnlyProvider struct{}

func (nodeCapOnlyProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Nodes: true}
}
func (nodeCapOnlyProvider) Ensure(context.Context, provider.EnsureRequest) error { return nil }
func (nodeCapOnlyProvider) Stop(context.Context, provider.StopRequest) error     { return nil }
func (nodeCapOnlyProvider) Delete(context.Context, provider.DeleteRequest) error { return nil }
func (nodeCapOnlyProvider) Dial(context.Context, provider.Instance, uint32) (net.Conn, error) {
	return nil, errors.New("not implemented")
}

func TestControllerBreakGlassRevokeAndAbortFailClosedWithoutNodeID(t *testing.T) {
	c := &Controller{o: Options{ProviderFor: func(context.Context, sqlc.AgentInstance) Provider { return nodeCapOnlyProvider{} }}}
	unplaced := sqlc.AgentInstance{
		ID:       "ins_1",
		TenantID: "tnt_1",
		State:    string(domain.StateRunning),
	}
	if err := c.RevokeBreakGlassSessions(context.Background(), unplaced, "opengent-break-glass-bkg_01234567890123456789012345"); err == nil {
		t.Fatal("RevokeBreakGlassSessions must return retryable error when node placement is missing")
	}
	if err := c.AbortBreakGlassPairing(context.Background(), unplaced, "pair_1"); err == nil {
		t.Fatal("AbortBreakGlassPairing must return retryable error when node placement is missing")
	}
}
