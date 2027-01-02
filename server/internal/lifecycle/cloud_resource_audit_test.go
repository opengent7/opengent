package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type capturedLifecycleAudit struct {
	TenantID     pgtype.Text
	ActorType    string
	ActorID      string
	Action       string
	ResourceType string
	ResourceID   string
	Params       map[string]any
	Result       string
}

type auditMockProvider struct {
	caps          provider.Capabilities
	ensureErr     error
	stopErr       error
	deleteErr     error
	stopped       bool
	stoppedKnown  bool
	runSupported  bool
	runOK         bool
	runID         string
	keepsDataFlag bool
}

func (p *auditMockProvider) Ensure(_ context.Context, _ provider.EnsureRequest) error {
	return p.ensureErr
}

func (p *auditMockProvider) Stop(_ context.Context, _ provider.StopRequest) error { return p.stopErr }

func (p *auditMockProvider) Delete(_ context.Context, _ provider.DeleteRequest) error {
	return p.deleteErr
}

func (p *auditMockProvider) Dial(_ context.Context, _ provider.Instance, _ uint32) (net.Conn, error) {
	return nil, errors.New("unused")
}

func (p *auditMockProvider) Capabilities() provider.Capabilities { return p.caps }

func (p *auditMockProvider) IsStopped(_ context.Context, _ provider.Instance) (bool, bool, error) {
	return p.stopped, p.stoppedKnown, nil
}

func (p *auditMockProvider) CurrentRunID(_ context.Context, _ provider.Instance) (string, bool, bool, error) {
	return p.runID, p.runSupported, p.runOK, nil
}

func (p *auditMockProvider) KeepsData(_ context.Context, _ provider.Instance) bool {
	return p.keepsDataFlag
}

type auditStructRow struct {
	val any
	err error
}

func (r auditStructRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	v := reflect.ValueOf(r.val)
	if v.Kind() != reflect.Struct || len(dest) != v.NumField() {
		return fmt.Errorf("auditStructRow mismatch: type=%T fields=%d dest=%d", r.val, v.NumField(), len(dest))
	}
	for i := range v.NumField() {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type auditScalarRow struct {
	val any
	err error
}

func (r auditScalarRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("auditScalarRow dest len = %d", len(dest))
	}
	reflect.ValueOf(dest[0]).Elem().Set(reflect.ValueOf(r.val))
	return nil
}

type auditSliceRows[T any] struct {
	items []T
	idx   int
}

func (*auditSliceRows[T]) Close()                                       {}
func (*auditSliceRows[T]) Err() error                                   { return nil }
func (*auditSliceRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*auditSliceRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*auditSliceRows[T]) RawValues() [][]byte                          { return nil }
func (*auditSliceRows[T]) Conn() *pgx.Conn                              { return nil }
func (*auditSliceRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (*auditSliceRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *auditSliceRows[T]) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *auditSliceRows[T]) Scan(dest ...any) error {
	return auditStructRow{val: r.items[r.idx-1]}.Scan(dest...)
}

type lifecycleAuditFakeDB struct {
	inst       sqlc.AgentInstance
	op         sqlc.Operation
	targetRow  sqlc.GetExecutionTargetWithSandboxConfigRow
	fenceSeq   int64
	snap       sqlc.Snapshot
	platformPS sqlc.LockPlatformSettingsForShareRow
	intents    []sqlc.SandboxCreationIntent
	placements []sqlc.SandboxInstancePlacement
	leases     []sqlc.NodeMigrationLease
	tokens     []sqlc.InstanceTunnelToken
	mig        sqlc.InstanceTargetMigration
	dbNow      time.Time

	audits      []capturedLifecycleAudit
	execQueries []string
	phaseWrites int
}

func (db *lifecycleAuditFakeDB) recordAudit(args []any) error {
	if len(args) < 12 {
		return fmt.Errorf("unexpected InsertAuditLog arg count %d", len(args))
	}
	raw, _ := args[10].([]byte)
	var params map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return err
		}
	}
	tnt, _ := args[1].(pgtype.Text)
	db.audits = append(db.audits, capturedLifecycleAudit{
		TenantID:     tnt,
		ActorType:    fmt.Sprint(args[2]),
		ActorID:      fmt.Sprint(args[3]),
		Action:       fmt.Sprint(args[7]),
		ResourceType: fmt.Sprint(args[8]),
		ResourceID:   fmt.Sprint(args[9]),
		Params:       params,
		Result:       fmt.Sprint(args[11]),
	})
	return nil
}

func (db *lifecycleAuditFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "InsertAuditLog"):
		if err := db.recordAudit(args); err != nil {
			return pgconn.CommandTag{}, err
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "LockTenantInstances"),
		strings.Contains(query, "LockTenantEvents"),
		strings.Contains(query, "AbandonSandboxCreationIntent"),
		strings.Contains(query, "RevokeInstanceTunnelTokensByIDs"),
		strings.Contains(query, "DeleteCapabilityDrainHoldersByInstance"),
		strings.Contains(query, "DeleteCapabilityDrainHoldersByRestartOp"),
		strings.Contains(query, "NotifyModelGatewayCache"),
		strings.Contains(query, "ClearInstanceRebuildWarning"),
		strings.Contains(query, "ClearInstancePlacement"),
		strings.Contains(query, "ClearInstanceTunnelRenewal"),
		strings.Contains(query, "ClaimInstanceSandboxImage"),
		strings.Contains(query, "SetInstanceDesiredState"),
		strings.Contains(query, "SetInstanceRebuildWarning"),
		strings.Contains(query, "EmitInstanceEvent"),
		strings.Contains(query, "CancelSnapshotRestoreGrant"):
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "UPDATE operations"),
		strings.Contains(query, "UPDATE agent_instances"),
		strings.Contains(query, "UPDATE sandbox_instance_placements"),
		strings.Contains(query, "UPDATE node_migration_leases"),
		strings.Contains(query, "UPDATE instance_target_migrations"):
		db.execQueries = append(db.execQueries, query)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
	}
}

func (db *lifecycleAuditFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "LockSandboxCreationIntentsForInstance"):
		return &auditSliceRows[sqlc.SandboxCreationIntent]{items: db.intents}, nil
	case strings.Contains(query, "LockSandboxPlacementsForInstance"):
		return &auditSliceRows[sqlc.SandboxInstancePlacement]{items: db.placements}, nil
	case strings.Contains(query, "LockNodeMigrationLeasesForMigration"):
		return &auditSliceRows[sqlc.NodeMigrationLease]{items: db.leases}, nil
	case strings.Contains(query, "LockInstanceUnconsumedTunnelTokensForUpdate"):
		return &auditSliceRows[sqlc.InstanceTunnelToken]{items: db.tokens}, nil
	default:
		return nil, fmt.Errorf("unexpected query: %s", query)
	}
}

