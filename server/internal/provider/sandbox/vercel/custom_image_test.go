package vercel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
)

func TestSourceLayerFailureRedactsRegistryPasswordBeforeRecording(t *testing.T) {
	t.Parallel()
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

func TestEnsurePushesTheCustomImageBuildToTheTeamVCR(t *testing.T) {
	t.Parallel()
	x := setup(t)
	p := newPrivateRegistry(t)
	image, digest := p.push(t, "amd64")
	ctx := context.Background()
	req := x.req("ins_01CUS", "ogi_1")
	req.Image, req.RegistryAuth = image, robotAuth(p)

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
	require.Contains(t, last.ResourceID, digest)
	assert.Equal(t, CustomRepository+":"+tag, last.Name)
	assert.Equal(t, image, last.Image)
	assert.Equal(t, "ready", last.Status)
	assert.Empty(t, last.Error)

	before := len(x.rec.statuses())
	req2 := x.req("ins_01CUT", "ogi_2")
	req2.Image, req2.RegistryAuth = image, robotAuth(p)
	require.NoError(t, x.d.Ensure(ctx, x.target, req2))
	assert.Equal(t, []string{"ready"}, x.rec.statuses()[before:])
	assert.Empty(t, x.rec.recs[before].ResourceID, "reuse alone must not confer ownership")

	require.NoError(t, x.d.RemoveTemplate(ctx, x.target, last))
	assert.False(t, vcrHas(t, x, CustomRepository+"@"+digest))
	require.NoError(t, x.d.RemoveTemplate(ctx, x.target, last))
	require.NoError(t, x.d.RemoveTemplate(ctx, x.target, sandbox.Template{Name: RuntimeRepository + ":rt-abc"}))
}

func TestCustomImageMustBeAMD64(t *testing.T) {
	t.Parallel()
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

type imageWaiter struct {
	context.Context
	joined chan struct{}
	once   sync.Once
}

func (w *imageWaiter) Done() <-chan struct{} {
	w.once.Do(func() { close(w.joined) })
	return w.Context.Done()
}

func TestSyncImageIsolatesCredentialsAndCancellation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"rotated-key", "robot", "cancel-first"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			var blocked atomic.Bool
			started, release := make(chan struct{}), make(chan struct{})
			x.intercept(t, func(_ http.ResponseWriter, r *http.Request) bool {
				if strings.HasPrefix(r.URL.Path, "/v2/teams/") && blocked.CompareAndSwap(false, true) {
					close(started)
					<-release
				}
				return false
			})
			first, cancel := context.WithCancel(t.Context())
			defer cancel()
			var auth *provider.RegistryAuth
			if mode == "robot" {
				p := newPrivateRegistry(t)
				x.image, _ = p.push(t, "amd64")
				auth = robotAuth(p)
			}
			lead := make(chan error, 1)
			go func() {
				_, err := x.d.syncImage(first, x.target, x.image, auth)
				lead <- err
			}()
			<-started
			other := x.target
			if mode == "rotated-key" {
				other.APIKey = "invalid"
			}
			waiter := &imageWaiter{Context: t.Context(), joined: make(chan struct{})}
			follow := make(chan error, 1)
			go func() {
				_, err := x.d.syncImage(waiter, other, x.image, nil)
				follow <- err
			}()
			<-waiter.joined
			if mode == "cancel-first" {
				cancel()
			}
			close(release)
			leadErr, followErr := <-lead, <-follow
			if mode == "cancel-first" {
				require.ErrorIs(t, leadErr, context.Canceled)
				require.NoError(t, followErr)
				require.Equal(t, 1, countCalls(x.f, "GET /v2/teams/"))
			} else {
				require.NoError(t, leadErr)
				require.Error(t, followErr, "a different credential must be checked separately")
			}
		})
	}
}

func vcrHas(t *testing.T, x *fixture, ref string) bool {
	t.Helper()
	r, err := name.ParseReference(verceltest.Host(x.f.VCR)+"/acme/opengent/"+ref, name.Insecure)
	require.NoError(t, err)
	_, err = remote.Head(r, remote.WithAuth(&authn.Basic{Username: x.f.TeamID, Password: x.f.Token}))
	return err == nil
}

