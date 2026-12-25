package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSortCLIOverridesBySemverDesc(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	rows := []sqlc.RuntimeCliOverride{
		{ID: "clo_2", Driver: domain.ProviderDriverClaudeAgent, Version: "2.1.300", Status: domain.CLIOverrideStatusPublished, CreatedAt: pgtype.Timestamptz{Time: t0.Add(time.Hour), Valid: true}},
		{ID: "clo_1", Driver: domain.ProviderDriverClaudeAgent, Version: "2.1.337", Status: domain.CLIOverrideStatusPublished, CreatedAt: pgtype.Timestamptz{Time: t0, Valid: true}},
		{ID: "clo_3", Driver: domain.ProviderDriverCodex, Version: "0.174.0", Status: domain.CLIOverrideStatusBlocked, CreatedAt: pgtype.Timestamptz{Time: t0, Valid: true}},
		{ID: "clo_4", Driver: domain.ProviderDriverCodex, Version: "0.162.1", Status: domain.CLIOverrideStatusPublished, CreatedAt: pgtype.Timestamptz{Time: t0.Add(time.Hour), Valid: true}},
	}
	sortCLIOverridesBySemverDesc(rows)
	assert.Equal(t, "2.1.337", rows[0].Version)
	assert.Equal(t, "2.1.300", rows[1].Version)
	assert.Equal(t, "0.174.0", rows[2].Version)
	assert.Equal(t, "0.162.1", rows[3].Version)

	active := selectedTestOverrides(rows)
	assert.Equal(t, "2.1.337", active["claude-code"])
	_, hasCodex := active["codex"]
	assert.False(t, hasCodex)
}

func TestCLIOverrideReceiptVersions(t *testing.T) {
	const driver = domain.ProviderDriverCodex
	catalog := agentDeliveryCatalog{agents: []sqlc.AgentDefinition{{ID: "codex", Key: "codex", Kind: domain.AgentKindBuiltin}}}
	for _, tc := range []struct {
		name, published, reported, constraint string
		failed, selected, available           bool
	}{
		{"prefixed", "v1.2.3", "v1.2.3", "", false, true, true},
		{"legacy", "release_1", "release_1", "", false, true, true},
		{"different", "release_1", "release_2", "", false, true, false},
		{"constrained", "v1.2.3", "v1.2.3", ">=1", false, false, false},
		{"alias", "8.1+aaa", "8.1.0+aaa", ">=8", false, true, true},
		{"build", "8.1+aaa", "8.1.0+bbb", "", false, true, false},
		{"failed", "release_1", "release_1", "", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := agentDeliveryRuntime{platforms: []string{"linux-x64"}, runtimeVersionContext: runtimeVersionContext{constraints: map[string]string{"codex": tc.constraint}}}
			pkgs := domain.AgentPackages{Binary: map[string]domain.BinaryPackage{"linux-x64": {URL: "https://example.org/codex", SHA256: strings.Repeat("a", 64), Command: "bin/codex"}}}
			row := sqlc.RuntimeCliOverride{Driver: driver, Version: tc.published, Status: domain.CLIOverrideStatusPublished, Packages: []byte(mustJSON(t, pkgs))}
			active := map[string]string{}
			for _, selected := range selectCLIOverrides([]sqlc.RuntimeCliOverride{row}, rt, &catalog) {
				active["codex"] = selected.Version
			}
			require.Equal(t, tc.selected, len(active) == 1)
			st := runtimeagent.ACPAgentStatus{Key: "codex", Version: tc.reported, State: runtimeagent.ACPReady}
			if tc.failed {
				st.State = runtimeagent.ACPInstallFailed
			}
			status := &runtimeagent.StatusResponse{CLIOverrides: []runtimeagent.ACPAgentStatus{st}}
			result := cliDeliveryResult{unavailable: map[string]bool{}}
			versions, err := result.observedVersions(status, domain.AgentCLISourceImage, active, nil, catalog, rt)
			require.NoError(t, err)
			require.NoError(t, result.checkCLIInventory(catalog, rt, domain.AgentCLISourceImage, versions))
			assert.Equal(t, tc.available, !result.unavailable[driver])
		})
	}
}

