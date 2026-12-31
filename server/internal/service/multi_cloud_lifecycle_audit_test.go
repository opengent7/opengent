package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type capturedServiceAuditRow struct {
	ID           string
	TenantID     pgtype.Text
	ActorType    string
	ActorID      string
	ActorRole    string
	Action       string
	ResourceType string
	ResourceID   string
	Params       map[string]any
	Result       string
}

type reclaimAuditFakeDB struct {
	instance   *sqlc.AgentInstance
	target     sqlc.GetExecutionTargetWithSandboxConfigRow
	placement  *sqlc.SandboxInstancePlacement
	orphan     *sqlc.SandboxOrphanCleanup
	transition *sqlc.InstancePlacementTransition
	lease      *sqlc.NodeMigrationLease

	audits []capturedServiceAuditRow
}

func (db *reclaimAuditFakeDB) recordAudit(args []any) error {
	if len(args) < 12 {
		return fmt.Errorf("unexpected InsertAuditLog arg count: %d", len(args))
	}
	rawParams, _ := args[10].([]byte)
	var params map[string]any
	if len(rawParams) > 0 {
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return err
		}
	}
	tenantText, _ := args[1].(pgtype.Text)
	db.audits = append(db.audits, capturedServiceAuditRow{
		ID:           fmt.Sprint(args[0]),
		TenantID:     tenantText,
		ActorType:    fmt.Sprint(args[2]),
		ActorID:      fmt.Sprint(args[3]),
		ActorRole:    fmt.Sprint(args[4]),
		Action:       fmt.Sprint(args[7]),
		ResourceType: fmt.Sprint(args[8]),
		ResourceID:   fmt.Sprint(args[9]),
		Params:       params,
		Result:       fmt.Sprint(args[11]),
	})
	return nil
}

func (db *reclaimAuditFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "InsertAuditLog"):
		if err := db.recordAudit(args); err != nil {
			return pgconn.CommandTag{}, err
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "UPDATE sandbox_instance_placements"),
		strings.Contains(query, "UPDATE sandbox_orphan_cleanups"),
		strings.Contains(query, "CloseSandboxPlacementTerminal"),
		strings.Contains(query, "CloseSandboxOrphanCleanupTerminal"),
		strings.Contains(query, "ReconcileInstancePlacementTransitionCAS"),
		strings.Contains(query, "CloseNodeMigrationLeaseTerminal"):
		return pgconn.NewCommandTag("UPDATE 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
	}
}

func (db *reclaimAuditFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	return nil, fmt.Errorf("unexpected query: %s", query)
}

type scalarStringRow struct {
	v   string
	err error
}

func (r scalarStringRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return errors.New("unexpected scan count")
	}
	p, ok := dest[0].(*string)
	if !ok {
		return errors.New("dest is not *string")
	}
	*p = r.v
	return nil
}

type scalarInt64Row struct {
	v int64
}

func (r scalarInt64Row) Scan(dest ...any) error {
	if len(dest) != 1 {
		return errors.New("unexpected scan count")
	}
	p, ok := dest[0].(*int64)
	if !ok {
		return errors.New("dest is not *int64")
	}
	*p = r.v
	return nil
}

