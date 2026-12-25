//go:build integration

package test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
)

func gateBTestLabels(t *testing.T, variant string) map[string]string {
	t.Helper()
	m := legacyGateBManifest(variant)
	m.Version = "v2.0.0"
	m.T3Version = "2.0.1-og-abcdef1234"
	m.RuntimeAgentVersion = "2.0.0"
	m.MinClientVersionKnown = true
	m.SettingsDefaultsDigestKnown = true
	m.ControlledAccessV2Known = true
	m.T3V2Migrations = []int{1, 2, 178}
	m.Features = []string{"trusted_issuer", "managed_policy"}
	if variant == domain.RuntimeVariantFull {
		m.CLIs["codex"] = "0.200.0"
	}
	labels, err := m.Labels()
	require.NoError(t, err)
	labels[domain.RuntimeLabelFeatures] = "trusted_issuer,managed_policy"
	return labels
}

func writeGateBMetadata(t *testing.T, path, ref string, labels map[string]string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"image": ref, "labels": labels})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

func TestGateBMetadataRegistration(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	for _, prefix := range []string{"OPENGENT_GATE_B_", "OPENGENT_GATE_B_DOCKER_"} {
		if os.Getenv(prefix+"FULL_METADATA_FILE") == "" && os.Getenv(prefix+"BASE_METADATA_FILE") == "" {
			continue
		}
		docker := prefix == "OPENGENT_GATE_B_DOCKER_"
		full, base := strings.TrimSpace(os.Getenv(prefix+"FULL_IMAGE")), strings.TrimSpace(os.Getenv(prefix+"BASE_IMAGE"))
		if docker {
			full, base = gateBDockerImage("FULL"), gateBDockerImage("BASE")
		}
		variants, err := gateBMatrixVariants(full, base, docker)
		require.NoError(t, err)
		for _, v := range variants {
			registerGateBCandidate(t, c, w.super, v)
		}
	}
	for _, key := range []string{"FULL", "BASE", "DOCKER_FULL", "DOCKER_BASE"} {
		t.Setenv("OPENGENT_GATE_B_"+key+"_METADATA_FILE", "")
	}
	full, base := "example.test/gateb@sha256:"+strings.Repeat("a", 64), "example.test/gateb@sha256:"+strings.Repeat("b", 64)
	legacy, err := gateBMatrixVariants(full, base, false)
	require.NoError(t, err)
	for _, v := range legacy {
		row := registerGateBCandidate(t, c, w.super, v)
		require.False(t, row.ControlledAccessV2Known)
	}
	full, base = "example.test/gateb@sha256:"+strings.Repeat("c", 64), "example.test/gateb@sha256:"+strings.Repeat("d", 64)
	dir := t.TempDir()
	fullPath, basePath := filepath.Join(dir, "full.json"), filepath.Join(dir, "base.json")
	writeGateBMetadata(t, fullPath, full, gateBTestLabels(t, "full"))
	writeGateBMetadata(t, basePath, base, gateBTestLabels(t, "base"))
	t.Setenv("OPENGENT_GATE_B_FULL_METADATA_FILE", fullPath)
	_, err = gateBMatrixVariants(full, base, false)
	require.Error(t, err)
	t.Setenv("OPENGENT_GATE_B_BASE_METADATA_FILE", basePath)
	variants, err := gateBMatrixVariants(full, base, false)
	require.NoError(t, err)
	for _, v := range variants {
		row := registerGateBCandidate(t, c, w.super, v)
		require.Equal(t, "2.0.1-og-abcdef1234", row.T3Version)
		require.True(t, row.ControlledAccessV2Known)
		require.False(t, row.ControlledAccessV2)
		replayed := registerGateBCandidate(t, c, w.super, v)
		require.Equal(t, row.ID, replayed.ID)
		require.Equal(t, row.MetadataRevision, replayed.MetadataRevision)
	}
	_, err = gateBMatrixVariants(base, full, false)
	require.Error(t, err)
	_, err = gateBMatrixVariants(full, "other.test/base@sha256:"+strings.Repeat("c", 64), false)
	require.Error(t, err)
	_, err = gateBMatrixVariants(full, "example.test/base:mutable", true)
	require.Error(t, err)
	t.Setenv("OPENGENT_GATE_B_DOCKER_FULL_METADATA_FILE", fullPath)
	_, err = gateBMatrixVariants(full, base, true)
	require.Error(t, err)
	t.Setenv("OPENGENT_GATE_B_DOCKER_BASE_METADATA_FILE", basePath)
	t.Setenv("OPENGENT_GATE_B_BASE_METADATA_FILE", fullPath)
	_, err = gateBMatrixVariants(full, base, true)
	require.NoError(t, err)
	badBase := gateBTestLabels(t, "base")
	badBase[domain.RuntimeLabelT3Version] = "2.1.0"
	writeGateBMetadata(t, basePath, base, badBase)
	_, err = gateBMatrixVariants(full, base, true)
	require.ErrorContains(t, err, "same runtime build")
}

