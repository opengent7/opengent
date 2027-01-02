package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func populateNonZeroAgentInstance(now time.Time) sqlc.AgentInstance {
	var inst sqlc.AgentInstance
	v := reflect.ValueOf(&inst).Elem()
	t := v.Type()
	for i := range t.NumField() {
		f := v.Field(i)
		name := t.Field(i).Name
		switch f.Type() {
		case reflect.TypeOf(""):
			f.SetString("val_" + name)
		case reflect.TypeOf(int64(0)):
			f.SetInt(int64(100 + i))
		case reflect.TypeOf(int32(0)):
			f.SetInt(int64(10 + i))
		case reflect.TypeOf(true):
			f.SetBool(i%2 == 0)
		case reflect.TypeOf([]byte(nil)):
			f.SetBytes([]byte("bytes_" + name))
		case reflect.TypeOf([]string(nil)):
			f.Set(reflect.ValueOf([]string{"s1_" + name, "s2_" + name}))
		case reflect.TypeOf(pgtype.Text{}):
			f.Set(reflect.ValueOf(pgtype.Text{String: "txt_" + name, Valid: true}))
		case reflect.TypeOf(pgtype.Int4{}):
			f.Set(reflect.ValueOf(pgtype.Int4{Int32: int32(20 + i), Valid: true}))
		case reflect.TypeOf(pgtype.Timestamptz{}):
			f.Set(reflect.ValueOf(pgtype.Timestamptz{Time: now.Add(time.Duration(i) * time.Minute), Valid: true}))
		default:
			panic(fmt.Sprintf("unsupported AgentInstance field type %s (%v)", name, f.Type()))
		}
	}
	return inst
}

func TestInstanceViewRowFromAgentInstanceCompleteness(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	full := populateNonZeroAgentInstance(now)
	got := instanceViewRowFromAgentInstance(full)

	gotVal := reflect.ValueOf(got)
	gotType := gotVal.Type()
	fullVal := reflect.ValueOf(full)
	for i := range gotType.NumField() {
		name := gotType.Field(i).Name
		want := fullVal.FieldByName(name)
		require.True(t, want.IsValid(), "AgentInstance missing field %s", name)
		require.Equal(t, want.Interface(), gotVal.Field(i).Interface(), "field %s not faithfully projected", name)
	}
}

