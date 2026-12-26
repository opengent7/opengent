package vercel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// external: Vercel Container Registry only supports linux/amd64 and does not run ENTRYPOINT.

const DefaultRegistry = "vcr.vercel.com"

const RuntimeRepository = "opengent-runtime"

const CustomRepository = "opengent-images"

type account struct {
	TeamSlug    string
	ProjectName string
	Plan        string
}

func (d *Driver) project(ctx context.Context, t sandbox.Target) (string, error) {
	var project struct {
		ID        string `json:"id"`
		AccountID string `json:"accountId"`
		Name      string `json:"name"`
	}
	if err := d.do(ctx, t, http.MethodGet, "/v9/projects/"+url.PathEscape(t.Options[OptionProjectID]), nil, nil, &project); err != nil {
		return "", fmt.Errorf("read project %s: %w", t.Options[OptionProjectID], err)
	}
	if project.ID == "" || project.ID != t.Options[OptionProjectID] || project.AccountID == "" || project.AccountID != t.Options[OptionTeamID] {
		return "", fmt.Errorf("%w: Vercel project or owning account", ErrOwnership)
	}
	return project.Name, nil
}

func (d *Driver) account(ctx context.Context, t sandbox.Target) (account, error) {
	var team struct {
		ID      string `json:"id"`
		Slug    string `json:"slug"`
		Billing *struct {
			Plan string `json:"plan"`
		} `json:"billing"`
	}
	if err := d.do(ctx, t, http.MethodGet, "/v2/teams/"+url.PathEscape(t.Options[OptionTeamID]), nil, nil, &team); err != nil {
		return account{}, fmt.Errorf("read team %s: %w", t.Options[OptionTeamID], err)
	}
	projectName, err := d.project(ctx, t)
	if err != nil {
		return account{}, err
	}
	if team.ID == "" || team.ID != t.Options[OptionTeamID] {
		return account{}, fmt.Errorf("%w: image registry account or project", ErrOwnership)
	}
	a := account{TeamSlug: team.Slug, ProjectName: projectName}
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
	if d.retryBackoff > 0 {
		opts = append(opts, remote.WithRetryBackoff(remote.Backoff{
			Duration: d.retryBackoff,
			Factor:   2,
			Jitter:   0.1,
			Steps:    3,
		}))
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

func imageFlightKey(t sandbox.Target, image string, auth *provider.RegistryAuth) string {
	parts := []string{t.TenantID, t.ID, t.Endpoint, t.Options[OptionTeamID], t.Options[OptionProjectID], t.Options[OptionRegion], image, t.APIKey}
	if auth != nil {
		parts = append(parts, auth.Server, auth.Scope, auth.Username, auth.Password, auth.Token)
	}
	return sandbox.FlightKey("vercel-image", t.ConfigurationRevision, parts)
}

func (d *Driver) syncImage(ctx context.Context, t sandbox.Target, image string, auth *provider.RegistryAuth) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	t.Options = maps.Clone(t.Options)
	if auth != nil {
		copyAuth := *auth
		auth = &copyAuth
	}
	ch := d.syncs.DoChan(imageFlightKey(t, image, auth), func() (any, error) {
		syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sandbox.TemplatePublicationTimeout)
		defer cancel()
		ref, err := d.doSyncImage(syncCtx, t, image, auth)
		if auth != nil {
			err = sandbox.RedactError(err, auth.Password, auth.Token)
		}
		return ref, sandbox.RedactError(err, t.APIKey)
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil //nolint:forcetypeassert // doSyncImage 只返回 string
	}
}

const maxDigestCache = 256

type digestCache struct {
	mu     sync.Mutex
	values map[string]v1.Hash
}

func (c *digestCache) load(key string) v1.Hash {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values[key]
}

func (c *digestCache) store(key string, digest v1.Hash) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.values == nil {
		c.values = make(map[string]v1.Hash)
	}
	if _, exists := c.values[key]; !exists && len(c.values) >= maxDigestCache {
		for old := range c.values {
			delete(c.values, old)
			break
		}
	}
	c.values[key] = digest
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
		pinnedDigestKey = imageFlightKey(t, pinned.Name(), srcAuth)
		dg = d.amd64Digests.load(pinnedDigestKey)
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
			d.amd64Digests.store(pinnedDigestKey, dg)
		}
	}
	tag := prefix + dg.Hex[:12]
	repo := strings.Join([]string{d.registry(), acct.TeamSlug, acct.ProjectName, repository}, "/")
	rec := sandbox.Template{Name: repository + ":" + tag, Image: image, Status: "building", BuildID: rand.Text()}
	if repository == CustomRepository {
		rec.ResourceAccount = templateResourceID(t, repo, dg)
	}
	if err := sandbox.ObserveTemplate(ctx, d.Templates, t, &rec); err != nil {
		return "", err
	}
	if rec.Prior != nil && rec.Prior.Publishing {
		return "", errors.New("vercel: another image publication is in progress")
	}
	if repository == CustomRepository && rec.Prior != nil && rec.Prior.Bound && rec.Prior.ResourceID != rec.ResourceAccount {
		return "", sandbox.ErrTemplateIdentity
	}
	auth := &authn.Basic{Username: t.Options[OptionTeamID], Password: t.APIKey}
	dst, err := d.parseRef(repo + "@" + dg.String())
	if err != nil {
		return "", err
	}
	dstTag, err := d.parseRef(repo + ":" + tag)
	if err != nil {
		return "", err
	}
	found, herr := remote.Head(dst, d.remoteOptions(ctx, auth)...)
	switch {
	case herr == nil:
		if found.Digest != dg {
			return "", sandbox.ErrTemplateIdentity
		}
		// external: A registry HEAD confirms availability but omits publisher identity.
		prior := rec.Prior
		if repository == CustomRepository && prior != nil && prior.Bound && (prior.Status == "building" || prior.Status == "failed") {
			published, err := remote.Head(dstTag, d.remoteOptions(ctx, auth)...)
			if err != nil || published.Digest != dg {
				return "", sandbox.ErrTemplateIdentity
			}
			rec.ResourceID = prior.ResourceID
			if prior.Status == "building" && !prior.CredentialChanged {
				rec.BuildID = prior.BuildID
			} else {
				// external: VCR retries the same manifest without issuing a new build ID.
				if err := sandbox.RecordTemplate(ctx, d.Templates, t, rec); err != nil {
					return "", err
				}
			}
		}
	case registryNotFound(herr):
		if img == nil {
			img, err = remote.Image(srcRef, d.remoteOptions(ctx, source)...)
			if err != nil {
				return "", fmt.Errorf("vercel: read image %s: %w", image, err)
			}
		}
		if repository == CustomRepository {
			_, err := remote.Head(dstTag, d.remoteOptions(ctx, auth)...)
			if err == nil {
				return "", sandbox.ErrTemplateIdentity
			}
			if !registryNotFound(err) {
				return "", fmt.Errorf("vercel: check destination tag: %w", err)
			}
		}
		if prior := rec.Prior; repository == CustomRepository && prior != nil && prior.Bound {
			rec.ResourceID = prior.ResourceID
			rec.Republishing = true
		}
		if err := sandbox.RecordTemplate(ctx, d.Templates, t, rec); err != nil {
			return "", err
		}
		rec.Republishing = false
		if err := remote.Write(dstTag, img, d.remoteOptions(ctx, auth)...); err != nil {
			if srcAuth != nil {
				err = sandbox.RedactError(err, srcAuth.Password, srcAuth.Token)
			}
			return "", d.recordFailure(ctx, t, rec, fmt.Errorf("vercel: push %s to the team's container registry: %w", image, err))
		}
		if repository == CustomRepository {
			published, err := remote.Head(dstTag, d.remoteOptions(ctx, auth)...)
			if err != nil {
				return "", d.recordFailure(ctx, t, rec, fmt.Errorf("vercel: verify published tag: %w", err))
			}
			if published.Digest != dg {
				return "", d.recordFailure(ctx, t, rec, sandbox.ErrTemplateIdentity)
			}
			rec.ResourceID = templateResourceID(t, repo, published.Digest)
			if err := sandbox.RecordTemplate(ctx, d.Templates, t, rec); err != nil {
				return "", err
			}
		}
	default:
		return "", d.recordFailure(ctx, t, rec, fmt.Errorf("vercel: check the image in the team's container registry: %w", herr))
	}
	if err := d.waitImageReady(ctx, t, repository, tag, dg, rec); err != nil {
		return "", err
	}
	published, err := remote.Head(dstTag, d.remoteOptions(ctx, auth)...)
	if err != nil {
		return "", fmt.Errorf("vercel: verify ready tag: %w", err)
	}
	if published.Digest != dg {
		return "", sandbox.ErrTemplateIdentity
	}
	rec.Status = "ready"
	if err := sandbox.RecordTemplate(ctx, d.Templates, t, rec); err != nil {
		return "", err
	}
	return acct.TeamSlug + "/" + acct.ProjectName + "/" + repository + "@" + dg.String(), nil
}

