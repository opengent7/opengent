package registry

import (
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
	"github.com/google/go-containerregistry/pkg/v1/remote"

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
		amd64Img := buildLabeledImage(t, wantLabels)
		arm64Img := buildLabeledImage(t, wantLabels)
		attestationImg := buildLabeledImage(t, map[string]string{})
		idx := mutate.AppendManifests(
			empty.Index,
			mutate.IndexAddendum{Add: attestationImg, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "unknown", Architecture: "unknown"}}},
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
