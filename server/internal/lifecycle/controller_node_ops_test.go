package lifecycle

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type dataClaimDB struct {
	sqlc.DBTX
	op       sqlc.Operation
	previous sqlc.Operation
	claims   int
	miss     bool
}

func (db *dataClaimDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "GetOperation"):
		return reliabilityOperationRow{op: db.previous}
	case strings.Contains(query, "LockOperation"):
		return reliabilityOperationRow{op: db.op}
	case strings.Contains(query, "MarkInstanceDataDispatched"):
		db.claims++
		if db.miss {
			return reliabilityRow{err: pgx.ErrNoRows}
		}
		if args[0] != db.op.ID || args[1] != db.op.TenantID || args[2] != db.op.InstanceID {
			return reliabilityRow{err: errors.New("wrong owner or instance in data CAS")}
		}
		return reliabilityInstanceRow{}
	default:
		return reliabilityRow{err: errors.New("unexpected query: " + query)}
	}
}

func TestAuthorizeNodeData(t *testing.T) {
	owner, prior := ids.New(ids.Operation), ids.New(ids.Operation)
	for _, tc := range []struct {
		name       string
		change     func(*sqlc.Operation, *sqlc.AgentInstance, *provider.EnsureRequest)
		wantCreate bool
		wantOwner  string
		wantClaims int
	}{
		{"first create", nil, true, owner, 1},
		{"previously dispatched legacy create", func(op *sqlc.Operation, _ *sqlc.AgentInstance, _ *provider.EnsureRequest) { op.EnsureDispatched = true }, false, owner, 1},
		{"existing unclaimed storage", func(op *sqlc.Operation, _ *sqlc.AgentInstance, r *provider.EnsureRequest) {
			op.Type = OpStart
			r.AllowCreateData = false
		}, false, owner, 1},
		{"ambiguous retry", func(op *sqlc.Operation, i *sqlc.AgentInstance, _ *provider.EnsureRequest) {
			op.EnsureDispatched = true
			i.DataDispatched = true
			i.DataOwnerOpID = owner
		}, false, owner, 0},
		{"later verifier", func(op *sqlc.Operation, i *sqlc.AgentInstance, r *provider.EnsureRequest) {
			op.Type = OpRetry
			i.DataDispatched = true
			i.DataOwnerOpID = prior
			r.AllowCreateData = false
		}, false, prior, 0},
		{"verified wake", func(op *sqlc.Operation, i *sqlc.AgentInstance, r *provider.EnsureRequest) {
			op.Type = OpStart
			i.DataDispatched = true
			i.DataVerified = true
			i.DataOwnerOpID = prior
			r.AllowCreateData = false
		}, false, prior, 0},
		{"snapshot", func(op *sqlc.Operation, _ *sqlc.AgentInstance, _ *provider.EnsureRequest) {
			op.Phase = phaseSnapshotEnsure
		}, false, owner, 1},
		{"in place repair", func(_ *sqlc.Operation, _ *sqlc.AgentInstance, r *provider.EnsureRequest) {
			r.InPlaceIdentityRepair = true
		}, false, owner, 1},
		{"protected restore", func(op *sqlc.Operation, i *sqlc.AgentInstance, _ *provider.EnsureRequest) {
			op.Type = OpRestore
			i.State = string(domain.StateProvisioning)
		}, true, owner, 1},
		{"rebuild after snapshot", func(op *sqlc.Operation, i *sqlc.AgentInstance, _ *provider.EnsureRequest) {
			op.Type = OpRebuild
			op.EnsureDispatched = true
			i.State = string(domain.StateRebuilding)
			i.DataGeneration = 1
		}, true, owner, 1},
		{"explicit rejection", func(op *sqlc.Operation, _ *sqlc.AgentInstance, _ *provider.EnsureRequest) {
			op.EnsureDispatched = true
			op.NodeDataOwnerOpID = owner
		}, true, owner, 1},
		{"repeated rejection after retry", func(op *sqlc.Operation, _ *sqlc.AgentInstance, r *provider.EnsureRequest) {
			op.Type = OpRetry
			op.EnsureDispatched = true
			op.NodeDataOwnerOpID = owner
			r.AllowCreateData = false
		}, true, owner, 1},
		{"pre-WAL refusal", func(op *sqlc.Operation, i *sqlc.AgentInstance, _ *provider.EnsureRequest) {
			i.DataDispatched = true
			i.DataOwnerOpID = owner
			op.EnsureDispatched = true
			op.NodeDataOwnerOpID = owner
		}, true, owner, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := sqlc.Operation{ID: owner, TenantID: "tnt_test", InstanceID: "ins_test", Phase: phaseEnsure, Type: OpCreate, Status: "running"}
			i := sqlc.AgentInstance{ID: op.InstanceID, TenantID: op.TenantID, DataClass: domain.DataClassDurable}
			r := provider.EnsureRequest{DataProtection: true, AllowCreateData: true}
			if tc.change != nil {
				tc.change(&op, &i, &r)
			}
			r.DataGeneration = i.DataGeneration
			db := &dataClaimDB{op: op}
			err := authorizeNodeData(t.Context(), sqlc.New(db), op, i, i, &r)
			if err != nil || r.AllowCreateData != tc.wantCreate || r.DataOwnerOpID != tc.wantOwner || db.claims != tc.wantClaims {
				t.Fatalf("err=%v create=%t owner=%q CAS calls=%d", err, r.AllowCreateData, r.DataOwnerOpID, db.claims)
			}
		})
	}
}