func buildRealisticPopulatedAgentInstance(id string, state domain.InstanceState, now time.Time) sqlc.AgentInstance {
	receiptRaw, _ := json.Marshal(domain.PolicyReceipt{
		ProjectionVersion:  domain.ManagedProjectionVersion,
		RunOpID:            "op_run_" + id,
		BootEpoch:          "boot_" + id,
		ConfigSeq:          14,
		PolicyGeneration:   8,
		CapabilityRevision: 3,
		NormalizedDigest:   strings.Repeat("a", 64),
		Loaded:             true,
		MCPLimitations:     []domain.MCPLimitation{{Name: "legacy-mcp", Reason: "runtime_upgrade_required"}},
	})
	migrations := make([]int, 250)
	for i := range migrations {
		migrations[i] = i + 1
	}
	migrationsRaw, _ := json.Marshal(migrations)
	desiredGrants := make([]string, 24)
	appliedGrants := make([]string, 24)
	for i := range desiredGrants {
		desiredGrants[i] = fmt.Sprintf("cap:grant:%02d:%s", i, strings.Repeat("g", 48))
		appliedGrants[i] = fmt.Sprintf("cap:grant:%02d:%s", i, strings.Repeat("a", 48))
	}
	directEnvKeys := make([]string, 16)
	for i := range directEnvKeys {
		directEnvKeys[i] = fmt.Sprintf("MCP_DIRECT_TOKEN_%02d", i)
	}
	return sqlc.AgentInstance{
		ID:                                id,
		TenantID:                          "ten_1",
		ProjectID:                         "prj_00",
		OwnerID:                           "usr_1",
		Name:                              "inst-" + id,
		State:                             string(state),
		DesiredState:                      string(state),
		TargetID:                          text("tgt_pause"),
		NodeID:                            pgtype.Text{},
		InstanceClass:                     "class-0",
		CpuMillis:                         4000,
		MemoryBytes:                       8 << 30,
		DiskBytes:                         50 << 30,
		RuntimeVersionID:                  "rt_new",
		Image:                             "registry.test/runtime:v2",
		SandboxRuntime:                    "e2b",
		ActualState:                       string(state),
		ActualDetail:                      "healthy",
		StatusReason:                      "reason_" + id,
		StatusMessage:                     "status message for " + id,
		DeleteAfter:                       ts(now.Add(24 * time.Hour)),
		Pinned:                            state == domain.StateRunning,
		LastActiveAt:                      ts(now.Add(-10 * time.Minute)),
		StateChangedAt:                    ts(now.Add(-30 * time.Minute)),
		CreatedAt:                         ts(now.Add(-2 * time.Hour)),
		UpdatedAt:                         ts(now.Add(-1 * time.Minute)),
		SandboxLevel:                      "strict",
		KeepAwakeUntil:                    ts(now.Add(2 * time.Hour)),
		SessionRevokeVersion:              5,
		ActualStateChangedAt:              ts(now.Add(-29 * time.Minute)),
		NodeRecoveryAttempts:              2,
		NodeRecoveryNotBefore:             ts(now.Add(5 * time.Minute)),
		TunnelCertSerial:                  "cert-serial-v0-" + strings.Repeat("f", 32),
		SnapshotKey:                       bytes.Repeat([]byte("S"), 2048),
		ReclaimNoticeRef:                  ts(now.Add(-48 * time.Hour)),
		ReclaimNoticeDay:                  pgtype.Int4{Int32: 7, Valid: true},
		ReclaimNoticeAt:                   ts(now.Add(-24 * time.Hour)),
		ArchiveSnapshotID:                 text("snp_arch_" + id),
		ArchiveExpiresAt:                  ts(now.Add(72 * time.Hour)),
		PendingRuntimeVersionID:           text("rt_next"),
		NextScheduledRunAt:                ts(now.Add(6 * time.Hour)),
		DataGeneration:                    4,
		CustomImageID:                     text("cimg_1"),
		CustomImageBuildID:                text("cimb_1"),
		PendingImage:                      domain.MarshalPendingImage("cimg_pending"),
		PlatformEntry:                     text("direct"),
		ImageWarning:                      domain.MarshalImageWarning(domain.InstanceImageWarning{Code: "custom_image_fallback", CustomImageID: "cimg_1", Reason: "build_missing", OccurredAt: now.Add(-5 * time.Minute), RuntimeVersionID: "rt_new"}),
		SessionDeadline:                   ts(now.Add(4 * time.Hour)),
		SessionCheckedAt:                  ts(now.Add(-5 * time.Minute)),
		SandboxImage:                      text("registry.test/runtime:v1"),
		SandboxRuntimeVersionID:           text("rt_old"),
		EgressWarning:                     domain.MarshalEgressWarning(domain.InstanceEgressWarning{Code: "egress_tighten_failed", Reason: "tighten_timeout", OccurredAt: now.Add(-4 * time.Minute), TargetID: "tgt_pause"}),
		SessionWarnedAt:                   ts(now.Add(-2 * time.Minute)),
		RebuildWarning:                    domain.MarshalRebuildWarning(domain.InstanceRebuildWarning{Code: "rebuild_data_not_protected", Reason: domain.RebuildWarningNoSnapshot, OccurredAt: now.Add(-3 * time.Minute), SnapshotID: "snp_1", OperationID: "op_1"}),
		ModelRestartRequiredAt:            pgtype.Timestamptz{},
		AgentVersions:                     []byte(`{"claude-code":"2.1.0","codex":"0.9.1"}`),
		ModelPlatformRestartedAt:          ts(now.Add(-20 * time.Minute)),
		EnvironmentIDStatus:               "applied",
		EnvironmentIDRunOpID:              text("op_env_1"),
		Revision:                          9,
		CapabilityRestartRequiredAt:       pgtype.Timestamptz{},
		CapabilityPlatformRestartedAt:     ts(now.Add(-25 * time.Minute)),
		DeliveredDirectMcpRunOpID:         text("op_mcp_1"),
		DeliveredDirectMcpEnvKeys:         directEnvKeys,
		McpGatewayUnsupportedServers:      []string{"legacy-mcp"},
		CapabilitySyncRevision:            3,
		RuntimeRunOpID:                    text("op_run_" + id),
		LastEnsureOpID:                    text("op_ensure_" + id),
		DataClass:                         "durable",
		ResolvedAgentVersions:             []byte(`{"claude-code":"2.1.0-resolved"}`),
		DesiredManagedPolicyDigest:        "digest-synced",
		AppliedManagedPolicyDigest:        "digest-synced",
		PolicyRestartRequiredAt:           pgtype.Timestamptz{},
		PolicyPlatformRestartedAt:         ts(now.Add(-22 * time.Minute)),
		LastRuntimeRolloutID:              "rollout_1",
		RuntimeVersionMutationSeq:         7,
		T3MigrationConfigSeq:              14,
		T3MigrationObservedRunOpID:        "op_run_" + id,
		T3MigrationBootEpoch:              "boot_" + id,
		T3MigrationMaxSeenBootID:          42,
		T3RecordedMigrations:              migrationsRaw,
		T3MigrationUnverifiedRuntimeID:    "rt_unverified",
		PolicyGeneration:                  8,
		PolicyRemotePending:               false,
		PolicyReceipt:                     receiptRaw,
		PolicyReceiptSeq:                  14,
		CapabilityDesiredRevision:         3,
		CapabilityDesiredDigest:           bytes.Repeat([]byte("D"), 64),
		CapabilityDesiredGrants:           desiredGrants,
		CapabilityAppliedGrants:           appliedGrants,
		CapabilityRevocationPending:       true,
		DataOwnerOpID:                     "op_owner_1",
		DataDispatched:                    true,
		DataVerified:                      true,
		TunnelCertV1Serial:                "cert-serial-v1-" + strings.Repeat("e", 32),
		ActiveMigrationID:                 text("mig_1"),
		PendingClearRollbackMigrationID:   text("mig_clear_1"),
		WinningCreateAttemptSeq:           pgtype.Int4{Int32: 1, Valid: true},
		CreationClosed:                    true,
		CleanFreezeActive:                 true,
		CleanFreezeFenceSeq:               99,
		LastAuthorizedRunFenceSeq:         98,
		LastAllocatedDataGeneration:       4,
		PreallocatedGeneration:            pgtype.Int4{Int32: 5, Valid: true},
		FreshCreateAllowedGeneration:      pgtype.Int4{Int32: 6, Valid: true},
		FreshCreatePriorTargetID:          text("tgt_prior"),
		FreshCreatePriorGeneration:        pgtype.Int4{Int32: 3, Valid: true},
		ReconciledAwaitingFreshGeneration: pgtype.Int4{Int32: 7, Valid: true},
		DirtySinceVerifiedSnapshot:        true,
		VerifiedCleanSnapshotID:           text("snp_clean_1"),
		VerifiedCleanDataGeneration:       pgtype.Int4{Int32: 4, Valid: true},
		VerifiedCleanAt:                   ts(now.Add(-15 * time.Minute)),
		VerifiedCleanBootMarker:           text("boot_marker_1"),
		VerifiedCleanOriginMigrationID:    text("mig_origin_1"),
	}
}

