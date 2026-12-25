package domain

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestRuntimeManifestRoundTripJSONAndLabels(t *testing.T) {
	in := RuntimeManifest{
		Schema:           RuntimeManifestSchema,
		Version:          "v0.1.15",
		T3Version:        "0.1.15-og-11aa99c1fb",
		MinClientVersion: "0.1.12",
		Features:         []string{RuntimeFeatureTrustedIssuer, RuntimeFeatureAgentPackages, RuntimeFeatureIDECodeServer, RuntimeFeatureTrustedIssuer},
		CLIs: map[string]string{
			"codex":       "0.162.1",
			"claude-code": "2.1.300",
		},
	}

	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	fromJSON, err := ParseRuntimeManifestJSON(raw)
	if err != nil {
		t.Fatalf("parse JSON: %v", err)
	}

	wantFeatures := []string{RuntimeFeatureAgentPackages, RuntimeFeatureIDECodeServer, RuntimeFeatureTrustedIssuer}
	if !slices.Equal(fromJSON.Features, wantFeatures) {
		t.Fatalf("features = %v, want sorted %v", fromJSON.Features, wantFeatures)
	}

	labels, err := fromJSON.Labels()
	if err != nil {
		t.Fatalf("labels: %v", err)
	}
	if labels[RuntimeLabelCLIPrefix+"codex"] != "0.162.1" || labels[RuntimeLabelCLIPrefix+"claude-code"] != "2.1.300" {
		t.Fatalf("unexpected CLI labels: %+v", labels)
	}
	if labels[RuntimeLabelFeatures] != strings.Join(wantFeatures, ",") {
		t.Fatalf("features label = %q, want %q", labels[RuntimeLabelFeatures], strings.Join(wantFeatures, ","))
	}

	fromLabels, err := ParseRuntimeManifestLabels(labels)
	if err != nil {
		t.Fatalf("parse labels: %v", err)
	}
	if fromLabels.Schema != fromJSON.Schema ||
		fromLabels.Version != fromJSON.Version ||
		fromLabels.T3Version != fromJSON.T3Version ||
		fromLabels.MinClientVersion != fromJSON.MinClientVersion ||
		!slices.Equal(fromLabels.Features, fromJSON.Features) ||
		!maps.Equal(fromLabels.CLIs, fromJSON.CLIs) {
		t.Fatalf("round-trip mismatch:\nfromJSON:   %+v\nfromLabels: %+v", fromJSON, fromLabels)
	}
}

