package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/opengent7/opengent/server/internal/domain"
)

var ErrRuntimeVariantsUnsupported = errors.New("runtime image does not support modular provider variants")

const defaultSynthesizeTimeout = 5 * time.Minute

type SynthesizeOptions struct {
	InspectOptions
	TargetRepository string
}

type SynthesizedVariant struct {
	VariantKey    string
	Platform      string
	ImageRef      string
	InstalledCLIs map[string]string
	Features      []string
}

func SynthesizeRuntimeVariant(ctx context.Context, fullImageRef, platformStr string, selectedCLIs []string, opts SynthesizeOptions) (SynthesizedVariant, error) {
	fullImageRef = strings.TrimSpace(fullImageRef)
	if err := domain.ValidateImageRef(fullImageRef); err != nil {
		return SynthesizedVariant{}, err
	}
	arch, err := parseLinuxPlatform(platformStr)
	if err != nil {
		return SynthesizedVariant{}, err
	}
	normalizedCLIs, err := domain.NormalizeSelectedRuntimeCLIs(selectedCLIs)
	if err != nil {
		return SynthesizedVariant{}, err
	}
	targetRepo := strings.TrimSpace(opts.TargetRepository)
	if targetRepo == "" {
		return SynthesizedVariant{}, fmt.Errorf("%w: target repository is required", ErrRegistryInspect)
	}
	platformHost := strings.TrimSpace(opts.PlatformRegistryHost)
	if platformHost == "" {
		return SynthesizedVariant{}, fmt.Errorf("%w: platform registry host is required", ErrRegistryInspect)
	}
	if opts.PlatformSigner == nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: platform registry signer is required", ErrRegistryInspect)
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultSynthesizeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	srcEffectiveRef, srcInsecure, srcAllowPrivate, srcUsePlatformAuth, err := resolveInspectTarget(fullImageRef, opts.InspectOptions)
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: %w", ErrRegistryInspect, err)
	}
	var srcNameOpts []name.Option
	if srcInsecure {
		srcNameOpts = append(srcNameOpts, name.Insecure)
	}
	srcRef, err := name.NewDigest(srcEffectiveRef, srcNameOpts...)
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: parse source image digest: %w", ErrRegistryInspect, err)
	}
	srcTr := opts.Transport
	if srcTr == nil {
		if srcAllowPrivate {
			srcTr = sharedPrivateInspectTransport()
		} else {
			srcTr = sharedPublicInspectTransport()
		}
	}
	srcLimitedTr := newVariantMetaLimitedTransport(srcTr, maxInspectResponseBytes)
	srcRemoteOpts := []remote.Option{
		remote.WithContext(ctx),
		remote.WithTransport(srcLimitedTr),
	}
	switch {
	case opts.Auth != nil:
		srcRemoteOpts = append(srcRemoteOpts, remote.WithAuth(opts.Auth))
	case srcUsePlatformAuth:
		tok, _, err := opts.PlatformSigner.Issue("runtime-variant-synthesizer", []domain.RegistryAccess{
			{Type: "repository", Name: srcRef.Context().RepositoryStr(), Actions: []string{"pull"}},
		}, timeout)
		if err != nil {
			return SynthesizedVariant{}, fmt.Errorf("%w: issue source pull token: %w", ErrRegistryInspect, err)
		}
		srcRemoteOpts = append(srcRemoteOpts, remote.WithAuth(&authn.Bearer{Token: tok}))
	default:
		srcRemoteOpts = append(srcRemoteOpts, remote.WithAuthFromKeychain(authn.DefaultKeychain))
	}

	desc, err := remote.Get(srcRef, srcRemoteOpts...)
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: fetch source runtime manifest: %w", ErrRegistryInspect, err)
	}
	srcImg, err := resolveRuntimeImageForArch(desc, arch)
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: %w", ErrRegistryInspect, err)
	}

	srcManifest, err := srcImg.Manifest()
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: read source manifest: %w", ErrRegistryInspect, err)
	}
	if srcManifest.Config.Size > maxImageConfigBytes {
		return SynthesizedVariant{}, fmt.Errorf("%w: source image config blob size %d exceeds %d bytes", ErrRegistryInspect, srcManifest.Config.Size, maxImageConfigBytes)
	}
	srcLimitedTr.setPhaseLimit(maxImageConfigBytes)
	rawCfg, err := srcImg.RawConfigFile()
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: read source config: %w", ErrRegistryInspect, err)
	}
	if len(rawCfg) > maxImageConfigBytes {
		return SynthesizedVariant{}, fmt.Errorf("%w: source image config blob exceeds %d bytes", ErrRegistryInspect, maxImageConfigBytes)
	}
	cfgFile, err := srcImg.ConfigFile()
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: decode source config: %w", ErrRegistryInspect, err)
	}
	if cfgFile == nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: source image config is empty", ErrRegistryInspect)
	}
	if cfgFile.OS != "linux" || cfgFile.Architecture != arch {
		return SynthesizedVariant{}, fmt.Errorf("%w: source image config platform is %s/%s, want linux/%s", ErrRegistryInspect, cfgFile.OS, cfgFile.Architecture, arch)
	}
	manifest, err := domain.ParseRuntimeManifestLabels(cfgFile.Config.Labels)
	if err != nil {
		return SynthesizedVariant{}, err
	}
	if len(manifest.CLIOrder) == 0 {
		return SynthesizedVariant{}, fmt.Errorf("%w: missing %s label", ErrRuntimeVariantsUnsupported, domain.RuntimeLabelCLIOrder)
	}
	layers, err := srcImg.Layers()
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: read source layers: %w", ErrRegistryInspect, err)
	}
	cliLayerCount := len(manifest.CLIOrder)
	if len(layers) <= cliLayerCount {
		return SynthesizedVariant{}, fmt.Errorf("%w: image has %d layers, expected more than %d modular CLI layers", ErrRuntimeVariantsUnsupported, len(layers), cliLayerCount)
	}
	baseLayerCount := len(layers) - cliLayerCount

	nonEmptyHistory := make([]v1.History, 0, len(layers))
	for _, h := range cfgFile.History {
		if !h.EmptyLayer {
			nonEmptyHistory = append(nonEmptyHistory, h)
		}
	}
	if len(nonEmptyHistory) != len(layers) {
		return SynthesizedVariant{}, fmt.Errorf("%w: non-empty history entries (%d) do not match layer count (%d)", ErrRuntimeVariantsUnsupported, len(nonEmptyHistory), len(layers))
	}
	for i := range baseLayerCount {
		if strings.HasPrefix(nonEmptyHistory[i].CreatedBy, "COPY /out-") {
			return SynthesizedVariant{}, fmt.Errorf("%w: unexpected modular CLI layer in base prefix at index %d (%q)", ErrRuntimeVariantsUnsupported, i, nonEmptyHistory[i].CreatedBy)
		}
	}
	for i, cliKey := range manifest.CLIOrder {
		h := nonEmptyHistory[baseLayerCount+i]
		if !matchesCLIOutLayerHistory(h.CreatedBy, cliKey) {
			return SynthesizedVariant{}, fmt.Errorf("%w: trailing layer %d history %q does not match %q", ErrRuntimeVariantsUnsupported, i, h.CreatedBy, "COPY /out-"+cliKey+"/ /")
		}
	}

	selectedSet := make(map[string]bool, len(normalizedCLIs))
	for _, key := range normalizedCLIs {
		if !slices.Contains(manifest.CLIOrder, key) {
			return SynthesizedVariant{}, fmt.Errorf("%w: provider %q is not present in runtime cli_order %v", ErrRuntimeVariantsUnsupported, key, manifest.CLIOrder)
		}
		if ver := strings.TrimSpace(manifest.CLIs[key]); ver == "" {
			return SynthesizedVariant{}, fmt.Errorf("%w: provider %q in cli_order is missing a valid version label", ErrRuntimeVariantsUnsupported, key)
		}
		selectedSet[key] = true
	}

	addendums := make([]mutate.Addendum, 0, baseLayerCount+len(normalizedCLIs))
	for i := range baseLayerCount {
		addendums = append(addendums, mutate.Addendum{
			Layer:   layers[i],
			History: nonEmptyHistory[i],
		})
	}
	for i, cliKey := range manifest.CLIOrder {
		if !selectedSet[cliKey] {
			continue
		}
		addendums = append(addendums, mutate.Addendum{
			Layer:   layers[baseLayerCount+i],
			History: nonEmptyHistory[baseLayerCount+i],
		})
	}

	baseImg := empty.Image
	if mt, merr := srcImg.MediaType(); merr == nil && mt == types.OCIManifestSchema1 {
		baseImg = mutate.MediaType(baseImg, types.OCIManifestSchema1)
		baseImg = mutate.ConfigMediaType(baseImg, types.OCIConfigJSON)
	}
	outImg, err := mutate.Append(baseImg, addendums...)
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: append variant layers: %w", ErrRegistryInspect, err)
	}
	appendedCfg, err := outImg.ConfigFile()
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: read appended config: %w", ErrRegistryInspect, err)
	}
	variantKey := domain.RuntimeVariantKey(normalizedCLIs)
	newCfg := cfgFile.DeepCopy()
	newCfg.RootFS = appendedCfg.RootFS
	newCfg.History = appendedCfg.History
	if newCfg.Config.Labels == nil {
		newCfg.Config.Labels = map[string]string{}
	} else {
		newCfg.Config.Labels = maps.Clone(newCfg.Config.Labels)
	}
	delete(newCfg.Config.Labels, domain.RuntimeLabelCLIOrder)
	for k := range newCfg.Config.Labels {
		if strings.HasPrefix(k, domain.RuntimeLabelCLIPrefix) {
			delete(newCfg.Config.Labels, k)
		}
	}
	newCfg.Config.Labels[domain.RuntimeLabelVariant] = variantKey
	installedCLIs := make(map[string]string, len(normalizedCLIs))
	for _, key := range normalizedCLIs {
		if ver, ok := manifest.CLIs[key]; ok {
			installedCLIs[key] = ver
			newCfg.Config.Labels[domain.RuntimeLabelCLIPrefix+key] = ver
		}
	}
	outImg, err = mutate.ConfigFile(outImg, newCfg)
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: apply variant config: %w", ErrRegistryInspect, err)
	}

	dstHost, dstInsecure, err := resolvePlatformPushHost(opts.InspectOptions)
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: %w", ErrRegistryInspect, err)
	}
	var dstNameOpts []name.Option
	if dstInsecure {
		dstNameOpts = append(dstNameOpts, name.Insecure)
	}
	tagSum := sha256.Sum256([]byte(srcRef.DigestStr() + "|" + variantKey + "|" + platformStr))
	tagName := "rv-" + hex.EncodeToString(tagSum[:8])
	dstTag, err := name.NewTag(dstHost+"/"+targetRepo+":"+tagName, dstNameOpts...)
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: build variant tag ref: %w", ErrRegistryInspect, err)
	}
	dstAccess := []domain.RegistryAccess{
		{Type: "repository", Name: targetRepo, Actions: []string{"pull", "push"}},
	}
	if srcUsePlatformAuth && srcRef.Context().RepositoryStr() != targetRepo {
		dstAccess = append(dstAccess, domain.RegistryAccess{
			Type: "repository", Name: srcRef.Context().RepositoryStr(), Actions: []string{"pull"},
		})
	}
	dstTok, _, err := opts.PlatformSigner.Issue("runtime-variant-synthesizer", dstAccess, timeout)
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: issue target push token: %w", ErrRegistryInspect, err)
	}
	dstTr := opts.Transport
	if dstTr == nil {
		dstTr = sharedPrivateInspectTransport()
	}
	srcLimitedTr.enterLayerStreaming()
	if err := remote.Write(dstTag, outImg,
		remote.WithContext(ctx),
		remote.WithTransport(dstTr),
		remote.WithAuth(&authn.Bearer{Token: dstTok}),
	); err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: push synthesized variant: %w", ErrRegistryInspect, err)
	}
	digest, err := outImg.Digest()
	if err != nil {
		return SynthesizedVariant{}, fmt.Errorf("%w: compute synthesized variant digest: %w", ErrRegistryInspect, err)
	}

	return SynthesizedVariant{
		VariantKey:    variantKey,
		Platform:      platformStr,
		ImageRef:      platformHost + "/" + targetRepo + "@" + digest.String(),
		InstalledCLIs: installedCLIs,
		Features:      slices.Clone(manifest.Features),
	}, nil
}

