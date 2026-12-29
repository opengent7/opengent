//go:build integration

package test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cloudvm"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/gpucontainer"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func responseErrorCode(body map[string]any) string {
	errObj, _ := body["error"].(map[string]any)
	code, _ := errObj["code"].(string)
	return code
}

func TestPhase1CServerRegistersAll31DriversAndEnforcesStage3ProductionGate(t *testing.T) {
	ctx := context.Background()

	var probeHits int
	fakeAPI := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/health" {
			probeHits++
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer fakeAPI.Close()

	lp := startLifecyclePlatform(t)
	var (
		origAllowSaaS   bool
		origDrivers     []byte
		origQuarantined []byte
	)
	if err := db.DB().QueryRowContext(ctx, `SELECT allow_saas_sandbox FROM plans WHERE id = 'pln_default'`).Scan(&origAllowSaaS); err != nil {
		t.Fatalf("read original plan allow_saas_sandbox: %v", err)
	}
	if err := db.DB().QueryRowContext(ctx, `SELECT sandbox_drivers, quarantined_drivers FROM platform_settings WHERE id = 'default'`).Scan(&origDrivers, &origQuarantined); err != nil {
		t.Fatalf("read original platform sandbox settings: %v", err)
	}
	t.Cleanup(func() {
		res1, err1 := db.DB().ExecContext(context.Background(), `UPDATE plans SET allow_saas_sandbox = $1 WHERE id = 'pln_default'`, origAllowSaaS)
		if err1 != nil {
			t.Errorf("restore plans.allow_saas_sandbox: %v", err1)
		} else if n, rerr := res1.RowsAffected(); rerr != nil {
			t.Errorf("restore plans.allow_saas_sandbox rows affected: %v", rerr)
		} else if n != 1 {
			t.Errorf("restore plans.allow_saas_sandbox affected %d rows, want 1", n)
		}
		res2, err2 := db.DB().ExecContext(context.Background(), `UPDATE platform_settings SET sandbox_drivers = $1, quarantined_drivers = $2 WHERE id = 'default'`, origDrivers, origQuarantined)
		if err2 != nil {
			t.Errorf("restore platform_settings: %v", err2)
		} else if n, rerr := res2.RowsAffected(); rerr != nil {
			t.Errorf("restore platform_settings rows affected: %v", rerr)
		} else if n != 1 {
			t.Errorf("restore platform_settings affected %d rows, want 1", n)
		}
	})
	if _, err := db.DB().ExecContext(ctx, `UPDATE plans SET allow_saas_sandbox = true WHERE id = 'pln_default'`); err != nil {
		t.Fatalf("enable saas sandbox on plan: %v", err)
	}
	if _, err := db.DB().ExecContext(ctx, `UPDATE platform_settings SET sandbox_drivers = '{}', quarantined_drivers = '[]'::jsonb WHERE id = 'default'`); err != nil {
		t.Fatalf("reset platform sandbox settings: %v", err)
	}

	resp := lp.c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(lp.w.adminA), tenantHeader(lp.w.tenantA))
	if resp.status != http.StatusOK {
		t.Fatalf("GET /sandbox-drivers status=%d body=%v", resp.status, resp.body)
	}
	builtInRaw, _ := resp.body["items"].([]any)
	extRaw, _ := resp.body["extension_items"].([]any)
	if len(builtInRaw) != 6 {
		t.Fatalf("built-in items count = %d, want 6", len(builtInRaw))
	}
	if len(extRaw) != 25 {
		t.Fatalf("extension_items count = %d, want 25 (1 computesdk + 11 native + 11 cloudvm + 2 gpucontainer)", len(extRaw))
	}

	gotDrivers := make([]string, 0, len(builtInRaw)+len(extRaw))
	for _, item := range append(slices.Clone(builtInRaw), extRaw...) {
		m := item.(map[string]any)
		gotDrivers = append(gotDrivers, m["driver"].(string))
	}
	wantDrivers := make([]string, 0, 31)
	for _, e := range domain.AllDriverCatalogEntries() {
		wantDrivers = append(wantDrivers, e.Driver)
	}
	slices.Sort(gotDrivers)
	slices.Sort(wantDrivers)
	if !slices.Equal(gotDrivers, wantDrivers) {
		t.Fatalf("registered drivers mismatch:\ngot:  %v\nwant: %v", gotDrivers, wantDrivers)
	}

	phase1CDrivers := make([]string, 0, 13)
	for _, p := range cloudvm.Profiles() {
		phase1CDrivers = append(phase1CDrivers, p.Descriptor.Driver)
	}
	for _, p := range gpucontainer.Profiles() {
		phase1CDrivers = append(phase1CDrivers, p.Descriptor.Driver)
	}

	prodLP := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Mode = config.ModeProduction
		cfg.Auth.SigningKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.HTTP.PublicURL = "https://platform.opengent.example"
		cfg.HTTP.EnvDomain = "env.opengent-sandbox.example"
		cfg.HTTP.EnvScheme = "https"
		cfg.HTTP.RequireDistinctEnvDomain = true
		cfg.Targets.BlockPrivateTargets = true
	})

	prodActorCtx := tenant.With(auth.WithIdentity(ctx, auth.Identity{UserID: "usr_phase1c_prod_gate"}), tenant.Scope{
		TenantID: prodLP.w.tenantA,
		Role:     "tenant_admin",
	})
	headers := tenantHeader(prodLP.w.tenantA)
	for _, drv := range phase1CDrivers {
		sb := map[string]any{
			"driver":                      drv,
			"hosting":                     domain.SandboxSaaS,
			"endpoint":                    "https://api.provider.example",
			"egress_policy":               "sandbox",
			"region":                      "us-east-1",
			"data_processor":              drv,
			"acknowledge_data_processing": true,
			"max_concurrency":             2,
		}
		var svcOpts, svcExtra map[string]string
		if domain.IsBYOCVMDriver(drv) {
			svcOpts = map[string]string{cloudvm.OptionRegion: "us-east-1"}
			svcExtra = map[string]string{cloudvm.OptionAllowAutoProvisionVMs: "true"}
			if drv == domain.CloudVMDriverGCPGCE {
				svcOpts[cloudvm.OptionProjectID] = "gcp-proj"
				svcExtra[cloudvm.OptionZone] = "us-central1-a"
			}
			if drv == domain.CloudVMDriverAzureVM {
				svcExtra[cloudvm.OptionSubscriptionID] = "sub-1"
				svcExtra[cloudvm.OptionResourceGroup] = "rg-1"
			}
			sb["options"] = svcOpts
			sb["extra_options"] = svcExtra
		} else {
			svcExtra = map[string]string{gpucontainer.OptionGPUType: "rtx4090"}
			sb["extra_options"] = svcExtra
		}

		checkResp := prodLP.c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
			"sandbox":    sb,
			"credential": map[string]any{"api_key": "sk-prod-blocked"},
		}, bearer(prodLP.w.adminA), headers)
		if checkResp.status != http.StatusConflict || responseErrorCode(checkResp.body) != "CONFLICT" {
			t.Fatalf("production check(%s) status=%d body=%v, want 409 CONFLICT", drv, checkResp.status, checkResp.body)
		}

		sbCfg := domain.SandboxTarget{
			Driver:         drv,
			Hosting:        domain.SandboxSaaS,
			Endpoint:       "https://api.provider.example",
			EgressPolicy:   "sandbox",
			Region:         "us-east-1",
			DataProcessor:  drv,
			Acknowledged:   true,
			MaxConcurrency: 2,
			Options:        svcOpts,
			ExtraOptions:   svcExtra,
		}
		if _, svcErr := prodLP.built.Targets.CheckSandboxDriver(prodActorCtx, sbCfg, "sk-prod-blocked"); svcErr == nil || !strings.Contains(svcErr.Error(), "DRIVER_STAGE_NOT_PRODUCTION_READY") {
			t.Fatalf("production TargetService.CheckSandboxDriver(%s) err = %v, want DRIVER_STAGE_NOT_PRODUCTION_READY", drv, svcErr)
		}

		createResp := prodLP.c.do(http.MethodPost, "/targets", map[string]any{
			"name":               "prod-blocked-" + drv,
			"type":               "sandbox",
			"sandbox":            sb,
			"sandbox_credential": map[string]any{"api_key": "sk-prod-blocked"},
		}, bearer(prodLP.w.adminA), headers)
		if createResp.status != http.StatusConflict || responseErrorCode(createResp.body) != "CONFLICT" {
			t.Fatalf("production createTarget(%s) status=%d body=%v, want 409 CONFLICT", drv, createResp.status, createResp.body)
		}
		credKey := "sk-prod-blocked"
		if _, svcErr := prodLP.built.Targets.Create(prodActorCtx, service.CreateTargetInput{
			Name: "prod-svc-blocked-" + drv, Type: "sandbox", Sandbox: &sbCfg, SandboxCredential: &credKey,
		}); svcErr == nil || !strings.Contains(svcErr.Error(), "DRIVER_STAGE_NOT_PRODUCTION_READY") {
			t.Fatalf("production TargetService.Create(%s) err = %v, want DRIVER_STAGE_NOT_PRODUCTION_READY", drv, svcErr)
		}
		if err := domain.RequireProductionSchedulable(drv, true, nil); !errors.Is(err, domain.ErrDriverStageNotProductionReady) {
			t.Fatalf("RequireProductionSchedulable(%s, prod=true) = %v, want ErrDriverStageNotProductionReady", drv, err)
		}
	}

	existingTgtResp := prodLP.c.do(http.MethodPost, "/targets", map[string]any{
		"name": "prod-existing-daytona",
		"type": "sandbox",
		"sandbox": map[string]any{
			"driver":                      domain.SandboxDriverDaytona,
			"hosting":                     domain.SandboxSaaS,
			"endpoint":                    "https://app.daytona.io/api",
			"egress_policy":               "sandbox",
			"region":                      "us-east-1",
			"data_processor":              "daytona",
			"acknowledge_data_processing": true,
			"max_concurrency":             2,
		},
	}, bearer(prodLP.w.adminA), headers)
	if existingTgtResp.status != http.StatusCreated {
		t.Fatalf("create baseline daytona target in prod status=%d body=%v", existingTgtResp.status, existingTgtResp.body)
	}
	existingTgtID := existingTgtResp.str("id")
	sbObj, _ := existingTgtResp.body["sandbox"].(map[string]any)
	curRevFloat, _ := sbObj["configuration_revision"].(float64)
	curRev := int64(curRevFloat)
	updResp := prodLP.c.do(http.MethodPatch, "/targets/"+existingTgtID, map[string]any{
		"expected_driver":           domain.SandboxDriverDaytona,
		"if_configuration_revision": curRev,
		"sandbox": map[string]any{
			"driver":                      domain.CloudVMDriverAWSEC2,
			"hosting":                     domain.SandboxSaaS,
			"endpoint":                    "https://ec2.amazonaws.com",
			"egress_policy":               "sandbox",
			"region":                      "us-east-1",
			"data_processor":              "aws-ec2",
			"acknowledge_data_processing": true,
			"max_concurrency":             2,
			"options":                     map[string]string{cloudvm.OptionRegion: "us-east-1"},
			"extra_options":               map[string]string{cloudvm.OptionAllowAutoProvisionVMs: "true"},
		},
	}, bearer(prodLP.w.adminA), headers)
	if updResp.status != http.StatusConflict || responseErrorCode(updResp.body) != "CONFLICT" {
		t.Fatalf("production updateTarget to Stage 1 aws-ec2 status=%d body=%v, want 409 CONFLICT", updResp.status, updResp.body)
	}
	daytonaExpected := domain.SandboxDriverDaytona
	awsDriverName := domain.CloudVMDriverAWSEC2
	awsEndpoint := "https://ec2.amazonaws.com"
	awsRegion := "us-east-1"
	awsProc := "aws-ec2"
	awsExtra := map[string]string{cloudvm.OptionAllowAutoProvisionVMs: "true"}
	if _, svcUpdErr := prodLP.built.Targets.Update(prodActorCtx, existingTgtID, service.TargetUpdate{
		ExpectedDriver:          &daytonaExpected,
		IfConfigurationRevision: &curRev,
		Sandbox: &service.SandboxTargetUpdate{
			Driver:                    &awsDriverName,
			Endpoint:                  &awsEndpoint,
			Region:                    &awsRegion,
			DataProcessor:             &awsProc,
			AcknowledgeDataProcessing: true,
			Options:                   map[string]string{cloudvm.OptionRegion: "us-east-1"},
			ExtraOptions:              &awsExtra,
		},
	}); svcUpdErr == nil || !strings.Contains(svcUpdErr.Error(), "DRIVER_STAGE_NOT_PRODUCTION_READY") {
		t.Fatalf("production TargetService.Update to Stage 1 aws-ec2 err = %v, want DRIVER_STAGE_NOT_PRODUCTION_READY", svcUpdErr)
	}

	devBaselineResp := lp.c.do(http.MethodPost, "/targets", map[string]any{
		"name": "dev-baseline-daytona",
		"type": "sandbox",
		"sandbox": map[string]any{
			"driver":                      domain.SandboxDriverDaytona,
			"hosting":                     domain.SandboxSaaS,
			"endpoint":                    "https://app.daytona.io/api",
			"egress_policy":               "sandbox",
			"region":                      "us-east-1",
			"data_processor":              "daytona",
			"acknowledge_data_processing": true,
			"max_concurrency":             2,
		},
	}, bearer(lp.w.adminA), tenantHeader(lp.w.tenantA))
	if devBaselineResp.status != http.StatusCreated {
		t.Fatalf("create dev baseline daytona target status=%d body=%v", devBaselineResp.status, devBaselineResp.body)
	}
	devBaselineID := devBaselineResp.str("id")
	devSBObj, _ := devBaselineResp.body["sandbox"].(map[string]any)
	devBaselineRevFloat, _ := devSBObj["configuration_revision"].(float64)
	devBaselineRev := int64(devBaselineRevFloat)

	qJSON, err := json.Marshal([]string{domain.CloudVMDriverAzureVM, domain.GPUDriverRunPod})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().ExecContext(ctx, `UPDATE platform_settings SET quarantined_drivers = $1 WHERE id = 'default'`, qJSON); err != nil {
		t.Fatalf("quarantine drivers: %v", err)
	}
	devActorCtx := tenant.With(auth.WithIdentity(ctx, auth.Identity{UserID: "usr_phase1c_dev_gate"}), tenant.Scope{
		TenantID: lp.w.tenantA,
		Role:     "tenant_admin",
	})
	devHeaders := tenantHeader(lp.w.tenantA)
	for _, drv := range []string{domain.CloudVMDriverAzureVM, domain.GPUDriverRunPod} {
		sb := map[string]any{
			"driver":                      drv,
			"hosting":                     domain.SandboxSaaS,
			"endpoint":                    fakeAPI.URL,
			"egress_policy":               "sandbox",
			"region":                      "us-east-1",
			"data_processor":              drv,
			"acknowledge_data_processing": true,
			"max_concurrency":             2,
		}
		var qOpts, qExtra map[string]string
		if drv == domain.CloudVMDriverAzureVM {
			qOpts = map[string]string{cloudvm.OptionRegion: "eastus"}
			qExtra = map[string]string{cloudvm.OptionSubscriptionID: "sub-1", cloudvm.OptionResourceGroup: "rg-1"}
			sb["options"] = qOpts
			sb["extra_options"] = qExtra
		} else {
			qExtra = map[string]string{gpucontainer.OptionGPUType: "rtx4090"}
			sb["extra_options"] = qExtra
		}
		qCfg := domain.SandboxTarget{
			Driver:         drv,
			Hosting:        domain.SandboxSaaS,
			Endpoint:       fakeAPI.URL,
			EgressPolicy:   "sandbox",
			Region:         "us-east-1",
			DataProcessor:  drv,
			Acknowledged:   true,
			MaxConcurrency: 2,
			Options:        qOpts,
			ExtraOptions:   qExtra,
		}
		r := lp.c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
			"sandbox":    sb,
			"credential": map[string]any{"api_key": "sk-quarantined"},
		}, bearer(lp.w.adminA), devHeaders)
		if r.status != http.StatusConflict || responseErrorCode(r.body) != "CONFLICT" {
			t.Fatalf("quarantined check(%s) status=%d body=%v, want 409 CONFLICT", drv, r.status, r.body)
		}
		if _, svcErr := lp.built.Targets.CheckSandboxDriver(devActorCtx, qCfg, "sk-quarantined"); svcErr == nil {
			t.Fatalf("quarantined TargetService.CheckSandboxDriver(%s) succeeded, want DRIVER_QUARANTINED", drv)
		} else if appErr := errs.From(svcErr); appErr.Code != errs.CodeConflict || !strings.HasPrefix(appErr.Message, domain.ErrDriverQuarantined.Error()+":") {
			t.Fatalf("quarantined TargetService.CheckSandboxDriver(%s) = (%s, %q), want (CONFLICT, DRIVER_QUARANTINED:...)", drv, appErr.Code, appErr.Message)
		}

		qCreateHTTP := lp.c.do(http.MethodPost, "/targets", map[string]any{
			"name":               "q-blocked-" + drv,
			"type":               "sandbox",
			"sandbox":            sb,
			"sandbox_credential": map[string]any{"api_key": "sk-quarantined"},
		}, bearer(lp.w.adminA), devHeaders)
		if qCreateHTTP.status != http.StatusConflict || responseErrorCode(qCreateHTTP.body) != "CONFLICT" {
			t.Fatalf("quarantined createTarget(%s) status=%d body=%v, want 409 CONFLICT", drv, qCreateHTTP.status, qCreateHTTP.body)
		}
		qKey := "sk-quarantined"
		if _, svcCreateErr := lp.built.Targets.Create(devActorCtx, service.CreateTargetInput{
			Name: "q-svc-blocked-" + drv, Type: "sandbox", Sandbox: &qCfg, SandboxCredential: &qKey,
		}); svcCreateErr == nil {
			t.Fatalf("quarantined TargetService.Create(%s) succeeded, want DRIVER_QUARANTINED", drv)
		} else if appErr := errs.From(svcCreateErr); appErr.Code != errs.CodeConflict || !strings.HasPrefix(appErr.Message, domain.ErrDriverQuarantined.Error()+":") {
			t.Fatalf("quarantined TargetService.Create(%s) = (%s, %q), want (CONFLICT, DRIVER_QUARANTINED:...)", drv, appErr.Code, appErr.Message)
		}

		qUpdHTTP := lp.c.do(http.MethodPatch, "/targets/"+devBaselineID, map[string]any{
			"expected_driver":           domain.SandboxDriverDaytona,
			"if_configuration_revision": devBaselineRev,
			"sandbox":                   sb,
		}, bearer(lp.w.adminA), devHeaders)
		if qUpdHTTP.status != http.StatusConflict || responseErrorCode(qUpdHTTP.body) != "CONFLICT" {
			t.Fatalf("quarantined updateTarget(%s) status=%d body=%v, want 409 CONFLICT", drv, qUpdHTTP.status, qUpdHTTP.body)
		}
		qDrvName := drv
		qEp := fakeAPI.URL
		qReg := "us-east-1"
		qProc := drv
		qExtraCopy := qExtra
		if _, svcUpdErr := lp.built.Targets.Update(devActorCtx, devBaselineID, service.TargetUpdate{
			ExpectedDriver:          &daytonaExpected,
			IfConfigurationRevision: &devBaselineRev,
			Sandbox: &service.SandboxTargetUpdate{
				Driver:                    &qDrvName,
				Endpoint:                  &qEp,
				Region:                    &qReg,
				DataProcessor:             &qProc,
				AcknowledgeDataProcessing: true,
				Options:                   qOpts,
				ExtraOptions:              &qExtraCopy,
			},
		}); svcUpdErr == nil {
			t.Fatalf("quarantined TargetService.Update(%s) succeeded, want DRIVER_QUARANTINED", drv)
		} else if appErr := errs.From(svcUpdErr); appErr.Code != errs.CodeConflict || !strings.HasPrefix(appErr.Message, domain.ErrDriverQuarantined.Error()+":") {
			t.Fatalf("quarantined TargetService.Update(%s) = (%s, %q), want (CONFLICT, DRIVER_QUARANTINED:...)", drv, appErr.Code, appErr.Message)
		}

		if err := domain.CheckTargetDriverAdmission(drv, false, []string{domain.CloudVMDriverAzureVM, domain.GPUDriverRunPod}, true); !errors.Is(err, domain.ErrDriverQuarantined) {
			t.Fatalf("CheckTargetDriverAdmission quarantined(%s) = %v, want ErrDriverQuarantined", drv, err)
		}
	}
	if probeHits != 0 {
		t.Fatalf("quarantined drivers must be blocked before hitting upstream API, probeHits=%d", probeHits)
	}
}

