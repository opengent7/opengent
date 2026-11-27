//go:build integration

// 自定义镜像构建流水线（CI3，plan-custom-images.md 第四节）：构建排队（River）→ 选择构建机（资源池中的构建机角色、
// gVisor）→ Node Agent 执行（fake BuildKit 生成产物）→ 推送到真实 Distribution 仓库的 staging 标签 → 状态 built、
// 日志可读（JSON 与 SSE）；取消；跨租户 404、无权限 403；非超级管理员不能设置构建机角色。
package test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/nodeagent"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// tokenRegistry 是以平台令牌鉴权的 Distribution 仓库容器（与 CI2 的测试相同的配置）。
type tokenRegistry struct {
	host              string
	keyFile, certFile string
	signer            *registry.Signer
}

func startTokenRegistry(t *testing.T) tokenRegistry {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	r := tokenRegistry{keyFile: filepath.Join(dir, "token.key"), certFile: filepath.Join(dir, "token.crt")}
	key, cert, err := registry.LoadKeyPair(r.keyFile, r.certFile, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.signer, err = registry.NewSigner(key, cert, "opengent", "opengent-registry", clock.Real{}); err != nil {
		t.Fatal(err)
	}
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        registryImage,
			ExposedPorts: []string{"5000/tcp"},
			Env: map[string]string{
				"REGISTRY_AUTH":                      "token",
				"REGISTRY_AUTH_TOKEN_REALM":          "http://localhost:1/api/v1/registry/token",
				"REGISTRY_AUTH_TOKEN_SERVICE":        "opengent-registry",
				"REGISTRY_AUTH_TOKEN_ISSUER":         "opengent",
				"REGISTRY_AUTH_TOKEN_ROOTCERTBUNDLE": "/auth/token.crt",
				"REGISTRY_STORAGE_DELETE_ENABLED":    "true",
			},
			Files:  []testcontainers.ContainerFile{{HostFilePath: r.certFile, ContainerFilePath: "/auth/token.crt", FileMode: 0o644}},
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
	r.host = "localhost:" + port.Port()
	return r
}

// auth 返回只授予 repo 指定动作的令牌认证。
func (r tokenRegistry) auth(t *testing.T, repo string, actions ...string) remote.Option {
	t.Helper()
	tok, _, err := r.signer.Issue("test", []domain.RegistryAccess{{Type: domain.RegistryResourceRepository, Name: repo, Actions: actions}}, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return remote.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: tok}))
}

// fakeBuildKit 代替 rootless BuildKit 容器：在基础镜像上追加一层；block 时等待取消。
type fakeBuildKit struct {
	block atomic.Bool
	runs  atomic.Int32
}

func (f *fakeBuildKit) RunBuild(ctx context.Context, spec docker.BuildSpec, log io.Writer) error {
	f.runs.Add(1)
	if err := spec.BeforeStart(ctx, netip.Addr{}); err != nil {
		return err
	}
	df, err := os.ReadFile(filepath.Join(spec.ContextDir, "Dockerfile"))
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(log, "#1 [internal] load build definition from Dockerfile (%d bytes)\n#2 RUN apt-get install postgresql-client\n", len(df))
	if f.block.Load() {
		<-ctx.Done()
		return context.Cause(ctx)
	}
	idx, err := layout.ImageIndexFromPath(spec.BaseDir)
	if err != nil {
		return err
	}
	h, _ := v1.NewHash(spec.BaseDigest)
	base, err := idx.Image(h)
	if err != nil {
		return err
	}
	l, _ := random.Layer(4096, "application/vnd.oci.image.layer.v1.tar+gzip")
	out, err := mutate.AppendLayers(base, l)
	if err != nil {
		return err
	}
	lp, err := layout.Write(spec.OutputDir, empty.Index)
	if err != nil {
		return err
	}
	return lp.AppendImage(out)
}

func (f *fakeBuildKit) CleanupBuild(context.Context, string) error   { return nil }
func (f *fakeBuildKit) ListBuilds(context.Context) ([]string, error) { return nil, nil }

// stubProvider 让 nodeagent.Agent 作为构建机运行（没有实例）。
type stubProvider struct{}

func (stubProvider) Ensure(context.Context, docker.Spec) error         { return errors.New("not used") }
func (stubProvider) Stop(context.Context, string, time.Duration) error { return nil }
func (stubProvider) Delete(context.Context, string, bool) error        { return nil }
func (stubProvider) Status(_ context.Context, id string) (docker.Status, error) {
	return docker.Status{InstanceID: id, State: docker.StateMissing}, nil
}
func (stubProvider) List(context.Context) ([]docker.Status, error) { return nil, nil }
func (stubProvider) Dial(context.Context, string, uint32) (net.Conn, error) {
	return nil, os.ErrNotExist
}

