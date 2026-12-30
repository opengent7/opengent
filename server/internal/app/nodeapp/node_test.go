package nodeapp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/opengent7/opengent/server/internal/nodeagent"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/provider/systemd"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type fakeRoutedInstanceStopper struct {
	called bool
	err    error
}

func (f *fakeRoutedInstanceStopper) StopRoutedInstances(ctx context.Context) (int, error) {
	f.called = true
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return 2, f.err
}

func TestContainRoutedInstancesSurvivesCallerCancellation(t *testing.T) {
	want := errors.New("one instance could not be stopped")
	stopper := &fakeRoutedInstanceStopper{err: want}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := containRoutedInstances(ctx, stopper, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if !stopper.called || !errors.Is(err, want) {
		t.Fatalf("containRoutedInstances called=%v err=%v", stopper.called, err)
	}
}

func TestNodeAppProvidersSupportReadOnlyStorageSealProbing(t *testing.T) {
	var _ interface {
		InspectInstanceStorageReadOnly(context.Context, docker.StorageSealProbeRequest) (docker.StorageSealProbeResult, error)
	} = (*docker.Provider)(nil)
	var _ interface {
		InspectInstanceStorageReadOnly(context.Context, docker.StorageSealProbeRequest) (docker.StorageSealProbeResult, error)
	} = (*systemd.Provider)(nil)

	base := t.TempDir()
	prov, err := systemd.New(systemd.Options{
		DataDir: filepath.Join(base, "data"),
		UnitDir: filepath.Join(base, "units"),
		RunDir:  filepath.Join(base, "run"),
		Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			return []byte("Id=" + args[len(args)-1] + "\nActiveState=inactive\nMainPID=0\nInvocationID=\n"), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	prober := nodeagent.NewProviderStorageSealProber(prov)
	resp, err := prober.InspectInstanceResourcesReadOnly(context.Background(), &tunnelv1.ProbeInstanceStorageSealRequest{
		RequestId:  "nodeapp-probe-1",
		TenantId:   "tnt_1",
		InstanceId: "ins_1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resp.GetOk() || !resp.GetAllObjectsAbsent() || resp.GetStorageSealMode() != "local_digest_readonly" {
		t.Fatalf("unexpected nodeapp systemd prober response: %+v", resp)
	}
}
