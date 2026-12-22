package handler

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestRuntimeDTOExposesT3MetadataAndOptionalControlledAccessV2(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	v := service.RuntimeVersionView{
		ID:                     "rtv_1",
		Version:                "v0.3.0",
		ImageRef:               "registry.example.com/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		T3Version:              "0.3.0",
		RuntimeAgentVersion:    "0.4.0",
		MinClientVersion:       "1.2.0",
		SettingsDefaultsDigest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		T3V2Migrations:         []int{1, 2, 3},
		ControlledAccessV2:     true,
		AgentConstraints:       map[string]string{"codex": ">=0.160.0"},
		InstalledCLIs:          map[string]string{"codex": "0.162.1"},
		Features:               []string{domain.RuntimeFeatureTrustedIssuer},
		ManifestSource:         domain.RuntimeManifestSourceManifest,
		Status:                 domain.RuntimePublished,
		IsDefault:              true,
		CreatedAt:              now,
	}
	dto := runtimeDTO(v)
	if dto.SettingsDefaultsDigest == nil || *dto.SettingsDefaultsDigest != v.SettingsDefaultsDigest {
		t.Fatalf("SettingsDefaultsDigest = %v, want %s", dto.SettingsDefaultsDigest, v.SettingsDefaultsDigest)
	}
	if dto.T3V2Migrations == nil || len(*dto.T3V2Migrations) != 3 || (*dto.T3V2Migrations)[2] != 3 {
		t.Fatalf("T3V2Migrations = %v, want [1 2 3]", dto.T3V2Migrations)
	}
	if dto.ControlledAccessV2 == nil || !*dto.ControlledAccessV2 {
		t.Fatalf("ControlledAccessV2 = %v, want true", dto.ControlledAccessV2)
	}
	(*dto.T3V2Migrations)[0] = 99
	if v.T3V2Migrations[0] != 1 {
		t.Fatalf("dto slice mutated source view: %v", v.T3V2Migrations)
	}

	v.SettingsDefaultsDigest = ""
	v.T3V2Migrations = nil
	v.ControlledAccessV2 = false
	legacyDTO := runtimeDTO(v)
	if legacyDTO.SettingsDefaultsDigest != nil || legacyDTO.T3V2Migrations != nil {
		t.Fatalf("empty T3 metadata should be omitted: %+v", legacyDTO)
	}
	if legacyDTO.ControlledAccessV2 == nil || *legacyDTO.ControlledAccessV2 {
		t.Fatalf("ControlledAccessV2 = %v, want explicit false pointer", legacyDTO.ControlledAccessV2)
	}
	raw, err := json.Marshal(legacyDTO)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["controlled_access_v2"] != false {
		t.Fatalf("controlled_access_v2 JSON = %v, want false", decoded["controlled_access_v2"])
	}
}

func TestCatalogHandlersRejectNilBody(t *testing.T) {
	api := &API{}
	if _, err := api.CreateRuntime(context.Background(), gen.CreateRuntimeRequestObject{}); err == nil {
		t.Fatal("CreateRuntime with nil body must error")
	}
	if _, err := api.RegisterRuntimeFromImage(context.Background(), gen.RegisterRuntimeFromImageRequestObject{}); err == nil {
		t.Fatal("RegisterRuntimeFromImage with nil body must error")
	}
}
