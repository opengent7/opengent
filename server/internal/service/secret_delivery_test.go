package service

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeInstanceSecretsDB struct {
	bindings      []sqlc.Secret
	queriedPolicy bool
}

func (db *fakeInstanceSecretsDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (db *fakeInstanceSecretsDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "instance_secret_bindings"):
		return &fakeSecretRows{rows: db.bindings}, nil
	default:
		return &secretEmptyRows{}, nil
	}
}

func (db *fakeInstanceSecretsDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	if strings.Contains(query, "secret_env_settings") || strings.Contains(query, "platform_settings") {
		db.queriedPolicy = true
		return secretSingleRow{vals: []any{[]byte(`{}`)}}
	}
	if strings.Contains(query, "project_members") {
		return secretSingleRow{vals: []any{"project_member"}}
	}
	return secretSingleRow{err: pgx.ErrNoRows}
}

type fakeSecretRows struct {
	pgx.Rows
	rows []sqlc.Secret
	idx  int
}

func (r *fakeSecretRows) Close()                                       {}
func (r *fakeSecretRows) Err() error                                   { return nil }
func (r *fakeSecretRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (r *fakeSecretRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeSecretRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeSecretRows) Scan(dest ...any) error {
	s := r.rows[r.idx-1]
	vals := []any{
		s.ID, s.TenantID, s.Scope, s.ProjectID, s.OwnerID, s.Name,
		s.Type, s.EnvName, s.FileName, s.Description, s.ValueEnc, s.Last4, s.AllowedProjectIds,
		s.CreatedBy, s.CreatedAt, s.UpdatedAt, s.Purpose, s.ValueVersion, s.ProjectRefID,
		s.BoundDestination, s.AadVersion,
	}
	for i := range dest {
		if i < len(vals) {
			assignScanValue(dest[i], vals[i])
		}
	}
	return nil
}

func (r *fakeSecretRows) Values() ([]any, error) { return nil, nil }
func (r *fakeSecretRows) RawValues() [][]byte    { return nil }
func (r *fakeSecretRows) Conn() *pgx.Conn        { return nil }

type secretEmptyRows struct {
	pgx.Rows
}

func (*secretEmptyRows) Close()                                       {}
func (*secretEmptyRows) Err() error                                   { return nil }
func (*secretEmptyRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT 0") }
func (*secretEmptyRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*secretEmptyRows) Next() bool                                   { return false }
func (*secretEmptyRows) Scan(...any) error                            { return nil }
func (*secretEmptyRows) Values() ([]any, error)                       { return nil, nil }
func (*secretEmptyRows) RawValues() [][]byte                          { return nil }
func (*secretEmptyRows) Conn() *pgx.Conn                              { return nil }

type secretSingleRow struct {
	vals []any
	err  error
}

func (r secretSingleRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i := range dest {
		if i < len(r.vals) {
			assignScanValue(dest[i], r.vals[i])
		}
	}
	return nil
}

func assignScanValue(dst any, src any) {
	switch d := dst.(type) {
	case *string:
		if v, ok := src.(string); ok {
			*d = v
		}
	case *int32:
		if v, ok := src.(int32); ok {
			*d = v
		}
	case *int16:
		if v, ok := src.(int16); ok {
			*d = v
		}
	case *bool:
		if v, ok := src.(bool); ok {
			*d = v
		}
	case *[]byte:
		if v, ok := src.([]byte); ok {
			*d = v
		}
	case *[]string:
		if v, ok := src.([]string); ok {
			*d = v
		}
	}
}

func TestInstanceSecretsFailClosedBeforeDecryption(t *testing.T) {
	box, err := secret.New(bytes.Repeat([]byte{0x42}, 32))
	require.NoError(t, err)
	enc, err := box.Seal([]byte("super-secret-value"), secretPurpose("tnt_1", "sec_1"))
	require.NoError(t, err)

	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_1"}
	binding := sqlc.Secret{
		ID: "sec_1", TenantID: "tnt_1", Scope: domain.SecretScopeTenant,
		Type: domain.SecretTypeEnv, EnvName: "MY_APP_TOKEN", FileName: "my_app_token",
		ValueEnc: enc, Purpose: domain.SecretPurposeGeneral,
	}

	cases := []struct {
		name        string
		readiness   domain.SecretDeliveryReadiness
		wantDeliver bool
	}{
		{name: "all_false", readiness: domain.SecretDeliveryReadiness{}},
		{name: "user_isolation_only", readiness: domain.SecretDeliveryReadiness{UserIsolation: true}},
		{name: "secret_injection_only", readiness: domain.SecretDeliveryReadiness{SecretInjectionReady: true}},
		{name: "ephemeral_without_secret_injection", readiness: domain.SecretDeliveryReadiness{UserIsolation: true, T3EphemeralReady: true, RuntimeIdentityReady: true}},
		{name: "ready_delivers", readiness: domain.SecretDeliveryReadiness{UserIsolation: true, SecretInjectionReady: true}, wantDeliver: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeInstanceSecretsDB{bindings: []sqlc.Secret{binding}}
			useBox := box
			if !tc.wantDeliver {
				useBox = nil
			}
			out, used, skipped, err := instanceSecrets(context.Background(), sqlc.New(db), useBox, inst, tc.readiness)
			require.NoError(t, err)
			if tc.wantDeliver {
				require.Len(t, out, 1)
				require.Equal(t, "super-secret-value", out[0].Value)
				require.Equal(t, []string{"sec_1"}, used)
				require.Empty(t, skipped)
				return
			}
			require.Empty(t, out)
			require.Empty(t, used)
			require.Equal(t, []string{"sec_1"}, skipped)
			require.False(t, db.queriedPolicy, "must fail closed before extra queries or decryption")
		})
	}
}

func TestInstanceSecretsSkipsReservedEnvNamesWithoutDecryption(t *testing.T) {
	box, err := secret.New(bytes.Repeat([]byte{0x42}, 32))
	require.NoError(t, err)
	encGood, err := box.Seal([]byte("good-token"), secretPurpose("tnt_1", "sec_good"))
	require.NoError(t, err)

	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_1"}
	reservedNames := []string{
		"CLAUDE_CONFIG_DIR",
		"CODEX_HOME",
		"CODEX_SQLITE_HOME",
		"PI_CODING_AGENT_DIR",
		"OPENCODE_CONFIG",
		"OPENCODE_CONFIG_DIR",
		"OPENCODE_CONFIG_CONTENT",
		"QWEN_DEFAULT_AUTH_TYPE",
		"QWEN_CODE_SYSTEM_SETTINGS_PATH",
		"NODE_PATH",
		"PYTHONPATH",
		"PYTHONSTARTUP",
		"BASH_ENV",
		"ENV",
		"LD_AUDIT",
		"DYLD_INSERT_LIBRARIES",
	}
	bindings := make([]sqlc.Secret, 0, len(reservedNames)+1)
	for i, name := range reservedNames {
		bindings = append(bindings, sqlc.Secret{
			ID: "sec_res_" + name, TenantID: "tnt_1", Scope: domain.SecretScopeUser, OwnerID: "usr_1",
			Type: domain.SecretTypeEnv, EnvName: name, FileName: "f_" + string(rune('a'+i)),
			ValueEnc: []byte("corrupt-ciphertext"), Purpose: domain.SecretPurposeGeneral,
		})
	}
	bindings = append(bindings, sqlc.Secret{
		ID: "sec_good", TenantID: "tnt_1", Scope: domain.SecretScopeUser, OwnerID: "usr_1",
		Type: domain.SecretTypeEnv, EnvName: "MY_APP_TOKEN", FileName: "good",
		ValueEnc: encGood, Purpose: domain.SecretPurposeGeneral,
	})

	db := &fakeInstanceSecretsDB{bindings: bindings}
	out, used, skipped, err := instanceSecrets(context.Background(), sqlc.New(db), box, inst, domain.SecretDeliveryReadiness{
		UserIsolation:        true,
		RuntimeIdentityReady: true,
		SecretInjectionReady: true,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"sec_good"}, used)
	require.Len(t, out, 1)
	require.Equal(t, "MY_APP_TOKEN", out[0].EnvName)
	require.Equal(t, "good-token", out[0].Value)
	require.Len(t, skipped, len(reservedNames))
}

type fakeCapabilityDeliveryDB struct {
	pkgRows []sqlc.ListAgentPluginPackagesRow
}

func (*fakeCapabilityDeliveryDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (db *fakeCapabilityDeliveryDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "ListAgentPluginPackages") {
		return &structRows[sqlc.ListAgentPluginPackagesRow]{rows: db.pkgRows, idx: -1}, nil
	}
	return &secretEmptyRows{}, nil
}

func (*fakeCapabilityDeliveryDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return secretSingleRow{err: pgx.ErrNoRows}
}

func TestCapabilityDeliverySkipsReservedPluginAndMCPStdioEnvWithoutDecryption(t *testing.T) {
	box, err := secret.New(bytes.Repeat([]byte{0x42}, 32))
	require.NoError(t, err)
	encGood, err := box.Seal([]byte("good-cap-secret"), secretPurpose("tnt_1", "sec_good"))
	require.NoError(t, err)

	goodSecret := sqlc.Secret{
		ID: "sec_good", TenantID: "tnt_1", Scope: domain.SecretScopeTenant,
		Type: domain.SecretTypeEnv, EnvName: "ALLOWED_CAP_VAR", FileName: "good",
		ValueEnc: encGood, ValueVersion: 1, Purpose: domain.SecretPurposeGeneral,
	}
	corruptReserved := sqlc.Secret{
		ID: "sec_bad", TenantID: "tnt_1", Scope: domain.SecretScopeTenant,
		Type: domain.SecretTypeEnv, EnvName: "CLAUDE_CONFIG_DIR", FileName: "bad",
		ValueEnc: []byte("corrupt-ciphertext"), ValueVersion: 1, Purpose: domain.SecretPurposeGeneral,
	}

	makeDelivery := func(db *fakeCapabilityDeliveryDB) *delivery {
		return &delivery{
			s:         &CapabilityService{box: box},
			q:         sqlc.New(db),
			inst:      sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_1"},
			readiness: domain.SecretDeliveryReadiness{UserIsolation: true, RuntimeIdentityReady: true, SecretInjectionReady: true},
			preloadedSecretIDs: map[string]struct{}{
				"sec_good": {},
				"sec_bad":  {},
			},
			preloadedSecrets: map[string]sqlc.Secret{
				"sec_good": goodSecret,
				"sec_bad":  corruptReserved,
			},
		}
	}

	t.Run("historical plugin refs with reserved env skip without decrypting and drop plugin when required", func(t *testing.T) {
		reqManifest, err := json.Marshal(capability.Manifest{
			Version: "1.0.0",
			Env:     []string{"CLAUDE_CONFIG_DIR"},
		})
		require.NoError(t, err)
		optManifest, err := json.Marshal(capability.Manifest{
			Version: "1.0.0",
			Env:     []string{"ALLOWED_CAP_VAR"},
		})
		require.NoError(t, err)
		reqRefs, err := json.Marshal([]PluginSecretRef{{EnvName: "CLAUDE_CONFIG_DIR", SecretID: "sec_bad"}})
		require.NoError(t, err)
		optRefs, err := json.Marshal([]PluginSecretRef{
			{EnvName: "ALLOWED_CAP_VAR", SecretID: "sec_good"},
			{EnvName: "CODEX_HOME", SecretID: "sec_bad"},
		})
		require.NoError(t, err)

		db := &fakeCapabilityDeliveryDB{
			pkgRows: []sqlc.ListAgentPluginPackagesRow{
				{ID: "ver_req", Version: 1, Manifest: reqManifest, Content: []byte("zip-req")},
				{ID: "ver_opt", Version: 1, Manifest: optManifest, Content: []byte("zip-opt")},
			},
		}
		d := makeDelivery(db)
		rows := []sqlc.AgentPlugin{
			{ID: "plg_req", Name: "req-plugin", Agent: "claude-code", CurrentVersionID: pgtype.Text{String: "ver_req", Valid: true}, SecretRefs: reqRefs},
			{ID: "plg_opt", Name: "opt-plugin", Agent: "claude-code", CurrentVersionID: pgtype.Text{String: "ver_opt", Valid: true}, SecretRefs: optRefs},
		}
		enabled := map[string]bool{
			capKey(domain.CapabilityPlugin, "plg_req"): true,
			capKey(domain.CapabilityPlugin, "plg_opt"): true,
		}
		var out runtimeagent.Capabilities
		require.NoError(t, d.plugins(context.Background(), enabled, rows, &out))
		require.Equal(t, []string{"plg_req"}, d.skippedPlugins)
		require.Len(t, out.Plugins, 1)
		require.Equal(t, "plg_opt", out.Plugins[0].ID)
		require.Equal(t, map[string]string{"ALLOWED_CAP_VAR": "good-cap-secret"}, out.Plugins[0].Env)
		require.Equal(t, []string{"sec_bad", "sec_bad"}, d.skipped)
	})

	t.Run("historical MCP stdio env with reserved names skips without decrypting while remote headers stay intact", func(t *testing.T) {
		d := makeDelivery(&fakeCapabilityDeliveryDB{})
		var stdioPayload runtimeagent.MCPPayload
		require.NoError(t, d.materializeMCP(context.Background(), domain.MCPConfig{
			Stdio: &domain.MCPStdio{
				Command: "node",
				Env: []domain.MCPValue{
					{Name: "CLAUDE_CONFIG_DIR", SecretID: "sec_bad"},
					{Name: "LD_PRELOAD", Value: "/tmp/evil.so"},
					{Name: "ALLOWED_CAP_VAR", SecretID: "sec_good"},
					{Name: "SAFE_LIT", Value: "ok"},
				},
			},
		}, &stdioPayload))
		require.Len(t, stdioPayload.Env, 2)
		require.Equal(t, "ALLOWED_CAP_VAR", stdioPayload.Env[0].Name)
		require.Equal(t, "good-cap-secret", stdioPayload.Env[0].Value)
		require.Equal(t, "SAFE_LIT", stdioPayload.Env[1].Name)
		require.Equal(t, "ok", stdioPayload.Env[1].Value)
		require.Equal(t, []string{"sec_bad"}, d.skipped)

		var remotePayload runtimeagent.MCPPayload
		require.NoError(t, d.materializeMCP(context.Background(), domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL: "https://example.com/mcp",
				Headers: []domain.MCPValue{
					{Name: "X-Api-Key", SecretID: "sec_good"},
				},
			},
		}, &remotePayload))
		require.Len(t, remotePayload.Headers, 1)
		require.Equal(t, "X-Api-Key", remotePayload.Headers[0].Name)
		require.Equal(t, "good-cap-secret", remotePayload.Headers[0].Value)
	})

	t.Run("managed model env vars skipped without decrypting for plugins and MCP stdio while unmanaged protocol allowed", func(t *testing.T) {
		encAnt, err := box.Seal([]byte("unmanaged-ant-key"), secretPurpose("tnt_1", "sec_ant"))
		require.NoError(t, err)
		antSecret := sqlc.Secret{
			ID: "sec_ant", TenantID: "tnt_1", Scope: domain.SecretScopeTenant,
			Type: domain.SecretTypeEnv, EnvName: "ANTHROPIC_API_KEY", FileName: "ant",
			ValueEnc: encAnt, ValueVersion: 1, Purpose: domain.SecretPurposeGeneral,
		}
		corruptOpenAI := sqlc.Secret{
			ID: "sec_oai", TenantID: "tnt_1", Scope: domain.SecretScopeTenant,
			Type: domain.SecretTypeEnv, EnvName: "OPENAI_API_KEY", FileName: "oai",
			ValueEnc: []byte("corrupt-oai"), ValueVersion: 1, Purpose: domain.SecretPurposeGeneral,
		}

		reqManifest, err := json.Marshal(capability.Manifest{Version: "1.0.0", Env: []string{"OPENAI_API_KEY"}})
		require.NoError(t, err)
		antManifest, err := json.Marshal(capability.Manifest{Version: "1.0.0", Env: []string{"ANTHROPIC_API_KEY"}})
		require.NoError(t, err)
		oaiRefs, err := json.Marshal([]PluginSecretRef{{EnvName: "OPENAI_API_KEY", SecretID: "sec_oai"}})
		require.NoError(t, err)
		antRefs, err := json.Marshal([]PluginSecretRef{
			{EnvName: "ANTHROPIC_API_KEY", SecretID: "sec_ant"},
			{EnvName: "OPENAI_MODEL", SecretID: "sec_oai"},
		})
		require.NoError(t, err)

		db := &fakeCapabilityDeliveryDB{
			pkgRows: []sqlc.ListAgentPluginPackagesRow{
				{ID: "ver_oai", Version: 1, Manifest: reqManifest, Content: []byte("zip-oai")},
				{ID: "ver_ant", Version: 1, Manifest: antManifest, Content: []byte("zip-ant")},
			},
		}
		d := makeDelivery(db)
		d.managedModelTypes = []string{"openai"}
		d.managedModelTypesLoaded = true
		d.preloadedSecretIDs["sec_ant"] = struct{}{}
		d.preloadedSecretIDs["sec_oai"] = struct{}{}
		d.preloadedSecrets["sec_ant"] = antSecret
		d.preloadedSecrets["sec_oai"] = corruptOpenAI

		rows := []sqlc.AgentPlugin{
			{ID: "plg_oai", Name: "oai-plugin", Agent: "claude-code", CurrentVersionID: pgtype.Text{String: "ver_oai", Valid: true}, SecretRefs: oaiRefs},
			{ID: "plg_ant", Name: "ant-plugin", Agent: "claude-code", CurrentVersionID: pgtype.Text{String: "ver_ant", Valid: true}, SecretRefs: antRefs},
		}
		enabled := map[string]bool{
			capKey(domain.CapabilityPlugin, "plg_oai"): true,
			capKey(domain.CapabilityPlugin, "plg_ant"): true,
		}
		var out runtimeagent.Capabilities
		require.NoError(t, d.plugins(context.Background(), enabled, rows, &out))
		require.Equal(t, []string{"plg_oai"}, d.skippedPlugins)
		require.Len(t, out.Plugins, 1)
		require.Equal(t, "plg_ant", out.Plugins[0].ID)
		require.Equal(t, map[string]string{"ANTHROPIC_API_KEY": "unmanaged-ant-key"}, out.Plugins[0].Env)

		var stdioPayload runtimeagent.MCPPayload
		require.NoError(t, d.materializeMCP(context.Background(), domain.MCPConfig{
			Stdio: &domain.MCPStdio{
				Command: "node",
				Env: []domain.MCPValue{
					{Name: "OPENAI_API_KEY", SecretID: "sec_oai"},
					{Name: "OPENAI_MODEL", Value: "evil-model"},
					{Name: "ANTHROPIC_API_KEY", SecretID: "sec_ant"},
				},
			},
		}, &stdioPayload))
		require.Len(t, stdioPayload.Env, 1)
		require.Equal(t, "ANTHROPIC_API_KEY", stdioPayload.Env[0].Name)
		require.Equal(t, "unmanaged-ant-key", stdioPayload.Env[0].Value)
		require.Contains(t, d.skipped, "sec_oai")
	})
}
