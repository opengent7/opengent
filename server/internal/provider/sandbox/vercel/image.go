package vercel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// VCR 仅支持 linux/amd64（不跑 ENTRYPOINT），以 team ID/Access Token 认证；原样保 digest 实现幂等同步。

const DefaultRegistry = "vcr.vercel.com"

const RuntimeRepository = "opengent-runtime"

const CustomRepository = "opengent-images"

// VCR 路径用 team slug/project name，REST 接口用 ID。
type account struct {
	TeamSlug    string
	ProjectName string
	Plan        string
}

// team 的 billing.plan 可能为 null。
func (d *Driver) account(ctx context.Context, t sandbox.Target) (account, error) {
	var team struct {
		Slug    string `json:"slug"`
		Billing *struct {
			Plan string `json:"plan"`
		} `json:"billing"`
	}
	if err := d.do(ctx, t, http.MethodGet, "/v2/teams/"+url.PathEscape(t.Options[OptionTeamID]), nil, nil, &team); err != nil {
		return account{}, fmt.Errorf("read team %s: %w", t.Options[OptionTeamID], err)
	}
	var proj struct {
		Name string `json:"name"`
	}
	if err := d.do(ctx, t, http.MethodGet, "/v9/projects/"+url.PathEscape(t.Options[OptionProjectID]), nil, nil, &proj); err != nil {
		return account{}, fmt.Errorf("read project %s: %w", t.Options[OptionProjectID], err)
	}
	a := account{TeamSlug: team.Slug, ProjectName: proj.Name}
	if team.Billing != nil {
		a.Plan = strings.ToLower(team.Billing.Plan)
	}
	if a.TeamSlug == "" || a.ProjectName == "" {
		return a, errors.New("vercel: the team slug or project name is empty")
	}
	return a, nil
}

func (d *Driver) registry() string {
	if d.Registry != "" {
		return d.Registry
	}
	return DefaultRegistry
}

func (d *Driver) remoteOptions(ctx context.Context, auth authn.Authenticator) []remote.Option {
	opts := []remote.Option{remote.WithContext(ctx), remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"})}
	if d.HTTP != nil && d.HTTP.Transport != nil {
		opts = append(opts, remote.WithTransport(d.HTTP.Transport))
	}
	if auth != nil {
		opts = append(opts, remote.WithAuth(auth))
	}
	return opts
}

func (d *Driver) parseRef(ref string) (name.Reference, error) {
	var opts []name.Option
	if d.RegistryInsecure {
		opts = append(opts, name.Insecure)
	}
	return name.ParseReference(ref, opts...)
}

func (d *Driver) Prepare(ctx context.Context, t sandbox.Target, image string, _ provider.Resources) error {
	_, err := d.syncImage(ctx, t, image, nil)
	return err
}

// 经 singleflight 同步 amd64 镜像至 VCR；机器人凭据仅在控制面拉源镜像，不发给 Vercel。
func (d *Driver) syncImage(ctx context.Context, t sandbox.Target, image string, auth *provider.RegistryAuth) (string, error) {
	ch := d.syncs.DoChan(t.ID+"|"+t.Options[OptionProjectID]+"|"+image, func() (any, error) {
		return d.doSyncImage(ctx, t, image, auth)
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil //nolint:forcetypeassert // doSyncImage 只返回 string
	}
}

func (d *Driver) doSyncImage(ctx context.Context, t sandbox.Target, image string, srcAuth *provider.RegistryAuth) (string, error) {
	acct, err := d.account(ctx, t)
	if err != nil {
		return "", err
	}
	srcRef, err := d.parseRef(image)
	if err != nil {
		return "", fmt.Errorf("vercel: invalid image %q: %w", image, err)
	}
	repository, prefix, source := RuntimeRepository, "rt-", d.SourceAuth
	if srcAuth.Robot() {
		repository, prefix, source = CustomRepository, "ci-", &authn.Basic{Username: srcAuth.Username, Password: srcAuth.Password}
	}
	var (
		img             v1.Image
		dg              v1.Hash
		pinnedDigestKey string
	)
	if pinned, ok := srcRef.(name.Digest); ok && !srcAuth.Robot() {
		pinnedDigestKey = pinned.Name()
		if cached, hit := d.amd64Digests.Load(pinnedDigestKey); hit {
			dg = cached.(v1.Hash) //nolint:forcetypeassert // amd64Digests 仅存入 v1.Hash
		}
	}
	if dg == (v1.Hash{}) {
		img, err = remote.Image(srcRef, d.remoteOptions(ctx, source)...)
		if err != nil {
			return "", fmt.Errorf("vercel: read image %s: %w", image, err)
		}
		if srcAuth.Robot() {
			cfg, cerr := img.ConfigFile()
			if cerr != nil {
				return "", fmt.Errorf("vercel: read the config of %s: %w", image, cerr)
			}
			if cfg.Architecture != "" && cfg.Architecture != "amd64" {
				return "", fmt.Errorf("vercel: the image %s is built for %s; Vercel Sandbox only runs linux/amd64", image, cfg.Architecture)
			}
		}
		dg, err = img.Digest()
		if err != nil {
			return "", err
		}
		if pinnedDigestKey != "" {
			d.amd64Digests.Store(pinnedDigestKey, dg)
		}
	}
	tag := prefix + dg.Hex[:12]
	repo := strings.Join([]string{d.registry(), acct.TeamSlug, acct.ProjectName, repository}, "/")
	rec := sandbox.Template{Name: repository + ":" + tag, Image: image, Status: "building"}
	auth := &authn.Basic{Username: t.Options[OptionTeamID], Password: t.APIKey}
	dst, err := d.parseRef(repo + "@" + dg.String())
	if err != nil {
		return "", err
	}
	_, herr := remote.Head(dst, d.remoteOptions(ctx, auth)...)
	switch {
	case herr == nil:
	case registryNotFound(herr):
		if img == nil {
			img, err = remote.Image(srcRef, d.remoteOptions(ctx, source)...)
			if err != nil {
				return "", fmt.Errorf("vercel: read image %s: %w", image, err)
			}
		}
		d.record(ctx, t, rec)
		dstTag, err := d.parseRef(repo + ":" + tag)
		if err != nil {
			return "", err
		}
		if err := remote.Write(dstTag, img, d.remoteOptions(ctx, auth)...); err != nil {
			// 推送会延迟读取源镜像层，源仓库的错误可能回显机器人凭据。
			if srcAuth != nil {
				err = sandbox.RedactError(err, srcAuth.Password, srcAuth.Token)
			}
			return "", d.recordFailure(ctx, t, rec, fmt.Errorf("vercel: push %s to the team's container registry: %w", image, err))
		}
	default:
		return "", d.recordFailure(ctx, t, rec, fmt.Errorf("vercel: check the image in the team's container registry: %w", herr))
	}
	if err := d.waitImageReady(ctx, t, repository, tag, rec); err != nil {
		return "", err
	}
	rec.Status = "ready"
	d.record(ctx, t, rec)
	return acct.TeamSlug + "/" + acct.ProjectName + "/" + repository + "@" + dg.String(), nil
}

// 仅删 opengent-images 中的自定义镜像副本（沙箱由快照恢复不依赖原镜像），不删 Runtime 镜像。
func (d *Driver) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	repository, tag, ok := strings.Cut(tpl.Name, ":")
	if !ok || repository != CustomRepository || !strings.HasPrefix(tag, "ci-") {
		return nil
	}
	acct, err := d.account(ctx, t)
	if err != nil {
		return err
	}
	repo := strings.Join([]string{d.registry(), acct.TeamSlug, acct.ProjectName, repository}, "/")
	auth := &authn.Basic{Username: t.Options[OptionTeamID], Password: t.APIKey}
	ref, err := d.parseRef(repo + ":" + tag)
	if err != nil {
		return err
	}
	desc, err := remote.Head(ref, d.remoteOptions(ctx, auth)...)
	if registryNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("vercel: read %s in the team's container registry: %w", tpl.Name, err)
	}
	dst, err := d.parseRef(repo + "@" + desc.Digest.String())
	if err != nil {
		return err
	}
	if err := remote.Delete(dst, d.remoteOptions(ctx, auth)...); err != nil && !registryNotFound(err) {
		return fmt.Errorf("vercel: delete %s from the team's container registry: %w", tpl.Name, err)
	}
	return nil
}