func TestSyncImageMultiArchIndexResolvesAMD64DigestAndCachesResolution(t *testing.T) {
	t.Parallel()
	x := setup(t)
	var originHits atomic.Int32
	reg := registry.New()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHits.Add(1)
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(origin.Close)

	amd64Img, err := random.Image(256, 1)
	require.NoError(t, err)
	amd64Cfg, err := amd64Img.ConfigFile()
	require.NoError(t, err)
	amd64Cfg.OS, amd64Cfg.Architecture = "linux", "amd64"
	amd64Img, err = mutate.ConfigFile(amd64Img, amd64Cfg)
	require.NoError(t, err)
	amd64Digest, err := amd64Img.Digest()
	require.NoError(t, err)

	arm64Img, err := random.Image(256, 1)
	require.NoError(t, err)
	arm64Cfg, err := arm64Img.ConfigFile()
	require.NoError(t, err)
	arm64Cfg.OS, arm64Cfg.Architecture = "linux", "arm64"
	arm64Img, err = mutate.ConfigFile(arm64Img, arm64Cfg)
	require.NoError(t, err)

	idx := mutate.IndexMediaType(mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: amd64Img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}},
		mutate.IndexAddendum{Add: arm64Img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}}},
	), types.OCIImageIndex)
	idxDigest, err := idx.Digest()
	require.NoError(t, err)
	require.NotEqual(t, idxDigest.String(), amd64Digest.String())

	host := verceltest.Host(origin)
	tagRef, err := name.ParseReference(host+"/opengent/runtime:multi", name.Insecure)
	require.NoError(t, err)
	require.NoError(t, remote.WriteIndex(tagRef, idx))

	pinnedIndex := host + "/opengent/runtime@" + idxDigest.String()
	got1, err := x.d.syncImage(context.Background(), x.target, pinnedIndex, nil)
	require.NoError(t, err)
	want := "acme/opengent/" + RuntimeRepository + "@" + amd64Digest.String()
	require.Equal(t, want, got1)
	require.True(t, vcrHas(t, x, RuntimeRepository+"@"+amd64Digest.String()))

	hitsAfterFirst := originHits.Load()
	got2, err := x.d.syncImage(context.Background(), x.target, pinnedIndex, nil)
	require.NoError(t, err)
	require.Equal(t, want, got2)
	require.Equal(t, hitsAfterFirst, originHits.Load(), "cached multi-arch index resolution must not re-query origin registry")
}

func TestImageFlightKeyAndCacheBoundaries(t *testing.T) {
	t.Parallel()
	x := setup(t)
	auth := provider.RegistryAuth{Server: "source", Scope: "repo|name", Username: robotUser, Password: robotPass, Token: "short-lived"}
	key := imageFlightKey(x.target, x.image, &auth)
	for _, field := range []string{"tenant", "target", "revision", "api", "endpoint", "team_id", "project_id", "region", "server", "scope", "user", "password", "token", "separator"} {
		t.Run(field, func(t *testing.T) {
			target, other := x.target, auth
			target.Options = maps.Clone(target.Options)
			switch field {
			case "tenant":
				target.TenantID += "2"
			case "target":
				target.ID += "2"
			case "revision":
				target.ConfigurationRevision++
			case "api":
				target.APIKey += "2"
			case "endpoint":
				target.Endpoint += "/2"
			case "server":
				other.Server += "2"
			case "scope":
				other.Scope += "2"
			case "user":
				other.Username += "2"
			case "password":
				other.Password += "2"
			case "token":
				other.Token += "2"
			case "separator":
				other.Server, other.Scope = "source|repo", "name"
			default:
				target.Options[field] += "2"
			}
			require.NotEqual(t, key, imageFlightKey(target, x.image, &other))
		})
	}
	require.NotContains(t, key, auth.Password)
	require.NotContains(t, key, x.target.APIKey)
	var cache digestCache
	for i := range maxDigestCache + 1 {
		cache.store(fmt.Sprint(i), v1.Hash{Hex: fmt.Sprint(i)})
	}
	require.Len(t, cache.values, maxDigestCache)
	require.Equal(t, fmt.Sprint(maxDigestCache), cache.load(fmt.Sprint(maxDigestCache)).Hex)
}