func legacyInstanceTimesReference(ctx context.Context, svc *InstanceService, q *sqlc.Queries, inst sqlc.AgentInstance) (InstanceTimes, error) {
	var out InstanceTimes
	if d, p, f := SessionTimes(inst, svc.sessionPolicy); d != nil {
		out.SessionDeadline, out.PlannedRestart, out.ForcedRestart = d, p, f
	}
	if svc.sandboxCaps != nil && inst.TargetID.Valid && domain.InstanceState(inst.State) != domain.StatePurged {
		caps, ok, err := svc.sandboxCaps(ctx, q, inst.TenantID, inst.TargetID.String)
		if err != nil {
			return InstanceTimes{}, err
		}
		if ok {
			wake := domain.SandboxWake(caps)
			if wake != "" {
				apply, err := tenantSandboxUpgradeApply(ctx, q, inst.TenantID)
				if err != nil {
					return InstanceTimes{}, err
				}
				out.SandboxWake, out.SandboxUpgradeApply = wake, apply
				if sandboxImageOf(inst).UpgradePending() {
					out.SandboxUpgrade = &SandboxUpgradeView{Apply: apply, SandboxRuntimeVersionID: inst.SandboxRuntimeVersionID.String}
				}
			}
		}
	}
	if inst.State == string(domain.StateRunning) || (!inst.Pinned && (inst.State == string(domain.StateHibernated) || inst.State == string(domain.StateStopped))) {
		pol, err := instanceLifecycle(ctx, q, inst)
		if err != nil {
			return InstanceTimes{}, err
		}
		out.Hibernate, out.Reclaim = HibernateAt(inst, pol), ReclaimAt(inst, pol)
	}
	return out, nil
}

type parityProjectionDB struct {
	*wakeDedupFakeDB
}

func (d *parityProjectionDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if strings.Contains(query, "-- name: ListLifecyclePolicyLayers ") {
		return newPR9StructRows(d.policies), nil
	}
	return d.wakeDedupFakeDB.Query(ctx, query, args...)
}

