package registry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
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

var (
	ErrRegistryInspect              = errors.New("registry inspect failed")
	ErrRuntimeManifestConflict      = errors.New("runtime manifest conflicts across platforms")
	ErrRuntimeManifestIncomplete    = errors.New("runtime manifest is incomplete across platforms")
	ErrRuntimeManifestCLIIncomplete = domain.ErrRuntimeManifestCLIIncomplete
)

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

	ref, remoteOpts, _, err := prepareRemoteInspect(ctx, imageRef, opts, func(tr http.RoundTripper) http.RoundTripper {
		return &limitedBodyTransport{base: tr, limit: maxInspectResponseBytes}
	}, "runtime-inspector", 2*time.Minute)
	if err != nil {
		return domain.RuntimeManifest{}, err
	}

	desc, err := remote.Get(ref, remoteOpts...)
	if err != nil {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: fetch image manifest: %w", ErrRegistryInspect, err)
	}

	inspected, err := inspectRuntimeDescriptor(desc, "")
	if err != nil {
		return domain.RuntimeManifest{}, fmt.Errorf("%w: %w", ErrRegistryInspect, err)
	}
	return inspected.evidence.manifest, nil
}

func prepareRemoteInspect(
	ctx context.Context,
	imageRef string,
	opts InspectOptions,
	wrapTransport func(http.RoundTripper) http.RoundTripper,
	tokenSubject string,
	tokenTTL time.Duration,
) (name.Digest, []remote.Option, bool, error) {
	effectiveRef, insecure, allowPrivate, usePlatformAuth, err := resolveInspectTarget(imageRef, opts)
	if err != nil {
		return name.Digest{}, nil, false, fmt.Errorf("%w: %w", ErrRegistryInspect, err)
	}
	var nameOpts []name.Option
	if insecure {
		nameOpts = append(nameOpts, name.Insecure)
	}
	ref, err := name.NewDigest(effectiveRef, nameOpts...)
	if err != nil {
		return name.Digest{}, nil, false, fmt.Errorf("%w: parse image digest: %w", ErrRegistryInspect, err)
	}
	tr := opts.Transport
	if tr == nil {
		if allowPrivate {
			tr = sharedPrivateInspectTransport()
		} else {
			tr = sharedPublicInspectTransport()
		}
	}
	if wrapTransport != nil {
		tr = wrapTransport(tr)
	}
	remoteOpts := []remote.Option{
		remote.WithContext(ctx),
		remote.WithTransport(tr),
	}
	switch {
	case opts.Auth != nil:
		remoteOpts = append(remoteOpts, remote.WithAuth(opts.Auth))
	case usePlatformAuth && opts.PlatformSigner != nil:
		tok, _, err := opts.PlatformSigner.Issue(tokenSubject, []domain.RegistryAccess{
			{Type: "repository", Name: ref.Context().RepositoryStr(), Actions: []string{"pull"}},
		}, tokenTTL)
		if err != nil {
			return name.Digest{}, nil, false, fmt.Errorf("%w: issue platform registry token: %w", ErrRegistryInspect, err)
		}
		remoteOpts = append(remoteOpts, remote.WithAuth(&authn.Bearer{Token: tok}))
	default:
		remoteOpts = append(remoteOpts, remote.WithAuthFromKeychain(authn.DefaultKeychain))
	}
	return ref, remoteOpts, usePlatformAuth, nil
}

type runtimeManifestEvidence struct {
	manifest          domain.RuntimeManifest
	labels            map[string]string
	platform          string
	runtimeAgentKnown bool
	minClientKnown    bool
	featuresKnown     bool
	settingsKnown     bool
	variantKnown      bool
	cliKnown          bool
	migrationsKnown   bool
	controlledKnown   bool
}

type inspectedRuntimeImage struct {
	image    v1.Image
	evidence runtimeManifestEvidence
}

