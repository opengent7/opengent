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

// 镜像同步（M7-4，plan-m7-sandbox-drivers.md 3.2）：Vercel 只能从 Vercel Container Registry（VCR）拉取镜像，`linux/amd64`，
// 不执行 ENTRYPOINT / CMD。控制面用目标自己的 Access Token（docker 登录名为 team ID、密码为 Token）把 Runtime 镜像的
// linux/amd64 清单按 digest 原样复制到 `vcr.vercel.com/<team slug>/<project name>/opengent-runtime`（推送时自动建仓库），
// 平台不持有各沙箱平台的凭据（D-046 第 6 点）。清单字节不变，VCR 中的 digest 与源镜像的 amd64 清单相同，因此按 digest
// 判断是否已同步（幂等）；推送后等待 VCR 把镜像准备好（tag 状态 ready），状态写入 sandbox_templates。

// DefaultRegistry 是 VCR 的地址。
const DefaultRegistry = "vcr.vercel.com"

// RuntimeRepository 是租户 Vercel 项目中存放 Runtime 镜像的仓库。
const RuntimeRepository = "opengent-runtime"

// CustomRepository 是租户 Vercel 项目中存放租户自定义镜像构建的仓库（M7-8；tag ci-<digest 前 12 位>）。
const CustomRepository = "opengent-images"

// account 是 team slug 与 project name（VCR 的路径按它们组织，REST 接口按 ID）。
type account struct {
	TeamSlug    string
	ProjectName string
	Plan        string
}

// account 读取目标的 team 与 project（team 的 billing.plan 可能为 null）。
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

// Prepare 实现 sandbox.TemplatePreparer：凭据校验通过后预先把默认 Runtime 版本同步到 VCR（Vercel 的 CPU 与内存在创建时
// 指定，与规格无关）。
func (d *Driver) Prepare(ctx context.Context, t sandbox.Target, image string, _ provider.Resources) error {
	_, err := d.syncImage(ctx, t, image, nil)
	return err
}

// syncImage 确保镜像的 linux/amd64 清单已在目标的 VCR 中就绪，返回创建沙箱时使用的镜像引用
// （`<team slug>/<project name>/<仓库>@sha256:…`）。同一目标与镜像的并发同步合并为一次。
//
// auth 是平台仓库的机器人凭据（自定义镜像，M7-8）：控制面以它从平台仓库拉取租户的构建，再用目标的 Token 推送到租户 VCR
// 的 opengent-images 仓库；机器人凭据只在控制面使用，不发给 Vercel。为 nil 时按 Runtime 镜像处理（SourceAuth，默认匿名）。
func (d *Driver) syncImage(ctx context.Context, t sandbox.Target, image string, auth *provider.RegistryAuth) (string, error) {
	ch := d.syncs.DoChan(t.ID+"|"+t.Options[OptionProjectID]+"|"+image, func() (any, error) {
		// 共享同步沿用第一个调用方的 ctx；该调用取消时，其余等待者也会收到失败并由上层重试。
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
	// 源镜像：Runtime 镜像按 SourceAuth（默认匿名）；自定义镜像以平台仓库的机器人凭据拉取（换取只能拉取该租户镜像的令牌）。
	// 多架构 index 中选 linux/amd64。
	repository, prefix, source := RuntimeRepository, "rt-", d.SourceAuth
	if srcAuth.Robot() {
		repository, prefix, source = CustomRepository, "ci-", &authn.Basic{Username: srcAuth.Username, Password: srcAuth.Password}
	}
	img, err := remote.Image(srcRef, d.remoteOptions(ctx, source)...)
	if err != nil {
		return "", fmt.Errorf("vercel: read image %s: %w", image, err)
	}
	if srcAuth.Robot() {
		// 自定义镜像按单一架构构建：不是 amd64 的构建不能在 Vercel 上运行（调度器已按架构过滤，这里再兜底）。
		cfg, err := img.ConfigFile()
		if err != nil {
			return "", fmt.Errorf("vercel: read the config of %s: %w", image, err)
		}
		if cfg.Architecture != "" && cfg.Architecture != "amd64" {
			return "", fmt.Errorf("vercel: the image %s is built for %s; Vercel Sandbox only runs linux/amd64", image, cfg.Architecture)
		}
	}
	dg, err := img.Digest()
	if err != nil {
		return "", err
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

// RemoveTemplate 实现 sandbox.TemplateRemover（M7-8）：自定义镜像的构建被回收后，删除它在租户 VCR 中的副本（按 tag 读出
// digest 后以 OCI 接口删除清单）。只删除 opengent-images 中的副本：Runtime 镜像不随构建回收。沙箱由各自的文件系统快照
// 恢复，不再依赖创建时的镜像。tag 已不存在时视为成功。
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

// waitImageReady 等待 VCR 把镜像准备好：tag 状态 ready（或 unoptimized：可以使用、启动未加速）；errored 为失败。读不到
// 状态时（接口未核实，见实施记录）不等待，创建时平台返回 image_not_ready 再重试。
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
		// 记录仅用于展示；平台构建结果仍是事实来源，记录失败不应改变构建结果。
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