func TestAuthorizeNodeDataRejectsStaleDispatch(t *testing.T) {
	op := sqlc.Operation{ID: ids.New(ids.Operation), TenantID: "tnt_test", InstanceID: "ins_test", Phase: phaseEnsure, Type: OpCreate, Status: "running"}
	i := sqlc.AgentInstance{ID: op.InstanceID, TenantID: op.TenantID, DataClass: domain.DataClassDurable}
	for name, change := range map[string]func(*dataClaimDB, *sqlc.AgentInstance){
		"cancelled":          func(d *dataClaimDB, _ *sqlc.AgentInstance) { d.op.CancelRequestedAt.Valid = true },
		"withdrawn":          func(d *dataClaimDB, _ *sqlc.AgentInstance) { d.op.WithdrawReason = "withdrawn" },
		"phase changed":      func(d *dataClaimDB, _ *sqlc.AgentInstance) { d.op.Phase = phaseAwaitEnsure },
		"superseded attempt": func(d *dataClaimDB, _ *sqlc.AgentInstance) { d.op.Attempts++ },
		"moved node":         func(_ *dataClaimDB, i *sqlc.AgentInstance) { i.NodeID = pgtype.Text{String: "other", Valid: true} },
		"moved target":       func(_ *dataClaimDB, i *sqlc.AgentInstance) { i.TargetID = pgtype.Text{String: "other", Valid: true} },
		"purged":             func(_ *dataClaimDB, i *sqlc.AgentInstance) { i.State = string(domain.StatePurged) },
		"generation changed": func(_ *dataClaimDB, i *sqlc.AgentInstance) { i.DataGeneration++ },
		"lost CAS":           func(d *dataClaimDB, _ *sqlc.AgentInstance) { d.miss = true },
	} {
		t.Run(name, func(t *testing.T) {
			db := &dataClaimDB{op: op}
			locked := i
			change(db, &locked)
			err := authorizeNodeData(t.Context(), sqlc.New(db), op, i, locked, &provider.EnsureRequest{AllowCreateData: true})
			if !errors.Is(err, errSendOperationAborted) || (db.claims > 0 && !db.miss) {
				t.Fatalf("stale dispatch error=%v claims=%d", err, db.claims)
			}
		})
	}
}

