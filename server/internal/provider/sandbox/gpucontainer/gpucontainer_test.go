package gpucontainer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/restclient"
)

type containerWire = restclient.Resource

func validTmpfsAttestation() TmpfsVerificationResponse {
	return TmpfsVerificationResponse{
		Mounts: []MountAttestation{
			{Path: oginit.RuntimeStateDir, FSType: "tmpfs", UID: 10002, GID: 10002, Mode: 0o700, SizeBytes: 16 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
			{Path: oginit.SecretsDir, FSType: "tmpfs", UID: 10001, GID: 10001, Mode: 0o700, SizeBytes: 8 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
			{Path: oginit.T3EphemeralDir, FSType: "tmpfs", UID: 10001, GID: 10001, Mode: 0o700, SizeBytes: 4 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
			{Path: oginit.DefaultControlDir, FSType: "ext4", UID: 0, GID: 0, Mode: 0o700, SizeBytes: 1 << 30, Flags: []string{"rw"}},
		},
	}
}

func TestValidateTmpfsVerificationMatrix(t *testing.T) {
	t.Parallel()

	if err := ValidateTmpfsVerification(validTmpfsAttestation()); err != nil {
		t.Fatalf("valid attestation failed: %v", err)
	}

	mutate := func(fn func(*TmpfsVerificationResponse)) TmpfsVerificationResponse {
		base := validTmpfsAttestation()
		for i := range base.Mounts {
			base.Mounts[i].Flags = slices.Clone(base.Mounts[i].Flags)
		}
		fn(&base)
		return base
	}

	cases := []struct {
		name string
		resp TmpfsVerificationResponse
	}{
		{"empty mounts", TmpfsVerificationResponse{}},
		{"missing secrets mount", mutate(func(r *TmpfsVerificationResponse) { r.Mounts = append(r.Mounts[:1], r.Mounts[2:]...) })},
		{"missing control dir", mutate(func(r *TmpfsVerificationResponse) { r.Mounts = r.Mounts[:3] })},
		{"duplicate path", mutate(func(r *TmpfsVerificationResponse) { r.Mounts = append(r.Mounts, r.Mounts[0]) })},
		{"runtime not tmpfs", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[0].FSType = "overlay" })},
		{"size zero", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[0].SizeBytes = 0 })},
		{"size exceeds 16MiB", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[0].SizeBytes = MaxTmpfsSizeBytes + 1 })},
		{"missing noexec", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[1].Flags = []string{"rw", "nosuid", "nodev"} })},
		{"missing nosuid", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[1].Flags = []string{"rw", "nodev", "noexec"} })},
		{"missing nodev", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[1].Flags = []string{"rw", "nosuid", "noexec"} })},
		{"missing rw", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[1].Flags = []string{"ro", "nosuid", "nodev", "noexec"} })},
		{"conflicting ro flag", mutate(func(r *TmpfsVerificationResponse) {
			r.Mounts[0].Flags = []string{"rw", "ro", "nosuid", "nodev", "noexec"}
		})},
		{"conflicting exec flag", mutate(func(r *TmpfsVerificationResponse) {
			r.Mounts[0].Flags = []string{"rw", "nosuid", "nodev", "noexec", "exec"}
		})},
		{"conflicting suid flag", mutate(func(r *TmpfsVerificationResponse) {
			r.Mounts[1].Flags = []string{"rw", "nosuid", "nodev", "noexec", "suid"}
		})},
		{"conflicting dev flag", mutate(func(r *TmpfsVerificationResponse) {
			r.Mounts[2].Flags = []string{"rw", "nosuid", "nodev", "noexec", "dev"}
		})},
		{"setgid mode rejected", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[0].Mode = 0o2700 })},
		{"wrong uid", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[0].UID = 10001 })},
		{"wrong gid", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[2].GID = 0 })},
		{"wrong mode", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[0].Mode = 0o755 })},
		{"symlink rejected", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[0].Symlink = true })},
		{"submount rejected", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[1].HasSubmount = true })},
		{"control dir on tmpfs rejected", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[3].FSType = "tmpfs" })},
		{"control dir non-root rejected", mutate(func(r *TmpfsVerificationResponse) { r.Mounts[3].UID = 10001 })},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateTmpfsVerification(tc.resp); !errors.Is(err, ErrTmpfsMountVerificationFailed) {
				t.Fatalf("ValidateTmpfsVerification(%s) = %v, want ErrTmpfsMountVerificationFailed", tc.name, err)
			}
		})
	}
}