func TestRuntimeManifestEmptyFeaturesMarshalAsEmptyArray(t *testing.T) {
	m, err := ParseRuntimeManifestLabels(map[string]string{
		RuntimeLabelSchema:    "1",
		RuntimeLabelVersion:   "0.1.15",
		RuntimeLabelT3Version: "0.1.15",
		RuntimeLabelFeatures:  " , ",
		"unrelated.label":     "ignored",
	})
	if err != nil {
		t.Fatalf("parse labels: %v", err)
	}
	if m.Features == nil || len(m.Features) != 0 {
		t.Fatalf("features = %#v, want non-nil empty slice", m.Features)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"features":[]`) {
		t.Fatalf("json = %s, want empty features array", string(b))
	}
}

func TestRuntimeManifestValidationFailures(t *testing.T) {
	tooManyCLIs := map[string]string{}
	for i := range MaxRuntimeManifestCLIs + 1 {
		tooManyCLIs["cli-"+strconv.Itoa(i)] = "1.0.0"
	}
	tooManyFeatures := make([]string, MaxRuntimeManifestFeatures+1)
	for i := range tooManyFeatures {
		tooManyFeatures[i] = RuntimeFeatureTrustedIssuer
	}

	cases := []struct {
		name    string
		m       RuntimeManifest
		wantErr error
	}{
		{
			name:    "unsupported schema 2",
			m:       RuntimeManifest{Schema: 2, Version: "0.1.15", T3Version: "0.1.15"},
			wantErr: ErrUnsupportedRuntimeManifestSchema,
		},
		{
			name:    "latest version rejected",
			m:       RuntimeManifest{Schema: 1, Version: "latest", T3Version: "0.1.15"},
			wantErr: ErrInvalidRuntimeManifest,
		},
		{
			name:    "invalid version rejected",
			m:       RuntimeManifest{Schema: 1, Version: "../bad", T3Version: "0.1.15"},
			wantErr: ErrInvalidRuntimeManifest,
		},
		{
			name:    "missing t3_version rejected",
			m:       RuntimeManifest{Schema: 1, Version: "0.1.15"},
			wantErr: ErrInvalidRuntimeManifest,
		},
		{
			name:    "unknown feature fail-closed",
			m:       RuntimeManifest{Schema: 1, Version: "0.1.15", T3Version: "0.1.15", Features: []string{"future_feature"}},
			wantErr: ErrUnknownRuntimeFeature,
		},
		{
			name:    "invalid CLI key rejected",
			m:       RuntimeManifest{Schema: 1, Version: "0.1.15", T3Version: "0.1.15", CLIs: map[string]string{"Bad_Key": "1.0.0"}},
			wantErr: ErrInvalidRuntimeCLIKey,
		},
		{
			name:    "duplicate trimmed CLI key rejected",
			m:       RuntimeManifest{Schema: 1, Version: "0.1.15", T3Version: "0.1.15", CLIs: map[string]string{"codex": "0.162.1", " codex ": "0.162.2"}},
			wantErr: ErrInvalidRuntimeCLIKey,
		},
		{
			name:    "invalid CLI version rejected",
			m:       RuntimeManifest{Schema: 1, Version: "0.1.15", T3Version: "0.1.15", CLIs: map[string]string{"codex": "not valid!"}},
			wantErr: ErrInvalidRuntimeManifest,
		},
		{
			name:    "too many CLIs rejected",
			m:       RuntimeManifest{Schema: 1, Version: "0.1.15", T3Version: "0.1.15", CLIs: tooManyCLIs},
			wantErr: ErrInvalidRuntimeManifest,
		},
		{
			name:    "too many features rejected",
			m:       RuntimeManifest{Schema: 1, Version: "0.1.15", T3Version: "0.1.15", Features: tooManyFeatures},
			wantErr: ErrInvalidRuntimeManifest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.m.Normalize(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Normalize() error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestRuntimeManifestParseJSONAndLabelsEdgeCases(t *testing.T) {
	if _, err := ParseRuntimeManifestJSON(make([]byte, MaxRuntimeManifestBytes+1)); !errors.Is(err, ErrRuntimeManifestTooLarge) {
		t.Fatalf("oversized JSON err = %v, want %v", err, ErrRuntimeManifestTooLarge)
	}
	if _, err := ParseRuntimeManifestJSON([]byte(`{"schema":1,"version":"0.1.15","t3_version":"0.1.15"}{"extra":1}`)); !errors.Is(err, ErrInvalidRuntimeManifest) {
		t.Fatalf("trailing JSON err = %v, want %v", err, ErrInvalidRuntimeManifest)
	}
	if _, err := ParseRuntimeManifestLabels(map[string]string{RuntimeLabelVersion: "0.1.15"}); !errors.Is(err, ErrUnsupportedRuntimeManifestSchema) {
		t.Fatalf("missing schema label err = %v, want %v", err, ErrUnsupportedRuntimeManifestSchema)
	}
	if _, err := ParseRuntimeManifestLabels(map[string]string{
		RuntimeLabelSchema:    "1",
		RuntimeLabelVersion:   "0.1.15",
		RuntimeLabelT3Version: "0.1.15",
		RuntimeLabelFeatures:  strings.Repeat("a", MaxRuntimeLabelValueBytes+1),
	}); !errors.Is(err, ErrInvalidRuntimeManifest) {
		t.Fatalf("oversized label err = %v, want %v", err, ErrInvalidRuntimeManifest)
	}
}

func TestRuntimeManifestVariantCLIOrderAndFragment(t *testing.T) {
	m, err := ParseRuntimeManifestLabels(map[string]string{
		RuntimeLabelSchema:                    "1",
		RuntimeLabelVersion:                   "v0.2.0",
		RuntimeLabelT3Version:                 "0.1.15",
		RuntimeLabelVariant:                   "full",
		RuntimeLabelCLIOrder:                  "claude-code,codex,opencode,pi,antigravity",
		RuntimeLabelCLIPrefix + "claude-code": "1",
		RuntimeLabelCLIPrefix + "opencode":    "1",
		RuntimeLabelCLIPrefix + "pi":          "1",
		RuntimeLabelCLIPrefix + "antigravity": "1",
		RuntimeLabelFeatures:                  RuntimeFeatureManagedPolicy,
		RuntimeLabelCLIPrefix + "codex":       "0.162.1",
	})
	if err != nil {
		t.Fatalf("ParseRuntimeManifestLabels: %v", err)
	}
	if m.Variant != RuntimeVariantFull {
		t.Fatalf("Variant = %q, want %q", m.Variant, RuntimeVariantFull)
	}
	wantOrder := []string{"claude-code", "codex", "opencode", "pi", "antigravity"}
	if !slices.Equal(m.CLIOrder, wantOrder) {
		t.Fatalf("CLIOrder = %v, want %v", m.CLIOrder, wantOrder)
	}
	labels, err := m.Labels()
	if err != nil {
		t.Fatalf("Labels: %v", err)
	}
	if labels[RuntimeLabelVariant] != RuntimeVariantFull || labels[RuntimeLabelCLIOrder] != strings.Join(wantOrder, ",") {
		t.Fatalf("unexpected variant labels: %+v", labels)
	}

	frag, err := ParseRuntimeCLIFragmentJSON([]byte(`{"key":"codex","version":"0.162.1"}`))
	if err != nil {
		t.Fatalf("ParseRuntimeCLIFragmentJSON: %v", err)
	}
	if frag.Key != "codex" || frag.Version != "0.162.1" {
		t.Fatalf("unexpected fragment: %+v", frag)
	}
	if _, err := ParseRuntimeCLIFragmentJSON([]byte(`{"key":"Bad_Key","version":"1.0.0"}`)); !errors.Is(err, ErrInvalidRuntimeCLIKey) {
		t.Fatalf("invalid fragment key err = %v, want %v", err, ErrInvalidRuntimeCLIKey)
	}

	norm, err := NormalizeSelectedRuntimeCLIs([]string{"codex", "claude-code", "codex"})
	if err != nil {
		t.Fatalf("NormalizeSelectedRuntimeCLIs: %v", err)
	}
	if !slices.Equal(norm, []string{"claude-code", "codex"}) || RuntimeVariantKey(norm) != "claude-code+codex" {
		t.Fatalf("normalized = %v, variant = %q", norm, RuntimeVariantKey(norm))
	}
	empty, err := NormalizeSelectedRuntimeCLIs([]string{})
	if err != nil || empty == nil || len(empty) != 0 || RuntimeVariantKey(empty) != RuntimeVariantBase {
		t.Fatalf("empty normalized = %#v err=%v variant=%q", empty, err, RuntimeVariantKey(empty))
	}
	if RuntimeVariantKey(SelectableRuntimeCLIs()) != RuntimeVariantFull {
		t.Fatalf("full variant key = %q, want %q", RuntimeVariantKey(SelectableRuntimeCLIs()), RuntimeVariantFull)
	}
	if _, err := NormalizeSelectedRuntimeCLIs([]string{"unknown-cli"}); !errors.Is(err, ErrInvalidRuntimeCLIKey) {
		t.Fatalf("unknown provider err = %v, want %v", err, ErrInvalidRuntimeCLIKey)
	}
}

func TestRuntimeManifestT3MetadataRoundTripAndValidation(t *testing.T) {
	in := RuntimeManifest{
		Schema:                 RuntimeManifestSchema,
		Version:                "v0.3.0",
		T3Version:              "0.3.0-og-11aa99c1fb",
		RuntimeAgentVersion:    "v0.3.0",
		MinClientVersion:       "0.2.0",
		SettingsDefaultsDigest: "sha256:0123456789abcdef0123456789abcdef",
		T3V2Migrations:         []int{5, 1, 3, 3, 2},
		ControlledAccessV2:     true,
		Features:               []string{RuntimeFeatureTrustedIssuer, RuntimeFeatureManagedPolicy},
	}

	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	fromJSON, err := ParseRuntimeManifestJSON(raw)
	if err != nil {
		t.Fatalf("ParseRuntimeManifestJSON: %v", err)
	}
	if fromJSON.RuntimeAgentVersion != "v0.3.0" ||
		fromJSON.SettingsDefaultsDigest != "sha256:0123456789abcdef0123456789abcdef" ||
		!slices.Equal(fromJSON.T3V2Migrations, []int{1, 2, 3, 5}) ||
		!fromJSON.ControlledAccessV2 {
		t.Fatalf("unexpected normalized manifest: %+v", fromJSON)
	}

	cloned := fromJSON.Clone()
	cloned.T3V2Migrations[0] = 99
	if fromJSON.T3V2Migrations[0] != 1 {
		t.Fatalf("Clone aliased T3V2Migrations: %v", fromJSON.T3V2Migrations)
	}

	labels, err := fromJSON.Labels()
	if err != nil {
		t.Fatalf("Labels: %v", err)
	}
	if labels[RuntimeLabelRuntimeAgentVersion] != "v0.3.0" ||
		labels[RuntimeLabelSettingsDefaultsDigest] != "sha256:0123456789abcdef0123456789abcdef" ||
		labels[RuntimeLabelT3V2Migrations] != "1,2,3,5" ||
		labels[RuntimeLabelControlledAccessV2] != "true" {
		t.Fatalf("unexpected labels: %+v", labels)
	}

	fromLabels, err := ParseRuntimeManifestLabels(labels)
	if err != nil {
		t.Fatalf("ParseRuntimeManifestLabels: %v", err)
	}
	if fromLabels.RuntimeAgentVersion != fromJSON.RuntimeAgentVersion ||
		fromLabels.SettingsDefaultsDigest != fromJSON.SettingsDefaultsDigest ||
		!slices.Equal(fromLabels.T3V2Migrations, fromJSON.T3V2Migrations) ||
		fromLabels.ControlledAccessV2 != fromJSON.ControlledAccessV2 {
		t.Fatalf("label round-trip mismatch: got %+v want %+v", fromLabels, fromJSON)
	}

	labelsJSONArray := maps.Clone(labels)
	labelsJSONArray[RuntimeLabelT3V2Migrations] = "[10, 2, 10]"
	fromArray, err := ParseRuntimeManifestLabels(labelsJSONArray)
	if err != nil {
		t.Fatalf("ParseRuntimeManifestLabels JSON array: %v", err)
	}
	if !slices.Equal(fromArray.T3V2Migrations, []int{2, 10}) {
		t.Fatalf("JSON array migrations = %v, want [2 10]", fromArray.T3V2Migrations)
	}

	tooManyMigs := make([]int, MaxRuntimeManifestMigrations+1)
	for i := range tooManyMigs {
		tooManyMigs[i] = i + 1
	}
	for _, tc := range []struct {
		name string
		m    RuntimeManifest
	}{
		{"invalid runtime_agent_version", RuntimeManifest{Schema: 1, Version: "0.3.0", T3Version: "0.3.0", RuntimeAgentVersion: "bad version!"}},
		{"invalid settings_defaults_digest chars", RuntimeManifest{Schema: 1, Version: "0.3.0", T3Version: "0.3.0", SettingsDefaultsDigest: "bad digest with spaces"}},
		{"settings_defaults_digest too long", RuntimeManifest{Schema: 1, Version: "0.3.0", T3Version: "0.3.0", SettingsDefaultsDigest: strings.Repeat("a", MaxRuntimeSettingsDefaultsDigest+1)}},
		{"non-positive migration id zero", RuntimeManifest{Schema: 1, Version: "0.3.0", T3Version: "0.3.0", T3V2Migrations: []int{0, 1}}},
		{"negative migration id", RuntimeManifest{Schema: 1, Version: "0.3.0", T3Version: "0.3.0", T3V2Migrations: []int{-2}}},
		{"too many migrations", RuntimeManifest{Schema: 1, Version: "0.3.0", T3Version: "0.3.0", T3V2Migrations: tooManyMigs}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.m.Normalize(); !errors.Is(err, ErrInvalidRuntimeManifest) {
				t.Fatalf("Normalize() = %v, want %v", err, ErrInvalidRuntimeManifest)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		labels map[string]string
	}{
		{"bad bool label", map[string]string{RuntimeLabelSchema: "1", RuntimeLabelVersion: "0.3.0", RuntimeLabelT3Version: "0.3.0", RuntimeLabelControlledAccessV2: "maybe"}},
		{"bad csv migration label", map[string]string{RuntimeLabelSchema: "1", RuntimeLabelVersion: "0.3.0", RuntimeLabelT3Version: "0.3.0", RuntimeLabelT3V2Migrations: "1,abc"}},
		{"bad json migration label", map[string]string{RuntimeLabelSchema: "1", RuntimeLabelVersion: "0.3.0", RuntimeLabelT3Version: "0.3.0", RuntimeLabelT3V2Migrations: "[1,"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseRuntimeManifestLabels(tc.labels); !errors.Is(err, ErrInvalidRuntimeManifest) {
				t.Fatalf("ParseRuntimeManifestLabels() = %v, want %v", err, ErrInvalidRuntimeManifest)
			}
		})
	}
}

func TestRuntimeManifestLabelEvidenceConsistency(t *testing.T) {
	for _, tc := range []struct {
		name     string
		evidence map[string]string
		valid    bool
	}{
		{"legacy", nil, true},
		{"legacy empty and false", map[string]string{RuntimeLabelT3V2Migrations: "", RuntimeLabelControlledAccessV2: "false"}, true},
		{"absent", map[string]string{RuntimeLabelT3V2MigrationsKnown: "false", RuntimeLabelControlledAccessV2Known: "false"}, true},
		{"missing migrations", map[string]string{RuntimeLabelT3V2MigrationsKnown: "true"}, false},
		{"hidden migrations", map[string]string{RuntimeLabelT3V2MigrationsKnown: "false", RuntimeLabelT3V2Migrations: "173"}, false},
		{"hidden empty list", map[string]string{RuntimeLabelT3V2MigrationsKnown: "false", RuntimeLabelT3V2Migrations: ""}, false},
		{"missing feature", map[string]string{RuntimeLabelControlledAccessV2Known: "true"}, false},
		{"hidden true", map[string]string{RuntimeLabelControlledAccessV2Known: "false", RuntimeLabelControlledAccessV2: "true"}, false},
		{"hidden false", map[string]string{RuntimeLabelControlledAccessV2Known: "false", RuntimeLabelControlledAccessV2: "false"}, false},
		{"hidden CLI", map[string]string{RuntimeLabelCLIsKnown: "false", RuntimeLabelCLIPrefix + "codex": "1.2.3"}, false},
		{"unknown base", map[string]string{RuntimeLabelVariant: " base ", RuntimeLabelCLIsKnown: "false"}, false},
		{"empty base", map[string]string{RuntimeLabelVariant: "base", RuntimeLabelCLIsKnown: "true"}, true},
		{"unknown full", map[string]string{RuntimeLabelVariant: "full", RuntimeLabelCLIsKnown: "false"}, true},
		{"empty CLI inventory", map[string]string{RuntimeLabelCLIsKnown: "true"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			labels := map[string]string{RuntimeLabelSchema: "1", RuntimeLabelVersion: "1.0.0", RuntimeLabelT3Version: "1.0.0"}
			for k, v := range tc.evidence {
				labels[k] = v
			}
			_, err := ParseRuntimeManifestLabels(labels)
			if tc.valid && err != nil || !tc.valid && !errors.Is(err, ErrInvalidRuntimeManifest) {
				t.Fatalf("valid = %t, error = %v", tc.valid, err)
			}
		})
	}
}

func TestRuntimeManifestEvidencePreservesMissingEmptyAndFalse(t *testing.T) {
	base := `{"schema":1,"version":"1.0.0","t3_version":"1.0.0"}`
	unknown, err := ParseRuntimeManifestJSON([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	if unknown.T3V2MigrationsKnown || unknown.ControlledAccessV2Known || unknown.CLIsKnown || unknown.FeaturesKnown {
		t.Fatalf("missing values became known: %+v", unknown)
	}

	for range 3 {
		unknown, err = unknown.Normalize()
		if err != nil || unknown.FeaturesKnown || unknown.Features != nil || unknown.CLIOrderKnown {
			t.Fatalf("normalize inferred absent metadata: %+v err=%v", unknown, err)
		}
		raw, err := json.Marshal(unknown)
		if err != nil {
			t.Fatal(err)
		}
		fromJSON, err := ParseRuntimeManifestJSON(raw)
		if err != nil || fromJSON.FeaturesKnown || fromJSON.CLIsKnown || fromJSON.CLIOrderKnown {
			t.Fatalf("missing fields after JSON roundtrip: %+v err=%v", fromJSON, err)
		}
		labels, err := fromJSON.Labels()
		if err != nil {
			t.Fatal(err)
		}
		unknown, err = ParseRuntimeManifestLabels(labels)
		if err != nil || unknown.FeaturesKnown || unknown.CLIsKnown || unknown.CLIOrderKnown || unknown.T3V2MigrationsKnown || unknown.ControlledAccessV2Known {
			t.Fatalf("missing fields after OCI roundtrip: %+v err=%v", unknown, err)
		}
	}

	explicit := `{"schema":1,"version":"1.0.0","t3_version":"1.0.0","features":[],"t3_v2_migrations":[],"controlled_access_v2":false,"clis":{},"cli_order":[],"variant":"base"}`
	known, err := ParseRuntimeManifestJSON([]byte(explicit))
	if err != nil {
		t.Fatal(err)
	}
	if !known.T3V2MigrationsKnown || !known.ControlledAccessV2Known || !known.CLIsKnown || !known.FeaturesKnown || !known.CLIOrderKnown || !known.VariantKnown {
		t.Fatalf("explicit empty/false values were not retained: %+v", known)
	}
	encoded, err := json.Marshal(known)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, err := ParseRuntimeManifestJSON(encoded)
	if err != nil || !roundTrip.T3V2MigrationsKnown || !roundTrip.ControlledAccessV2Known || roundTrip.ControlledAccessV2 || !roundTrip.CLIsKnown || len(roundTrip.CLIs) != 0 || !roundTrip.FeaturesKnown || roundTrip.Features == nil || !roundTrip.CLIOrderKnown {
		t.Fatalf("known empty/false values lost after JSON round trip: %+v err=%v json=%s", roundTrip, err, encoded)
	}

	labels, err := known.Labels()
	if err != nil {
		t.Fatal(err)
	}
	if migrations, ok := labels[RuntimeLabelT3V2Migrations]; !ok || migrations != "" {
		t.Fatalf("known empty migrations label = %q, present=%t", migrations, ok)
	}
	if labels[RuntimeLabelControlledAccessV2] != "false" || labels[RuntimeLabelCLIsKnown] != "true" {
		t.Fatalf("explicit false or known empty CLI label missing: %+v", labels)
	}
	fromLabels, err := ParseRuntimeManifestLabels(labels)
	if err != nil || !fromLabels.T3V2MigrationsKnown || !fromLabels.ControlledAccessV2Known || fromLabels.ControlledAccessV2 || !fromLabels.CLIsKnown || !fromLabels.FeaturesKnown || fromLabels.Features == nil || !fromLabels.CLIOrderKnown {
		t.Fatalf("known empty/false values lost after label round trip: %+v err=%v", fromLabels, err)
	}

	for _, raw := range []string{
		`{"schema":1,"version":"1.0.0","t3_version":"1.0.0","t3_v2_migrations":null}`,
		`{"schema":1,"version":"1.0.0","t3_version":"1.0.0","controlled_access_v2":null}`,
		`{"schema":1,"version":"1.0.0","t3_version":"1.0.0","clis":null}`,
	} {
		if _, err := ParseRuntimeManifestJSON([]byte(raw)); !errors.Is(err, ErrInvalidRuntimeManifest) {
			t.Errorf("accepted null evidence %s: %v", raw, err)
		}
	}
	if _, err := ParseRuntimeManifestLabels(map[string]string{RuntimeLabelSchema: "1", RuntimeLabelVersion: "1.0.0", RuntimeLabelT3Version: "1.0.0", RuntimeLabelControlledAccessV2: ""}); !errors.Is(err, ErrInvalidRuntimeManifest) {
		t.Errorf("accepted empty controlled-access label: %v", err)
	}
}

func TestRuntimeManifestBaseInventory(t *testing.T) {
	for _, variant := range []string{"base", " base ", "full", ""} {
		m := RuntimeManifest{Schema: 1, Version: "2", T3Version: "1", Variant: variant}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		file, err := ParseRuntimeManifestJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		labels, err := m.Labels()
		if err != nil {
			t.Fatal(err)
		}
		image, err := ParseRuntimeManifestLabels(labels)
		if err != nil {
			t.Fatal(err)
		}
		for _, manifest := range []RuntimeManifest{file, image} {
			wantKnown := strings.TrimSpace(variant) == RuntimeVariantBase
			if manifest.CLIsKnown != wantKnown || (manifest.ImageCLIInventory() != nil) != wantKnown || len(manifest.CLIs) > 0 {
				t.Errorf("variant %q inventory mismatch: %+v", variant, manifest)
			}
		}
	}
}

func TestRuntimeManifestAmbiguousEvidence(t *testing.T) {
	const base = `{"schema":1,"version":"2","t3_version":"1",`
	for _, fields := range []string{
		`"features":[],"features":[]`,
		`"clis":{"codex":"1"},"cli_order":["pi"]`,
		`"clis":{},"cli_order":["pi"]`,
		`"clis":{"pi":"1"},"cli_order":[]`,
		`"t3_v2_migrations_known":true`,
		`"t3_v2_migrations_known":false,"t3_v2_migrations":[]`,
		`"controlled_access_v2_known":true`,
		`"controlled_access_v2_known":false,"controlled_access_v2":false`,
		`"clis_known":false,"clis":{"codex":"1"}`,
		`"clis_known":false,"clis":{}`,
		`"variant":" base ","clis_known":false`,
		`"features":[],"fe\u0061tures":[]`,
		`"FEATURES":[]`,
		`"controlled_access_v2":false,"controlled_access_v2":true`,
		`"clis":{"codex":"1","code\u0078":"2"}`,
		`"clis":{"codex":"1","codex":"2"}`,
		`"clis":{"Codex":"1","codex":"2"}`,
		`"features":[null]`, `"t3_v2_migrations":[null]`, `"cli_order":[null]`,
		`"clis":{"codex":null}`, `"controlled_access_v2":null`,
	} {
		if _, err := ParseRuntimeManifestJSON([]byte(base + fields + "}")); err == nil {
			t.Errorf("accepted ambiguous manifest %s", fields)
		}
	}
}

func TestRuntimeManifestLegacyMarkers(t *testing.T) {
	const base = `{"schema":1,"version":"2","t3_version":"1",`
	for _, fields := range []string{
		`"controlled_access_v2_known":false,"t3_v2_migrations_known":false,"clis_known":false`,
		`"controlled_access_v2_known":true,"controlled_access_v2":false,"t3_v2_migrations_known":true,"t3_v2_migrations":[]`,
		`"clis_known":true`,
		`"clis_known":true,"clis":{}`,
	} {
		m, err := ParseRuntimeManifestJSON([]byte(base + fields + "}"))
		if err != nil || m.CLIsKnown != strings.Contains(fields, `"clis_known":true`) || m.ControlledAccessV2Known != strings.Contains(fields, `"controlled_access_v2":`) || m.T3V2MigrationsKnown != strings.Contains(fields, `"t3_v2_migrations":`) {
			t.Errorf("unexpected marker state for %s: %+v, %v", fields, m, err)
		}
	}
}