func (db *lifecycleAuditFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "SELECT clock_timestamp()"):
		now := db.dbNow
		if now.IsZero() {
			now = time.Now().UTC()
		}
		return auditScalarRow{val: now}
	case strings.Contains(query, "LockPlatformSettingsForShare"):
		return auditStructRow{val: db.platformPS}
	case strings.Contains(query, "GetExecutionTargetWithSandboxConfig"):
		return auditStructRow{val: db.targetRow}
	case strings.Contains(query, "LockInstanceTargetMigration"):
		return auditStructRow{val: db.mig}
	case strings.Contains(query, "LockInstance"):
		return auditStructRow{val: db.inst}
	case strings.Contains(query, "LockOperation"):
		return auditStructRow{val: db.op}
	case strings.Contains(query, "BeginOperationCommand"):
		out := db.op
		out.Attempts++
		out.PhaseAttempts++
		return auditStructRow{val: out}
	case strings.Contains(query, "GetInstanceNodeFenceSeq"):
		return auditScalarRow{val: db.fenceSeq}
	case strings.Contains(query, "BumpInstanceFenceSeq"):
		db.fenceSeq++
		return auditScalarRow{val: db.fenceSeq}
	case strings.Contains(query, "ReleaseUndeliveredInstanceData"):
		return auditScalarRow{val: int64(1)}
	case strings.Contains(query, "RecordOperationNodeResultWithProof"),
		strings.Contains(query, "SetOperationPhase"),
		strings.Contains(query, "FinishOperation"):
		return auditStructRow{val: db.op}
	case strings.Contains(query, "UpdateInstanceState"),
		strings.Contains(query, "ArchiveInstance"),
		strings.Contains(query, "AdvanceInstanceDataGeneration"):
		return auditStructRow{val: db.inst}
	case strings.Contains(query, "GetSnapshotByID"):
		return auditStructRow{val: db.snap}
	case strings.Contains(query, "AbandonSandboxCreationIntent"):
		return auditStructRow{val: db.intents[0]}
	case strings.Contains(query, "CreateSandboxCreationIntent"):
		created := sqlc.SandboxCreationIntent{
			ID:                fmt.Sprint(args[0]),
			TenantID:          fmt.Sprint(args[1]),
			InstanceID:        fmt.Sprint(args[4]),
			OperationID:       fmt.Sprint(args[5]),
			TargetID:          fmt.Sprint(args[6]),
			FenceSeq:          db.fenceSeq,
			ReservedCompute:   true,
			ReservedDiskBytes: 10_000,
		}
		return auditStructRow{val: created}
	case strings.Contains(query, "MarkSandboxCreationIntentDispatched"):
		return auditStructRow{val: db.intents[0]}
	case strings.Contains(query, "RecordSandboxCreationIntentHandle"):
		out := db.intents[0]
		out.ProviderHandle = fmt.Sprint(args[2])
		return auditStructRow{val: out}
	case strings.Contains(query, "UpdateInstanceTargetMigrationPhase"):
		db.phaseWrites++
		return auditStructRow{val: db.mig}
	case strings.Contains(query, "RevokeInstanceTunnelTokensByIDs"):
		return auditScalarRow{val: int64(len(db.tokens))}
	case strings.Contains(query, "PinOperationStopGrace"):
		return auditScalarRow{val: pgtype.Int4{Int32: 60, Valid: true}}
	case strings.Contains(query, "GetPlatformT3Policy"), strings.Contains(query, "GetTenantT3Policy"):
		return auditScalarRow{val: []byte("{}")}
	case strings.Contains(query, "InstanceHasEnsureHistory"):
		return auditScalarRow{val: false}
	case strings.Contains(query, "HasQuarantinedSourceLease"):
		return auditScalarRow{val: false}
	default:
		return auditScalarRow{err: fmt.Errorf("unexpected query row: %s", query)}
	}
}

type lifecycleAuditFakeTx struct {
	pgx.Tx
	db *lifecycleAuditFakeDB
}

func (t lifecycleAuditFakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.db.Exec(ctx, sql, args...)
}

func (t lifecycleAuditFakeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

type lifecycleAuditFakeStore struct {
	db *lifecycleAuditFakeDB
}

func (s lifecycleAuditFakeStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s lifecycleAuditFakeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), lifecycleAuditFakeTx{db: s.db})
}

func newAuditTestController(db *lifecycleAuditFakeDB, prov Provider, withAudit bool) *Controller {
	var rec *audit.Recorder
	if withAudit {
		rec = audit.NewRecorder(clock.Real{})
	}
	return NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:  lifecycleAuditFakeStore{db: db},
		Audit:  rec,
		ProviderFor: func(context.Context, sqlc.AgentInstance) Provider {
			return prov
		},
		MaxAttempts: 3,
	})
}

func filterD149Audits(rows []capturedLifecycleAudit) []capturedLifecycleAudit {
	var out []capturedLifecycleAudit
	for _, r := range rows {
		if r.Action == audit.ActionCloudResourceLifecycle {
			out = append(out, r)
		}
	}
	return out
}

