package handler

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestWithLifecycleTimesSandbox(t *testing.T) {
	deadline := time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)
	planned, forced := deadline.Add(-30*time.Minute), deadline.Add(-5*time.Minute)
	times := map[string]service.InstanceTimes{
		"ins_running": {SessionDeadline: &deadline, PlannedRestart: &planned, ForcedRestart: &forced, SandboxWake: "cold", SandboxUpgradeApply: "on_rebuild"},
		"ins_asleep":  {SandboxWake: "warm", SandboxUpgradeApply: "auto_rebuild"},
		"ins_pending": {
			SandboxWake: "warm", SandboxUpgradeApply: "on_rebuild",
			SandboxUpgrade: &service.SandboxUpgradeView{Apply: "on_rebuild", SandboxRuntimeVersionID: "rtv_old"},
		},
	}
	running := withLifecycleTimes(gen.Instance{Id: "ins_running"}, times)
	if running.Sandbox == nil || running.Sandbox.Wake != gen.Cold || running.ForcedRestartAt == nil || !running.ForcedRestartAt.Equal(forced) ||
		running.SessionDeadline == nil || running.PlannedRestartAt == nil {
		t.Fatalf("running sandbox instance: %+v", running)
	}
	if running.Sandbox.UpgradeApply != gen.SandboxUpgradeApplyOnRebuild {
		t.Fatalf("running sandbox instance upgrade_apply: %+v", running.Sandbox)
	}
	asleep := withLifecycleTimes(gen.Instance{Id: "ins_asleep"}, times)
	if asleep.Sandbox == nil || asleep.Sandbox.Wake != gen.Warm || asleep.ForcedRestartAt != nil ||
		asleep.Sandbox.UpgradeApply != gen.SandboxUpgradeApplyAutoRebuild || asleep.Sandbox.UpgradePending != nil {
		t.Fatalf("hibernated sandbox instance: %+v", asleep)
	}
	raw, err := json.Marshal(asleep.Sandbox)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"upgrade_apply":"auto_rebuild","wake":"warm"}` {
		t.Fatalf("sandbox hints without a pending upgrade: %s", raw)
	}
	pending := withLifecycleTimes(gen.Instance{Id: "ins_pending"}, times)
	if pending.Sandbox == nil || pending.Sandbox.UpgradeApply != gen.SandboxUpgradeApplyOnRebuild || pending.Sandbox.UpgradePending == nil ||
		pending.Sandbox.UpgradePending.Apply != gen.InstanceSandboxUpgradeApplyOnRebuild {
		t.Fatalf("sandbox instance with a pending upgrade: %+v", pending.Sandbox)
	}
	other := withLifecycleTimes(gen.Instance{Id: "ins_docker"}, times)
	raw, err = json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"sandbox"`, `"upgrade_apply"`, `"forced_restart_at"`, `"session_deadline"`} {
		if strings.Contains(string(raw), field) {
			t.Fatalf("a non-sandbox instance must omit %s: %s", field, raw)
		}
	}
}

func TestInstanceDTORebuildWarning(t *testing.T) {
	at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	snapAt := at.Add(-2 * time.Hour)
	inst := service.InstanceView{ID: "ins_1", RebuildWarning: &domain.InstanceRebuildWarning{
		Code: "rebuild_data_not_protected", Reason: domain.RebuildWarningConfirmationRequired, SnapshotID: "snp_1",
		SnapshotCompletedAt: &snapAt, OperationID: "op_1", OccurredAt: at,
	}}
	b, err := json.Marshal(instanceDTO(inst, service.EnvironmentGate{}))
	if err != nil {
		t.Fatal(err)
	}
	want := `"rebuild_warning":{"code":"rebuild_data_not_protected","occurred_at":"2026-10-24T09:00:00Z","operation_id":"op_1",` +
		`"reason":"confirmation_required","snapshot_completed_at":"2026-10-24T07:00:00Z","snapshot_id":"snp_1"}`
	if !strings.Contains(string(b), want) {
		t.Fatalf("instance JSON = %s, want %s", b, want)
	}
	inst.RebuildWarning = &domain.InstanceRebuildWarning{Code: "rebuild_data_not_protected", Reason: domain.RebuildWarningNoSnapshot, OccurredAt: at}
	if w := instanceDTO(inst, service.EnvironmentGate{}).RebuildWarning; w == nil || w.SnapshotId != nil || w.SnapshotCompletedAt != nil || w.OperationId != nil {
		t.Fatalf("no-snapshot warning = %+v", w)
	}
	inst.RebuildWarning = nil
	if w := instanceDTO(inst, service.EnvironmentGate{}).RebuildWarning; w != nil {
		t.Fatalf("rebuild_warning without a warning = %+v, want omitted", w)
	}
}

