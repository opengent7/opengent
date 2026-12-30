package cloudvm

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
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type disksResponse struct {
	Disks []diskWire `json:"disks"`
}

func extractPlacementIDFromNoCloudMeta(meta []byte) string {
	for _, line := range strings.Split(string(meta), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "placement-id: "); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func targetForCloudVM(driver, endpoint string) sandbox.Target {
	tgt := sandbox.Target{
		ID:       "tgt_" + driver,
		TenantID: "tnt_1",
		Driver:   driver,
		Hosting:  domain.SandboxSaaS,
		Endpoint: endpoint,
		APIKey:   "sk-cloudvm-secret",
		Options:  map[string]string{OptionRegion: "us-east-1"},
		ExtraOptions: map[string]string{
			OptionAllowAutoProvisionVMs: "true",
		},
	}
	switch driver {
	case domain.CloudVMDriverGCPGCE:
		tgt.Options[OptionProjectID] = "gcp-proj-1"
		tgt.ExtraOptions[OptionZone] = "us-central1-a"
	case domain.CloudVMDriverAzureVM:
		tgt.ExtraOptions[OptionSubscriptionID] = "sub-123"
		tgt.ExtraOptions[OptionResourceGroup] = "rg-opengent"
	}
	return tgt
}

func TestAllElevenCloudVMDriversLifecycleBillingAndContracts(t *testing.T) {
	t.Parallel()

	clientSigner, _ := generateTestClientSigner(t)
	type fakeVM struct {
		id         string
		state      string
		disks      []string
		sshAddr    string
		stateDir   string
		stopAction string
		stopSrv    func()
	}

	var (
		mu                    sync.Mutex
		vms                   = map[string]*fakeVM{}
		byHandle              = map[string]*fakeVM{}
		disksByKey            = map[string][]diskWire{}
		lastCreate            = map[string]createVMPayload{}
		createCount           = map[string]int{}
		startCount            = map[string]int{}
		forceAzurePower       bool
		forceDangling         bool
		forceOrphanDiskOn404  bool
		forceDiskEndpointFail bool
		customDiskStatus      int
		customDiskBody        string
		windowEvents          []string
		forceWindowCloseFail  bool
		forceRedirect         bool
		forceWrongID          bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-cloudvm-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("bad key sk-cloudvm-secret upstream-secret-echo"))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if forceRedirect {
			w.Header().Set("Location", "/redirect")
			w.WriteHeader(http.StatusFound)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
			var req createVMPayload
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rawUD, err := base64.StdEncoding.DecodeString(req.NoCloudUserDataBase64)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			pemBytes, err := ExtractNoCloudHostKeyPEM(rawUD)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			hostSigner, err := ssh.ParsePrivateKey(pemBytes)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rawMeta, err := base64.StdEncoding.DecodeString(req.NoCloudMetaDataBase64)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			placementID := extractPlacementIDFromNoCloudMeta(rawMeta)
			base, err := os.MkdirTemp("", "ogvm-")
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			stateDir := filepath.Join(base, "rt")
			_ = os.MkdirAll(filepath.Join(stateDir, "identity"), 0o700)
			sockPath := filepath.Join(base, "td.sock")
			unixLis, err := net.Listen("unix", sockPath)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			tdCtx, tdCancel := context.WithCancel(context.Background())
			tdSrv := &oginit.TokenDropServer{
				PeerCred:            func(net.Conn) (oginit.PeerCred, error) { return oginit.PeerCred{UID: 10050, GID: 10050, PID: 1}, nil },
				AllowedUID:          10050,
				HasAllowedUID:       true,
				RuntimeStateDir:     stateDir,
				ExpectedInstanceID:  req.Name,
				ExpectedPlacementID: placementID,
				VerifyTmpfs:         func(string, uint32, uint32) error { return nil },
			}
			go func() { _ = tdSrv.ServeContext(tdCtx, unixLis) }()
			sshAddr, _ := startFakeTokenDropSSHServer(t, hostSigner, clientSigner.PublicKey(), sockPath)

			vmID := req.Driver + "_vm_" + req.Name
			vm := &fakeVM{
				id:       vmID,
				state:    "running",
				disks:    []string{"disk_" + req.Name},
				sshAddr:  sshAddr,
				stateDir: stateDir,
				stopSrv: func() {
					tdCancel()
					_ = unixLis.Close()
					_ = os.RemoveAll(base)
				},
			}
			t.Cleanup(vm.stopSrv)
			vms[req.Name] = vm
			byHandle[vmID] = vm
			disksByKey[req.Name] = []diskWire{{ID: "disk_" + req.Name, State: "attached"}}
			disksByKey[vmID] = []diskWire{{ID: "disk_" + req.Name, State: "attached"}}
			lastCreate[req.Driver] = req
			createCount[req.Name]++
			_ = json.NewEncoder(w).Encode(vmWire{ID: vmID, State: vm.state, SSHAddr: vm.sshAddr, AttachedDisks: vm.disks})

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/start")
			vm := vms[key]
			if vm == nil {
				vm = byHandle[key]
			}
			if vm == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			vm.state = "running"
			startCount[vm.id]++
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/deallocate") || strings.HasSuffix(r.URL.Path, "/poweroff")):
			action := "deallocate"
			if strings.HasSuffix(r.URL.Path, "/poweroff") {
				action = "poweroff"
			}
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/"+action)
			vm := vms[key]
			if vm == nil {
				vm = byHandle[key]
			}
			if vm == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			vm.stopAction = action
			if action == "deallocate" {
				if forceAzurePower && strings.HasPrefix(vm.id, domain.CloudVMDriverAzureVM+"_") {
					vm.state = "powered_off"
				} else {
					vm.state = "deallocated"
				}
			} else {
				vm.state = "powered_off"
			}
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/vms/") && strings.HasSuffix(r.URL.Path, "/tokendrop-window/open"):
			windowEvents = append(windowEvents, "open:"+strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/tokendrop-window/open"))
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/vms/") && strings.HasSuffix(r.URL.Path, "/tokendrop-window/close"):
			windowEvents = append(windowEvents, "close:"+strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/tokendrop-window/close"))
			if forceWindowCloseFail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/vms/") && strings.HasSuffix(r.URL.Path, "/disks"):
			if forceDiskEndpointFail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if customDiskStatus != 0 {
				w.WriteHeader(customDiskStatus)
				_, _ = w.Write([]byte(customDiskBody))
				return
			}
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/disks")
			disks := disksByKey[key]
			if disks == nil {
				disks = []diskWire{}
			}
			_ = json.NewEncoder(w).Encode(disksResponse{Disks: disks})

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/vms/"):
			key := strings.TrimPrefix(r.URL.Path, "/v1/vms/")
			vm := vms[key]
			if vm == nil {
				vm = byHandle[key]
			}
			if vm == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			respID := vm.id
			if forceWrongID {
				respID = "wrong_vm_handle"
			}
			_ = json.NewEncoder(w).Encode(vmWire{ID: respID, State: vm.state, SSHAddr: vm.sshAddr, AttachedDisks: vm.disks})

		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/vms/"):
			key := strings.TrimPrefix(r.URL.Path, "/v1/vms/")
			vm := vms[key]
			if vm == nil {
				vm = byHandle[key]
			}
			if vm == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.URL.Query().Get("keep_data") == "1" {
				vm.state = "terminated"
				w.WriteHeader(http.StatusOK)
				return
			}
			if forceDangling {
				vm.state = "terminated"
				w.WriteHeader(http.StatusAccepted)
				return
			}
			var instKey string
			for k, v := range vms {
				if v == vm {
					instKey = k
					delete(vms, k)
				}
			}
			delete(byHandle, vm.id)
			vm.disks = nil
			if forceOrphanDiskOn404 {
				disksByKey[vm.id] = []diskWire{{ID: "disk_orphan_" + instKey, State: "available"}}
				disksByKey[instKey] = []diskWire{{ID: "disk_orphan_" + instKey, State: "available"}}
			} else {
				delete(disksByKey, vm.id)
				delete(disksByKey, instKey)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	localDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}

	regs := Registrations(srv.Client())
	if len(regs) != 11 {
		t.Fatalf("cloudvm registration count = %d, want 11", len(regs))
	}
	registry, err := sandbox.NewRegistry(regs)
	if err != nil {
		t.Fatalf("NewRegistry(cloudvm 11): %v", err)
	}

	deallocCount, fullRateCount := 0, 0
	for _, reg := range regs {
		name := reg.Descriptor.Driver
		entry, ok := domain.LookupDriverCatalogEntry(name)
		if !ok {
			t.Fatalf("driver %q missing from domain catalog", name)
		}
		drv := reg.Driver.(*Driver)
		drv.TokenDropClientSigner = clientSigner
		drv.SSHDialContext = localDial

		desc := drv.Descriptor()
		if !desc.IsBYOCVM || !entry.IsBYOCVM {
			t.Fatalf("driver %q must be IsBYOCVM=true", name)
		}
		if reg.Descriptor.SupportsAtomicConditionalBYOCDelete || drv.Capabilities().SupportsAtomicConditionalBYOCDelete {
			t.Fatalf("driver %q must not advertise SupportsAtomicConditionalBYOCDelete before conditional delete contract exists", name)
		}
		if desc.BillingStopMode != entry.BillingStopMode || drv.Profile.IdleSleepSavesCompute != entry.IdleSleepSavesCompute {
			t.Fatalf("driver %q billing mismatch: drv=(%s,%v) catalog=(%s,%v)",
				name, desc.BillingStopMode, drv.Profile.IdleSleepSavesCompute, entry.BillingStopMode, entry.IdleSleepSavesCompute)
		}
		switch desc.BillingStopMode {
		case domain.BillingStopDeallocatedStorageOnly:
			deallocCount++
		case domain.BillingStopPoweredOffFullRate:
			fullRateCount++
		}

		t.Run(name, func(t *testing.T) {
			tgt := targetForCloudVM(name, srv.URL)
			if chk := drv.Check(context.Background(), tgt); !chk.OK() {
				t.Fatalf("Check(%s): %+v", name, chk)
			}

			inst := provider.Instance{ID: "ins_" + strings.ReplaceAll(name, "-", "_"), TenantID: "tnt_1", TargetID: tgt.ID}

			ephInst := inst
			ephInst.DataClass = "ephemeral"
			if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{Instance: ephInst, AllowCreateData: true}); !errors.Is(err, ErrEphemeralBYOCForbidden) {
				t.Fatalf("Ensure(%s) ephemeral = %v, want ErrEphemeralBYOCForbidden", name, err)
			}

			noAutoTgt := tgt
			noAutoTgt.ExtraOptions = map[string]string{}
			for k, v := range tgt.ExtraOptions {
				if k != OptionAllowAutoProvisionVMs {
					noAutoTgt.ExtraOptions[k] = v
				}
			}
			if err := drv.Ensure(context.Background(), noAutoTgt, provider.EnsureRequest{Instance: inst, AllowCreateData: true}); !errors.Is(err, ErrBYOCAutoProvisionBlocked) {
				t.Fatalf("Ensure(%s) without allow_auto_provision_vms = %v, want ErrBYOCAutoProvisionBlocked", name, err)
			}

			if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{Instance: inst, AllowCreateData: false}); !errors.Is(err, ErrVMMissing) {
				t.Fatalf("Ensure(%s) AllowCreateData=false on missing VM = %v, want ErrVMMissing", name, err)
			}

			var createdHandle string
			if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
				Instance:        inst,
				AllowCreateData: true,
				AttemptID:       "op_create_" + inst.ID + ".1",
				Env:             map[string]string{sandbox.TokenEnv: "ogi_must_strip_vm", "OPENGENT_TUNNEL_ENROLL": "enroll.opengent.example:8443"},
				OnCreatedHandle: func(h string) { createdHandle = h },
			}); err != nil {
				t.Fatalf("Ensure(%s) create: %v", name, err)
			}
			if createdHandle != name+"_vm_"+inst.ID {
				t.Fatalf("created handle = %q, want %s_vm_%s", createdHandle, name, inst.ID)
			}

			mu.Lock()
			payload := lastCreate[name]
			vm := vms[inst.ID]
			mu.Unlock()
			if !payload.IMDSDisabled || !payload.PersistentControlMount || payload.ControlDir != oginit.DefaultControlDir {
				t.Fatalf("invalid create payload flags for %s: %+v", name, payload)
			}
			if _, err := ParseExpectedSSHHostPubKey(payload.ExpectedSSHHostPubKey); err != nil {
				t.Fatalf("invalid ExpectedSSHHostPubKey for %s: %v", name, err)
			}

			tok := "ogi_cloudvm_tok_" + strings.ReplaceAll(name, "-", "_")
			if err := drv.DeliverToken(context.Background(), tgt, inst, tok); err != nil {
				t.Fatalf("DeliverToken(%s): %v", name, err)
			}
			gotTok, err := os.ReadFile(filepath.Join(vm.stateDir, "identity", oginit.TokenDropTokenFile))
			if err != nil || string(gotTok) != tok {
				t.Fatalf("tokendrop file for %s = %q, err=%v; want %q", name, string(gotTok), err, tok)
			}

			if err := drv.Stop(context.Background(), tgt, provider.StopRequest{Instance: inst, ProviderHandle: createdHandle, AttemptID: "op_stop.1", FenceSeq: 1}); err != nil {
				t.Fatalf("Stop(%s): %v", name, err)
			}
			wantStopAction := "deallocate"
			if drv.Descriptor().BillingStopMode == domain.BillingStopPoweredOffFullRate {
				wantStopAction = "poweroff"
			}
			mu.Lock()
			gotStopAction := vm.stopAction
			mu.Unlock()
			if gotStopAction != wantStopAction {
				t.Fatalf("Stop(%s) action = %q, want %q", name, gotStopAction, wantStopAction)
			}
			stopped, known, err := drv.IsStopped(context.Background(), tgt, inst)
			if err != nil || !known || !stopped {
				t.Fatalf("IsStopped(%s) = (%v, %v, %v), want (true, true, nil)", name, stopped, known, err)
			}
			st, err := drv.InspectHandleState(context.Background(), tgt, inst, createdHandle)
			if err != nil || st != sandbox.HandleStateStopped {
				t.Fatalf("InspectHandleState(%s) = (%q, %v), want stopped", name, st, err)
			}

			if err := drv.Ensure(context.Background(), noAutoTgt, provider.EnsureRequest{
				Instance:               inst,
				ExpectedProviderHandle: createdHandle,
				AllowCreateData:        false,
			}); err != nil {
				t.Fatalf("handle-bound wake(%s) without allow_auto_provision_vms must succeed (D-149): %v", name, err)
			}

			discHandle, found, err := drv.DiscoverHandle(context.Background(), tgt, inst)
			if err != nil || !found || discHandle != createdHandle {
				t.Fatalf("DiscoverHandle(%s) = (%q, %v, %v), want (%q, true, nil)", name, discHandle, found, err, createdHandle)
			}

			var discoveredOnDel string
			err = drv.Delete(context.Background(), tgt, provider.DeleteRequest{
				Instance:           inst,
				OnDiscoveredHandle: func(h string) { discoveredOnDel = h },
			})
			if !errors.Is(err, provider.ErrDiscoveredHandleRequiresPersist) || discoveredOnDel != createdHandle {
				t.Fatalf("Delete(%s) discover = (%q, %v), want ErrDiscoveredHandleRequiresPersist", name, discoveredOnDel, err)
			}

			if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: createdHandle}); err != nil {
				t.Fatalf("Delete(%s): %v", name, err)
			}
			absent, err := drv.VerifyEphemeralAbsent(context.Background(), tgt, inst, createdHandle)
			if err != nil || !absent {
				t.Fatalf("VerifyEphemeralAbsent(%s) = (%v, %v), want (true, nil)", name, absent, err)
			}
		})
	}

	if deallocCount != 7 || fullRateCount != 4 {
		t.Fatalf("billing stop split = %d deallocated / %d powered_off_full_rate, want 7 / 4", deallocCount, fullRateCount)
	}

	azureReg, _ := registry.Lookup(domain.CloudVMDriverAzureVM)
	azureDrv := azureReg.Driver.(*Driver)
	azureDrv.TokenDropClientSigner = clientSigner
	azureDrv.SSHDialContext = localDial
	azureTgt := targetForCloudVM(domain.CloudVMDriverAzureVM, srv.URL)
	azureInst := provider.Instance{ID: "ins_azure_dealloc_check", TenantID: "tnt_1", TargetID: azureTgt.ID}
	var azureHandle string
	if err := azureDrv.Ensure(context.Background(), azureTgt, provider.EnsureRequest{
		Instance: azureInst, AllowCreateData: true, OnCreatedHandle: func(h string) { azureHandle = h },
	}); err != nil {
		t.Fatalf("azure Ensure: %v", err)
	}
	mu.Lock()
	forceAzurePower = true
	mu.Unlock()
	if err := azureDrv.Stop(context.Background(), azureTgt, provider.StopRequest{Instance: azureInst, ProviderHandle: azureHandle, AttemptID: "op_az.1", FenceSeq: 1}); !errors.Is(err, ErrAzureDeallocateRequired) {
		t.Fatalf("azure bare powered_off Stop = %v, want ErrAzureDeallocateRequired", err)
	}
	stopped, known, err := azureDrv.IsStopped(context.Background(), azureTgt, azureInst)
	if err != nil || !known || stopped {
		t.Fatalf("azure IsStopped while powered_off = (%v, %v, %v), want (false, true, nil)", stopped, known, err)
	}
	mu.Lock()
	forceAzurePower = false
	forceDangling = true
	mu.Unlock()
	if err := azureDrv.Delete(context.Background(), azureTgt, provider.DeleteRequest{Instance: azureInst, ProviderHandle: azureHandle}); !errors.Is(err, ErrResidualBYOCResources) {
		t.Fatalf("delete with dangling disk = %v, want ErrResidualBYOCResources", err)
	}
	mu.Lock()
	forceDangling = false
	mu.Unlock()
	if err := azureDrv.Delete(context.Background(), azureTgt, provider.DeleteRequest{Instance: azureInst, ProviderHandle: azureHandle, KeepData: true}); err != nil {
		t.Fatalf("Delete(KeepData=true) must succeed while retaining disks: %v", err)
	}
	if _, ok, err := azureDrv.lookupBinding(context.Background(), azureTgt, azureInst); err != nil || !ok {
		t.Fatalf("Delete(KeepData=true) must preserve host key binding, ok=%v err=%v", ok, err)
	}
	mu.Lock()
	vms[azureInst.ID].state = "deallocated"
	forceOrphanDiskOn404 = true
	mu.Unlock()
	if err := azureDrv.Delete(context.Background(), azureTgt, provider.DeleteRequest{Instance: azureInst, ProviderHandle: azureHandle}); !errors.Is(err, ErrResidualBYOCResources) {
		t.Fatalf("VM 404 with remaining billed disk must fail with ErrResidualBYOCResources, got %v", err)
	}
	absent, err := azureDrv.VerifyEphemeralAbsent(context.Background(), azureTgt, azureInst, azureHandle)
	if err != nil || absent {
		t.Fatalf("VerifyEphemeralAbsent with VM 404 + billed disk = (%v, %v), want (false, nil)", absent, err)
	}
	mu.Lock()
	forceOrphanDiskOn404 = false
	forceDiskEndpointFail = true
	mu.Unlock()
	if absent, err := azureDrv.VerifyEphemeralAbsent(context.Background(), azureTgt, azureInst, azureHandle); err == nil || absent {
		t.Fatalf("VerifyEphemeralAbsent with failing disk endpoint must fail closed, got (%v, %v)", absent, err)
	}
	mu.Lock()
	forceDiskEndpointFail = false
	delete(disksByKey, azureHandle)
	delete(disksByKey, azureInst.ID)
	mu.Unlock()
	if absent, err := azureDrv.VerifyEphemeralAbsent(context.Background(), azureTgt, azureInst, azureHandle); err != nil || !absent {
		t.Fatalf("VerifyEphemeralAbsent after disks cleared = (%v, %v), want (true, nil)", absent, err)
	}

	t.Run("disk verification fail-closed matrix and handleless 404 delete", func(t *testing.T) {
		badDiskResponses := []struct {
			name   string
			status int
			body   string
		}{
			{"204 no content", http.StatusNoContent, ""},
			{"200 empty body", http.StatusOK, ""},
			{"200 empty object", http.StatusOK, `{}`},
			{"200 json null", http.StatusOK, `null`},
			{"200 disks null", http.StatusOK, `{"disks":null}`},
			{"200 disk empty state", http.StatusOK, `{"disks":[{"id":"d1","state":""}]}`},
			{"200 disk available", http.StatusOK, `{"disks":[{"id":"d1","state":"available"}]}`},
			{"404 not found", http.StatusNotFound, `{"error":"not found"}`},
			{"500 internal error", http.StatusInternalServerError, `{"error":"boom"}`},
		}
		for _, tc := range badDiskResponses {
			t.Run(tc.name, func(t *testing.T) {
				mu.Lock()
				customDiskStatus = tc.status
				customDiskBody = tc.body
				mu.Unlock()
				absent, err := azureDrv.VerifyEphemeralAbsent(context.Background(), azureTgt, azureInst, azureHandle)
				if absent {
					t.Fatalf("VerifyEphemeralAbsent(%s) returned absent=true (err=%v), must fail closed", tc.name, err)
				}
			})
		}
		mu.Lock()
		customDiskStatus = http.StatusOK
		customDiskBody = `{"disks":[{"id":"d1","state":"deleted"}]}`
		mu.Unlock()
		if absent, err := azureDrv.VerifyEphemeralAbsent(context.Background(), azureTgt, azureInst, azureHandle); err != nil || !absent {
			t.Fatalf("deleted disk entry must be absent=true, got (%v, %v)", absent, err)
		}

		orphanInst := provider.Instance{ID: "ins_handleless_404_disk", TenantID: "tnt_1", TargetID: azureTgt.ID}
		_ = azureDrv.saveBinding(context.Background(), azureTgt, orphanInst, HostKeyBinding{
			PlacementID:    "plm_orphan_404",
			ProviderHandle: "vm_gone_404",
			HostPubKey:     "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockKeyPlaceholder00000000000000000000000000",
		})
		mu.Lock()
		customDiskStatus = http.StatusOK
		customDiskBody = `{"disks":[{"id":"d_still_billed","state":"available"}]}`
		mu.Unlock()
		if err := azureDrv.Delete(context.Background(), azureTgt, provider.DeleteRequest{Instance: orphanInst}); !errors.Is(err, ErrResidualBYOCResources) {
			t.Fatalf("handleless Delete when VM 404 + billed disk = %v, want ErrResidualBYOCResources", err)
		}
		if _, ok, _ := azureDrv.lookupBinding(context.Background(), azureTgt, orphanInst); !ok {
			t.Fatal("failed handleless Delete must not drop host key binding")
		}
		mu.Lock()
		customDiskStatus = http.StatusOK
		customDiskBody = `{"disks":[]}`
		mu.Unlock()
		if err := azureDrv.Delete(context.Background(), azureTgt, provider.DeleteRequest{Instance: orphanInst}); err != nil {
			t.Fatalf("handleless Delete when VM 404 + disks empty: %v", err)
		}
		if _, ok, _ := azureDrv.lookupBinding(context.Background(), azureTgt, orphanInst); ok {
			t.Fatal("succeeded handleless Delete should clear host key binding")
		}
		mu.Lock()
		customDiskStatus = 0
		customDiskBody = ""
		mu.Unlock()
	})

	t.Run("tokendrop security window open-close lifecycle and binding guards", func(t *testing.T) {
		memStore := &sharedMemoryHostKeyStore{bindings: map[string]HostKeyBinding{}}
		seed := []byte("window-and-binding-guard-seed-01")
		winSigner, err := DeriveTokenDropClientSigner(seed)
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		clientSigner = winSigner
		windowEvents = nil
		forceWindowCloseFail = false
		mu.Unlock()

		awsProf, _ := LookupProfile(domain.CloudVMDriverAWSEC2)
		tgt := targetForCloudVM(domain.CloudVMDriverAWSEC2, srv.URL)
		inst := provider.Instance{ID: "ins_window_aws", TenantID: "tnt_1", TargetID: tgt.ID}
		memStore.bindings[tgt.TenantID+"\x00"+tgt.ID+"\x00"+inst.ID] = HostKeyBinding{PlacementID: "plm_window_1"}

		winDrv := NewDriverWithOptions(awsProf, srv.Client(), Options{
			HostKeys:              memStore,
			TokenDropClientSigner: winSigner,
			TokenDropAllowedCIDRs: []string{"198.51.100.10/32"},
		})
		winDrv.SSHDialContext = localDial

		var handle string
		if err := winDrv.Ensure(context.Background(), tgt, provider.EnsureRequest{
			Instance:        inst,
			AllowCreateData: true,
			OnCreatedHandle: func(h string) { handle = h },
		}); err != nil {
			t.Fatalf("winDrv Ensure: %v", err)
		}
		mu.Lock()
		sentCreate := lastCreate[domain.CloudVMDriverAWSEC2]
		mu.Unlock()
		if len(sentCreate.TokenDropAllowedCIDRs) != 1 || sentCreate.TokenDropAllowedCIDRs[0] != "198.51.100.10/32" {
			t.Fatalf("create payload missing tokendrop_allowed_cidrs: %+v", sentCreate.TokenDropAllowedCIDRs)
		}
		if err := winDrv.DeliverToken(context.Background(), tgt, inst, "ogi_window_success_123"); err != nil {
			t.Fatalf("winDrv DeliverToken: %v", err)
		}
		mu.Lock()
		gotEvents := append([]string(nil), windowEvents...)
		windowEvents = nil
		mu.Unlock()
		if len(gotEvents) != 2 || gotEvents[0] != "open:"+handle || gotEvents[1] != "close:"+handle {
			t.Fatalf("window events = %v, want [open:%s close:%s]", gotEvents, handle, handle)
		}

		wrongKey, _ := GeneratePlacementHostKey()
		defer wrongKey.Zero()
		cur := memStore.bindings[tgt.TenantID+"\x00"+tgt.ID+"\x00"+inst.ID]
		origPub := cur.HostPubKey
		cur.HostPubKey = wrongKey.PublicKeyAuthorized
		memStore.bindings[tgt.TenantID+"\x00"+tgt.ID+"\x00"+inst.ID] = cur
		if err := winDrv.DeliverToken(context.Background(), tgt, inst, "ogi_window_mismatch_123"); !errors.Is(err, ErrHostKeyMismatch) {
			t.Fatalf("mismatched key DeliverToken err = %v, want ErrHostKeyMismatch", err)
		}
		mu.Lock()
		gotEvents = append([]string(nil), windowEvents...)
		windowEvents = nil
		mu.Unlock()
		if len(gotEvents) != 2 || gotEvents[0] != "open:"+handle || gotEvents[1] != "close:"+handle {
			t.Fatalf("failed delivery must still close window, got %v", gotEvents)
		}

		cur.HostPubKey = origPub
		memStore.bindings[tgt.TenantID+"\x00"+tgt.ID+"\x00"+inst.ID] = cur
		mu.Lock()
		forceWindowCloseFail = true
		mu.Unlock()
		if err := winDrv.DeliverToken(context.Background(), tgt, inst, "ogi_window_close_err"); err == nil {
			t.Fatal("DeliverToken must return error when closing tokendrop window fails")
		}
		mu.Lock()
		forceWindowCloseFail = false
		mu.Unlock()

		delete(memStore.bindings, tgt.TenantID+"\x00"+tgt.ID+"\x00"+inst.ID)
		calledOnHandle := false
		if err := winDrv.Ensure(context.Background(), tgt, provider.EnsureRequest{
			Instance:               inst,
			ExpectedProviderHandle: handle,
			OnCreatedHandle:        func(string) { calledOnHandle = true },
		}); !errors.Is(err, ErrHostKeyBindingMissing) || calledOnHandle {
			t.Fatalf("missing binding on Ensure wake = (%v, called=%v), want (ErrHostKeyBindingMissing, false)", err, calledOnHandle)
		}

		memStore.bindings[tgt.TenantID+"\x00"+tgt.ID+"\x00"+inst.ID] = HostKeyBinding{
			PlacementID:    "plm_window_1",
			ProviderHandle: "different_handle_xyz",
			HostPubKey:     origPub,
		}
		if err := winDrv.Ensure(context.Background(), tgt, provider.EnsureRequest{
			Instance:               inst,
			ExpectedProviderHandle: handle,
		}); !errors.Is(err, ErrHostKeyBindingMismatch) {
			t.Fatalf("mismatched handle binding on Ensure = %v, want ErrHostKeyBindingMismatch", err)
		}
	})

	t.Run("host key store error propagation and cross-restart wake", func(t *testing.T) {
		memStore := &sharedMemoryHostKeyStore{bindings: map[string]HostKeyBinding{}}
		seed := []byte("restart-safe-cloudvm-seed-123456")
		signer1, err := DeriveTokenDropClientSigner(seed)
		if err != nil {
			t.Fatal(err)
		}
		signer2, err := DeriveTokenDropClientSigner(seed)
		if err != nil {
			t.Fatal(err)
		}
		awsProf, _ := LookupProfile(domain.CloudVMDriverAWSEC2)
		tgt := targetForCloudVM(domain.CloudVMDriverAWSEC2, srv.URL)
		inst := provider.Instance{ID: "ins_restart_aws", TenantID: "tnt_1", TargetID: tgt.ID}

		realPlacementID := "plm_01JREALPLACEMENT0000000001"
		memStore.bindings[tgt.TenantID+"\x00"+tgt.ID+"\x00"+inst.ID] = HostKeyBinding{PlacementID: realPlacementID}

		drv1 := NewDriverWithOptions(awsProf, srv.Client(), Options{
			HostKeys:              memStore,
			TokenDropClientSigner: signer1,
		})
		drv1.SSHDialContext = localDial

		mu.Lock()
		clientSigner = signer1
		mu.Unlock()
		var handle string
		if err := drv1.Ensure(context.Background(), tgt, provider.EnsureRequest{
			Instance:        inst,
			AllowCreateData: true,
			OnCreatedHandle: func(h string) { handle = h },
		}); err != nil {
			t.Fatalf("drv1 Ensure create: %v", err)
		}
		if err := drv1.Stop(context.Background(), tgt, provider.StopRequest{Instance: inst, ProviderHandle: handle}); err != nil {
			t.Fatalf("drv1 Stop: %v", err)
		}

		persisted := memStore.bindings[tgt.TenantID+"\x00"+tgt.ID+"\x00"+inst.ID]
		if persisted.PlacementID != realPlacementID || persisted.ProviderHandle != handle || persisted.HostPubKey == "" {
			t.Fatalf("unexpected persisted binding: %+v", persisted)
		}
		persisted.SSHAddr = ""
		memStore.bindings[tgt.TenantID+"\x00"+tgt.ID+"\x00"+inst.ID] = persisted

		drv2 := NewDriverWithOptions(awsProf, srv.Client(), Options{
			HostKeys:              memStore,
			TokenDropClientSigner: signer2,
		})
		drv2.SSHDialContext = localDial
		if err := drv2.Ensure(context.Background(), tgt, provider.EnsureRequest{
			Instance:               inst,
			ExpectedProviderHandle: handle,
			InPlaceIdentityRepair:  true,
		}); err != nil {
			t.Fatalf("drv2 cross-restart wake: %v", err)
		}
		if err := drv2.DeliverToken(context.Background(), tgt, inst, "ogi_after_restart_token_999"); err != nil {
			t.Fatalf("drv2 cross-restart DeliverToken: %v", err)
		}
		mu.Lock()
		vm := vms[inst.ID]
		mu.Unlock()
		got, err := os.ReadFile(filepath.Join(vm.stateDir, "identity", oginit.TokenDropTokenFile))
		if err != nil || string(got) != "ogi_after_restart_token_999" {
			t.Fatalf("after-restart token = %q, err = %v", string(got), err)
		}

		memStore.failSave = true
		if err := drv2.Ensure(context.Background(), tgt, provider.EnsureRequest{
			Instance:               inst,
			ExpectedProviderHandle: handle,
			AttemptID:              "op_fail_save.1",
		}); err == nil {
			t.Fatal("expected SaveHostKeyBinding error to propagate from Ensure")
		}
		memStore.failSave = false
	})

	mu.Lock()
	forceWrongID = true
	mu.Unlock()
	if err := azureDrv.Ensure(context.Background(), azureTgt, provider.EnsureRequest{Instance: azureInst, ExpectedProviderHandle: azureHandle}); err == nil {
		t.Fatal("expected error when upstream returns mismatched handle ID")
	}
	mu.Lock()
	forceWrongID = false
	forceRedirect = true
	mu.Unlock()
	if err := azureDrv.Ensure(context.Background(), azureTgt, provider.EnsureRequest{Instance: azureInst}); err == nil {
		t.Fatal("expected redirect rejected")
	}
	mu.Lock()
	forceRedirect = false
	mu.Unlock()

	badKeyTgt := azureTgt
	badKeyTgt.APIKey = "sk-wrong-key"
	if err := azureDrv.Ensure(context.Background(), badKeyTgt, provider.EnsureRequest{Instance: azureInst}); err == nil || strings.Contains(err.Error(), "upstream-secret-echo") || strings.Contains(err.Error(), "sk-wrong-key") {
		t.Fatalf("error must redact api key and omit upstream body, got %v", err)
	}

	prodProfile, _ := LookupProfile(domain.CloudVMDriverAWSEC2)
	prodAWS := NewDriverWithOptions(prodProfile, srv.Client(), Options{Production: true})
	if err := prodAWS.Ensure(context.Background(), targetForCloudVM(domain.CloudVMDriverAWSEC2, srv.URL), provider.EnsureRequest{Instance: azureInst}); !errors.Is(err, domain.ErrDriverStageNotProductionReady) {
		t.Fatalf("production Stage 1 aws-ec2 err = %v, want ErrDriverStageNotProductionReady", err)
	}
	qAWS := NewDriverWithOptions(prodProfile, srv.Client(), Options{
		Quarantine: func(context.Context) ([]string, error) {
			return []string{domain.CloudVMDriverAWSEC2}, nil
		},
	})
	if err := qAWS.Ensure(context.Background(), targetForCloudVM(domain.CloudVMDriverAWSEC2, srv.URL), provider.EnsureRequest{Instance: azureInst}); !errors.Is(err, domain.ErrDriverQuarantined) {
		t.Fatalf("quarantined aws-ec2 err = %v, want ErrDriverQuarantined", err)
	}

	missingKeyDrv := NewDriver(prodProfile, srv.Client())
	if err := missingKeyDrv.DeliverToken(context.Background(), targetForCloudVM(domain.CloudVMDriverAWSEC2, srv.URL), provider.Instance{ID: "ins_no_key", TenantID: "tnt_1"}, "ogi_never_sent_123"); !errors.Is(err, ErrSSHHostKeyMissing) {
		t.Fatalf("DeliverToken without pre-bound host key = %v, want ErrSSHHostKeyMissing", err)
	}
}

