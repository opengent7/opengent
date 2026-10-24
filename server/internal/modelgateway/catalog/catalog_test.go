package catalog

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
)

// manifestOverride is a registered plugin whose manifest was changed after the digests were built.
type manifestOverride struct {
	modelgateway.Plugin
	m modelgateway.Manifest
}

func (o manifestOverride) Manifest() modelgateway.Manifest { return o.m }

func TestLoad(t *testing.T) {
	es, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	digest := regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	var keys []string
	for _, e := range es {
		m := e.Manifest
		keys = append(keys, m.PluginKey)
		if !digest.MatchString(m.SHA256) || m.SHA256 != builtDigests[m.PluginKey] {
			t.Errorf("%s digest %q", m.PluginKey, m.SHA256)
		}
		kind, err := domain.GatewayPluginKind(m.PluginKey)
		if err != nil || kind != string(m.Kind) {
			t.Errorf("%s kind %s, domain %s (%v)", m.PluginKey, m.Kind, kind, err)
		}
		if _, ok := domain.GatewayPluginIDs[m.PluginKey]; !ok {
			t.Errorf("%s has no fixed plugin ID", m.PluginKey)
		}
		// the minimal data channel is verified for every plugin
		for _, c := range []string{modelgateway.CapabilityInference, modelgateway.CapabilityHealth} {
			if !slices.Contains(e.Compatibility.VerifiedCapabilities, c) {
				t.Errorf("%s does not verify %s", m.PluginKey, c)
			}
		}
		if m.Kind == modelgateway.KindExternalConnector && len(e.Compatibility.LockedVersions) == 0 {
			t.Errorf("%s locks no backend version", m.PluginKey)
		}
	}
	want := slices.Sorted(maps.Keys(domain.GatewayPluginIDs))
	if !slices.Equal(keys, want) {
		t.Fatalf("catalog %v, domain %v", keys, want)
	}
	ps, err := New(Options{})
	if err != nil || len(ps) != len(es) {
		t.Fatalf("New: %d plugins, %v", len(ps), err)
	}
}

