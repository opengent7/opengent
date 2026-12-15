package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSortCLIOverridesBySemverDesc(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	rows := []sqlc.RuntimeCliOverride{
		// 2.1.300 added AFTER 2.1.337; semver ordering must place 2.1.337 first!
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

	active := activeOverrideVersionByKey(rows)
	assert.Equal(t, "2.1.337", active["claude-code"])
	// Highest codex override is blocked -> must NOT resurrect older 0.162.1 (D-131 Y4).
	_, hasCodex := active["codex"]
	assert.False(t, hasCodex)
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

	// Narrowing tenant range to =2.1.300 resolves directly to image CLI (no install needed).
	narrow, err := tenantAgentView(a, sqlc.TenantAgent{
		Enabled:      true,
		Channel:      "stable",
		VersionRange: "=2.1.300",
	}, true, versions, nil, rtCtx, "")
	assert.NoError(t, err)
	assert.Equal(t, "2.1.300", narrow.EffectiveVersion)
	assert.Equal(t, domain.VersionSourceImage, narrow.EffectiveSource)
}