func matchesCLIOutLayerHistory(createdBy, cliKey string) bool {
	want := "COPY /out-" + cliKey + "/ /"
	if createdBy == want {
		return true
	}
	if !strings.HasPrefix(createdBy, want) {
		return false
	}
	suffix := createdBy[len(want):]
	if len(suffix) == 0 || (suffix[0] != ' ' && suffix[0] != '\t') {
		return false
	}
	rest := strings.TrimSpace(suffix)
	return rest == "" || rest == "# buildkit"
}

func parseLinuxPlatform(platformStr string) (string, error) {
	switch strings.TrimSpace(platformStr) {
	case "linux/amd64":
		return "amd64", nil
	case "linux/arm64":
		return "arm64", nil
	default:
		return "", fmt.Errorf("%w: unsupported platform %q", ErrRegistryInspect, platformStr)
	}
}

func resolveRuntimeImageForArch(desc *remote.Descriptor, arch string) (v1.Image, error) {
	if desc.MediaType.IsIndex() {
		idx, err := desc.ImageIndex()
		if err != nil {
			return nil, fmt.Errorf("read image index: %w", err)
		}
		im, err := idx.IndexManifest()
		if err != nil {
			return nil, fmt.Errorf("read index manifest: %w", err)
		}
		for _, m := range im.Manifests {
			if m.Platform != nil && m.Platform.OS == "linux" && m.Platform.Architecture == arch {
				img, err := idx.Image(m.Digest)
				if err != nil {
					return nil, fmt.Errorf("read linux/%s manifest from index: %w", arch, err)
				}
				return img, nil
			}
		}
		return nil, fmt.Errorf("image index has no linux/%s manifest", arch)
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

type variantMetaLimitedTransport struct {
	base            http.RoundTripper
	phaseLimit      atomic.Int64
	streamingLayers atomic.Bool
}

func newVariantMetaLimitedTransport(base http.RoundTripper, initialLimit int64) *variantMetaLimitedTransport {
	t := &variantMetaLimitedTransport{base: base}
	t.phaseLimit.Store(initialLimit)
	return t
}

func (t *variantMetaLimitedTransport) setPhaseLimit(limit int64) {
	t.phaseLimit.Store(limit)
}

func (t *variantMetaLimitedTransport) enterLayerStreaming() {
	t.streamingLayers.Store(true)
}

func (t *variantMetaLimitedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	var limit int64
	switch {
	case !t.streamingLayers.Load():
		limit = t.phaseLimit.Load()
	case req != nil && req.URL != nil && isOCIManifestPath(req.URL.Path):
		limit = maxInspectResponseBytes
	default:
		return resp, nil
	}
	if limit <= 0 {
		return resp, nil
	}
	if resp.ContentLength > limit {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("registry response size %d exceeds %d bytes", resp.ContentLength, limit)
	}
	resp.Body = &strictLimitReadCloser{rc: resp.Body, remain: limit}
	return resp, nil
}

func isOCIManifestPath(p string) bool {
	if !strings.HasPrefix(p, "/v2/") {
		return false
	}
	idx := strings.LastIndex(p, "/manifests/")
	if idx <= len("/v2/") {
		return false
	}
	ref := p[idx+len("/manifests/"):]
	return ref != "" && !strings.Contains(ref, "/")
}

func resolvePlatformPushHost(opts InspectOptions) (host string, insecure bool, err error) {
	if rawURL := strings.TrimSpace(opts.PlatformRegistryURL); rawURL != "" {
		u, err := url.Parse(rawURL)
		if err != nil || u.Host == "" {
			return "", false, errors.New("invalid platform registry URL")
		}
		return u.Host, strings.EqualFold(u.Scheme, "http") || isInsecureHost(strings.ToLower(u.Host), opts.InsecureRegistries), nil
	}
	h := strings.TrimSpace(opts.PlatformRegistryHost)
	return h, isInsecureHost(strings.ToLower(h), opts.InsecureRegistries), nil
}
