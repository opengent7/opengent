package docker

import (
	"archive/tar"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
)

func encodePathStatHeader(t *testing.T, st container.PathStat) string {
	t.Helper()
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestSpecHashExcludesTransientCredentialsAndRepairFlag(t *testing.T) {
	base := Spec{
		InstanceID:     "ins_hash",
		TenantID:       "tnt_1",
		Image:          "reg/runtime:v1",
		CPUMillis:      1000,
		MemoryBytes:    1 << 30,
		SandboxRuntime: "runsc",
		Env:            map[string]string{"OPENGENT_INSTANCE_ID": "ins_hash", "OPENGENT_TUNNEL_TOKEN": "tok-1"},
		RegistryToken:  "reg-jwt-1",
		BootstrapToken: "bs-1",
	}
	changedTransient := base
	changedTransient.RegistryToken = "reg-jwt-2"
	changedTransient.BootstrapToken = "bs-2"
	changedTransient.InPlaceIdentityRepair = true
	changedTransient.Env = map[string]string{"OPENGENT_INSTANCE_ID": "ins_hash", "OPENGENT_TUNNEL_TOKEN": "tok-2"}

	if specHash(base) != specHash(changedTransient) {
		t.Fatalf("specHash changed on transient fields: %s vs %s", specHash(base), specHash(changedTransient))
	}

	changedReal := base
	changedReal.Image = "reg/runtime:v2"
	if specHash(base) == specHash(changedReal) {
		t.Fatal("specHash must change when Image changes")
	}
}

func TestEnsureStripsTunnelTokenFromEnvAndDeliversViaTarFile(t *testing.T) {
	var (
		mu             sync.Mutex
		createdEnv     []string
		identityChecks int
		deliveredToken string
		deliveredMode  int64
		deliveredUID   int
		deliveredGID   int
	)
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && path == "/networks/og-tnt_1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Name":"og-tnt_1","IPAM":{"Config":[]}}`))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/volumes/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Name":"vol"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/images/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"sha256:img"}`))
		case r.Method == http.MethodGet && path == "/containers/og-ins_file/json":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		case r.Method == http.MethodGet && path == "/containers/cid_new/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"cid_new","State":{"Running":true,"Status":"running"}}`))
		case r.Method == http.MethodPost && path == "/containers/create":
			var body struct {
				Env []string `json:"Env"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			createdEnv = body.Env
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"cid_new"}`))
		case r.Method == http.MethodPost && path == "/containers/cid_new/start":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodHead && path == "/containers/cid_new/archive":
			qPath := r.URL.Query().Get("path")
			switch qPath {
			case runtimeIdentityDir:
				identityChecks++
				if identityChecks < 2 {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("X-Docker-Container-Path-Stat", encodePathStatHeader(t, container.PathStat{Name: "identity", Mode: os.ModeDir | 0o700}))
				w.WriteHeader(http.StatusOK)
			case runtimeIdentityNeeds, runtimeIdentityCert:
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == http.MethodPut && path == "/containers/cid_new/archive":
			if r.URL.Query().Get("path") != runtimeIdentityDir {
				t.Errorf("unexpected copy path %q", r.URL.Query().Get("path"))
			}
			tr := tar.NewReader(r.Body)
			hdr, err := tr.Next()
			if err != nil {
				t.Errorf("read tar header: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			data, _ := io.ReadAll(tr)
			deliveredToken = string(data)
			deliveredMode = hdr.Mode
			deliveredUID = hdr.Uid
			deliveredGID = hdr.Gid
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})
	p.identityWaitInitial = 5 * time.Millisecond
	p.identityWaitMax = 10 * time.Millisecond
	p.identityWaitTimeout = time.Second

	cid, err := p.EnsureWithID(t.Context(), Spec{
		InstanceID: "ins_file",
		TenantID:   "tnt_1",
		Image:      "reg/runtime:v1",
		Env:        map[string]string{"OPENGENT_TUNNEL_TOKEN": "secret-tok-1", "KEEP": "1"},
	})
	if err != nil {
		t.Fatalf("EnsureWithID: %v", err)
	}
	if cid != "cid_new" {
		t.Fatalf("cid = %q", cid)
	}
	for _, kv := range createdEnv {
		if strings.HasPrefix(kv, "OPENGENT_TUNNEL_TOKEN=") {
			t.Fatalf("OPENGENT_TUNNEL_TOKEN leaked into ContainerCreate.Config.Env: %v", createdEnv)
		}
	}
	foundDelivery := false
	for _, kv := range createdEnv {
		if kv == "OPENGENT_TUNNEL_TOKEN_DELIVERY=file" {
			foundDelivery = true
		}
	}
	if !foundDelivery {
		t.Fatalf("missing OPENGENT_TUNNEL_TOKEN_DELIVERY=file in %v", createdEnv)
	}
	if deliveredToken != "secret-tok-1" || deliveredMode != 0o600 || deliveredUID != 10002 || deliveredGID != 10002 {
		t.Fatalf("delivered token=%q mode=%#o uid=%d gid=%d", deliveredToken, deliveredMode, deliveredUID, deliveredGID)
	}
}

func TestInPlaceIdentityRepairZeroRemoveAndDeliverToken(t *testing.T) {
	var (
		mu          sync.Mutex
		delivered   string
		forbiddenOp string
	)
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && path == "/containers/og-ins_rep/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"Id":"cid_existing",
				"State":{"Running":true,"Status":"running"},
				"Config":{"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_rep","opengent.tenant_id":"tnt_1","opengent.spec_hash":"stale-different"}}
			}`))
		case r.Method == http.MethodHead && path == "/containers/cid_existing/archive":
			switch r.URL.Query().Get("path") {
			case runtimeIdentityDir:
				w.Header().Set("X-Docker-Container-Path-Stat", encodePathStatHeader(t, container.PathStat{Name: "identity", Mode: os.ModeDir | 0o700}))
				w.WriteHeader(http.StatusOK)
			case runtimeIdentityNeeds:
				w.Header().Set("X-Docker-Container-Path-Stat", encodePathStatHeader(t, container.PathStat{Name: ".needs-token", Mode: 0o600}))
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == http.MethodPut && path == "/containers/cid_existing/archive":
			tr := tar.NewReader(r.Body)
			_, _ = tr.Next()
			b, _ := io.ReadAll(tr)
			delivered = string(b)
			w.WriteHeader(http.StatusOK)
		default:
			forbiddenOp = r.Method + " " + path
			w.WriteHeader(http.StatusInternalServerError)
		}
	}), Options{})

	cid, err := p.EnsureWithID(t.Context(), Spec{
		InstanceID:            "ins_rep",
		TenantID:              "tnt_1",
		Image:                 "different-image-ignored",
		InPlaceIdentityRepair: true,
		Env:                   map[string]string{"OPENGENT_TUNNEL_TOKEN": "repair-tok"},
	})
	if err != nil {
		t.Fatalf("in-place repair EnsureWithID: %v", err)
	}
	if forbiddenOp != "" {
		t.Fatalf("in-place repair called forbidden Docker API: %s", forbiddenOp)
	}
	if cid != "cid_existing" {
		t.Fatalf("cid = %q, want cid_existing", cid)
	}
	if delivered != "repair-tok" {
		t.Fatalf("delivered = %q, want repair-tok", delivered)
	}
}

func TestListAndStatusNeedsTokenParity(t *testing.T) {
	needsTokenPresent := true
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"Id":"c1","State":"running","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_1"}}]`))
		case r.Method == http.MethodGet && path == "/containers/og-ins_1/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"c1","State":{"Running":true,"Status":"running"}}`))
		case r.Method == http.MethodHead && path == "/containers/c1/archive":
			if needsTokenPresent && r.URL.Query().Get("path") == runtimeIdentityNeeds {
				w.Header().Set("X-Docker-Container-Path-Stat", encodePathStatHeader(t, container.PathStat{Name: ".needs-token", Mode: 0o600}))
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})

	st, err := p.Status(t.Context(), "ins_1")
	if err != nil || st.State != StateRunning || st.Detail != DetailIdentityMissing {
		t.Fatalf("Status with .needs-token = %+v, err=%v", st, err)
	}
	list, err := p.List(t.Context())
	if err != nil || len(list) != 1 || list[0].State != StateRunning || list[0].Detail != DetailIdentityMissing {
		t.Fatalf("List with .needs-token = %+v, err=%v", list, err)
	}

	needsTokenPresent = false
	st2, err := p.Status(t.Context(), "ins_1")
	if err != nil || st2.State != StateRunning || st2.Detail != "running" {
		t.Fatalf("Status without .needs-token = %+v, err=%v", st2, err)
	}
	list2, err := p.List(t.Context())
	if err != nil || len(list2) != 1 || list2[0].State != StateRunning || list2[0].Detail != "running" {
		t.Fatalf("List without .needs-token = %+v, err=%v", list2, err)
	}
}

