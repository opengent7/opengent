package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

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
