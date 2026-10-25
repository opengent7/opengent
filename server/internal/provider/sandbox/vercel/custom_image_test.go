package vercel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
)

func TestSourceLayerFailureRedactsRegistryPasswordBeforeRecording(t *testing.T) {
	x := setup(t)
	p := newPrivateRegistry(t)
	image, _ := p.push(t, "amd64")
	auth := robotAuth(p)
	ref, err := name.ParseReference(image, name.Insecure)
	require.NoError(t, err)
	img, err := remote.Image(ref, remote.WithAuth(&authn.Basic{Username: auth.Username, Password: auth.Password}))
	require.NoError(t, err)
	manifest, err := img.Manifest()
	require.NoError(t, err)
	require.NotEmpty(t, manifest.Layers)
	layerPath := "/blobs/" + manifest.Layers[0].Digest.String()
	x.d.HTTP.Transport = responseTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == verceltest.Host(p.srv) && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, layerPath) {
			_, password, _ := r.BasicAuth()
			raw, marshalErr := json.Marshal(map[string]any{
				"errors": []map[string]string{{"code": "DENIED", "message": "rejected " + password}},
			})
			if marshalErr != nil {
				return nil, marshalErr
			}
			return &http.Response{
				StatusCode: http.StatusForbidden, Header: http.Header{},
				Body: io.NopCloser(strings.NewReader(string(raw))),
			}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})
	_, err = x.d.syncImage(context.Background(), x.target, image, auth)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), auth.Password)
	assert.Contains(t, err.Error(), "[redacted]")
	x.rec.mu.Lock()
	defer x.rec.mu.Unlock()
	require.NotEmpty(t, x.rec.recs)
	last := x.rec.recs[len(x.rec.recs)-1]
	assert.Equal(t, "failed", last.Status)
	assert.NotContains(t, last.Error, auth.Password)
	assert.Contains(t, last.Error, "[redacted]")
}

// privateRegistry 是要求 Basic 认证的源仓库（模拟平台仓库：只有机器人凭据能拉取），记录收到的认证用户。
type privateRegistry struct {
	srv  *httptest.Server
	mu   sync.Mutex
	seen []string
}

const robotUser, robotPass = "tnt_1.rrc_1", "ogr_secret" //nolint:gosec // 测试凭据

