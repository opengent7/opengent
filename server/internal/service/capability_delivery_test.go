package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type capabilityRevisionStore struct {
	Store
	t                *testing.T
	inst             sqlc.AgentInstance
	sequence         int64
	writes, attempts int
	auditErr         error
	rejectWrite      bool
	mcps             []sqlc.McpServer
	plugins          []sqlc.AgentPlugin
	secret           sqlc.Secret
	overrides        []sqlc.InstanceCapability
}

func (s *capabilityRevisionStore) WithScope(_ context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	t := s.t
	s.attempts++
	pending := s.inst
	writes := 0
	db := mockQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: NextCapabilitySyncRevision "):
				s.sequence++
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*int64) = s.sequence
					return nil
				}}
			case strings.Contains(query, "-- name: GetTenantSecurityPolicy "):
				require.Equal(t, scope.TenantID, args[0])
				return t3BytesRow{b: []byte("{}")}
			case strings.Contains(query, "-- name: LockInstance "):
				require.Equal(t, store.Scope{TenantID: args[0].(string), RepeatableRead: true}, scope)
				if pending.TenantID != args[0] || pending.ID != args[1] {
					return secretSingleRow{err: pgx.ErrNoRows}
				}
				return sandboxRenewInstanceRow{inst: pending}
			default:
				t.Fatal("unexpected lookup")
				return nil
			}
		},
		query: func(query string, args ...any) (pgx.Rows, error) {
			switch {
			case strings.Contains(query, "-- name: ListMcpServers "):
				return &t3StructRows[sqlc.McpServer]{rows: s.mcps}, nil
			case strings.Contains(query, "-- name: ListAgentPlugins "):
				return &t3StructRows[sqlc.AgentPlugin]{rows: s.plugins}, nil
			case strings.Contains(query, "-- name: ListAgentPluginPackages "):
				return &t3StructRows[sqlc.ListAgentPluginPackagesRow]{rows: []sqlc.ListAgentPluginPackagesRow{{
					ID: "pkg_one", Manifest: []byte(`{"version":"1.0.0","env":["TOKEN"]}`), Content: []byte("fixture"),
				}}}, nil
			case strings.Contains(query, "-- name: ListInstanceCapabilityOverrides "):
				return &t3StructRows[sqlc.InstanceCapability]{rows: s.overrides}, nil
			case strings.Contains(query, "-- name: ListSecretsByIDs "):
				require.Equal(t, scope.TenantID, args[0])
				ids := args[1].([]string)
				var matched []sqlc.Secret
				if s.secret.ID != "" && slices.Contains(ids, s.secret.ID) {
					matched = append(matched, s.secret)
				}
				return &t3StructRows[sqlc.Secret]{rows: matched}, nil
			}
			return emptyRows{}, nil
		},
		exec: func(query string, args ...any) (pgconn.CommandTag, error) {
			switch {
			case strings.Contains(query, "-- name: SetInstanceCapabilityDesired "):
				require.Equal(t, []any{pending.TenantID, pending.ID}, args[4:])
				if s.rejectWrite {
					return pgconn.NewCommandTag("UPDATE 0"), nil
				}
				pending.CapabilityDesiredRevision = args[0].(int64)
				pending.CapabilityDesiredDigest = args[1].([]byte)
				pending.CapabilityDesiredGrants = args[2].([]string)
				if args[3].(bool) {
					pending.CapabilityRevocationPending = true
					pending.PolicyRemotePending = true
				}
				require.Len(t, pending.CapabilityDesiredDigest, 32)
				return pgconn.NewCommandTag("UPDATE 1"), nil
			case strings.Contains(query, "-- name: InsertAuditLog "):
				if args[7] == "setInstanceCapabilityDesired" {
					require.Equal(t, pending.ID, args[9])
					var params map[string]int64
					require.NoError(t, json.Unmarshal(args[10].([]byte), &params))
					require.Equal(t, map[string]int64{"previous_revision": s.inst.CapabilityDesiredRevision, "revision": pending.CapabilityDesiredRevision}, params)
					writes++
					if s.auditErr != nil {
						err := s.auditErr
						s.auditErr = nil
						return pgconn.CommandTag{}, err
					}
				}
				return pgconn.NewCommandTag("INSERT 1"), nil
			default:
				return pgconn.CommandTag{}, errors.New("unexpected capability write")
			}
		},
	}
	if err := fn(sqlc.New(db)); err != nil {
		return err
	}
	s.inst = pending
	s.writes += writes
	return nil
}

