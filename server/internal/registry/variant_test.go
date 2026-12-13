package registry

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/opengent7/opengent/server/internal/domain"
)

func makeTarLayer(t *testing.T, files map[string]string) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, p := range keys {
		body := files[p]
		if err := tw.WriteHeader(&tar.Header{Name: p, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(raw)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return layer
}

func buildModularFullImage(t *testing.T, arch string) (v1.Image, []v1.Hash) {
	t.Helper()
	cliOrder := []string{"claude-code", "codex", "opencode", "pi", "antigravity"}
	baseLayer := makeTarLayer(t, map[string]string{"opt/opengent/runtime.json": `{"schema":1,"version":"v0.2.0","t3_version":"0.1.15","features":["managed_policy"],"clis":{}}`})
	addendums := []mutate.Addendum{
		{Layer: baseLayer, History: v1.History{CreatedBy: "RUN write-runtime-manifest.py"}},
	}
	for _, key := range cliOrder {
		l := makeTarLayer(t, map[string]string{
			"opt/opengent/runtime.d/cli/" + key + ".json": `{"key":"` + key + `","version":"1.0.0"}`,
			"usr/local/bin/" + key:                        "bin-" + key + "-" + arch,
		})
		addendums = append(addendums, mutate.Addendum{
			Layer:   l,
			History: v1.History{CreatedBy: "COPY /out-" + key + "/ / # buildkit"},
		})
	}
	img, err := mutate.Append(empty.Image, addendums...)
	if err != nil {
		t.Fatal(err)
	}
	cfgFile, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg := cfgFile.DeepCopy()
	cfg.OS = "linux"
	cfg.Architecture = arch
	cfg.Config.Entrypoint = []string{"tini", "--", "/opt/opengent/runtime/og-init"}
	cfg.Config.Env = []string{"OPENGENT_T3_BIN=/usr/local/bin/t3"}
	cfg.Config.Labels = map[string]string{
		domain.RuntimeLabelSchema:                    "1",
		domain.RuntimeLabelVersion:                   "v0.2.0",
		domain.RuntimeLabelT3Version:                 "0.1.15",
		domain.RuntimeLabelFeatures:                  "ide:code-server,managed_policy",
		domain.RuntimeLabelVariant:                   domain.RuntimeVariantFull,
		domain.RuntimeLabelCLIOrder:                  strings.Join(cliOrder, ","),
		domain.RuntimeLabelCLIPrefix + "claude-code": "2.1.300",
		domain.RuntimeLabelCLIPrefix + "codex":       "0.162.1",
		domain.RuntimeLabelCLIPrefix + "opencode":    "2.4.6",
		domain.RuntimeLabelCLIPrefix + "pi":          "1.8.0",
		domain.RuntimeLabelCLIPrefix + "antigravity": "1.5.26",
	}
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	digests := make([]v1.Hash, len(layers))
	for i, l := range layers {
		d, err := l.Digest()
		if err != nil {
			t.Fatal(err)
		}
		digests[i] = d
	}
	return img, digests
}

func testRegistrySigner(t *testing.T) *Signer {
	t.Helper()
	now := time.Now().UTC()
	keyPEM, certPEM, err := GenerateKeyPair("test", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSigner(keyPEM, certPEM, "test-issuer", "test-registry", fixedClock{now})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSynthesizeRuntimeVariantMultiArchAndLayerIdentity(t *testing.T) {
	srcSrv := httptest.NewServer(ggcrregistry.New())
	t.Cleanup(srcSrv.Close)
	srcURL, _ := url.Parse(srcSrv.URL)

	dstSrv := httptest.NewServer(ggcrregistry.New())
	t.Cleanup(dstSrv.Close)

	amdImg, amdDigests := buildModularFullImage(t, "amd64")
	armImg, armDigests := buildModularFullImage(t, "arm64")
	idx := mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: amdImg, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}},
		mutate.IndexAddendum{Add: armImg, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}}},
	)
	srcTag, err := name.NewTag(srcURL.Host+"/opengent/runtime:v0.2.0", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(srcTag, idx, remote.WithTransport(srcSrv.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	idxDigest, err := idx.Digest()
	if err != nil {
		t.Fatal(err)
	}
	fullRef := srcURL.Host + "/opengent/runtime@" + idxDigest.String()

	opts := SynthesizeOptions{
		InspectOptions: InspectOptions{
			Transport:            srcSrv.Client().Transport,
			InsecureRegistries:   []string{srcURL.Host},
			PlatformRegistryHost: "registry.opengent.test",
			PlatformRegistryURL:  dstSrv.URL,
			PlatformSigner:       testRegistrySigner(t),
		},
		TargetRepository: "opengent/platform/runtime-variants",
	}

	// 1. Synthesize single-provider codex variant on linux/amd64.
	got, err := SynthesizeRuntimeVariant(t.Context(), fullRef, "linux/amd64", []string{"codex"}, opts)
	if err != nil {
		t.Fatalf("SynthesizeRuntimeVariant(codex): %v", err)
	}
	if got.VariantKey != "codex" || got.Platform != "linux/amd64" {
		t.Fatalf("unexpected variant metadata: %+v", got)
	}
	if !strings.HasPrefix(got.ImageRef, "registry.opengent.test/opengent/platform/runtime-variants@sha256:") {
		t.Fatalf("unexpected variant image ref: %q", got.ImageRef)
	}
	wantCLIs := map[string]string{"codex": "0.162.1"}
	if !maps.Equal(got.InstalledCLIs, wantCLIs) {
		t.Fatalf("InstalledCLIs = %v, want %v", got.InstalledCLIs, wantCLIs)
	}

	// Verify pulled synthesized image from dstSrv has bit-for-bit identical base + codex layer digests!
	dstURL, _ := url.Parse(dstSrv.URL)
	_, digestPart, _ := strings.Cut(got.ImageRef, "@")
	pulledRef, err := name.NewDigest(dstURL.Host+"/opengent/platform/runtime-variants@"+digestPart, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	pulledImg, err := remote.Image(pulledRef, remote.WithTransport(dstSrv.Client().Transport))
	if err != nil {
		t.Fatalf("pull synthesized image: %v", err)
	}
	pulledLayers, err := pulledImg.Layers()
	if err != nil {
		t.Fatal(err)
	}
	if len(pulledLayers) != 2 {
		t.Fatalf("len(pulledLayers) = %d, want 2 (base + codex)", len(pulledLayers))
	}
	d0, _ := pulledLayers[0].Digest()
	d1, _ := pulledLayers[1].Digest()
	if d0 != amdDigests[0] || d1 != amdDigests[2] {
		t.Fatalf("layer digests = [%s, %s], want exact base (%s) + codex (%s)", d0, d1, amdDigests[0], amdDigests[2])
	}
	pulledCfg, err := pulledImg.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	if pulledCfg.Config.Labels[domain.RuntimeLabelVariant] != "codex" {
		t.Fatalf("variant label = %q, want codex", pulledCfg.Config.Labels[domain.RuntimeLabelVariant])
	}
	if _, hasOrder := pulledCfg.Config.Labels[domain.RuntimeLabelCLIOrder]; hasOrder {
		t.Fatal("synthesized variant should not carry cli_order label")
	}
	if _, hasClaude := pulledCfg.Config.Labels[domain.RuntimeLabelCLIPrefix+"claude-code"]; hasClaude {
		t.Fatal("synthesized codex variant must not carry claude-code CLI label")
	}
	if !slices.Equal(pulledCfg.Config.Entrypoint, []string{"tini", "--", "/opt/opengent/runtime/og-init"}) {
		t.Fatalf("entrypoint lost: %v", pulledCfg.Config.Entrypoint)
	}

	// 2. Synthesize 0-provider base variant on linux/arm64.
	gotBase, err := SynthesizeRuntimeVariant(t.Context(), fullRef, "linux/arm64", []string{}, opts)
	if err != nil {
		t.Fatalf("SynthesizeRuntimeVariant(base, arm64): %v", err)
	}
	if gotBase.VariantKey != domain.RuntimeVariantBase || len(gotBase.InstalledCLIs) != 0 {
		t.Fatalf("unexpected base variant: %+v", gotBase)
	}
	_, baseDigest, _ := strings.Cut(gotBase.ImageRef, "@")
	pulledBaseRef, _ := name.NewDigest(dstURL.Host+"/opengent/platform/runtime-variants@"+baseDigest, name.Insecure)
	pulledBaseImg, err := remote.Image(pulledBaseRef, remote.WithTransport(dstSrv.Client().Transport))
	if err != nil {
		t.Fatal(err)
	}
	baseLayers, _ := pulledBaseImg.Layers()
	if len(baseLayers) != 1 {
		t.Fatalf("base variant layer count = %d, want 1", len(baseLayers))
	}
	bd0, _ := baseLayers[0].Digest()
	if bd0 != armDigests[0] {
		t.Fatalf("arm64 base layer digest = %s, want %s", bd0, armDigests[0])
	}
}

func TestSynthesizeRuntimeVariantRejectsNonModularImage(t *testing.T) {
	srv := httptest.NewServer(ggcrregistry.New())
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)

	legacyImg := buildLabeledImage(t, map[string]string{
		domain.RuntimeLabelSchema:              "1",
		domain.RuntimeLabelVersion:             "v0.1.15",
		domain.RuntimeLabelT3Version:           "0.1.15",
		domain.RuntimeLabelFeatures:            "managed_policy",
		domain.RuntimeLabelCLIPrefix + "codex": "0.162.1",
	})
	lcfg, _ := legacyImg.ConfigFile()
	lcfg = lcfg.DeepCopy()
	lcfg.OS, lcfg.Architecture = "linux", "amd64"
	legacyImg, err := mutate.ConfigFile(legacyImg, lcfg)
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := name.NewTag(u.Host+"/opengent/runtime:legacy", name.Insecure)
	if err := remote.Write(tag, legacyImg, remote.WithTransport(srv.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	d, _ := legacyImg.Digest()
	_, err = SynthesizeRuntimeVariant(t.Context(), u.Host+"/opengent/runtime@"+d.String(), "linux/amd64", []string{"codex"}, SynthesizeOptions{
		InspectOptions: InspectOptions{
			Transport:            srv.Client().Transport,
			InsecureRegistries:   []string{u.Host},
			PlatformRegistryHost: "registry.opengent.test",
			PlatformRegistryURL:  srv.URL,
			PlatformSigner:       testRegistrySigner(t),
		},
		TargetRepository: "opengent/platform/runtime-variants",
	})
	if !errors.Is(err, ErrRuntimeVariantsUnsupported) {
		t.Fatalf("legacy image err = %v, want %v", err, ErrRuntimeVariantsUnsupported)
	}

	// BuildKit history with indistinguishable generic "COPY /out/ / # buildkit" must also be rejected.
	badLayer := makeTarLayer(t, map[string]string{"usr/local/bin/codex": "x"})
	baseLayer := makeTarLayer(t, map[string]string{"opt/opengent/runtime.json": "{}"})
	ambiguousImg, err := mutate.Append(empty.Image,
		mutate.Addendum{Layer: baseLayer, History: v1.History{CreatedBy: "RUN write-runtime-manifest.py # buildkit"}},
		mutate.Addendum{Layer: badLayer, History: v1.History{CreatedBy: "COPY /out/ / # buildkit"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	acfg, _ := ambiguousImg.ConfigFile()
	acfg = acfg.DeepCopy()
	acfg.OS, acfg.Architecture = "linux", "amd64"
	acfg.Config.Labels = map[string]string{
		domain.RuntimeLabelSchema:              "1",
		domain.RuntimeLabelVersion:             "v0.2.0",
		domain.RuntimeLabelT3Version:           "0.1.15",
		domain.RuntimeLabelFeatures:            "managed_policy",
		domain.RuntimeLabelCLIOrder:            "codex",
		domain.RuntimeLabelCLIPrefix + "codex": "0.162.1",
	}
	ambiguousImg, err = mutate.ConfigFile(ambiguousImg, acfg)
	if err != nil {
		t.Fatal(err)
	}
	ambTag, _ := name.NewTag(u.Host+"/opengent/runtime:ambiguous", name.Insecure)
	if err := remote.Write(ambTag, ambiguousImg, remote.WithTransport(srv.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	ad, _ := ambiguousImg.Digest()
	_, err = SynthesizeRuntimeVariant(t.Context(), u.Host+"/opengent/runtime@"+ad.String(), "linux/amd64", []string{"codex"}, SynthesizeOptions{
		InspectOptions: InspectOptions{
			Transport:            srv.Client().Transport,
			InsecureRegistries:   []string{u.Host},
			PlatformRegistryHost: "registry.opengent.test",
			PlatformRegistryURL:  srv.URL,
			PlatformSigner:       testRegistrySigner(t),
		},
		TargetRepository: "opengent/platform/runtime-variants",
	})
	if !errors.Is(err, ErrRuntimeVariantsUnsupported) {
		t.Fatalf("ambiguous BuildKit COPY /out/ history err = %v, want %v", err, ErrRuntimeVariantsUnsupported)
	}
}

func TestSynthesizeRuntimeVariantRejectsMismatchedArchAndOversizedConfig(t *testing.T) {
	srv := httptest.NewServer(ggcrregistry.New())
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)

	baseOpts := SynthesizeOptions{
		InspectOptions: InspectOptions{
			Transport:            srv.Client().Transport,
			InsecureRegistries:   []string{u.Host},
			PlatformRegistryHost: "registry.opengent.test",
			PlatformRegistryURL:  srv.URL,
			PlatformSigner:       testRegistrySigner(t),
		},
		TargetRepository: "opengent/platform/runtime-variants",
	}

	// 1. Multi-arch index whose descriptor claims linux/amd64 but underlying config is linux/arm64 must be rejected.
	armImg, _ := buildModularFullImage(t, "arm64")
	spoofIdx := mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: armImg, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}},
	)
	spoofTag, _ := name.NewTag(u.Host+"/opengent/runtime:spoof-index", name.Insecure)
	if err := remote.WriteIndex(spoofTag, spoofIdx, remote.WithTransport(srv.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	sd, _ := spoofIdx.Digest()
	if _, err := SynthesizeRuntimeVariant(t.Context(), u.Host+"/opengent/runtime@"+sd.String(), "linux/amd64", []string{"codex"}, baseOpts); !errors.Is(err, ErrRegistryInspect) {
		t.Fatalf("spoofed multi-arch index err = %v, want %v", err, ErrRegistryInspect)
	}

	// 2. Single-arch image with empty OS/Architecture must be rejected.
	noArchImg, _ := buildModularFullImage(t, "amd64")
	ncfg, _ := noArchImg.ConfigFile()
	ncfg = ncfg.DeepCopy()
	ncfg.OS, ncfg.Architecture = "", ""
	noArchImg, err := mutate.ConfigFile(noArchImg, ncfg)
	if err != nil {
		t.Fatal(err)
	}
	naTag, _ := name.NewTag(u.Host+"/opengent/runtime:no-arch", name.Insecure)
	if err := remote.Write(naTag, noArchImg, remote.WithTransport(srv.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	nad, _ := noArchImg.Digest()
	if _, err := SynthesizeRuntimeVariant(t.Context(), u.Host+"/opengent/runtime@"+nad.String(), "linux/amd64", []string{"codex"}, baseOpts); !errors.Is(err, ErrRegistryInspect) {
		t.Fatalf("empty arch single-arch err = %v, want %v", err, ErrRegistryInspect)
	}

	// 3. Oversized config blob (> 1 MiB) must be rejected before decoding.
	bigCfgImg, _ := buildModularFullImage(t, "amd64")
	bcfg, _ := bigCfgImg.ConfigFile()
	bcfg = bcfg.DeepCopy()
	bcfg.Config.Labels["io.opengent.test.padding"] = strings.Repeat("x", maxImageConfigBytes+1024)
	bigCfgImg, err = mutate.ConfigFile(bigCfgImg, bcfg)
	if err != nil {
		t.Fatal(err)
	}
	bigTag, _ := name.NewTag(u.Host+"/opengent/runtime:big-config", name.Insecure)
	if err := remote.Write(bigTag, bigCfgImg, remote.WithTransport(srv.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	bd, _ := bigCfgImg.Digest()
	if _, err := SynthesizeRuntimeVariant(t.Context(), u.Host+"/opengent/runtime@"+bd.String(), "linux/amd64", []string{"codex"}, baseOpts); !errors.Is(err, ErrRegistryInspect) {
		t.Fatalf("oversized config blob err = %v, want %v", err, ErrRegistryInspect)
	}

	// 4. Uppercase OS/Architecture (LINUX/AMD64) must be rejected strictly (single-arch and multi-arch index).
	upperImg, _ := buildModularFullImage(t, "amd64")
	ucfg, _ := upperImg.ConfigFile()
	ucfg = ucfg.DeepCopy()
	ucfg.OS, ucfg.Architecture = "LINUX", "AMD64"
	upperImg, err = mutate.ConfigFile(upperImg, ucfg)
	if err != nil {
		t.Fatal(err)
	}
	upperTag, _ := name.NewTag(u.Host+"/opengent/runtime:upper-arch", name.Insecure)
	if err := remote.Write(upperTag, upperImg, remote.WithTransport(srv.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	ud, _ := upperImg.Digest()
	if _, err := SynthesizeRuntimeVariant(t.Context(), u.Host+"/opengent/runtime@"+ud.String(), "linux/amd64", []string{"codex"}, baseOpts); !errors.Is(err, ErrRegistryInspect) {
		t.Fatalf("uppercase single-arch err = %v, want %v", err, ErrRegistryInspect)
	}

	amdImg, _ := buildModularFullImage(t, "amd64")
	upperIdx := mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: amdImg, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "LINUX", Architecture: "AMD64"}}},
	)
	upperIdxTag, _ := name.NewTag(u.Host+"/opengent/runtime:upper-index", name.Insecure)
	if err := remote.WriteIndex(upperIdxTag, upperIdx, remote.WithTransport(srv.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	uid, _ := upperIdx.Digest()
	if _, err := SynthesizeRuntimeVariant(t.Context(), u.Host+"/opengent/runtime@"+uid.String(), "linux/amd64", []string{"codex"}, baseOpts); !errors.Is(err, ErrRegistryInspect) {
		t.Fatalf("uppercase index descriptor err = %v, want %v", err, ErrRegistryInspect)
	}
}

func TestVariantMetaLimitedTransportManifestPathMatching(t *testing.T) {
	if !isOCIManifestPath("/v2/team/runtime/manifests/sha256:abc") {
		t.Fatal("expected standard manifest path to match")
	}
	if !isOCIManifestPath("/v2/team/manifests/runtime/manifests/latest") {
		t.Fatal("expected repo containing /manifests/ manifest endpoint to match")
	}
	if isOCIManifestPath("/v2/team/manifests/runtime/blobs/sha256:abc") {
		t.Fatal("repo containing /manifests/ blob path must NOT match manifest endpoint")
	}
	if isOCIManifestPath("/v2/manifests/sha256:abc") || isOCIManifestPath("/v2/repo/manifests/") {
		t.Fatal("malformed manifest path must NOT match")
	}

	// Verify >4 MiB blob response succeeds in layer streaming mode even when repo name contains "/manifests/".
	const blobSize = maxInspectResponseBytes + 128*1024
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(blobSize))
		_, _ = w.Write(bytes.Repeat([]byte("a"), blobSize))
	}))
	defer srv.Close()

	tr := newVariantMetaLimitedTransport(srv.Client().Transport, maxInspectResponseBytes)
	tr.enterLayerStreaming()

	blobReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v2/team/manifests/runtime/blobs/sha256:deadbeef", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(blobReq)
	if err != nil {
		t.Fatalf("layer blob in repo containing /manifests/ unexpectedly blocked: %v", err)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if err != nil || n != blobSize {
		t.Fatalf("read layer blob = (%d, %v), want (%d, nil)", n, err, blobSize)
	}

	manifestReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v2/team/manifests/runtime/manifests/sha256:deadbeef", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.RoundTrip(manifestReq); err == nil {
		t.Fatal("oversized manifest response during streaming phase must still be rejected")
	}
}

func TestVariantHistoryExactDestAndVersionLabelRequired(t *testing.T) {
	if !matchesCLIOutLayerHistory("COPY /out-codex/ /", "codex") {
		t.Fatal("exact COPY /out-codex/ / must match")
	}
	if !matchesCLIOutLayerHistory("COPY /out-codex/ / # buildkit", "codex") {
		t.Fatal("BuildKit suffix COPY /out-codex/ / # buildkit must match")
	}
	for _, bad := range []string{
		"COPY /out-codex/ /other",
		"COPY /out-codex/ /other # buildkit",
		"COPY /out-codex/ /extra/path",
		"COPY /out-codex/ / # something else",
	} {
		if matchesCLIOutLayerHistory(bad, "codex") {
			t.Fatalf("drifted history %q must be rejected", bad)
		}
	}

	// Selected CLI present in cli_order but missing version label must be rejected (P3 #4).
	srv := httptest.NewServer(ggcrregistry.New())
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	img, _ := buildModularFullImage(t, "amd64")
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	delete(cfg.Config.Labels, domain.RuntimeLabelCLIPrefix+"codex")
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := name.NewTag(u.Host+"/opengent/runtime:missing-cli-ver", name.Insecure)
	if err := remote.Write(tag, img, remote.WithTransport(srv.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	d, _ := img.Digest()
	_, err = SynthesizeRuntimeVariant(t.Context(), u.Host+"/opengent/runtime@"+d.String(), "linux/amd64", []string{"codex"}, SynthesizeOptions{
		InspectOptions: InspectOptions{
			PlatformRegistryHost: "registry.opengent.test",
			PlatformRegistryURL:  srv.URL,
			InsecureRegistries:   []string{u.Host},
			Transport:            srv.Client().Transport,
			PlatformSigner:       testRegistrySigner(t),
		},
		TargetRepository: "opengent/platform/runtime-variants",
	})
	if !errors.Is(err, ErrRuntimeVariantsUnsupported) {
		t.Fatalf("missing CLI version label err = %v, want %v", err, ErrRuntimeVariantsUnsupported)
	}
}