func TestCLIOverridePrecedence(t *testing.T) {
	for _, tc := range []struct{ older, newer, want string }{
		{"8.1.0+zzz", "8.1.0+aaa", "8.1.0+zzz"},
		{"8.1.0", "8.1", "8.1.0"},
		{"1.0.0", "v2", "1.0.0"},
		{"release_z", "release_a", "release_a"},
	} {
		rows := []sqlc.RuntimeCliOverride{
			{Driver: domain.ProviderDriverCodex, Version: tc.newer, Status: domain.CLIOverrideStatusPublished, CreatedAt: pgtype.Timestamptz{Time: time.Unix(2, 0), Valid: true}},
			{Driver: domain.ProviderDriverCodex, Version: tc.older, Status: domain.CLIOverrideStatusPublished, CreatedAt: pgtype.Timestamptz{Time: time.Unix(1, 0), Valid: true}},
		}
		assert.Equal(t, tc.want, selectedTestOverrides(rows)["codex"])
		sortCLIOverridesBySemverDesc(rows)
		rows[0].Status = domain.CLIOverrideStatusBlocked
		assert.Empty(t, selectedTestOverrides(rows))
		assert.Equal(t, rows[1].Version, selectedTestOverrides(rows[1:])["codex"])
	}
}

func TestAgentNPMPackageOf(t *testing.T) {
	claude := sqlc.AgentDefinition{
		Key: "claude-code", Kind: domain.AgentKindBuiltin, Source: []byte(`{"npm":"@anthropic-ai/claude-code"}`),
	}
	qwen := sqlc.AgentDefinition{
		Key: "qwen-code", Kind: domain.AgentKindACP, Acp: []byte(`{"npm_package":"@qwen-code/qwen-code"}`),
	}
	antigravityEmpty := sqlc.AgentDefinition{
		Key: "antigravity", Kind: domain.AgentKindBuiltin, Source: []byte(`{}`),
	}
	antigravityManifest := sqlc.AgentDefinition{
		Key: "antigravity", Kind: domain.AgentKindBuiltin, Source: []byte(`{"manifest":"antigravity"}`),
	}
	cursor := sqlc.AgentDefinition{
		Key: "cursor", Kind: domain.AgentKindBuiltin, Source: []byte(`{"url":"https://cursor.com/install"}`),
	}

	assert.Equal(t, "@anthropic-ai/claude-code", agentNPMPackageOf(claude))
	assert.Equal(t, "@qwen-code/qwen-code", agentNPMPackageOf(qwen))
	assert.Equal(t, "", agentNPMPackageOf(antigravityEmpty))
	assert.Equal(t, "", agentNPMPackageOf(antigravityManifest))
	assert.Equal(t, "", agentNPMPackageOf(cursor))

	assert.Equal(t, "", agentUpstreamManifestOf(claude))
	assert.Equal(t, "antigravity", agentUpstreamManifestOf(antigravityEmpty))
	assert.Equal(t, "antigravity", agentUpstreamManifestOf(antigravityManifest))
	assert.Equal(t, "", agentUpstreamManifestOf(cursor))

	assert.True(t, agentSupportsUpstreamSync(claude))
	assert.True(t, agentSupportsUpstreamSync(qwen))
	assert.True(t, agentSupportsUpstreamSync(antigravityManifest))
	assert.False(t, agentSupportsUpstreamSync(cursor))
}