type fakeWriteInstanceService struct {
	InstanceService
	inst             service.InstanceView
	times            map[string]service.InstanceTimes
	timesErr         error
	gotClientVersion string
}

func (f *fakeWriteInstanceService) Connect(ctx context.Context, _ string, _ bool) (*service.ConnectResult, error) {
	f.gotClientVersion = service.ClientVersionFromContext(ctx)
	return &service.ConnectResult{EnvironmentURL: "https://ins_1.env.example", PairingURL: "https://ins_1.env.example/pair", Credential: "tok"}, nil
}

func (f *fakeWriteInstanceService) EnvironmentGate(context.Context) (service.EnvironmentGate, error) {
	return service.EnvironmentGate{}, nil
}

func (f *fakeWriteInstanceService) LifecycleTimes(context.Context, []service.InstanceView) (map[string]service.InstanceTimes, error) {
	if f.timesErr != nil {
		return nil, f.timesErr
	}
	return f.times, nil
}

func (f *fakeWriteInstanceService) Act(_ context.Context, _ string, _ domain.InstanceAction, _ service.ActionOptions) (*service.InstanceOp, error) {
	return &service.InstanceOp{Instance: f.inst, Operation: service.OperationView{ID: "op_wake"}}, nil
}

func (f *fakeWriteInstanceService) Upgrade(_ context.Context, _ string, _ service.UpgradeInput, _ string) (*service.UpgradeResult, error) {
	return &service.UpgradeResult{Instance: f.inst}, nil
}

func (f *fakeWriteInstanceService) SetPinned(_ context.Context, _ string, pinned bool) (service.InstanceView, error) {
	out := f.inst
	out.Pinned = pinned
	return out, nil
}

func (f *fakeWriteInstanceService) Snapshot(_ context.Context, _, _ string) (*service.InstanceOp, error) {
	return &service.InstanceOp{Instance: f.inst, Operation: service.OperationView{ID: "op_snap"}}, nil
}

func TestSingleInstanceDTOEnrichesWriteResponsesAndDegradesGracefully(t *testing.T) {
	est := 4
	svc := &fakeWriteInstanceService{
		inst: service.InstanceView{ID: "ins_1", State: "hibernated", DesiredState: "hibernated"},
		times: map[string]service.InstanceTimes{
			"ins_1": {WakeEstimateSeconds: &est, SandboxWake: "warm", SandboxUpgradeApply: "auto_rebuild"},
		},
	}
	api := &API{Instances: svc}
	ctx := context.Background()

	wakeResp, err := api.WakeInstance(ctx, gen.WakeInstanceRequestObject{Instance: "ins_1"})
	if err != nil {
		t.Fatal(err)
	}
	woke := wakeResp.(gen.WakeInstance202JSONResponse)
	if woke.Instance.WakeEstimateSeconds == nil || *woke.Instance.WakeEstimateSeconds != 4 || woke.Instance.Sandbox == nil || woke.Instance.Sandbox.Wake != gen.Warm {
		t.Fatalf("wake response missing lifecycle times: %+v", woke.Instance)
	}

	upgResp, err := api.UpgradeInstance(ctx, gen.UpgradeInstanceRequestObject{Instance: "ins_1"})
	if err != nil {
		t.Fatal(err)
	}
	upgraded := upgResp.(gen.UpgradeInstance200JSONResponse)
	if upgraded.Instance.WakeEstimateSeconds == nil || *upgraded.Instance.WakeEstimateSeconds != 4 || upgraded.Instance.Sandbox == nil {
		t.Fatalf("upgrade response missing lifecycle times: %+v", upgraded.Instance)
	}

	pinResp, err := api.PinInstance(ctx, gen.PinInstanceRequestObject{Instance: "ins_1"})
	if err != nil {
		t.Fatal(err)
	}
	pinned := pinResp.(gen.PinInstance200JSONResponse)
	if !pinned.Pinned || pinned.WakeEstimateSeconds == nil || *pinned.WakeEstimateSeconds != 4 {
		t.Fatalf("pin response missing lifecycle times: %+v", pinned)
	}

	snapResp, err := api.SnapshotInstance(ctx, gen.SnapshotInstanceRequestObject{Instance: "ins_1"})
	if err != nil {
		t.Fatal(err)
	}
	snapped := snapResp.(gen.SnapshotInstance202JSONResponse)
	if snapped.Instance.Sandbox == nil || snapped.Instance.Sandbox.UpgradeApply != gen.SandboxUpgradeApplyAutoRebuild {
		t.Fatalf("snapshot response missing lifecycle times: %+v", snapped.Instance)
	}

	svc.timesErr = errors.New("transient db timeout")
	degradedResp, err := api.PinInstance(ctx, gen.PinInstanceRequestObject{Instance: "ins_1"})
	if err != nil {
		t.Fatalf("committed write must not fail when post-commit LifecycleTimes errors: %v", err)
	}
	degraded := degradedResp.(gen.PinInstance200JSONResponse)
	if degraded.Id != "ins_1" || degraded.WakeEstimateSeconds != nil {
		t.Fatalf("degraded response = %+v", degraded)
	}
}