func (stubProvider) Info(context.Context) (docker.Capacity, error) {
	return docker.Capacity{CPUMillis: 8000, MemoryBytes: 16 << 30, SandboxRuntimes: []string{"runc", "runsc"}}, nil
}
func (stubProvider) RunningUsage(context.Context) (int64, int64, int, error) { return 0, 0, 0, nil }
func (stubProvider) ExternalUsage(context.Context) (int64, int64, error)     { return 0, 0, nil }

// runBuilderNode 注册并运行一个构建机节点（真实的 nodeagent.Agent，构建步骤由 kit 代替）。
func runBuilderNode(t *testing.T, np *nodePlatform, token string, kit nodeagent.Builder, scanner ...nodeagent.Scanner) string {
	t.Helper()
	agent := nodeagent.New(stubProvider{}, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	work := t.TempDir()
	// 构建机上已有的漏洞库（不下载）：控制面在测试中不配置漏洞库来源。
	seedTrivyDB(t, filepath.Join(work, "trivy", "db"))
	var sc nodeagent.Scanner = &fakeScanner{}
	if len(scanner) > 0 {
		sc = scanner[0]
	}
	agent.SetBuilder(nodeagent.BuildOptions{Builder: kit, Scanner: sc, WorkDir: work})
	info := &tunnelv1.NodeInfo{
		Hostname: "builder-1", AgentVersion: "0.1.0-test", Os: "linux", Arch: "amd64", SandboxRuntimes: []string{"runc", "runsc"},
		CgroupVersion: "2", Capacity: &tunnelv1.Resources{CpuMillis: 8000, MemoryBytes: 16 << 30},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e, err := tunnel.Enroll(ctx, np.enrollAddr, "localhost", tunnel.CertificateFingerprint(np.built.CA.Certificate()), token, info)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	tun := tunnel.NewAgent(tunnel.AgentConfig{
		Address: np.hubAddr, ServerName: "localhost", CA: e.CA, Certs: tunnel.NewMemoryCertStore(e.Cert),
		Node: func() *tunnelv1.NodeInfo { return info }, Heartbeat: agent.Heartbeat, Handler: agent, Dial: agent.Dial,
		Backoff: tunnel.Backoff{Initial: 50 * time.Millisecond, Max: 300 * time.Millisecond}, Logger: discard,
	})
	agent.SetSender(tun)
	actx, acancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = tun.Run(actx); close(done) }()
	t.Cleanup(func() { acancel(); <-done; agent.Wait() })
	return e.NodeID
}

// platformRow 在平台作用域中读取一行（构建记录、用量与审计受 RLS 保护）。
func platformRow(query string, args ...any) pgx.Row {
	return rowFunc(func(dest ...any) error {
		return db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(context.Background(), query, args...).Scan(dest...)
		})
	})
}

type rowFunc func(dest ...any) error

func (f rowFunc) Scan(dest ...any) error { return f(dest...) }

func platformExec(query string, args ...any) (pgconn.CommandTag, error) {
	var tag pgconn.CommandTag
	err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var err error
		tag, err = tx.Exec(context.Background(), query, args...)
		return err
	})
	return tag, err
}