// external: Vercel team and project names can be reused after a transfer.
func templateResourceID(t sandbox.Target, repo string, digest v1.Hash) string {
	scope := fmt.Sprintf("%q", []string{t.Options[OptionTeamID], t.Options[OptionProjectID], repo})
	return fmt.Sprintf("%x@%s", sha256.Sum256([]byte(scope)), digest)
}

func (d *Driver) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	repository, tag, ok := strings.Cut(tpl.Name, ":")
	if repository == RuntimeRepository && strings.HasPrefix(tag, "rt-") {
		return nil
	}
	_, raw, _ := strings.Cut(tpl.ResourceID, "@")
	digest, err := v1.NewHash(raw)
	if !ok || repository != CustomRepository || err != nil || digest.Algorithm != "sha256" || tag != "ci-"+digest.Hex[:12] {
		return sandbox.ErrTemplateIdentity
	}
	acct, err := d.account(ctx, t)
	if err != nil {
		if errors.Is(err, ErrOwnership) || (tpl.ConfigurationChanged && isNotFound(err)) {
			return errors.Join(sandbox.ErrTemplateIdentity, sandbox.RedactError(err, t.APIKey))
		}
		return sandbox.RedactError(err, t.APIKey)
	}
	repo := strings.Join([]string{d.registry(), acct.TeamSlug, acct.ProjectName, repository}, "/")
	if tpl.ResourceID != templateResourceID(t, repo, digest) {
		return sandbox.ErrTemplateIdentity
	}
	auth := &authn.Basic{Username: t.Options[OptionTeamID], Password: t.APIKey}
	ref, err := d.parseRef(repo + ":" + tag)
	if err != nil {
		return err
	}
	dst, err := d.parseRef(repo + "@" + digest.String())
	if err != nil {
		return err
	}
	opts := d.remoteOptions(ctx, auth)
	desc, err := remote.Head(ref, opts...)
	if err == nil {
		if desc.Digest != digest {
			return sandbox.ErrTemplateIdentity
		}
		err = remote.Delete(dst, opts...)
	}
	if err != nil {
		if !registryNotFound(err) {
			return fmt.Errorf("vercel: clean up %s in the team's container registry: %w", tpl.Name, sandbox.RedactError(err, t.APIKey))
		}
		if tpl.ConfigurationChanged {
			return sandbox.ErrTemplateIdentity
		}
	}
	// external: A registry may hide the tag before it finishes removing the manifest.
	_, err = remote.Head(dst, opts...)
	if registryNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("vercel: verify removal of %s: %w", tpl.Name, sandbox.RedactError(err, t.APIKey))
	}
	return fmt.Errorf("vercel: the registered manifest for %s is still present", tpl.Name)
}

