package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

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
		"features": ["trusted_issuer", "agent-packages"],
		"clis": {"claude-code": "2.1.300"}
	}`), 0o600))

	got, err := readManifestFile(validPath)
	require.NoError(t, err)
	assert.Equal(t, "v0.1.15", got.Version)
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
