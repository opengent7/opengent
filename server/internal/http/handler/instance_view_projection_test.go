package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type handlerSandboxDriver struct {
	caps provider.Capabilities
}

func (d handlerSandboxDriver) Capabilities() provider.Capabilities { return d.caps }

func (d handlerSandboxDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

func projectAgentInstanceToViewRow(i sqlc.AgentInstance) sqlc.GetInstanceViewRow {
	return sqlc.GetInstanceViewRow{
		ID:                           i.ID,
		TenantID:                     i.TenantID,
		ProjectID:                    i.ProjectID,
		OwnerID:                      i.OwnerID,
		Name:                         i.Name,
		State:                        i.State,
		DesiredState:                 i.DesiredState,
		TargetID:                     i.TargetID,
		NodeID:                       i.NodeID,
		InstanceClass:                i.InstanceClass,
		CpuMillis:                    i.CpuMillis,
		MemoryBytes:                  i.MemoryBytes,
		DiskBytes:                    i.DiskBytes,
		RuntimeVersionID:             i.RuntimeVersionID,
		Image:                        i.Image,
		StatusReason:                 i.StatusReason,
		StatusMessage:                i.StatusMessage,
		DeleteAfter:                  i.DeleteAfter,
		Pinned:                       i.Pinned,
		LastActiveAt:                 i.LastActiveAt,
		StateChangedAt:               i.StateChangedAt,
		CreatedAt:                    i.CreatedAt,
		UpdatedAt:                    i.UpdatedAt,
		KeepAwakeUntil:               i.KeepAwakeUntil,
		ArchiveExpiresAt:             i.ArchiveExpiresAt,
		PendingRuntimeVersionID:      i.PendingRuntimeVersionID,
		CustomImageID:                i.CustomImageID,
		CustomImageBuildID:           i.CustomImageBuildID,
		PendingImage:                 i.PendingImage,
		ImageWarning:                 i.ImageWarning,
		SessionDeadline:              i.SessionDeadline,
		SessionCheckedAt:             i.SessionCheckedAt,
		SandboxImage:                 i.SandboxImage,
		SandboxRuntimeVersionID:      i.SandboxRuntimeVersionID,
		EgressWarning:                i.EgressWarning,
		RebuildWarning:               i.RebuildWarning,
		ModelRestartRequiredAt:       i.ModelRestartRequiredAt,
		AgentVersions:                i.AgentVersions,
		EnvironmentIDStatus:          i.EnvironmentIDStatus,
		Revision:                     i.Revision,
		CapabilityRestartRequiredAt:  i.CapabilityRestartRequiredAt,
		McpGatewayUnsupportedServers: i.McpGatewayUnsupportedServers,
		CapabilitySyncRevision:       i.CapabilitySyncRevision,
		RuntimeRunOpID:               i.RuntimeRunOpID,
		ResolvedAgentVersions:        i.ResolvedAgentVersions,
		DesiredManagedPolicyDigest:   i.DesiredManagedPolicyDigest,
		AppliedManagedPolicyDigest:   i.AppliedManagedPolicyDigest,
		PolicyRestartRequiredAt:      i.PolicyRestartRequiredAt,
		T3MigrationConfigSeq:         i.T3MigrationConfigSeq,
		T3MigrationObservedRunOpID:   i.T3MigrationObservedRunOpID,
		T3MigrationBootEpoch:         i.T3MigrationBootEpoch,
		PolicyGeneration:             i.PolicyGeneration,
		PolicyRemotePending:          i.PolicyRemotePending,
		PolicyReceipt:                i.PolicyReceipt,
		PolicyReceiptSeq:             i.PolicyReceiptSeq,
		CapabilityDesiredRevision:    i.CapabilityDesiredRevision,
	}
}

type handlerProjectionDB struct {
	instances      []sqlc.AgentInstance
	sandboxConfigs map[string]sqlc.TargetSandboxConfig
	wakeSamples    []sqlc.ListWakeSamplesRow
	classes        []sqlc.InstanceClass
	policies       []sqlc.LifecyclePolicy
	rollout        string
	resyncSeq      int64
	mu             sync.Mutex
	queries        map[string]int
}

func (d *handlerProjectionDB) record(query string) {
	name := query
	if first, _, ok := strings.Cut(query, "\n"); ok {
		name = strings.TrimSpace(strings.TrimPrefix(first, "-- name:"))
		if n, _, ok := strings.Cut(name, " "); ok {
			name = n
		}
	}
	d.mu.Lock()
	if d.queries == nil {
		d.queries = map[string]int{}
	}
	d.queries[name]++
	d.mu.Unlock()
}

func (d *handlerProjectionDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	d.record(query)
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (d *handlerProjectionDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	d.record(query)
	switch {
	case strings.Contains(query, "-- name: ListInstanceViewsPage "):
		out := make([]sqlc.ListInstanceViewsPageRow, 0, len(d.instances))
		for _, inst := range d.instances {
			if inst.DataClass == "durable" && inst.State != string(domain.StatePurged) {
				out = append(out, sqlc.ListInstanceViewsPageRow(projectAgentInstanceToViewRow(inst)))
			}
		}
		return &handlerStructRows[sqlc.ListInstanceViewsPageRow]{items: out, idx: -1}, nil
	case strings.Contains(query, "-- name: ListTargetSandboxConfigsByTargets "):
		targetIDs := args[1].([]string)
		out := make([]sqlc.ListTargetSandboxConfigsByTargetsRow, 0, len(targetIDs))
		for _, tid := range targetIDs {
			if cfg, ok := d.sandboxConfigs[tid]; ok {
				out = append(out, sqlc.ListTargetSandboxConfigsByTargetsRow{
					TargetID: cfg.TargetID, TenantID: cfg.TenantID, Driver: cfg.Driver, Hosting: cfg.Hosting,
					Endpoint: cfg.Endpoint, Region: cfg.Region, DataProcessor: cfg.DataProcessor, MaxConcurrency: cfg.MaxConcurrency,
					KeyLast4: cfg.KeyLast4, CheckResult: cfg.CheckResult, CheckedAt: cfg.CheckedAt, Healthy: cfg.Healthy,
					CreatedBy: cfg.CreatedBy, CreatedAt: cfg.CreatedAt, UpdatedAt: cfg.UpdatedAt, SandboxUrl: cfg.SandboxUrl,
					EgressPolicy: cfg.EgressPolicy, PlatformEntry: cfg.PlatformEntry, Options: cfg.Options, EgressMode: cfg.EgressMode,
					PlatformEntryMigration: cfg.PlatformEntryMigration, Settings: cfg.Settings, ExtraOptions: cfg.ExtraOptions,
					ConfigurationRevision: cfg.ConfigurationRevision, CredentialRevision: cfg.CredentialRevision,
					CurrentCredentialVersionID: cfg.CurrentCredentialVersionID, CredentialChangedAt: cfg.CredentialChangedAt,
					HasCredential: len(cfg.CredentialEnc) > 0 || cfg.KeyLast4 != "",
				})
			}
		}
		return &handlerStructRows[sqlc.ListTargetSandboxConfigsByTargetsRow]{items: out, idx: -1}, nil
	case strings.Contains(query, "-- name: ListWakeSamples "):
		targetIDs := args[0].([]string)
		out := make([]sqlc.ListWakeSamplesRow, 0, len(d.wakeSamples))
		for _, r := range d.wakeSamples {
			if slices.Contains(targetIDs, r.TargetID) {
				out = append(out, r)
			}
		}
		return &handlerStructRows[sqlc.ListWakeSamplesRow]{items: out, idx: -1}, nil
	case strings.Contains(query, "-- name: ListInstanceClasses "):
		return &handlerStructRows[sqlc.InstanceClass]{items: d.classes, idx: -1}, nil
	case strings.Contains(query, "-- name: ListLifecyclePolicies "):
		return &handlerStructRows[sqlc.LifecyclePolicy]{items: d.policies, idx: -1}, nil
	case strings.Contains(query, "-- name: ListLifecyclePolicyLayers "):
		return &handlerStructRows[sqlc.LifecyclePolicy]{items: d.policies, idx: -1}, nil
	default:
		return handlerEmptyRows{}, nil
	}
}

type projectionErrRow struct{ err error }

func (r projectionErrRow) Scan(...any) error { return r.err }

type projectionScanRow struct {
	scanFn func(...any) error
}

func (r projectionScanRow) Scan(dest ...any) error { return r.scanFn(dest...) }

func (d *handlerProjectionDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.record(query)
	switch {
	case strings.Contains(query, "-- name: GetInstanceView "):
		id := args[1].(string)
		for _, inst := range d.instances {
			if inst.ID == id && inst.State != string(domain.StatePurged) {
				return handlerStructRow[sqlc.GetInstanceViewRow]{item: projectAgentInstanceToViewRow(inst)}
			}
		}
		return projectionErrRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "-- name: LockInstance "):
		id := args[1].(string)
		for _, inst := range d.instances {
			if inst.ID == id && inst.State != string(domain.StatePurged) {
				return handlerStructRow[sqlc.AgentInstance]{item: inst}
			}
		}
		return projectionErrRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "-- name: GetTargetSandboxConfig "):
		tid := args[1].(string)
		if cfg, ok := d.sandboxConfigs[tid]; ok {
			return handlerStructRow[sqlc.TargetSandboxConfig]{item: cfg}
		}
		return projectionErrRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "-- name: GetEnvironmentIDRolloutState "):
		return projectionScanRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = d.rollout
			*dest[1].(*int64) = d.resyncSeq
			return nil
		}}
	case strings.Contains(query, "-- name: GetProjectMemberRole "):
		return projectionScanRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = "project_member"
			return nil
		}}
	case strings.Contains(query, "-- name: GetInstanceClassByKey "):
		key := args[1].(string)
		for _, c := range d.classes {
			if c.Key == key {
				return handlerStructRow[sqlc.InstanceClass]{item: c}
			}
		}
		return projectionErrRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "-- name: GetTenantSecurityPolicy "):
		return projectionScanRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = []byte(`{"sandbox_upgrade_apply":"auto_rebuild"}`)
			return nil
		}}
	default:
		return projectionErrRow{err: pgx.ErrNoRows}
	}
}