func inspectRuntimeDescriptor(desc *remote.Descriptor, wantedArch string) (inspectedRuntimeImage, error) {
	if desc == nil {
		return inspectedRuntimeImage{}, errors.New("registry returned an empty descriptor")
	}
	if desc.MediaType.IsIndex() {
		idx, err := desc.ImageIndex()
		if err != nil {
			return inspectedRuntimeImage{}, fmt.Errorf("read image index: %w", err)
		}
		im, err := idx.IndexManifest()
		if err != nil {
			return inspectedRuntimeImage{}, fmt.Errorf("read index manifest: %w", err)
		}
		entries := make([]inspectedRuntimeImage, 0, len(im.Manifests))
		seenPlatforms := make(map[string]struct{}, len(im.Manifests))
		for _, descriptor := range im.Manifests {
			if isAttestationDescriptor(descriptor) {
				continue
			}
			if descriptor.Platform == nil {
				return inspectedRuntimeImage{}, errors.New("image index contains a manifest without a platform")
			}
			if descriptor.Platform.OS != "linux" || !isSupportedRuntimeArch(descriptor.Platform.Architecture) {
				return inspectedRuntimeImage{}, fmt.Errorf("image index contains unsupported platform %s/%s", descriptor.Platform.OS, descriptor.Platform.Architecture)
			}
			platform := descriptor.Platform.OS + "/" + descriptor.Platform.Architecture
			if _, exists := seenPlatforms[platform]; exists {
				return inspectedRuntimeImage{}, fmt.Errorf("image index contains duplicate platform %s", platform)
			}
			seenPlatforms[platform] = struct{}{}
			img, err := idx.Image(descriptor.Digest)
			if err != nil {
				return inspectedRuntimeImage{}, fmt.Errorf("read %s manifest: %w", platform, err)
			}
			entry, err := inspectRuntimeImage(img, descriptor.Platform)
			if err != nil {
				return inspectedRuntimeImage{}, fmt.Errorf("inspect %s: %w", platform, err)
			}
			entries = append(entries, entry)
		}
		if len(entries) == 0 {
			return inspectedRuntimeImage{}, errors.New("image index contains no supported runtime platform")
		}
		for i := 1; i < len(entries); i++ {
			if err := compareRuntimeManifestEvidence(entries[0].evidence, entries[i].evidence); err != nil {
				return inspectedRuntimeImage{}, err
			}
		}
		want := wantedArch
		if want == "" {
			want = "amd64"
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.evidence.platform, "/"+want) {
				return entry, nil
			}
		}
		if wantedArch == "" && len(entries) == 1 {
			return entries[0], nil
		}
		return inspectedRuntimeImage{}, fmt.Errorf("image index has no linux/%s manifest", want)
	}
	if !desc.MediaType.IsImage() {
		return inspectedRuntimeImage{}, fmt.Errorf("unsupported OCI media type %q", desc.MediaType)
	}
	img, err := desc.Image()
	if err != nil {
		return inspectedRuntimeImage{}, fmt.Errorf("read image manifest: %w", err)
	}
	entry, err := inspectRuntimeImage(img, nil)
	if err != nil {
		return inspectedRuntimeImage{}, err
	}
	if wantedArch != "" && entry.evidence.platform != "linux/"+wantedArch {
		return inspectedRuntimeImage{}, fmt.Errorf("single-arch image is %s, want linux/%s", entry.evidence.platform, wantedArch)
	}
	return entry, nil
}

func validRuntimeConfigJSON(raw []byte) bool {
	root, ok := domain.UniqueJSONObject(raw, nil)
	if !ok {
		return false
	}
	for key := range root {
		for _, field := range []string{"config", "architecture", "os", "rootfs", "history"} {
			if key != field && strings.EqualFold(key, field) {
				return false
			}
		}
	}
	config, ok := domain.UniqueJSONObject(root["config"], nil)
	if !ok {
		return false
	}
	for key := range config {
		if key != "Labels" && strings.EqualFold(key, "Labels") {
			return false
		}
	}
	labels, ok := domain.UniqueJSONObject(config["Labels"], nil)
	if !ok {
		return false
	}
	for key, value := range labels {
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, domain.RuntimeLabelPrefix) && (key != lower || value[0] != '"') {
			return false
		}
	}
	return true
}

