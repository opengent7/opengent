package registry

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
)

func buildLabeledImage(t *testing.T, labels map[string]string) v1.Image {
	t.Helper()
	cfgFile, err := empty.Image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg := cfgFile.DeepCopy()
	cfg.Config.Labels = labels
	img, err := mutate.ConfigFile(empty.Image, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func withImagePlatform(t *testing.T, img v1.Image, arch string) v1.Image {
	t.Helper()
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS, cfg.Architecture = "linux", arch
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestFetchRuntimeManifestSingleAndMultiArch(t *testing.T) {
	srv := httptest.NewServer(ggcrregistry.New())
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	wantLabels := map[string]string{
		domain.RuntimeLabelSchema:                    "1",
		domain.RuntimeLabelVersion:                   "v0.1.15",
		domain.RuntimeLabelT3Version:                 "0.1.15-og-11aa99c1fb",
		domain.RuntimeLabelMinClientVersion:          "0.1.12",
		domain.RuntimeLabelFeatures:                  "trusted_issuer,mcp_assertion,ide:code-server,acp:qwen-code,agent-packages",
		domain.RuntimeLabelCLIPrefix + "codex":       "0.162.1",
		domain.RuntimeLabelCLIPrefix + "claude-code": "2.1.300",
	}

	t.Run("single-arch image", func(t *testing.T) {
		img := buildLabeledImage(t, wantLabels)
		tag, err := name.NewTag(u.Host+"/opengent/runtime:single", name.Insecure)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(tag, img); err != nil {
			t.Fatal(err)
		}
		digest, err := img.Digest()
		if err != nil {
			t.Fatal(err)
		}
		ref := u.Host + "/opengent/runtime@" + digest.String()
		got, err := FetchRuntimeManifest(t.Context(), ref, InspectOptions{InsecureRegistries: []string{u.Host}})
		if err != nil {
			t.Fatalf("FetchRuntimeManifest(): %v", err)
		}
		if got.Version != "v0.1.15" || got.T3Version != "0.1.15-og-11aa99c1fb" || got.MinClientVersion != "0.1.12" {
			t.Fatalf("unexpected manifest: %+v", got)
		}
		wantFeatures := []string{"acp:qwen-code", "agent-packages", "ide:code-server", "mcp_assertion", "trusted_issuer"}
		if !slices.Equal(got.Features, wantFeatures) {
			t.Fatalf("features = %v, want %v", got.Features, wantFeatures)
		}
		wantCLIs := map[string]string{"claude-code": "2.1.300", "codex": "0.162.1"}
		if !maps.Equal(got.CLIs, wantCLIs) {
			t.Fatalf("clis = %v, want %v", got.CLIs, wantCLIs)
		}
	})

	t.Run("multi-arch index skips unknown attestation", func(t *testing.T) {
		amd64Img := withImagePlatform(t, buildLabeledImage(t, wantLabels), "amd64")
		arm64Img := withImagePlatform(t, buildLabeledImage(t, wantLabels), "arm64")
		attestationImg := buildLabeledImage(t, map[string]string{})
		idx := mutate.AppendManifests(
			empty.Index,
			mutate.IndexAddendum{Add: attestationImg, Descriptor: v1.Descriptor{
				Platform:    &v1.Platform{OS: "unknown", Architecture: "unknown"},
				Annotations: map[string]string{"vnd.docker.reference.type": "attestation-manifest"},
			}},
			mutate.IndexAddendum{Add: arm64Img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}}},
			mutate.IndexAddendum{Add: amd64Img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}},
		)
		tag, err := name.NewTag(u.Host+"/opengent/runtime:multi", name.Insecure)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.WriteIndex(tag, idx); err != nil {
			t.Fatal(err)
		}
		digest, err := idx.Digest()
		if err != nil {
			t.Fatal(err)
		}
		ref := u.Host + "/opengent/runtime@" + digest.String()
		got, err := FetchRuntimeManifest(t.Context(), ref, InspectOptions{InsecureRegistries: []string{u.Host}})
		if err != nil {
			t.Fatalf("FetchRuntimeManifest(index): %v", err)
		}
		if got.Version != "v0.1.15" || got.CLIs["codex"] != "0.162.1" {
			t.Fatalf("unexpected index manifest: %+v", got)
		}
	})
}