func TestCloudResourceAuditPureHelpersMatrix(t *testing.T) {
	t.Run("stoppedBillingStateForDriver matches all catalog drivers", func(t *testing.T) {
		for _, entry := range domain.AllDriverCatalogEntries() {
			gotState, gotReserved := stoppedBillingStateForDriver(entry.Driver)
			if entry.BillingStopMode == domain.BillingStopPoweredOffFullRate {
				if gotState != audit.BillingStateStoppedFullRate || !gotReserved {
					t.Fatalf("driver %s: got (%s,%v), want (stopped_full_rate,true)", entry.Driver, gotState, gotReserved)
				}
			} else {
				if gotState != audit.BillingStateStoppedStorageOnly || gotReserved {
					t.Fatalf("driver %s: got (%s,%v), want (stopped_storage_only,false)", entry.Driver, gotState, gotReserved)
				}
			}
		}
	})

	t.Run("opPhaseCloudActionKind matrix", func(t *testing.T) {
		cases := []struct {
			op     sqlc.Operation
			inst   sqlc.AgentInstance
			phase  string
			ensure *provider.EnsureRequest
			want   audit.CloudResourceActionKind
			wantOK bool
		}{
			{op: sqlc.Operation{Type: OpCreate}, phase: phaseEnsure, want: audit.CloudActionProvision, wantOK: true},
			{op: sqlc.Operation{Type: OpRebuild}, phase: phaseEnsure, want: audit.CloudActionProvision, wantOK: true},
			{op: sqlc.Operation{Type: OpRestore}, phase: phaseEnsure, want: audit.CloudActionProvision, wantOK: true},
			{op: sqlc.Operation{Type: OpRetry}, phase: phaseEnsure, ensure: &provider.EnsureRequest{AllowCreateData: true}, want: audit.CloudActionProvision, wantOK: true},
			{op: sqlc.Operation{Type: OpRetry}, inst: sqlc.AgentInstance{ActualState: "stopped"}, phase: phaseEnsure, want: audit.CloudActionStart, wantOK: true},
			{op: sqlc.Operation{Type: OpStart}, phase: phaseEnsure, want: audit.CloudActionStart, wantOK: true},
			{op: sqlc.Operation{Type: OpWake}, phase: phaseEnsure, want: audit.CloudActionStart, wantOK: true},
			{op: sqlc.Operation{Type: OpRestart}, phase: phaseEnsure, want: audit.CloudActionStart, wantOK: true},
			{op: sqlc.Operation{Type: OpSnapshot}, phase: phaseSnapshotEnsure, want: audit.CloudActionStart, wantOK: true},
			{op: sqlc.Operation{Type: OpStop}, phase: phaseStop, want: audit.CloudActionStop, wantOK: true},
			{op: sqlc.Operation{Type: OpHibernate}, phase: phaseAwaitStopPendingRevoke, want: audit.CloudActionStop, wantOK: true},
			{op: sqlc.Operation{Type: OpPurge}, phase: phaseDelete, want: audit.CloudActionPurgeVolumes, wantOK: true},
			{op: sqlc.Operation{Type: OpReclaim}, phase: phaseReclaimDelete, want: audit.CloudActionPurgeVolumes, wantOK: true},
			{op: sqlc.Operation{Type: OpRebuild}, phase: phaseRebuildDelete, want: audit.CloudActionPurgeVolumes, wantOK: true},
			{op: sqlc.Operation{Type: OpRebuild}, phase: phaseRebuildKeepDelete, want: audit.CloudActionDeleteCompute, wantOK: true},
			{op: sqlc.Operation{Type: OpStart}, phase: phaseConfigure, want: "", wantOK: false},
		}
		for _, tc := range cases {
			got, ok := opPhaseCloudActionKind(tc.op, tc.inst, tc.phase, tc.ensure)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("op=%s phase=%s: got (%q,%v), want (%q,%v)", tc.op.Type, tc.phase, got, ok, tc.want, tc.wantOK)
			}
		}
	})

	t.Run("opTriggerSource and opAuditActor", func(t *testing.T) {
		if got := opTriggerSource(sqlc.Operation{Type: OpReclaim}); got != audit.TriggerReclaimSweep {
			t.Fatalf("reclaim trigger = %q", got)
		}
		if got := opTriggerSource(sqlc.Operation{Type: OpRebuild, MigrationID: pgtype.Text{String: "mig_1", Valid: true}}); got != audit.TriggerMigrationWorker {
			t.Fatalf("migration trigger = %q", got)
		}
		if got := opTriggerSource(sqlc.Operation{Type: OpStart}); got != audit.TriggerLifecycleWorker {
			t.Fatalf("default trigger = %q", got)
		}
		at, aid := opAuditActor(sqlc.Operation{ActorType: audit.ActorUser, RequestedBy: pgtype.Text{String: "usr_9", Valid: true}})
		if at != audit.ActorUser || aid != "usr_9" {
			t.Fatalf("user actor = (%q,%q)", at, aid)
		}
		at, aid = opAuditActor(sqlc.Operation{Type: OpReclaim, ActorType: audit.ActorSystem})
		if at != audit.ActorSystem || aid != "reclaim_sweep" {
			t.Fatalf("reclaim actor = (%q,%q)", at, aid)
		}
	})
}

