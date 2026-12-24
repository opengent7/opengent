package e2bwire

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

func TestPinScriptReplacesAndClearsStaleEntries(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, tc := range []struct {
		name     string
		initial  string
		args     []string
		keepPins bool
		want     string
	}{
		{
			name:    "adds pins while preserving existing hosts",
			initial: "127.0.0.1 localhost\n",
			args:    []string{"203.0.113.10 platform.example.com"},
			want:    "127.0.0.1 localhost\n203.0.113.10 platform.example.com # opengent-platform\n",
		},
		{
			name:    "replaces stale pins on IP rotation",
			initial: "127.0.0.1 localhost\n203.0.113.10 platform.example.com # opengent-platform\n198.51.100.1 old.example.com # opengent-platform\n",
			args:    []string{"203.0.113.20 platform.example.com"},
			want:    "127.0.0.1 localhost\n203.0.113.20 platform.example.com # opengent-platform\n",
		},
		{
			name:    "strips all stale pins when new pin list is empty",
			initial: "127.0.0.1 localhost\n203.0.113.10 platform.example.com # opengent-platform\n",
			args:    nil,
			want:    "127.0.0.1 localhost\n",
		},
		{
			name:    "strips stale pins when hosts file had only platform entries",
			initial: "203.0.113.10 platform.example.com # opengent-platform\n",
			args:    nil,
			want:    "",
		},
		{
			name:     "keep pins env preserves existing entries during resolver outage",
			initial:  "127.0.0.1 localhost\n203.0.113.10 platform.example.com # opengent-platform\n",
			args:     nil,
			keepPins: true,
			want:     "127.0.0.1 localhost\n203.0.113.10 platform.example.com # opengent-platform\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			hosts := filepath.Join(dir, "hosts")
			require.NoError(t, os.WriteFile(hosts, []byte(tc.initial), 0o600))
			script := strings.ReplaceAll(PinScript, "/etc/hosts", hosts)
			cmdArgs := append([]string{"-c", script, "og-start"}, tc.args...)
			cmd := exec.Command(sh, cmdArgs...) //nolint:gosec // controlled test script in temp dir
			if tc.keepPins {
				cmd.Env = append(os.Environ(), KeepPinsEnv+"=1")
			}
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			got, err := os.ReadFile(hosts) //nolint:gosec // temp file created in test
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got))
			_, err = os.Stat(hosts + ".opengent")
			assert.True(t, os.IsNotExist(err), "temp file must be removed")
		})
	}
}

func TestMountTmpfsScriptFailsClosedAndMountsThreeDirs(t *testing.T) {
	for _, dir := range []string{"/var/lib/opengent-runtime", "/run/opengent/secrets", "/run/opengent/t3-ephemeral"} {
		assert.Contains(t, MountTmpfsScript, dir)
		assert.Contains(t, BaseStartScript, dir)
	}
	assert.Contains(t, MountTmpfsScript, "size=16m")
	assert.Contains(t, MountTmpfsScript, "df -Pk")
	assert.Contains(t, MountTmpfsScript, "nosuid")
	assert.Contains(t, MountTmpfsScript, "stat -c %u")
	assert.NotContains(t, MountTmpfsScript, "|| echo")

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	mounts := filepath.Join(dir, "mounts")
	require.NoError(t, os.WriteFile(mounts, []byte(""), 0o600))
	script := "mount() { return 1; }\n" +
		strings.ReplaceAll(
			strings.ReplaceAll(
				strings.ReplaceAll(MountTmpfsScript, "/proc/mounts", mounts),
				"/var/lib/opengent-runtime", filepath.Join(dir, "rt"),
			),
			"/run/opengent/", filepath.Join(dir, "run")+"/",
		)
	cmd := exec.Command(sh, "-c", script) //nolint:gosec // controlled test script
	err = cmd.Run()
	require.Error(t, err, "mount failure must exit non-zero")
}

func TestCreateBodyEphemeralAndNeverIncludesToken(t *testing.T) {
	c := &Client{Prefix: "e2b"}
	req := provider.EnsureRequest{
		Instance: provider.Instance{ID: "ins_1", TenantID: "tnt_1", DataClass: "ephemeral"},
		Env:      map[string]string{sandbox.TokenEnv: "ogi_secret_token"},
	}
	body := c.CreateBody("tpl_1", req, []string{"203.0.113.1"}, nil)
	assert.Equal(t, false, body["autoPause"])
	assert.NotContains(t, body, "envVars")
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "ogi_secret_token")
	assert.NotContains(t, string(raw), sandbox.TokenEnv)

	req.Instance.DataClass = "durable"
	durableBody := c.CreateBody("tpl_1", req, []string{"203.0.113.1"}, nil)
	assert.Equal(t, true, durableBody["autoPause"])
}