func newPrivateRegistry(t *testing.T) *privateRegistry {
	t.Helper()
	p := &privateRegistry{}
	reg := registry.New()
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != robotUser || pass != robotPass {
			w.Header().Set("WWW-Authenticate", `Basic realm="platform"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		p.mu.Lock()
		p.seen = append(p.seen, user)
		p.mu.Unlock()
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

// push 推送一个指定架构的镜像到租户仓库，返回按 digest 的引用与 digest。
func (p *privateRegistry) push(t *testing.T, arch string) (string, string) {
	t.Helper()
	img, err := random.Image(256, 1)
	require.NoError(t, err)
	cfg, err := img.ConfigFile()
	require.NoError(t, err)
	cfg.OS, cfg.Architecture = "linux", arch
	img, err = mutate.ConfigFile(img, cfg)
	require.NoError(t, err)
	host := verceltest.Host(p.srv)
	tag, err := name.ParseReference(host+"/opengent/t-tnt1/img:staging", name.Insecure)
	require.NoError(t, err)
	require.NoError(t, remote.Write(tag, img, remote.WithAuth(&authn.Basic{Username: robotUser, Password: robotPass})))
	dg, err := img.Digest()
	require.NoError(t, err)
	return host + "/opengent/t-tnt1/img@" + dg.String(), dg.String()
}

func robotAuth(p *privateRegistry) *provider.RegistryAuth {
	host := verceltest.Host(p.srv)
	return &provider.RegistryAuth{Server: host, Username: robotUser, Password: robotPass, Scope: host + "/opengent/t-tnt1"}
}

// 自定义镜像（M7-8）：控制面以机器人凭据从平台仓库拉取构建，用目标的 Token 推送到租户 VCR 的 opengent-images；沙箱按
// digest 引用它；机器人凭据不出现在发给 Vercel 的任何请求中。
func TestEnsurePushesTheCustomImageBuildToTheTeamVCR(t *testing.T) {
	x := setup(t)
	p := newPrivateRegistry(t)
	image, digest := p.push(t, "amd64")
	ctx := context.Background()
	req := x.req("ins_01CUS", "ogi_1")
	req.Image, req.RegistryAuth = image, robotAuth(p)

	// 没有凭据时拉取失败，错误标记为镜像准备失败（控制器据此给出 IMAGE_PREPARE_FAILED）。
	anon := req
	anon.RegistryAuth = nil
	err := x.d.Ensure(ctx, x.target, anon)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), provider.CodeImagePrepareFailed+":"), err.Error())
	assert.Nil(t, x.f.Get("og-01CUS"), "no sandbox is created without the image")

	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	tag := "ci-" + strings.TrimPrefix(digest, "sha256:")[:12]
	assert.True(t, x.f.Pushed("acme/opengent/"+CustomRepository+"@"+digest), "the build is copied to the team's VCR by digest")
	assert.True(t, x.f.Pushed("acme/opengent/"+CustomRepository+":"+tag))
	assert.False(t, x.f.Pushed("acme/opengent/"+RuntimeRepository+"@"+digest))
	sb := x.f.Get("og-01CUS")
	require.NotNil(t, sb)
	assert.Equal(t, "acme/opengent/"+CustomRepository+"@"+digest, sb.CreateBody["image"])
	p.mu.Lock()
	assert.NotEmpty(t, p.seen, "the control plane pulled with the robot credential")
	p.mu.Unlock()
	for _, c := range x.f.Calls() {
		assert.NotContains(t, c, robotPass)
	}
	assert.NotContains(t, fmt.Sprint(sb.CreateBody), robotPass, "the robot credential never leaves the control plane")
	assert.NotContains(t, fmt.Sprint(sb.CreateBody), robotUser)
	x.rec.mu.Lock()
	last := x.rec.recs[len(x.rec.recs)-1]
	x.rec.mu.Unlock()
	assert.Equal(t, sandbox.Template{Name: CustomRepository + ":" + tag, Image: image, Status: "ready"}, last)

	// 同一构建在第二个实例上不再推送。
	before := len(x.rec.statuses())
	req2 := x.req("ins_01CUT", "ogi_2")
	req2.Image, req2.RegistryAuth = image, robotAuth(p)
	require.NoError(t, x.d.Ensure(ctx, x.target, req2))
	assert.Equal(t, []string{"ready"}, x.rec.statuses()[before:])

	// 构建被回收后删除 VCR 中的副本；再次删除视为成功。
	require.NoError(t, x.d.RemoveTemplate(ctx, x.target, last))
	assert.False(t, vcrHas(t, x, CustomRepository+"@"+digest))
	require.NoError(t, x.d.RemoveTemplate(ctx, x.target, last))
	// Runtime 镜像的记录不随构建回收删除。
	require.NoError(t, x.d.RemoveTemplate(ctx, x.target, sandbox.Template{Name: RuntimeRepository + ":rt-abc"}))
}

func TestCustomImageMustBeAMD64(t *testing.T) {
	x := setup(t)
	p := newPrivateRegistry(t)
	image, _ := p.push(t, "arm64")
	req := x.req("ins_01ARM", "ogi_1")
	req.Image, req.RegistryAuth = image, robotAuth(p)
	err := x.d.Ensure(context.Background(), x.target, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only runs linux/amd64")
	assert.True(t, strings.HasPrefix(err.Error(), provider.CodeImagePrepareFailed+":"))
}

func TestCustomImageCapability(t *testing.T) {
	assert.True(t, sandbox.CapabilitiesFor(&Driver{}, sandbox.Target{Driver: "vercel"}).CustomImage)
}

// vcrHas 报告 VCR 是否仍能读到 ref（<repo>@<digest>，在本 team / project 下）。
func vcrHas(t *testing.T, x *fixture, ref string) bool {
	t.Helper()
	r, err := name.ParseReference(verceltest.Host(x.f.VCR)+"/acme/opengent/"+ref, name.Insecure)
	require.NoError(t, err)
	_, err = remote.Head(r, remote.WithAuth(&authn.Basic{Username: x.f.TeamID, Password: x.f.Token}))
	return err == nil
}