func TestInstanceViewProjectionParityMatrix(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	runningLoaded := buildRealisticPopulatedAgentInstance("ins_running_loaded", domain.StateRunning, now)

	runningFailed := buildRealisticPopulatedAgentInstance("ins_running_failed", domain.StateRunning, now)
	failedReceipt, err := json.Marshal(domain.PolicyReceipt{
		ProjectionVersion:  domain.ManagedProjectionVersion,
		RunOpID:            "op_run_ins_running_failed",
		BootEpoch:          "boot_ins_running_failed",
		ConfigSeq:          14,
		PolicyGeneration:   8,
		CapabilityRevision: 3,
		NormalizedDigest:   strings.Repeat("b", 64),
		Loaded:             false,
		Failures:           []string{"reload_failed"},
	})
	require.NoError(t, err)
	runningFailed.PolicyReceipt = failedReceipt

	runningPending := buildRealisticPopulatedAgentInstance("ins_running_pending", domain.StateRunning, now)
	runningPending.DesiredManagedPolicyDigest = "digest-new"
	runningPending.PolicyRestartRequiredAt = ts(now.Add(-2 * time.Minute))
	runningPending.CapabilityRestartRequiredAt = ts(now.Add(-3 * time.Minute))
	runningPending.ModelRestartRequiredAt = ts(now.Add(-4 * time.Minute))

	hibernatedNode := buildRealisticPopulatedAgentInstance("ins_hibernated_node", domain.StateHibernated, now)
	hibernatedNode.Pinned = false
	hibernatedNode.TargetID = text("tgt_node")
	hibernatedNode.NodeID = text("nod_1")

	hibernatedSandbox := buildRealisticPopulatedAgentInstance("ins_hibernated_sbx", domain.StateHibernated, now)
	hibernatedSandbox.Pinned = false
	hibernatedSandbox.TargetID = text("tgt_stop")

	deletePending := buildRealisticPopulatedAgentInstance("ins_delete_pending", domain.StateDeletePending, now)
	archived := buildRealisticPopulatedAgentInstance("ins_archived", domain.StateArchived, now)

	ephemeral := buildRealisticPopulatedAgentInstance("ins_ephemeral", domain.StateRunning, now)
	ephemeral.DataClass = "ephemeral"

	all := []sqlc.AgentInstance{
		runningLoaded, runningFailed, runningPending,
		hibernatedNode, hibernatedSandbox, deletePending, archived, ephemeral,
	}

	db := &parityProjectionDB{wakeDedupFakeDB: buildWakeDedupFixture()}
	db.instances = all
	db.classes = []sqlc.InstanceClass{{ID: "cls_0", TenantID: "ten_1", Key: "class-0"}}
	int64Ptr := func(v int64) *int64 { return &v }
	db.policies = []sqlc.LifecyclePolicy{{
		ID: "lp_ten", TenantID: "ten_1", Level: string(domain.PolicyTenant), ScopeID: "ten_1",
		Settings: domain.LifecycleSettings{IdleTimeoutMinutes: int64Ptr(60), ReclaimAfterDays: int64Ptr(14)}.JSON(),
	}}
	db.projectRoles = map[string]string{"prj_00": "project_member"}

	tsvc := newWakeDedupTargetService()
	st := newWakeDedupRTTStore(db)
	svc := NewInstanceService(st, nil, clocktest.New(now), nil, ConnectOptions{EnvDomain: "env.example.com"})
	wireInstanceServiceWithTargets(svc, tsvc, true)

	ctx := pr9AdminCtx("ten_1", "usr_1")

	listSnap, err := svc.ListSnapshot(ctx, InstanceFilter{Scope: "tenant"}, 50, "")
	require.NoError(t, err)
	require.Equal(t, int64(1), st.queryCount("ListInstanceViewsPage"))
	require.Equal(t, int64(0), st.queryCount("ListInstancesPage"))
	require.Len(t, listSnap.Page.Items, len(all))

	listPlain, err := svc.List(ctx, InstanceFilter{Scope: "tenant"}, 50, "")
	require.NoError(t, err)
	require.Equal(t, listSnap.Page.Items, listPlain.Items)

	q := sqlc.New(db)
	for i, raw := range all {
		legacyView := newInstanceView(raw)
		narrowFromList := listSnap.Page.Items[i]

		require.Equal(t, legacyView, narrowFromList, "ListSnapshot InstanceView parity for %s", raw.ID)
		require.Equal(t, listSnap.Gate.For(legacyView), listSnap.Gate.For(narrowFromList), "EnvironmentGate parity for %s", raw.ID)
		require.Equal(t, legacyView.PolicyRestartRequiredAt(), narrowFromList.PolicyRestartRequiredAt(), "PolicyRestartRequiredAt parity for %s", raw.ID)
		require.Equal(t, legacyView.DesiredManagedPolicyDigest(), narrowFromList.DesiredManagedPolicyDigest(), "DesiredManagedPolicyDigest parity for %s", raw.ID)
		require.Equal(t, legacyView.AppliedManagedPolicyDigest(), narrowFromList.AppliedManagedPolicyDigest(), "AppliedManagedPolicyDigest parity for %s", raw.ID)
		require.Equal(t, legacyView.PolicyApplication(), narrowFromList.PolicyApplication(), "PolicyApplication parity for %s", raw.ID)

		getView, err := svc.Get(ctx, raw.ID)
		require.NoError(t, err)
		require.Equal(t, legacyView, getView, "Get InstanceView parity for %s", raw.ID)

		getSnap, err := svc.GetSnapshot(ctx, raw.ID)
		require.NoError(t, err)
		require.Equal(t, legacyView, getSnap.Instance, "GetSnapshot InstanceView parity for %s", raw.ID)
		require.Equal(t, listSnap.Gate.For(legacyView), getSnap.Gate.For(getSnap.Instance), "GetSnapshot EnvironmentGate parity for %s", raw.ID)
		require.Equal(t, listSnap.Times[raw.ID], getSnap.Times[raw.ID], "ListSnapshot vs GetSnapshot InstanceTimes parity for %s", raw.ID)

		refTimes, err := legacyInstanceTimesReference(context.Background(), svc, q, raw)
		require.NoError(t, err)
		gotTimes := getSnap.Times[raw.ID]
		require.Equal(t, refTimes.Hibernate, gotTimes.Hibernate, "HibernateAt parity for %s", raw.ID)
		require.Equal(t, refTimes.Reclaim, gotTimes.Reclaim, "ReclaimAt parity for %s", raw.ID)
		require.Equal(t, refTimes.SessionDeadline, gotTimes.SessionDeadline, "SessionDeadline parity for %s", raw.ID)
		require.Equal(t, refTimes.PlannedRestart, gotTimes.PlannedRestart, "PlannedRestart parity for %s", raw.ID)
		require.Equal(t, refTimes.ForcedRestart, gotTimes.ForcedRestart, "ForcedRestart parity for %s", raw.ID)
		require.Equal(t, refTimes.SandboxWake, gotTimes.SandboxWake, "SandboxWake parity for %s", raw.ID)
		require.Equal(t, refTimes.SandboxUpgradeApply, gotTimes.SandboxUpgradeApply, "SandboxUpgradeApply parity for %s", raw.ID)
		require.Equal(t, refTimes.SandboxUpgrade, gotTimes.SandboxUpgrade, "SandboxUpgrade parity for %s", raw.ID)
	}

	require.Equal(t, int64(0), st.queryCount("GetInstance"))
	require.Equal(t, int64(2*len(all)), st.queryCount("GetInstanceView"))
	require.Equal(t, "loaded", listSnap.Page.Items[0].PolicyApplication().State)
	require.Equal(t, "failed", listSnap.Page.Items[1].PolicyApplication().State)
	require.Equal(t, "pending", listSnap.Page.Items[2].PolicyApplication().State)
	require.Equal(t, "unknown", listSnap.Page.Items[3].PolicyApplication().State)
	require.NotNil(t, listSnap.Page.Items[5].DeleteAfter)
	require.Nil(t, listSnap.Page.Items[5].ArchiveExpiresAt)
	require.NotNil(t, listSnap.Page.Items[6].ArchiveExpiresAt)
	require.Nil(t, listSnap.Page.Items[6].DeleteAfter)
	require.NotNil(t, listSnap.Times[runningLoaded.ID].SessionDeadline)
	require.NotNil(t, listSnap.Times[runningLoaded.ID].Hibernate)
	require.NotNil(t, listSnap.Times[runningLoaded.ID].SandboxUpgrade)
	require.NotNil(t, listSnap.Times[hibernatedSandbox.ID].Reclaim)
	require.NotNil(t, listSnap.Times[hibernatedSandbox.ID].WakeEstimateSeconds)
}