func (db *reclaimAuditFakeDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "SELECT instance_id FROM sandbox_instance_placements"):
		if db.placement == nil {
			return multiCloudErrorRow{err: pgx.ErrNoRows}
		}
		return scalarStringRow{v: db.placement.InstanceID}
	case strings.Contains(query, "SELECT instance_id FROM sandbox_orphan_cleanups"):
		if db.orphan == nil {
			return multiCloudErrorRow{err: pgx.ErrNoRows}
		}
		return scalarStringRow{v: db.orphan.InstanceID}
	case strings.Contains(query, "SELECT instance_id FROM instance_placement_transitions"):
		if db.transition == nil {
			return multiCloudErrorRow{err: pgx.ErrNoRows}
		}
		return scalarStringRow{v: db.transition.InstanceID}
	case strings.Contains(query, "SELECT instance_id FROM node_migration_leases"):
		if db.lease == nil {
			return multiCloudErrorRow{err: pgx.ErrNoRows}
		}
		return scalarStringRow{v: db.lease.InstanceID}
	case strings.Contains(query, "LockInstanceAnyState"):
		if db.instance == nil {
			return multiCloudErrorRow{err: pgx.ErrNoRows}
		}
		return multiCloudStructRow{val: *db.instance}
	case strings.Contains(query, "LockSandboxPlacementByID"):
		if db.placement == nil {
			return multiCloudErrorRow{err: pgx.ErrNoRows}
		}
		return multiCloudStructRow{val: *db.placement}
	case strings.Contains(query, "LockSandboxOrphanCleanupByID"):
		if db.orphan == nil {
			return multiCloudErrorRow{err: pgx.ErrNoRows}
		}
		return multiCloudStructRow{val: *db.orphan}
	case strings.Contains(query, "LockInstancePlacementTransitionByID"):
		if db.transition == nil {
			return multiCloudErrorRow{err: pgx.ErrNoRows}
		}
		return multiCloudStructRow{val: *db.transition}
	case strings.Contains(query, "LockNodeMigrationLeaseByID"):
		if db.lease == nil {
			return multiCloudErrorRow{err: pgx.ErrNoRows}
		}
		return multiCloudStructRow{val: *db.lease}
	case strings.Contains(query, "GetExecutionTargetWithSandboxConfig"):
		return multiCloudStructRow{val: db.target}
	case strings.Contains(query, "CloseSandboxPlacementTerminal"),
		strings.Contains(query, "CloseSandboxOrphanCleanupTerminal"),
		strings.Contains(query, "ReconcileInstancePlacementTransitionCAS"),
		strings.Contains(query, "CloseNodeMigrationLeaseTerminal"):
		return scalarInt64Row{v: 1}
	default:
		return multiCloudErrorRow{err: fmt.Errorf("unexpected query row: %s", query)}
	}
}

type reclaimAuditFakeTx struct {
	pgx.Tx
	db *reclaimAuditFakeDB
}

func (t reclaimAuditFakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.db.Exec(ctx, sql, args...)
}

func (t reclaimAuditFakeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

type reclaimAuditFakeStore struct {
	Store
	db     *reclaimAuditFakeDB
	scopes []store.Scope
}

func (s *reclaimAuditFakeStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *reclaimAuditFakeStore) WithScope(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries) error) error {
	s.scopes = append(s.scopes, sc)
	return fn(sqlc.New(s.db))
}

func (s *reclaimAuditFakeStore) WithScopeTx(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.scopes = append(s.scopes, sc)
	return fn(sqlc.New(s.db), reclaimAuditFakeTx{db: s.db})
}

func findLifecycleAudits(rows []capturedServiceAuditRow) []capturedServiceAuditRow {
	var out []capturedServiceAuditRow
	for _, r := range rows {
		if r.Action == audit.ActionCloudResourceLifecycle {
			out = append(out, r)
		}
	}
	return out
}