func TestControllerCloudResourceLifecycleAuditPaths(t *testing.T) {
	baseInst := sqlc.AgentInstance{
		ID:        "ins_1",
		TenantID:  "tnt_1",
		TargetID:  pgtype.Text{String: "tgt_1", Valid: true},
		State:     string(domain.StateProvisioning),
		DataClass: domain.DataClassDurable,
		DiskBytes: 20_000,
	}

	t.Run("sendEnsure OpCreate dispatches provision and ensured commits running_billed", func(t *testing.T) {
		db := &lifecycleAuditFakeDB{
			inst:     baseInst,
			op:       sqlc.Operation{ID: "op_create", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpCreate, Phase: phaseEnsure, ActorType: audit.ActorUser, RequestedBy: pgtype.Text{String: "usr_owner", Valid: true}},
			fenceSeq: 5,
		}
		c := newAuditTestController(db, &auditMockProvider{}, true)
		if _, err := c.sendEnsure(context.Background(), db.op, db.inst); err != nil {
			t.Fatalf("sendEnsure: %v", err)
		}
		db.op.Attempts = 1
		if _, err := c.ensured(context.Background(), db.op, db.inst); err != nil {
			t.Fatalf("ensured: %v", err)
		}
		got := filterD149Audits(db.audits)
		if len(got) != 2 {
			t.Fatalf("audits = %d, want 2: %+v", len(got), got)
		}
		if got[0].TenantID.String != "tnt_1" || got[0].ResourceID != "tgt_1" ||
			got[0].Params["action_kind"] != "provision" || got[0].Params["outcome"] != "dispatched" ||
			got[0].Params["actor_type"] != "user" || got[0].Params["actor_id"] != "usr_owner" ||
			got[0].Params["billing_state"] != "running_billed" {
			t.Fatalf("dispatch audit = %+v", got[0])
		}
		if got[1].Params["action_kind"] != "provision" || got[1].Params["outcome"] != "succeeded" ||
			got[1].Params["billing_state"] != "running_billed" || got[1].Params["attempt_id"] != "op_create.1" {
			t.Fatalf("result audit = %+v", got[1])
		}
	})

	t.Run("stopped distinguishes stopped_full_rate vs stopped_storage_only", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			driver      string
			wantBilling string
			wantCompute bool
		}{
			{"hetzner full rate", domain.CloudVMDriverHetzner, "stopped_full_rate", true},
			{"aws ec2 deallocated storage only", domain.CloudVMDriverAWSEC2, "stopped_storage_only", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				inst := baseInst
				inst.State = string(domain.StateStopping)
				db := &lifecycleAuditFakeDB{
					inst:      inst,
					op:        sqlc.Operation{ID: "op_stop", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpStop, Phase: phaseAwaitStop, Attempts: 1},
					targetRow: sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_1", TenantID: "tnt_1", SandboxDriver: tc.driver},
				}
				c := newAuditTestController(db, &auditMockProvider{}, true)
				if _, err := c.stopped(context.Background(), db.op, inst); err != nil {
					t.Fatalf("stopped: %v", err)
				}
				got := filterD149Audits(db.audits)
				if len(got) != 1 {
					t.Fatalf("audits = %d, want 1", len(got))
				}
				if got[0].Params["action_kind"] != "stop" || got[0].Params["outcome"] != "succeeded" ||
					got[0].Params["billing_state"] != tc.wantBilling || got[0].Params["reserved_compute"] != tc.wantCompute {
					t.Fatalf("stop audit = %+v", got[0])
				}
			})
		}
	})

	t.Run("ambiguous stop error reconciled via stopped_attempt tag emits reconcile_unknown reconciled_absent", func(t *testing.T) {
		inst := baseInst
		inst.State = string(domain.StateStopping)
		inst.ActualState = "stopped"
		inst.ActualDetail = "Stopped: [stopped_attempt=op_stop2.1]"
		op := sqlc.Operation{
			ID: "op_stop2", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpStop,
			Phase: phaseAwaitStop, Attempts: 1, NodeResult: "error", NodeError: "NODE_TIMEOUT: lost ack",
		}
		db := &lifecycleAuditFakeDB{
			inst:      inst,
			op:        op,
			targetRow: sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_1", TenantID: "tnt_1", SandboxDriver: domain.SandboxDriverE2B},
		}
		c := newAuditTestController(db, &auditMockProvider{}, true)
		if _, err := c.awaitNode(context.Background(), op, inst, time.Minute, phaseStop, c.stopped); err != nil {
			t.Fatalf("awaitNode: %v", err)
		}
		got := filterD149Audits(db.audits)
		if len(got) != 1 {
			t.Fatalf("audits = %d, want 1", len(got))
		}
		if got[0].Params["action_kind"] != "reconcile_unknown" || got[0].Params["outcome"] != "reconciled_absent" ||
			got[0].Params["billing_state"] != "stopped_storage_only" || got[0].Params["error_code"] != "NODE_TIMEOUT" {
			t.Fatalf("reconcile stop audit = %+v", got[0])
		}
	})

	t.Run("ambiguous stop error with secret or raw message never leaks into audit_logs", func(t *testing.T) {
		rawErrors := []string{
			"Bearer sk-ant-SECRET123: upstream rejected stop",
			"SECRET_TOKEN_LEAKED",
			"https://user:SECRET_PASS@node.invalid/stop failed",
		}
		for _, rawErr := range rawErrors {
			inst := baseInst
			inst.State = string(domain.StateStopping)
			inst.ActualState = "stopped"
			inst.ActualDetail = "Stopped: [stopped_attempt=op_stop_sec.1]"
			op := sqlc.Operation{
				ID: "op_stop_sec", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpStop,
				Phase: phaseAwaitStop, Attempts: 1, NodeResult: "error", NodeError: rawErr,
			}
			db := &lifecycleAuditFakeDB{
				inst:      inst,
				op:        op,
				targetRow: sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_1", TenantID: "tnt_1", SandboxDriver: domain.SandboxDriverE2B},
			}
			c := newAuditTestController(db, &auditMockProvider{}, true)
			if _, err := c.awaitNode(context.Background(), op, inst, time.Minute, phaseStop, c.stopped); err != nil {
				t.Fatalf("awaitNode(%q): %v", rawErr, err)
			}
			got := filterD149Audits(db.audits)
			if len(got) != 1 {
				t.Fatalf("rawErr=%q audits = %d, want 1", rawErr, len(got))
			}
			if got[0].Params["error_code"] != ReasonNodeFailed {
				t.Fatalf("rawErr=%q error_code = %#v, want %q", rawErr, got[0].Params["error_code"], ReasonNodeFailed)
			}
			rawJSON, err := json.Marshal(got[0].Params)
			if err != nil {
				t.Fatal(err)
			}
			for _, bad := range []string{"SECRET_", "Bearer", "sk-ant", "SECRET_PASS"} {
				if strings.Contains(string(rawJSON), bad) {
					t.Fatalf("rawErr=%q leaked %q into audit params: %s", rawErr, bad, rawJSON)
				}
			}
		}

		inst := baseInst
		inst.State = string(domain.StateRestarting)
		inst.DesiredState = "running"
		op := sqlc.Operation{
			ID: "op_rst_sec", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpRestart, ActorType: "system",
			Phase: phaseAwaitStop, Attempts: 1, NodeResult: "error", NodeError: "Bearer sk-ant-SECRET999: timeout",
		}
		db := &lifecycleAuditFakeDB{
			inst:      inst,
			op:        op,
			targetRow: sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_1", TenantID: "tnt_1", SandboxDriver: domain.SandboxDriverE2B},
		}
		prov := &auditMockProvider{stopped: true, stoppedKnown: true}
		c := newAuditTestController(db, prov, true)
		if _, err := c.awaitNode(context.Background(), op, inst, time.Minute, phaseStop, c.stopped); err != nil {
			t.Fatalf("awaitNode(providerConfirmStopped): %v", err)
		}
		got := filterD149Audits(db.audits)
		if len(got) != 1 || got[0].Params["error_code"] != ReasonNodeFailed {
			t.Fatalf("providerConfirmStopped audits = %+v", got)
		}
		rawJSON, err := json.Marshal(got[0].Params)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"SECRET", "Bearer", "sk-ant"} {
			if strings.Contains(string(rawJSON), bad) {
				t.Fatalf("providerConfirmStopped leaked %q into audit params: %s", bad, rawJSON)
			}
		}
	})

	t.Run("already stopped sandbox before OpRestart stop emits retry_idempotent_noop", func(t *testing.T) {
		inst := baseInst
		inst.State = string(domain.StateRestarting)
		inst.DesiredState = "running"
		op := sqlc.Operation{
			ID: "op_rst", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpRestart,
			Phase: phaseStop, StopGraceSeconds: pgtype.Int4{Int32: 30, Valid: true},
		}
		db := &lifecycleAuditFakeDB{
			inst:      inst,
			op:        op,
			targetRow: sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_1", TenantID: "tnt_1", SandboxDriver: domain.SandboxDriverE2B},
		}
		prov := &auditMockProvider{runSupported: true, runOK: false, stopped: true, stoppedKnown: true}
		c := newAuditTestController(db, prov, true)
		if _, err := c.sendStopCommand(context.Background(), op, inst, phaseStop, phaseAwaitStop); err != nil {
			t.Fatalf("sendStopCommand: %v", err)
		}
		got := filterD149Audits(db.audits)
		if len(got) != 1 || got[0].Params["action_kind"] != "stop" || got[0].Params["outcome"] != "retry_idempotent_noop" {
			t.Fatalf("idempotent stop audit = %+v", got)
		}
	})

	t.Run("timeout in retryOrFail emits unknown_pending_reconcile and failWith emits failed", func(t *testing.T) {
		op := sqlc.Operation{
			ID: "op_to", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpStart,
			Phase: phaseAwaitEnsure, Attempts: 1, PhaseAttempts: 1,
		}
		db := &lifecycleAuditFakeDB{inst: baseInst, op: op}
		c := newAuditTestController(db, &auditMockProvider{}, true)
		if _, err := c.retryOrFail(context.Background(), op, baseInst, phaseEnsure, ReasonNodeTimeout, "timed out"); err != nil {
			t.Fatalf("retryOrFail: %v", err)
		}
		op.PhaseAttempts = 3
		if _, err := c.retryOrFail(context.Background(), op, baseInst, phaseEnsure, ReasonNodeFailed, "boom"); err != nil {
			t.Fatalf("retryOrFail terminal: %v", err)
		}
		got := filterD149Audits(db.audits)
		if len(got) != 2 {
			t.Fatalf("audits = %d, want 2: %+v", len(got), got)
		}
		if got[0].Params["outcome"] != "unknown_pending_reconcile" || got[0].Params["error_code"] != ReasonNodeTimeout || got[0].Result != audit.ResultFailure {
			t.Fatalf("timeout audit = %+v", got[0])
		}
		if got[1].Params["outcome"] != "failed" || got[1].Params["error_code"] != ReasonNodeFailed || got[1].Result != audit.ResultFailure {
			t.Fatalf("failed audit = %+v", got[1])
		}
	})

	t.Run("purged, reclaimDeleted, and rebuildKeptDeleted emit exact delete billing states", func(t *testing.T) {
		inst := baseInst
		inst.State = string(domain.StateDeleting)
		db := &lifecycleAuditFakeDB{
			inst: inst,
			op:   sqlc.Operation{ID: "op_purge", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpPurge, Phase: phaseAwaitDelete, Attempts: 1},
		}
		c := newAuditTestController(db, &auditMockProvider{}, true)
		if _, err := c.purged(context.Background(), db.op, inst); err != nil {
			t.Fatalf("purged: %v", err)
		}
		db.op = sqlc.Operation{
			ID: "op_reclaim", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpReclaim,
			Phase: phaseAwaitReclaimDelete, Attempts: 1, NodeResult: "ok", Status: OpStatusRunning,
			SnapshotID: pgtype.Text{String: "snp_1", Valid: true},
		}
		if _, err := c.reclaimDeleted(context.Background(), db.op, inst); err != nil {
			t.Fatalf("reclaimDeleted: %v", err)
		}
		db.op = sqlc.Operation{
			ID: "op_rbk", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpRebuild,
			Phase: phaseAwaitRebuildKeepDelete, Attempts: 1, NodeResult: "ok", Status: OpStatusRunning,
			RestoreSnapshotID: pgtype.Text{String: "snp_1", Valid: true},
		}
		if _, err := c.rebuildKeptDeleted(context.Background(), db.op, inst); err != nil {
			t.Fatalf("rebuildKeptDeleted: %v", err)
		}
		got := filterD149Audits(db.audits)
		if len(got) != 3 {
			t.Fatalf("audits = %d, want 3: %+v", len(got), got)
		}
		if got[0].Params["action_kind"] != "purge_volumes" || got[0].Params["billing_state"] != "deleted_verified" || got[0].Params["reserved_compute"] != false {
			t.Fatalf("purged audit = %+v", got[0])
		}
		if got[1].Params["action_kind"] != "purge_volumes" || got[1].Params["trigger_source"] != "reclaim_sweep" || got[1].Params["billing_state"] != "deleted_verified" {
			t.Fatalf("reclaimDeleted audit = %+v", got[1])
		}
		if got[2].Params["action_kind"] != "delete_compute" || got[2].Params["billing_state"] != "stopped_storage_only" || got[2].Params["reserved_compute"] != false {
			t.Fatalf("rebuildKeptDeleted audit = %+v", got[2])
		}
	})

	t.Run("nil audit recorder is safe no-op across controller paths", func(t *testing.T) {
		db := &lifecycleAuditFakeDB{
			inst: baseInst,
			op:   sqlc.Operation{ID: "op_nil", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpPurge, Phase: phaseDelete},
		}
		c := newAuditTestController(db, &auditMockProvider{}, false)
		if _, err := c.sendDelete(context.Background(), db.op, db.inst); err != nil {
			t.Fatalf("sendDelete with nil audit: %v", err)
		}
		if len(db.audits) != 0 {
			t.Fatalf("expected 0 audits, got %d", len(db.audits))
		}
	})
}