func estimateStructWireBytes(v any) int64 {
	rv := reflect.ValueOf(v)
	var total int64
	for i := range rv.NumField() {
		f := rv.Field(i)
		total += 4
		switch val := f.Interface().(type) {
		case string:
			total += int64(len(val))
		case []byte:
			total += int64(len(val))
		case []string:
			total += 20
			for _, s := range val {
				total += 4 + int64(len(s))
			}
		case int64:
			total += 8
		case int32:
			total += 4
		case bool:
			total++
		case pgtype.Text:
			if val.Valid {
				total += int64(len(val.String))
			}
		case pgtype.Int4:
			if val.Valid {
				total += 4
			}
		case pgtype.Timestamptz:
			if val.Valid {
				total += 8
			}
		}
	}
	return total
}

type benchFullRows struct {
	fakeEmptyRows
	items []sqlc.AgentInstance
	idx   int
}

func (r *benchFullRows) Next() bool {
	r.idx++
	return r.idx < len(r.items)
}

func (r *benchFullRows) Scan(dest ...any) error {
	src := r.items[r.idx]
	*dest[0].(*string) = src.ID
	*dest[1].(*string) = src.TenantID
	*dest[2].(*string) = src.ProjectID
	*dest[3].(*string) = src.OwnerID
	*dest[4].(*string) = src.Name
	*dest[5].(*string) = src.State
	*dest[6].(*string) = src.DesiredState
	*dest[7].(*pgtype.Text) = src.TargetID
	*dest[8].(*pgtype.Text) = src.NodeID
	*dest[9].(*string) = src.InstanceClass
	*dest[10].(*int64) = src.CpuMillis
	*dest[11].(*int64) = src.MemoryBytes
	*dest[12].(*int64) = src.DiskBytes
	*dest[13].(*string) = src.RuntimeVersionID
	*dest[14].(*string) = src.Image
	*dest[15].(*string) = src.SandboxRuntime
	*dest[16].(*string) = src.ActualState
	*dest[17].(*string) = src.ActualDetail
	*dest[18].(*string) = src.StatusReason
	*dest[19].(*string) = src.StatusMessage
	*dest[20].(*pgtype.Timestamptz) = src.DeleteAfter
	*dest[21].(*bool) = src.Pinned
	*dest[22].(*pgtype.Timestamptz) = src.LastActiveAt
	*dest[23].(*pgtype.Timestamptz) = src.StateChangedAt
	*dest[24].(*pgtype.Timestamptz) = src.CreatedAt
	*dest[25].(*pgtype.Timestamptz) = src.UpdatedAt
	*dest[26].(*string) = src.SandboxLevel
	*dest[27].(*pgtype.Timestamptz) = src.KeepAwakeUntil
	*dest[28].(*int64) = src.SessionRevokeVersion
	*dest[29].(*pgtype.Timestamptz) = src.ActualStateChangedAt
	*dest[30].(*int32) = src.NodeRecoveryAttempts
	*dest[31].(*pgtype.Timestamptz) = src.NodeRecoveryNotBefore
	*dest[32].(*string) = src.TunnelCertSerial
	*dest[33].(*[]byte) = append([]byte(nil), src.SnapshotKey...)
	*dest[34].(*pgtype.Timestamptz) = src.ReclaimNoticeRef
	*dest[35].(*pgtype.Int4) = src.ReclaimNoticeDay
	*dest[36].(*pgtype.Timestamptz) = src.ReclaimNoticeAt
	*dest[37].(*pgtype.Text) = src.ArchiveSnapshotID
	*dest[38].(*pgtype.Timestamptz) = src.ArchiveExpiresAt
	*dest[39].(*pgtype.Text) = src.PendingRuntimeVersionID
	*dest[40].(*pgtype.Timestamptz) = src.NextScheduledRunAt
	*dest[41].(*int32) = src.DataGeneration
	*dest[42].(*pgtype.Text) = src.CustomImageID
	*dest[43].(*pgtype.Text) = src.CustomImageBuildID
	*dest[44].(*[]byte) = append([]byte(nil), src.PendingImage...)
	*dest[45].(*pgtype.Text) = src.PlatformEntry
	*dest[46].(*[]byte) = append([]byte(nil), src.ImageWarning...)
	*dest[47].(*pgtype.Timestamptz) = src.SessionDeadline
	*dest[48].(*pgtype.Timestamptz) = src.SessionCheckedAt
	*dest[49].(*pgtype.Text) = src.SandboxImage
	*dest[50].(*pgtype.Text) = src.SandboxRuntimeVersionID
	*dest[51].(*[]byte) = append([]byte(nil), src.EgressWarning...)
	*dest[52].(*pgtype.Timestamptz) = src.SessionWarnedAt
	*dest[53].(*[]byte) = append([]byte(nil), src.RebuildWarning...)
	*dest[54].(*pgtype.Timestamptz) = src.ModelRestartRequiredAt
	*dest[55].(*[]byte) = append([]byte(nil), src.AgentVersions...)
	*dest[56].(*pgtype.Timestamptz) = src.ModelPlatformRestartedAt
	*dest[57].(*string) = src.EnvironmentIDStatus
	*dest[58].(*pgtype.Text) = src.EnvironmentIDRunOpID
	*dest[59].(*int64) = src.Revision
	*dest[60].(*pgtype.Timestamptz) = src.CapabilityRestartRequiredAt
	*dest[61].(*pgtype.Timestamptz) = src.CapabilityPlatformRestartedAt
	*dest[62].(*pgtype.Text) = src.DeliveredDirectMcpRunOpID
	*dest[63].(*[]string) = append([]string(nil), src.DeliveredDirectMcpEnvKeys...)
	*dest[64].(*[]string) = append([]string(nil), src.McpGatewayUnsupportedServers...)
	*dest[65].(*int64) = src.CapabilitySyncRevision
	*dest[66].(*pgtype.Text) = src.RuntimeRunOpID
	*dest[67].(*pgtype.Text) = src.LastEnsureOpID
	*dest[68].(*string) = src.DataClass
	*dest[69].(*[]byte) = append([]byte(nil), src.ResolvedAgentVersions...)
	*dest[70].(*string) = src.DesiredManagedPolicyDigest
	*dest[71].(*string) = src.AppliedManagedPolicyDigest
	*dest[72].(*pgtype.Timestamptz) = src.PolicyRestartRequiredAt
	*dest[73].(*pgtype.Timestamptz) = src.PolicyPlatformRestartedAt
	*dest[74].(*string) = src.LastRuntimeRolloutID
	*dest[75].(*int64) = src.RuntimeVersionMutationSeq
	*dest[76].(*int64) = src.T3MigrationConfigSeq
	*dest[77].(*string) = src.T3MigrationObservedRunOpID
	*dest[78].(*string) = src.T3MigrationBootEpoch
	*dest[79].(*int64) = src.T3MigrationMaxSeenBootID
	*dest[80].(*[]byte) = append([]byte(nil), src.T3RecordedMigrations...)
	*dest[81].(*string) = src.T3MigrationUnverifiedRuntimeID
	*dest[82].(*int64) = src.PolicyGeneration
	*dest[83].(*bool) = src.PolicyRemotePending
	*dest[84].(*[]byte) = append([]byte(nil), src.PolicyReceipt...)
	*dest[85].(*int64) = src.PolicyReceiptSeq
	*dest[86].(*int64) = src.CapabilityDesiredRevision
	*dest[87].(*[]byte) = append([]byte(nil), src.CapabilityDesiredDigest...)
	*dest[88].(*[]string) = append([]string(nil), src.CapabilityDesiredGrants...)
	*dest[89].(*[]string) = append([]string(nil), src.CapabilityAppliedGrants...)
	*dest[90].(*bool) = src.CapabilityRevocationPending
	*dest[91].(*string) = src.DataOwnerOpID
	*dest[92].(*bool) = src.DataDispatched
	*dest[93].(*bool) = src.DataVerified
	*dest[94].(*string) = src.TunnelCertV1Serial
	*dest[95].(*pgtype.Text) = src.ActiveMigrationID
	*dest[96].(*pgtype.Text) = src.PendingClearRollbackMigrationID
	*dest[97].(*pgtype.Int4) = src.WinningCreateAttemptSeq
	*dest[98].(*bool) = src.CreationClosed
	*dest[99].(*bool) = src.CleanFreezeActive
	*dest[100].(*int64) = src.CleanFreezeFenceSeq
	*dest[101].(*int64) = src.LastAuthorizedRunFenceSeq
	*dest[102].(*int32) = src.LastAllocatedDataGeneration
	*dest[103].(*pgtype.Int4) = src.PreallocatedGeneration
	*dest[104].(*pgtype.Int4) = src.FreshCreateAllowedGeneration
	*dest[105].(*pgtype.Text) = src.FreshCreatePriorTargetID
	*dest[106].(*pgtype.Int4) = src.FreshCreatePriorGeneration
	*dest[107].(*pgtype.Int4) = src.ReconciledAwaitingFreshGeneration
	*dest[108].(*bool) = src.DirtySinceVerifiedSnapshot
	*dest[109].(*pgtype.Text) = src.VerifiedCleanSnapshotID
	*dest[110].(*pgtype.Int4) = src.VerifiedCleanDataGeneration
	*dest[111].(*pgtype.Timestamptz) = src.VerifiedCleanAt
	*dest[112].(*pgtype.Text) = src.VerifiedCleanBootMarker
	*dest[113].(*pgtype.Text) = src.VerifiedCleanOriginMigrationID
	return nil
}