func TestFetchRuntimeManifestValidationAndSSRF(t *testing.T) {
	srv := httptest.NewServer(ggcrregistry.New())
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("rejects mutable tag", func(t *testing.T) {
		if _, err := FetchRuntimeManifest(t.Context(), u.Host+"/opengent/runtime:v0.1.15", InspectOptions{}); !errors.Is(err, domain.ErrInvalidImageRef) {
			t.Fatalf("err = %v, want %v", err, domain.ErrInvalidImageRef)
		}
	})

	t.Run("missing schema label fails closed", func(t *testing.T) {
		img := buildLabeledImage(t, map[string]string{"org.opencontainers.image.title": "plain"})
		tag, _ := name.NewTag(u.Host+"/opengent/runtime:nolabel", name.Insecure)
		if err := remote.Write(tag, img); err != nil {
			t.Fatal(err)
		}
		d, _ := img.Digest()
		_, err := FetchRuntimeManifest(t.Context(), u.Host+"/opengent/runtime@"+d.String(), InspectOptions{InsecureRegistries: []string{u.Host}})
		if !errors.Is(err, domain.ErrUnsupportedRuntimeManifestSchema) {
			t.Fatalf("err = %v, want %v", err, domain.ErrUnsupportedRuntimeManifestSchema)
		}
	})

	t.Run("unknown feature label fails closed", func(t *testing.T) {
		img := buildLabeledImage(t, map[string]string{
			domain.RuntimeLabelSchema:    "1",
			domain.RuntimeLabelVersion:   "v0.1.15",
			domain.RuntimeLabelT3Version: "0.1.15",
			domain.RuntimeLabelFeatures:  "unknown_future_feature",
		})
		tag, _ := name.NewTag(u.Host+"/opengent/runtime:badfeat", name.Insecure)
		if err := remote.Write(tag, img); err != nil {
			t.Fatal(err)
		}
		d, _ := img.Digest()
		_, err := FetchRuntimeManifest(t.Context(), u.Host+"/opengent/runtime@"+d.String(), InspectOptions{InsecureRegistries: []string{u.Host}})
		if !errors.Is(err, domain.ErrUnknownRuntimeFeature) {
			t.Fatalf("err = %v, want %v", err, domain.ErrUnknownRuntimeFeature)
		}
	})

	t.Run("rejects oversized config blob", func(t *testing.T) {
		img := buildLabeledImage(t, map[string]string{
			domain.RuntimeLabelSchema:    "1",
			domain.RuntimeLabelVersion:   "v0.1.15",
			domain.RuntimeLabelT3Version: "0.1.15",
			"com.example.padding":        strings.Repeat("x", maxImageConfigBytes+1024),
		})
		tag, _ := name.NewTag(u.Host+"/opengent/runtime:hugecfg", name.Insecure)
		if err := remote.Write(tag, img); err != nil {
			t.Fatal(err)
		}
		d, _ := img.Digest()
		_, err := FetchRuntimeManifest(t.Context(), u.Host+"/opengent/runtime@"+d.String(), InspectOptions{InsecureRegistries: []string{u.Host}})
		if !errors.Is(err, ErrRegistryInspect) {
			t.Fatalf("err = %v, want %v", err, ErrRegistryInspect)
		}
	})

	t.Run("blocks cloud metadata address", func(t *testing.T) {
		ref := "169.254.169.254/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		_, err := FetchRuntimeManifest(t.Context(), ref, InspectOptions{InsecureRegistries: []string{"169.254.169.254"}})
		if !errors.Is(err, egress.ErrForbiddenDestination) {
			t.Fatalf("err = %v, want %v", err, egress.ErrForbiddenDestination)
		}
	})

	t.Run("blocks private range by default", func(t *testing.T) {
		ref := "10.0.0.5:5000/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		_, err := FetchRuntimeManifest(t.Context(), ref, InspectOptions{})
		if !errors.Is(err, egress.ErrForbiddenDestination) {
			t.Fatalf("err = %v, want %v", err, egress.ErrForbiddenDestination)
		}
	})
}