func TestCreationFallbackCloudResourceAudit(t *testing.T) {
	prevIntent := sqlc.SandboxCreationIntent{
		ID:                "plm_hop1",
		TenantID:          "tnt_1",
		InstanceID:        "ins_1",
		OperationID:       "op_fb",
		TargetID:          "tgt_hop1",
		State:             "dispatched",
		ProviderHandle:    "vm-hop1",
		FenceSeq:          1,
		ReservedCompute:   true,
		ReservedDiskBytes: 10_000,
	}
	db := &lifecycleAuditFakeDB{
		platformPS: sqlc.LockPlatformSettingsForShareRow{MultiCloudV1Rollout: string(domain.MultiCloudRolloutEnabled)},
		targetRow:  sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_hop2", TenantID: "tnt_1", Type: "sandbox", SandboxDriver: domain.SandboxDriverE2B},
		inst:       sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1"},
		op:         sqlc.Operation{ID: "op_fb", TenantID: "tnt_1", InstanceID: "ins_1", Type: OpCreate, CreationAttemptSeq: 1, ActorType: audit.ActorUser, RequestedBy: pgtype.Text{String: "usr_1", Valid: true}},
		intents:    []sqlc.SandboxCreationIntent{prevIntent},
		fenceSeq:   1,
	}
	c := newAuditTestController(db, &auditMockProvider{}, true)
	created, err := c.CreateSandboxHopIntent(context.Background(), SandboxHopIntentInput{
		TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OperationID: "op_fb",
		TargetID: "tgt_hop2", DataGeneration: 2, ReservedDiskBytes: 10_000,
	})
	if err != nil {
		t.Fatalf("CreateSandboxHopIntent: %v", err)
	}
	db.intents[0] = created
	if _, err := c.RecordSandboxHopProviderHandle(context.Background(), "tnt_1", created.ID, "vm-hop2"); err != nil {
		t.Fatalf("RecordSandboxHopProviderHandle: %v", err)
	}
	got := filterD149Audits(db.audits)
	if len(got) != 3 {
		t.Fatalf("fallback audits = %d, want 3: %+v", len(got), got)
	}
	if got[0].ResourceID != "tgt_hop1" || got[0].Params["action_kind"] != "retire" ||
		got[0].Params["intent_id"] != "plm_hop1" || got[0].Params["billing_state"] != "retired_pending_stop" ||
		got[0].Params["outcome"] != "succeeded" {
		t.Fatalf("hop1 retire audit = %+v", got[0])
	}
	if got[1].ResourceID != "tgt_hop2" || got[1].Params["action_kind"] != "provision" ||
		got[1].Params["intent_id"] != created.ID || got[1].Params["outcome"] != "dispatched" {
		t.Fatalf("hop2 dispatch audit = %+v", got[1])
	}
	if got[2].ResourceID != "tgt_hop2" || got[2].Params["action_kind"] != "provision" ||
		got[2].Params["provider_handle"] != "vm-hop2" || got[2].Params["outcome"] != "succeeded" {
		t.Fatalf("hop2 handle audit = %+v", got[2])
	}
}

