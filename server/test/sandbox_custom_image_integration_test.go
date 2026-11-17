//go:build integration

// 沙箱目标上的自定义镜像（M7-8，plan-m7-sandbox-drivers.md 第六节、plan-custom-images 第十节）：使用自定义镜像的实例按目标
// 驱动的能力调度到 Vercel / Daytona 替身；镜像在平台仓库（替身仓库按控制面签发的令牌放行，令牌经真实的 token 接口以机器人
// 凭据换取）。Vercel：控制面拉取后推送到租户的 VCR，机器人凭据不出现在发给 Vercel 的请求中；Daytona：平台仓库以租户前缀
// 登记到组织，机器人凭据只能拉取本租户的镜像，轮换后更新条目；驱动不支持自定义镜像时不调度、指定时 custom_image_unsupported；
// 构建被回收后删除平台上的副本与模板记录。
package test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona/daytonatest"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// fakePlatformRegistry 是 token 鉴权的平台仓库替身：没有 Bearer 令牌时以 401 指向控制面的 token 接口，令牌按平台的签名
// 证书校验，只放行令牌授予的仓库与动作。测试经 admin 地址直接推送镜像（不经鉴权）。
type fakePlatformRegistry struct {
	srv, admin *httptest.Server
	host       string
	realm      atomic.Value // string
	mu         sync.Mutex
	subjects   []string
	setSigner  func(*registry.Signer)
	// api 是控制面的 HTTP 处理器：token 接口与仓库在同一地址上（ggcr 拒绝指向私有地址的其他 realm），与 Compose 中
	// Gateway 同时发布 /v2/ 与 /api/v1/registry/token 相同。
	api atomic.Value // http.Handler
}

func startFakePlatformRegistry(t *testing.T) *fakePlatformRegistry {
	t.Helper()
	inner := ggcrregistry.New()
	p := &fakePlatformRegistry{}
	var signer atomic.Pointer[registry.Signer]
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if h, ok := p.api.Load().(http.Handler); ok {
				h.ServeHTTP(w, r)
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		repo, action := registryRequestScope(r)
		challenge := func() {
			v := fmt.Sprintf(`Bearer realm=%q,service="opengent-registry"`, p.realm.Load())
			if repo != "" {
				v += fmt.Sprintf(`,scope="repository:%s:%s"`, repo, action)
			}
			w.Header().Set("WWW-Authenticate", v)
			w.WriteHeader(http.StatusUnauthorized)
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		s := signer.Load()
		if !ok || s == nil {
			challenge()
			return
		}
		claims, err := s.Verify(tok)
		if err != nil {
			challenge()
			return
		}
		if repo != "" && !registryGranted(claims.Access, repo, action) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errors":[{"code":"DENIED","message":"requested access to the resource is denied"}]}`))
			return
		}
		p.mu.Lock()
		p.subjects = append(p.subjects, claims.Subject)
		p.mu.Unlock()
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(p.srv.Close)
	p.admin = httptest.NewServer(inner)
	t.Cleanup(p.admin.Close)
	p.host = strings.TrimPrefix(p.srv.URL, "http://")
	p.setSigner = func(s *registry.Signer) { signer.Store(s) }
	return p
}

// registryRequestScope 从 /v2/<repo>/(manifests|blobs|tags)/… 中取出仓库名与需要的动作。
func registryRequestScope(r *http.Request) (string, string) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/v2/")
	if !ok || rest == "" {
		return "", ""
	}
	for _, kind := range []string{"/manifests/", "/blobs/", "/tags/"} {
		if i := strings.Index(rest, kind); i > 0 {
			action := domain.RegistryActionPull
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				action = domain.RegistryActionPush
			}
			return rest[:i], action
		}
	}
	return "", ""
}

func registryGranted(access []domain.RegistryAccess, repo, action string) bool {
	for _, a := range access {
		if a.Type == domain.RegistryResourceRepository && a.Name == repo {
			for _, x := range a.Actions {
				if x == action {
					return true
				}
			}
		}
	}
	return false
}

