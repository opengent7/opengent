package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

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