func TestTenantAgentViewUsesSemverRangeAndImageFallback(t *testing.T) {
	a := sqlc.AgentDefinition{
		ID:            "agt_claude_code",
		Key:           "claude-code",
		Kind:          domain.AgentKindBuiltin,
		VersionPolicy: []byte(`{"range":">=2.1.300 <3.0.0"}`),
	}
	versions := []sqlc.AgentVersion{
		{ID: "v_3", AgentID: a.ID, Version: "3.0.0", Status: domain.AgentVersionPublished, Channel: pgtype.Text{String: "stable", Valid: true}},
		{ID: "v_old_added_late", AgentID: a.ID, Version: "2.1.300", Status: domain.AgentVersionPublished, Channel: pgtype.Text{String: "stable", Valid: true}},
		{ID: "v_high", AgentID: a.ID, Version: "2.1.337", Status: domain.AgentVersionPublished, Channel: pgtype.Text{String: "stable", Valid: true}},
		{ID: "v_offline", AgentID: a.ID, Version: "2.1.340", Status: domain.AgentVersionDeprecated, Channel: pgtype.Text{String: "stable", Valid: true}},
	}
	rtCtx := runtimeVersionContext{
		version:       "v0.1.16",
		installedCLIs: map[string]string{"claude-code": "2.1.300"},
		constraints:   map[string]string{},
	}

	view, err := tenantAgentView(a, sqlc.TenantAgent{
		Enabled:       true,
		Channel:       "stable",
		VersionRange:  "",
		UpgradePolicy: domain.TenantAgentUpgradeKeep,
	}, true, versions, nil, rtCtx, "")
	assert.NoError(t, err)
	assert.Equal(t, "2.1.337", view.EffectiveVersion)
	assert.Equal(t, domain.VersionSourceVersion, view.EffectiveSource)
	assert.Equal(t, ">=2.1.300 <3.0.0", view.PlatformRange)
	assert.Equal(t, "2.1.300", view.ImageVersion)

	narrow, err := tenantAgentView(a, sqlc.TenantAgent{
		Enabled:      true,
		Channel:      "stable",
		VersionRange: "=2.1.300",
	}, true, versions, nil, rtCtx, "")
	assert.NoError(t, err)
	assert.Equal(t, "2.1.300", narrow.EffectiveVersion)
	assert.Equal(t, domain.VersionSourceImage, narrow.EffectiveSource)
}

type cliOverrideTestRows struct {
	emptyRows
	rows []sqlc.RuntimeCliOverride
	idx  int
}

func (r *cliOverrideTestRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *cliOverrideTestRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.Driver
	*dest[2].(*string) = row.Version
	*dest[3].(*[]byte) = row.Packages
	*dest[4].(*string) = row.Status
	*dest[5].(*string) = row.BlockedReason
	*dest[6].(*pgtype.Text) = row.CreatedBy
	*dest[7].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[8].(*pgtype.Timestamptz) = row.UpdatedAt
	return nil
}

