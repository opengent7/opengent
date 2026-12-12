//go:build integration

package test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type variantCaptureNodes struct {
	mu   sync.Mutex
	sent []*tunnelv1.RunImageBuild
}

func (n *variantCaptureNodes) Send(_ context.Context, _ string, msg *tunnelv1.ControlMessage) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if b := msg.GetRunImageBuild(); b != nil {
		n.sent = append(n.sent, b)
	}
	return nil
}

func (n *variantCaptureNodes) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return nil, nil
}

func TestCustomImageModularRuntimeVariants(t *testing.T) {
	regEnv := newRegistryEnv(t, "registry.test", "")
	c := newClient(t, func(cfg *config.Server) {
		cfg.ImageBuild.Enabled = true
		cfg.Registry = regEnv.cfg
	})
	w := setupWorld(t, c)
	hA, ph := tenantHeader(w.slugA), tenantHeader("platform-pool")
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}))
	}

	// 1. Seed a legacy (non-modular) published runtime and a modular published runtime (with cli_order).
	legacyVer := "legacy-" + ids.New(ids.RuntimeVersion)[4:]
	r := c.do(http.MethodPost, "/runtimes", map[string]any{"version": legacyVer, "image": fakeDigestImage(), "t3_version": "0.1.15"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	legacyID := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+legacyID+":publish", nil, bearer(w.super)), http.StatusOK, "")

	modVer := "modular-" + ids.New(ids.RuntimeVersion)[4:]
	modImageRef := fakeDigestImage()
	r = c.do(http.MethodPost, "/runtimes", map[string]any{"version": modVer, "image": modImageRef, "t3_version": "0.1.15"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	modID := r.str("id")
	exec(`UPDATE runtime_versions SET cli_order = $2, installed_clis = '{"codex":"0.162.1","claude-code":"2.1.300"}'::jsonb WHERE id = $1`,
		modID, []string{"claude-code", "codex", "opencode", "pi", "antigravity"})
	expect(t, c.do(http.MethodPost, "/runtimes/"+modID+":publish", nil, bearer(w.super)), http.StatusOK, "")

	// 2. Create Spec v2 custom image with providers=["codex"] and another with providers=[] (0-provider base).
	r = c.do(http.MethodPost, "/custom-images", map[string]any{
		"key": "runtime-codex", "name": "Runtime Codex",
		"spec": map[string]any{"version": 2, "providers": []string{"codex"}},
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	codexImgID := r.str("id")

	r = c.do(http.MethodPost, "/custom-images", map[string]any{
		"key": "runtime-base", "name": "Runtime Base",
		"spec": map[string]any{"version": 2, "providers": []string{}},
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	baseImgID := r.str("id")

	// Verify GET revisions preserves empty providers [] (not nil/omitted).
	r = c.do(http.MethodGet, "/custom-images/"+baseImgID+"/revisions", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	revs := r.body["items"].([]any)
	require.Len(t, revs, 1)
	specObj := revs[0].(map[string]any)["spec"].(map[string]any)
	require.Equal(t, float64(2), specObj["version"])
	provRaw, hasProv := specObj["providers"]
	require.True(t, hasProv, "empty providers [] must be preserved in API response")
	require.Empty(t, provRaw.([]any))

	// 3. Building Spec v2 custom providers against legacy runtime fails synchronously with 409 runtime_variants_unsupported.
	r = c.do(http.MethodPost, "/custom-images/"+codexImgID+":build", map[string]any{"runtime_version_id": legacyID}, bearer(w.adminA), hA)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	details := r.body["error"].(map[string]any)["details"].(map[string]any)
	require.Equal(t, "runtime_variants_unsupported", details["reason"])

	// 4. Queue build on modular runtime -> succeeds and awaits variant synthesis at dispatch time.
	r = c.do(http.MethodPost, "/custom-images/"+codexImgID+":build", map[string]any{"runtime_version_id": modID}, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	build1ID := r.str("id")

	// Seed an online builder node in platform-pool so SweepImageBuilds can claim and send RunImageBuild.
	builderTargetID := c.do(http.MethodPost, "/targets", map[string]any{"name": "var-builder-" + w.slugA, "type": "docker"}, bearer(w.super), ph).str("id")
	require.NotEmpty(t, builderTargetID)
	expect(t, c.do(http.MethodPatch, "/targets/"+builderTargetID, map[string]any{"role": "builder"}, bearer(w.super), ph), http.StatusOK, "")
	nodeID := ids.New(ids.Node)
	exec(`INSERT INTO target_nodes (id, tenant_id, target_id, hostname, os, arch, sandbox_runtimes, capacity, last_heartbeat_at)
	      VALUES ($1, $2, $3, 'var-builder-node', 'linux', 'amd64', ARRAY['runsc'], '{"cpu_millis":8000,"memory_bytes":17179869184,"disk_bytes":107374182400}'::jsonb, now())`,
		nodeID, ids.PoolTenant, builderTargetID)
	t.Cleanup(func() {
		exec(`DELETE FROM custom_image_builds WHERE tenant_id = $1`, w.tenantA)
		exec(`DELETE FROM runtime_version_variants WHERE runtime_version_id = $1`, modID)
		exec(`DELETE FROM target_nodes WHERE id = $1`, nodeID)
	})

	keyDir := t.TempDir()
	key, cert, err := registry.LoadKeyPair(filepath.Join(keyDir, "token.key"), filepath.Join(keyDir, "token.crt"), true, time.Now())
	require.NoError(t, err)
	signer, err := registry.NewSigner(key, cert, "opengent", "opengent-registry", clock.Real{})
	require.NoError(t, err)
	regSvc := service.NewRegistryService(db, nil, audit.NewRecorder(clock.Real{}), clock.Real{}, service.RegistryConfig{
		Enabled: true, Host: "registry.test", Namespace: "opengent",
	}, signer, nil, nil)
	nodes := &variantCaptureNodes{}
	buildSvc := service.NewImageBuildService(db, audit.NewRecorder(clock.Real{}), clock.Real{}, service.ImageBuildConfig{RequireSandbox: true}, nodes, regSvc, nil, nil)

	wantVariantRef := "registry.test/opengent/platform/runtime-variants@sha256:" + strings.Repeat("b", 64)
	var synthCalls atomic.Int32
	buildSvc.SetRuntimeVariantResolver(service.NewRuntimeVariantResolver(db, func(_ context.Context, fullRef, platform string, selected []string) (registry.SynthesizedVariant, error) {
		synthCalls.Add(1)
		require.Equal(t, modImageRef, fullRef)
		require.Equal(t, "linux/amd64", platform)
		require.Equal(t, []string{"codex"}, selected)
		return registry.SynthesizedVariant{
			VariantKey:    "codex",
			Platform:      platform,
			ImageRef:      wantVariantRef,
			InstalledCLIs: map[string]string{"codex": "0.162.1"},
			Features:      []string{domain.RuntimeFeatureManagedPolicy},
		}, nil
	}, nil))

	require.NoError(t, buildSvc.SweepImageBuilds(ctx, time.Now().UTC()))
	require.Equal(t, int32(1), synthCalls.Load())
	require.Len(t, nodes.sent, 1)
	require.Equal(t, build1ID, nodes.sent[0].BuildId)
	require.Equal(t, wantVariantRef, nodes.sent[0].BaseImage)
	require.NotNil(t, nodes.sent[0].BaseAuth)
	require.NotEmpty(t, nodes.sent[0].BaseAuth.Token)

	// Confirm persisted build row now points to the synthesized variant digest.
	r = c.do(http.MethodGet, "/custom-image-builds/"+build1ID, nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, wantVariantRef, r.str("base_image_ref"))

	// 5. A second custom image requesting providers=["codex"] hits runtime_version_variants cache immediately at POST :build!
	r = c.do(http.MethodPost, "/custom-images", map[string]any{
		"key": "runtime-codex-2", "name": "Runtime Codex 2",
		"spec": map[string]any{"version": 2, "providers": []string{"codex"}},
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	codexImg2ID := r.str("id")
	r = c.do(http.MethodPost, "/custom-images/"+codexImg2ID+":build", map[string]any{"runtime_version_id": modID}, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, wantVariantRef, r.str("base_image_ref"), "second build should hit runtime_version_variants cache synchronously")
	require.Equal(t, int32(1), synthCalls.Load(), "synthesizer must not be called again on cache hit")

	// 6. Verify backoff + max retry failure on transient synthesis errors and immediate failure on permanent errors.
	// Clear prior active builds for tenantA so MaxConcurrentPerTenant=1 does not block dispatch.
	exec(`UPDATE custom_image_builds SET status = 'cancelled', finished_at = now() WHERE tenant_id = $1 AND status IN ('queued', 'preparing')`, w.tenantA)
	fakeClk := &mutableClock{now: time.Now().UTC()}
	refreshNodeHeartbeat := func() {
		exec(`UPDATE target_nodes SET last_heartbeat_at = $2 WHERE id = $1`, nodeID, fakeClk.Now())
	}
	retryBuildSvc := service.NewImageBuildService(db, audit.NewRecorder(fakeClk), fakeClk, service.ImageBuildConfig{RequireSandbox: true}, nodes, regSvc, nil, nil)
	var transientCalls atomic.Int32
	retryBuildSvc.SetRuntimeVariantResolver(service.NewRuntimeVariantResolver(db, func(_ context.Context, _, _ string, _ []string) (registry.SynthesizedVariant, error) {
		transientCalls.Add(1)
		return registry.SynthesizedVariant{}, errors.New("temporary registry network error")
	}, nil))
	r = c.do(http.MethodPost, "/custom-images/"+baseImgID+":build", map[string]any{"runtime_version_id": modID}, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	baseBuildID := r.str("id")

	// Attempt 1 fails transiently -> stays queued, backoff 30s.
	refreshNodeHeartbeat()
	require.NoError(t, retryBuildSvc.SweepImageBuilds(ctx, fakeClk.Now()))
	require.Equal(t, int32(1), transientCalls.Load())
	// Immediately sweeping again within backoff must NOT re-call synthesizer.
	require.NoError(t, retryBuildSvc.SweepImageBuilds(ctx, fakeClk.Now()))
	require.Equal(t, int32(1), transientCalls.Load())

	// Advance clock across attempts 2..5 -> attempt 5 marks the build failed!
	for i := 2; i <= 5; i++ {
		fakeClk.advance(6 * time.Minute)
		refreshNodeHeartbeat()
		require.NoError(t, retryBuildSvc.SweepImageBuilds(ctx, fakeClk.Now()))
		require.Equal(t, int32(i), transientCalls.Load())
	}
	r = c.do(http.MethodGet, "/custom-image-builds/"+baseBuildID, nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, domain.BuildFailed, r.str("status"))
	require.Equal(t, domain.BuildErrPrepareFailed, r.str("error_code"))

	// Permanent ErrRuntimeVariantsUnsupported fails on the very first dispatch attempt.
	permSvc := service.NewImageBuildService(db, audit.NewRecorder(fakeClk), fakeClk, service.ImageBuildConfig{RequireSandbox: true}, nodes, regSvc, nil, nil)
	permSvc.SetRuntimeVariantResolver(service.NewRuntimeVariantResolver(db, func(_ context.Context, _, _ string, _ []string) (registry.SynthesizedVariant, error) {
		return registry.SynthesizedVariant{}, registry.ErrRuntimeVariantsUnsupported
	}, nil))
	r = c.do(http.MethodPost, "/custom-images/"+baseImgID+":build", map[string]any{"runtime_version_id": modID}, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	permBuildID := r.str("id")
	refreshNodeHeartbeat()
	require.NoError(t, permSvc.SweepImageBuilds(ctx, fakeClk.Now()))
	r = c.do(http.MethodGet, "/custom-image-builds/"+permBuildID, nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, domain.BuildFailed, r.str("status"))
	require.Equal(t, domain.BuildErrPrepareFailed, r.str("error_code"))
}

type mutableClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *mutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *mutableClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