type sharedMemoryHostKeyStore struct {
	mu       sync.Mutex
	bindings map[string]HostKeyBinding
	failSave bool
}

func (s *sharedMemoryHostKeyStore) key(t sandbox.Target, inst provider.Instance) string {
	return t.TenantID + "\x00" + t.ID + "\x00" + inst.ID
}

func (s *sharedMemoryHostKeyStore) SaveHostKeyBinding(_ context.Context, t sandbox.Target, inst provider.Instance, b HostKeyBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSave {
		return errors.New("simulated host key store failure")
	}
	s.bindings[s.key(t, inst)] = b
	return nil
}

func (s *sharedMemoryHostKeyStore) LookupHostKeyBinding(_ context.Context, t sandbox.Target, inst provider.Instance) (HostKeyBinding, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.bindings[s.key(t, inst)]
	return b, ok, nil
}

func (s *sharedMemoryHostKeyStore) DeleteHostKeyBinding(_ context.Context, t sandbox.Target, inst provider.Instance) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.bindings, s.key(t, inst))
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestCloudVMDefaultEndpointURLsHaveSingleVersionPrefix(t *testing.T) {
	t.Parallel()

	for _, p := range Profiles() {
		var seenURL string
		hc := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			seenURL = req.URL.String()
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
		})}
		drv := NewDriver(p, hc)
		tgt := targetForCloudVM(p.Descriptor.Driver, "")
		if chk := drv.Check(context.Background(), tgt); !chk.OK() {
			t.Fatalf("Check(%s) default endpoint failed: %+v", p.Descriptor.Driver, chk)
		}
		want := p.DefaultEndpoint + "/v1/health"
		if seenURL != want || strings.Contains(seenURL, "/v1/v1/") {
			t.Fatalf("default URL for %s = %q, want %q", p.Descriptor.Driver, seenURL, want)
		}
	}
}