func TestCLIOverrideDeliveryFiltersByEffectiveRuntimeConstraints(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	overrides := []sqlc.RuntimeCliOverride{
		{
			ID: "clo_c2", Driver: domain.ProviderDriverClaudeAgent, Version: "2.2.0",
			Packages:  []byte(`{"npm":"@anthropic-ai/claude-code@2.2.0","integrity":"sha512-c2"}`),
			Status:    domain.CLIOverrideStatusPublished,
			CreatedAt: pgtype.Timestamptz{Time: t0.Add(time.Hour), Valid: true},
		},
		{
			ID: "clo_c1", Driver: domain.ProviderDriverClaudeAgent, Version: "2.1.5",
			Packages:  []byte(`{"npm":"@anthropic-ai/claude-code@2.1.5","integrity":"sha512-c1"}`),
			Status:    domain.CLIOverrideStatusPublished,
			CreatedAt: pgtype.Timestamptz{Time: t0, Valid: true},
		},
		{
			ID: "clo_x2", Driver: domain.ProviderDriverCodex, Version: "0.174.0",
			Packages:  []byte(`{"npm":"@openai/codex@0.174.0","integrity":"sha512-x2"}`),
			Status:    domain.CLIOverrideStatusBlocked,
			CreatedAt: pgtype.Timestamptz{Time: t0.Add(time.Hour), Valid: true},
		},
		{
			ID: "clo_x1", Driver: domain.ProviderDriverCodex, Version: "0.162.1",
			Packages:  []byte(`{"npm":"@openai/codex@0.162.1","integrity":"sha512-x1"}`),
			Status:    domain.CLIOverrideStatusPublished,
			CreatedAt: pgtype.Timestamptz{Time: t0, Valid: true},
		},
	}
	runtimes := map[string]sqlc.RuntimeVersion{
		"rtv_old": {ID: "rtv_old", Version: "v0.1.0", AgentConstraints: []byte(`{"claude-code":"<2.2.0"}`)},
		"rtv_new": {ID: "rtv_new", Version: "v0.2.0", AgentConstraints: []byte(`{}`)},
	}

	var queriedRT []string
	q := sqlc.New(mockQueryDB{
		query: func(query string, _ ...any) (pgx.Rows, error) {
			if strings.Contains(query, "-- name: ListRuntimeCLIOverrides ") {
				return &cliOverrideTestRows{rows: overrides}, nil
			}
			return emptyRows{}, nil
		},
		queryRow: func(query string, args ...any) pgx.Row {
			if strings.Contains(query, "-- name: GetRuntimeVersionByID ") {
				rtID := args[0].(string)
				queriedRT = append(queriedRT, rtID)
				rv, ok := runtimes[rtID]
				if !ok {
					return instanceErrorRow{err: pgx.ErrNoRows}
				}
				return runtimeVersionTestRow{rv: rv}
			}
			return instanceErrorRow{err: pgx.ErrNoRows}
		},
	})

	delivery := NewCLIOverrideDelivery(queriesTestStore{instanceErrorStore{q: q}}, "", nil)

	staleSandbox := sqlc.AgentInstance{
		ID:                      "ins_sbx",
		RuntimeVersionID:        "rtv_new",
		SandboxRuntimeVersionID: pgtype.Text{String: "rtv_old", Valid: true},
	}
	cfg := runtimeagent.ConfigRequest{}
	err := delivery.ApplyInstanceOverridesForConfig(context.Background(), staleSandbox, &cfg)
	require.NoError(t, err)
	got := cfg.CLIOverrides
	require.Len(t, got, 1)
	assert.Equal(t, domain.ProviderDriverClaudeAgent, got[0].Driver)
	assert.Equal(t, "2.1.5", got[0].Version)
	assert.Equal(t, []string{"rtv_old"}, queriedRT)

	queriedRT = nil
	modern := sqlc.AgentInstance{
		ID:               "ins_modern",
		RuntimeVersionID: "rtv_new",
	}
	cfg = runtimeagent.ConfigRequest{}
	err = delivery.ApplyInstanceOverridesForConfig(context.Background(), modern, &cfg)
	require.NoError(t, err)
	got = cfg.CLIOverrides
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, domain.ProviderDriverClaudeAgent, got[0].Driver)
	assert.Equal(t, "2.2.0", got[0].Version)
	assert.Equal(t, []string{"rtv_new"}, queriedRT)
}

func TestCLIOverrideBlockedBuildAliases(t *testing.T) {
	for _, tc := range []struct {
		published, blocked string
		allowed            bool
	}{
		{"8.1.0+aaa", "8.1+aaa", false},
		{"8.1+aaa", "8.1.0+aaa", false},
		{"8.1.0+bbb", "8.1+aaa", true},
	} {
		rows := []sqlc.RuntimeCliOverride{
			{Driver: domain.ProviderDriverCodex, Version: tc.published, Status: domain.CLIOverrideStatusPublished},
			{Driver: domain.ProviderDriverCodex, Version: tc.blocked, Status: domain.CLIOverrideStatusBlocked},
			{Driver: domain.ProviderDriverCodex, Version: "7.1", Status: domain.CLIOverrideStatusPublished},
			{Driver: domain.ProviderDriverClaudeAgent, Version: tc.published, Status: domain.CLIOverrideStatusPublished},
		}
		for range 2 {
			active := selectedTestOverrides(rows)
			assert.Equal(t, tc.published, active["claude-code"])
			if tc.allowed {
				assert.Equal(t, tc.published, active["codex"])
			} else {
				assert.NotContains(t, active, "codex", tc.published)
			}
			rows[0], rows[1] = rows[1], rows[0]
		}
	}
}

func selectedTestOverrides(rows []sqlc.RuntimeCliOverride) map[string]string {
	for i := range rows {
		rows[i].Packages = []byte(`{"npm":"test@1.0.0"}`)
	}
	active := map[string]string{}
	for _, row := range selectCLIOverrides(rows, agentDeliveryRuntime{}, nil) {
		spec, _ := domain.LookupCLIOverrideSpec(row.Driver)
		active[spec.Key] = row.Version
	}
	return active
}