// TestVerifyFailsClosed: a manifest changed without regenerating the digests, a missing digest, a digest for a
// plugin that is not registered and a compatibility record that contradicts the manifest all refuse to load.
func TestVerifyFailsClosed(t *testing.T) {
	tamper := func(change func(*modelgateway.Manifest)) []modelgateway.Plugin {
		ps := plugins(Options{})
		for i, p := range ps {
			if p.Manifest().PluginKey == "cliproxyapi" {
				m := p.Manifest()
				change(&m)
				ps[i] = manifestOverride{Plugin: p, m: m}
			}
		}
		return ps
	}
	without := maps.Clone(builtDigests)
	delete(without, "sub2api")
	extra := maps.Clone(builtDigests)
	extra["rogue"] = "sha256:00"
	for _, tc := range []struct {
		name    string
		plugins []modelgateway.Plugin
		digests map[string]string
		want    error
	}{
		{"capability added", tamper(func(m *modelgateway.Manifest) {
			m.Capabilities = append(m.Capabilities, modelgateway.CapabilityOAuth)
		}), builtDigests, ErrDigestMismatch},
		{"version bumped", tamper(func(m *modelgateway.Manifest) { m.Version = "9.9.9" }), builtDigests, ErrDigestMismatch},
		{"protocol added", tamper(func(m *modelgateway.Manifest) { m.SupportedProtocols = append(m.SupportedProtocols, "gemini") }), builtDigests, ErrDigestMismatch},
		{"missing digest", plugins(Options{}), without, ErrDigestMismatch},
		{"unknown digest", plugins(Options{}), extra, ErrDigestMismatch},
		{"backend version not locked", tamper(func(m *modelgateway.Manifest) { m.BackendVersions = []string{"v9"} }), builtDigests, ErrInvalidCatalog},
		{"verified capability not declared", tamper(func(m *modelgateway.Manifest) { m.Capabilities = m.Capabilities[:2] }), builtDigests, ErrInvalidCatalog},
		{"no compatibility record", tamper(func(m *modelgateway.Manifest) { m.BackendCompatibilityRef = "" }), builtDigests, ErrInvalidCatalog},
		{"foreign compatibility record", tamper(func(m *modelgateway.Manifest) { m.BackendCompatibilityRef = "compatibility/new-api.json" }), builtDigests, ErrInvalidCatalog},
		{"other contract", tamper(func(m *modelgateway.Manifest) { m.ContractVersion = "v0" }), builtDigests, ErrInvalidCatalog},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := verify(tc.plugins, tc.digests, MismatchFail); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	if _, err := verify(plugins(Options{}), builtDigests, ""); err != nil {
		t.Fatalf("untampered catalog: %v", err)
	}
}

// TestDisablePluginOnMismatch: with model_gateway.plugin_digest_mismatch=disable_plugin a digest mismatch or a
// missing digest marks only that plugin (kept in the catalog for display, not registered with the gateway); an
// unknown extra digest is ignored; a contradicting compatibility record still refuses to load. The default
// (fail, or an empty policy) refuses the whole catalog.
func TestDisablePluginOnMismatch(t *testing.T) {
	tampered := plugins(Options{})
	for i, p := range tampered {
		if p.Manifest().PluginKey == "cliproxyapi" {
			m := p.Manifest()
			m.Version = "9.9.9"
			tampered[i] = manifestOverride{Plugin: p, m: m}
		}
	}
	without := maps.Clone(builtDigests)
	delete(without, "sub2api")
	extra := maps.Clone(builtDigests)
	extra["rogue"] = "sha256:00"
	for _, tc := range []struct {
		name    string
		plugins []modelgateway.Plugin
		digests map[string]string
		failed  []string
	}{
		{"manifest changed", tampered, builtDigests, []string{"cliproxyapi"}},
		{"missing digest", plugins(Options{}), without, []string{"sub2api"}},
		{"unknown digest", plugins(Options{}), extra, nil},
		{"untampered", plugins(Options{}), builtDigests, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			es, err := verify(tc.plugins, tc.digests, MismatchDisablePlugin)
			if err != nil {
				t.Fatal(err)
			}
			if got := IntegrityFailures(es); !slices.Equal(got, tc.failed) {
				t.Fatalf("failures %v, want %v", got, tc.failed)
			}
			for _, e := range es {
				if slices.Contains(tc.failed, e.Manifest.PluginKey) {
					if e.Integrity != IntegrityDigestMismatch || e.BuiltDigest != tc.digests[e.Manifest.PluginKey] {
						t.Errorf("%s: integrity %q built %q", e.Manifest.PluginKey, e.Integrity, e.BuiltDigest)
					}
				} else if !e.Verified() {
					t.Errorf("%s: integrity %q", e.Manifest.PluginKey, e.Integrity)
				}
			}
			reg, err := register(tc.plugins, tc.digests, MismatchDisablePlugin)
			if err != nil || len(reg) != len(es)-len(tc.failed) {
				t.Fatalf("register: %d plugins, %v", len(reg), err)
			}
			for _, k := range tc.failed {
				if _, ok := reg[k]; ok {
					t.Errorf("%s registered despite the mismatch", k)
				}
			}
			if len(tc.failed) > 0 || tc.name == "unknown digest" {
				for _, policy := range []string{MismatchFail, ""} {
					if _, err := verify(tc.plugins, tc.digests, policy); !errors.Is(err, ErrDigestMismatch) {
						t.Fatalf("policy %q: %v", policy, err)
					}
					if _, err := register(tc.plugins, tc.digests, policy); !errors.Is(err, ErrDigestMismatch) {
						t.Fatalf("register policy %q: %v", policy, err)
					}
				}
			}
		})
	}
	contradicting := plugins(Options{})
	for i, p := range contradicting {
		if p.Manifest().PluginKey == "new-api" {
			m := p.Manifest()
			m.BackendVersions = []string{"v9"}
			contradicting[i] = manifestOverride{Plugin: p, m: m}
		}
	}
	if _, err := verify(contradicting, builtDigests, MismatchDisablePlugin); !errors.Is(err, ErrInvalidCatalog) {
		t.Fatalf("contradicting record: %v", err)
	}
	if !ValidMismatchPolicy(MismatchFail) || !ValidMismatchPolicy(MismatchDisablePlugin) || ValidMismatchPolicy("skip") {
		t.Fatal("ValidMismatchPolicy")
	}
}

// TestDigestCanonical: the digest does not depend on the compatibility record's formatting or key order, but
// changes with any value; the manifest's own sha256 field is not part of it.
func TestDigestCanonical(t *testing.T) {
	m := modelgateway.Manifest{PluginKey: "x", Version: "1", Capabilities: []string{"inference"}}
	a, err := Digest(m, []byte(`{"plugin_key":"x","verified_at":"2026-10-24"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Digest(m, []byte("{\n  \"verified_at\": \"2026-10-24\",\n  \"plugin_key\": \"x\"\n}\n"))
	m.SHA256 = "sha256:whatever"
	c, _ := Digest(m, []byte(`{"plugin_key":"x","verified_at":"2026-10-24"}`))
	if a != b || a != c {
		t.Fatalf("canonical digests differ: %s %s %s", a, b, c)
	}
	d, _ := Digest(m, []byte(`{"plugin_key":"x","verified_at":"2026-10-25"}`))
	m.Capabilities = []string{"inference", "health"}
	e, _ := Digest(m, []byte(`{"plugin_key":"x","verified_at":"2026-10-24"}`))
	if d == a || e == a {
		t.Fatal("digest must change with the compatibility record and the manifest")
	}
	if _, err := Digest(m, []byte(`{`)); !errors.Is(err, ErrInvalidCatalog) {
		t.Fatalf("invalid record: %v", err)
	}
}
