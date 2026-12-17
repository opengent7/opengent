package service

import (
	"context"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type stubReapplyDriver struct {
	SandboxDriver
	calls int
}

func (d *stubReapplyDriver) SupportsTunnelEgressReapply(t sandbox.Target) bool {
	return t.Hosting == provider.HostingSaaS
}

func (d *stubReapplyDriver) ReapplyTunnelEgress(_ context.Context, t sandbox.Target, _ provider.Instance, _ []string) error {
	d.calls++
	if t.Hosting != provider.HostingSaaS {
		return sandbox.ErrEgressReapplyUnsupported
	}
	return nil
}

func TestTargetServiceReapplyRespectsTargetHostingCapability(t *testing.T) {
	box, err := secret.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	drv := &stubReapplyDriver{}
	svc := &TargetService{
		box: box,
		sandboxDrivers: map[string]SandboxDriver{
			domain.SandboxDriverE2B: drv,
		},
		install: InstallInfo{
			EnrollAddr: "enroll.example.com:8443",
			HubAddr:    "hub.example.com:8444",
		},
	}

	insts := []sqlc.AgentInstance{{ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Name: "dev", State: "running"}}

	// Self-hosted E2B must report top-level Supported=false without invoking the driver or decrypting credentials.
	selfHostedCfg := sqlc.TargetSandboxConfig{
		TenantID:   "tnt_1",
		TargetID:   "tgt_self",
		Driver:     domain.SandboxDriverE2B,
		Hosting:    provider.HostingSelfHosted,
		EgressMode: domain.SandboxEgressModeTunnel,
	}
	view := svc.reapply(context.Background(), selfHostedCfg, insts)
	if view.Supported {
		t.Fatalf("self-hosted E2B reapply Supported = true, want false")
	}
	if drv.calls != 0 {
		t.Fatalf("self-hosted E2B must not invoke ReapplyTunnelEgress, got %d calls", drv.calls)
	}
	if len(view.Results) != 1 || view.Results[0].Status != EgressReapplyUnsupported || view.Results[0].Message == "" {
		t.Fatalf("unexpected self-hosted E2B result: %+v", view.Results)
	}

	// SaaS E2B reports Supported=true and applies cleanly.
	encKey, err := box.Seal([]byte("e2b-live-key"), sandboxCredentialPurpose("tnt_1", "tgt_saas"))
	if err != nil {
		t.Fatal(err)
	}
	saasCfg := sqlc.TargetSandboxConfig{
		TenantID:      "tnt_1",
		TargetID:      "tgt_saas",
		Driver:        domain.SandboxDriverE2B,
		Hosting:       provider.HostingSaaS,
		EgressMode:    domain.SandboxEgressModeTunnel,
		CredentialEnc: encKey,
	}
	saasView := svc.reapply(context.Background(), saasCfg, insts)
	if !saasView.Supported {
		t.Fatalf("SaaS E2B reapply Supported = false, want true")
	}
	if drv.calls != 1 {
		t.Fatalf("SaaS E2B expected 1 ReapplyTunnelEgress call, got %d", drv.calls)
	}
	if len(saasView.Results) != 1 || saasView.Results[0].Status != EgressReapplyApplied {
		t.Fatalf("unexpected SaaS E2B result: %+v", saasView.Results)
	}
}