func newCapabilityRevisionTest(t *testing.T) (*CapabilityService, *capabilityRevisionStore) {
	t.Helper()
	db := &capabilityRevisionStore{t: t, inst: sqlc.AgentInstance{ID: "ins_first", TenantID: "tnt_first", ProjectID: "prj_first", PolicyGeneration: 1}}
	return NewCapabilityService(db, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil), db
}

func TestCapabilityDeliveryManagedRevisionStableOnRead(t *testing.T) {
	svc, db := newCapabilityRevisionTest(t)
	inst := db.inst
	first, err := svc.InstancePayloadWithReadiness(t.Context(), inst, true, domain.SecretDeliveryReadiness{})
	require.NoError(t, err)
	retry, err := svc.InstancePayloadWithReadiness(t.Context(), inst, true, domain.SecretDeliveryReadiness{})
	require.NoError(t, err)
	require.Positive(t, first.Revision)
	require.Equal(t, first.Revision, retry.Revision)
	require.Zero(t, db.inst.CapabilitySyncRevision)
	db.inst.CapabilitySyncRevision = first.Revision
	db.inst.PolicyGeneration++
	db.inst.T3MigrationConfigSeq++
	retry, err = svc.InstancePayloadWithReadiness(t.Context(), db.inst, true, domain.SecretDeliveryReadiness{})
	require.NoError(t, err)
	require.Equal(t, first.Revision, retry.Revision)
	require.Equal(t, 1, db.writes)
	require.Equal(t, int64(1), db.sequence)
}

func TestCapabilityDeliveryLegacyKeepsAllocating(t *testing.T) {
	svc, db := newCapabilityRevisionTest(t)
	db.inst.PolicyGeneration = 0
	svc.box = nil
	for i := int64(1); i <= 2; i++ {
		caps, err := svc.InstancePayloadWithReadiness(t.Context(), db.inst, true, domain.SecretDeliveryReadiness{})
		require.NoError(t, err)
		require.Equal(t, i, caps.Revision)
	}
	require.Zero(t, db.writes)
}

func TestCapabilityDeliveryRevisionRevocationAndRotation(t *testing.T) {
	svc, db := newCapabilityRevisionTest(t)
	db.secret = sqlc.Secret{ID: "sec_one", TenantID: db.inst.TenantID, Type: domain.SecretTypeEnv, Scope: domain.SecretScopeTenant, ValueVersion: 1}
	var err error
	db.secret.ValueEnc, err = svc.box.Seal([]byte("fixture"), secretPurpose(db.secret.TenantID, db.secret.ID))
	require.NoError(t, err)
	db.mcps = []sqlc.McpServer{{
		ID: "mcp_one", TenantID: db.inst.TenantID, Scope: "tenant", Status: domain.CapabilityActive,
		Name: "example", Kind: "stdio", SecretIds: []string{db.secret.ID}, ScanStatus: "low",
		Config: []byte(`{"stdio":{"command":"example","env":[{"name":"TOKEN","secret_id":"sec_one"}]}}`),
	}}
	ready := domain.SecretDeliveryReadiness{UserIsolation: true, SecretInjectionReady: true}
	read := func(want int64, enabled, hasSecret bool) {
		t.Helper()
		caps, err := svc.InstancePayloadWithReadiness(t.Context(), db.inst, true, ready)
		require.NoError(t, err)
		require.Equal(t, want, caps.Revision)
		if !enabled {
			require.Zero(t, len(caps.MCP))
			return
		}
		require.Equal(t, 1, len(caps.MCP))
		if hasSecret {
			require.Equal(t, 1, len(caps.MCP[0].Env))
		} else {
			require.Zero(t, len(caps.MCP[0].Env))
		}
	}
	read(1, true, true)
	db.secret.Description = "metadata only"
	read(1, true, true)
	db.secret.ValueVersion++
	read(2, true, true)
	old := db.inst
	ready.SecretInjectionReady = false
	read(3, true, false)
	ready.SecretInjectionReady = true
	_, err = svc.InstancePayloadWithReadiness(t.Context(), old, true, ready)
	require.ErrorIs(t, err, runtimeagent.ErrStaleCapabilities)
	read(4, true, true)
	db.secret.AllowedProjectIds = []string{"other"}
	read(5, true, false)
	db.overrides = []sqlc.InstanceCapability{{CapabilityType: domain.CapabilityMCP, CapabilityID: "mcp_one", Enabled: false}}
	read(6, false, false)
	db.overrides = nil
	read(7, true, false)
	db.mcps = nil
	read(8, false, false)
	read(8, false, false)
	require.Equal(t, 8, db.writes)
}