func TestFetchRuntimeManifestIndexMetadataMatrix(t *testing.T) {
	srv := httptest.NewServer(ggcrregistry.New())
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	base := map[string]string{
		domain.RuntimeLabelSchema:                    "1",
		domain.RuntimeLabelVersion:                   "v0.4.0",
		domain.RuntimeLabelT3Version:                 "0.1.17-og-r6",
		domain.RuntimeLabelRuntimeAgentVersion:       "v0.4.0",
		domain.RuntimeLabelMinClientVersion:          "v0.3.0",
		domain.RuntimeLabelFeatures:                  "managed_policy,trusted_issuer",
		domain.RuntimeLabelSettingsDefaultsDigest:    "sha256:0123456789abcdef0123456789abcdef",
		domain.RuntimeLabelT3V2Migrations:            "1,2,3",
		domain.RuntimeLabelControlledAccessV2:        "true",
		domain.RuntimeLabelVariant:                   domain.RuntimeVariantFull,
		domain.RuntimeLabelCLIOrder:                  "codex,claude-code",
		domain.RuntimeLabelCLIPrefix + "codex":       "1.0.0",
		domain.RuntimeLabelCLIPrefix + "claude-code": "2.0.0",
	}

	clone := func(in map[string]string) map[string]string {
		out := make(map[string]string, len(in))
		for k, v := range in {
			out[k] = v
		}
		return out
	}
	writeIndex := func(t *testing.T, imageName string, armLabels map[string]string) string {
		t.Helper()
		amd := buildLabeledImage(t, clone(base))
		arm := buildLabeledImage(t, armLabels)
		for _, item := range []struct {
			img  v1.Image
			arch string
		}{
			{amd, "amd64"},
			{arm, "arm64"},
		} {
			updated := withImagePlatform(t, item.img, item.arch)
			if item.arch == "amd64" {
				amd = updated
			} else {
				arm = updated
			}
		}
		idx := mutate.AppendManifests(empty.Index,
			mutate.IndexAddendum{Add: amd, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}},
			mutate.IndexAddendum{Add: arm, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}}},
		)
		tag, tagErr := name.NewTag(u.Host+"/opengent/runtime:"+strings.ReplaceAll(imageName, " ", "-"), name.Insecure)
		if tagErr != nil {
			t.Fatal(tagErr)
		}
		if writeErr := remote.WriteIndex(tag, idx, remote.WithTransport(srv.Client().Transport)); writeErr != nil {
			t.Fatal(writeErr)
		}
		digest, digestErr := idx.Digest()
		if digestErr != nil {
			t.Fatal(digestErr)
		}
		return u.Host + "/opengent/runtime@" + digest.String()
	}

	tests := []struct {
		name      string
		mutateArm func(map[string]string)
		wantError error
	}{
		{name: "match"},
		{name: "migration conflict", mutateArm: func(labels map[string]string) { labels[domain.RuntimeLabelT3V2Migrations] = "1,2" }, wantError: ErrRuntimeManifestConflict},
		{name: "controlled access conflict", mutateArm: func(labels map[string]string) { labels[domain.RuntimeLabelControlledAccessV2] = "false" }, wantError: ErrRuntimeManifestConflict},
		{name: "partial migration evidence", mutateArm: func(labels map[string]string) { delete(labels, domain.RuntimeLabelT3V2Migrations) }, wantError: ErrRuntimeManifestIncomplete},
		{name: "partial old false evidence", mutateArm: func(labels map[string]string) { delete(labels, domain.RuntimeLabelControlledAccessV2) }, wantError: ErrRuntimeManifestIncomplete},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			arm := clone(base)
			if tc.mutateArm != nil {
				tc.mutateArm(arm)
			}
			_, err := FetchRuntimeManifest(t.Context(), writeIndex(t, tc.name, arm), InspectOptions{InsecureRegistries: []string{u.Host}})
			if tc.wantError == nil {
				if err != nil {
					t.Fatalf("FetchRuntimeManifest() = %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantError) {
				t.Fatalf("FetchRuntimeManifest() = %v, want %v", err, tc.wantError)
			}
		})
	}
}

func TestRuntimeManifestEvidenceKeepsKnownEmptyAndFalseDistinct(t *testing.T) {
	base := map[string]string{
		domain.RuntimeLabelSchema:    "1",
		domain.RuntimeLabelVersion:   "v0.4.0",
		domain.RuntimeLabelT3Version: "0.1.17",
	}
	unknown, err := parseRuntimeManifestEvidence(base)
	if err != nil {
		t.Fatal(err)
	}
	if unknown.cliKnown || unknown.controlledKnown || unknown.migrationsKnown {
		t.Fatalf("missing optional labels were marked known: %+v", unknown)
	}

	knownBase := make(map[string]string, len(base)+1)
	for k, v := range base {
		knownBase[k] = v
	}
	knownBase[domain.RuntimeLabelVariant] = domain.RuntimeVariantBase
	knownBase[domain.RuntimeLabelControlledAccessV2] = "false"
	known, err := parseRuntimeManifestEvidence(knownBase)
	if err != nil {
		t.Fatal(err)
	}
	if !known.cliKnown || !known.controlledKnown {
		t.Fatalf("base or explicit false metadata was not marked known: %+v", known)
	}
}

type rawConfigImage struct {
	v1.Image
	config []byte
}

func (img rawConfigImage) RawConfigFile() ([]byte, error) {
	return img.config, nil
}

