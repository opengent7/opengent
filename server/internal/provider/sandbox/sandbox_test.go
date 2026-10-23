package sandbox

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
)

type plainDriver struct{ deletes int }

func (d *plainDriver) Capabilities() provider.Capabilities { return provider.Capabilities{} }
func (d *plainDriver) Check(context.Context, string, string) provider.SandboxCheck {
	return provider.SandboxCheck{}
}
func (d *plainDriver) Ensure(context.Context, Target, provider.EnsureRequest) error { return nil }
func (d *plainDriver) Stop(context.Context, Target, provider.StopRequest) error     { return nil }
func (d *plainDriver) Delete(context.Context, Target, provider.DeleteRequest) error {
	d.deletes++
	return nil
}

type keepingDriver struct{ plainDriver }

func (keepingDriver) KeepsData() bool { return true }

// TestRouterKeepData 覆盖 D-079：只有声明能保留卷的驱动才会收到 KeepData 删除，其他驱动的删除被拒绝且不执行。
func TestRouterKeepData(t *testing.T) {
	plain, keeping := &plainDriver{}, &keepingDriver{}
	results := make(chan error, 1)
	r := &Router{
		Drivers: map[string]Driver{"plain": plain, "keeping": keeping},
		Lookup: func(_ context.Context, _, targetID string) (Target, error) {
			return Target{ID: targetID, Driver: targetID}, nil
		},
		Report: func(_ context.Context, _ string, err error) error {
			results <- err
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	ctx := context.Background()
	wait := func() error {
		select {
		case err := <-results:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("no result reported")
		}
		return nil
	}
	if r.KeepsData(ctx, provider.Instance{TargetID: "plain"}) || !r.KeepsData(ctx, provider.Instance{TargetID: "keeping"}) ||
		r.KeepsData(ctx, provider.Instance{}) {
		t.Fatal("KeepsData must follow the target's driver")
	}
	if err := r.Delete(ctx, provider.DeleteRequest{AttemptID: "op_1.1", Instance: provider.Instance{ID: "ins_1", TargetID: "plain"}, Rebuild: true, KeepData: true}); err != nil {
		t.Fatal(err)
	}
	if err := wait(); !errors.Is(err, provider.ErrDataNotProtected) || plain.deletes != 0 {
		t.Fatalf("plain driver: %v, deletes %d", err, plain.deletes)
	}
	if err := r.Delete(ctx, provider.DeleteRequest{AttemptID: "op_1.2", Instance: provider.Instance{ID: "ins_1", TargetID: "keeping"}, Rebuild: true, KeepData: true}); err != nil {
		t.Fatal(err)
	}
	if err := wait(); err != nil || keeping.deletes != 1 {
		t.Fatalf("keeping driver: %v, deletes %d", err, keeping.deletes)
	}
}

func TestPlatformAddrs(t *testing.T) {
	fallback := []string{"gw:8443"}
	if got := PlatformAddrs(nil, fallback); len(got) != 1 || got[0] != "gw:8443" {
		t.Fatalf("no injected addresses: %v", got)
	}
	got := PlatformAddrs(map[string]string{EnrollEnv: "r:8443", HubEnv: "r:8444", CredentialEnv: "", "OTHER": "x:1"}, fallback)
	if len(got) != 2 || got[0] != "r:8443" || got[1] != "r:8444" {
		t.Fatalf("injected addresses: %v", got)
	}
}