func TestCapabilityDeliveryPluginReferenceVersion(t *testing.T) {
	svc, db := newCapabilityRevisionTest(t)
	db.secret = sqlc.Secret{ID: "sec_one", TenantID: db.inst.TenantID, Type: domain.SecretTypeEnv, Scope: domain.SecretScopeTenant, ValueVersion: 1}
	var err error
	db.secret.ValueEnc, err = svc.box.Seal([]byte("fixture"), secretPurpose(db.secret.TenantID, db.secret.ID))
	require.NoError(t, err)
	db.plugins = []sqlc.AgentPlugin{{
		ID: "plugin_one", TenantID: db.inst.TenantID, Name: "example", Status: domain.CapabilityActive,
		CurrentVersionID: text("pkg_one"), SecretRefs: []byte(`[{"env_name":"TOKEN","secret_id":"sec_one"}]`),
	}}
	db.overrides = []sqlc.InstanceCapability{{CapabilityType: domain.CapabilityPlugin, CapabilityID: "plugin_one", Enabled: true}}
	ready := domain.SecretDeliveryReadiness{UserIsolation: true, SecretInjectionReady: true}
	for _, tc := range []struct {
		version, revision int64
		allowed           bool
	}{
		{1, 1, true}, {2, 2, true}, {2, 3, false}, {3, 3, false}, {3, 4, true},
	} {
		db.secret.ValueVersion = tc.version
		db.secret.AllowedProjectIds = []string{"other"}
		if tc.allowed {
			db.secret.AllowedProjectIds = []string{db.inst.ProjectID}
		}
		caps, err := svc.InstancePayloadWithReadiness(t.Context(), db.inst, true, ready)
		require.NoError(t, err)
		require.Equal(t, tc.revision, caps.Revision)
		require.Equal(t, tc.allowed, len(caps.Plugins) > 0)
	}
}

func TestCapabilityDeliveryGatewayRevision(t *testing.T) {
	svc, db := newCapabilityRevisionTest(t)
	cfg, err := json.Marshal(domain.MCPConfig{Remote: &domain.MCPRemote{
		DeliveryMode: domain.MCPDeliveryGateway, Transport: "streamable_http", URL: "https://example.test/mcp",
	}})
	require.NoError(t, err)
	db.mcps = []sqlc.McpServer{{
		ID: "mcp_one", TenantID: db.inst.TenantID, Scope: "tenant", Status: domain.CapabilityActive,
		Name: "example", Kind: "remote", Config: cfg, ConfigVersion: 1,
	}}
	for _, tc := range []struct {
		supported bool
		version   int32
		revision  int64
	}{
		{true, 1, 1}, {true, 1, 1}, {true, 2, 2}, {false, 2, 3}, {false, 2, 3}, {true, 2, 4},
	} {
		db.mcps[0].ConfigVersion = tc.version
		caps, err := svc.InstancePayloadWithReadiness(t.Context(), db.inst, tc.supported, domain.SecretDeliveryReadiness{})
		require.NoError(t, err)
		require.Equal(t, tc.revision, caps.Revision)
		require.Equal(t, tc.supported, len(caps.MCP) > 0)
		require.Equal(t, !tc.supported, len(caps.SkippedGatewayMCPs) > 0)
	}
}