func inspectRuntimeImage(img v1.Image, expected *v1.Platform) (inspectedRuntimeImage, error) {
	manifest, err := img.Manifest()
	if err != nil {
		return inspectedRuntimeImage{}, fmt.Errorf("read image manifest: %w", err)
	}
	if manifest.Config.Size < 0 || manifest.Config.Size > maxImageConfigBytes {
		return inspectedRuntimeImage{}, fmt.Errorf("image config blob size %d exceeds %d bytes", manifest.Config.Size, maxImageConfigBytes)
	}
	rawCfg, err := img.RawConfigFile()
	if err != nil {
		return inspectedRuntimeImage{}, fmt.Errorf("read image config: %w", err)
	}
	if len(rawCfg) > maxImageConfigBytes {
		return inspectedRuntimeImage{}, fmt.Errorf("image config blob exceeds %d bytes", maxImageConfigBytes)
	}
	if !validRuntimeConfigJSON(rawCfg) {
		return inspectedRuntimeImage{}, fmt.Errorf("%w: invalid or ambiguous image config", domain.ErrInvalidRuntimeManifest)
	}
	cfgFile, err := v1.ParseConfigFile(bytes.NewReader(rawCfg))
	if err != nil {
		return inspectedRuntimeImage{}, fmt.Errorf("decode image config: %w", err)
	}
	if cfgFile == nil {
		return inspectedRuntimeImage{}, errors.New("image config is empty")
	}
	if cfgFile.OS != "" && cfgFile.OS != "linux" {
		return inspectedRuntimeImage{}, fmt.Errorf("image config declares unsupported OS %q", cfgFile.OS)
	}
	if cfgFile.Architecture != "" && !isSupportedRuntimeArch(cfgFile.Architecture) {
		return inspectedRuntimeImage{}, fmt.Errorf("image config declares unsupported architecture %q", cfgFile.Architecture)
	}
	if expected != nil {
		if cfgFile.OS != expected.OS {
			return inspectedRuntimeImage{}, fmt.Errorf("image config platform is %s/%s, descriptor declares %s/%s", cfgFile.OS, cfgFile.Architecture, expected.OS, expected.Architecture)
		}
		if cfgFile.Architecture != expected.Architecture {
			return inspectedRuntimeImage{}, fmt.Errorf("image config platform is %s/%s, descriptor declares %s/%s", cfgFile.OS, cfgFile.Architecture, expected.OS, expected.Architecture)
		}
	}
	evidence, err := parseRuntimeManifestEvidence(cfgFile.Config.Labels)
	if err != nil {
		return inspectedRuntimeImage{}, err
	}
	arch := cfgFile.Architecture
	if expected != nil {
		arch = expected.Architecture
	}
	if arch == "" {
		arch = "unknown"
	}
	evidence.platform = "linux/" + arch
	return inspectedRuntimeImage{image: img, evidence: evidence}, nil
}

