package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var catalogViewZone = time.FixedZone("CST", 8*3600)

func catalogViewTime(minute int) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: time.Date(2026, 11, 18, 10, minute, 0, 0, catalogViewZone), Valid: true}
}

func assertUTC(t *testing.T, want pgtype.Timestamptz, got *time.Time) {
	t.Helper()
	if assert.NotNil(t, got) {
		assert.Equal(t, want.Time.UTC(), *got)
		assert.Equal(t, time.UTC, got.Location())
	}
}

func TestNewAgentViewParsesACPSpec(t *testing.T) {
	builtin := sqlc.AgentDefinition{ID: "agt_1", Key: "claude-code", Kind: domain.AgentKindBuiltin, Acp: []byte(`{"registry_id":"x"}`)}
	assert.Nil(t, newAgentView(builtin).ACP)

	acp := sqlc.AgentDefinition{ID: "agt_2", Key: "gemini", Kind: domain.AgentKindACP, Acp: []byte(`{"registry_id":"gemini","args":["--acp"]}`)}
	v := newAgentView(acp)
	if assert.NotNil(t, v.ACP) {
		assert.Equal(t, "gemini", v.ACP.RegistryID)
		assert.Equal(t, []string{"--acp"}, v.ACP.Args)
	}

	acp.Acp = []byte(`{`)
	assert.Nil(t, newAgentView(acp).ACP)
}

func TestNewAgentVersionViewConvertsNullableColumns(t *testing.T) {
	row := sqlc.AgentVersion{ID: "agv_1", Version: "1.0.0", Status: "discovered", Packages: []byte("[]"), CreatedAt: catalogViewTime(0)}
	v, err := newAgentVersionView(row, "claude-code", nil)
	require.NoError(t, err)
	assert.Equal(t, "claude-code", v.AgentKey)
	assert.Empty(t, v.Channel)
	assert.Nil(t, v.ReleasedAt)
	assert.True(t, v.Packages.Empty())
	assert.Nil(t, v.Artifacts)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	row.Channel = pgtype.Text{String: "stable", Valid: true}
	row.ReleasedAt = catalogViewTime(1)
	row.Packages = []byte(`{"npm":"@x/y@1.0.0","integrity":"sha512-abc"}`)
	art := sqlc.AgentArtifact{Platform: "linux-x64", Status: "ready", Source: "fetch", Entry: "bin/claude", UpdatedAt: catalogViewTime(2), ReadyAt: catalogViewTime(3)}
	v, err = newAgentVersionView(row, "claude-code", []sqlc.AgentArtifact{art, {Platform: "linux-arm64", Status: "pending", UpdatedAt: catalogViewTime(4)}})
	require.NoError(t, err)
	assert.Equal(t, "stable", v.Channel)
	assertUTC(t, row.ReleasedAt, v.ReleasedAt)
	assert.Equal(t, "@x/y@1.0.0", v.Packages.NPM)
	require.Len(t, v.Artifacts, 2)
	assertUTC(t, art.ReadyAt, v.Artifacts[0].ReadyAt)
	assert.Equal(t, time.UTC, v.Artifacts[0].UpdatedAt.Location())
	assert.Nil(t, v.Artifacts[1].ReadyAt)

	row.Packages = []byte(`{`)
	_, err = newAgentVersionView(row, "claude-code", nil)
	assert.Error(t, err)
}

func TestNewRuntimeVersionViewParsesConstraints(t *testing.T) {
	row := sqlc.RuntimeVersion{
		ID: "rtv_1", AgentConstraints: []byte(`{"codex":">=1.0.0"}`),
		InstalledClis: []byte(`{"claude-code":"2.1.300","codex":"0.162.1"}`), ManifestSource: domain.RuntimeManifestSourceImageLabels,
		SettingsDefaultsDigest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		T3V2Migrations:         []byte(`[1,2,3]`),
		ControlledAccessV2:     true,
		CreatedAt:              catalogViewTime(0),
	}
	v, err := newRuntimeVersionView(row, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"codex": ">=1.0.0"}, v.AgentConstraints)
	assert.Equal(t, map[string]string{"claude-code": "2.1.300", "codex": "0.162.1"}, v.InstalledCLIs)
	assert.Equal(t, domain.RuntimeManifestSourceImageLabels, v.ManifestSource)
	assert.Equal(t, "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", v.SettingsDefaultsDigest)
	assert.Equal(t, []int{1, 2, 3}, v.T3V2Migrations)
	assert.True(t, v.ControlledAccessV2)
	assert.Nil(t, v.LatestVerification)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	row.AgentConstraints = []byte("{}")
	row.InstalledClis = nil
	row.ManifestSource = ""
	row.T3V2Migrations = nil
	row.ControlledAccessV2 = false
	v, err = newRuntimeVersionView(row, &sqlc.RuntimeVerification{ID: "rvf_1", Status: "running"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{}, v.AgentConstraints)
	assert.Equal(t, map[string]string{}, v.InstalledCLIs)
	assert.Equal(t, domain.RuntimeManifestSourceManual, v.ManifestSource)
	assert.Empty(t, v.T3V2Migrations)
	assert.False(t, v.ControlledAccessV2)
	if assert.NotNil(t, v.LatestVerification) {
		assert.Equal(t, "rvf_1", v.LatestVerification.ID)
		assert.Nil(t, v.LatestVerification.FinishedAt)
	}

	finished := catalogViewTime(5)
	v, err = newRuntimeVersionView(row, &sqlc.RuntimeVerification{ID: "rvf_2", Status: "passed", FinishedAt: finished})
	require.NoError(t, err)
	assertUTC(t, finished, v.LatestVerification.FinishedAt)

	row.T3V2Migrations = []byte(`{`)
	_, err = newRuntimeVersionView(row, nil)
	assert.Error(t, err)
	row.T3V2Migrations = nil

	row.InstalledClis = []byte(`[`)
	_, err = newRuntimeVersionView(row, nil)
	assert.Error(t, err)
	row.InstalledClis = nil

	row.AgentConstraints = []byte(`[`)
	_, err = newRuntimeVersionView(row, nil)
	assert.Error(t, err)
}