type nonSnapshotInstanceService struct {
	InstanceService
}

func TestInstanceHTTPDTOParityLegacyAgentInstanceVsNarrowProjection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	tsVal := func(tm time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: tm, Valid: true} }
	txt := func(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }
	int64Ptr := func(v int64) *int64 { return &v }

	loadedReceipt, err := json.Marshal(domain.PolicyReceipt{
		ProjectionVersion:  domain.ManagedProjectionVersion,
		RunOpID:            "op_run_1",
		BootEpoch:          "boot_1",
		ConfigSeq:          14,
		PolicyGeneration:   8,
		CapabilityRevision: 3,
		NormalizedDigest:   strings.Repeat("a", 64),
		Loaded:             true,
		MCPLimitations:     []domain.MCPLimitation{{Name: "legacy-mcp", Reason: "runtime_upgrade_required"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	failedReceipt, err := json.Marshal(domain.PolicyReceipt{
		ProjectionVersion:  domain.ManagedProjectionVersion,
		RunOpID:            "op_run_2",
		BootEpoch:          "boot_2",
		ConfigSeq:          15,
		PolicyGeneration:   9,
		CapabilityRevision: 4,
		NormalizedDigest:   strings.Repeat("b", 64),
		Loaded:             false,
		Failures:           []string{"reload_failed"},
	})
	if err != nil {
		t.Fatal(err)
	}

	makeInst := func(id, name string, state domain.InstanceState) sqlc.AgentInstance {
		return sqlc.AgentInstance{
			ID:                             id,
			TenantID:                       "ten_1",
			ProjectID:                      "prj_1",
			OwnerID:                        "usr_1",
			Name:                           name,
			State:                          string(state),
			DesiredState:                   string(state),
			TargetID:                       txt("tgt_pause"),
			InstanceClass:                  "class-0",
			CpuMillis:                      4000,
			MemoryBytes:                    8 << 30,
			DiskBytes:                      40 << 30,
			RuntimeVersionID:               "rt_2",
			Image:                          "registry.test/runtime:v2",
			StatusReason:                   "ok",
			StatusMessage:                  "healthy",
			DeleteAfter:                    tsVal(now.Add(24 * time.Hour)),
			Pinned:                         state == domain.StateRunning,
			LastActiveAt:                   tsVal(now.Add(-5 * time.Minute)),
			StateChangedAt:                 tsVal(now.Add(-20 * time.Minute)),
			CreatedAt:                      tsVal(now.Add(-2 * time.Hour)),
			UpdatedAt:                      tsVal(now.Add(-1 * time.Minute)),
			KeepAwakeUntil:                 tsVal(now.Add(time.Hour)),
			TunnelCertSerial:               "serial-v0-excluded",
			SnapshotKey:                    bytes.Repeat([]byte("K"), 4096),
			ArchiveExpiresAt:               tsVal(now.Add(72 * time.Hour)),
			PendingRuntimeVersionID:        txt("rt_3"),
			CustomImageID:                  txt("cimg_1"),
			CustomImageBuildID:             txt("cimb_1"),
			PendingImage:                   domain.MarshalPendingImage("cimg_pending"),
			ImageWarning:                   domain.MarshalImageWarning(domain.InstanceImageWarning{Code: "custom_image_fallback", CustomImageID: "cimg_1", Reason: "missing", OccurredAt: now.Add(-4 * time.Minute), RuntimeVersionID: "rt_2"}),
			SessionDeadline:                tsVal(now.Add(3 * time.Hour)),
			SessionCheckedAt:               tsVal(now.Add(-2 * time.Minute)),
			SandboxImage:                   txt("registry.test/runtime:v1"),
			SandboxRuntimeVersionID:        txt("rt_1"),
			EgressWarning:                  domain.MarshalEgressWarning(domain.InstanceEgressWarning{Code: "egress_tighten_failed", Reason: "tighten_timeout", OccurredAt: now.Add(-3 * time.Minute), TargetID: "tgt_pause"}),
			RebuildWarning:                 domain.MarshalRebuildWarning(domain.InstanceRebuildWarning{Code: "rebuild_data_not_protected", Reason: domain.RebuildWarningNoSnapshot, OccurredAt: now.Add(-2 * time.Minute), SnapshotID: "snp_1", OperationID: "op_1"}),
			AgentVersions:                  []byte(`{"claude-code":"2.1.0"}`),
			EnvironmentIDStatus:            "applied",
			Revision:                       7,
			DeliveredDirectMcpEnvKeys:      []string{"SECRET_ENV_A", "SECRET_ENV_B"},
			McpGatewayUnsupportedServers:   []string{"legacy-mcp"},
			CapabilitySyncRevision:         3,
			RuntimeRunOpID:                 txt("op_run_1"),
			DataClass:                      "durable",
			ResolvedAgentVersions:          []byte(`{"claude-code":"2.1.0-resolved"}`),
			DesiredManagedPolicyDigest:     "digest-1",
			AppliedManagedPolicyDigest:     "digest-1",
			T3MigrationConfigSeq:           14,
			T3MigrationObservedRunOpID:     "op_run_1",
			T3MigrationBootEpoch:           "boot_1",
			T3RecordedMigrations:           []byte(`[1,2,3,4,5,6,7,8,9,10]`),
			PolicyGeneration:               8,
			PolicyRemotePending:            false,
			PolicyReceipt:                  loadedReceipt,
			PolicyReceiptSeq:               14,
			CapabilityDesiredRevision:      3,
			CapabilityDesiredDigest:        bytes.Repeat([]byte("D"), 64),
			CapabilityDesiredGrants:        []string{"g1", "g2"},
			CapabilityAppliedGrants:        []string{"g1", "g2"},
			TunnelCertV1Serial:             "serial-v1-excluded",
			VerifiedCleanSnapshotID:        txt("snp_clean"),
			VerifiedCleanOriginMigrationID: txt("mig_1"),
		}
	}

	instLoaded := makeInst("ins_1", "alpha-loaded", domain.StateRunning)

	instFailed := makeInst("ins_2", "beta-failed", domain.StateRunning)
	instFailed.RuntimeRunOpID = txt("op_run_2")
	instFailed.T3MigrationObservedRunOpID = "op_run_2"
	instFailed.T3MigrationBootEpoch = "boot_2"
	instFailed.T3MigrationConfigSeq = 15
	instFailed.PolicyGeneration = 9
	instFailed.CapabilitySyncRevision = 4
	instFailed.CapabilityDesiredRevision = 4
	instFailed.PolicyReceipt = failedReceipt
	instFailed.PolicyReceiptSeq = 15

	instPending := makeInst("ins_3", "gamma-pending", domain.StateRunning)
	instPending.DesiredManagedPolicyDigest = "digest-pending"
	instPending.PolicyRestartRequiredAt = tsVal(now.Add(-2 * time.Minute))
	instPending.CapabilityRestartRequiredAt = tsVal(now.Add(-3 * time.Minute))
	instPending.ModelRestartRequiredAt = tsVal(now.Add(-4 * time.Minute))

	instHibernated := makeInst("ins_4", "delta-hibernated", domain.StateHibernated)
	instHibernated.Pinned = false
	instHibernated.TargetID = txt("tgt_stop")

	instDelPending := makeInst("ins_5", "epsilon-delpending", domain.StateDeletePending)
	instArchived := makeInst("ins_6", "zeta-archived", domain.StateArchived)

	db := &handlerProjectionDB{
		instances: []sqlc.AgentInstance{instLoaded, instFailed, instPending, instHibernated, instDelPending, instArchived},
		sandboxConfigs: map[string]sqlc.TargetSandboxConfig{
			"tgt_pause": {TargetID: "tgt_pause", TenantID: "ten_1", Driver: "pause_drv"},
			"tgt_stop":  {TargetID: "tgt_stop", TenantID: "ten_1", Driver: "stop_drv"},
		},
		wakeSamples: []sqlc.ListWakeSamplesRow{
			{TargetID: "tgt_stop", WakeKind: domain.SandboxWakeCold, DurationUs: 11_000_000},
			{TargetID: "tgt_stop", WakeKind: domain.SandboxWakeCold, DurationUs: 12_000_000},
			{TargetID: "tgt_stop", WakeKind: domain.SandboxWakeCold, DurationUs: 13_000_000},
		},
		classes: []sqlc.InstanceClass{{ID: "cls_0", TenantID: "ten_1", Key: "class-0"}},
		policies: []sqlc.LifecyclePolicy{{
			ID: "lp_ten", TenantID: "ten_1", Level: string(domain.PolicyTenant), ScopeID: "ten_1",
			Settings: domain.LifecycleSettings{IdleTimeoutMinutes: int64Ptr(60), ReclaimAfterDays: int64Ptr(14)}.JSON(),
		}},
		rollout:   domain.EnvironmentIDRolloutComplete,
		resyncSeq: 12,
	}

	st := &handlerExportStore{db: db}
	targetSvc := &service.TargetService{}
	targetSvc.SetSandboxDrivers(map[string]service.SandboxDriver{
		"pause_drv": handlerSandboxDriver{caps: provider.Capabilities{Access: provider.AccessInstanceTunnel, Hibernate: provider.HibernatePause}},
		"stop_drv":  handlerSandboxDriver{caps: provider.Capabilities{Access: provider.AccessInstanceTunnel, Hibernate: provider.HibernateStop}},
	})
	instSvc := service.NewInstanceService(st, audit.NewRecorder(clocktest.New(now)), clocktest.New(now), nil, service.ConnectOptions{EnvDomain: "env.example.com"})
	instSvc.SetSandboxCapabilities(targetSvc.SandboxCapabilities)
	instSvc.SetSandboxCapabilitiesBatch(targetSvc.SandboxCapabilitiesByTargets)
	instSvc.SetSandboxWakeKind(targetSvc.SandboxWakeKind)
	instSvc.SetSandboxWakeKindBatch(targetSvc.SandboxWakeKindsByTargets)

	api := &API{Instances: instSvc}
	fallbackAPI := &API{Instances: nonSnapshotInstanceService{InstanceService: instSvc}}

	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "ten_1", Slug: "acme", Status: "active", Role: "tenant_admin"})

	listResp, err := api.ListInstances(ctx, gen.ListInstancesRequestObject{
		Params: gen.ListInstancesParams{Scope: ptr(gen.ListInstancesParamsScope("tenant"))},
	})
	if err != nil {
		t.Fatalf("ListInstances: %v", err)
	}
	listed := listResp.(gen.ListInstances200JSONResponse)
	if len(listed.Items) != len(db.instances) {
		t.Fatalf("ListInstances count = %d, want %d", len(listed.Items), len(db.instances))
	}

	fallbackListResp, err := fallbackAPI.ListInstances(ctx, gen.ListInstancesRequestObject{
		Params: gen.ListInstancesParams{Scope: ptr(gen.ListInstancesParamsScope("tenant"))},
	})
	if err != nil {
		t.Fatalf("fallback ListInstances: %v", err)
	}
	fallbackListed := fallbackListResp.(gen.ListInstances200JSONResponse)

	for i, raw := range db.instances {
		getResp, err := api.GetInstance(ctx, gen.GetInstanceRequestObject{Instance: raw.ID})
		if err != nil {
			t.Fatalf("GetInstance(%s): %v", raw.ID, err)
		}
		gotDTO := gen.Instance(getResp.(gen.GetInstance200JSONResponse))

		fallbackGetResp, err := fallbackAPI.GetInstance(ctx, gen.GetInstanceRequestObject{Instance: raw.ID})
		if err != nil {
			t.Fatalf("fallback GetInstance(%s): %v", raw.ID, err)
		}
		fallbackGetDTO := gen.Instance(fallbackGetResp.(gen.GetInstance200JSONResponse))

		listJSON, _ := json.Marshal(listed.Items[i])
		getJSON, _ := json.Marshal(gotDTO)
		fallbackListJSON, _ := json.Marshal(fallbackListed.Items[i])
		fallbackGetJSON, _ := json.Marshal(fallbackGetDTO)

		if !bytes.Equal(listJSON, getJSON) {
			t.Errorf("%s: ListInstances DTO != GetInstance DTO:\nlist=%s\n get=%s", raw.ID, listJSON, getJSON)
		}
		if !bytes.Equal(fallbackListJSON, getJSON) {
			t.Errorf("%s: fallback ListInstances DTO != GetInstance DTO:\nfallback=%s\n     get=%s", raw.ID, fallbackListJSON, getJSON)
		}
		if !bytes.Equal(fallbackGetJSON, getJSON) {
			t.Errorf("%s: fallback GetInstance DTO != GetInstance DTO:\nfallback=%s\n     get=%s", raw.ID, fallbackGetJSON, getJSON)
		}

		if raw.State != string(domain.StateArchived) {
			renameResp, err := api.UpdateInstance(ctx, gen.UpdateInstanceRequestObject{
				Instance: raw.ID,
				Body:     &gen.UpdateInstanceRequest{Name: raw.Name},
			})
			if err != nil {
				t.Fatalf("UpdateInstance(%s) legacy full-row baseline: %v", raw.ID, err)
			}
			legacyFullRowDTO := gen.Instance(renameResp.(gen.UpdateInstance200JSONResponse))
			legacyJSON, _ := json.Marshal(legacyFullRowDTO)
			if !reflect.DeepEqual(legacyFullRowDTO, gotDTO) || !bytes.Equal(legacyJSON, getJSON) {
				t.Errorf("%s: narrow GetInstanceView DTO diverged from legacy 114-col AgentInstance DTO:\nlegacy=%s\nnarrow=%s", raw.ID, legacyJSON, getJSON)
			}
		}
	}

	if got := listed.Items[0].PolicyApplication; got == nil || got.State != "loaded" || got.NormalizedDigest == nil || *got.NormalizedDigest != strings.Repeat("a", 64) {
		t.Fatalf("ins_1 PolicyApplication = %+v, want loaded receipt", got)
	}
	if got := listed.Items[1].PolicyApplication; got == nil || got.State != "failed" || got.Failures == nil || !slices.Equal(*got.Failures, []string{"reload_failed"}) {
		t.Fatalf("ins_2 PolicyApplication = %+v, want failed receipt", got)
	}
	if got := listed.Items[2].PolicyApplication; got == nil || got.State != "pending" {
		t.Fatalf("ins_3 PolicyApplication = %+v, want pending", got)
	}
	if got := listed.Items[3].WakeEstimateSeconds; got == nil || *got != 12 {
		t.Fatalf("ins_4 WakeEstimateSeconds = %v, want 12", got)
	}
	if listed.Items[3].ReclaimAt == nil {
		t.Fatalf("ins_4 ReclaimAt = nil, want non-nil")
	}
	if listed.Items[4].DeleteAfter == nil || listed.Items[4].ArchiveExpiresAt != nil {
		t.Fatalf("ins_5 delete_pending times = delete:%v archive:%v", listed.Items[4].DeleteAfter, listed.Items[4].ArchiveExpiresAt)
	}
	if listed.Items[5].ArchiveExpiresAt == nil || listed.Items[5].DeleteAfter != nil {
		t.Fatalf("ins_6 archived times = delete:%v archive:%v", listed.Items[5].DeleteAfter, listed.Items[5].ArchiveExpiresAt)
	}
	if listed.Items[0].Sandbox == nil || listed.Items[0].Sandbox.UpgradePending == nil {
		t.Fatalf("ins_1 Sandbox = %+v, want UpgradePending populated", listed.Items[0].Sandbox)
	}
	if listed.Items[0].SessionDeadline == nil || listed.Items[0].HibernateAt == nil {
		t.Fatalf("ins_1 SessionDeadline=%v HibernateAt=%v, want both non-nil", listed.Items[0].SessionDeadline, listed.Items[0].HibernateAt)
	}

	db.mu.Lock()
	defer db.mu.Unlock()
	if db.queries["GetInstance"] != 0 || db.queries["ListInstancesPage"] != 0 {
		t.Fatalf("HTTP read endpoints must not call full queries: GetInstance=%d ListInstancesPage=%d", db.queries["GetInstance"], db.queries["ListInstancesPage"])
	}
	if db.queries["GetInstanceView"] == 0 || db.queries["ListInstanceViewsPage"] == 0 {
		t.Fatalf("HTTP read endpoints must call narrow queries: GetInstanceView=%d ListInstanceViewsPage=%d", db.queries["GetInstanceView"], db.queries["ListInstanceViewsPage"])
	}
}
