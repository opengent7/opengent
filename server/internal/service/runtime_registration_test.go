package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRuntimeManifestMigrationEvidenceExactIDs(t *testing.T) {
	for _, tc := range []struct {
		stored   string
		incoming int64
		conflict bool
	}{
		{"[173]", 173, false},
		{"[173]", 174, true},
		{"[]", 173, true},
		{"[9007199254740992]", 9007199254740993, true},
		{"[9223372036854775806]", 9223372036854775807, true},
	} {
		t.Run(tc.stored, func(t *testing.T) {
			if strconv.IntSize == 32 && tc.incoming > 1<<31-1 {
				t.Skip("migration ID exceeds platform int")
			}
			rv := sqlc.RuntimeVersion{ManifestVersion: "v1", T3Version: "v1", T3V2Migrations: []byte(tc.stored)}
			manifest := domain.RuntimeManifest{Schema: 1, Version: "v1", T3Version: "v1", T3V2Migrations: []int{int(tc.incoming)}}
			_, changed, err := applyRuntimeManifestEvidence(t.Context(), nil, rv, manifest, domain.RuntimeManifestSourceManifest, false)
			require.False(t, changed)
			if tc.conflict {
				require.ErrorContains(t, err, "t3_v2_migrations")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestMapInspectError(t *testing.T) {
	tests := []struct {
		name string
		in   error
		want errs.Code
	}{
		{"ssrf destination blocked", fmt.Errorf("dial: %w", egress.ErrForbiddenDestination), errs.CodeAddressNotAllowed},
		{"invalid image ref", domain.ErrInvalidImageRef, errs.CodeInvalidArgument},
		{"invalid manifest", fmt.Errorf("missing version: %w", domain.ErrInvalidRuntimeManifest), errs.CodeInvalidArgument},
		{"unsupported schema", domain.ErrUnsupportedRuntimeManifestSchema, errs.CodeInvalidArgument},
		{"oversized manifest", domain.ErrRuntimeManifestTooLarge, errs.CodeInvalidArgument},
		{"unknown feature", domain.ErrUnknownRuntimeFeature, errs.CodeInvalidArgument},
		{"invalid cli key", domain.ErrInvalidRuntimeCLIKey, errs.CodeInvalidArgument},
		{"registry transport failure", errors.New("connection refused"), errs.CodeUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mapped := mapInspectError(tc.in)
			var e *errs.Error
			require.ErrorAs(t, mapped, &e)
			assert.Equal(t, tc.want, e.Code)
		})
	}
}

func TestReadManifestFile(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "runtime.json")
	require.NoError(t, os.WriteFile(validPath, []byte(`{
		"schema": 1,
		"version": "v0.1.15",
		"t3_version": "0.1.15",
		"runtime_agent_version": "0.4.0",
		"settings_defaults_digest": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"t3_v2_migrations": [3, 1, 2],
		"controlled_access_v2": true,
		"features": ["trusted_issuer", "agent-packages"],
		"clis": {"claude-code": "2.1.300"}
	}`), 0o600))

	got, err := readManifestFile(validPath)
	require.NoError(t, err)
	assert.Equal(t, "v0.1.15", got.Version)
	assert.Equal(t, "0.4.0", got.RuntimeAgentVersion)
	assert.Equal(t, "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", got.SettingsDefaultsDigest)
	assert.Equal(t, []int{1, 2, 3}, got.T3V2Migrations)
	assert.True(t, got.ControlledAccessV2)
	assert.Equal(t, []string{"agent-packages", "trusted_issuer"}, got.Features)
	assert.Equal(t, map[string]string{"claude-code": "2.1.300"}, got.CLIs)

	_, err = readManifestFile(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "regular file")

	hugePath := filepath.Join(dir, "huge.json")
	require.NoError(t, os.WriteFile(hugePath, []byte(strings.Repeat(" ", domain.MaxRuntimeManifestBytes+10)), 0o600))
	_, err = readManifestFile(hugePath)
	require.ErrorIs(t, err, domain.ErrRuntimeManifestTooLarge)
}

func TestRegisterRuntimeFromImagePreconditions(t *testing.T) {
	svc := NewCatalogService(nil, nil, nil)
	const validDigest = "registry.example.com/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	_, err := svc.RegisterRuntimeFromImage(t.Context(), RegisterRuntimeFromImageInput{Image: validDigest})
	var e *errs.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, errs.CodeUnauthenticated, e.Code)

	nonAdmin := auth.WithIdentity(t.Context(), auth.Identity{UserID: "usr_1", IsSuperAdmin: false})
	_, err = svc.RegisterRuntimeFromImage(nonAdmin, RegisterRuntimeFromImageInput{Image: validDigest})
	require.ErrorAs(t, err, &e)
	assert.Equal(t, errs.CodePermissionDenied, e.Code)

	admin := auth.WithIdentity(t.Context(), auth.Identity{UserID: "usr_root", IsSuperAdmin: true})
	_, err = svc.RegisterRuntimeFromImage(admin, RegisterRuntimeFromImageInput{Image: "registry.example.com/opengent/runtime:v1"})
	require.ErrorAs(t, err, &e)
	assert.Equal(t, errs.CodeInvalidArgument, e.Code)

	_, err = svc.RegisterRuntimeFromImage(admin, RegisterRuntimeFromImageInput{Image: validDigest, VersionOverride: "latest"})
	require.ErrorAs(t, err, &e)
	assert.Equal(t, errs.CodeInvalidArgument, e.Code)

	res, err := svc.BootstrapRuntime(t.Context(), BootstrapRuntimeInput{})
	require.NoError(t, err)
	assert.False(t, res.Created)

	_, err = svc.BootstrapRuntime(t.Context(), BootstrapRuntimeInput{Image: "not-a-digest"})
	require.ErrorAs(t, err, &e)
	assert.Equal(t, errs.CodeInvalidArgument, e.Code)
}

func TestRuntimeBackfillMetadataPredicates(t *testing.T) {
	full := sqlc.RuntimeVersion{
		ManifestVersion: "1.0.0", T3Version: "2.0.0", RuntimeAgentVersion: "1.0.0", MinClientVersion: "2.0.0",
		Features:               []string{domain.RuntimeFeatureTrustedIssuer},
		InstalledClis:          []byte(`{"codex":"0.162.1"}`),
		CliOrder:               []string{"codex"},
		SettingsDefaultsDigest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		T3V2Migrations:         []byte(`[1,2]`),
		ControlledAccessV2:     true,
	}
	assert.False(t, runtimeMissingBackfillMetadata(full))

	for name, field := range map[string]func(*sqlc.RuntimeVersion){
		"manifest": func(r *sqlc.RuntimeVersion) { r.ManifestVersion = "" }, "t3": func(r *sqlc.RuntimeVersion) { r.T3Version = "" },
		"agent": func(r *sqlc.RuntimeVersion) { r.RuntimeAgentVersion = "" }, "minimum": func(r *sqlc.RuntimeVersion) { r.MinClientVersion = "" },
	} {
		r := full
		field(&r)
		assert.True(t, runtimeMissingBackfillMetadata(r), name)
	}

	missingFeatures := full
	missingFeatures.Features = nil
	assert.True(t, runtimeMissingBackfillMetadata(missingFeatures))
	missingFeatures.MetadataSources = []byte(`{"features":"image_labels"}`)
	assert.False(t, runtimeMissingBackfillMetadata(missingFeatures))
	emptyBase := full
	emptyBase.InstalledClis = []byte("{}")
	emptyBase.InstalledClisKnown = true
	emptyBase.CliOrder = nil
	assert.False(t, runtimeMissingBackfillMetadata(emptyBase))
	emptyBase.InstalledClisKnown = false
	assert.True(t, runtimeMissingBackfillMetadata(emptyBase))
	missingOrder := full
	missingOrder.CliOrder = nil
	assert.True(t, runtimeMissingBackfillMetadata(missingOrder))
	missingOrder.MetadataSources = []byte(`{"cli_order":"image_labels"}`)
	assert.False(t, runtimeMissingBackfillMetadata(missingOrder))

	missingDigest := full
	missingDigest.SettingsDefaultsDigest = ""
	assert.True(t, runtimeMissingBackfillMetadata(missingDigest))

	missingMigs := full
	missingMigs.T3V2Migrations = nil
	assert.True(t, runtimeMissingBackfillMetadata(missingMigs))

	knownEmptyMigs := full
	knownEmptyMigs.T3V2Migrations = []byte("[]")
	assert.False(t, runtimeMissingBackfillMetadata(knownEmptyMigs))

	missingCA2 := full
	missingCA2.ControlledAccessV2 = false
	missingCA2.ControlledAccessV2Known = false
	assert.True(t, runtimeMissingBackfillMetadata(missingCA2))

	knownFalseCA2 := full
	knownFalseCA2.ControlledAccessV2 = false
	knownFalseCA2.ControlledAccessV2Known = true
	assert.False(t, runtimeMissingBackfillMetadata(knownFalseCA2))
}

func TestRuntimeManifestOrderAfterFragments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"schema":1,"version":"2","t3_version":"1","clis":{"codex":"1"},"cli_order":["codex","pi"]}`), 0o600))
	_, err := readManifestFile(path)
	require.ErrorIs(t, err, domain.ErrInvalidRuntimeManifest)
	fragments := filepath.Join(dir, "runtime.d", "cli")
	require.NoError(t, os.MkdirAll(fragments, 0o700))
	part := filepath.Join(fragments, "pi.json")
	require.NoError(t, os.WriteFile(part, []byte(`{"key":"pi","version":"1","order":2}`), 0o600))
	m, err := readManifestFile(path)
	require.NoError(t, err)
	require.Equal(t, []string{"codex", "pi"}, m.CLIOrder)
	require.Equal(t, map[string]string{"codex": "1", "pi": "1"}, m.CLIs)
	require.NoError(t, os.WriteFile(part, []byte(`{"key":"other","version":"1","order":2}`), 0o600))
	_, err = readManifestFile(path)
	require.ErrorIs(t, err, domain.ErrInvalidRuntimeManifest)
}