func TestNewRuntimeVerificationViewParsesReport(t *testing.T) {
	row := sqlc.RuntimeVerification{
		ID: "rvf_1", Status: "pending", CreatedAt: catalogViewTime(0), UpdatedAt: catalogViewTime(1),
		Report: []byte(`{"checks":[],"settings":{"tenant_id":"tnt_1"}}`),
	}
	v, err := newRuntimeVerificationView(row)
	require.NoError(t, err)
	assert.Empty(t, v.InstanceID)
	assert.Nil(t, v.FinishedAt)
	assert.NotNil(t, v.Report.Checks)
	assert.Empty(t, v.Report.Checks)
	assert.Nil(t, v.Report.StartedAt)
	assert.Nil(t, v.Report.DurationMS)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Equal(t, time.UTC, v.UpdatedAt.Location())

	row.InstanceID = pgtype.Text{String: "ins_1", Valid: true}
	row.FinishedAt = catalogViewTime(2)
	row.Report = []byte(`{"checks":[{"name":"t3","status":"pass","detail":"ok"}],"started_at":"2026-11-18T02:00:00Z","duration_ms":1500}`)
	v, err = newRuntimeVerificationView(row)
	require.NoError(t, err)
	assert.Equal(t, "ins_1", v.InstanceID)
	assertUTC(t, row.FinishedAt, v.FinishedAt)
	require.Len(t, v.Report.Checks, 1)
	assert.Equal(t, "pass", v.Report.Checks[0].Status)
	if assert.NotNil(t, v.Report.DurationMS) {
		assert.Equal(t, int64(1500), *v.Report.DurationMS)
	}
	assert.NotNil(t, v.Report.StartedAt)

	row.Report = []byte(`{}`)
	v, err = newRuntimeVerificationView(row)
	require.NoError(t, err)
	assert.Nil(t, v.Report.Checks)

	row.Report = []byte(`{`)
	_, err = newRuntimeVerificationView(row)
	assert.Error(t, err)
}

func TestNewRuntimeRolloutViewConvertsTimes(t *testing.T) {
	r := sqlc.RuntimeRollout{ID: "rro_1", CanaryPercent: 10, FailureThresholdPercent: 20, CreatedAt: catalogViewTime(0), UpdatedAt: catalogViewTime(1)}
	v := newRuntimeRolloutView(r, sqlc.GetRuntimeRolloutProgressRow{Pending: 1, WaitingImage: 2, Upgrading: 3, Applied: 4, Failed: 5}, 6)
	assert.Equal(t, 10, v.CanaryPercent)
	assert.Equal(t, 20, v.FailureThresholdPercent)
	assert.Equal(t, RuntimeRolloutProgress{Pending: 1, WaitingImage: 2, Upgrading: 3, Applied: 4, Failed: 5}, v.Progress)
	assert.Equal(t, int64(6), v.RemainingEligible)
	assert.Equal(t, r.CreatedAt.Time.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.UpdatedAt.Location())
}

func TestTenantAgentViewUpdatedAt(t *testing.T) {
	a := sqlc.AgentDefinition{ID: "agt_1", Key: "claude-code", Kind: domain.AgentKindBuiltin}
	v, err := tenantAgentView(a, sqlc.TenantAgent{}, false, nil, nil, runtimeVersionContext{}, "")
	require.NoError(t, err)
	assert.Nil(t, v.UpdatedAt)
	assert.Equal(t, "claude-code", v.Agent.Key)

	updated := catalogViewTime(3)
	v, err = tenantAgentView(a, sqlc.TenantAgent{Enabled: true, Channel: "beta", UpdatedAt: updated}, true, nil, nil, runtimeVersionContext{}, "")
	require.NoError(t, err)
	assertUTC(t, updated, v.UpdatedAt)
	assert.Equal(t, "beta", v.Channel)
}