func TestCapabilityDeliveryRevisionTransaction(t *testing.T) {
	for _, code := range []string{"40001", "40P01", "23505"} {
		t.Run(code, func(t *testing.T) {
			svc, db := newCapabilityRevisionTest(t)
			db.inst.CapabilitySyncRevision = 77
			db.mcps = []sqlc.McpServer{{
				ID: "mcp_one", TenantID: db.inst.TenantID, Scope: "tenant", Status: domain.CapabilityActive,
				Name: "example", Kind: "stdio", Config: []byte(`{"stdio":{"command":"example"}}`), ScanStatus: "low",
			}}
			db.auditErr = &pgconn.PgError{Code: code}
			caps, err := svc.InstancePayloadWithReadiness(t.Context(), db.inst, true, domain.SecretDeliveryReadiness{})
			if code == "23505" {
				require.Error(t, err)
				require.Nil(t, caps)
				require.Zero(t, db.inst.CapabilityDesiredRevision)
				require.Zero(t, db.writes)
				require.Equal(t, 1, db.attempts)
				return
			}
			require.NoError(t, err)
			require.Greater(t, caps.Revision, db.inst.CapabilitySyncRevision)
			require.Equal(t, 1, db.writes)
			require.Equal(t, 2, db.attempts)
			require.Len(t, caps.MCP, 1)
			require.Len(t, caps.PolicyMCPs, 1)
		})
	}
}

func TestCapabilityDeliveryRevisionStaleRequests(t *testing.T) {
	svc, db := newCapabilityRevisionTest(t)
	for _, change := range []func(*sqlc.AgentInstance){
		func(i *sqlc.AgentInstance) { i.TenantID = "other" },
		func(i *sqlc.AgentInstance) { i.ID = "other" },
		func(i *sqlc.AgentInstance) { i.ProjectID = "other" },
		func(i *sqlc.AgentInstance) { i.OwnerID = "other" },
		func(i *sqlc.AgentInstance) { i.RuntimeRunOpID = pgtype.Text{Valid: true, String: "other"} },
		func(i *sqlc.AgentInstance) { i.PolicyGeneration++ },
		func(i *sqlc.AgentInstance) { i.T3MigrationConfigSeq++ },
	} {
		stale := db.inst
		change(&stale)
		caps, err := svc.InstancePayloadWithReadiness(t.Context(), stale, true, domain.SecretDeliveryReadiness{})
		require.Error(t, err)
		require.Nil(t, caps)
	}
	require.Zero(t, db.sequence)
	db.rejectWrite = true
	caps, err := svc.InstancePayloadWithReadiness(t.Context(), db.inst, true, domain.SecretDeliveryReadiness{})
	require.ErrorIs(t, err, runtimeagent.ErrStaleCapabilities)
	require.Nil(t, caps)
	require.Zero(t, db.writes)
}