func TestCustomImageBuildPipeline(t *testing.T) {
	reg := startTokenRegistry(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ImageBuild.Enabled = true
		cfg.ImageBuild.RequireSandboxedBuilders = true
		cfg.Registry = config.Registry{
			Enabled: true, Host: reg.host, Namespace: "opengent", Service: "opengent-registry", Issuer: "opengent",
			TokenKeyFile: reg.keyFile, TokenCertFile: reg.certFile, PullTokenTTL: 10 * time.Minute, RobotTokenTTL: 5 * time.Minute,
			RobotTTL: 60 * 24 * time.Hour, RobotRotateBefore: 30 * 24 * time.Hour,
		}
	})
	c, w := lp.c, lp.w
	hA, hB, ph := tenantHeader(w.slugA), tenantHeader(w.slugB), tenantHeader("platform-pool")

	// 基础 Runtime 镜像放在平台仓库的 platform 命名空间，按 digest 登记为默认版本。
	baseImg, err := random.Image(2048, 2)
	if err != nil {
		t.Fatal(err)
	}
	baseTag, _ := name.NewTag(reg.host + "/opengent/platform/runtime:test")
	if err := remote.Write(baseTag, baseImg, reg.auth(t, "opengent/platform/runtime", "push", "pull")); err != nil {
		t.Fatal(err)
	}
	baseDigest, _ := baseImg.Digest()
	useDefaultRuntime(t, c, w.super, reg.host+"/opengent/platform/runtime@"+baseDigest.String())

	// 构建机：资源池中的 Docker 机器，只有超级管理员能设置角色。
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "builder-" + w.slugA, "type": "docker"}, bearer(w.super), ph).str("id")
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"role": "bogus"}, bearer(w.super), ph), http.StatusBadRequest, "INVALID_ARGUMENT")
	r := c.do(http.MethodPatch, "/targets/"+target, map[string]any{"role": "builder"}, bearer(w.super), ph)
	expect(t, r, http.StatusOK, "")
	if r.str("role") != "builder" {
		t.Fatalf("target role: %v", r.body)
	}
	tenantTarget := c.do(http.MethodPost, "/targets", map[string]any{"name": "host-" + w.slugA, "type": "docker"}, bearer(w.adminA), hA).str("id")
	expect(t, c.do(http.MethodPatch, "/targets/"+tenantTarget, map[string]any{"build_enabled": true}, bearer(w.adminA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/targets/"+tenantTarget, map[string]any{"role": "builder"}, bearer(w.super), hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	kit := &fakeBuildKit{}
	token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.super), ph).str("token")
	nodeID := runBuilderNode(t, lp.nodePlatform, token, kit)

	spec := map[string]any{
		"version": 1, "apt": []string{"postgresql-client"}, "npm": []string{"pnpm@9.15.0"},
		"files": []map[string]any{{"path": "/etc/pip.conf", "content": "[global]\n"}},
	}
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "java", "name": "Java", "spec": spec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	image := r.str("id")
	r = c.do(http.MethodPost, "/custom-images/"+image+":build", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	build := r.str("id")

	waitBuild := func(id string, want ...string) response {
		t.Helper()
		var last response
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			last = c.do(http.MethodGet, "/custom-image-builds/"+id, nil, bearer(w.adminA), hA)
			for _, s := range want {
				if last.str("status") == s {
					return last
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("build %s did not reach %v: %v", id, want, last.body)
		return last
	}
	// CI4：推送后按扫描策略判定；租户公用镜像没有设置验证项目，扫描通过后直接 succeeded。
	r = waitBuild(build, domain.BuildSucceeded, domain.BuildFailed, domain.BuildRejected)
	if r.str("status") != domain.BuildSucceeded || r.str("scan_status") != domain.ScanPassed || r.str("verification_status") != domain.VerificationSkipped {
		t.Fatalf("build failed: %v", r.body)
	}
	repo := "opengent/t-" + strings.ToLower(strings.TrimPrefix(w.tenantA, "tnt_")) + "/java"
	ref := r.str("image_ref")
	if !strings.HasPrefix(ref, reg.host+"/"+repo+"@sha256:") || r.body["added_bytes"].(float64) <= 0 || r.str("started_at") == "" ||
		r.str("finished_at") == "" || r.str("error_code") != "" {
		t.Fatalf("built: %v", r.body)
	}
	// 产物在租户仓库的 staging 标签上（digest 与记录一致），推送令牌只对该仓库。
	tag, _ := name.NewTag(reg.host + "/" + repo + ":" + domain.StagingTag(build))
	desc, err := remote.Head(tag, reg.auth(t, repo, "pull"))
	if err != nil || reg.host+"/"+repo+"@"+desc.Digest.String() != ref {
		t.Fatalf("staging tag: %v %v", desc, err)
	}
	if kit.runs.Load() != 1 {
		t.Fatalf("builder runs: %d", kit.runs.Load())
	}
	var builderNode string
	var layers []byte
	if err := platformRow(`SELECT builder_node_id, layers FROM custom_image_builds WHERE id = $1`, build).Scan(&builderNode, &layers); err != nil {
		t.Fatal(err)
	}
	if builderNode != nodeID || !strings.Contains(string(layers), `"base": true`) && !strings.Contains(string(layers), `"base":true`) {
		t.Fatalf("builder %s layers %s", builderNode, layers)
	}
	var usage float64
	if err := platformRow(`SELECT coalesce(sum(value), -1) FROM usage_events WHERE kind = 'image_build' AND instance_id = $1`, build).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	if usage < 0 {
		t.Fatal("build usage event missing")
	}

	// 日志：JSON 分页与 SSE。
	r = c.do(http.MethodGet, "/custom-image-builds/"+build+"/logs", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	var text strings.Builder
	for _, it := range r.body["items"].([]any) {
		text.WriteString(it.(map[string]any)["text"].(string))
	}
	for _, want := range []string{"[prepare] pulling base image", "RUN apt-get install postgresql-client", "[smoke] ok", "[scan] scanning", "[publish] pushed"} {
		if !strings.Contains(text.String(), want) {
			t.Fatalf("log lacks %q:\n%s", want, text.String())
		}
	}
	if r.body["complete"] != true || r.str("status") != domain.BuildSucceeded {
		t.Fatalf("log page: %v", r.body)
	}
	chunks := len(r.body["items"].([]any))
	r = c.do(http.MethodGet, "/custom-image-builds/"+build+"/logs?limit=1", nil, bearer(w.adminA), hA)
	if items := r.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["seq"].(float64) != 0 || r.body["next_seq"].(float64) != 0 {
		t.Fatalf("paged logs: %v", r.body)
	}
	r = c.do(http.MethodGet, fmt.Sprintf("/custom-image-builds/%s/logs?after_seq=%d", build, chunks-1), nil, bearer(w.adminA), hA)
	if items := r.body["items"].([]any); len(items) != 0 || r.body["complete"] != true {
		t.Fatalf("logs after the last chunk: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/custom-image-builds/"+build+"/logs?after_seq=-2", nil, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	srv := httptest.NewServer(c.h)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/custom-image-builds/"+build+"/logs?follow=true", nil)
	req.Header.Set("Authorization", "Bearer "+w.adminA)
	req.Header.Set("X-OpenGent-Tenant", w.slugA)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(bufio.NewReader(resp.Body))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") ||
		!strings.Contains(string(body), "event: log") || !strings.Contains(string(body), "event: end\ndata: {\"status\":\"succeeded\"") {
		t.Fatalf("sse %d %s:\n%s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}

	// 权限：其他租户 404；项目管理员（能看到租户公用镜像，但不能管理）403；审计写入。
	expect(t, c.do(http.MethodGet, "/custom-image-builds/"+build+"/logs", nil, bearer(w.memberB), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/custom-image-builds/"+build+"/logs", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+build+":cancel", nil, bearer(w.memberB), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/custom-image-builds/"+build+"/logs", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+build+":cancel", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	// 已结束的构建不能取消。
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+build+":cancel", nil, bearer(w.adminA), hA), http.StatusConflict, "INVALID_STATE")
	var audits int
	if err := platformRow(`SELECT count(*) FROM audit_logs WHERE resource_id = $1 AND action IN ('getCustomImageBuildLogs', 'dispatchCustomImageBuild', 'finishCustomImageBuild')`, build).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits < 3 {
		t.Fatalf("audit entries: %d", audits)
	}

	// 取消进行中的构建：构建机终止并回报 cancelled。
	kit.block.Store(true)
	r = c.do(http.MethodPost, "/custom-images/"+image+":build", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	second := r.str("id")
	waitBuild(second, domain.BuildBuilding)
	r = c.do(http.MethodPost, "/custom-image-builds/"+second+":cancel", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	r = waitBuild(second, domain.BuildCancelled, domain.BuildFailed)
	if r.str("status") != domain.BuildCancelled {
		t.Fatalf("cancel: %v", r.body)
	}

	// 排队中的构建（并发上限 1 时第二个构建排队）可以直接取消。
	r = c.do(http.MethodPost, "/custom-images/"+image+":build", nil, bearer(w.adminA), hA)
	third := r.str("id")
	waitBuild(third, domain.BuildBuilding)
	img2 := c.do(http.MethodPost, "/custom-images", map[string]any{"key": "tools", "name": "Tools", "spec": spec}, bearer(w.adminA), hA).str("id")
	fourth := c.do(http.MethodPost, "/custom-images/"+img2+":build", nil, bearer(w.adminA), hA).str("id")
	time.Sleep(time.Second)
	if s := c.do(http.MethodGet, "/custom-image-builds/"+fourth, nil, bearer(w.adminA), hA).str("status"); s != domain.BuildQueued {
		t.Fatalf("tenant concurrency 1: second build is %s", s)
	}
	r = c.do(http.MethodPost, "/custom-image-builds/"+fourth+":cancel", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	if r.str("status") != domain.BuildCancelled {
		t.Fatalf("queued cancel: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+third+":cancel", nil, bearer(w.adminA), hA), http.StatusAccepted, "")
	waitBuild(third, domain.BuildCancelled)

	// 本月构建分钟配额用尽时拒绝排队（QUOTA_EXCEEDED）。
	if _, err := platformExec(`UPDATE tenants SET quota_overrides = quota_overrides || '{"image_build_minutes": 0}'::jsonb WHERE id = $1`, w.tenantA); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPost, "/custom-images/"+image+":build", nil, bearer(w.adminA), hA), http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
}
