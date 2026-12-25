//go:build integration

package test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const registryImage = "registry:3@sha256:01cd312e67026f06f5d89c3e133a4a9adc7cb9eeb9b1194e0b2954dfd770efd2"

type registryEnv struct {
	cfg    config.Registry
	svc    *service.RegistryService
	signer *registry.Signer
}

func newRegistryEnv(t *testing.T, host, apiURL string) registryEnv {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Registry{
		Enabled: true, Host: host, Namespace: "opengent", Service: "opengent-registry", Issuer: "opengent",
		TokenKeyFile: filepath.Join(dir, "token.key"), TokenCertFile: filepath.Join(dir, "token.crt"), TokenKeyGenerate: true,
		URL: apiURL, PullTokenTTL: 10 * time.Minute, RobotTokenTTL: 5 * time.Minute, RobotTTL: 60 * 24 * time.Hour,
		RobotRotateBefore: 30 * 24 * time.Hour,
	}
	key, cert, err := registry.LoadKeyPair(cfg.TokenKeyFile, cfg.TokenCertFile, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := registry.NewSigner(key, cert, cfg.Issuer, cfg.Service, clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	mk, _ := secret.ParseMasterKey(testMasterKey)
	box, err := secret.New(mk)
	if err != nil {
		t.Fatal(err)
	}
	var client *registry.Client
	if apiURL != "" {
		u, _ := url.Parse(apiURL)
		client = registry.NewClient(u, nil)
	}
	svc := service.NewRegistryService(db, box, audit.NewRecorder(clock.Real{}), clock.Real{}, service.RegistryConfig{
		Enabled: true, Host: host, Namespace: cfg.Namespace, PullTokenTTL: cfg.PullTokenTTL, RobotTokenTTL: cfg.RobotTokenTTL,
		RobotTTL: cfg.RobotTTL, RobotRotateBefore: cfg.RobotRotateBefore,
	}, signer, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return registryEnv{cfg: cfg, svc: svc, signer: signer}
}

func createTargetOfType(t *testing.T, tenantID, typ string) string {
	t.Helper()
	id := ids.New(ids.Target)
	if err := db.WithScope(context.Background(), store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		_, err := q.CreateTarget(context.Background(), sqlc.CreateTargetParams{
			ID: id, TenantID: tenantID, Name: typ + "-" + id[len(id)-6:], Type: typ, MinSandboxLevel: "standard", Labels: []byte(`{}`),
			AccessMode: "agent",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func basicAuth(user, pass string) opt {
	return func(r *http.Request) {
		r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
	}
}

func tokenPath(service string, scopes ...string) string {
	v := url.Values{}
	if service != "" {
		v.Set("service", service)
	}
	for _, s := range scopes {
		v.Add("scope", s)
	}
	return "/registry/token?" + v.Encode()
}

func TestRegistryTokenEndpoint(t *testing.T) {
	ctx := context.Background()
	env := newRegistryEnv(t, "registry.test", "")
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = testMasterKey
		cfg.Registry = env.cfg
	})
	w := setupWorld(t, c)
	k8sA, k8sB := createTargetOfType(t, w.tenantA, "kubernetes"), createTargetOfType(t, w.tenantB, "kubernetes")
	repoA, _ := domain.RegistryTenantRepository("opengent", w.tenantA, "java-21")
	repoB, _ := domain.RegistryTenantRepository("opengent", w.tenantB, "java-21")

	userA, passA, err := env.svc.RobotCredential(ctx, w.tenantA, k8sA)
	if err != nil {
		t.Fatal(err)
	}
	if u, p, err := env.svc.RobotCredential(ctx, w.tenantA, k8sA); err != nil || u != userA || p != passA {
		t.Fatalf("robot credential must be reused: %v", err)
	}
	userB, passB, err := env.svc.RobotCredential(ctx, w.tenantB, k8sB)
	if err != nil || !strings.HasPrefix(userA, w.tenantA+".rrc_") || !strings.HasPrefix(userB, w.tenantB+".rrc_") {
		t.Fatalf("robots: %s %s %v", userA, userB, err)
	}
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		r, err := q.GetActiveRegistryRobot(ctx, sqlc.GetActiveRegistryRobotParams{TenantID: w.tenantA, TargetID: k8sA})
		if err != nil {
			return err
		}
		if r.SecretHash != auth.HashToken(passA) || strings.Contains(string(r.SecretEnc), passA) {
			return errors.New("robot secret stored in plaintext or with a wrong hash")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if auditCount(t, "issueRegistryRobotCredential", strings.TrimPrefix(userA, w.tenantA+"."), "success") != 1 {
		t.Fatal("robot issuance not audited")
	}

	access := func(r response) []domain.RegistryAccess {
		t.Helper()
		if r.str("token") == "" || r.str("token") != r.str("access_token") || r.body["expires_in"] != float64(300) || r.str("issued_at") == "" {
			t.Fatalf("token response: %v", r.body)
		}
		claims, err := env.signer.Verify(r.str("token"))
		if err != nil {
			t.Fatal(err)
		}
		if claims.Subject != userA && claims.Subject != userB {
			t.Fatalf("subject %q", claims.Subject)
		}
		return claims.Access
	}

	r := c.do(http.MethodGet, tokenPath("opengent-registry", "repository:"+repoA+":pull,push", "repository:"+repoB+":pull", "registry:catalog:*"), nil, basicAuth(userA, passA))
	expect(t, r, http.StatusOK, "")
	if a := access(r); len(a) != 1 || a[0].Name != repoA || len(a[0].Actions) != 1 || a[0].Actions[0] != "pull" {
		t.Fatalf("tenant A access: %+v", a)
	}
	r = c.do(http.MethodGet, tokenPath("", "repository:"+repoA+":pull"), nil, basicAuth(userB, passB))
	expect(t, r, http.StatusOK, "")
	if a := access(r); len(a) != 0 {
		t.Fatalf("tenant B got access to tenant A: %+v", a)
	}
	r = c.do(http.MethodGet, tokenPath("", "repository:opengent/platform/runtime:pull,push"), nil, basicAuth(userB, passB))
	expect(t, r, http.StatusOK, "")
	if a := access(r); len(a) != 1 || len(a[0].Actions) != 1 || a[0].Actions[0] != "pull" {
		t.Fatalf("platform access: %+v", a)
	}
	expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoA+":pull"), nil), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoA+":pull"), nil, basicAuth(userA, passB)), http.StatusUnauthorized, "UNAUTHENTICATED")
	forged := w.tenantA + "." + strings.TrimPrefix(userB, w.tenantB+".")
	expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoA+":pull"), nil, basicAuth(forged, passB)), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoA+":pull"), nil, bearer(w.adminA)), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodGet, tokenPath("other-service", "repository:"+repoA+":pull"), nil, basicAuth(userA, passA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoA), nil, basicAuth(userA, passA)), http.StatusBadRequest, "INVALID_ARGUMENT")

	setTenantStatus(t, w.tenantB, "suspended")
	expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoB+":pull"), nil, basicAuth(userB, passB)), http.StatusUnauthorized, "UNAUTHENTICATED")
	setTenantStatus(t, w.tenantB, "active")
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries) error {
		_, err := q.RevokeTenantRegistryRobots(ctx, w.tenantB)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoB+":pull"), nil, basicAuth(userB, passB)), http.StatusUnauthorized, "UNAUTHENTICATED")
	if u, _, err := env.svc.RobotCredential(ctx, w.tenantB, k8sB); err != nil || u == userB {
		t.Fatalf("revoked robot must be replaced: %s %v", u, err)
	}

	later := service.NewRegistryService(db, mustBox(t), audit.NewRecorder(clock.Real{}), fixedNow(time.Now().Add(31*24*time.Hour)),
		service.RegistryConfig{
			Enabled: true, Host: "registry.test", Namespace: "opengent", PullTokenTTL: 10 * time.Minute,
			RobotTokenTTL: 5 * time.Minute, RobotTTL: 60 * 24 * time.Hour, RobotRotateBefore: 30 * 24 * time.Hour,
		},
		env.signer, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rotUser, rotPass, err := later.RobotCredential(ctx, w.tenantA, k8sA)
	if err != nil || rotUser == userA {
		t.Fatalf("rotation: %s %v", rotUser, err)
	}
	if u, _, _ := env.svc.RobotCredential(ctx, w.tenantA, k8sA); u != rotUser {
		t.Fatalf("after rotation the newest credential is used: %s", u)
	}
	expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoA+":pull"), nil, basicAuth(userA, passA)), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, tokenPath("", "repository:"+repoA+":pull"), nil, basicAuth(rotUser, rotPass)), http.StatusOK, "")
	userA, passA = rotUser, rotPass

	off := newClient(t, nil)
	expect(t, off.do(http.MethodGet, tokenPath("", "repository:"+repoA+":pull"), nil, basicAuth(userA, passA)), http.StatusServiceUnavailable, "UNAVAILABLE")

	dockerA := createTargetOfType(t, w.tenantA, "docker")
	digest := "@sha256:" + strings.Repeat("c", 64)
	inst := func(target, image string) sqlc.AgentInstance {
		return sqlc.AgentInstance{
			ID: ids.New(ids.Instance), TenantID: w.tenantA, TargetID: pgtype.Text{String: target, Valid: true}, Image: image,
		}
	}
	a, err := env.svc.PullAuthForInstance(ctx, inst(dockerA, "registry.test/"+repoA+digest))
	if err != nil || a == nil || a.Token == "" || a.Username != "" || a.Server != "registry.test" {
		t.Fatalf("docker pull auth: %v %v", a, err)
	}
	claims, err := env.signer.Verify(a.Token)
	if err != nil || len(claims.Access) != 1 || claims.Access[0].Name != repoA || claims.Access[0].Actions[0] != "pull" ||
		claims.ExpiresAt.Sub(claims.IssuedAt.Time) != 10*time.Minute {
		t.Fatalf("docker pull token: %+v %v", claims, err)
	}
	a, err = env.svc.PullAuthForInstance(ctx, inst(k8sA, "registry.test/"+repoA+digest))
	if err != nil || a == nil || a.Token != "" || a.Username != userA || a.Password != passA {
		t.Fatalf("k8s pull auth: %v %v", a, err)
	}
	if a, err := env.svc.PullAuthForInstance(ctx, inst(dockerA, "docker.io/library/alpine"+digest)); a != nil || err != nil {
		t.Fatalf("public image: %v %v", a, err)
	}
	if _, err := env.svc.PullAuthForInstance(ctx, inst(dockerA, "registry.test/"+repoB+digest)); err == nil {
		t.Fatal("pull credentials issued for another tenant's repository")
	}
	if _, err := env.svc.PullAuthForInstance(ctx, inst(createTargetOfType(t, w.tenantB, "docker"), "registry.test/"+repoA+digest)); err == nil {
		t.Fatal("pull credentials issued for another tenant's target")
	}
}