func TestGateBMetadataRejectsIncompleteOrAmbiguousLabels(t *testing.T) {
	file := filepath.Join(t.TempDir(), "metadata.json")
	image := "example.test/gateb@sha256:" + strings.Repeat("a", 64)
	valid := gateBTestLabels(t, "full")
	for key := range valid {
		labels := maps.Clone(valid)
		delete(labels, key)
		writeGateBMetadata(t, file, image, labels)
		_, err := readGateBMetadata(file, "full", image)
		require.Error(t, err, "missing %s", key)
	}
	for key, values := range map[string][]string{
		domain.RuntimeLabelControlledAccessV2:      {"1", "True", ""},
		domain.RuntimeLabelControlledAccessV2Known: {"false"},
		domain.RuntimeLabelCLIsKnown:               {"false"},
		domain.RuntimeLabelT3V2Migrations:          {"", "1,1", "2,1", "1,,2", "0", "1,"},
		domain.RuntimeLabelFeatures:                {"managed_policy,managed_policy", ""},
		domain.RuntimeLabelVariant:                 {"base", "codex"},
		domain.RuntimeLabelCLIOrder:                {"codex,claude-code,opencode,pi,antigravity", "codex"},
		domain.RuntimeLabelCLIPrefix + "unknown":   {"1.0"},
	} {
		for _, value := range values {
			labels := maps.Clone(valid)
			labels[key] = value
			writeGateBMetadata(t, file, image, labels)
			_, err := readGateBMetadata(file, "full", image)
			require.Error(t, err, "%s=%s", key, value)
		}
	}
	base := gateBTestLabels(t, "base")
	base[domain.RuntimeLabelCLIPrefix+"codex"] = "1.2.3"
	writeGateBMetadata(t, file, image, base)
	_, err := readGateBMetadata(file, "base", image)
	require.Error(t, err)
	writeGateBMetadata(t, file, image, valid)
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	for _, malformed := range []string{
		string(raw) + "{}",
		`{"image":"fake",` + string(raw[1:]),
		strings.Replace(string(raw), `"labels":{`, `"labels":{"io.opengent.runtime.variant":"base",`, 1),
		strings.Repeat(" ", domain.MaxRuntimeManifestBytes+1) + string(raw),
	} {
		require.NoError(t, os.WriteFile(file, []byte(malformed), 0o600))
		_, err := readGateBMetadata(file, "full", image)
		require.Error(t, err)
	}
}

func TestGateBMetadataSelfCheckOrder(t *testing.T) {
	for _, name := range []string{"base", "full"} {
		v := gateBMatrixVariant{name: name, manifest: legacyGateBManifest(name)}
		cliStatus := "pass"
		if name == "base" {
			cliStatus = "skip"
		}
		report := service.RuntimeVerificationReport{Checks: []runtimeagent.Check{
			{Name: "t3", Status: "pass"},
			{Name: "codex", Status: cliStatus},
			{Name: "claude", Status: cliStatus},
			{Name: "home_writable", Status: "pass"},
			{Name: "runtime_running", Status: "pass"},
		}}
		require.NoError(t, checkGateBSelfChecks(report, v))
		v.manifest.T3V2MigrationsKnown = true
		require.Error(t, checkGateBSelfChecks(report, v))
		report.Checks = slices.Insert(report.Checks, 4,
			runtimeagent.Check{Name: "opencode", Status: cliStatus}, runtimeagent.Check{Name: "pi", Status: cliStatus},
			runtimeagent.Check{Name: "antigravity", Status: cliStatus}, runtimeagent.Check{Name: "capability_adapters", Status: "pass"})
		require.NoError(t, checkGateBSelfChecks(report, v))
		report.Checks[1], report.Checks[2] = report.Checks[2], report.Checks[1]
		require.Error(t, checkGateBSelfChecks(report, v))
		report.Checks[1], report.Checks[2] = report.Checks[2], report.Checks[1]
		report.Checks[5].Status = "fail"
		require.Error(t, checkGateBSelfChecks(report, v))
	}
}