type benchNarrowRows struct {
	fakeEmptyRows
	items []sqlc.ListInstanceViewsPageRow
	idx   int
}

func (r *benchNarrowRows) Next() bool {
	r.idx++
	return r.idx < len(r.items)
}

func (r *benchNarrowRows) Scan(dest ...any) error {
	src := r.items[r.idx]
	*dest[0].(*string) = src.ID
	*dest[1].(*string) = src.TenantID
	*dest[2].(*string) = src.ProjectID
	*dest[3].(*string) = src.OwnerID
	*dest[4].(*string) = src.Name
	*dest[5].(*string) = src.State
	*dest[6].(*string) = src.DesiredState
	*dest[7].(*pgtype.Text) = src.TargetID
	*dest[8].(*pgtype.Text) = src.NodeID
	*dest[9].(*string) = src.InstanceClass
	*dest[10].(*int64) = src.CpuMillis
	*dest[11].(*int64) = src.MemoryBytes
	*dest[12].(*int64) = src.DiskBytes
	*dest[13].(*string) = src.RuntimeVersionID
	*dest[14].(*string) = src.Image
	*dest[15].(*string) = src.StatusReason
	*dest[16].(*string) = src.StatusMessage
	*dest[17].(*pgtype.Timestamptz) = src.DeleteAfter
	*dest[18].(*bool) = src.Pinned
	*dest[19].(*pgtype.Timestamptz) = src.LastActiveAt
	*dest[20].(*pgtype.Timestamptz) = src.StateChangedAt
	*dest[21].(*pgtype.Timestamptz) = src.CreatedAt
	*dest[22].(*pgtype.Timestamptz) = src.UpdatedAt
	*dest[23].(*pgtype.Timestamptz) = src.KeepAwakeUntil
	*dest[24].(*pgtype.Timestamptz) = src.ArchiveExpiresAt
	*dest[25].(*pgtype.Text) = src.PendingRuntimeVersionID
	*dest[26].(*pgtype.Text) = src.CustomImageID
	*dest[27].(*pgtype.Text) = src.CustomImageBuildID
	*dest[28].(*[]byte) = append([]byte(nil), src.PendingImage...)
	*dest[29].(*[]byte) = append([]byte(nil), src.ImageWarning...)
	*dest[30].(*pgtype.Timestamptz) = src.SessionDeadline
	*dest[31].(*pgtype.Timestamptz) = src.SessionCheckedAt
	*dest[32].(*pgtype.Text) = src.SandboxImage
	*dest[33].(*pgtype.Text) = src.SandboxRuntimeVersionID
	*dest[34].(*[]byte) = append([]byte(nil), src.EgressWarning...)
	*dest[35].(*[]byte) = append([]byte(nil), src.RebuildWarning...)
	*dest[36].(*pgtype.Timestamptz) = src.ModelRestartRequiredAt
	*dest[37].(*[]byte) = append([]byte(nil), src.AgentVersions...)
	*dest[38].(*string) = src.EnvironmentIDStatus
	*dest[39].(*int64) = src.Revision
	*dest[40].(*pgtype.Timestamptz) = src.CapabilityRestartRequiredAt
	*dest[41].(*[]string) = append([]string(nil), src.McpGatewayUnsupportedServers...)
	*dest[42].(*int64) = src.CapabilitySyncRevision
	*dest[43].(*pgtype.Text) = src.RuntimeRunOpID
	*dest[44].(*[]byte) = append([]byte(nil), src.ResolvedAgentVersions...)
	*dest[45].(*string) = src.DesiredManagedPolicyDigest
	*dest[46].(*string) = src.AppliedManagedPolicyDigest
	*dest[47].(*pgtype.Timestamptz) = src.PolicyRestartRequiredAt
	*dest[48].(*int64) = src.T3MigrationConfigSeq
	*dest[49].(*string) = src.T3MigrationObservedRunOpID
	*dest[50].(*string) = src.T3MigrationBootEpoch
	*dest[51].(*int64) = src.PolicyGeneration
	*dest[52].(*bool) = src.PolicyRemotePending
	*dest[53].(*[]byte) = append([]byte(nil), src.PolicyReceipt...)
	*dest[54].(*int64) = src.PolicyReceiptSeq
	*dest[55].(*int64) = src.CapabilityDesiredRevision
	return nil
}