func setTenantStatus(t *testing.T, tenantID, status string) {
	t.Helper()
	if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE tenants SET status = $2 WHERE id = $1`, tenantID, status)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryImageGC(t *testing.T) {
	ctx := context.Background()
	env := newRegistryEnv(t, "registry.test", "")
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = testMasterKey
		cfg.Registry = env.cfg
		cfg.ImageBuild.Enabled = true
	})
	w := setupWorld(t, c)
	runtimeID := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	r := c.do(http.MethodPost, "/custom-images", map[string]any{"key": "gc", "name": "GC", "spec": map[string]any{"version": 1}},
		bearer(w.adminA), tenantHeader(w.slugA))
	expect(t, r, http.StatusCreated, "")
	image := r.str("id")
	repo, _ := domain.RegistryTenantRepository("opengent", w.tenantA, "gc")
	builds := make([]string, 6)
	instanceID := ids.New(ids.Instance)
	base := time.Now().Add(-30 * 24 * time.Hour)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for i := range builds {
			builds[i] = ids.New(ids.CustomImageBuild)
			if _, err := tx.Exec(ctx, `
				INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, trigger,
				    status, image_ref, added_bytes, finished_at, layers)
				SELECT $1, $2, $3, 1, id, image_ref, 'manual', 'succeeded', $4, 1048576, $5, $7::jsonb FROM runtime_versions WHERE id = $6`,
				builds[i], w.tenantA, image, fmt.Sprintf("registry.test/%s@sha256:%064d", repo, i), base.Add(time.Duration(i)*time.Hour), runtimeID,
				layersJSON(i)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE custom_images SET published_revision = 1 WHERE id = $1`, image); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, instance_class, cpu_millis, memory_bytes, disk_bytes,
			    runtime_version_id, image, sandbox_level, custom_image_id, custom_image_build_id, state, desired_state, actual_state)
			SELECT $1, $2, $3, $4, $1, 'standard-2c4g', 2000, 4294967296, 21474836480, id, image_ref, 'standard', $5, $6,
			    'stopped', 'stopped', 'stopped'
			FROM runtime_versions WHERE id = $7`, instanceID, w.tenantA, w.p1, mustUserID(t, c, w.memberA), image, builds[0], runtimeID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		if used, err := q.TenantImageStorageBytes(ctx, w.tenantA); err != nil || used != 6<<20 {
			return fmt.Errorf("storage = %d, %w", used, err)
		}
		if err := service.CheckImageStorageQuota(ctx, q, w.tenantA, 1<<20); err != nil {
			return err
		}
		if err := service.CheckImageStorageQuota(ctx, q, w.tenantA, 20<<30); err == nil {
			return errors.New("storage quota not enforced")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	status := func() map[string]string {
		out := map[string]string{}
		if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			for _, id := range builds {
				b, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: w.tenantA, ID: id})
				if err != nil {
					return err
				}
				s := b.Status
				if b.UnreferencedSince.Valid {
					s += "+unref"
				}
				out[id] = s
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	now := time.Now()
	if err := env.svc.SweepImageGC(ctx, now); err != nil {
		t.Fatal(err)
	}
	st := status()
	for i, want := range []string{"succeeded", "succeeded+unref", "succeeded+unref", "succeeded", "succeeded", "succeeded"} {
		if st[builds[i]] != want {
			t.Fatalf("after first sweep build %d = %s (all %v)", i, st[builds[i]], st)
		}
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE agent_instances i SET sandbox_image=b.image_ref, sandbox_runtime_version_id=b.runtime_version_id,
			pending_image=jsonb_build_object('custom_image_id', b.custom_image_id, 'custom_image_build_id', $3::text)
			FROM custom_image_builds b WHERE i.id=$1 AND b.id=$2 AND i.tenant_id=b.tenant_id`, instanceID, builds[1], builds[2]); err != nil {
			return err
		}
		for _, id := range builds[1:3] {
			marked, err := q.MarkImageBuildPruned(ctx, sqlc.MarkImageBuildPrunedParams{
				TenantID: w.tenantA, ID: id, Cutoff: pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true},
			})
			if err != nil || marked != 0 {
				return fmt.Errorf("pruned retained build %s: %d, %v", id, marked, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.SweepImageGC(ctx, now); err != nil {
		t.Fatal(err)
	}
	st = status()
	for _, id := range builds[1:3] {
		if got := st[id]; got != "succeeded" {
			t.Fatalf("retained build %s still queued for collection: %s", id, got)
		}
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET sandbox_image=NULL, sandbox_runtime_version_id=NULL, pending_image=NULL WHERE id=$1`, instanceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.SweepImageGC(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM agent_instances WHERE id = $1`, instanceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.SweepImageGC(ctx, now.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	st = status()
	for i, want := range []string{"succeeded+unref", "pruned+unref", "pruned+unref", "succeeded", "succeeded", "succeeded"} {
		if st[builds[i]] != want {
			t.Fatalf("after second sweep build %d = %s (all %v)", i, st[builds[i]], st)
		}
	}
	if auditCount(t, "pruneCustomImageBuild", builds[1], "success") != 1 {
		t.Fatal("prune not audited")
	}
}

func TestRegistryContainerEnforcesTenantTokens(t *testing.T) {
	ctx := context.Background()
	var h http.Handler
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	defer api.Close()
	envDir := t.TempDir()
	keyFile, certFile := filepath.Join(envDir, "token.key"), filepath.Join(envDir, "token.crt")
	if _, _, err := registry.LoadKeyPair(keyFile, certFile, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        registryImage,
			ExposedPorts: []string{"5000/tcp"},
			Env: map[string]string{
				"REGISTRY_AUTH":                      "token",
				"REGISTRY_AUTH_TOKEN_REALM":          strings.Replace(api.URL, "127.0.0.1", "localhost", 1) + "/api/v1/registry/token",
				"REGISTRY_AUTH_TOKEN_SERVICE":        "opengent-registry",
				"REGISTRY_AUTH_TOKEN_ISSUER":         "opengent",
				"REGISTRY_AUTH_TOKEN_ROOTCERTBUNDLE": "/auth/token.crt",
				"REGISTRY_STORAGE_DELETE_ENABLED":    "true",
			},
			Files:  []testcontainers.ContainerFile{{HostFilePath: certFile, ContainerFilePath: "/auth/token.crt", FileMode: 0o644}},
			Labels: map[string]string{"opengent.test": "registry"},
			WaitingFor: wait.ForHTTP("/v2/").WithPort("5000/tcp").WithStatusCodeMatcher(func(s int) bool { return s == http.StatusUnauthorized }).
				WithStartupTimeout(90 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start registry: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	port, err := ctr.MappedPort(ctx, "5000/tcp")
	if err != nil {
		t.Fatal(err)
	}
	host := "localhost:" + port.Port()

	env := newRegistryEnv(t, host, "http://"+host)
	env.cfg.TokenKeyFile, env.cfg.TokenCertFile = keyFile, certFile
	key, cert, _ := registry.LoadKeyPair(keyFile, certFile, false, time.Now())
	env.signer, _ = registry.NewSigner(key, cert, "opengent", "opengent-registry", clock.Real{})
	mk, _ := secret.ParseMasterKey(testMasterKey)
	box, _ := secret.New(mk)
	u, _ := url.Parse("http://" + host)
	env.svc = service.NewRegistryService(db, box, audit.NewRecorder(clock.Real{}), clock.Real{}, service.RegistryConfig{
		Enabled: true, Host: host, Namespace: "opengent", PullTokenTTL: 10 * time.Minute, RobotTokenTTL: 5 * time.Minute,
		RobotTTL: 60 * 24 * time.Hour, RobotRotateBefore: 30 * 24 * time.Hour,
	}, env.signer, registry.NewClient(u, nil), slog.New(slog.NewTextHandler(io.Discard, nil)))
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = testMasterKey
		cfg.Registry = env.cfg
	})
	h = c.h
	w := setupWorld(t, c)
	k8sA, k8sB := createTargetOfType(t, w.tenantA, "kubernetes"), createTargetOfType(t, w.tenantB, "kubernetes")
	dockerA := createTargetOfType(t, w.tenantA, "docker")
	userA, passA, err := env.svc.RobotCredential(ctx, w.tenantA, k8sA)
	if err != nil {
		t.Fatal(err)
	}
	userB, passB, err := env.svc.RobotCredential(ctx, w.tenantB, k8sB)
	if err != nil {
		t.Fatal(err)
	}
	repoA, _ := env.svc.Repository(w.tenantA, "java")
	repoA2, _ := env.svc.Repository(w.tenantA, "tools")
	repoB, _ := env.svc.Repository(w.tenantB, "java")
	ref := func(repo string) name.Reference {
		r, err := name.ParseReference(repo+":v1", name.Insecure)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	bearerAuth := func(tok string) remote.Option {
		return remote.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: tok}))
	}
	img, err := random.Image(1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := img.Digest()

	pushA, _, err := env.svc.IssuePushToken(w.tenantA, "java", "cib_test", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref(repoA), img, remote.WithContext(ctx), bearerAuth(pushA)); err != nil {
		t.Fatalf("push with build token: %v", err)
	}
	if err := remote.Write(ref(repoA2), img, remote.WithContext(ctx), bearerAuth(pushA)); err == nil {
		t.Fatal("build token pushed to another repository of the same tenant")
	}
	if err := remote.Write(ref(repoB), img, remote.WithContext(ctx), bearerAuth(pushA)); err == nil {
		t.Fatal("build token pushed to another tenant")
	}
	pushA2, _, _ := env.svc.IssuePushToken(w.tenantA, "tools", "cib_test2", 5*time.Minute)
	if err := remote.Write(ref(repoA2), img, remote.WithContext(ctx), bearerAuth(pushA2)); err != nil {
		t.Fatal(err)
	}
	img2, _ := random.Image(1024, 1)
	if err := remote.Write(ref(repoA), img2, remote.WithContext(ctx), remote.WithAuth(&authn.Basic{Username: userA, Password: passA})); err == nil {
		t.Fatal("robot credential pushed")
	}

	byDigest := func(repo string) name.Reference {
		r, err := name.ParseReference(repo+"@"+digest.String(), name.Insecure)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if _, err := remote.Image(byDigest(repoA), remote.WithContext(ctx), remote.WithAuth(&authn.Basic{Username: userA, Password: passA})); err != nil {
		t.Fatalf("tenant A robot pull: %v", err)
	}
	if _, err := remote.Image(byDigest(repoA), remote.WithContext(ctx), remote.WithAuth(&authn.Basic{Username: userB, Password: passB})); err == nil {
		t.Fatal("tenant B robot pulled tenant A image")
	}
	if _, err := remote.Image(byDigest(repoA), remote.WithContext(ctx)); err == nil {
		t.Fatal("anonymous pull accepted")
	}
	a, err := env.svc.PullAuthForInstance(ctx, sqlc.AgentInstance{
		ID: ids.New(ids.Instance), TenantID: w.tenantA, TargetID: pgtype.Text{String: dockerA, Valid: true}, Image: repoA + "@" + digest.String(),
	})
	if err != nil || a == nil || a.Token == "" {
		t.Fatalf("instance pull auth: %v %v", a, err)
	}
	if _, err := remote.Image(byDigest(repoA), remote.WithContext(ctx), bearerAuth(a.Token)); err != nil {
		t.Fatalf("instance token pull: %v", err)
	}
	if _, err := remote.Image(byDigest(repoA2), remote.WithContext(ctx), bearerAuth(a.Token)); err == nil {
		t.Fatal("instance token pulled another repository")
	}
	past, _ := registry.NewSigner(key, cert, "opengent", "opengent-registry", fixedNow(time.Now().Add(-time.Hour)))
	readA, _ := domain.RegistryPullAccessFor("opengent", w.tenantA, domain.RegistryImage{Repository: strings.TrimPrefix(repoA, host+"/")})
	expired, _, _ := past.Issue("instance:x", []domain.RegistryAccess{readA}, 10*time.Minute)
	if _, err := remote.Image(byDigest(repoA), remote.WithContext(ctx), bearerAuth(expired)); err == nil {
		t.Fatal("expired token accepted")
	}
	otherKey, otherCert, _ := registry.GenerateKeyPair("forged", time.Hour, time.Now())
	forger, _ := registry.NewSigner(otherKey, otherCert, "opengent", "opengent-registry", clock.Real{})
	forged, _, _ := forger.Issue("instance:x", []domain.RegistryAccess{readA}, 10*time.Minute)
	if _, err := remote.Image(byDigest(repoA), remote.WithContext(ctx), bearerAuth(forged)); err == nil {
		t.Fatal("token signed by an untrusted key accepted")
	}

	delA, _ := domain.RegistryDeleteAccess("opengent", w.tenantA, strings.TrimPrefix(repoA2, host+"/"))
	delTok, _, _ := env.signer.Issue("gc", []domain.RegistryAccess{delA}, time.Minute)
	client := registry.NewClient(u, nil)
	if err := client.DeleteManifest(ctx, strings.TrimPrefix(repoA, host+"/"), digest.String(), delTok); err == nil {
		t.Fatal("delete token for one repository deleted another")
	}
	if err := client.DeleteManifest(ctx, strings.TrimPrefix(repoA2, host+"/"), digest.String(), delTok); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.Image(byDigest(repoA2), remote.WithContext(ctx), remote.WithAuth(&authn.Basic{Username: userA, Password: passA})); err == nil {
		t.Fatal("deleted manifest still pullable")
	}
}

func mustBox(t *testing.T) *secret.Box {
	t.Helper()
	mk, err := secret.ParseMasterKey(testMasterKey)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New(mk)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

type fixedNow time.Time

func (f fixedNow) Now() time.Time { return time.Time(f) }

func layersJSON(i int) string {
	l := []map[string]any{
		{"digest": fmt.Sprintf("sha256:%064x", 0xbace), "size": 5 << 20, "base": true},
		{"digest": fmt.Sprintf("sha256:%064x", i+1), "size": 1 << 20, "base": false},
	}
	if i == 5 {
		l = append(l, map[string]any{"digest": fmt.Sprintf("sha256:%064x", 5), "size": 1 << 20, "base": false})
	}
	b, _ := json.Marshal(l)
	return string(b)
}