func TestPhase1CRouterPlacementActionsAndMigrationHandles(t *testing.T) {
	ctx := context.Background()

	clientSigner, err := cloudvm.DeriveTokenDropClientSigner([]byte("phase1c-p4-migration-signer-seed-01"))
	if err != nil {
		t.Fatal(err)
	}
	awsHostKey, err := cloudvm.GeneratePlacementHostKey()
	if err != nil {
		t.Fatal(err)
	}
	defer awsHostKey.Zero()
	awsHostSigner, err := ssh.ParsePrivateKey(awsHostKey.PrivateKeyPEM())
	if err != nil {
		t.Fatal(err)
	}
	tdBase, err := os.MkdirTemp("", "ogp4-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tdBase) })
	tdStateDir := filepath.Join(tdBase, "rt")
	if err := os.MkdirAll(filepath.Join(tdStateDir, "identity"), 0o700); err != nil {
		t.Fatal(err)
	}
	tdSock := filepath.Join(tdBase, "td.sock")
	tdLis, err := net.Listen("unix", tdSock)
	if err != nil {
		t.Fatal(err)
	}
	tdCtx, tdCancel := context.WithCancel(context.Background())
	tdSrv := &oginit.TokenDropServer{
		PeerCred:            func(net.Conn) (oginit.PeerCred, error) { return oginit.PeerCred{UID: 10050, GID: 10050, PID: 12}, nil },
		AllowedUID:          10050,
		HasAllowedUID:       true,
		RuntimeStateDir:     tdStateDir,
		ExpectedInstanceID:  "ins_tgt_aws",
		ExpectedPlacementID: "plm_p4_aws_1",
		VerifyTmpfs:         func(string, uint32, uint32) error { return nil },
	}
	go func() { _ = tdSrv.ServeContext(tdCtx, tdLis) }()
	t.Cleanup(func() {
		tdCancel()
		_ = tdLis.Close()
	})
	awsSSHAddr := startPhase1CTokenDropSSH(t, awsHostSigner, clientSigner.PublicKey(), tdSock)

	var (
		mu             sync.Mutex
		states         = map[string]string{"vm_aws_1": "deallocated", "gpu_rp_1": "stopped"}
		awsDisks       = []map[string]string{{"id": "disk_aws_1", "state": "attached"}}
		gpuDeliveredTo string
		gpuDeliveredTk string
		gpuBadAliasHit bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(r.URL.Path, "ins_tgt_rp") {
			gpuBadAliasHit = true
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/vm_aws_1/disks":
			disks := awsDisks
			if disks == nil {
				disks = []map[string]string{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"disks": disks})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/vm_aws_1":
			st, ok := states["vm_aws_1"]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "vm_aws_1", "state": st, "ssh_addr": awsSSHAddr})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/vms/vm_aws_1/start":
			states["vm_aws_1"] = "running"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/vms/vm_aws_1/deallocate":
			states["vm_aws_1"] = "deallocated"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/vms/vm_aws_1":
			delete(states, "vm_aws_1")
			awsDisks = nil
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodGet && r.URL.Path == "/v1/containers/gpu_rp_1":
			st, ok := states["gpu_rp_1"]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "gpu_rp_1", "state": st})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers/gpu_rp_1/start":
			states["gpu_rp_1"] = "running"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers/gpu_rp_1/verify-tmpfs":
			_ = json.NewEncoder(w).Encode(gpucontainer.TmpfsVerificationResponse{
				Mounts: []gpucontainer.MountAttestation{
					{Path: "/var/lib/opengent-runtime", FSType: "tmpfs", UID: 10002, GID: 10002, Mode: 0o700, SizeBytes: 16 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
					{Path: "/run/opengent/secrets", FSType: "tmpfs", UID: 10001, GID: 10001, Mode: 0o700, SizeBytes: 8 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
					{Path: "/run/opengent/t3-ephemeral", FSType: "tmpfs", UID: 10001, GID: 10001, Mode: 0o700, SizeBytes: 4 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
					{Path: "/var/lib/opengent-control", FSType: "ext4", UID: 0, GID: 0, Mode: 0o700, SizeBytes: 1 << 30, Flags: []string{"rw"}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers/gpu_rp_1/bootstrap-token":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			gpuDeliveredTo = "gpu_rp_1"
			gpuDeliveredTk = body["content"]
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers/gpu_rp_1/stop":
			states["gpu_rp_1"] = "stopped"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/containers/gpu_rp_1":
			delete(states, "gpu_rp_1")
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	awsProf, _ := cloudvm.LookupProfile(domain.CloudVMDriverAWSEC2)
	rpProf, _ := gpucontainer.LookupProfile(domain.GPUDriverRunPod)
	awsStore := &phase1CStaticHostKeyStore{
		binding: cloudvm.HostKeyBinding{
			PlacementID:    "plm_p4_aws_1",
			ProviderHandle: "vm_aws_1",
			HostPubKey:     awsHostKey.PublicKeyAuthorized,
		},
	}
	awsDrv := cloudvm.NewDriverWithOptions(awsProf, srv.Client(), cloudvm.Options{
		HostKeys:              awsStore,
		TokenDropClientSigner: clientSigner,
	})
	awsDrv.SSHDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	rpDrv := gpucontainer.NewDriver(rpProf, srv.Client())

	targets := map[string]sandbox.Target{
		"tgt_aws": {
			ID: "tgt_aws", TenantID: "tnt_1", Driver: domain.CloudVMDriverAWSEC2, Hosting: domain.SandboxSaaS,
			Endpoint: srv.URL, APIKey: "sk-aws", ConfigurationRevision: 3, CredentialVersionID: "tcv_aws",
			Options: map[string]string{cloudvm.OptionRegion: "us-east-1"},
		},
		"tgt_rp": {
			ID: "tgt_rp", TenantID: "tnt_1", Driver: domain.GPUDriverRunPod, Hosting: domain.SandboxSaaS,
			Endpoint: srv.URL, APIKey: "sk-rp", ConfigurationRevision: 5, CredentialVersionID: "tcv_rp",
			ExtraOptions: map[string]string{gpucontainer.OptionGPUType: "h100"},
		},
	}
	router := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{
			domain.CloudVMDriverAWSEC2: awsDrv,
			domain.GPUDriverRunPod:     rpDrv,
		},
		Lookup: func(_ context.Context, _, targetID string) (sandbox.Target, error) {
			t, ok := targets[targetID]
			if !ok {
				return sandbox.Target{}, errors.New("not found")
			}
			return t, nil
		},
	}
	allowAll := func(context.Context, sandbox.PlacementDispatch) error { return nil }

	for _, tc := range []struct {
		targetID string
		driver   string
		handle   string
		rev      int64
		credVer  string
		token    string
	}{
		{"tgt_aws", domain.CloudVMDriverAWSEC2, "vm_aws_1", 3, "tcv_aws", "ogi_p4_aws_wake_token_111"},
		{"tgt_rp", domain.GPUDriverRunPod, "gpu_rp_1", 5, "tcv_rp", "ogi_p4_gpu_wake_token_222"},
	} {
		if !router.DriverSupportsMigrationHandles(tc.driver) {
			t.Fatalf("%s must support migration handles", tc.driver)
		}
		inst := provider.Instance{ID: "ins_" + tc.targetID, TenantID: "tnt_1", TargetID: tc.targetID}
		disp := sandbox.PlacementDispatch{
			Action:                 sandbox.PlacementActionActivateOrWake,
			TenantID:               "tnt_1",
			TargetID:               tc.targetID,
			InstanceID:             inst.ID,
			AttemptID:              "op_p4.1",
			FenceSeq:               1,
			ExpectedDriver:         tc.driver,
			ExpectedConfigRevision: tc.rev,
			CredentialVersionID:    tc.credVer,
		}
		var activatedHandle string
		if err := router.ExecutePlacementAction(ctx, disp, sandbox.PlacementActionRequest{
			Ensure: &provider.EnsureRequest{
				Instance:               inst,
				ExpectedProviderHandle: tc.handle,
				Env:                    map[string]string{sandbox.TokenEnv: tc.token},
				OnCreatedHandle:        func(h string) { activatedHandle = h },
			},
		}, allowAll); err != nil {
			t.Fatalf("P4 activate+deliver %s: %v", tc.driver, err)
		}
		if activatedHandle != tc.handle {
			t.Fatalf("activated handle = %q, want %q", activatedHandle, tc.handle)
		}
		if tc.driver == domain.CloudVMDriverAWSEC2 {
			gotTok, err := os.ReadFile(filepath.Join(tdStateDir, "identity", oginit.TokenDropTokenFile))
			if err != nil || string(gotTok) != tc.token {
				t.Fatalf("P4 cloudvm delivered token = %q, err=%v; want %q", string(gotTok), err, tc.token)
			}
		} else {
			mu.Lock()
			if gpuBadAliasHit || gpuDeliveredTo != tc.handle || gpuDeliveredTk != tc.token {
				mu.Unlock()
				t.Fatalf("P4 gpucontainer deliver mismatch: badAlias=%v to=%q tok=%q", gpuBadAliasHit, gpuDeliveredTo, gpuDeliveredTk)
			}
			mu.Unlock()
		}
		st, err := router.InspectPlacementHandleState(ctx, disp, inst, tc.handle, allowAll)
		if err != nil || st != sandbox.HandleStateRunning {
			t.Fatalf("InspectPlacementHandleState(%s) = (%q, %v), want running", tc.driver, st, err)
		}

		stopDisp := disp
		stopDisp.Action = sandbox.PlacementActionStopOrDeallocate
		stopDisp.AttemptID = "op_p5.1"
		stopDisp.FenceSeq = 2
		if err := router.ExecutePlacementAction(ctx, stopDisp, sandbox.PlacementActionRequest{
			Stop: &provider.StopRequest{Instance: inst, ProviderHandle: tc.handle},
		}, allowAll); err != nil {
			t.Fatalf("P5 stop %s: %v", tc.driver, err)
		}
		st, err = router.InspectPlacementHandleState(ctx, stopDisp, inst, tc.handle, allowAll)
		if err != nil || st != sandbox.HandleStateStopped {
			t.Fatalf("InspectPlacementHandleState after P5(%s) = (%q, %v), want stopped", tc.driver, st, err)
		}

		delDisp := disp
		delDisp.Action = sandbox.PlacementActionDeleteOrPurge
		delDisp.AttemptID = "op_p6.1"
		delDisp.FenceSeq = 3
		if err := router.ExecutePlacementAction(ctx, delDisp, sandbox.PlacementActionRequest{
			Delete: &provider.DeleteRequest{Instance: inst, ProviderHandle: tc.handle},
		}, allowAll); err != nil {
			t.Fatalf("P6 delete %s: %v", tc.driver, err)
		}
		absent, err := router.VerifyPlacementActionAbsent(ctx, delDisp, inst, tc.handle, allowAll)
		if err != nil || !absent {
			t.Fatalf("VerifyPlacementActionAbsent(%s) = (%v, %v), want (true, nil)", tc.driver, absent, err)
		}
	}
}

type phase1CStaticHostKeyStore struct {
	mu      sync.Mutex
	binding cloudvm.HostKeyBinding
}

func (s *phase1CStaticHostKeyStore) SaveHostKeyBinding(_ context.Context, _ sandbox.Target, _ provider.Instance, b cloudvm.HostKeyBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.binding = b
	return nil
}

func (s *phase1CStaticHostKeyStore) LookupHostKeyBinding(_ context.Context, _ sandbox.Target, _ provider.Instance) (cloudvm.HostKeyBinding, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.binding, true, nil
}

func (s *phase1CStaticHostKeyStore) DeleteHostKeyBinding(_ context.Context, _ sandbox.Target, _ provider.Instance) error {
	return nil
}

func TestPhase1CCloudVMHostKeyPersistenceAcrossRestartInPostgres(t *testing.T) {
	ctx := context.Background()
	lp := startLifecyclePlatform(t)

	tenantID := lp.w.tenantA
	projectID := lp.w.p1
	targetID := ids.New(ids.Target)
	instanceID := ids.New(ids.Instance)
	placementID := "plm_" + strings.TrimPrefix(ids.New(ids.Instance), "ins_")

	ownerID := createUserOn(t, db, "phase1c-restart-"+strings.ToLower(instanceID)+"@example.com", "pw-phase1c-1")
	rtID := ids.New(ids.RuntimeVersion)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`INSERT INTO runtime_versions (id, version, image_ref, t3_version) VALUES ($1, $2, 'example.com/rt@sha256:' || repeat('c', 64), '0.1.0')`,
			rtID, "0.1.0-"+strings.ToLower(rtID[len(rtID)-6:]),
		)
		return err
	}); err != nil {
		t.Fatalf("seed runtime version: %v", err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'phase1c-aws', 'sandbox')`,
			targetID, tenantID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO agent_instances (
				id, tenant_id, project_id, owner_id, target_id, name, state, desired_state,
				instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image
			) VALUES ($1, $2, $3, $4, $5, 'vm-restart-test', 'starting', 'running', 'small', 2000, 4000000000, 10000000000, $6, 'example.com/rt:phase1c')`,
			instanceID, tenantID, projectID, ownerID, targetID, rtID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO sandbox_instance_placements (
				id, tenant_id, original_project_id, project_id, instance_id, target_id,
				role, cleanup_state, create_outcome_state, data_class, data_generation,
				provider_handle, expected_ssh_host_pubkey, destination_fingerprint
			) VALUES ($1, $2, $3, $3, $4, $5, 'provisioning', 'none', 'not_dispatched', 'durable', 1, '', '', 'fp_phase1c_test')`,
			placementID, tenantID, projectID, instanceID, targetID,
		)
		return err
	}); err != nil {
		t.Fatalf("seed tenant placement fixture: %v", err)
	}

	masterSeed := []byte("phase1c-postgres-restart-master-key!")
	signerReplica1, err := cloudvm.DeriveTokenDropClientSigner(masterSeed)
	if err != nil {
		t.Fatal(err)
	}
	signerReplica2, err := cloudvm.DeriveTokenDropClientSigner(masterSeed)
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		vmState  string
		vmHandle string
		sshAddr  string
		stateDir string
	)
	fakeCloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
			var req struct {
				Name                  string `json:"name"`
				NoCloudMetaDataBase64 string `json:"nocloud_meta_data_b64"`
				NoCloudUserDataBase64 string `json:"nocloud_user_data_b64"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rawMeta, _ := base64.StdEncoding.DecodeString(req.NoCloudMetaDataBase64)
			gotPlacementID := parseNoCloudPlacementID(rawMeta)
			if gotPlacementID != placementID {
				t.Errorf("NoCloud placement-id = %q, want real DB placement %q", gotPlacementID, placementID)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rawUD, _ := base64.StdEncoding.DecodeString(req.NoCloudUserDataBase64)
			pemBytes, err := cloudvm.ExtractNoCloudHostKeyPEM(rawUD)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			hostSigner, err := ssh.ParsePrivateKey(pemBytes)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			base, err := os.MkdirTemp("", "ogpg-")
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			t.Cleanup(func() { _ = os.RemoveAll(base) })
			stateDir = filepath.Join(base, "rt")
			_ = os.MkdirAll(filepath.Join(stateDir, "identity"), 0o700)
			sockPath := filepath.Join(base, "td.sock")
			lis, err := net.Listen("unix", sockPath)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			tdCtx, tdCancel := context.WithCancel(context.Background())
			tdSrv := &oginit.TokenDropServer{
				PeerCred:            func(net.Conn) (oginit.PeerCred, error) { return oginit.PeerCred{UID: 10050, GID: 10050, PID: 19}, nil },
				AllowedUID:          10050,
				HasAllowedUID:       true,
				RuntimeStateDir:     stateDir,
				ExpectedInstanceID:  instanceID,
				ExpectedPlacementID: placementID,
				VerifyTmpfs:         func(string, uint32, uint32) error { return nil },
			}
			go func() { _ = tdSrv.ServeContext(tdCtx, lis) }()
			t.Cleanup(func() {
				tdCancel()
				_ = lis.Close()
			})
			sshAddr = startPhase1CTokenDropSSH(t, hostSigner, signerReplica1.PublicKey(), sockPath)
			vmHandle = "vm_pg_persist_" + instanceID
			vmState = "running"
			_ = json.NewEncoder(w).Encode(map[string]any{"id": vmHandle, "state": vmState, "ssh_addr": sshAddr})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/"+vmHandle:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": vmHandle, "state": vmState, "ssh_addr": sshAddr})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/vms/"+vmHandle+"/deallocate":
			vmState = "deallocated"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/vms/"+vmHandle+"/start":
			vmState = "running"
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeCloud.Close()

	localDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	tgt := sandbox.Target{
		ID: targetID, TenantID: tenantID, Driver: domain.CloudVMDriverAWSEC2, Hosting: domain.SandboxSaaS,
		Endpoint: fakeCloud.URL, APIKey: "sk-pg-restart",
		Options:      map[string]string{cloudvm.OptionRegion: "us-east-1"},
		ExtraOptions: map[string]string{cloudvm.OptionAllowAutoProvisionVMs: "true"},
	}
	inst := provider.Instance{ID: instanceID, TenantID: tenantID, ProjectID: projectID, TargetID: targetID}

	awsProf, _ := cloudvm.LookupProfile(domain.CloudVMDriverAWSEC2)
	replica1 := cloudvm.NewDriverWithOptions(awsProf, fakeCloud.Client(), cloudvm.Options{
		HostKeys:              app.NewPGCloudVMHostKeyStore(db),
		TokenDropClientSigner: signerReplica1,
	})
	replica1.SSHDialContext = localDial

	var createdHandle string
	if err := replica1.Ensure(ctx, tgt, provider.EnsureRequest{
		Instance:        inst,
		AllowCreateData: true,
		OnCreatedHandle: func(h string) { createdHandle = h },
	}); err != nil {
		t.Fatalf("replica1 Ensure create: %v", err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`UPDATE sandbox_instance_placements SET role = 'active', create_outcome_state = 'created_verified' WHERE tenant_id = $1 AND id = $2`,
			tenantID, placementID,
		)
		return err
	}); err != nil {
		t.Fatalf("promote placement to active: %v", err)
	}
	if err := replica1.Stop(ctx, tgt, provider.StopRequest{Instance: inst, ProviderHandle: createdHandle}); err != nil {
		t.Fatalf("replica1 Stop: %v", err)
	}

	var persistedPubKey, persistedHandle string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT expected_ssh_host_pubkey, provider_handle FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`,
			tenantID, placementID,
		).Scan(&persistedPubKey, &persistedHandle)
	}); err != nil {
		t.Fatalf("verify persisted host pubkey in postgres: %v", err)
	}
	if !strings.HasPrefix(persistedPubKey, "ssh-ed25519 ") || persistedHandle != createdHandle {
		t.Fatalf("persisted row = (%q, %q), want ed25519 key + %q", persistedPubKey, persistedHandle, createdHandle)
	}

	replica2 := cloudvm.NewDriverWithOptions(awsProf, fakeCloud.Client(), cloudvm.Options{
		HostKeys:              app.NewPGCloudVMHostKeyStore(db),
		TokenDropClientSigner: signerReplica2,
	})
	replica2.SSHDialContext = localDial

	if err := replica2.Ensure(ctx, tgt, provider.EnsureRequest{
		Instance:               inst,
		ExpectedProviderHandle: createdHandle,
		InPlaceIdentityRepair:  true,
	}); err != nil {
		t.Fatalf("replica2 cross-restart wake+repair: %v", err)
	}
	const wakeToken = "ogi_pg_restart_verified_token_777"
	if err := replica2.DeliverToken(ctx, tgt, inst, wakeToken); err != nil {
		t.Fatalf("replica2 cross-restart DeliverToken over SSH: %v", err)
	}
	gotToken, err := os.ReadFile(filepath.Join(stateDir, "identity", oginit.TokenDropTokenFile))
	if err != nil || string(gotToken) != wakeToken {
		t.Fatalf("delivered token across restart = %q, err = %v; want %q", string(gotToken), err, wakeToken)
	}

	pgStore := app.NewPGCloudVMHostKeyStore(db)
	if err := pgStore.SaveHostKeyBinding(ctx, tgt, inst, cloudvm.HostKeyBinding{
		PlacementID: "",
		HostPubKey:  persistedPubKey,
	}); !errors.Is(err, cloudvm.ErrHostKeyBindingMissing) {
		t.Fatalf("SaveHostKeyBinding with empty PlacementID = %v, want ErrHostKeyBindingMissing", err)
	}
	if err := pgStore.SaveHostKeyBinding(ctx, tgt, inst, cloudvm.HostKeyBinding{
		PlacementID:    "plm_stale_nonexistent_id",
		ProviderHandle: "vm_hijacked_handle",
		HostPubKey:     "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIStaleAttempt0000000000000000000000000000000",
	}); !errors.Is(err, cloudvm.ErrHostKeyBindingMismatch) {
		t.Fatalf("SaveHostKeyBinding with stale PlacementID = %v, want ErrHostKeyBindingMismatch", err)
	}
	if err := pgStore.SaveHostKeyBinding(ctx, tgt, inst, cloudvm.HostKeyBinding{
		PlacementID:    placementID,
		ProviderHandle: "vm_conflicting_handle",
		HostPubKey:     persistedPubKey,
	}); !errors.Is(err, cloudvm.ErrHostKeyBindingMismatch) {
		t.Fatalf("SaveHostKeyBinding mutating provider_handle = %v, want ErrHostKeyBindingMismatch", err)
	}
	var afterPubKey, afterHandle string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT expected_ssh_host_pubkey, provider_handle FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`,
			tenantID, placementID,
		).Scan(&afterPubKey, &afterHandle)
	}); err != nil {
		t.Fatalf("re-read placement after rejected writes: %v", err)
	}
	if afterPubKey != persistedPubKey || afterHandle != persistedHandle {
		t.Fatalf("rejected writes mutated active placement row: got (%q, %q), want (%q, %q)", afterPubKey, afterHandle, persistedPubKey, persistedHandle)
	}

	emptyKeyInstID := ids.New(ids.Instance)
	emptyKeyPlmID := "plm_" + ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO agent_instances (
				id, tenant_id, project_id, owner_id, target_id, name, state, desired_state,
				instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image
			) VALUES ($1, $2, $3, $4, $5, 'pg-empty-pk-vm', 'running', 'running', 'small', 2000, 4000000000, 10000000000, $6, 'example.com/rt:phase1c')`,
			emptyKeyInstID, tenantID, projectID, ownerID, targetID, rtID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO sandbox_instance_placements (
				id, tenant_id, original_project_id, project_id, instance_id, target_id,
				role, cleanup_state, create_outcome_state, data_class, data_generation,
				provider_handle, expected_ssh_host_pubkey, destination_fingerprint
			) VALUES ($1, $2, $3, $3, $4, $5, 'provisioning', 'none', 'not_dispatched', 'durable', 1, '', '', 'fp_phase1c_empty_pk')`,
			emptyKeyPlmID, tenantID, projectID, emptyKeyInstID, targetID,
		)
		return err
	}); err != nil {
		t.Fatalf("seed empty-pubkey placement row: %v", err)
	}
	emptyKeyCloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/vms/"+emptyKeyInstID {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "vm_empty_pk_1", "state": "running", "ssh_addr": "127.0.0.1:2222"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer emptyKeyCloud.Close()
	emptyKeyTgt := tgt
	emptyKeyTgt.Endpoint = emptyKeyCloud.URL
	emptyKeyDrv := cloudvm.NewDriverWithOptions(awsProf, emptyKeyCloud.Client(), cloudvm.Options{
		HostKeys:              app.NewPGCloudVMHostKeyStore(db),
		TokenDropClientSigner: signerReplica2,
	})
	emptyCallbacks := 0
	if err := emptyKeyDrv.Ensure(ctx, emptyKeyTgt, provider.EnsureRequest{
		Instance:        provider.Instance{ID: emptyKeyInstID, TenantID: tenantID, ProjectID: projectID, TargetID: targetID},
		OnCreatedHandle: func(string) { emptyCallbacks++ },
	}); !errors.Is(err, cloudvm.ErrSSHHostKeyMissing) || emptyCallbacks != 0 {
		t.Fatalf("Ensure against PG row with empty expected_ssh_host_pubkey = (%v, callbacks=%d), want (ErrSSHHostKeyMissing, 0)", err, emptyCallbacks)
	}

	seedFreshPlacement := func(t *testing.T, instName string) (string, string) {
		t.Helper()
		instID := ids.New(ids.Instance)
		plmID := "plm_" + ids.New(ids.Instance)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx,
				`INSERT INTO agent_instances (
					id, tenant_id, project_id, owner_id, target_id, name, state, desired_state,
					instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image
				) VALUES ($1, $2, $3, $4, $5, $6, 'starting', 'running', 'small', 2000, 4000000000, 10000000000, $7, 'example.com/rt:phase1c')`,
				instID, tenantID, projectID, ownerID, targetID, instName, rtID,
			); err != nil {
				return err
			}
			_, err := tx.Exec(ctx,
				`INSERT INTO sandbox_instance_placements (
					id, tenant_id, original_project_id, project_id, instance_id, target_id,
					role, cleanup_state, create_outcome_state, data_class, data_generation,
					provider_handle, expected_ssh_host_pubkey, destination_fingerprint
				) VALUES ($1, $2, $3, $3, $4, $5, 'provisioning', 'none', 'not_dispatched', 'durable', 1, '', '', 'fp_phase1c_r4s01')`,
				plmID, tenantID, projectID, instID, targetID,
			)
			return err
		}); err != nil {
			t.Fatalf("seed fresh placement (%s): %v", instName, err)
		}
		return instID, plmID
	}

	retireAndAllocateNextPlacement := func(t *testing.T, instID, oldPlmID string) string {
		t.Helper()
		nextPlmID := "plm_" + ids.New(ids.Instance)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx,
				`UPDATE sandbox_instance_placements
				 SET role = 'abandoned_pending_reconcile',
				     cleanup_state = 'deleted_verified',
				     create_outcome_state = 'failed_confirmed',
				     quota_owner = false,
				     finished_at = now(),
				     updated_at = now()
				 WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL`,
				tenantID, oldPlmID,
			)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errors.New("expected 1 row retired")
			}
			_, err = tx.Exec(ctx,
				`INSERT INTO sandbox_instance_placements (
					id, tenant_id, original_project_id, project_id, instance_id, target_id,
					role, cleanup_state, create_outcome_state, data_class, data_generation,
					provider_handle, expected_ssh_host_pubkey, destination_fingerprint
				) VALUES ($1, $2, $3, $3, $4, $5, 'provisioning', 'none', 'not_dispatched', 'durable', 2, '', '', 'fp_phase1c_r4s01')`,
				nextPlmID, tenantID, projectID, instID, targetID,
			)
			return err
		}); err != nil {
			t.Fatalf("retire %s and allocate next placement: %v", oldPlmID, err)
		}
		return nextPlmID
	}

	readPlacementState := func(t *testing.T, plmID string) (pubKey, handle, outcome string) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx,
				`SELECT expected_ssh_host_pubkey, provider_handle, create_outcome_state
				 FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`,
				tenantID, plmID,
			).Scan(&pubKey, &handle, &outcome)
		}); err != nil {
			t.Fatalf("read placement %s: %v", plmID, err)
		}
		return pubKey, handle, outcome
	}

	startSSHFromSeed := func(t *testing.T, instID, placementID string, rawUD []byte) (string, string) {
		t.Helper()
		privPEM, err := cloudvm.ExtractNoCloudHostKeyPEM(rawUD)
		if err != nil {
			t.Fatalf("ExtractNoCloudHostKeyPEM: %v", err)
		}
		hostSigner, err := ssh.ParsePrivateKey(privPEM)
		if err != nil {
			t.Fatalf("ParsePrivateKey: %v", err)
		}
		base, err := os.MkdirTemp("", "og-r4s01-")
		if err != nil {
			t.Fatal(err)
		}
		sDir := filepath.Join(base, "rt")
		_ = os.MkdirAll(filepath.Join(sDir, "identity"), 0o700)
		sockPath := filepath.Join(base, "td.sock")
		unixLis, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		tdCtx, tdCancel := context.WithCancel(context.Background())
		tdSrv := &oginit.TokenDropServer{
			PeerCred:            func(net.Conn) (oginit.PeerCred, error) { return oginit.PeerCred{UID: 10050, GID: 10050, PID: 1}, nil },
			AllowedUID:          10050,
			HasAllowedUID:       true,
			RuntimeStateDir:     sDir,
			ExpectedInstanceID:  instID,
			ExpectedPlacementID: placementID,
			VerifyTmpfs:         func(string, uint32, uint32) error { return nil },
		}
		go func() { _ = tdSrv.ServeContext(tdCtx, unixLis) }()
		t.Cleanup(func() {
			tdCancel()
			_ = unixLis.Close()
			_ = os.RemoveAll(base)
		})
		return startPhase1CTokenDropSSH(t, hostSigner, signerReplica1.PublicKey(), sockPath), sDir
	}

	t.Run("R4-S01 create failure definite non-delivery reconciles and recovers on new placement", func(t *testing.T) {
		instID, plm1 := seedFreshPlacement(t, "pg-r4s01-nondelivered")
		var (
			smu        sync.Mutex
			postCalls  int
			failCreate = true
			vmCreated  bool
			vmSSH      string
			vmStateDir string
		)
		const handle2 = "vm_r4s01_recovered_p2"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			smu.Lock()
			defer smu.Unlock()
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/"+instID:
				if !vmCreated {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": handle2, "state": "running", "ssh_addr": vmSSH})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/"+instID+"/disks":
				_ = json.NewEncoder(w).Encode(map[string]any{"disks": []any{}})
			case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
				postCalls++
				if failCreate {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var req struct {
					NoCloudMetaDataBase64 string `json:"nocloud_meta_data_b64"`
					NoCloudUserDataBase64 string `json:"nocloud_user_data_b64"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				rawMD, _ := base64.StdEncoding.DecodeString(req.NoCloudMetaDataBase64)
				rawUD, _ := base64.StdEncoding.DecodeString(req.NoCloudUserDataBase64)
				pID := parseNoCloudPlacementID(rawMD)
				vmSSH, vmStateDir = startSSHFromSeed(t, instID, pID, rawUD)
				vmCreated = true
				_ = json.NewEncoder(w).Encode(map[string]any{"id": handle2, "state": "running", "ssh_addr": vmSSH})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		cTgt := tgt
		cTgt.Endpoint = srv.URL
		cInst := provider.Instance{ID: instID, TenantID: tenantID, ProjectID: projectID, TargetID: targetID}
		drv := cloudvm.NewDriverWithOptions(awsProf, srv.Client(), cloudvm.Options{
			HostKeys:              app.NewPGCloudVMHostKeyStore(db),
			TokenDropClientSigner: signerReplica1,
		})
		drv.SSHDialContext = localDial

		if err := drv.Ensure(ctx, cTgt, provider.EnsureRequest{Instance: cInst, AllowCreateData: true}); err == nil {
			t.Fatal("expected initial POST 400 to fail")
		}
		k1, h1, out1 := readPlacementState(t, plm1)
		if !strings.HasPrefix(k1, "ssh-ed25519 ") || h1 != "" || out1 != "dispatched_unknown" {
			t.Fatalf("after failed create plm1 = (%q, %q, %q), want (ed25519, '', dispatched_unknown)", k1, h1, out1)
		}

		if err := drv.Ensure(ctx, cTgt, provider.EnsureRequest{Instance: cInst, AllowCreateData: true}); !errors.Is(err, cloudvm.ErrPlacementCreateReconcileRequired) {
			t.Fatalf("retry on same plm1 = %v, want ErrPlacementCreateReconcileRequired", err)
		}
		smu.Lock()
		gotPosts := postCalls
		smu.Unlock()
		if gotPosts != 1 {
			t.Fatalf("unreconciled retry must not re-POST /v1/vms, got %d", gotPosts)
		}

		if absent, err := drv.VerifyEphemeralAbsent(ctx, cTgt, cInst, ""); err != nil || !absent {
			t.Fatalf("VerifyEphemeralAbsent before retiring plm1 = (%v, %v), want (true, nil)", absent, err)
		}
		plm2 := retireAndAllocateNextPlacement(t, instID, plm1)

		smu.Lock()
		failCreate = false
		smu.Unlock()
		var gotHandle string
		if err := drv.Ensure(ctx, cTgt, provider.EnsureRequest{
			Instance:        cInst,
			AllowCreateData: true,
			OnCreatedHandle: func(h string) { gotHandle = h },
		}); err != nil {
			t.Fatalf("Ensure on fresh plm2: %v", err)
		}
		if gotHandle != handle2 {
			t.Fatalf("plm2 handle = %q, want %q", gotHandle, handle2)
		}
		const tok2 = "ogi_r4s01_recovered_p2_token"
		if err := drv.DeliverToken(ctx, cTgt, cInst, tok2); err != nil {
			t.Fatalf("DeliverToken on plm2: %v", err)
		}
		gotTok, err := os.ReadFile(filepath.Join(vmStateDir, "identity", oginit.TokenDropTokenFile))
		if err != nil || string(gotTok) != tok2 {
			t.Fatalf("delivered token = %q (err=%v), want %q", string(gotTok), err, tok2)
		}
		k1After, _, out1After := readPlacementState(t, plm1)
		k2, h2, out2 := readPlacementState(t, plm2)
		if k1After != k1 || out1After != "failed_confirmed" || k2 == k1 || h2 != handle2 || out2 != "created_verified" {
			t.Fatalf("unexpected placement states: plm1=(%q,%q) plm2=(%q,%q,%q)", k1After, out1After, k2, h2, out2)
		}
	})

	t.Run("R4-S01 create indeterminate drop without cloud VM requires reconcile then recovers on new placement", func(t *testing.T) {
		instID, plm1 := seedFreshPlacement(t, "pg-r4s01-unknown")
		var (
			smu        sync.Mutex
			postCalls  int
			dropCreate = true
			vmCreated  bool
			vmSSH      string
			vmStateDir string
		)
		const handle2 = "vm_r4s01_unknown_recovered"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			smu.Lock()
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/"+instID:
				created := vmCreated
				sshA := vmSSH
				smu.Unlock()
				if !created {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": handle2, "state": "running", "ssh_addr": sshA})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/"+instID+"/disks":
				smu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"disks": []any{}})
			case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
				postCalls++
				shouldDrop := dropCreate
				if shouldDrop {
					smu.Unlock()
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, herr := hj.Hijack(); herr == nil {
							_ = conn.Close()
						}
					}
					return
				}
				var req struct {
					NoCloudMetaDataBase64 string `json:"nocloud_meta_data_b64"`
					NoCloudUserDataBase64 string `json:"nocloud_user_data_b64"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				rawMD, _ := base64.StdEncoding.DecodeString(req.NoCloudMetaDataBase64)
				rawUD, _ := base64.StdEncoding.DecodeString(req.NoCloudUserDataBase64)
				pID := parseNoCloudPlacementID(rawMD)
				vmSSH, vmStateDir = startSSHFromSeed(t, instID, pID, rawUD)
				vmCreated = true
				sshA := vmSSH
				smu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"id": handle2, "state": "running", "ssh_addr": sshA})
			default:
				smu.Unlock()
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		cTgt := tgt
		cTgt.Endpoint = srv.URL
		cInst := provider.Instance{ID: instID, TenantID: tenantID, ProjectID: projectID, TargetID: targetID}
		drv := cloudvm.NewDriverWithOptions(awsProf, srv.Client(), cloudvm.Options{
			HostKeys:              app.NewPGCloudVMHostKeyStore(db),
			TokenDropClientSigner: signerReplica1,
		})
		drv.SSHDialContext = localDial

		if err := drv.Ensure(ctx, cTgt, provider.EnsureRequest{Instance: cInst, AllowCreateData: true}); err == nil {
			t.Fatal("expected dropped POST /v1/vms to return error")
		}
		if err := drv.Ensure(ctx, cTgt, provider.EnsureRequest{Instance: cInst, AllowCreateData: true}); !errors.Is(err, cloudvm.ErrPlacementCreateReconcileRequired) {
			t.Fatalf("retry on indeterminate plm1 = %v, want ErrPlacementCreateReconcileRequired", err)
		}
		if absent, err := drv.VerifyEphemeralAbsent(ctx, cTgt, cInst, ""); err != nil || !absent {
			t.Fatalf("VerifyEphemeralAbsent = (%v, %v), want (true, nil)", absent, err)
		}
		_ = retireAndAllocateNextPlacement(t, instID, plm1)

		smu.Lock()
		dropCreate = false
		smu.Unlock()
		if err := drv.Ensure(ctx, cTgt, provider.EnsureRequest{Instance: cInst, AllowCreateData: true}); err != nil {
			t.Fatalf("Ensure after reconciling indeterminate drop: %v", err)
		}
		const tok = "ogi_r4s01_unknown_recovered_tok"
		if err := drv.DeliverToken(ctx, cTgt, cInst, tok); err != nil {
			t.Fatalf("DeliverToken after recovery: %v", err)
		}
		gotTok, err := os.ReadFile(filepath.Join(vmStateDir, "identity", oginit.TokenDropTokenFile))
		if err != nil || string(gotTok) != tok {
			t.Fatalf("delivered token = %q (err=%v), want %q", string(gotTok), err, tok)
		}
	})

	t.Run("R4-S01 create succeeded on cloud but response lost resumes same placement with original K1", func(t *testing.T) {
		instID, plm1 := seedFreshPlacement(t, "pg-r4s01-created-lost-resp")
		var (
			smu        sync.Mutex
			postCalls  int
			vmCreated  bool
			vmSSH      string
			vmStateDir string
		)
		const handle1 = "vm_r4s01_created_but_lost_resp"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			smu.Lock()
			switch {
			case r.Method == http.MethodGet && (r.URL.Path == "/v1/vms/"+instID || r.URL.Path == "/v1/vms/"+handle1):
				created := vmCreated
				sshA := vmSSH
				smu.Unlock()
				if !created {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": handle1, "state": "running", "ssh_addr": sshA})
			case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
				postCalls++
				var req struct {
					NoCloudMetaDataBase64 string `json:"nocloud_meta_data_b64"`
					NoCloudUserDataBase64 string `json:"nocloud_user_data_b64"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				rawMD, _ := base64.StdEncoding.DecodeString(req.NoCloudMetaDataBase64)
				rawUD, _ := base64.StdEncoding.DecodeString(req.NoCloudUserDataBase64)
				pID := parseNoCloudPlacementID(rawMD)
				vmSSH, vmStateDir = startSSHFromSeed(t, instID, pID, rawUD)
				vmCreated = true
				smu.Unlock()
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, herr := hj.Hijack(); herr == nil {
						_ = conn.Close()
					}
				}
			default:
				smu.Unlock()
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		cTgt := tgt
		cTgt.Endpoint = srv.URL
		cInst := provider.Instance{ID: instID, TenantID: tenantID, ProjectID: projectID, TargetID: targetID}
		drvA := cloudvm.NewDriverWithOptions(awsProf, srv.Client(), cloudvm.Options{
			HostKeys:              app.NewPGCloudVMHostKeyStore(db),
			TokenDropClientSigner: signerReplica1,
		})
		drvA.SSHDialContext = localDial

		if err := drvA.Ensure(ctx, cTgt, provider.EnsureRequest{Instance: cInst, AllowCreateData: true}); err == nil {
			t.Fatal("expected lost-response POST /v1/vms to fail on replica A")
		}
		k1Before, h1Before, out1Before := readPlacementState(t, plm1)
		if !strings.HasPrefix(k1Before, "ssh-ed25519 ") || h1Before != "" || out1Before != "dispatched_unknown" {
			t.Fatalf("after lost response plm1 = (%q, %q, %q), want (ed25519, '', dispatched_unknown)", k1Before, h1Before, out1Before)
		}

		drvB := cloudvm.NewDriverWithOptions(awsProf, srv.Client(), cloudvm.Options{
			HostKeys:              app.NewPGCloudVMHostKeyStore(db),
			TokenDropClientSigner: signerReplica2,
		})
		drvB.SSHDialContext = localDial
		var recoveredHandle string
		if err := drvB.Ensure(ctx, cTgt, provider.EnsureRequest{
			Instance:        cInst,
			AllowCreateData: true,
			OnCreatedHandle: func(h string) { recoveredHandle = h },
		}); err != nil {
			t.Fatalf("replica B retry Ensure after lost response: %v", err)
		}
		if recoveredHandle != handle1 {
			t.Fatalf("recovered handle = %q, want %q", recoveredHandle, handle1)
		}
		k1After, h1After, out1After := readPlacementState(t, plm1)
		if k1After != k1Before || h1After != handle1 || out1After != "created_verified" {
			t.Fatalf("after recovery plm1 = (%q, %q, %q), want (%q, %q, created_verified)", k1After, h1After, out1After, k1Before, handle1)
		}
		const tok = "ogi_r4s01_lost_resp_k1_token"
		if err := drvB.DeliverToken(ctx, cTgt, cInst, tok); err != nil {
			t.Fatalf("DeliverToken with original K1 after lost response: %v", err)
		}
		gotTok, err := os.ReadFile(filepath.Join(vmStateDir, "identity", oginit.TokenDropTokenFile))
		if err != nil || string(gotTok) != tok {
			t.Fatalf("delivered token = %q (err=%v), want %q", string(gotTok), err, tok)
		}
		smu.Lock()
		gotPosts := postCalls
		smu.Unlock()
		if gotPosts != 1 {
			t.Fatalf("lost-response recovery must not create duplicate VM, got postCalls=%d", gotPosts)
		}
	})
}