func TestTokenDeliveryUsesOneShotRPCAndNeverStartsInitWithToken(t *testing.T) {
	var starts atomic.Int32
	var delivered, sawInitToken atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/sandboxes":
			_, _ = w.Write([]byte(`[ {"sandboxID":"sb_live","state":"running","startedAt":"2026-12-01T00:00:00Z","metadata":{"opengent.instance":"ins_eph","opengent.tenant":"tnt_1"}} ]`))
		case "/sandboxes/sb_live/connect":
			_, _ = w.Write([]byte(`{"sandboxID":"sb_live","envdAccessToken":"temporary"}`))
		case "/process.Process/Start":
			starts.Add(1)
			raw, err := io.ReadAll(r.Body)
			if !assert.NoError(t, err) || !assert.Greater(t, len(raw), 5) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			assert.Zero(t, raw[0])
			assert.EqualValues(t, len(raw)-5, binary.BigEndian.Uint32(raw[1:5]))
			var req struct {
				Process struct {
					Args []string          `json:"args"`
					Envs map[string]string `json:"envs"`
				} `json:"process"`
			}
			if !assert.NoError(t, json.Unmarshal(raw[5:], &req)) || !assert.Greater(t, len(req.Process.Args), 1) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if strings.Contains(req.Process.Args[1], "og-init") && (req.Process.Envs[sandbox.TokenEnv] != "" || req.Process.Envs[TokenDeliveryEnv] != "") {
				sawInitToken.Store(true)
			}
			if strings.Contains(req.Process.Args[1], "bootstrap-token") && req.Process.Envs[TokenDeliveryEnv] == "ogi-one-shot-test" {
				delivered.Store(true)
			}
			w.Header().Set("Content-Type", "application/connect+json")
			const payload = `{"event":{"end":{"exitCode":0,"status":"ok"}}}`
			var header [5]byte
			binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
			_, err = w.Write(header[:])
			assert.NoError(t, err)
			_, err = io.WriteString(w, payload)
			assert.NoError(t, err)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client()}
	target := sandbox.Target{ID: "target", TenantID: "tnt_1", SandboxURL: srv.URL, Endpoint: srv.URL}
	inst := provider.Instance{ID: "ins_eph", TenantID: "tnt_1", TargetID: "target"}
	require.NoError(t, c.RunScript(context.Background(), target, Session{SandboxID: "sb_live"}, BaseStartScript, map[string]string{sandbox.TokenEnv: "ogi-one-shot-test"}, nil))
	require.NoError(t, c.DeliverToken(context.Background(), target, inst, "ogi-one-shot-test"))
	require.Equal(t, int32(2), starts.Load())
	require.False(t, sawInitToken.Load())
	require.True(t, delivered.Load())
	require.Contains(t, DeliverBootstrapTokenScript, `"$`+TokenDeliveryEnv+`"`)
	require.Contains(t, DeliverBootstrapTokenScript, "instance.pem", "a retry after successful enrollment must not re-publish a consumed token")
	require.Contains(t, DeliverBootstrapTokenScript, ".needs-token")
}