func TestBothGPUContainerDriversLifecycleTmpfsAndContracts(t *testing.T) {
	t.Parallel()

	var (
		mu              sync.Mutex
		containers      = map[string]string{}
		byHandle        = map[string]string{}
		deliveredTokens = map[string]string{}
		lastPayload     = map[string]createContainerPayload{}
		tmpfsResp       = validTmpfsAttestation()
		forceRedirect   bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-gpu-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("invalid key sk-gpu-secret upstream-gpu-leak"))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if forceRedirect {
			w.Header().Set("Location", "/other")
			w.WriteHeader(http.StatusFound)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers":
			var req createContainerPayload
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			handle := req.Driver + "_" + req.Name
			containers[req.Name] = "running"
			byHandle[handle] = req.Name
			lastPayload[req.Driver] = req
			_ = json.NewEncoder(w).Encode(containerWire{ID: handle, State: "running"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/verify-tmpfs"):
			_ = json.NewEncoder(w).Encode(tmpfsResp)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/bootstrap-token"):
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/containers/"), "/bootstrap-token")
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			deliveredTokens[key] = body["content"]
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/containers/"), "/start")
			name := key
			if mapped, ok := byHandle[key]; ok {
				name = mapped
			}
			if _, ok := containers[name]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			containers[name] = "running"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/containers/"), "/stop")
			name := key
			if mapped, ok := byHandle[key]; ok {
				name = mapped
			}
			if _, ok := containers[name]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			containers[name] = "stopped"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/containers/"):
			key := strings.TrimPrefix(r.URL.Path, "/v1/containers/")
			name := key
			handle := ""
			if mapped, ok := byHandle[key]; ok {
				name = mapped
				handle = key
			} else {
				for h, n := range byHandle {
					if n == key {
						handle = h
						break
					}
				}
			}
			st, ok := containers[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if handle == "" {
				handle = name
			}
			_ = json.NewEncoder(w).Encode(containerWire{ID: handle, State: st})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/containers/"):
			key := strings.TrimPrefix(r.URL.Path, "/v1/containers/")
			name := key
			if mapped, ok := byHandle[key]; ok {
				name = mapped
				delete(byHandle, key)
			}
			delete(containers, name)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	regs := Registrations(srv.Client())
	if len(regs) != 2 {
		t.Fatalf("gpucontainer registration count = %d, want 2", len(regs))
	}
	registry, err := sandbox.NewRegistry(regs)
	if err != nil {
		t.Fatalf("NewRegistry(gpucontainer 2): %v", err)
	}

	for _, reg := range regs {
		name := reg.Descriptor.Driver
		entry, ok := domain.LookupDriverCatalogEntry(name)
		if !ok || entry.RuntimeTrack != domain.RuntimeTrack1 || entry.IsBYOCVM {
			t.Fatalf("unexpected catalog entry for %s: %+v", name, entry)
		}
		drv := reg.Driver.(*Driver)

		t.Run(name, func(t *testing.T) {
			tgt := sandbox.Target{
				ID:           "tgt_" + name,
				TenantID:     "tnt_1",
				Driver:       name,
				Hosting:      domain.SandboxSaaS,
				Endpoint:     srv.URL,
				APIKey:       "sk-gpu-secret",
				Options:      map[string]string{OptionRegion: "us-west"},
				ExtraOptions: map[string]string{OptionGPUType: "rtx4090", OptionVolumeID: "vol_gpu_1"},
			}
			if chk := drv.Check(context.Background(), tgt); !chk.OK() {
				t.Fatalf("Check(%s): %+v", name, chk)
			}
			missingGPUTgt := tgt
			missingGPUTgt.ExtraOptions = nil
			if chk := drv.Check(context.Background(), missingGPUTgt); chk.OK() {
				t.Fatalf("Check(%s) without required gpu_type must fail", name)
			}

			inst := provider.Instance{ID: "ins_" + name, TenantID: "tnt_1", TargetID: tgt.ID}
			if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{Instance: inst, AllowCreateData: false}); !errors.Is(err, ErrContainerMissing) {
				t.Fatalf("Ensure(%s) AllowCreateData=false = %v, want ErrContainerMissing", name, err)
			}

			var createdHandle string
			if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
				Instance:        inst,
				Image:           "ghcr.io/opengent/rt:gpu",
				AllowCreateData: true,
				Env:             map[string]string{sandbox.TokenEnv: "ogi_strip_gpu"},
				OnCreatedHandle: func(h string) { createdHandle = h },
			}); err != nil {
				t.Fatalf("Ensure(%s) create: %v", name, err)
			}
			if createdHandle != name+"_"+inst.ID {
				t.Fatalf("handle = %q, want %s_%s", createdHandle, name, inst.ID)
			}
			mu.Lock()
			sent := lastPayload[name]
			mu.Unlock()
			if _, leaked := sent.Env[sandbox.TokenEnv]; leaked {
				t.Fatalf("%s leaked bootstrap token into Ensure env", name)
			}
			if len(sent.TmpfsMounts) != 3 || !slices.Contains(sent.PersistentVolumes, oginit.DefaultControlDir) {
				t.Fatalf("%s missing required tmpfs or control volume specs: %+v", name, sent)
			}
			if !sent.NetworkPolicy.DefaultDeny || len(sent.NetworkPolicy.BlockedCIDRs) < 10 {
				t.Fatalf("%s missing default-deny network policy: %+v", name, sent.NetworkPolicy)
			}

			tok := "ogi_gpu_tok_" + name
			if err := drv.DeliverToken(context.Background(), tgt, inst, tok); err != nil {
				t.Fatalf("DeliverToken(%s): %v", name, err)
			}
			mu.Lock()
			gotTok := deliveredTokens[createdHandle]
			mu.Unlock()
			if gotTok != tok {
				t.Fatalf("delivered token for handle %s = %q, want %q", createdHandle, gotTok, tok)
			}

			if err := drv.Stop(context.Background(), tgt, provider.StopRequest{Instance: inst, ProviderHandle: createdHandle, AttemptID: "op_gpu.1", FenceSeq: 1}); err != nil {
				t.Fatalf("Stop(%s): %v", name, err)
			}
			stopped, known, err := drv.IsStopped(context.Background(), tgt, inst)
			if err != nil || !known || !stopped {
				t.Fatalf("IsStopped(%s) = (%v, %v, %v)", name, stopped, known, err)
			}
			if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
				Instance:               inst,
				ExpectedProviderHandle: createdHandle,
				AllowCreateData:        false,
			}); err != nil {
				t.Fatalf("wake(%s): %v", name, err)
			}

			if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: createdHandle}); err != nil {
				t.Fatalf("Delete(%s): %v", name, err)
			}
			absent, err := drv.VerifyEphemeralAbsent(context.Background(), tgt, inst, createdHandle)
			if err != nil || !absent {
				t.Fatalf("VerifyEphemeralAbsent(%s) = (%v, %v)", name, absent, err)
			}
		})
	}

	vastReg, _ := registry.Lookup(domain.GPUDriverVastAI)
	vastDrv := vastReg.Driver.(*Driver)
	vastTgt := sandbox.Target{
		ID: "tgt_vast", TenantID: "tnt_1", Driver: domain.GPUDriverVastAI, Hosting: domain.SandboxSaaS,
		Endpoint: srv.URL, APIKey: "sk-gpu-secret", ExtraOptions: map[string]string{OptionGPUType: "a100_80gb"},
	}
	vastInst := provider.Instance{ID: "ins_bad_tmpfs", TenantID: "tnt_1", TargetID: vastTgt.ID}

	mu.Lock()
	badTmpfs := validTmpfsAttestation()
	badTmpfs.Mounts[0].FSType = "ext4"
	tmpfsResp = badTmpfs
	mu.Unlock()

	if err := vastDrv.Ensure(context.Background(), vastTgt, provider.EnsureRequest{Instance: vastInst, AllowCreateData: true}); !errors.Is(err, ErrTmpfsMountVerificationFailed) {
		t.Fatalf("Ensure with non-tmpfs runtime dir = %v, want ErrTmpfsMountVerificationFailed", err)
	}
	if err := vastDrv.DeliverToken(context.Background(), vastTgt, vastInst, "ogi_never_deliver_bad_tmpfs"); !errors.Is(err, ErrTmpfsMountVerificationFailed) {
		t.Fatalf("DeliverToken with non-tmpfs runtime dir = %v, want ErrTmpfsMountVerificationFailed", err)
	}
	mu.Lock()
	vastHandle := domain.GPUDriverVastAI + "_" + vastInst.ID
	if _, sent := deliveredTokens[vastHandle]; sent {
		t.Fatalf("DeliverToken sent token to handle %q despite failed tmpfs verification", vastHandle)
	}
	if _, sent := deliveredTokens[vastInst.ID]; sent {
		t.Fatal("DeliverToken sent token despite failed tmpfs verification")
	}
	tmpfsResp = validTmpfsAttestation()
	forceRedirect = true
	mu.Unlock()

	if err := vastDrv.Ensure(context.Background(), vastTgt, provider.EnsureRequest{Instance: vastInst}); err == nil {
		t.Fatal("expected redirect rejected")
	}
	mu.Lock()
	forceRedirect = false
	mu.Unlock()

	badKeyTgt := vastTgt
	badKeyTgt.APIKey = "sk-bad-gpu"
	if err := vastDrv.Ensure(context.Background(), badKeyTgt, provider.EnsureRequest{Instance: vastInst}); err == nil || strings.Contains(err.Error(), "upstream-gpu-leak") || strings.Contains(err.Error(), "sk-bad-gpu") {
		t.Fatalf("expected redacted metadata-only error, got %v", err)
	}

	prodProfile, _ := LookupProfile(domain.GPUDriverRunPod)
	prodRP := NewDriverWithOptions(prodProfile, srv.Client(), Options{Production: true})
	if err := prodRP.Ensure(context.Background(), vastTgt, provider.EnsureRequest{Instance: vastInst}); !errors.Is(err, domain.ErrDriverStageNotProductionReady) {
		t.Fatalf("production Stage 1 runpod err = %v, want ErrDriverStageNotProductionReady", err)
	}
	qRP := NewDriverWithOptions(prodProfile, srv.Client(), Options{
		Quarantine: func(context.Context) ([]string, error) {
			return []string{domain.GPUDriverRunPod}, nil
		},
	})
	if err := qRP.Ensure(context.Background(), vastTgt, provider.EnsureRequest{Instance: vastInst}); !errors.Is(err, domain.ErrDriverQuarantined) {
		t.Fatalf("quarantined runpod err = %v, want ErrDriverQuarantined", err)
	}
}

type gpuRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn gpuRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestGPUContainerDefaultEndpointsAndHandleBoundEnsureWithToken(t *testing.T) {
	t.Parallel()

	wantDefaults := map[string]string{
		domain.GPUDriverVastAI: "https://console.vast.ai/v1/health",
		domain.GPUDriverRunPod: "https://rest.runpod.io/v1/health",
	}
	for _, p := range Profiles() {
		var seenURL string
		hc := &http.Client{Transport: gpuRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			seenURL = req.URL.String()
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
		})}
		drv := NewDriver(p, hc)
		tgt := sandbox.Target{
			ID:           "tgt_def_" + p.Descriptor.Driver,
			TenantID:     "tnt_1",
			Driver:       p.Descriptor.Driver,
			Hosting:      domain.SandboxSaaS,
			APIKey:       "sk-def",
			ExtraOptions: map[string]string{OptionGPUType: "rtx4090"},
		}
		if chk := drv.Check(context.Background(), tgt); !chk.OK() {
			t.Fatalf("Check(%s) default endpoint: %+v", p.Descriptor.Driver, chk)
		}
		if seenURL != wantDefaults[p.Descriptor.Driver] || strings.Contains(seenURL, "/v1/v1/") {
			t.Fatalf("default URL for %s = %q, want %q", p.Descriptor.Driver, seenURL, wantDefaults[p.Descriptor.Driver])
		}
	}

	var (
		mu              sync.Mutex
		state           = "stopped"
		seenPaths       []string
		deliveredToken  string
		deliveredHandle string
	)
	const realHandle = "rp_real_handle_999"
	handleOnlySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/containers/"+realHandle:
			_ = json.NewEncoder(w).Encode(containerWire{ID: realHandle, State: state})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers/"+realHandle+"/start":
			state = "running"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers/"+realHandle+"/verify-tmpfs":
			_ = json.NewEncoder(w).Encode(validTmpfsAttestation())
		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers/"+realHandle+"/bootstrap-token":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			deliveredHandle = realHandle
			deliveredToken = body["content"]
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer handleOnlySrv.Close()

	rpProf, _ := LookupProfile(domain.GPUDriverRunPod)
	rpDrv := NewDriver(rpProf, handleOnlySrv.Client())
	tgt := sandbox.Target{
		ID: "tgt_rp", TenantID: "tnt_1", Driver: domain.GPUDriverRunPod, Hosting: domain.SandboxSaaS,
		Endpoint: handleOnlySrv.URL, APIKey: "sk-rp", ExtraOptions: map[string]string{OptionGPUType: "h100"},
	}
	inst := provider.Instance{ID: "ins_different_from_handle", TenantID: "tnt_1", TargetID: tgt.ID}

	if err := rpDrv.EnsureWithToken(context.Background(), tgt, provider.EnsureRequest{
		Instance:               inst,
		ExpectedProviderHandle: realHandle,
		AllowCreateData:        false,
	}, "ogi_handle_bound_token_12345"); err != nil {
		t.Fatalf("EnsureWithToken by handle: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if deliveredHandle != realHandle || deliveredToken != "ogi_handle_bound_token_12345" {
		t.Fatalf("delivered = (%q, %q), want (%q, %q)", deliveredHandle, deliveredToken, realHandle, "ogi_handle_bound_token_12345")
	}
	for _, p := range seenPaths {
		if strings.Contains(p, inst.ID) {
			t.Fatalf("handle-bound EnsureWithToken must not address alias instance ID, saw %q", p)
		}
	}

	t.Run("standalone DeliverToken and Ensure reject missing or mutated handles without alias fallback", func(t *testing.T) {
		var (
			fmu         sync.Mutex
			mode        string
			verifyHits  int
			deliverHits int
			startedOnce bool
		)
		strictSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmu.Lock()
			defer fmu.Unlock()
			switch {
			case strings.HasSuffix(r.URL.Path, "/verify-tmpfs"):
				verifyHits++
				_ = json.NewEncoder(w).Encode(validTmpfsAttestation())
			case strings.HasSuffix(r.URL.Path, "/bootstrap-token"):
				deliverHits++
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
				startedOnce = true
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/containers/"):
				switch mode {
				case "not_found":
					w.WriteHeader(http.StatusNotFound)
				case "empty_id":
					_ = json.NewEncoder(w).Encode(containerWire{ID: "", State: "running"})
				case "handle_mutated":
					if !startedOnce {
						_ = json.NewEncoder(w).Encode(containerWire{ID: "gpu_h1", State: "stopped"})
					} else {
						_ = json.NewEncoder(w).Encode(containerWire{ID: "gpu_h2_mutated", State: "running"})
					}
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer strictSrv.Close()

		strictDrv := NewDriver(rpProf, strictSrv.Client())
		strictTgt := sandbox.Target{
			ID: "tgt_strict", TenantID: "tnt_1", Driver: domain.GPUDriverRunPod, Hosting: domain.SandboxSaaS,
			Endpoint: strictSrv.URL, APIKey: "sk-strict", ExtraOptions: map[string]string{OptionGPUType: "h100"},
		}
		strictInst := provider.Instance{ID: "ins_strict_alias", TenantID: "tnt_1", TargetID: strictTgt.ID}

		fmu.Lock()
		mode = "not_found"
		fmu.Unlock()
		if err := strictDrv.DeliverToken(context.Background(), strictTgt, strictInst, "ogi_never_deliver_404"); !errors.Is(err, ErrContainerMissing) {
			t.Fatalf("DeliverToken on 404 discover = %v, want ErrContainerMissing", err)
		}

		fmu.Lock()
		mode = "empty_id"
		fmu.Unlock()
		if err := strictDrv.Ensure(context.Background(), strictTgt, provider.EnsureRequest{Instance: strictInst}); err == nil {
			t.Fatal("Ensure with empty container id must fail closed")
		}

		fmu.Lock()
		mode = "handle_mutated"
		startedOnce = false
		fmu.Unlock()
		if err := strictDrv.Ensure(context.Background(), strictTgt, provider.EnsureRequest{Instance: strictInst}); err == nil {
			t.Fatal("Ensure when handle mutates on start must fail closed even without OnCreatedHandle")
		}

		fmu.Lock()
		if verifyHits != 0 || deliverHits != 0 {
			t.Fatalf("zero tmpfs verify or token deliveries allowed on unconfirmed handle, got verify=%d deliver=%d", verifyHits, deliverHits)
		}
		fmu.Unlock()
	})

	t.Run("create invokes OnCreatedHandle immediately before failing tmpfs verify and never delivers token", func(t *testing.T) {
		var (
			cmu         sync.Mutex
			deliverHits int
		)
		const createdID = "gpu_created_before_tmpfs_fail"
		createFailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cmu.Lock()
			defer cmu.Unlock()
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/containers/ins_create_tmpfs_fail":
				w.WriteHeader(http.StatusNotFound)
			case r.Method == http.MethodPost && r.URL.Path == "/v1/containers":
				_ = json.NewEncoder(w).Encode(containerWire{ID: createdID, State: "running"})
			case r.Method == http.MethodPost && r.URL.Path == "/v1/containers/"+createdID+"/verify-tmpfs":
				bad := validTmpfsAttestation()
				bad.Mounts[0].FSType = "overlay"
				_ = json.NewEncoder(w).Encode(bad)
			case strings.HasSuffix(r.URL.Path, "/bootstrap-token"):
				deliverHits++
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer createFailSrv.Close()

		drv := NewDriver(rpProf, createFailSrv.Client())
		tgt := sandbox.Target{
			ID: "tgt_rp_create_fail", TenantID: "tnt_1", Driver: domain.GPUDriverRunPod, Hosting: domain.SandboxSaaS,
			Endpoint: createFailSrv.URL, APIKey: "sk-rp", ExtraOptions: map[string]string{OptionGPUType: "h100"},
		}
		inst := provider.Instance{ID: "ins_create_tmpfs_fail", TenantID: "tnt_1", TargetID: tgt.ID}

		var callbacks []string
		err := drv.EnsureWithToken(context.Background(), tgt, provider.EnsureRequest{
			Instance:        inst,
			Image:           "ghcr.io/opengent/rt:test",
			AllowCreateData: true,
			OnCreatedHandle: func(h string) { callbacks = append(callbacks, h) },
		}, "ogi_must_not_deliver_on_tmpfs_fail")
		if !errors.Is(err, ErrTmpfsMountVerificationFailed) {
			t.Fatalf("EnsureWithToken err = %v, want ErrTmpfsMountVerificationFailed", err)
		}
		if len(callbacks) != 1 || callbacks[0] != createdID {
			t.Fatalf("OnCreatedHandle callbacks = %v, want [%s]", callbacks, createdID)
		}
		cmu.Lock()
		gotDeliver := deliverHits
		cmu.Unlock()
		if gotDeliver != 0 {
			t.Fatalf("expected 0 token deliveries when tmpfs verification fails, got %d", gotDeliver)
		}
	})
}