func parseRuntimeManifestEvidence(labels map[string]string) (runtimeManifestEvidence, error) {
	rawCA2 := strings.TrimSpace(labels[domain.RuntimeLabelControlledAccessV2])
	if rawCA2 != "" && rawCA2 != "true" && rawCA2 != "false" {
		return runtimeManifestEvidence{}, fmt.Errorf("invalid %s value %q, want true or false", domain.RuntimeLabelControlledAccessV2, rawCA2)
	}
	manifest, err := domain.ParseRuntimeManifestLabels(labels)
	if err != nil {
		return runtimeManifestEvidence{}, err
	}
	clis := maps.Clone(manifest.CLIs)
	variant := strings.TrimSpace(labels[domain.RuntimeLabelVariant])
	orderKnown := manifest.CLIOrderKnown
	if orderKnown && !manifest.CLIsKnown && len(manifest.CLIOrder) > 0 {
		return runtimeManifestEvidence{}, fmt.Errorf("%w: cli_order references missing CLI labels", ErrRuntimeManifestCLIIncomplete)
	}
	if variant == domain.RuntimeVariantBase && (len(clis) != 0 || orderKnown) {
		return runtimeManifestEvidence{}, fmt.Errorf("%w: base runtime variant declares provider CLIs", ErrRuntimeManifestCLIIncomplete)
	}
	return runtimeManifestEvidence{
		manifest:          manifest,
		labels:            maps.Clone(labels),
		runtimeAgentKnown: manifest.RuntimeAgentVersionKnown,
		minClientKnown:    manifest.MinClientVersionKnown,
		featuresKnown:     manifest.FeaturesKnown,
		settingsKnown:     manifest.SettingsDefaultsDigestKnown,
		variantKnown:      manifest.VariantKnown,
		cliKnown:          manifest.CLIsKnown,
		migrationsKnown:   manifest.T3V2MigrationsKnown,
		controlledKnown:   manifest.ControlledAccessV2Known,
	}, nil
}

func compareRuntimeManifestEvidence(a, b runtimeManifestEvidence) error {
	platforms := a.platform + " and " + b.platform
	if a.manifest.Schema != b.manifest.Schema || a.manifest.Version != b.manifest.Version || a.manifest.T3Version != b.manifest.T3Version {
		return fmt.Errorf("%w: schema/version/T3 mismatch between %s", ErrRuntimeManifestConflict, platforms)
	}
	if err := compareOptionalString("runtime_agent_version", a.runtimeAgentKnown, a.manifest.RuntimeAgentVersion, b.runtimeAgentKnown, b.manifest.RuntimeAgentVersion, platforms); err != nil {
		return err
	}
	if err := compareOptionalString("min_client_version", a.minClientKnown, a.manifest.MinClientVersion, b.minClientKnown, b.manifest.MinClientVersion, platforms); err != nil {
		return err
	}
	if a.featuresKnown != b.featuresKnown {
		return fmt.Errorf("%w: features present on only one of %s", ErrRuntimeManifestIncomplete, platforms)
	}
	if a.featuresKnown && !slices.Equal(a.manifest.Features, b.manifest.Features) {
		return fmt.Errorf("%w: features differ between %s", ErrRuntimeManifestConflict, platforms)
	}
	if err := compareOptionalString("settings_defaults_digest", a.settingsKnown, a.manifest.SettingsDefaultsDigest, b.settingsKnown, b.manifest.SettingsDefaultsDigest, platforms); err != nil {
		return err
	}
	if a.variantKnown != b.variantKnown {
		return fmt.Errorf("%w: variant label present on only one of %s", ErrRuntimeManifestIncomplete, platforms)
	}
	if a.variantKnown && a.manifest.Variant != b.manifest.Variant {
		return fmt.Errorf("%w: variant differs between %s", ErrRuntimeManifestConflict, platforms)
	}
	if a.cliKnown != b.cliKnown {
		return fmt.Errorf("%w: CLI metadata present on only one of %s", ErrRuntimeManifestIncomplete, platforms)
	}
	if a.cliKnown && (!maps.Equal(a.manifest.CLIs, b.manifest.CLIs) || !slices.Equal(a.manifest.CLIOrder, b.manifest.CLIOrder)) {
		return fmt.Errorf("%w: CLI metadata differs between %s", ErrRuntimeManifestConflict, platforms)
	}
	if a.migrationsKnown != b.migrationsKnown {
		return fmt.Errorf("%w: migration metadata present on only one of %s", ErrRuntimeManifestIncomplete, platforms)
	}
	if a.migrationsKnown && !slices.Equal(a.manifest.T3V2Migrations, b.manifest.T3V2Migrations) {
		return fmt.Errorf("%w: migration metadata differs between %s", ErrRuntimeManifestConflict, platforms)
	}
	if a.controlledKnown != b.controlledKnown {
		return fmt.Errorf("%w: controlled access metadata present on only one of %s", ErrRuntimeManifestIncomplete, platforms)
	}
	if a.controlledKnown && a.manifest.ControlledAccessV2 != b.manifest.ControlledAccessV2 {
		return fmt.Errorf("%w: controlled access metadata differs between %s", ErrRuntimeManifestConflict, platforms)
	}
	return nil
}