type benchProjectionDB struct {
	pr9LifecycleDB
	fullRows   []sqlc.AgentInstance
	narrowRows []sqlc.ListInstanceViewsPageRow
}

func (d *benchProjectionDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListInstancesPage "):
		return &benchFullRows{items: d.fullRows, idx: -1}, nil
	case strings.Contains(query, "-- name: ListInstanceViewsPage "):
		return &benchNarrowRows{items: d.narrowRows, idx: -1}, nil
	default:
		return fakeEmptyRows{}, nil
	}
}

type benchFullRow struct {
	src sqlc.AgentInstance
}

func (r benchFullRow) Scan(dest ...any) error {
	rows := benchFullRows{items: []sqlc.AgentInstance{r.src}, idx: 0}
	return rows.Scan(dest...)
}

type benchNarrowRow struct {
	src sqlc.ListInstanceViewsPageRow
}

func (r benchNarrowRow) Scan(dest ...any) error {
	rows := benchNarrowRows{items: []sqlc.ListInstanceViewsPageRow{r.src}, idx: 0}
	return rows.Scan(dest...)
}

func (d *benchProjectionDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	id, _ := args[1].(string)
	switch {
	case strings.Contains(query, "-- name: GetInstance "):
		for _, inst := range d.fullRows {
			if inst.ID == id {
				return benchFullRow{src: inst}
			}
		}
	case strings.Contains(query, "-- name: GetInstanceView "):
		for _, row := range d.narrowRows {
			if row.ID == id {
				return benchNarrowRow{src: row}
			}
		}
	}
	return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
}