func (img rawConfigImage) RawManifest() ([]byte, error) {
	manifest, err := img.Manifest()
	if err != nil {
		return nil, err
	}
	manifest = manifest.DeepCopy()
	manifest.Config.Digest, manifest.Config.Size, err = v1.SHA256(bytes.NewReader(img.config))
	if err != nil {
		return nil, err
	}
	return json.Marshal(manifest)
}

func (img rawConfigImage) LayerByDigest(v1.Hash) (partial.CompressedLayer, error) {
	return nil, errors.New("test image has no layers")
}

func TestRuntimeRawConfigEvidence(t *testing.T) {
	const core = `"io.opengent.runtime.schema":"1","io.opengent.runtime.version":"1.2.3","io.opengent.runtime.t3_version":"1.0.0"`
	const access = `"io.opengent.runtime.controlled_access_v2":`
	const prefix = `{"os":"linux","architecture":"amd64","rootfs":{"type":"layers","diff_ids":[]},"config":{"Labels":{` + core
	const suffix = `}}}`
	const good = prefix + suffix
	const repeated = prefix + "," + access + `"false",` + access + `"true"` + suffix
	image := func(t *testing.T, raw string) v1.Image {
		t.Helper()
		img, err := partial.CompressedToImage(rawConfigImage{Image: empty.Image, config: []byte(raw)})
		require.NoError(t, err)
		return img
	}
	for _, tc := range []struct {
		name, raw string
		valid     bool
	}{
		{"legacy", good, true},
		{"unrelated labels", prefix + `,"app.Name":"one","app.name":"two"` + suffix, true},
		{"false then true", repeated, false},
		{"true then false", prefix + "," + access + `"true",` + access + `"false"` + suffix, false},
		{"escaped duplicate", prefix + `,"io.opengent.runtime.vers\u0069on":"1.2.3"` + suffix, false},
		{"duplicate features", prefix + `,"io.opengent.runtime.features":"","io.opengent.runtime.features":"managed_policy"` + suffix, false},
		{"duplicate cli", prefix + `,"io.opengent.runtime.cli.codex":"1","io.opengent.runtime.cli.codex":"2"` + suffix, false},
		{"number features", prefix + `,"io.opengent.runtime.features":1` + suffix, false},
		{"null access", prefix + "," + access + "null" + suffix, false},
		{"null features", prefix + `,"io.opengent.runtime.features":null` + suffix, false},
		{"case alias label", prefix + `,"io.opengent.runtime.VERSION":"2.0.0"` + suffix, false},
		{"duplicate Labels", prefix + `},"Labels":{}` + "}}", false},
		{"alias Labels", prefix + `},"labels":{}` + "}}", false},
		{"duplicate config", prefix + `}},"config":{}}`, false},
		{"alias config", prefix + `}},"Config":{}}`, false},
		{"alias arch", prefix + `}},"Architecture":"amd64"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := inspectRuntimeImage(image(t, tc.raw), nil)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, domain.ErrInvalidRuntimeManifest)
			}
		})
	}
	srv := httptest.NewServer(ggcrregistry.New())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	opts := InspectOptions{
		Transport: srv.Client().Transport, InsecureRegistries: []string{host},
		PlatformRegistryHost: "registry.opengent.test", PlatformRegistryURL: srv.URL,
		PlatformSigner: testRegistrySigner(t),
	}
	for _, multi := range []bool{false, true} {
		tag, err := name.NewTag(host+"/opengent/runtime:raw", name.Insecure)
		require.NoError(t, err)
		img := image(t, repeated)
		digest, err := img.Digest()
		require.NoError(t, err)
		if multi {
			validArm := strings.Replace(prefix, "amd64", "arm64", 1) + "," + access + `"true"` + suffix
			arm := image(t, validArm)
			idx := mutate.AppendManifests(empty.Index,
				mutate.IndexAddendum{Add: arm, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}}},
				mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}},
			)
			require.NoError(t, remote.WriteIndex(tag, idx, remote.WithTransport(srv.Client().Transport)))
			digest, err = idx.Digest()
			require.NoError(t, err)
		} else {
			require.NoError(t, remote.Write(tag, img, remote.WithTransport(srv.Client().Transport)))
		}
		ref := host + "/opengent/runtime@" + digest.String()
		_, err = FetchRuntimeManifest(t.Context(), ref, opts)
		require.ErrorIs(t, err, domain.ErrInvalidRuntimeManifest)
		_, err = SynthesizeRuntimeVariant(t.Context(), ref, "linux/amd64", []string{"codex"}, SynthesizeOptions{InspectOptions: opts, TargetRepository: "opengent/platform/runtime-variants"})
		require.ErrorIs(t, err, domain.ErrInvalidRuntimeManifest)
	}
}