func TestCustomTemplateIdentity(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{
		"retag", "team", "project", "repository", "legacy", "invalid-tag", "invalid-id",
		"missing", "missing-unchanged", "delete-missing", "canceled", "rotation",
		"head-error", "delete-error", "project-missing",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			p := newPrivateRegistry(t)
			image, digest := p.push(t, "amd64")
			ctx := t.Context()
			_, err := x.d.syncImage(ctx, x.target, image, robotAuth(p))
			require.NoError(t, err)
			tpl := x.rec.recs[len(x.rec.recs)-1]
			require.Contains(t, tpl.ResourceID, digest)
			tpl.ConfigurationChanged = mode != "legacy" && mode != "missing-unchanged"
			switch mode {
			case "retag":
				ref, err := name.ParseReference(x.d.Registry+"/acme/opengent/"+tpl.Name, name.Insecure)
				require.NoError(t, err)
				require.NoError(t, remote.Write(ref, empty.Image, remote.WithAuth(&authn.Basic{Username: x.f.TeamID, Password: x.f.Token})))
			case "team":
				x.f.TeamID = "team_other"
				x.target.Options[OptionTeamID] = x.f.TeamID
			case "project":
				x.f.ProjectID = "prj_other"
				x.target.Options[OptionProjectID] = x.f.ProjectID
			case "repository":
				x.f.ProjectName = "renamed"
			case "legacy":
				tpl.ResourceID = ""
			case "delete-missing":
				require.NoError(t, x.d.RemoveTemplate(ctx, x.target, tpl))
			case "canceled":
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				require.ErrorIs(t, x.d.RemoveTemplate(canceled, x.target, tpl), context.Canceled)
				return
			case "project-missing":
				x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
					if strings.HasPrefix(r.URL.Path, "/v9/projects/") {
						w.WriteHeader(http.StatusNotFound)
						return true
					}
					return false
				})
			case "invalid-id":
				tpl.ResourceID += "0"
			case "invalid-tag":
				tpl.Name += "-other"
			case "rotation":
				x.f.Token = "replacement"
				x.target.APIKey = x.f.Token
				require.NoError(t, x.d.RemoveTemplate(ctx, x.target, tpl))
				require.False(t, vcrHas(t, x, CustomRepository+"@"+digest))
				return
			}
			var deletes atomic.Int32
			x.d.HTTP.Transport = responseTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					deletes.Add(1)
				}
				if (mode == "missing" || mode == "missing-unchanged") && r.Method == http.MethodHead {
					return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: http.NoBody}, nil
				}
				if (mode == "head-error" && r.Method == http.MethodHead) || (mode == "delete-error" && r.Method == http.MethodDelete) {
					return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: http.NoBody}, nil
				}
				return http.DefaultTransport.RoundTrip(r)
			})
			err = x.d.RemoveTemplate(ctx, x.target, tpl)
			switch mode {
			case "missing-unchanged":
				require.NoError(t, err)
			case "head-error", "delete-error":
				require.Error(t, err)
				require.NotErrorIs(t, err, sandbox.ErrTemplateIdentity)
			default:
				assert.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			}
			if mode == "delete-error" || mode == "delete-missing" {
				require.EqualValues(t, 1, deletes.Load())
			} else {
				require.Zero(t, deletes.Load())
			}
		})
	}
}

func TestCustomTemplatePublicationEvidence(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"existing", "tag-conflict", "changed-after-push"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			p := newPrivateRegistry(t)
			image, digest := p.push(t, "amd64")
			auth := robotAuth(p)
			tag := "ci-" + strings.TrimPrefix(digest, "sha256:")[:12]
			ref, err := name.ParseReference(x.d.Registry+"/acme/opengent/"+CustomRepository+":"+tag, name.Insecure)
			require.NoError(t, err)
			destAuth := remote.WithAuth(&authn.Basic{Username: x.f.TeamID, Password: x.f.Token})
			switch mode {
			case "existing":
				src, err := name.ParseReference(image, name.Insecure)
				require.NoError(t, err)
				img, err := remote.Image(src, remote.WithAuth(&authn.Basic{Username: auth.Username, Password: auth.Password}))
				require.NoError(t, err)
				require.NoError(t, remote.Write(ref, img, destAuth))
			case "tag-conflict":
				require.NoError(t, remote.Write(ref, empty.Image, destAuth))
			case "changed-after-push":
				x.d.HTTP.Transport = responseTransport(func(r *http.Request) (*http.Response, error) {
					res, err := http.DefaultTransport.RoundTrip(r)
					if err == nil && r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, "/manifests/"+tag) && res.StatusCode == http.StatusOK {
						res.Header.Set("Docker-Content-Digest", "sha256:"+strings.Repeat("0", 64))
					}
					return res, err
				})
			}
			_, err = x.d.syncImage(t.Context(), x.target, image, auth)
			if mode == "existing" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			}
			for _, rec := range x.rec.recs {
				require.Empty(t, rec.ResourceID)
			}
			if mode == "tag-conflict" {
				desc, err := remote.Head(ref, destAuth)
				require.NoError(t, err)
				want, err := empty.Image.Digest()
				require.NoError(t, err)
				require.Equal(t, want, desc.Digest)
			}
		})
	}
}