func TestMultiCloudServiceRecordCloudResourceLifecycleActionDirect(t *testing.T) {
	db := &reclaimAuditFakeDB{}
	q := sqlc.New(db)

	t.Run("nil recorder is safe no-op", func(t *testing.T) {
		svc := NewMultiCloudService(&reclaimAuditFakeStore{db: db}, nil)
		if err := svc.RecordCloudResourceLifecycleAction(context.Background(), q, audit.CloudResourceLifecycleAction{}); err != nil {
			t.Fatalf("nil recorder returned error: %v", err)
		}
		if len(db.audits) != 0 {
			t.Fatalf("expected 0 audits, got %d", len(db.audits))
		}
	})

	t.Run("missing tenant_id is rejected", func(t *testing.T) {
		svc := NewMultiCloudService(&reclaimAuditFakeStore{db: db}, audit.NewRecorder(clock.Real{}))
		err := svc.RecordCloudResourceLifecycleAction(context.Background(), q, audit.CloudResourceLifecycleAction{
			ActionKind:    audit.CloudActionProvision,
			TriggerSource: audit.TriggerLifecycleWorker,
			TargetID:      "tgt_1",
			Outcome:       audit.OutcomeDispatched,
		})
		if err == nil || !strings.Contains(err.Error(), "tenant_id") {
			t.Fatalf("err = %v, want tenant_id validation error", err)
		}
	})

	t.Run("explicit tenant_id and typed fields emitted", func(t *testing.T) {
		db.audits = nil
		svc := NewMultiCloudService(&reclaimAuditFakeStore{db: db}, audit.NewRecorder(clock.Real{}))
		err := svc.RecordCloudResourceLifecycleAction(context.Background(), q, audit.CloudResourceLifecycleAction{
			TenantID:          "tnt_direct",
			ActionKind:        audit.CloudActionDeleteCompute,
			TriggerSource:     audit.TriggerUserAPI,
			ActorType:         audit.ActorUser,
			ActorID:           "usr_1",
			TargetID:          "tgt_byoc",
			InstanceID:        "ins_1",
			PlacementID:       "plm_1",
			ProviderHandle:    "i-123",
			BillingState:      audit.BillingStateRetiredPendingStop,
			ReservedCompute:   audit.BoolPtr(true),
			ReservedDiskBytes: audit.Int64Ptr(40_000_000_000),
			Outcome:           audit.OutcomeDispatched,
		})
		if err != nil {
			t.Fatalf("RecordCloudResourceLifecycleAction: %v", err)
		}
		if len(db.audits) != 1 {
			t.Fatalf("audits = %d, want 1", len(db.audits))
		}
		row := db.audits[0]
		if !row.TenantID.Valid || row.TenantID.String != "tnt_direct" {
			t.Fatalf("TenantID = %+v, want tnt_direct", row.TenantID)
		}
		if row.Action != audit.ActionCloudResourceLifecycle || row.ResourceType != audit.ResourceTypeTarget || row.ResourceID != "tgt_byoc" {
			t.Fatalf("unexpected row header: %+v", row)
		}
		if row.Params["action_kind"] != "delete_compute" || row.Params["outcome"] != "dispatched" {
			t.Fatalf("unexpected params: %+v", row.Params)
		}
	})
}

