package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var capabilityViewZone = time.FixedZone("CST", 8*3600)

func capabilityViewTime(minute int) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: time.Date(2026, 11, 18, 10, minute, 0, 0, capabilityViewZone), Valid: true}
}

func TestNewSkillViewConvertsNullableColumns(t *testing.T) {
	row := sqlc.Skill{ID: "skl_1", TenantID: "tnt_1", Scope: "tenant", Name: "lint", CreatedAt: capabilityViewTime(0), UpdatedAt: capabilityViewTime(1)}
	v := newSkillView(row, "default", 0, "clean", 0)
	assert.Empty(t, v.CreatedBy)
	assert.Equal(t, "default", v.Mode)
	assert.Equal(t, "clean", v.ScanStatus)
	assert.Equal(t, row.CreatedAt.Time.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.UpdatedAt.Location())

	row.CreatedBy = pgtype.Text{String: "usr_1", Valid: true}
	assert.Equal(t, "usr_1", newSkillView(row, "", 3, "warn", 2).CreatedBy)
}

func TestNewSkillVersionViewParsesSource(t *testing.T) {
	row := sqlc.ListSkillVersionsRow{ID: "skv_1", Version: 2, Source: []byte(`{"type":"upload"}`), CreatedAt: capabilityViewTime(0)}
	v, err := newSkillVersionView(row)
	require.NoError(t, err)
	assert.Equal(t, PackageSourceView{Type: "upload"}, v.Source)
	assert.Empty(t, v.CreatedBy)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	row.Source = []byte(`{"type":"git","url":"https://example.com/r.git","ref":"main","commit":"abc","path":"skills/x"}`)
	row.CreatedBy = pgtype.Text{String: "usr_1", Valid: true}
	row.ScanStatus = "high"
	row.ScanReport = []byte(`{"status":"high","score":40,"findings":[{"rule_id":"secret_api_key","severity":"critical","category":"secret","path":"SKILL.md","line":3,"message":"Potential hardcoded key"}]}`)
	v, err = newSkillVersionView(row)
	require.NoError(t, err)
	assert.Equal(t, PackageSourceView{Type: "git", URL: "https://example.com/r.git", Ref: "main", Commit: "abc", Path: "skills/x"}, v.Source)
	assert.Equal(t, "usr_1", v.CreatedBy)
	assert.Equal(t, "high", v.ScanStatus)
	if assert.NotNil(t, v.ScanReport) {
		assert.Equal(t, 40, v.ScanReport.Score)
		assert.Len(t, v.ScanReport.Findings, 1)
	}

	row.Source = []byte(`{`)
	_, err = newSkillVersionView(row)
	assert.Error(t, err)
}

func TestNewMcpViewParsesConfig(t *testing.T) {
	row := sqlc.McpServer{
		ID: "mcp_1", Kind: "remote", ConfigVersion: 4, SecretIds: []string{"sec_1"},
		Config:    []byte(`{"remote":{"url":"https://mcp.example.com","transport":"http"}}`),
		CreatedAt: capabilityViewTime(0), UpdatedAt: capabilityViewTime(1),
	}
	v, err := newMcpView(row, "default")
	require.NoError(t, err)
	if assert.NotNil(t, v.Config.Remote) {
		assert.Equal(t, "https://mcp.example.com", v.Config.Remote.URL)
	}
	assert.Nil(t, v.Config.Stdio)
	assert.Equal(t, int32(4), v.ConfigVersion)
	assert.Empty(t, v.CreatedBy)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Equal(t, row.ID, v.row.ID)

	row.Config = []byte(`{`)
	_, err = newMcpView(row, "")
	assert.Error(t, err)
}

func TestNewPluginViewParsesSecretRefs(t *testing.T) {
	row := sqlc.AgentPlugin{ID: "plg_1", SecretRefs: []byte(`[{"env_name":"API_KEY","secret_id":"sec_1"}]`), CreatedAt: capabilityViewTime(0), UpdatedAt: capabilityViewTime(1)}
	v, err := newPluginView(row, "default", 2)
	require.NoError(t, err)
	assert.Equal(t, []PluginSecretRef{{EnvName: "API_KEY", SecretID: "sec_1"}}, v.SecretRefs)
	assert.Equal(t, int32(2), v.CurrentVersion)
	assert.Equal(t, time.UTC, v.UpdatedAt.Location())

	row.SecretRefs = []byte(`[]`)
	v, err = newPluginView(row, "", 0)
	require.NoError(t, err)
	assert.NotNil(t, v.SecretRefs)
	assert.Empty(t, v.SecretRefs)

	row.SecretRefs = []byte(`{`)
	_, err = newPluginView(row, "", 0)
	assert.Error(t, err)
}

func TestNewPluginVersionViewConvertsApproval(t *testing.T) {
	row := sqlc.ListAgentPluginVersionsRow{
		ID: "plv_1", Version: 1, Source: []byte(`{"type":"upload"}`), Manifest: []byte(`{"name":"p","env":["API_KEY"],"domains":["api.example.com"]}`),
		CreatedAt: capabilityViewTime(0),
	}
	v, err := newPluginVersionView(row)
	require.NoError(t, err)
	assert.Nil(t, v.ApprovedAt)
	assert.Empty(t, v.ApprovedBy)
	assert.Equal(t, []string{"API_KEY"}, v.Manifest.Env)
	assert.Equal(t, "upload", v.Source.Type)

	row.ApprovedAt = capabilityViewTime(5)
	row.ApprovedBy = pgtype.Text{String: "usr_2", Valid: true}
	v, err = newPluginVersionView(row)
	require.NoError(t, err)
	if assert.NotNil(t, v.ApprovedAt) {
		assert.Equal(t, row.ApprovedAt.Time.UTC(), *v.ApprovedAt)
		assert.Equal(t, time.UTC, v.ApprovedAt.Location())
	}
	assert.Equal(t, "usr_2", v.ApprovedBy)

	bad := row
	bad.Manifest = []byte(`{`)
	_, err = newPluginVersionView(bad)
	assert.Error(t, err)
	bad = row
	bad.Source = []byte(`{`)
	_, err = newPluginVersionView(bad)
	assert.Error(t, err)
}