func TestCloudVMExistingBindingDeleteIdentityAndWindowDropGuards(t *testing.T) {
	t.Parallel()

	awsProf, ok := LookupProfile(domain.CloudVMDriverAWSEC2)
	if !ok {
		t.Fatal("missing aws-ec2 profile")
	}
	clientSigner, err := DeriveTokenDropClientSigner([]byte("cloudvm-guards-signer-seed-01"))
	if err != nil {
		t.Fatal(err)
	}
	validHostKey, err := GeneratePlacementHostKey()
	if err != nil {
		t.Fatal(err)
	}
	defer validHostKey.Zero()

	t.Run("existing VM rejects empty pubkey, invalid pubkey, and placement switch mid-start", func(t *testing.T) {
		var (
			mu          sync.Mutex
			vmState     = "running"
			startHits   int
			onStartHook func()
		)
		const handle = "vm_existing_b01"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodGet && (r.URL.Path == "/v1/vms/"+handle || r.URL.Path == "/v1/vms/ins_b01"):
				_ = json.NewEncoder(w).Encode(vmWire{ID: handle, State: vmState, SSHAddr: "127.0.0.1:2222"})
			case r.Method == http.MethodPost && r.URL.Path == "/v1/vms/"+handle+"/start":
				startHits++
				vmState = "running"
				if onStartHook != nil {
					onStartHook()
				}
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		memStore := &sharedMemoryHostKeyStore{bindings: map[string]HostKeyBinding{}}
		drv := NewDriverWithOptions(awsProf, srv.Client(), Options{
			HostKeys:              memStore,
			TokenDropClientSigner: clientSigner,
		})
		tgt := targetForCloudVM(domain.CloudVMDriverAWSEC2, srv.URL)
		inst := provider.Instance{ID: "ins_b01", TenantID: "tnt_1", TargetID: tgt.ID}
		key := tgt.TenantID + "\x00" + tgt.ID + "\x00" + inst.ID

		for _, tc := range []struct {
			name     string
			state    string
			binding  HostKeyBinding
			expected string
			wantErr  error
		}{
			{
				name:     "empty host pubkey on existing running vm",
				state:    "running",
				binding:  HostKeyBinding{PlacementID: "plm_empty_pk", HostPubKey: ""},
				expected: "",
				wantErr:  ErrSSHHostKeyMissing,
			},
			{
				name:     "empty host pubkey on deallocated vm alias path blocks before start",
				state:    "deallocated",
				binding:  HostKeyBinding{PlacementID: "plm_empty_pk", HostPubKey: ""},
				expected: "",
				wantErr:  ErrSSHHostKeyMissing,
			},
			{
				name:     "empty host pubkey on deallocated vm explicit handle path blocks before start",
				state:    "deallocated",
				binding:  HostKeyBinding{PlacementID: "plm_empty_pk", ProviderHandle: handle, HostPubKey: ""},
				expected: handle,
				wantErr:  ErrSSHHostKeyMissing,
			},
			{
				name:     "malformed host pubkey on running vm",
				state:    "running",
				binding:  HostKeyBinding{PlacementID: "plm_bad_pk", HostPubKey: "ssh-ed25519 not-valid-base64!!!"},
				expected: "",
				wantErr:  ErrSSHHostKeyMissing,
			},
			{
				name:     "malformed host pubkey on deallocated vm alias path blocks before start",
				state:    "deallocated",
				binding:  HostKeyBinding{PlacementID: "plm_bad_pk", HostPubKey: "ssh-ed25519 not-valid-base64!!!"},
				expected: "",
				wantErr:  ErrSSHHostKeyMissing,
			},
			{
				name:     "malformed host pubkey on deallocated vm explicit handle path blocks before start",
				state:    "deallocated",
				binding:  HostKeyBinding{PlacementID: "plm_bad_pk", ProviderHandle: handle, HostPubKey: "ssh-ed25519 not-valid-base64!!!"},
				expected: handle,
				wantErr:  ErrSSHHostKeyMissing,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mu.Lock()
				vmState = tc.state
				startHits = 0
				onStartHook = nil
				mu.Unlock()
				memStore.mu.Lock()
				memStore.bindings[key] = tc.binding
				memStore.mu.Unlock()

				cbCount := 0
				err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
					Instance:               inst,
					ExpectedProviderHandle: tc.expected,
					OnCreatedHandle:        func(string) { cbCount++ },
				})
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Ensure err = %v, want %v", err, tc.wantErr)
				}
				if cbCount != 0 {
					t.Fatalf("OnCreatedHandle invoked %d times, want 0", cbCount)
				}
				mu.Lock()
				gotStarts := startHits
				mu.Unlock()
				if gotStarts != 0 {
					t.Fatalf("startHits = %d, want 0", gotStarts)
				}
			})
		}

		t.Run("placement switched mid-start fails closed with zero callbacks", func(t *testing.T) {
			mu.Lock()
			vmState = "deallocated"
			startHits = 0
			onStartHook = func() {
				memStore.mu.Lock()
				memStore.bindings[key] = HostKeyBinding{
					PlacementID:    "plm_switched_2",
					ProviderHandle: handle,
					HostPubKey:     validHostKey.PublicKeyAuthorized,
				}
				memStore.mu.Unlock()
			}
			mu.Unlock()
			memStore.mu.Lock()
			memStore.bindings[key] = HostKeyBinding{
				PlacementID:    "plm_initial_1",
				ProviderHandle: handle,
				HostPubKey:     validHostKey.PublicKeyAuthorized,
			}
			memStore.mu.Unlock()

			cbCount := 0
			err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
				Instance:        inst,
				OnCreatedHandle: func(string) { cbCount++ },
			})
			if !errors.Is(err, ErrHostKeyBindingMismatch) {
				t.Fatalf("Ensure after placement switch err = %v, want ErrHostKeyBindingMismatch", err)
			}
			if cbCount != 0 {
				t.Fatalf("OnCreatedHandle invoked %d times on placement switch, want 0", cbCount)
			}
		})
	})

	t.Run("handleless delete honors persisted physical handle and rejects empty-ID alias", func(t *testing.T) {
		var (
			mu          sync.Mutex
			deletePaths []string
			h1Disks     = []diskWire{{ID: "disk_h1_billed", State: "available"}}
		)
		const (
			instID = "ins_b02_alias"
			h1     = "vm_physical_h1"
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/"+instID:
				_ = json.NewEncoder(w).Encode(vmWire{ID: "", State: "running"})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/"+h1:
				w.WriteHeader(http.StatusNotFound)
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/vms/"):
				deletePaths = append(deletePaths, r.URL.Path)
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/"+instID+"/disks":
				_ = json.NewEncoder(w).Encode(disksResponse{Disks: []diskWire{}})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/vms/"+h1+"/disks":
				_ = json.NewEncoder(w).Encode(disksResponse{Disks: h1Disks})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		memStore := &sharedMemoryHostKeyStore{bindings: map[string]HostKeyBinding{}}
		drv := NewDriverWithOptions(awsProf, srv.Client(), Options{
			HostKeys:              memStore,
			TokenDropClientSigner: clientSigner,
		})
		tgt := targetForCloudVM(domain.CloudVMDriverAWSEC2, srv.URL)
		inst := provider.Instance{ID: instID, TenantID: "tnt_1", TargetID: tgt.ID}
		key := tgt.TenantID + "\x00" + tgt.ID + "\x00" + inst.ID

		memStore.bindings[key] = HostKeyBinding{
			PlacementID:    "plm_b02_1",
			ProviderHandle: h1,
			HostPubKey:     validHostKey.PublicKeyAuthorized,
		}
		if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst}); !errors.Is(err, ErrResidualBYOCResources) {
			t.Fatalf("handleless Delete with bound H1 + active H1 disk = %v, want ErrResidualBYOCResources", err)
		}
		if _, ok, _ := memStore.LookupHostKeyBinding(context.Background(), tgt, inst); !ok {
			t.Fatal("binding for H1 must be retained when H1 disks remain")
		}
		mu.Lock()
		gotDeletes := append([]string(nil), deletePaths...)
		deletePaths = nil
		mu.Unlock()
		if len(gotDeletes) != 1 || gotDeletes[0] != "/v1/vms/"+h1 {
			t.Fatalf("expected DELETE to target bound handle %s, got %v", h1, gotDeletes)
		}

		delete(memStore.bindings, key)
		if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst}); err == nil {
			t.Fatal("unbound handleless Delete when GET returns empty ID must fail closed")
		}
		mu.Lock()
		gotDeletes = append([]string(nil), deletePaths...)
		mu.Unlock()
		if len(gotDeletes) != 0 {
			t.Fatalf("empty-ID GET must never authorize alias DELETE, got %v", gotDeletes)
		}
	})

	t.Run("indeterminate window open drop still executes idempotent close without dialing SSH", func(t *testing.T) {
		var (
			mu        sync.Mutex
			openHits  int
			closeHits int
			sshDials  int
		)
		const handle = "vm_s01_drop"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			switch r.URL.Path {
			case "/v1/vms/" + handle + "/tokendrop-window/open":
				openHits++
				mu.Unlock()
				hj, ok := w.(http.Hijacker)
				if !ok {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				conn, _, herr := hj.Hijack()
				if herr == nil {
					_ = conn.Close()
				}
				return
			case "/v1/vms/" + handle + "/tokendrop-window/close":
				closeHits++
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
				return
			default:
				mu.Unlock()
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		memStore := &sharedMemoryHostKeyStore{bindings: map[string]HostKeyBinding{}}
		drv := NewDriverWithOptions(awsProf, srv.Client(), Options{
			HostKeys:              memStore,
			TokenDropClientSigner: clientSigner,
			TokenDropAllowedCIDRs: []string{"198.51.100.10/32"},
		})
		drv.SSHDialContext = func(context.Context, string, string) (net.Conn, error) {
			mu.Lock()
			sshDials++
			mu.Unlock()
			return nil, errors.New("ssh must not be dialed when window open fails")
		}
		tgt := targetForCloudVM(domain.CloudVMDriverAWSEC2, srv.URL)
		inst := provider.Instance{ID: "ins_s01_drop", TenantID: "tnt_1", TargetID: tgt.ID}
		memStore.bindings[tgt.TenantID+"\x00"+tgt.ID+"\x00"+inst.ID] = HostKeyBinding{
			PlacementID:    "plm_s01_1",
			ProviderHandle: handle,
			HostPubKey:     validHostKey.PublicKeyAuthorized,
			SSHAddr:        "127.0.0.1:2222",
			RunID:          "run_s01",
		}

		err := drv.DeliverToken(context.Background(), tgt, inst, "ogi_s01_never_sent_123")
		if err == nil {
			t.Fatal("DeliverToken must return error when window open drops connection")
		}
		mu.Lock()
		gotOpen, gotClose, gotSSH := openHits, closeHits, sshDials
		mu.Unlock()
		if gotOpen != 1 || gotClose != 1 || gotSSH != 0 {
			t.Fatalf("got open=%d close=%d sshDials=%d, want open=1 close=1 sshDials=0", gotOpen, gotClose, gotSSH)
		}
	})

	t.Run("local memory store enforces pubkey immutability and failed create requires reconcile", func(t *testing.T) {
		var (
			mu        sync.Mutex
			postCount int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/vms/"):
				w.WriteHeader(http.StatusNotFound)
			case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
				postCount++
				w.WriteHeader(http.StatusBadRequest)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		drv := NewDriverWithOptions(awsProf, srv.Client(), Options{
			TokenDropClientSigner: clientSigner,
		})
		tgt := targetForCloudVM(domain.CloudVMDriverAWSEC2, srv.URL)
		inst := provider.Instance{ID: "ins_r4s01_local", TenantID: "tnt_1", TargetID: tgt.ID}

		if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
			Instance:        inst,
			AllowCreateData: true,
		}); err == nil {
			t.Fatal("first Ensure must fail when POST /v1/vms returns 400")
		}
		firstBinding, ok, err := drv.lookupBinding(context.Background(), tgt, inst)
		if err != nil || !ok || firstBinding.HostPubKey == "" {
			t.Fatalf("expected persisted K1 binding after failed create, got (%+v, %v, %v)", firstBinding, ok, err)
		}

		otherKey, err := GeneratePlacementHostKey()
		if err != nil {
			t.Fatal(err)
		}
		defer otherKey.Zero()
		if err := drv.saveBinding(context.Background(), tgt, inst, HostKeyBinding{
			PlacementID: firstBinding.PlacementID,
			HostPubKey:  otherKey.PublicKeyAuthorized,
		}); !errors.Is(err, ErrHostKeyBindingMismatch) {
			t.Fatalf("local saveBinding overwriting K1 = %v, want ErrHostKeyBindingMismatch", err)
		}

		if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
			Instance:        inst,
			AllowCreateData: true,
		}); !errors.Is(err, ErrPlacementCreateReconcileRequired) {
			t.Fatalf("retry Ensure on same placement with bound K1 = %v, want ErrPlacementCreateReconcileRequired", err)
		}
		mu.Lock()
		gotPosts := postCount
		mu.Unlock()
		if gotPosts != 1 {
			t.Fatalf("retry without reconcile must not call POST /v1/vms again, got postCount=%d", gotPosts)
		}
	})
}