func TestVerifyEphemeralAbsentHandleAndPagination(t *testing.T) {
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_eph", TenantID: "tnt_1", DataClass: "ephemeral"}

	t.Run("handle still exists returns false", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/sandboxes/sb_live" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"sandboxID":"sb_live","metadata":{"opengent.instance":"ins_eph","opengent.tenant":"tnt_1"}}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		c := &Client{Prefix: "e2b", HTTP: srv.Client(), PollInterval: time.Millisecond}
		absent, err := c.VerifyEphemeralAbsent(ctx, sandbox.Target{Endpoint: srv.URL, APIKey: "k"}, inst, "sb_live")
		require.NoError(t, err)
		assert.False(t, absent)
	})

	t.Run("paginated listing finds match on second page", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/sandboxes/") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.URL.Query().Get("nextToken") == "" {
				w.Header().Set("X-Next-Token", "page2")
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[{"sandboxID":"sb_page2","state":"running","metadata":{"opengent.instance":"ins_eph","opengent.tenant":"tnt_1"}}]`))
		}))
		defer srv.Close()
		c := &Client{Prefix: "e2b", HTTP: srv.Client(), PollInterval: time.Millisecond}
		absent, err := c.VerifyEphemeralAbsent(ctx, sandbox.Target{Endpoint: srv.URL, APIKey: "k"}, inst, "sb_gone")
		require.NoError(t, err)
		assert.False(t, absent)
	})

	t.Run("404 handle and empty paginated scan returns true", func(t *testing.T) {
		pages := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/sandboxes/") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			pages++
			if pages == 1 {
				w.Header().Set("X-Next-Token", "page2")
			}
			_, _ = w.Write([]byte(`[]`))
		}))
		defer srv.Close()
		c := &Client{Prefix: "e2b", HTTP: srv.Client(), PollInterval: time.Millisecond}
		absent, err := c.VerifyEphemeralAbsent(ctx, sandbox.Target{Endpoint: srv.URL, APIKey: "k"}, inst, "sb_gone")
		require.NoError(t, err)
		assert.True(t, absent)
		assert.Equal(t, 4, pages)
	})
}

func TestHostRoutedTokenDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, domain, current, state string
		starts                       int32
	}{
		{"same session", "proxy.test", "sb-live", "running", 2},
		{"padded domain", " proxy.test ", "sb-live", "running", 2},
		{"missing domain", "", "sb-live", "running", 0},
		{"wrong route", "wrong.test", "sb-live", "running", 0},
		{"replaced", "proxy.test", "sb-other", "running", 1},
		{"paused", "proxy.test", "sb-live", "paused", 1},
		{"disappeared", "proxy.test", "", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var starts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v2/sandboxes":
					items := []Listed{}
					if tc.current != "" {
						items = append(items, Listed{SandboxID: tc.current, State: tc.state, Metadata: map[string]string{MetaInstance: "ins", MetaTenant: "tenant"}})
					}
					_ = json.NewEncoder(w).Encode(items)
				case "/sandboxes/sb-live/connect":
					_ = json.NewEncoder(w).Encode(Session{SandboxID: "sb-live", Domain: &tc.domain})
				case "/process.Process/Start":
					if r.Host != "49983-sb-live.proxy.test" || r.Header.Get("E2b-Sandbox-Id") != "sb-live" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					n := starts.Add(1)
					raw, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					assert.Equal(t, n > 1, strings.Contains(string(raw), "test-only-value"))
					const payload = `{"event":{"end":{"exitCode":0}}}`
					var header [5]byte
					binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
					_, _ = w.Write(header[:])
					_, _ = io.WriteString(w, payload)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer srv.Close()
			c := &Client{HTTP: srv.Client(), EnvdRoute: RouteHost}
			target := sandbox.Target{TenantID: "tenant", Endpoint: srv.URL, SandboxURL: srv.URL}
			inst := provider.Instance{ID: "ins", TenantID: "tenant"}
			sess := Session{SandboxID: "sb-live", Domain: &tc.domain}
			err := c.StartRuntime(t.Context(), target, inst, sess, BaseStartScript, map[string]string{TokenDeliveryEnv: "test-only-value"}, nil, "test-only-value")
			require.Equal(t, tc.starts, starts.Load())
			if tc.starts == 2 {
				require.NoError(t, err)
				require.NoError(t, c.DeliverToken(t.Context(), target, inst, "test-only-value"))
				require.EqualValues(t, 3, starts.Load())
			} else {
				require.Error(t, err)
				require.NotContains(t, err.Error(), "test-only-value")
			}
		})
	}
}

type emptySandboxTransport struct{ reads int }

func (t *emptySandboxTransport) RoundTrip(_ *http.Request) (*http.Response, error) {
	t.reads++
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("[]"))}, nil
}

func TestAbsencePollBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := &emptySandboxTransport{}
		client := Client{HTTP: &http.Client{Transport: transport}, AbsencePolls: MissingPolls}
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		inst := provider.Instance{ID: "instance", TenantID: "tenant"}
		target := sandbox.Target{Endpoint: "https://space.test", TenantID: inst.TenantID}
		require.NoError(t, client.Delete(ctx, target, provider.DeleteRequest{Instance: inst}))
		absent, err := client.VerifyEphemeralAbsent(ctx, target, inst, "")
		require.NoError(t, err)
		require.True(t, absent)
		require.Equal(t, 2*(MissingPolls+1), transport.reads)
	})
}