// push 经 admin 地址推送一个 linux/amd64 镜像到 repo，返回平台地址下按 digest 的引用。
func (p *fakePlatformRegistry) push(t *testing.T, repo string) string {
	t.Helper()
	img, err := random.Image(256, 1)
	require.NoError(t, err)
	cfg, err := img.ConfigFile()
	require.NoError(t, err)
	cfg.OS, cfg.Architecture = "linux", "amd64"
	img, err = mutate.ConfigFile(img, cfg)
	require.NoError(t, err)
	ref, err := name.ParseReference(strings.TrimPrefix(p.admin.URL, "http://")+"/"+repo+":build", name.Insecure)
	require.NoError(t, err)
	require.NoError(t, remote.Write(ref, img))
	dg, err := img.Digest()
	require.NoError(t, err)
	return p.host + "/" + repo + "@" + dg.String()
}

// canPull 报告以机器人凭据（经控制面的 token 接口换取令牌）能否读取 image。
func (p *fakePlatformRegistry) canPull(image, user, pass string) bool {
	ref, err := name.ParseReference(image, name.Insecure)
	if err != nil {
		return false
	}
	_, err = remote.Head(ref, remote.WithAuth(&authn.Basic{Username: user, Password: pass}))
	return err == nil
}

// customImagePlatform 是带平台仓库替身的生命周期平台：仓库地址为替身，token 接口经真实的 HTTP 服务提供。
type customImagePlatform struct {
	*lifecyclePlatform
	reg *fakePlatformRegistry
	env registryEnv
}

func startCustomImagePlatform(t *testing.T, mutate ...func(*config.Server)) *customImagePlatform {
	t.Helper()
	reg := startFakePlatformRegistry(t)
	env := newRegistryEnv(t, reg.host, "")
	reg.setSigner(env.signer)
	lp := startLifecyclePlatform(t, append([]func(*config.Server){func(cfg *config.Server) { cfg.Registry = env.cfg }}, mutate...)...)
	reg.api.Store(lp.built.Handler)
	reg.realm.Store(reg.srv.URL + "/api/v1/registry/token")
	return &customImagePlatform{lifecyclePlatform: lp, reg: reg, env: env}
}

// tenantRepo 是租户仓库中的镜像仓库名。
func tenantRepo(t *testing.T, tenantID, key string) string {
	t.Helper()
	repo, err := domain.RegistryTenantRepository("opengent", tenantID, key)
	require.NoError(t, err)
	return repo
}

// seedImage 新建租户 A 的公用镜像并写入一个以 ref 为产物的成功构建（linux/amd64），发布后返回镜像与构建 ID。
func (p *customImagePlatform) seedImage(t *testing.T, key, ref, runtimeID string) (string, string) {
	t.Helper()
	f := imageFixture{t: t, lp: p.lifecyclePlatform}
	img := f.createImage(key)
	build := ids.New(ids.CustomImageBuild)
	f.exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger,
	        status, image_ref, scan_status, verification_status, started_at, finished_at)
	        SELECT $1, $2, $3, 1, rv.id, rv.image_ref, 'linux/amd64', 'manual', 'succeeded', $4, 'passed', 'skipped', now(), now()
	        FROM runtime_versions rv WHERE rv.id = $5`, build, p.w.tenantA, img, ref, runtimeID)
	f.publish(img, 1)
	return img, build
}

func (p *customImagePlatform) allowSaaS(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	var planID string
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT plan_id FROM tenants WHERE id = $1`, p.w.tenantA).Scan(&planID)
	}))
	expect(t, p.c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": true}, bearer(p.w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		p.c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": false}, bearer(p.w.super))
	})
	expect(t, p.c.do(http.MethodGet, "/instance-classes", nil, bearer(p.w.adminA), tenantHeader(p.w.slugA)), http.StatusOK, "")
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: p.w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, p.w.tenantA)
		return err
	}))
}

