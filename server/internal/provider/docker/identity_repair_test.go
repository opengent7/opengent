package docker

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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

type identityMock struct {
	state                             atomic.Value
	writes, checks                    atomic.Int32
	changeStart, failWrite, loseReply bool
	create                            bool
	started                           atomic.Bool
}

func (m *identityMock) provider(t *testing.T) *Provider {
	t.Helper()
	return testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case m.create && r.Method == "GET" && path == "/containers/og-ins_rep/json" && !m.started.Load():
			w.WriteHeader(http.StatusNotFound)
		case m.create && r.Method == "GET" && path == "/networks/og-tnt_1":
			_, _ = io.WriteString(w, `{"Id":"net","Name":"og-tnt_1"}`)
		case m.create && r.Method == "GET" && strings.HasPrefix(path, "/images/"):
			_, _ = io.WriteString(w, `{"Id":"image"}`)
		case m.create && r.Method == "POST" && path == "/containers/create":
			var cfg struct {
				Env        []string
				HostConfig struct{ Tmpfs map[string]string }
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || strings.Contains(string(body), "test-input") || json.Unmarshal(body, &cfg) != nil || !slices.Contains(cfg.Env, envTunnelTokenDelivery+"=file") || !slices.Contains(cfg.Env, "PRESERVED=1") || !strings.Contains(cfg.HostConfig.Tmpfs["/var/lib/opengent-runtime"], "uid=10002,gid=10002,mode=0700") {
				t.Error("invalid file delivery configuration")
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"Id":"c1"}`)
		case m.create && r.Method == "POST" && path == "/containers/c1/start":
			m.started.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "GET" && (path == "/containers/og-ins_rep/json" || path == "/containers/c1/json"):
			started := "start1"
			if m.changeStart && m.checks.Load() > 0 {
				started = "start2"
			}
			_, _ = fmt.Fprintf(w, `{"Id":"c1","Name":"/og-ins_rep","Image":"sha256:123","State":{"Running":true,"Status":"running","StartedAt":%q},"Config":{"Image":"image:1","Labels":{"opengent.managed":"true","opengent.tenant_id":"tnt_1","opengent.instance_id":"ins_rep","opengent.spec_hash":"stale"}},"HostConfig":{"Tmpfs":{"/var/lib/opengent-runtime":"rw"}}}`, started)
		case r.Method == "GET" && path == "/containers/json":
			_, _ = io.WriteString(w, `[{"Id":"c1","State":"running","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_rep","opengent.tenant_id":"tnt_1"}}]`)
		case r.Method == "GET" && strings.HasPrefix(path, "/volumes/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": strings.TrimPrefix(path, "/volumes/"), "Driver": "local", "Scope": "local", "Labels": map[string]string{LabelManaged: "true", LabelInstance: "ins_rep", LabelTenant: "tnt_1"}})
		case r.Method == "POST" && path == "/containers/c1/exec":
			var req struct {
				User                                       string
				Cmd, Env                                   []string
				AttachStdin, AttachStdout, Tty, Privileged bool
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.User != "10002:10002" || len(req.Cmd) != 2 || req.Cmd[0] != runtimeIdentityHelper || len(req.Env) > 0 || !req.AttachStdout || req.Privileged || req.Tty || req.AttachStdin != (req.Cmd[1] == "write") {
				t.Error("unsafe exec options")
				w.WriteHeader(400)
				return
			}
			_, _ = fmt.Fprintf(w, `{"Id":%q}`, req.Cmd[1])
		case r.Method == "POST" && (path == "/exec/status/start" || path == "/exec/write/start"):
			_, _ = io.Copy(io.Discard, r.Body)
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			_ = rw.Flush()
			state := m.state.Load().(string)
			if path == "/exec/write/start" {
				frame, err := io.ReadAll(io.LimitReader(rw, 1024))
				if err != nil || len(frame) < 4 || int(binary.BigEndian.Uint32(frame)) != len(frame)-4 || string(frame[4:]) != "test-input" {
					t.Error("unexpected bootstrap frame")
					return
				}
				m.writes.Add(1)
				state = "written"
				if m.failWrite {
					state = "test-input"
				}
				if m.loseReply {
					m.state.Store("valid")
					return
				}
			} else if m.checks.Add(1) == 1 && state == "unready" {
				m.state.Store("missing")
			}
			state += "\n"
			var hdr [8]byte
			hdr[0] = 1
			binary.BigEndian.PutUint32(hdr[4:], uint32(len(state))) //nolint:gosec // fixed fixture
			_, _ = conn.Write(hdr[:])
			_, _ = io.WriteString(conn, state)
		case r.Method == "GET" && (path == "/exec/status/json" || path == "/exec/write/json"):
			exit := 0
			if m.failWrite && path == "/exec/write/json" {
				exit = 1
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ID": strings.Split(path, "/")[2], "ContainerID": "c1", "Running": false, "ExitCode": exit})
		default:
			t.Errorf("unexpected Docker request %s %s", r.Method, path)
			w.WriteHeader(400)
		}
	}), Options{})
}

func TestInPlaceIdentityRepairZeroRemoveAndDeliverToken(t *testing.T) {
	for _, tc := range []struct {
		name, state         string
		changed, fail, lose bool
		writes              int32
		want                error
	}{
		{"delayed mount", "unready", false, false, false, 1, nil},
		{"valid certificate", "valid", false, false, false, 0, nil},
		{"container restarted", "missing", true, false, false, 0, errIdentityChanged},
		{"helper refused", "missing", false, true, false, 1, errIdentityRefused},
		{"lost feedback reconciles before retry", "missing", false, false, true, 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &identityMock{changeStart: tc.changed, failWrite: tc.fail, loseReply: tc.lose}
			m.state.Store(tc.state)
			p := m.provider(t)
			spec := Spec{InstanceID: "ins_rep", TenantID: "tnt_1", Image: "image:1", InPlaceIdentityRepair: true, Env: map[string]string{envTunnelToken: "test-input"}}
			id, err := p.EnsureWithID(t.Context(), spec)
			if !errors.Is(err, tc.want) || (err != nil && strings.Contains(err.Error(), "test-input")) || (err == nil && id != "c1") || m.writes.Load() != tc.writes {
				t.Fatalf("id=%q writes=%d error mismatch=%t", id, m.writes.Load(), !errors.Is(err, tc.want))
			}
			if tc.lose && m.checks.Load() != 2 {
				t.Fatal("uncertain write was not reconciled")
			}
		})
	}
}

func TestListAndStatusNeedsTokenParity(t *testing.T) {
	m := &identityMock{}
	p := m.provider(t)
	for _, tc := range []struct{ state, detail string }{{"missing", DetailIdentityMissing}, {"valid", "running"}, {"pending", "running"}, {"ready", "running"}} {
		m.state.Store(tc.state)
		st, err := p.Status(t.Context(), "ins_rep")
		if err != nil || st.Detail != tc.detail || st.State != StateRunning {
			t.Fatalf("status=%+v err=%v", st, err)
		}
		list, err := p.List(t.Context())
		if err != nil || len(list) != 1 || list[0].Detail != tc.detail || list[0].State != StateRunning {
			t.Fatalf("list=%+v err=%v", list, err)
		}
	}
}

func TestIdentityWaitBoundedAndSanitized(t *testing.T) {
	m := &identityMock{}
	m.state.Store("invalid-output")
	p := m.provider(t)
	p.identityWaitTimeout = 100 * time.Millisecond
	spec := Spec{InstanceID: "ins_rep", TenantID: "tnt_1", Image: "image:1", InPlaceIdentityRepair: true, BootstrapToken: "test-input"}
	if _, err := p.EnsureWithID(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "timed out") || strings.Contains(err.Error(), "test-input") {
		t.Fatal("expected sanitized timeout")
	}
	spec.Image = "another"
	if _, err := p.EnsureWithID(t.Context(), spec); !errors.Is(err, errIdentityChanged) {
		t.Fatal("image mismatch allowed")
	}
	if m.writes.Load() != 0 {
		t.Fatal("untrusted target received credential")
	}
}

func TestEnsureStripsTunnelTokenFromEnvAndDeliversViaExec(t *testing.T) {
	m := &identityMock{create: true}
	m.state.Store("unready")
	p := m.provider(t)
	spec := Spec{InstanceID: "ins_rep", TenantID: "tnt_1", Image: "image:1", Env: map[string]string{envTunnelToken: "test-input", "PRESERVED": "1"}}
	id, err := p.EnsureWithID(t.Context(), spec)
	if err != nil || id != "c1" || !m.started.Load() || m.writes.Load() != 1 || m.checks.Load() != 2 {
		t.Fatalf("unexpected startup result id=%q err=%v", id, err)
	}
}

func TestDockerIdentityEnvironmentBinding(t *testing.T) {
	if !identityEnvironmentMatches([]string{"OPENGENT_INSTANCE_ID=ins_test", "OPENGENT_IDENTITY_DIR=" + runtimeIdentityDir, envTunnelTokenDelivery + "=file"}, "ins_test") {
		t.Fatal("expected canonical environment")
	}
	for _, kv := range []string{"OPENGENT_INSTANCE_ID=ins_foreign", "OPENGENT_IDENTITY_DIR=/workspace", "OPENGENT_RUNTIME_UID=0", "OPENGENT_RUNTIME_GID=10001", envTunnelToken + "=invalid", envTunnelTokenDelivery + "=env"} {
		if identityEnvironmentMatches([]string{kv}, "ins_test") {
			t.Fatal("unsafe identity environment accepted")
		}
	}
}