func TestAuthorizeNodeDataRequiresEvidenceForLaterRetry(t *testing.T) {
	current := sqlc.Operation{ID: ids.New(ids.Operation), TenantID: "tnt_test", InstanceID: "ins_test", Phase: phaseEnsure, Type: OpRetry, Status: OpStatusRunning}
	priorID := ids.New(ids.Operation)
	i := sqlc.AgentInstance{ID: current.InstanceID, TenantID: current.TenantID, DataClass: domain.DataClassDurable, LastEnsureOpID: pgtype.Text{String: priorID, Valid: true}}
	for _, tc := range []struct {
		name   string
		change func(*sqlc.Operation)
		want   bool
	}{
		{"unused grant", nil, true},
		{"legacy", func(o *sqlc.Operation) { o.NodeDataOwnerOpID = "" }, false},
		{"another instance", func(o *sqlc.Operation) { o.InstanceID = "ins_other" }, false},
		{"verified", func(o *sqlc.Operation) { o.NodeDataVerified = true }, false},
		{"another generation", func(o *sqlc.Operation) { o.NodeDataGeneration++ }, false},
		{"backend error", func(o *sqlc.Operation) { o.NodeError = "PROVIDER_ERROR: missing data" }, false},
		{"protected recovery", func(o *sqlc.Operation) { o.Type = OpRestore }, false},
		{"cancelled", func(o *sqlc.Operation) { o.Status = "cancelled" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &dataClaimDB{op: current, previous: sqlc.Operation{
				ID: priorID, InstanceID: i.ID, TenantID: i.TenantID, Type: OpCreate, Status: OpStatusFailed,
				EnsureDispatched: true, NodeDataOwnerOpID: priorID, NodeResult: "error", NodeError: "NODE_UNAVAILABLE: rejected",
			}}
			if tc.change != nil {
				tc.change(&db.previous)
			}
			req := provider.EnsureRequest{DataProtection: true}
			err := authorizeNodeData(t.Context(), sqlc.New(db), current, i, i, &req)
			if err != nil || req.AllowCreateData != tc.want || req.DataOwnerOpID != current.ID {
				t.Fatalf("err=%v allow=%v owner=%s", err, req.AllowCreateData, req.DataOwnerOpID)
			}
		})
	}
}

func TestAwaitNodeRequiresCurrentDataProof(t *testing.T) {
	owner := ids.New(ids.Operation)
	for _, tc := range []struct {
		name   string
		mutate func(*sqlc.Operation, *sqlc.AgentInstance)
		wantOK bool
	}{
		{"matching", nil, true},
		{"legacy", func(o *sqlc.Operation, i *sqlc.AgentInstance) {
			i.DataOwnerOpID = ""
			i.DataDispatched = false
			i.DataVerified = false
			o.NodeDataVerified = false
			o.NodeDataOwnerOpID = ""
		}, true},
		{"unverified", func(_ *sqlc.Operation, i *sqlc.AgentInstance) { i.DataVerified = false }, false},
		{"no attempt proof", func(o *sqlc.Operation, _ *sqlc.AgentInstance) { o.NodeDataVerified = false }, false},
		{"stale owner", func(o *sqlc.Operation, _ *sqlc.AgentInstance) { o.NodeDataOwnerOpID = ids.New(ids.Operation) }, false},
		{"prior generation", func(_ *sqlc.Operation, i *sqlc.AgentInstance) { i.DataGeneration++ }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := drainController(t, nil)
			op := sqlc.Operation{ID: owner, TenantID: "tnt_test", Type: OpCreate, Phase: phaseAwaitEnsure, NodeResult: "ok", NodeDataVerified: true, NodeDataOwnerOpID: owner}
			i := sqlc.AgentInstance{ID: "ins_test", TenantID: op.TenantID, DataDispatched: true, DataOwnerOpID: owner, DataVerified: true}
			if tc.mutate != nil {
				tc.mutate(&op, &i)
			}
			advanced := false
			_, err := c.awaitNode(t.Context(), op, i, 0, phaseEnsure, func(context.Context, sqlc.Operation, sqlc.AgentInstance) (next, error) {
				advanced = true
				return proceed, nil
			})
			if err != nil || advanced != tc.wantOK {
				t.Fatalf("err=%v advanced=%v", err, advanced)
			}
		})
	}
}
