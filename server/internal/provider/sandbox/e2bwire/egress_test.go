package e2bwire

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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

func TestVerifyEphemeralAbsentHandleAndPagination(t *testing.T) {
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_eph", TenantID: "tnt_1", DataClass: "ephemeral"}

	t.Run("handle still exists returns false", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/sandboxes/sb_live" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"sandboxID":"sb_live"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		c := &Client{Prefix: "e2b", HTTP: srv.Client()}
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
			_, _ = w.Write([]byte(`[{"sandboxID":"sb_page2","state":"running"}]`))
		}))
		defer srv.Close()
		c := &Client{Prefix: "e2b", HTTP: srv.Client()}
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
		c := &Client{Prefix: "e2b", HTTP: srv.Client()}
		absent, err := c.VerifyEphemeralAbsent(ctx, sandbox.Target{Endpoint: srv.URL, APIKey: "k"}, inst, "sb_gone")
		require.NoError(t, err)
		assert.True(t, absent)
		assert.Equal(t, 2, pages)
	})
}
