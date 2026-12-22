package service

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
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