func TestCapabilityDeliveryDesiredDigest(t *testing.T) {
	svc, db := newCapabilityRevisionTest(t)
	d := delivery{s: svc, inst: db.inst, pluginSecretRefs: map[string]map[string]string{"plugin": {"TOKEN": "sec_one@1"}}}
	caps := runtimeagent.Capabilities{
		Skills:  []capsync.Skill{{Zip: []byte("skill")}},
		Plugins: []runtimeagent.PluginPayload{{Plugin: capsync.Plugin{ID: "plugin", Zip: []byte("plugin")}, Env: map[string]string{"TOKEN": "fixture"}}},
	}
	original, err := d.desiredDigest(caps)
	require.NoError(t, err)
	caps.Revision = 10
	same, err := d.desiredDigest(caps)
	require.NoError(t, err)
	require.Equal(t, original, same)
	require.Equal(t, "skill", string(caps.Skills[0].Zip))
	require.Equal(t, "plugin", string(caps.Plugins[0].Zip))
	for name, change := range map[string]func(*delivery, *runtimeagent.Capabilities){
		"tenant":              func(d *delivery, _ *runtimeagent.Capabilities) { d.inst.TenantID = "other" },
		"instance":            func(d *delivery, _ *runtimeagent.Capabilities) { d.inst.ID = "other" },
		"managed only":        func(_ *delivery, c *runtimeagent.Capabilities) { c.ManagedOnly = true },
		"gateway unavailable": func(_ *delivery, c *runtimeagent.Capabilities) { c.SkippedGatewayMCPs = []string{"example"} },
		"plugin version": func(d *delivery, _ *runtimeagent.Capabilities) {
			d.pluginSecretRefs = map[string]map[string]string{"plugin": {"TOKEN": "sec_one@2"}}
		},
		"plugin bytes": func(_ *delivery, c *runtimeagent.Capabilities) {
			c.Plugins = []runtimeagent.PluginPayload{{Plugin: capsync.Plugin{ID: "plugin", Zip: []byte("changed")}, Env: map[string]string{"TOKEN": "fixture"}}}
		},
		"instruction": func(_ *delivery, c *runtimeagent.Capabilities) {
			c.Instructions = []capsync.Instruction{{Content: "changed"}}
		},
		"subagent": func(_ *delivery, c *runtimeagent.Capabilities) { c.Subagents = []capsync.Subagent{{Prompt: "changed"}} },
	} {
		t.Run(name, func(t *testing.T) {
			candidate, payload := d, caps
			change(&candidate, &payload)
			got, err := candidate.desiredDigest(payload)
			require.NoError(t, err)
			require.NotEqual(t, original, got)
		})
	}
	svc.box = nil
	_, err = d.desiredDigest(caps)
	require.ErrorIs(t, err, secret.ErrNotConfigured)
	_, err = d.desiredDigest(runtimeagent.Capabilities{})
	require.NoError(t, err)
}

type capabilitySecretErrorDB struct {
	sqlc.DBTX
	err error
}

func (db capabilitySecretErrorDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return capabilitySecretErrorRow{err: db.err}
}

type capabilitySecretErrorRow struct {
	err error
}

func (r capabilitySecretErrorRow) Scan(...any) error { return r.err }

func TestCapabilityDeliveryValuesSecretLookupErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		skip bool
	}{
		{name: "deleted secret", err: pgx.ErrNoRows, skip: true},
		{name: "wrapped deleted secret", err: fmt.Errorf("lookup: %w", pgx.ErrNoRows), skip: true},
		{name: "database failure", err: errors.New("database unavailable")},
		{name: "canceled request", err: context.Canceled},
		{name: "expired request", err: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := delivery{
				q: sqlc.New(capabilitySecretErrorDB{err: tt.err}),
				inst: sqlc.AgentInstance{
					TenantID: "tnt_test", ProjectID: "prj_test",
				},
				readiness: domain.SecretDeliveryReadiness{
					UserIsolation:        true,
					SecretInjectionReady: true,
				},
			}
			values, err := d.values(t.Context(), []domain.MCPValue{
				{Name: "API_TOKEN", SecretID: "sec_test"},
			})
			if tt.skip {
				require.NoError(t, err)
				require.Empty(t, values)
				require.Equal(t, []string{"sec_test"}, d.skipped)
				return
			}
			require.ErrorIs(t, err, tt.err)
			require.Nil(t, values)
			require.Empty(t, d.skipped)
		})
	}
}