type failingProvisionMigrationDriver struct {
	MigrationDriver
	err error
}

func (f failingProvisionMigrationDriver) ProvisionCandidate(context.Context, sqlc.InstanceTargetMigration) (MigrationCandidateProvisionResult, error) {
	return MigrationCandidateProvisionResult{}, f.err
}

func TestMigrationWorkerCloudResourceAuditPaths(t *testing.T) {
	now := time.Now().UTC()

	t.Run("atomic cutover emits retire for BYOC and non-BYOC source placements alongside completeInstanceTargetMigration", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			driver string
		}{
			{"BYOC aws-ec2 source", domain.CloudVMDriverAWSEC2},
			{"non-BYOC e2b source", domain.SandboxDriverE2B},
		} {
			t.Run(tc.name, func(t *testing.T) {
				migID := ids.New(ids.TargetMigration)
				opID := ids.New(ids.Operation)
				instID := ids.New(ids.Instance)
				srcTgt := ids.New(ids.Target)
				dstTgt := ids.New(ids.Target)
				srcPlmID := ids.New(ids.Placement)
				dstPlmID := ids.New(ids.Placement)
				snapID := ids.New(ids.Snapshot)
				proof := formatBoundRestoreProof("job_1", snapID, dstPlmID, "h-dst", 2)

				mig := sqlc.InstanceTargetMigration{
					ID:                       migID,
					TenantID:                 "tnt_1",
					InstanceID:               instID,
					OperationID:              opID,
					SourceTargetID:           srcTgt,
					SourceGeneration:         1,
					DestinationTargetID:      dstTgt,
					DestinationGeneration:    2,
					ActivationMode:           string(domain.MigrationActivationOnline),
					RpoMode:                  string(domain.MigrationRPOFreshCapture),
					Phase:                    string(domain.MigrationPhaseAtomicCutover),
					SourceCleanSnapshotID:    pgtype.Text{String: snapID, Valid: true},
					SourceCleanProofValid:    true,
					SourceSealedVolumeDigest: "sha256:seal",
					VerifyDeadlineAt:         pgtype.Timestamptz{Time: now.Add(30 * time.Second), Valid: true},
					CandidatePlacementID:     pgtype.Text{String: dstPlmID, Valid: true},
					CandidateRestoreSeq:      1,
					VerifiedRestoreJobID:     proof,
				}
				db := &lifecycleAuditFakeDB{
					dbNow:      now,
					platformPS: sqlc.LockPlatformSettingsForShareRow{MultiCloudV1Rollout: string(domain.MultiCloudRolloutEnabled)},
					targetRow:  sqlc.GetExecutionTargetWithSandboxConfigRow{ID: srcTgt, TenantID: "tnt_1", SandboxDriver: tc.driver},
					inst: sqlc.AgentInstance{
						ID:                instID,
						TenantID:          "tnt_1",
						State:             string(domain.StateRebuilding),
						TargetID:          pgtype.Text{String: srcTgt, Valid: true},
						DataGeneration:    1,
						ActiveMigrationID: pgtype.Text{String: migID, Valid: true},
					},
					op:  sqlc.Operation{ID: opID, TenantID: "tnt_1", Status: OpStatusRunning},
					mig: mig,
					placements: []sqlc.SandboxInstancePlacement{
						{
							ID: srcPlmID, TenantID: "tnt_1", InstanceID: instID, TargetID: srcTgt,
							Role: "active", DataGeneration: 1, ProviderHandle: "h-src",
							FenceSeq: 2, ReservedCompute: true, ReservedDiskBytes: 30_000,
						},
						{
							ID: dstPlmID, TenantID: "tnt_1", InstanceID: instID, TargetID: dstTgt,
							Role: "migration_candidate", DataGeneration: 2, ProviderHandle: "h-dst",
							FenceSeq: 1,
						},
					},
				}
				c := newAuditTestController(db, &auditMockProvider{}, true)
				if err := c.stepMigrationAtomicCutover(context.Background(), mig); err != nil {
					t.Fatalf("stepMigrationAtomicCutover: %v", err)
				}
				if len(db.audits) != 2 {
					t.Fatalf("audits = %d, want 2: %+v", len(db.audits), db.audits)
				}
				if db.audits[0].Action != "completeInstanceTargetMigration" {
					t.Fatalf("first audit = %q, want completeInstanceTargetMigration", db.audits[0].Action)
				}
				d149 := db.audits[1]
				if d149.Action != audit.ActionCloudResourceLifecycle || d149.TenantID.String != "tnt_1" ||
					d149.ResourceID != srcTgt || d149.Params["action_kind"] != "retire" ||
					d149.Params["trigger_source"] != "migration_worker" || d149.Params["billing_state"] != "retired_pending_stop" ||
					d149.Params["outcome"] != "succeeded" || d149.Params["placement_id"] != srcPlmID {
					t.Fatalf("retire audit = %+v", d149)
				}
			})
		}
	})

	t.Run("quarantineSourceMigrationLeases emits aborted_post_retirement_modified", func(t *testing.T) {
		mig := sqlc.InstanceTargetMigration{
			ID: "mig_q", TenantID: "tnt_1", InstanceID: "ins_q", OperationID: "op_q", SourceTargetID: "tgt_src",
		}
		db := &lifecycleAuditFakeDB{
			mig: mig,
			leases: []sqlc.NodeMigrationLease{
				{ID: "nml_s", TenantID: "tnt_1", TargetID: "tgt_src", Role: "SOURCE_CUTOVER_SEAL_VERIFY", FenceSeq: 3},
			},
		}
		c := newAuditTestController(db, &auditMockProvider{}, true)
		if err := c.quarantineSourceMigrationLeases(context.Background(), mig, "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"); err != nil {
			t.Fatalf("quarantineSourceMigrationLeases: %v", err)
		}
		got := filterD149Audits(db.audits)
		if len(got) != 1 || got[0].Params["action_kind"] != "retire" ||
			got[0].Params["outcome"] != "aborted_post_retirement_modified" ||
			got[0].Params["error_code"] != "SOURCE_VOLUME_MODIFIED_POST_CUTOVER" ||
			got[0].Result != audit.ResultFailure {
			t.Fatalf("quarantine audit = %+v", got)
		}
	})

	t.Run("stepMigrationProvisionCandidate failure distinguishes unknown_pending_reconcile vs failed", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			candidateID string
			wantOutcome string
		}{
			{"with persisted candidate placement", "plm_cand", "unknown_pending_reconcile"},
			{"without persisted candidate placement", "", "failed"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mig := sqlc.InstanceTargetMigration{
					ID: "mig_p", TenantID: "tnt_1", InstanceID: "ins_p", OperationID: "op_p",
					DestinationTargetID: "tgt_dst", Phase: string(domain.MigrationPhaseProvisionCandidate),
					CandidatePlacementID: pgtype.Text{String: tc.candidateID, Valid: tc.candidateID != ""},
				}
				db := &lifecycleAuditFakeDB{mig: mig}
				c := newAuditTestController(db, &auditMockProvider{}, true)
				drv := failingProvisionMigrationDriver{err: errors.New("provider timeout")}
				if err := c.stepMigrationProvisionCandidate(context.Background(), drv, mig); err != nil {
					t.Fatalf("stepMigrationProvisionCandidate: %v", err)
				}
				got := filterD149Audits(db.audits)
				if len(got) != 1 || got[0].Params["action_kind"] != "provision" ||
					got[0].Params["outcome"] != tc.wantOutcome || got[0].Params["error_code"] != "CANDIDATE_PROVISION_FAILED" {
					t.Fatalf("provision failure audit = %+v", got)
				}
			})
		}
	})

	t.Run("completeMigrationSuccess and markMigrationActivationFailed emit start and stop outcomes", func(t *testing.T) {
		mig := sqlc.InstanceTargetMigration{
			ID: "mig_act", TenantID: "tnt_1", InstanceID: "ins_act", OperationID: "op_act",
			DestinationTargetID: "tgt_dst", CandidatePlacementID: pgtype.Text{String: "plm_dst", Valid: true},
			Phase: string(domain.MigrationPhaseActivatingDestination),
		}
		db := &lifecycleAuditFakeDB{
			mig:       mig,
			targetRow: sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_dst", TenantID: "tnt_1", SandboxDriver: domain.CloudVMDriverDigitalOcean},
		}
		c := newAuditTestController(db, &auditMockProvider{}, true)
		if err := c.completeMigrationSuccess(context.Background(), mig, domain.StateRunning, domain.CleanBootWatermark{}); err != nil {
			t.Fatalf("completeMigrationSuccess running: %v", err)
		}
		db.mig.Phase = string(domain.MigrationPhaseParkingDestination)
		if err := c.completeMigrationSuccess(context.Background(), mig, domain.StateStopped, domain.CleanBootWatermark{}); err != nil {
			t.Fatalf("completeMigrationSuccess parked: %v", err)
		}
		db.mig.Phase = string(domain.MigrationPhaseActivatingDestination)
		if err := c.markMigrationActivationFailed(context.Background(), mig, "ACTIVATION_FAILED", "boot failed"); err != nil {
			t.Fatalf("markMigrationActivationFailed activation: %v", err)
		}
		db.mig.Phase = string(domain.MigrationPhaseParkingDestination)
		if err := c.markMigrationActivationFailed(context.Background(), mig, "OFFLINE_PARK_FAILED", "park failed"); err != nil {
			t.Fatalf("markMigrationActivationFailed park: %v", err)
		}
		got := filterD149Audits(db.audits)
		if len(got) != 4 {
			t.Fatalf("audits = %d, want 4: %+v", len(got), got)
		}
		if got[0].Params["action_kind"] != "start" || got[0].Params["billing_state"] != "running_billed" || got[0].Params["outcome"] != "succeeded" {
			t.Fatalf("activate audit = %+v", got[0])
		}
		if got[1].Params["action_kind"] != "stop" || got[1].Params["billing_state"] != "stopped_full_rate" || got[1].Params["reserved_compute"] != true {
			t.Fatalf("park audit = %+v", got[1])
		}
		if got[2].Params["action_kind"] != "start" || got[2].Params["outcome"] != "failed" || got[2].Params["error_code"] != "ACTIVATION_FAILED" {
			t.Fatalf("activate fail audit = %+v", got[2])
		}
		if got[3].Params["action_kind"] != "stop" || got[3].Params["outcome"] != "failed" || got[3].Params["error_code"] != "OFFLINE_PARK_FAILED" {
			t.Fatalf("park fail audit = %+v", got[3])
		}
	})

	t.Run("migration finalizers skip writes and audits when locked row already completed or changed phase", func(t *testing.T) {
		completedAt := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
		baseMig := sqlc.InstanceTargetMigration{
			ID: "mig_guard", TenantID: "tnt_1", InstanceID: "ins_guard", OperationID: "op_guard",
			SourceTargetID: "tgt_src", DestinationTargetID: "tgt_dst",
			CandidatePlacementID: pgtype.Text{String: "plm_cand", Valid: true},
			SourcePriorState:     string(domain.StateRunning),
		}
		for _, tc := range []struct {
			name        string
			lockedPhase domain.MigrationPhase
			completed   bool
			run         func(*Controller, sqlc.InstanceTargetMigration) error
		}{
			{
				name:        "completeMigrationSuccess running skips abandoned",
				lockedPhase: domain.MigrationPhaseAbandonedToRebuild,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.completeMigrationSuccess(context.Background(), m, domain.StateRunning, domain.CleanBootWatermark{})
				},
			},
			{
				name:        "completeMigrationSuccess running skips parking phase",
				lockedPhase: domain.MigrationPhaseParkingDestination,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.completeMigrationSuccess(context.Background(), m, domain.StateRunning, domain.CleanBootWatermark{})
				},
			},
			{
				name:        "completeMigrationSuccess running skips completed activating row",
				lockedPhase: domain.MigrationPhaseActivatingDestination,
				completed:   true,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.completeMigrationSuccess(context.Background(), m, domain.StateRunning, domain.CleanBootWatermark{})
				},
			},
			{
				name:        "completeMigrationSuccess stopped skips activating phase",
				lockedPhase: domain.MigrationPhaseActivatingDestination,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.completeMigrationSuccess(context.Background(), m, domain.StateStopped, domain.CleanBootWatermark{})
				},
			},
			{
				name:        "markMigrationActivationFailed skips succeeded",
				lockedPhase: domain.MigrationPhaseSucceeded,
				completed:   true,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.markMigrationActivationFailed(context.Background(), m, "ACTIVATION_FAILED", "late fail")
				},
			},
			{
				name:        "markMigrationActivationFailed activation skips parking phase",
				lockedPhase: domain.MigrationPhaseParkingDestination,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.markMigrationActivationFailed(context.Background(), m, "ACTIVATION_FAILED", "late fail")
				},
			},
			{
				name:        "markMigrationActivationFailed park skips activating phase",
				lockedPhase: domain.MigrationPhaseActivatingDestination,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.markMigrationActivationFailed(context.Background(), m, "OFFLINE_PARK_FAILED", "late fail")
				},
			},
			{
				name:        "markMigrationActivationFailed skips completed activating row",
				lockedPhase: domain.MigrationPhaseActivatingDestination,
				completed:   true,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.markMigrationActivationFailed(context.Background(), m, "ACTIVATION_FAILED", "late fail")
				},
			},
			{
				name:        "stepMigrationRollbackSource skips already failed completed row",
				lockedPhase: domain.MigrationPhaseFailed,
				completed:   true,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.stepMigrationRollbackSource(context.Background(), noopRollbackMigrationDriver{}, m, false)
				},
			},
			{
				name:        "stepMigrationRollbackSource skips completed rollback row",
				lockedPhase: domain.MigrationPhaseRollbackSource,
				completed:   true,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.stepMigrationRollbackSource(context.Background(), noopRollbackMigrationDriver{}, m, false)
				},
			},
			{
				name:        "stepMigrationRollbackSource skips activating phase",
				lockedPhase: domain.MigrationPhaseActivatingDestination,
				run: func(c *Controller, m sqlc.InstanceTargetMigration) error {
					return c.stepMigrationRollbackSource(context.Background(), noopRollbackMigrationDriver{}, m, false)
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				locked := baseMig
				locked.Phase = string(tc.lockedPhase)
				if tc.completed {
					locked.CompletedAt = completedAt
				}
				db := &lifecycleAuditFakeDB{
					mig:       locked,
					targetRow: sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_dst", TenantID: "tnt_1", SandboxDriver: domain.CloudVMDriverDigitalOcean},
				}
				c := newAuditTestController(db, &auditMockProvider{}, true)
				if err := tc.run(c, baseMig); err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				if len(db.execQueries) != 0 || db.phaseWrites != 0 || len(filterD149Audits(db.audits)) != 0 {
					t.Fatalf("guarded finalizer mutated state: execs=%d phaseWrites=%d audits=%d",
						len(db.execQueries), db.phaseWrites, len(filterD149Audits(db.audits)))
				}
			})
		}

		t.Run("stepMigrationRollbackSource succeeds when locked row is uncompleted rollback_source", func(t *testing.T) {
			locked := baseMig
			locked.Phase = string(domain.MigrationPhaseRollbackSource)
			db := &lifecycleAuditFakeDB{
				mig:       locked,
				targetRow: sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_dst", TenantID: "tnt_1", SandboxDriver: domain.CloudVMDriverDigitalOcean},
			}
			c := newAuditTestController(db, &auditMockProvider{}, true)
			if err := c.stepMigrationRollbackSource(context.Background(), noopRollbackMigrationDriver{}, baseMig, false); err != nil {
				t.Fatalf("stepMigrationRollbackSource: %v", err)
			}
			if len(db.execQueries) != 2 || db.phaseWrites != 1 || len(filterD149Audits(db.audits)) != 2 {
				t.Fatalf("expected rollback finalization: execs=%d phaseWrites=%d audits=%d",
					len(db.execQueries), db.phaseWrites, len(filterD149Audits(db.audits)))
			}
		})
	})

	t.Run("persistDiscoveredCandidateHandle emits reconcile_unknown reconciled_late_arrival", func(t *testing.T) {
		mig := sqlc.InstanceTargetMigration{
			ID: "mig_late", TenantID: "tnt_1", InstanceID: "ins_late", OperationID: "op_late",
		}
		db := &lifecycleAuditFakeDB{mig: mig}
		c := newAuditTestController(db, &auditMockProvider{}, true)
		drv := NewDefaultMigrationDriver(c, nil, nil)
		if err := drv.persistDiscoveredCandidateHandleWithMigration(context.Background(), mig, "tgt_dst", "plm_late", 2, "vm-late-1"); err != nil {
			t.Fatalf("persistDiscoveredCandidateHandleWithMigration: %v", err)
		}
		got := filterD149Audits(db.audits)
		if len(got) != 1 || got[0].Params["action_kind"] != "reconcile_unknown" ||
			got[0].Params["outcome"] != "reconciled_late_arrival" ||
			got[0].Params["provider_handle"] != "vm-late-1" || got[0].Params["billing_state"] != "running_billed" {
			t.Fatalf("late arrival audit = %+v", got)
		}
	})
}

type noopRollbackMigrationDriver struct {
	MigrationDriver
}

func (noopRollbackMigrationDriver) CleanupCandidate(context.Context, sqlc.InstanceTargetMigration) error {
	return nil
}

func (noopRollbackMigrationDriver) RestoreSourceAfterRollback(context.Context, sqlc.InstanceTargetMigration) (MigrationRollbackResult, error) {
	return MigrationRollbackResult{VerifiedState: domain.StateRunning}, nil
}