// templateRecords 返回目标上的模板记录（名称 → 镜像）。
func templateRecords(t *testing.T, tenantID, targetID string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, db.WithScope(context.Background(), store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ListSandboxTemplates(context.Background(), sqlc.ListSandboxTemplatesParams{TenantID: tenantID, TargetID: targetID})
		for _, r := range rows {
			out[r.Name] = r.Image
		}
		return err
	}))
	return out
}

// pruneBuild 把构建标记为已回收（回收任务的结果；回收本身见 TestRegistryImageGC）。
func (p *customImagePlatform) pruneBuild(t *testing.T, buildID string) {
	t.Helper()
	imageFixture{t: t, lp: p.lifecyclePlatform}.exec(`UPDATE custom_image_builds SET status = 'pruned' WHERE id = $1`, buildID)
}

func TestSandboxCustomImageOnVercel(t *testing.T) {
	p := startCustomImagePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.EnrollPublicAddr, cfg.Tunnel.HubPublicAddr = "platform.opengent.test:8443", "platform.opengent.test:8444"
	})
	c, w := p.c, p.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	f := verceltest.New(t.TempDir())
	t.Cleanup(f.Close)
	rtID := useDefaultRuntime(t, c, w.super, pushFakeRuntimeImage(t, f))
	runtimeAddr, _ := startFakeRuntimeAgent(t, p.nodePlatform)
	startFakeVercelRuntime(t, p.lifecyclePlatform, f, runtimeAddr)
	driver := &vercel.Driver{
		HTTP: &http.Client{}, Registry: verceltest.Host(f.VCR), RegistryInsecure: true, PollInterval: 20 * time.Millisecond,
		ServerName: "localhost", PurgeWait: 5 * time.Second, Templates: p.built.Targets,
	}
	p.built.Lifecycle.Sandboxes.Drivers["vercel"] = driver
	p.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"vercel": driver})
	p.allowSaaS(t)

	r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, true, r.body["items"].([]any)[0].(map[string]any)["capabilities"].(map[string]any)["custom_image"])

	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "vercel", "type": "sandbox", "sandbox": map[string]any{
		"driver": "vercel", "hosting": "saas", "endpoint": "https://api.vercel.com", "max_concurrency": 4, "region": "US East",
		"data_processor": "Vercel Inc.", "acknowledge_data_processing": true, "options": map[string]any{"team_id": f.TeamID, "project_id": f.ProjectID},
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE target_sandbox_configs SET endpoint = $1 WHERE target_id = $2`, f.API.URL, target)
		return err
	}))
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": f.Token}, bearer(w.adminA), h), http.StatusOK, "")
	tv := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
	require.Equal(t, true, tv.body["sandbox"].(map[string]any)["capabilities"].(map[string]any)["custom_image"], tv.body)

	ref := p.reg.push(t, tenantRepo(t, w.tenantA, "tools"))
	img, build := p.seedImage(t, "tools", ref, rtID)

	// 成员选择自定义镜像：调度到 Vercel 目标（自有机器没有），控制面以机器人凭据从平台仓库拉取，推送到租户 VCR。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "vcl-img", "project_id": w.p1, "custom_image_id": img, "target_id": target},
		bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	running := p.waitState(t, id, "running")
	require.Equal(t, target, running.str("target_id"))
	require.Equal(t, build, running.str("custom_image_build_id"))
	digest := ref[strings.LastIndex(ref, "@")+1:]
	sb := f.Get(vercel.SandboxName(id))
	require.NotNil(t, sb)
	require.Equal(t, "acme/opengent/"+vercel.CustomRepository+"@"+digest, sb.CreateBody["image"])
	require.True(t, f.Pushed("acme/opengent/"+vercel.CustomRepository+"@"+digest))
	p.reg.mu.Lock()
	subjects := strings.Join(p.reg.subjects, ",")
	p.reg.mu.Unlock()
	require.Contains(t, subjects, w.tenantA+".", "the build was pulled with the tenant's robot credential")
	require.NotContains(t, fmt.Sprint(sb.CreateBody), "ogr_", "the robot credential never reaches Vercel")
	tpls := templateRecords(t, w.tenantA, target)
	tag := vercel.CustomRepository + ":ci-" + strings.TrimPrefix(digest, "sha256:")[:12]
	require.Equal(t, ref, tpls[tag], "the VCR copy is recorded as an image sync on the target: %v", tpls)

	// 构建被回收后（实例已删除）删除 VCR 中的副本与记录。
	expect(t, c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return p.instance(w.adminA, id).status == http.StatusNotFound })
	p.pruneBuild(t, build)
	require.NoError(t, p.built.Targets.SweepSandboxTemplates(ctx, time.Now()))
	_, ok := templateRecords(t, w.tenantA, target)[tag]
	require.False(t, ok, "the record of the pruned build is removed")
	vcrRef, err := name.ParseReference(verceltest.Host(f.VCR)+"/acme/opengent/"+vercel.CustomRepository+"@"+digest, name.Insecure)
	require.NoError(t, err)
	_, err = remote.Head(vcrRef, remote.WithAuth(&authn.Basic{Username: f.TeamID, Password: f.Token}))
	require.Error(t, err, "the VCR copy of the pruned build is deleted")
	require.Equal(t, 1, imageFixture{t: t, lp: p.lifecyclePlatform}.count(
		`SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'removeSandboxTemplate'`, w.tenantA))
}

// noCustomImages 让驱动声明不支持自定义镜像（模拟尚未开放的平台）。
type noCustomImages struct{ *daytona.Driver }

func (n noCustomImages) Capabilities() provider.Capabilities {
	c := n.Driver.Capabilities()
	c.CustomImage = false
	return c
}

func TestSandboxCustomImageOnDaytona(t *testing.T) {
	p := startCustomImagePlatform(t)
	c, w := p.c, p.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	rtID := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f := daytonatest.New()
	t.Cleanup(f.Close)
	// runner 拉取私有镜像：按登记的仓库条目的凭据经平台仓库的 token 接口换取令牌（真实拉取）。
	f.PrivatePrefix = p.reg.host + "/"
	f.PullAuth = func(image, user, pass string) bool { return p.reg.canPull(image, user, pass) }
	runtimeAddr, _ := startFakeRuntimeAgent(t, p.nodePlatform)
	startFakeDaytonaRuntime(t, p.lifecyclePlatform, f, runtimeAddr)
	daytonaDriver := &daytona.Driver{HTTP: f.Client(), PollInterval: 20 * time.Millisecond, Resolve: fakeDaytonaResolve, Templates: p.built.Targets}
	use := func(d sandbox.Driver) {
		p.built.Lifecycle.Sandboxes.Drivers["daytona"] = d
		p.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"daytona": d})
	}
	use(noCustomImages{daytonaDriver})
	p.allowSaaS(t)

	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "daytona", "type": "sandbox", "sandbox": map[string]any{
		"driver": "daytona", "hosting": "saas", "endpoint": f.Endpoint(), "max_concurrency": 4, "region": "us",
		"data_processor": "Daytona Platforms Inc.", "acknowledge_data_processing": true, "options": map[string]any{"region": "us"},
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	r = c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": daytonatest.Key}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, true, r.body["check"].(map[string]any)["ok"], r.body)

	ref := p.reg.push(t, tenantRepo(t, w.tenantA, "tools"))
	img, build := p.seedImage(t, "tools", ref, rtID)
	create := func(name string, withTarget bool) response {
		body := map[string]any{"name": name, "project_id": w.p1, "custom_image_id": img, "instance_class": "small-1c2g"}
		if withTarget {
			body["target_id"] = target
		}
		return c.do(http.MethodPost, "/instances", body, bearer(w.memberA), h)
	}

	// 驱动不支持自定义镜像：指定该目标时 custom_image_unsupported；不指定时不调度到它（NO_CAPACITY，消息写明自定义镜像）。
	r = create("dtn-unsupported", true)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	require.Equal(t, "custom_image_unsupported", r.body["error"].(map[string]any)["details"].(map[string]any)["reason"])
	r = create("dtn-skipped", false)
	expect(t, r, http.StatusAccepted, "")
	failed := p.waitState(t, instOf(r)["id"].(string), "failed")
	require.Equal(t, "NO_CAPACITY", failed.str("status_reason"))
	require.Contains(t, failed.str("status_message"), "custom image")

	// 驱动支持：平台仓库以租户前缀登记到组织，snapshot 由构建准备，实例运行。
	use(daytonaDriver)
	r = create("dtn-img", false)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	running := p.waitState(t, id, "running")
	require.Equal(t, target, running.str("target_id"))
	f.Mu.Lock()
	require.Len(t, f.Registries, 1)
	entry := *f.Registries[0]
	f.Mu.Unlock()
	scope := p.reg.host + "/" + strings.TrimSuffix(mustTenantPrefix(t, w.tenantA), "/")
	require.Equal(t, scope, entry.URL)
	require.Equal(t, daytona.RegistryName(scope), entry.Name)
	require.True(t, strings.HasPrefix(entry.Username, w.tenantA+"."), entry.Username)
	snap, _, _, _ := daytona.SnapshotName(ref, "us", provider.Resources{CPUMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30})
	require.Equal(t, ref, templateRecords(t, w.tenantA, target)[snap])

	// 凭据范围：登记的机器人凭据能拉取本租户的镜像，不能拉取其他租户的镜像。
	require.True(t, p.reg.canPull(ref, entry.Username, entry.Password))
	otherRef := p.reg.push(t, tenantRepo(t, w.tenantB, "tools"))
	require.False(t, p.reg.canPull(otherRef, entry.Username, entry.Password), "tenant A's robot cannot pull tenant B's image")

	// 轮换：当前机器人凭据剩余不足 30 天时，下一次启动签发新凭据并更新组织中的条目（旧凭据保留到自身过期）。
	imageFixture{t: t, lp: p.lifecyclePlatform}.exec(
		`UPDATE registry_robot_credentials SET expires_at = now() + interval '1 day' WHERE tenant_id = $1 AND target_id = $2`, w.tenantA, target)
	r = create("dtn-rotated", false)
	expect(t, r, http.StatusAccepted, "")
	rotatedID := instOf(r)["id"].(string)
	p.waitState(t, rotatedID, "running")
	f.Mu.Lock()
	require.Len(t, f.Registries, 1, "the entry is updated in place")
	rotated := *f.Registries[0]
	f.Mu.Unlock()
	require.NotEqual(t, entry.Username, rotated.Username)
	require.True(t, p.reg.canPull(ref, rotated.Username, rotated.Password))
	require.True(t, p.reg.canPull(ref, entry.Username, entry.Password), "the previous credential stays valid until it expires")

	// 回收：仍有沙箱由该 snapshot 创建时保留（记录原因，之后重试）；实例删除后删除 snapshot 与记录。
	p.pruneBuild(t, build)
	require.NoError(t, p.built.Targets.SweepSandboxTemplates(ctx, time.Now()))
	var status, errText string
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT status, error FROM sandbox_templates WHERE tenant_id = $1 AND target_id = $2 AND name = $3`,
			w.tenantA, target, snap).Scan(&status, &errText)
	}))
	require.Equal(t, "failed", status)
	require.Contains(t, errText, "still used")
	for _, iid := range []string{id, rotatedID} {
		expect(t, c.do(http.MethodDelete, "/instances/"+iid+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
		eventually(t, "instance purged", func() bool { return p.instance(w.adminA, iid).status == http.StatusNotFound })
	}
	// 失败的清理 24 小时后重试。
	require.NoError(t, p.built.Targets.SweepSandboxTemplates(ctx, time.Now().Add(25*time.Hour)))
	_, ok := templateRecords(t, w.tenantA, target)[snap]
	require.False(t, ok)
	f.Mu.Lock()
	for _, s := range f.Snapshots {
		require.NotEqual(t, snap, s.Name, "the snapshot of the pruned build is deleted")
	}
	f.Mu.Unlock()
}

func mustTenantPrefix(t *testing.T, tenantID string) string {
	t.Helper()
	prefix, err := domain.RegistryTenantPrefix("opengent", tenantID)
	require.NoError(t, err)
	return prefix
}