func registryNotFound(err error) bool {
	var te *transport.Error
	return errors.As(err, &te) && te.StatusCode == http.StatusNotFound
}

func (d *Driver) waitImageReady(ctx context.Context, t sandbox.Target, repository, tag string, digest v1.Hash, rec sandbox.Template) error {
	path := "/v1/vcr/repository/" + url.PathEscape(repository) + "/tags/" + url.PathEscape(tag)
	q := url.Values{"projectId": {t.Options[OptionProjectID]}}
	for {
		var res struct {
			Status         string `json:"status"`
			ManifestDigest string `json:"manifestDigest"`
			Tag            *struct {
				Status         string `json:"status"`
				Name           string `json:"name"`
				Tag            string `json:"tag"`
				ManifestDigest string `json:"manifestDigest"`
			} `json:"tag"`
		}
		err := d.do(ctx, t, http.MethodGet, path, q, nil, &res)
		if err != nil {
			err = fmt.Errorf("vercel: read the image status: %w", err)
			if isAuth(err) {
				return d.recordFailure(ctx, t, rec, err)
			}
			return err
		}
		if res.ManifestDigest != "" && res.ManifestDigest != digest.String() {
			return sandbox.ErrTemplateIdentity
		}
		status := res.Status
		if got := res.Tag; got != nil {
			if (got.Tag != "" && got.Tag != tag) || (got.Name != "" && got.Name != tag) ||
				(got.ManifestDigest != "" && got.ManifestDigest != digest.String()) ||
				(status != "" && !strings.EqualFold(got.Status, status)) {
				return sandbox.ErrTemplateIdentity
			}
			status = got.Status
		}
		switch strings.ToLower(status) {
		case "ready", "unoptimized":
			return nil
		case "errored":
			return d.recordFailure(ctx, t, rec, fmt.Errorf("vercel: the container registry failed to prepare %s", rec.Name))
		case "preparing":
		default:
			return errors.New("vercel: missing or unknown image preparation status")
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("vercel: waiting for the container registry to prepare %s: %w", rec.Name, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

func (d *Driver) recordFailure(ctx context.Context, t sandbox.Target, rec sandbox.Template, err error) error {
	err = sandbox.RedactError(err, t.APIKey)
	rec.Status, rec.Error = "failed", err.Error()
	return errors.Join(err, sandbox.RecordTemplate(ctx, d.Templates, t, rec))
}