func TestResolveReclaimableResourceEmitsCloudResourceLifecycleAuditMatrix(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()

	cases := []struct {
		name               string
		ctx                context.Context
		setupDB            func() *reclaimAuditFakeDB
		input              ResolveReclaimableResourceInput
		wantLegacyAction   string
		wantActionKind     string
		wantTriggerSource  string
		wantBillingState   string
		wantOutcome        string
		wantReservedComp   *bool
		wantReservedDisk   *int64
		wantPlacementID    string
		wantOrphanID       string
		wantMigrationID    string
		wantProviderHandle string
	}{
		{
			name: "BYOC placement physical destroy by tenant admin",
			ctx:  context.Background(),
			setupDB: func() *reclaimAuditFakeDB {
				return &reclaimAuditFakeDB{
					instance: &sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning)},
					target:   sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_aws", TenantID: "tnt_1", SandboxDriver: domain.CloudVMDriverAWSEC2},
					placement: &sqlc.SandboxInstancePlacement{
						ID:                "plm_byoc",
						TenantID:          "tnt_1",
						OriginalProjectID: "prj_1",
						InstanceID:        "ins_1",
						TargetID:          "tgt_aws",
						Role:              "retired_byoc_pending_confirm",
						ProviderHandle:    "i-aws-01",
						FenceSeq:          3,
						ReservedCompute:   true,
						ReservedDiskBytes: 20_000,
					},
				}
			},
			input: ResolveReclaimableResourceInput{
				TenantID:             "tnt_1",
				TargetID:             "tgt_aws",
				ResourceKind:         domain.ReclaimResourcePlacement,
				ResourceID:           "plm_byoc",
				RequestedReclaimKind: domain.ReclaimKindBYOCVM,
				VerificationNote:     "confirmed destroy",
				ActorUserID:          "usr_tadmin",
			},
			wantLegacyAction:   "destroyTargetReclaimablePlacement",
			wantActionKind:     "delete_compute",
			wantTriggerSource:  "user_api",
			wantBillingState:   "retired_pending_stop",
			wantOutcome:        "dispatched",
			wantReservedComp:   audit.BoolPtr(true),
			wantReservedDisk:   audit.Int64Ptr(20_000),
			wantPlacementID:    "plm_byoc",
			wantProviderHandle: "i-aws-01",
		},
		{
			name: "BYOC disk-only residual placement physical destroy emits delete_disk",
			ctx:  context.Background(),
			setupDB: func() *reclaimAuditFakeDB {
				return &reclaimAuditFakeDB{
					instance: &sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning)},
					target:   sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_aws", TenantID: "tnt_1", SandboxDriver: domain.CloudVMDriverAWSEC2},
					placement: &sqlc.SandboxInstancePlacement{
						ID:                        "plm_disk",
						TenantID:                  "tnt_1",
						OriginalProjectID:         "prj_1",
						InstanceID:                "ins_1",
						TargetID:                  "tgt_aws",
						Role:                      "retired_byoc_pending_confirm",
						ByocComputeAbsentVerified: true,
						FenceSeq:                  4,
						ReservedCompute:           false,
						ReservedDiskBytes:         50_000,
					},
				}
			},
			input: ResolveReclaimableResourceInput{
				TenantID:             "tnt_1",
				TargetID:             "tgt_aws",
				ResourceKind:         domain.ReclaimResourcePlacement,
				ResourceID:           "plm_disk",
				RequestedReclaimKind: domain.ReclaimKindBYOCVM,
				VerificationNote:     "confirmed disk destroy",
				ActorUserID:          "usr_tadmin",
			},
			wantLegacyAction:  "destroyTargetReclaimablePlacement",
			wantActionKind:    "delete_disk",
			wantTriggerSource: "user_api",
			wantBillingState:  "stopped_storage_only",
			wantOutcome:       "dispatched",
			wantReservedComp:  audit.BoolPtr(false),
			wantReservedDisk:  audit.Int64Ptr(50_000),
			wantPlacementID:   "plm_disk",
		},
		{
			name: "D-079 manual recovery non-BYOC placement physical destroy emits purge_volumes",
			ctx:  context.Background(),
			setupDB: func() *reclaimAuditFakeDB {
				return &reclaimAuditFakeDB{
					instance: &sqlc.AgentInstance{ID: "ins_2", TenantID: "tnt_1", State: string(domain.StateRunning)},
					target:   sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_e2b", TenantID: "tnt_1", SandboxDriver: domain.SandboxDriverE2B},
					placement: &sqlc.SandboxInstancePlacement{
						ID:                        "plm_d079",
						TenantID:                  "tnt_1",
						OriginalProjectID:         "prj_1",
						InstanceID:                "ins_2",
						TargetID:                  "tgt_e2b",
						Role:                      "retired_awaiting_recovery_release",
						RetainedForManualRecovery: true,
						RetirementReason:          "d079_explicit_snapshot_migration_source",
						ProviderHandle:            "sbx-e2b-9",
						FenceSeq:                  2,
						ReservedCompute:           false,
						ReservedDiskBytes:         12_000,
					},
				}
			},
			input: ResolveReclaimableResourceInput{
				TenantID:               "tnt_1",
				TargetID:               "tgt_e2b",
				ResourceKind:           domain.ReclaimResourcePlacement,
				ResourceID:             "plm_d079",
				RequestedReclaimKind:   domain.ReclaimKindD079ManualRecovery,
				VerificationConclusion: "d079_data_exported_or_disposal_authorized",
				VerificationNote:       "data exported",
				ActorUserID:            "usr_tadmin",
			},
			wantLegacyAction:   "destroyTargetReclaimablePlacement",
			wantActionKind:     "purge_volumes",
			wantTriggerSource:  "user_api",
			wantBillingState:   "retired_pending_stop",
			wantOutcome:        "dispatched",
			wantReservedComp:   audit.BoolPtr(false),
			wantReservedDisk:   audit.Int64Ptr(12_000),
			wantPlacementID:    "plm_d079",
			wantProviderHandle: "sbx-e2b-9",
		},
		{
			name: "BYOC placement OOB reconcile by platform admin keeps resource tenant_id",
			ctx:  auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_sa", IsSuperAdmin: true}),
			setupDB: func() *reclaimAuditFakeDB {
				return &reclaimAuditFakeDB{
					instance: &sqlc.AgentInstance{ID: "ins_3", TenantID: "tnt_cust", State: string(domain.StatePurged)},
					target:   sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_gcp", TenantID: "tnt_cust", SandboxDriver: domain.CloudVMDriverGCPGCE},
					placement: &sqlc.SandboxInstancePlacement{
						ID:                "plm_oob",
						TenantID:          "tnt_cust",
						OriginalProjectID: "prj_c",
						InstanceID:        "ins_3",
						TargetID:          "tgt_gcp",
						Role:              "retired_byoc_pending_confirm",
						ProviderHandle:    "gce-vm-7",
						FenceSeq:          5,
						ReservedCompute:   true,
						ReservedDiskBytes: 30_000,
					},
				}
			},
			input: ResolveReclaimableResourceInput{
				TenantID:               "tnt_cust",
				TargetID:               "tgt_gcp",
				ResourceKind:           domain.ReclaimResourcePlacement,
				ResourceID:             "plm_oob",
				RequestedReclaimKind:   domain.ReclaimKindBYOCVM,
				VerificationConclusion: "byoc_oob_drifted_resources_absent",
				VerificationNote:       "verified absent in GCP console",
				ActorIsPlatformAdmin:   true,
				ActorUserID:            "usr_sa",
			},
			wantLegacyAction:   "destroyTargetReclaimablePlacement",
			wantActionKind:     "oob_reconcile",
			wantTriggerSource:  "admin_reconcile",
			wantBillingState:   "deleted_verified",
			wantOutcome:        "oob_reconciled",
			wantReservedComp:   audit.BoolPtr(false),
			wantReservedDisk:   audit.Int64Ptr(0),
			wantPlacementID:    "plm_oob",
			wantProviderHandle: "gce-vm-7",
		},
		{
			name: "orphan cleanup OOB reconcile emits orphan_cleanup_id and oob_reconciled",
			ctx:  context.Background(),
			setupDB: func() *reclaimAuditFakeDB {
				return &reclaimAuditFakeDB{
					instance: &sqlc.AgentInstance{ID: "ins_4", TenantID: "tnt_1", State: string(domain.StateRunning)},
					target:   sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_os", TenantID: "tnt_1", SandboxDriver: domain.SandboxDriverOpenSandbox},
					orphan: &sqlc.SandboxOrphanCleanup{
						ID:                        "ocl_1",
						TenantID:                  "tnt_1",
						OriginalProjectID:         "prj_1",
						InstanceID:                "ins_4",
						TargetID:                  "tgt_os",
						CleanupState:              "pending_confirm",
						RetainedForManualRecovery: true,
						RetirementReason:          "d079_reclaim_unproven_write_isolation",
						ProviderHandle:            "os-ctr-4",
						FenceSeq:                  2,
						ReservedCompute:           true,
						ReservedDiskBytes:         8_000,
					},
				}
			},
			input: ResolveReclaimableResourceInput{
				TenantID:               "tnt_1",
				TargetID:               "tgt_os",
				ResourceKind:           domain.ReclaimResourceOrphanCleanup,
				ResourceID:             "ocl_1",
				RequestedReclaimKind:   domain.ReclaimKindD079ManualRecovery,
				VerificationConclusion: "d079_oob_exported_and_destroyed",
				VerificationNote:       "deleted manually",
				ActorUserID:            "usr_tadmin",
			},
			wantLegacyAction:   "destroyTargetReclaimablePlacement",
			wantActionKind:     "oob_reconcile",
			wantTriggerSource:  "admin_reconcile",
			wantBillingState:   "deleted_verified",
			wantOutcome:        "oob_reconciled",
			wantReservedComp:   audit.BoolPtr(false),
			wantReservedDisk:   audit.Int64Ptr(0),
			wantOrphanID:       "ocl_1",
			wantProviderHandle: "os-ctr-4",
		},
		{
			name: "orphan cleanup physical destroy emits purge_volumes dispatched",
			ctx:  context.Background(),
			setupDB: func() *reclaimAuditFakeDB {
				return &reclaimAuditFakeDB{
					instance: &sqlc.AgentInstance{ID: "ins_4b", TenantID: "tnt_1", State: string(domain.StateRunning)},
					target:   sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_os", TenantID: "tnt_1", SandboxDriver: domain.SandboxDriverOpenSandbox},
					orphan: &sqlc.SandboxOrphanCleanup{
						ID:                        "ocl_2",
						TenantID:                  "tnt_1",
						OriginalProjectID:         "prj_1",
						InstanceID:                "ins_4b",
						TargetID:                  "tgt_os",
						CleanupState:              "pending_delete",
						RetainedForManualRecovery: true,
						RetirementReason:          "d079_earlier_snapshot_kept_data",
						ComputeAbsentVerifiedAt:   pgtype.Timestamptz{Time: now, Valid: true},
						FenceSeq:                  6,
						ReservedCompute:           false,
						ReservedDiskBytes:         16_000,
					},
				}
			},
			input: ResolveReclaimableResourceInput{
				TenantID:               "tnt_1",
				TargetID:               "tgt_os",
				ResourceKind:           domain.ReclaimResourceOrphanCleanup,
				ResourceID:             "ocl_2",
				RequestedReclaimKind:   domain.ReclaimKindD079ManualRecovery,
				VerificationConclusion: "d079_data_exported_or_disposal_authorized",
				VerificationNote:       "authorized purge",
				ActorUserID:            "usr_tadmin",
			},
			wantLegacyAction:  "destroyTargetReclaimablePlacement",
			wantActionKind:    "purge_volumes",
			wantTriggerSource: "user_api",
			wantBillingState:  "stopped_storage_only",
			wantOutcome:       "dispatched",
			wantReservedComp:  audit.BoolPtr(false),
			wantReservedDisk:  audit.Int64Ptr(16_000),
			wantOrphanID:      "ocl_2",
		},
		{
			name: "transition all_resources_absent emits reconcile_unknown and reconciled_absent alongside resolveMultiCloudTransition",
			ctx:  auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_sa", IsSuperAdmin: true}),
			setupDB: func() *reclaimAuditFakeDB {
				return &reclaimAuditFakeDB{
					instance: &sqlc.AgentInstance{ID: "ins_5", TenantID: "tnt_1", State: string(domain.StateFailed)},
					target:   sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_os", TenantID: "tnt_1", SandboxDriver: domain.SandboxDriverOpenSandbox},
					transition: &sqlc.InstancePlacementTransition{
						ID:               "trp_1",
						TenantID:         "tnt_1",
						InstanceID:       "ins_5",
						TargetID:         "tgt_os",
						DataGeneration:   2,
						DispatchRevision: 3,
					},
				}
			},
			input: ResolveReclaimableResourceInput{
				TenantID:                 "tnt_1",
				ResourceKind:             domain.ReclaimResourceTransition,
				ResourceID:               "trp_1",
				RequestedReclaimKind:     domain.ReclaimKindOrphanTransition,
				VerificationConclusion:   "all_resources_absent",
				VerificationNote:         "confirmed empty",
				ActorIsPlatformAdmin:     true,
				ActorUserID:              "usr_sa",
				ExpectedDispatchRevision: 3,
			},
			wantLegacyAction:  "resolveMultiCloudTransition",
			wantActionKind:    "reconcile_unknown",
			wantTriggerSource: "admin_reconcile",
			wantBillingState:  "deleted_verified",
			wantOutcome:       "reconciled_absent",
			wantReservedComp:  audit.BoolPtr(false),
			wantReservedDisk:  audit.Int64Ptr(0),
		},
		{
			name: "transition retained_volumes_present emits reconcile_unknown with stopped_storage_only",
			ctx:  context.Background(),
			setupDB: func() *reclaimAuditFakeDB {
				return &reclaimAuditFakeDB{
					instance: &sqlc.AgentInstance{ID: "ins_6", TenantID: "tnt_1", State: string(domain.StateStopped)},
					target:   sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_os", TenantID: "tnt_1", SandboxDriver: domain.SandboxDriverOpenSandbox},
					transition: &sqlc.InstancePlacementTransition{
						ID:               "trp_2",
						TenantID:         "tnt_1",
						InstanceID:       "ins_6",
						TargetID:         "tgt_os",
						DataGeneration:   1,
						DispatchRevision: 1,
					},
				}
			},
			input: ResolveReclaimableResourceInput{
				TenantID:                 "tnt_1",
				TargetID:                 "tgt_os",
				ResourceKind:             domain.ReclaimResourceTransition,
				ResourceID:               "trp_2",
				RequestedReclaimKind:     domain.ReclaimKindOrphanTransition,
				VerificationConclusion:   "retained_volumes_present",
				VerificationNote:         "volumes retained",
				ActorUserID:              "usr_tadmin",
				ExpectedDispatchRevision: 1,
			},
			wantLegacyAction:  "destroyTargetReclaimablePlacement",
			wantActionKind:    "reconcile_unknown",
			wantTriggerSource: "admin_reconcile",
			wantBillingState:  "stopped_storage_only",
			wantOutcome:       "oob_reconciled",
			wantReservedComp:  audit.BoolPtr(false),
		},
		{
			name: "quarantined node migration lease resolved offline emits oob_reconcile with stopped_storage_only",
			ctx:  context.Background(),
			setupDB: func() *reclaimAuditFakeDB {
				return &reclaimAuditFakeDB{
					instance: &sqlc.AgentInstance{ID: "ins_7", TenantID: "tnt_1", State: string(domain.StateFailed)},
					target:   sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_node", TenantID: "tnt_1", Type: "docker"},
					lease: &sqlc.NodeMigrationLease{
						ID:                "nml_1",
						TenantID:          "tnt_1",
						OriginalProjectID: "prj_1",
						InstanceID:        "ins_7",
						MigrationID:       "mig_7",
						TargetID:          "tgt_node",
						NodeID:            "nod_1",
						State:             "quarantined_post_cutover_modified",
						FenceSeq:          4,
					},
				}
			},
			input: ResolveReclaimableResourceInput{
				TenantID:               "tnt_1",
				TargetID:               "tgt_node",
				ResourceKind:           domain.ReclaimResourceNodeMigrationLease,
				ResourceID:             "nml_1",
				RequestedReclaimKind:   domain.ReclaimKindQuarantinedNodeLease,
				VerificationConclusion: "quarantined_source_restored_offline",
				VerificationNote:       "restored offline on source node",
				ActorUserID:            "usr_tadmin",
			},
			wantLegacyAction:  "destroyTargetReclaimablePlacement",
			wantActionKind:    "oob_reconcile",
			wantTriggerSource: "admin_reconcile",
			wantBillingState:  "stopped_storage_only",
			wantOutcome:       "oob_reconciled",
			wantReservedComp:  audit.BoolPtr(false),
			wantMigrationID:   "mig_7",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := tc.setupDB()
			st := &reclaimAuditFakeStore{db: db}
			svc := NewMultiCloudService(st, audit.NewRecorder(clock.Real{}))
			if err := svc.ResolveReclaimableResource(tc.ctx, tc.input); err != nil {
				t.Fatalf("ResolveReclaimableResource: %v", err)
			}
			if len(db.audits) != 2 {
				t.Fatalf("total audits = %d, want 2 (legacy + D-149): %+v", len(db.audits), db.audits)
			}
			if db.audits[0].Action != tc.wantLegacyAction {
				t.Fatalf("legacy audit action = %q, want %q", db.audits[0].Action, tc.wantLegacyAction)
			}
			d149 := findLifecycleAudits(db.audits)
			if len(d149) != 1 {
				t.Fatalf("D-149 lifecycle audits = %d, want 1", len(d149))
			}
			row := d149[0]
			if !row.TenantID.Valid || row.TenantID.String != tc.input.TenantID {
				t.Fatalf("TenantID = %+v, want %q", row.TenantID, tc.input.TenantID)
			}
			if row.ResourceType != audit.ResourceTypeTarget {
				t.Fatalf("ResourceType = %q, want target", row.ResourceType)
			}
			if row.Params["action_kind"] != tc.wantActionKind {
				t.Fatalf("action_kind = %#v, want %q", row.Params["action_kind"], tc.wantActionKind)
			}
			if row.Params["trigger_source"] != tc.wantTriggerSource {
				t.Fatalf("trigger_source = %#v, want %q", row.Params["trigger_source"], tc.wantTriggerSource)
			}
			if tc.wantBillingState != "" && row.Params["billing_state"] != tc.wantBillingState {
				t.Fatalf("billing_state = %#v, want %q", row.Params["billing_state"], tc.wantBillingState)
			}
			if row.Params["outcome"] != tc.wantOutcome {
				t.Fatalf("outcome = %#v, want %q", row.Params["outcome"], tc.wantOutcome)
			}
			if tc.wantReservedComp != nil {
				if got, ok := row.Params["reserved_compute"].(bool); !ok || got != *tc.wantReservedComp {
					t.Fatalf("reserved_compute = %#v, want %v", row.Params["reserved_compute"], *tc.wantReservedComp)
				}
			}
			if tc.wantReservedDisk != nil {
				if got, ok := row.Params["reserved_disk_bytes"].(float64); !ok || int64(got) != *tc.wantReservedDisk {
					t.Fatalf("reserved_disk_bytes = %#v, want %d", row.Params["reserved_disk_bytes"], *tc.wantReservedDisk)
				}
			}
			if tc.wantPlacementID != "" && row.Params["placement_id"] != tc.wantPlacementID {
				t.Fatalf("placement_id = %#v, want %q", row.Params["placement_id"], tc.wantPlacementID)
			}
			if tc.wantOrphanID != "" && row.Params["orphan_cleanup_id"] != tc.wantOrphanID {
				t.Fatalf("orphan_cleanup_id = %#v, want %q", row.Params["orphan_cleanup_id"], tc.wantOrphanID)
			}
			if tc.wantMigrationID != "" && row.Params["migration_id"] != tc.wantMigrationID {
				t.Fatalf("migration_id = %#v, want %q", row.Params["migration_id"], tc.wantMigrationID)
			}
			if tc.wantProviderHandle != "" && row.Params["provider_handle"] != tc.wantProviderHandle {
				t.Fatalf("provider_handle = %#v, want %q", row.Params["provider_handle"], tc.wantProviderHandle)
			}
		})
	}

	t.Run("nil audit recorder succeeds cleanly across ResolveReclaimableResource", func(t *testing.T) {
		db := &reclaimAuditFakeDB{
			instance: &sqlc.AgentInstance{ID: "ins_nil", TenantID: "tnt_1", State: string(domain.StateRunning)},
			target:   sqlc.GetExecutionTargetWithSandboxConfigRow{ID: "tgt_aws", TenantID: "tnt_1", SandboxDriver: domain.CloudVMDriverAWSEC2},
			placement: &sqlc.SandboxInstancePlacement{
				ID: "plm_nil", TenantID: "tnt_1", OriginalProjectID: "prj_1", InstanceID: "ins_nil",
				TargetID: "tgt_aws", Role: "retired_byoc_pending_confirm",
			},
		}
		svc := NewMultiCloudService(&reclaimAuditFakeStore{db: db}, nil)
		err := svc.ResolveReclaimableResource(context.Background(), ResolveReclaimableResourceInput{
			TenantID: "tnt_1", TargetID: "tgt_aws", ResourceKind: domain.ReclaimResourcePlacement,
			ResourceID: "plm_nil", RequestedReclaimKind: domain.ReclaimKindBYOCVM,
			VerificationNote: "ok", ActorUserID: "usr_1",
		})
		if err != nil {
			t.Fatalf("nil audit error: %v", err)
		}
		if len(db.audits) != 0 {
			t.Fatalf("expected 0 audits, got %d", len(db.audits))
		}
	})
}