type failingImageRecorder struct {
	sandbox.TemplateRegistry
	status    string
	bound     bool
	remaining int
	saved     []sandbox.Template
}

func (r *failingImageRecorder) LookupSandboxTemplate(_ context.Context, _ sandbox.Target, _ sandbox.Template) (sandbox.TemplateRegistration, error) {
	if len(r.saved) == 0 {
		return sandbox.TemplateRegistration{}, nil
	}
	last := r.saved[len(r.saved)-1]
	return sandbox.TemplateRegistration{Bound: last.ResourceID != "", ResourceID: last.ResourceID, BuildID: last.BuildID, Status: last.Status}, nil
}

func (r *failingImageRecorder) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	if r.remaining > 0 && r.status == tpl.Status && r.bound == (tpl.ResourceID != "") {
		r.remaining--
		return io.ErrUnexpectedEOF
	}
	r.saved = append(r.saved, tpl)
	return nil
}

func TestCustomTemplateRegistrationFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status string
		bound        bool
		failures     int
	}{
		{"before publication", "building", false, 10},
		{"published", "building", true, 10},
		{"final", "ready", true, 10},
		{"transient", "building", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			p := newPrivateRegistry(t)
			image, digest := p.push(t, "amd64")
			rec := &failingImageRecorder{status: tc.status, bound: tc.bound, remaining: tc.failures}
			x.d.Templates = rec
			req := x.req("ins_01REG", "ogi_1")
			req.Image, req.RegistryAuth = image, robotAuth(p)
			err := x.d.Ensure(t.Context(), x.target, req)
			if tc.failures == 1 {
				require.NoError(t, err)
				require.Zero(t, rec.remaining)
				last := rec.saved[len(rec.saved)-1]
				require.Equal(t, "ready", last.Status)
				require.Contains(t, last.ResourceID, digest)
				require.NoError(t, x.d.RemoveTemplate(t.Context(), x.target, last))
				return
			}
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			require.Nil(t, x.f.Get("og-01REG"))
			require.Equal(t, tc.bound, vcrHas(t, x, CustomRepository+"@"+digest))
			if tc.status == "ready" {
				last := rec.saved[len(rec.saved)-1]
				require.Equal(t, "building", last.Status)
				require.Contains(t, last.ResourceID, digest)
				rec.remaining = 0
				require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
				recovered := rec.saved[len(rec.saved)-1]
				require.Equal(t, "ready", recovered.Status)
				require.Equal(t, last.ResourceID, recovered.ResourceID)
				require.NotEmpty(t, last.BuildID)
				require.Equal(t, last.BuildID, recovered.BuildID)
			}
		})
	}
}

func TestCustomTemplateMissingTag(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"present", "unavailable", "busy", "missing", "rotated", "delete lost", "delete pending"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			p := newPrivateRegistry(t)
			image, digest := p.push(t, "amd64")
			_, err := x.d.syncImage(t.Context(), x.target, image, robotAuth(p))
			require.NoError(t, err)
			tpl := x.rec.recs[len(x.rec.recs)-1]
			tpl.ConfigurationChanged = mode == "rotated"
			var probes, deletes atomic.Int32
			x.d.HTTP.Transport = responseTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					deletes.Add(1)
					code := http.StatusNotFound
					if mode == "delete pending" {
						code = http.StatusAccepted
					}
					return &http.Response{StatusCode: code, Header: http.Header{}, Body: http.NoBody}, nil
				}
				if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/manifests/") {
					if strings.HasSuffix(r.URL.Path, "/"+digest) {
						probes.Add(1)
						switch mode {
						case "unavailable":
							return nil, io.ErrUnexpectedEOF
						case "busy":
							return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: http.NoBody}, nil
						case "missing":
							return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: http.NoBody}, nil
						}
					} else if mode != "delete lost" && mode != "delete pending" {
						return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: http.NoBody}, nil
					}
				}
				return http.DefaultTransport.RoundTrip(r)
			})
			err = x.d.RemoveTemplate(t.Context(), x.target, tpl)
			if mode == "missing" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			if mode == "rotated" {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			} else {
				require.Positive(t, probes.Load())
			}
			if mode == "delete lost" || mode == "delete pending" {
				require.EqualValues(t, 1, deletes.Load())
			} else {
				require.Zero(t, deletes.Load())
			}
		})
	}
}

func TestImagePreparationRequiresReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		code       int
		failure    error
	}{
		{name: "unavailable", code: http.StatusServiceUnavailable},
		{name: "forbidden", code: http.StatusForbidden},
		{name: "missing", code: http.StatusNotFound},
		{name: "EOF", failure: io.ErrUnexpectedEOF},
		{name: "cancelled", failure: context.Canceled},
		{name: "deadline", failure: context.DeadlineExceeded},
		{name: "empty"},
		{name: "malformed", body: `{"tag":`},
		{name: "null", body: `null`},
		{name: "missing status", body: `{"tag":{}}`},
		{name: "unknown status", body: `{"tag":{"status":"unknown"}}`},
		{name: "conflicting status", body: `{"status":"preparing","tag":{"status":"ready"}}`},
		{name: "ambiguous", body: `{"status":"ready","tag":{}}`},
		{name: "errored", body: `{"tag":{"status":"errored"}}`},
		{name: "different digest", body: `{"tag":{"status":"ready","manifestDigest":"sha256:other"}}`},
		{name: "different tag", body: `{"tag":{"status":"ready","tag":"other"}}`},
		{name: "different legacy name", body: `{"tag":{"status":"ready","name":"other"}}`},
		{name: "different legacy digest", body: `{"status":"ready","manifestDigest":"other"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			p := newPrivateRegistry(t)
			image, digest := p.push(t, "amd64")
			reg := &failingImageRecorder{}
			x.d.Templates = reg
			var recovered atomic.Bool
			var posts, pushes, attempts atomic.Int32
			x.d.HTTP.Transport = responseTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost && r.URL.Path == "/v3/sandboxes" {
					posts.Add(1)
				}
				if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/") {
					pushes.Add(1)
				}
				if !recovered.Load() && strings.HasPrefix(r.URL.Path, "/v1/vcr/") {
					attempts.Add(1)
					if tc.failure != nil {
						return nil, tc.failure
					}
					code := tc.code
					if code == 0 {
						code = http.StatusOK
					}
					return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				}
				return http.DefaultTransport.RoundTrip(r)
			})
			req := x.req("ins_01PREP", "ogi_1")
			req.Image, req.RegistryAuth = image, robotAuth(p)
			err := x.d.Ensure(t.Context(), x.target, req)
			require.Zero(t, posts.Load())
			require.Error(t, err)
			require.NotContains(t, err.Error(), x.target.APIKey)
			if tc.failure != nil {
				require.ErrorIs(t, err, tc.failure)
			}
			if tc.code == http.StatusServiceUnavailable {
				require.EqualValues(t, 3, attempts.Load())
			}
			require.NotEmpty(t, reg.saved)
			last := reg.saved[len(reg.saved)-1]
			require.Contains(t, last.ResourceID, digest)
			require.NotEqual(t, "ready", last.Status)
			recovered.Store(true)
			require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
			ready := reg.saved[len(reg.saved)-1]
			require.Equal(t, "ready", ready.Status)
			require.Equal(t, last.ResourceID, ready.ResourceID)
			require.EqualValues(t, 1, pushes.Load())
			require.EqualValues(t, 1, posts.Load())
		})
	}
}

func TestImagePreparationStatusCompatibility(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"legacy", "unoptimized", "retagged"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			var observed atomic.Bool
			x.d.HTTP.Transport = responseTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Path, "/v1/vcr/") {
					observed.Store(true)
					body := `{"status":"READY"}`
					if mode == "unoptimized" {
						body = fmt.Sprintf(`{"tag":{"tag":"rt-%s","status":"unoptimized","manifestDigest":%q}}`, strings.TrimPrefix(x.digest, "sha256:")[:12], x.digest)
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				res, err := http.DefaultTransport.RoundTrip(r)
				if err == nil && mode == "retagged" && observed.Load() && r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/manifests/rt-") {
					res.Header.Set("Docker-Content-Digest", "sha256:"+strings.Repeat("0", 64))
				}
				return res, err
			})
			err := x.d.Prepare(t.Context(), x.target, x.image, provider.Resources{})
			require.True(t, observed.Load())
			if mode == "retagged" {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				require.Equal(t, []string{"building"}, x.rec.statuses())
			} else {
				require.NoError(t, err)
				require.Equal(t, []string{"building", "ready"}, x.rec.statuses())
			}
		})
	}
}