func TestCapabilityDeliveryDirectMCPSecretsFailClosedOnReadiness(t *testing.T) {
	cases := []struct {
		name      string
		readiness domain.SecretDeliveryReadiness
		wantQuery bool
	}{
		{name: "both_false", readiness: domain.SecretDeliveryReadiness{}},
		{name: "isolation_only", readiness: domain.SecretDeliveryReadiness{UserIsolation: true}},
		{name: "secret_injection_only", readiness: domain.SecretDeliveryReadiness{SecretInjectionReady: true}},
		{name: "ephemeral_only", readiness: domain.SecretDeliveryReadiness{UserIsolation: true, T3EphemeralReady: true, RuntimeIdentityReady: true}},
		{name: "both_true_allows_lookup", readiness: domain.SecretDeliveryReadiness{UserIsolation: true, SecretInjectionReady: true}, wantQuery: true},
	}
	sentinelErr := errors.New("db-queried-for-secret")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := delivery{
				q: sqlc.New(capabilitySecretErrorDB{err: sentinelErr}),
				inst: sqlc.AgentInstance{
					TenantID: "tnt_test", ProjectID: "prj_test",
				},
				readiness: tc.readiness,
			}
			values, err := d.values(t.Context(), []domain.MCPValue{
				{Name: "PLAIN", Value: "plain-val"},
				{Name: "TOKEN", SecretID: "sec_direct_mcp"},
			})
			if tc.wantQuery {
				require.ErrorIs(t, err, sentinelErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{"sec_direct_mcp"}, d.skipped)
			require.Len(t, values, 1)
			require.Equal(t, "PLAIN", values[0].Name)
			require.Equal(t, "plain-val", values[0].Value)
		})
	}
}

func TestSelectWinningSkillsPriorityAndDeterminism(t *testing.T) {
	items := []InstanceCapability{
		{Type: domain.CapabilitySkill, ID: "skl_tenant_a", Name: "Code-Review", Source: "tenant", Mode: domain.ModeDefault, Enabled: true},
		{Type: domain.CapabilitySkill, ID: "skl_proj_b", Name: "code-review", Source: "project", Mode: domain.ModeOptional, Enabled: false},
		{Type: domain.CapabilitySkill, ID: "skl_tie_z", Name: "Deploy", Source: "tenant", Mode: domain.ModeDefault, Enabled: true},
		{Type: domain.CapabilitySkill, ID: "skl_tie_a", Name: "deploy", Source: "tenant", Mode: domain.ModeOptional, MemberSet: true, Enabled: true},
		{Type: domain.CapabilitySkill, ID: "skl_disabled", Name: "DisabledSkill", Source: "tenant", Mode: domain.ModeDisabled, Enabled: false},
		{Type: domain.CapabilityMCP, ID: "mcp_1", Name: "code-review", Source: "project", Mode: domain.ModeDefault, Enabled: true},
	}

	got := selectWinningSkills(items)
	require.Len(t, got, 2)

	require.Equal(t, "skl_proj_b", got[0].ID)
	require.Equal(t, "code-review", got[0].Name)
	require.Equal(t, domain.ModeOptional, got[0].Mode)
	require.False(t, got[0].Enabled)

	require.Equal(t, "skl_tie_a", got[1].ID)
	require.Equal(t, "deploy", got[1].Name)
	require.Equal(t, domain.ModeOptional, got[1].Mode)
	require.True(t, got[1].MemberSet)
	require.True(t, got[1].Enabled)
}

func TestWinningCapabilityIDsDeduplicatesMCPAndSubagents(t *testing.T) {
	items := []InstanceCapability{
		{Type: domain.CapabilityMCP, ID: "mcp_tenant", Name: "search", Source: "tenant"},
		{Type: domain.CapabilityMCP, ID: "mcp_project_z", Name: "Search", Source: "project"},
		{Type: domain.CapabilityMCP, ID: "mcp_project_a", Name: "SEARCH", Source: "project"},
		{Type: domain.CapabilitySubagent, ID: "agent_z", Name: "reviewer", Source: "tenant"},
		{Type: domain.CapabilitySubagent, ID: "agent_a", Name: "Reviewer", Source: "tenant"},
	}
	mcp := winningCapabilityIDs(items, domain.CapabilityMCP)
	if got := mcp["search"]; got != "mcp_project_a" {
		t.Fatalf("project MCP winner: %q", got)
	}
	subagents := winningCapabilityIDs(items, domain.CapabilitySubagent)
	if got := subagents["reviewer"]; got != "agent_a" {
		t.Fatalf("stable subagent winner: %q", got)
	}
}
