package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type stubReapplyDriver struct {
	SandboxDriver
	calls int
	err   error
}

func (d *stubReapplyDriver) SupportsTunnelEgressReapply(t sandbox.Target) bool {
	return t.Hosting == provider.HostingSaaS
}

func (d *stubReapplyDriver) ReapplyTunnelEgress(_ context.Context, t sandbox.Target, _ provider.Instance, _ []string) error {
	d.calls++
	if t.Hosting != provider.HostingSaaS {
		return sandbox.ErrEgressReapplyUnsupported
	}
	return d.err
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

	insts := []sqlc.AgentInstance{{ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Name: "dev", State: "running", DesiredState: "running"}}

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
	insts[0].TargetID = text(saasCfg.TargetID)
	db := &reapplySnapshotDB{cfg: saasCfg, inst: insts[0]}
	svc.store = sandboxUpdateStore{db: db}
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

type reapplySnapshotDB struct {
	sqlc.DBTX
	cfg  sqlc.TargetSandboxConfig
	inst sqlc.AgentInstance
}

func (db *reapplySnapshotDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetTargetSandboxConfig"):
		return structSingleRow[sqlc.TargetSandboxConfig]{val: db.cfg}
	case strings.Contains(query, "-- name: GetInstanceForShare"):
		return structSingleRow[sqlc.AgentInstance]{val: db.inst}
	default:
		return errRow{err: errors.New("unexpected reapply query")}
	}
}

func TestReapplyChecksSnapshotBeforeDispatch(t *testing.T) {
	svc, fixture, _ := sandboxUpdateFixture(t)
	cfg := fixture.cfg
	cfg.Hosting = provider.HostingSaaS
	cfg.EgressMode = domain.SandboxEgressModeTunnel
	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: cfg.TenantID, TargetID: text(cfg.TargetID), ProjectID: "prj_1", OwnerID: "owner", State: "running", DesiredState: "running"}
	for _, tc := range []struct {
		name   string
		mutate func(*reapplySnapshotDB)
	}{
		{"revision", func(db *reapplySnapshotDB) { db.cfg.ConfigurationRevision += 2 }},
		{"mode", func(db *reapplySnapshotDB) { db.cfg.EgressMode = domain.SandboxEgressModePlatform }},
		{"driver", func(db *reapplySnapshotDB) { db.cfg.Driver = "other" }},
		{"target", func(db *reapplySnapshotDB) { db.inst.TargetID = text("other") }},
		{"tenant", func(db *reapplySnapshotDB) { db.inst.TenantID = "other" }},
		{"owner", func(db *reapplySnapshotDB) { db.inst.OwnerID = "other" }},
		{"project", func(db *reapplySnapshotDB) { db.inst.ProjectID = "other" }},
		{"entry", func(db *reapplySnapshotDB) { db.inst.PlatformEntry = text("relay") }},
		{"run", func(db *reapplySnapshotDB) { db.inst.RuntimeRunOpID = text("new") }},
		{"generation", func(db *reapplySnapshotDB) { db.inst.DataGeneration++ }},
		{"stopped", func(db *reapplySnapshotDB) { db.inst.State = "hibernated" }},
		{"stopping", func(db *reapplySnapshotDB) { db.inst.DesiredState = "hibernated" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &reapplySnapshotDB{cfg: cfg, inst: inst}
			tc.mutate(db)
			svc.store = sandboxUpdateStore{db: db}
			drv := &stubReapplyDriver{}
			svc.sandboxDrivers = map[string]SandboxDriver{cfg.Driver: drv}
			result := svc.reapply(t.Context(), cfg, []sqlc.AgentInstance{inst}).Results[0]
			if drv.calls != 0 || result.Status == EgressReapplyApplied {
				t.Fatalf("calls=%d status=%s", drv.calls, result.Status)
			}
		})
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{sandbox.ErrNoRunningSandbox, EgressReapplyNotRunning},
		{sandbox.ErrEgressReapplyUnsupported, EgressReapplyUnsupported},
		{context.DeadlineExceeded, EgressReapplyFailed},
		{errors.New("fixture"), EgressReapplyFailed},
	} {
		db := &reapplySnapshotDB{cfg: cfg, inst: inst}
		svc.store = sandboxUpdateStore{db: db}
		drv := &stubReapplyDriver{err: tc.err}
		svc.sandboxDrivers = map[string]SandboxDriver{cfg.Driver: drv}
		result := svc.reapply(t.Context(), cfg, []sqlc.AgentInstance{inst}).Results[0]
		if drv.calls != 1 || result.Status != tc.want || strings.Contains(result.Message, "fixture") {
			t.Errorf("calls=%d status=%s want=%s or unredacted error", drv.calls, result.Status, tc.want)
		}
	}
}
