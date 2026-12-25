package cubesandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire/e2bwiretest"
)

type recorder struct {
	mu   sync.Mutex
	recs []sandbox.Template
}

func (r *recorder) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, tpl)
	return nil
}

func setup(t *testing.T) (*e2bwiretest.Server, *Driver, sandbox.Target, *recorder) {
	t.Helper()
	f := e2bwiretest.New(e2bwiretest.DialectCubeSandbox)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	rec := &recorder{}
	d := &Driver{
		Allow: []string{"10.0.0.5:8443", "10.0.0.5:8444"}, PollInterval: time.Millisecond, TTL: 30 * time.Minute, Templates: rec,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
		},
	}
	return f, d, sandbox.Target{TenantID: "tnt_1", Driver: "cubesandbox", Hosting: "self-hosted", Endpoint: srv.URL, SandboxURL: srv.URL, APIKey: "key"}, rec
}

func ensureReq(id string) provider.EnsureRequest {
	return provider.EnsureRequest{
		Instance: provider.Instance{ID: id, TenantID: "tnt_1"}, Image: "registry.example.com/opengent/runtime:1.2.3",
		Resources: provider.Resources{CPUMillis: 1500, MemoryBytes: 2 << 30, DiskBytes: 10 << 30},
		Env:       map[string]string{"OPENGENT_INSTANCE_ID": id}, AllowCreateData: true,
	}
}

func TestCubeSandboxBuildLifecycleAndHostRouting(t *testing.T) {
	f, d, tgt, rec := setup(t)
	ctx := context.Background()

	assert.True(t, d.Check(ctx, tgt).OK())
	wrong := tgt
	wrong.APIKey = "wrong"
	assert.False(t, d.Check(ctx, wrong).OK())

	req := ensureReq("ins_a")
	req.Image = "localhost:5000/opengent/runtime@sha256:abc"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	assert.False(t, f.V3Requested, "cubesandbox must call POST /templates directly without probing /v3/templates")
	require.NotNil(t, f.BuildBody)
	assert.Equal(t, "http://localhost:5000/opengent/runtime@sha256:abc", f.BuildBody["image"])
	assert.EqualValues(t, 2000, f.BuildBody["cpu"])
	assert.EqualValues(t, 2048, f.BuildBody["memory"])
	assert.Equal(t, "10G", f.BuildBody["writableLayerSize"])
	assert.Equal(t, []any{"/usr/bin/envd"}, f.BuildBody["command"])
	assert.EqualValues(t, 49983, f.BuildBody["probePort"])
	require.Len(t, f.Starts, 1)
	assert.Equal(t, "49983-sb2.cube.app", f.Starts[0].Host)
	assert.Equal(t, "ready", rec.recs[len(rec.recs)-1].Status)

	f.BuildBody = nil
	req2 := req
	req2.Instance.ID = "ins_b"
	require.NoError(t, d.Ensure(ctx, tgt, req2))
	assert.Nil(t, f.BuildBody, "ready template must be reused")

	require.NoError(t, d.Renew(ctx, tgt, req.Instance))
	assert.Equal(t, []string{"sb2"}, f.Renewed)

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: req.Instance}))
	stopped, known, err := d.IsStopped(ctx, tgt, req.Instance)
	require.NoError(t, err)
	assert.True(t, stopped && known)

	require.NoError(t, d.Ensure(ctx, tgt, req))
	assert.Len(t, f.Created, 2, "paused sandbox is resumed rather than recreated")

	tpl := rec.recs[len(rec.recs)-1]
	require.ErrorIs(t, d.RemoveTemplate(ctx, tgt, tpl), sandbox.ErrTemplateInUse)
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req2.Instance}))
	require.NoError(t, d.RemoveTemplate(ctx, tgt, tpl))
	assert.Len(t, f.Deleted, 1)
}

func TestCubeSandboxCustomImageCredentialsAndRedaction(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	req := ensureReq("ins_cube")
	req.Image = "registry.opengent.example/opengent/t-tnt1/tools@sha256:1111"
	req.RegistryAuth = &provider.RegistryAuth{Username: "tnt_1.rrc_a", Password: "ogr_secret_password"}
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.NotNil(t, f.BuildBody)
	assert.Equal(t, "tnt_1.rrc_a", f.BuildBody["registryUsername"])
	assert.Equal(t, "ogr_secret_password", f.BuildBody["registryPassword"])

	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/sandboxes":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
			w.WriteHeader(http.StatusNotFound)
		default:
			var body struct {
				RegistryPassword string `json:"registryPassword"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"message":"rejected %s"}`, body.RegistryPassword)
		}
	}))
	defer srv.Close()
	d2 := &Driver{HTTP: srv.Client(), Templates: rec, Allow: []string{"10.0.0.5:8444"}}
	err := d2.Ensure(ctx, sandbox.Target{Driver: "cubesandbox", Endpoint: srv.URL, APIKey: "key"}, req)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "ogr_secret_password")
	assert.Contains(t, err.Error(), "[redacted]")
	require.NotEmpty(t, rec.recs)
	assert.NotContains(t, rec.recs[0].Error, "ogr_secret_password")
	assert.Contains(t, rec.recs[0].Error, "[redacted]")
}

func TestCubeSandboxCapabilitiesAndSessionCap(t *testing.T) {
	d := &Driver{}
	caps := sandbox.CapabilitiesFor(d, sandbox.Target{Driver: "cubesandbox", Hosting: "self-hosted"})
	assert.True(t, caps.CustomImage)
	assert.Equal(t, provider.EgressTunnel, caps.Egress)
	assert.Equal(t, []string{provider.EgressTunnel}, sandbox.EgressModes(d))
	assert.Zero(t, caps.MaxRun)

	capped := sandbox.CapabilitiesFor(d, sandbox.Target{Driver: "cubesandbox", Hosting: "self-hosted", Options: map[string]string{"session_cap": "6h"}})
	assert.Equal(t, 6*time.Hour, capped.MaxRun)

	_, isApplier := any(d).(sandbox.EgressApplier)
	assert.False(t, isApplier)
	_, isReapplier := any(d).(sandbox.TunnelEgressReapplier)
	assert.False(t, isReapplier)
}

func TestCubeImageRef(t *testing.T) {
	assert.Equal(t, "http://127.0.0.1:5000/a/b:1", cubeImageRef("127.0.0.1:5000/a/b:1"))
	assert.Equal(t, "registry.example.com/a/b@sha256:1", cubeImageRef("registry.example.com/a/b@sha256:1"))
}

func TestCubeSandboxEphemeralDescriptorAndUnfencedStop(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	assert.Equal(t, "cubesandbox", d.Descriptor().Driver)
	assert.True(t, d.Descriptor().SupportsEphemeral)
	assert.False(t, d.StopGenerationFenced())

	req := ensureReq("ins_eph")
	req.Instance.DataClass = "ephemeral"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.Created, 1)
	assert.Equal(t, false, f.Created[0]["autoPause"])

	absent, err := d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, f.Starts[0].Sandbox)
	require.NoError(t, err)
	assert.False(t, absent)

	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	absent, err = d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, f.Starts[0].Sandbox)
	require.NoError(t, err)
	assert.True(t, absent)
}