func TestDeleteVerifiesContainerAndBothVolumesAbsent(t *testing.T) {
	homeStillExists := false
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		switch {
		case r.Method == http.MethodDelete && (path == "/containers/og-ins_del" || path == "/volumes/og-ins_del-home" || path == "/volumes/og-ins_del-workspace"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && path == "/containers/og-ins_del/json":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		case r.Method == http.MethodGet && path == "/volumes/og-ins_del-home":
			if homeStillExists {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"Name":"og-ins_del-home"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		case r.Method == http.MethodGet && path == "/volumes/og-ins_del-workspace":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})

	if err := p.Delete(t.Context(), "ins_del", false); err != nil {
		t.Fatalf("Delete when all gone: %v", err)
	}
	absent, err := p.VerifyStorageAbsent(t.Context(), "ins_del")
	if err != nil || !absent {
		t.Fatalf("VerifyStorageAbsent = (%v, %v), want (true, nil)", absent, err)
	}

	homeStillExists = true
	if err := p.Delete(t.Context(), "ins_del", false); err == nil {
		t.Fatal("Delete must fail when home volume remains present")
	}
	absent, err = p.VerifyStorageAbsent(t.Context(), "ins_del")
	if err != nil || absent {
		t.Fatalf("VerifyStorageAbsent with lingering home volume = (%v, %v), want (false, nil)", absent, err)
	}
}

func TestDeliverBootstrapTokenErrorAndSkipBoundaries(t *testing.T) {
	t.Run("skips CopyToContainer when instance.pem exists and .needs-token is absent", func(t *testing.T) {
		copied := false
		p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/v1.52")
			switch {
			case r.Method == http.MethodHead && path == "/containers/c1/archive":
				switch r.URL.Query().Get("path") {
				case runtimeIdentityDir:
					w.Header().Set("X-Docker-Container-Path-Stat", encodePathStatHeader(t, container.PathStat{Name: "identity", Mode: os.ModeDir | 0o700}))
					w.WriteHeader(http.StatusOK)
				case runtimeIdentityCert:
					w.Header().Set("X-Docker-Container-Path-Stat", encodePathStatHeader(t, container.PathStat{Name: "instance.pem", Mode: 0o600}))
					w.WriteHeader(http.StatusOK)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			case r.Method == http.MethodPut:
				copied = true
				w.WriteHeader(http.StatusOK)
			}
		}), Options{})
		if err := p.deliverBootstrapTokenIfNeeded(t.Context(), "c1", "tok-skip"); err != nil {
			t.Fatalf("deliverBootstrapTokenIfNeeded: %v", err)
		}
		if copied {
			t.Fatal("CopyToContainer must be skipped when cert exists and .needs-token is absent")
		}
	})

	t.Run("returns retryable error on wait timeout, container stop, and copy failure without leaking token", func(t *testing.T) {
		pTimeout := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/v1.52")
			if r.Method == http.MethodGet && path == "/containers/c1/json" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"Id":"c1","State":{"Running":true,"Status":"running"}}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}), Options{})
		pTimeout.identityWaitInitial = 5 * time.Millisecond
		pTimeout.identityWaitMax = 10 * time.Millisecond
		pTimeout.identityWaitTimeout = 30 * time.Millisecond
		err := pTimeout.deliverBootstrapTokenIfNeeded(t.Context(), "c1", "super-secret-token")
		if err == nil || !strings.Contains(err.Error(), "timed out") || strings.Contains(err.Error(), "super-secret-token") {
			t.Fatalf("timeout error = %v", err)
		}

		pStopped := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/v1.52")
			if r.Method == http.MethodGet && path == "/containers/c1/json" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"Id":"c1","State":{"Running":false,"Status":"exited"}}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}), Options{})
		err = pStopped.deliverBootstrapTokenIfNeeded(t.Context(), "c1", "super-secret-token")
		if err == nil || !strings.Contains(err.Error(), "stopped") || strings.Contains(err.Error(), "super-secret-token") {
			t.Fatalf("stopped error = %v", err)
		}

		pCopyFail := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/v1.52")
			switch {
			case r.Method == http.MethodHead && path == "/containers/c1/archive" && r.URL.Query().Get("path") == runtimeIdentityDir:
				w.Header().Set("X-Docker-Container-Path-Stat", encodePathStatHeader(t, container.PathStat{Name: "identity", Mode: os.ModeDir | 0o700}))
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodHead:
				w.WriteHeader(http.StatusNotFound)
			case r.Method == http.MethodPut:
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"disk full"}`))
			}
		}), Options{})
		err = pCopyFail.deliverBootstrapTokenIfNeeded(t.Context(), "c1", "super-secret-token")
		if err == nil || strings.Contains(err.Error(), "super-secret-token") {
			t.Fatalf("copy fail error = %v", err)
		}
	})
}