func TestOperationDTOInstancePurged(t *testing.T) {
	purged := operationDTO(service.OperationView{
		ID: "op_1", InstanceID: "ins_1", InstanceName: "old-box", InstancePurged: true,
		Type: "delete", Status: "succeeded",
	})
	raw, err := json.Marshal(purged)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"instance_purged":true`) || !strings.Contains(string(raw), `"instance_name":"old-box"`) {
		t.Fatalf("purged operation JSON = %s", raw)
	}

	active := operationDTO(service.OperationView{
		ID: "op_2", InstanceID: "ins_2", InstanceName: "live-box", InstancePurged: false,
		Type: "start", Status: "succeeded",
	})
	raw, err = json.Marshal(active)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"instance_purged"`) {
		t.Fatalf("active operation must omit instance_purged: %s", raw)
	}
}

func TestInstanceDTOManagedPolicyFields(t *testing.T) {
	restartAt := time.Date(2026, 12, 22, 12, 30, 0, 0, time.UTC)
	inst := service.InstanceView{ID: "ins_1"}.WithManagedPolicyState("sha256:desired1", "sha256:applied0", &restartAt)
	dto := instanceDTO(inst, service.EnvironmentGate{})
	if dto.DesiredManagedPolicyDigest == nil || *dto.DesiredManagedPolicyDigest != "sha256:desired1" {
		t.Fatalf("DesiredManagedPolicyDigest = %v, want sha256:desired1", dto.DesiredManagedPolicyDigest)
	}
	if dto.AppliedManagedPolicyDigest == nil || *dto.AppliedManagedPolicyDigest != "sha256:applied0" {
		t.Fatalf("AppliedManagedPolicyDigest = %v, want sha256:applied0", dto.AppliedManagedPolicyDigest)
	}
	if dto.PolicyRestartRequiredAt == nil || !dto.PolicyRestartRequiredAt.Equal(restartAt) {
		t.Fatalf("PolicyRestartRequiredAt = %v, want %v", dto.PolicyRestartRequiredAt, restartAt)
	}

	plain := instanceDTO(service.InstanceView{ID: "ins_2"}, service.EnvironmentGate{})
	if plain.DesiredManagedPolicyDigest != nil || plain.AppliedManagedPolicyDigest != nil || plain.PolicyRestartRequiredAt != nil {
		t.Fatalf("empty managed policy fields should be omitted: %+v", plain)
	}
}

type headerContext struct {
	context.Context
	headers map[string]string
}

func (h headerContext) GetHeader(key string) string { return h.headers[key] }

func TestConnectInstanceForwardsClientVersionHeader(t *testing.T) {
	svc := &fakeWriteInstanceService{inst: service.InstanceView{ID: "ins_1"}}
	api := &API{Instances: svc}
	ctx := headerContext{
		Context: context.Background(),
		headers: map[string]string{service.ClientVersionHeader: " 1.4.2 "},
	}
	if _, err := api.ConnectInstance(ctx, gen.ConnectInstanceRequestObject{Instance: "ins_1"}); err != nil {
		t.Fatalf("ConnectInstance: %v", err)
	}
	if svc.gotClientVersion != "1.4.2" {
		t.Fatalf("client version forwarded = %q, want 1.4.2", svc.gotClientVersion)
	}
}
