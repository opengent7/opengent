package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
)

// ErrRegistryInspect 表示访问镜像仓库或读取镜像配置失败（与清单内容校验失败区分，便于映射到 503）。
var ErrRegistryInspect = errors.New("registry inspect failed")

const (
	defaultInspectTimeout   = 30 * time.Second
	maxImageConfigBytes     = 1 << 20
	maxInspectResponseBytes = 4 << 20
)

type InspectOptions struct {
	Transport            http.RoundTripper
	InsecureRegistries   []string
	PrivateRegistries    []string
	PlatformRegistryHost string
	PlatformRegistryURL  string
	PlatformSigner       *Signer
	Auth                 authn.Authenticator
	Timeout              time.Duration
}

var (
	sharedPrivateInspectTransport = sync.OnceValue(func() http.RoundTripper {
		return egress.GuardDNSNoLoopbackTransport(nil, nil)
	})
	sharedPublicInspectTransport = sync.OnceValue(func() http.RoundTripper {
		return egress.GuardPublicTransport(nil, nil)
	})
)

// FetchRuntimeManifest 仅拉取镜像 Manifest / Config 元数据（不下载镜像层），校验并返回 io.opengent.runtime.* 自描述清单。
func FetchRuntimeManifest(ctx context.Context, imageRef string, opts InspectOptions) (domain.RuntimeManifest, error) {
	imageRef = strings.TrimSpace(imageRef)
	if err := domain.ValidateImageRef(imageRef); err != nil {
		return domain.RuntimeManifest{}, err
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultInspectTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	effectiveRef, insecure, allowPrivate, usePlatformAuth, err := resolveInspectTarget(imageRef, opts)
	if err != nil {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: %w", ErrRegistryInspect, err)
	}
	var nameOpts []name.Option
	if insecure {
		nameOpts = append(nameOpts, name.Insecure)
	}
	ref, err := name.NewDigest(effectiveRef, nameOpts...)
	if err != nil {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: parse image digest: %w", ErrRegistryInspect, err)
	}

	tr := opts.Transport
	if tr == nil {
		if allowPrivate {
			tr = sharedPrivateInspectTransport()
		} else {
			// 默认拒绝私网、回环与云元数据地址（AGENTS.md SSRF 红线）；仅显式白名单/内置仓库放行内网。
			tr = sharedPublicInspectTransport()
		}
	}
	tr = &limitedBodyTransport{base: tr, limit: maxInspectResponseBytes}
	remoteOpts := []remote.Option{
		remote.WithContext(ctx),
		remote.WithTransport(tr),
	}
	switch {
	case opts.Auth != nil:
		remoteOpts = append(remoteOpts, remote.WithAuth(opts.Auth))
	case usePlatformAuth && opts.PlatformSigner != nil:
		tok, _, err := opts.PlatformSigner.Issue("runtime-inspector", []domain.RegistryAccess{
			{Type: "repository", Name: ref.Context().RepositoryStr(), Actions: []string{"pull"}},
		}, 2*time.Minute)
		if err != nil {
			return domain.RuntimeManifest{}, fmt.Errorf("%w: issue platform registry token: %w", ErrRegistryInspect, err)
		}
		remoteOpts = append(remoteOpts, remote.WithAuth(&authn.Bearer{Token: tok}))
	default:
		remoteOpts = append(remoteOpts, remote.WithAuthFromKeychain(authn.DefaultKeychain))
	}

	desc, err := remote.Get(ref, remoteOpts...)
	if err != nil {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: fetch image manifest: %w", ErrRegistryInspect, err)
	}

	img, err := resolveRuntimeImage(desc)
	if err != nil {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: %w", ErrRegistryInspect, err)
	}
	manifest, err := img.Manifest()
	if err != nil {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: read image manifest: %w", ErrRegistryInspect, err)
	}
	if manifest.Config.Size > maxImageConfigBytes {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: image config blob size %d exceeds %d bytes", ErrRegistryInspect, manifest.Config.Size, maxImageConfigBytes)
	}
	rawCfg, err := img.RawConfigFile()
	if err != nil {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: read image config: %w", ErrRegistryInspect, err)
	}
	if len(rawCfg) > maxImageConfigBytes {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: image config blob exceeds %d bytes", ErrRegistryInspect, maxImageConfigBytes)
	}
	cfgFile, err := img.ConfigFile()
	if err != nil {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: decode image config: %w", ErrRegistryInspect, err)
	}
	if cfgFile == nil {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: image config is empty", ErrRegistryInspect)
	}
	return domain.ParseRuntimeManifestLabels(cfgFile.Config.Labels)
}

type limitedBodyTransport struct {
	base  http.RoundTripper
	limit int64
}

func (t *limitedBodyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	if resp.ContentLength > t.limit {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("registry response size %d exceeds %d bytes", resp.ContentLength, t.limit)
	}
	resp.Body = &strictLimitReadCloser{rc: resp.Body, remain: t.limit}
	return resp, nil
}

type strictLimitReadCloser struct {
	rc     io.ReadCloser
	remain int64
}

func (r *strictLimitReadCloser) Read(p []byte) (int, error) {
	if r.remain <= 0 {
		var probe [1]byte
		n, err := r.rc.Read(probe[:])
		if n > 0 {
			return 0, fmt.Errorf("registry response exceeds size limit")
		}
		if err == nil {
			return 0, io.EOF
		}
		return 0, err
	}
	if int64(len(p)) > r.remain {
		p = p[:r.remain]
	}
	n, err := r.rc.Read(p)
	r.remain -= int64(n)
	return n, err
}

func (r *strictLimitReadCloser) Close() error {
	return r.rc.Close()
}

func resolveInspectTarget(imageRef string, opts InspectOptions) (effectiveRef string, insecure, allowPrivate, usePlatformAuth bool, err error) {
	parsed, err := name.NewDigest(imageRef, name.Insecure)
	if err != nil {
		return "", false, false, false, fmt.Errorf("parse image reference: %w", err)
	}
	regHost := strings.ToLower(parsed.Context().RegistryStr())
	insecure = isInsecureHost(regHost, opts.InsecureRegistries)
	allowPrivate = insecure || isInsecureHost(regHost, opts.PrivateRegistries)

	platformHost := strings.ToLower(strings.TrimSpace(opts.PlatformRegistryHost))
	if platformHost != "" && regHost == platformHost {
		usePlatformAuth = true
		allowPrivate = true
		if rawURL := strings.TrimSpace(opts.PlatformRegistryURL); rawURL != "" {
			u, err := url.Parse(rawURL)
			if err != nil || u.Host == "" {
				return "", false, false, false, fmt.Errorf("invalid platform registry URL")
			}
			effectiveRef = u.Host + "/" + parsed.Context().RepositoryStr() + "@" + parsed.DigestStr()
			insecure = strings.EqualFold(u.Scheme, "http") || isInsecureHost(strings.ToLower(u.Host), opts.InsecureRegistries)
			return effectiveRef, insecure, true, true, nil
		}
	}
	return imageRef, insecure, allowPrivate, usePlatformAuth, nil
}

func isInsecureHost(host string, allow []string) bool {
	return slices.ContainsFunc(allow, func(entry string) bool {
		return strings.EqualFold(strings.TrimSpace(entry), host)
	})
}

func resolveRuntimeImage(desc *remote.Descriptor) (v1.Image, error) {
	if desc.MediaType.IsIndex() {
		idx, err := desc.ImageIndex()
		if err != nil {
			return nil, fmt.Errorf("read image index: %w", err)
		}
		im, err := idx.IndexManifest()
		if err != nil {
			return nil, fmt.Errorf("read index manifest: %w", err)
		}
		chosen, ok := chooseLinuxManifest(im.Manifests)
		if !ok {
			return nil, errors.New("image index contains no linux platform manifest")
		}
		img, err := idx.Image(chosen.Digest)
		if err != nil {
			return nil, fmt.Errorf("read linux manifest from index: %w", err)
		}
		return img, nil
	}
	if desc.MediaType.IsImage() {
		img, err := desc.Image()
		if err != nil {
			return nil, fmt.Errorf("read image manifest: %w", err)
		}
		return img, nil
	}
	return nil, fmt.Errorf("unsupported OCI media type %q", desc.MediaType)
}

func chooseLinuxManifest(manifests []v1.Descriptor) (v1.Descriptor, bool) {
	var best v1.Descriptor
	bestScore := 0
	for _, m := range manifests {
		if m.Platform == nil || !strings.EqualFold(m.Platform.OS, "linux") {
			continue
		}
		score := 1
		switch strings.ToLower(m.Platform.Architecture) {
		case "amd64":
			score = 3
		case "arm64":
			score = 2
		}
		if score > bestScore {
			best, bestScore = m, score
		}
	}
	return best, bestScore > 0
}