func BenchmarkInstanceViewProjectionFullVsNarrow(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	const n = 50
	full := make([]sqlc.AgentInstance, n)
	narrow := make([]sqlc.ListInstanceViewsPageRow, n)
	var fullWireBytes, narrowWireBytes int64
	for i := range n {
		inst := buildRealisticPopulatedAgentInstance(fmt.Sprintf("ins_%03d", i), domain.StateRunning, now)
		full[i] = inst
		nr := sqlc.ListInstanceViewsPageRow(instanceViewRowFromAgentInstance(inst))
		narrow[i] = nr
		fullWireBytes += estimateStructWireBytes(inst)
		narrowWireBytes += estimateStructWireBytes(nr)
	}
	db := &benchProjectionDB{fullRows: full, narrowRows: narrow}
	q := sqlc.New(db)
	ctx := context.Background()
	fullCols := float64(reflect.TypeOf(sqlc.AgentInstance{}).NumField())
	narrowCols := float64(reflect.TypeOf(sqlc.ListInstanceViewsPageRow{}).NumField())

	b.Run("List_Full_114Cols_50Instances", func(b *testing.B) {
		arg := sqlc.ListInstancesPageParams{TenantID: "ten_1", PageLimit: n + 1}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			rows, err := q.ListInstancesPage(ctx, arg)
			if err != nil {
				b.Fatal(err)
			}
			views := newInstanceViews(rows)
			if len(views) != n {
				b.Fatalf("got %d views", len(views))
			}
		}
		b.ReportMetric(fullCols, "cols/row")
		b.ReportMetric(float64(fullWireBytes), "wire_bytes/op")
	})

	b.Run("List_Narrow_56Cols_50Instances", func(b *testing.B) {
		arg := sqlc.ListInstanceViewsPageParams{TenantID: "ten_1", PageLimit: n + 1}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			rows, err := q.ListInstanceViewsPage(ctx, arg)
			if err != nil {
				b.Fatal(err)
			}
			page, _ := buildInstancePage(rows, n)
			if len(page.Items) != n {
				b.Fatalf("got %d views", len(page.Items))
			}
		}
		b.ReportMetric(narrowCols, "cols/row")
		b.ReportMetric(float64(narrowWireBytes), "wire_bytes/op")
	})

	b.Run("Get_Full_114Cols_50Instances", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			for i := range n {
				row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: "ten_1", ID: full[i].ID})
				if err != nil {
					b.Fatal(err)
				}
				v := newInstanceView(row)
				if v.ID == "" {
					b.Fatal("empty id")
				}
			}
		}
		b.ReportMetric(fullCols, "cols/row")
		b.ReportMetric(float64(fullWireBytes), "wire_bytes/op")
	})

	b.Run("Get_Narrow_56Cols_50Instances", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			for i := range n {
				row, err := q.GetInstanceView(ctx, sqlc.GetInstanceViewParams{TenantID: "ten_1", ID: full[i].ID})
				if err != nil {
					b.Fatal(err)
				}
				v := newInstanceViewFromRow(row)
				if v.ID == "" {
					b.Fatal("empty id")
				}
			}
		}
		b.ReportMetric(narrowCols, "cols/row")
		b.ReportMetric(float64(narrowWireBytes), "wire_bytes/op")
	})
}