func compareOptionalString(field string, aKnown bool, a string, bKnown bool, b string, platforms string) error {
	if aKnown != bKnown {
		return fmt.Errorf("%w: %s present on only one of %s", ErrRuntimeManifestIncomplete, field, platforms)
	}
	if aKnown && a != b {
		return fmt.Errorf("%w: %s differs between %s", ErrRuntimeManifestConflict, field, platforms)
	}
	return nil
}

func isSupportedRuntimeArch(arch string) bool {
	return arch == "amd64" || arch == "arm64"
}

func isAttestationDescriptor(descriptor v1.Descriptor) bool {
	if descriptor.Platform == nil || descriptor.Platform.OS != "unknown" || descriptor.Platform.Architecture != "unknown" {
		return false
	}
	return descriptor.Annotations["vnd.docker.reference.type"] == "attestation-manifest" || descriptor.Annotations["vnd.docker.reference.digest"] != ""
}

func validateRuntimeVariantMetadata(source runtimeManifestEvidence, labels map[string]string, variantKey string, installedCLIs map[string]string) error {
	variant, err := parseRuntimeManifestEvidence(labels)
	if err != nil {
		return err
	}
	if variant.manifest.Schema != source.manifest.Schema || variant.manifest.Version != source.manifest.Version || variant.manifest.T3Version != source.manifest.T3Version ||
		!slices.Equal(variant.manifest.Features, source.manifest.Features) ||
		variant.manifest.RuntimeAgentVersion != source.manifest.RuntimeAgentVersion ||
		variant.manifest.MinClientVersion != source.manifest.MinClientVersion ||
		variant.manifest.SettingsDefaultsDigest != source.manifest.SettingsDefaultsDigest ||
		!slices.Equal(variant.manifest.T3V2Migrations, source.manifest.T3V2Migrations) ||
		variant.manifest.ControlledAccessV2 != source.manifest.ControlledAccessV2 {
		return fmt.Errorf("%w: variant changed a protected runtime field", ErrRuntimeManifestConflict)
	}
	for _, key := range []string{
		domain.RuntimeLabelSchema,
		domain.RuntimeLabelVersion,
		domain.RuntimeLabelT3Version,
		domain.RuntimeLabelRuntimeAgentVersion,
		domain.RuntimeLabelMinClientVersion,
		domain.RuntimeLabelFeatures,
		domain.RuntimeLabelSettingsDefaultsDigest,
		domain.RuntimeLabelT3V2Migrations,
		domain.RuntimeLabelControlledAccessV2,
	} {
		if strings.TrimSpace(source.labels[key]) != strings.TrimSpace(labels[key]) {
			return fmt.Errorf("%w: variant changed protected label %s", ErrRuntimeManifestConflict, key)
		}
	}
	if variant.manifest.Variant != variantKey {
		return fmt.Errorf("%w: variant label is %q, want %q", ErrRuntimeManifestConflict, variant.manifest.Variant, variantKey)
	}
	if !maps.Equal(variant.manifest.CLIs, installedCLIs) || len(variant.manifest.CLIOrder) != 0 {
		return fmt.Errorf("%w: variant CLI metadata does not match selected providers", ErrRuntimeManifestConflict)
	}
	return nil
}

type limitedBodyTransport struct {
	base  http.RoundTripper
	limit int64
}

func limitResponseBody(resp *http.Response, limit int64) (*http.Response, error) {
	if resp.ContentLength > limit {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("registry response size %d exceeds %d bytes", resp.ContentLength, limit)
	}
	resp.Body = &strictLimitReadCloser{rc: resp.Body, remain: limit}
	return resp, nil
}

func (t *limitedBodyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	return limitResponseBody(resp, t.limit)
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