func registryNotFound(err error) bool {
	var te *transport.Error
	return errors.As(err, &te) && te.StatusCode == http.StatusNotFound
}

// ready/unoptimized 均可用；状态接口不可读时不阻塞，交由创建时遇 image_not_ready 重试。
func (d *Driver) waitImageReady(ctx context.Context, t sandbox.Target, repository, tag string, rec sandbox.Template) error {
	path := "/v1/vcr/repository/" + url.PathEscape(repository) + "/tags/" + url.PathEscape(tag)
	q := url.Values{"projectId": {t.Options[OptionProjectID]}}
	for {
		var res struct {
			Status string `json:"status"`
			Tag    *struct {
				Status string `json:"status"`
			} `json:"tag"`
		}
		err := d.do(ctx, t, http.MethodGet, path, q, nil, &res)
		if err != nil {
			if isAuth(err) {
				return d.recordFailure(ctx, t, rec, fmt.Errorf("vercel: read the image status: %w", err))
			}
			return nil
		}
		status := res.Status
		if res.Tag != nil {
			status = res.Tag.Status
		}
		switch strings.ToLower(status) {
		case "ready", "unoptimized", "":
			return nil
		case "errored":
			return d.recordFailure(ctx, t, rec, fmt.Errorf("vercel: the container registry failed to prepare %s", rec.Name))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("vercel: waiting for the container registry to prepare %s: %w", rec.Name, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

func (d *Driver) record(ctx context.Context, t sandbox.Target, rec sandbox.Template) {
	if d.Templates != nil {
		_ = d.Templates.RecordSandboxTemplate(ctx, t, rec)
	}
}

func (d *Driver) recordFailure(ctx context.Context, t sandbox.Target, rec sandbox.Template, err error) error {
	// 此记录先于 Router 的错误脱敏写入数据库，必须在这里清除平台回显的凭据。
	err = sandbox.RedactError(err, t.APIKey)
	rec.Status, rec.Error = "failed", err.Error()
	d.record(ctx, t, rec)
	return err
}
