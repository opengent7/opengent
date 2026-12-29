package service

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeProviderDeliveryStore struct {
	db *fakeProviderDeliveryDB
}

func (s *fakeProviderDeliveryStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *fakeProviderDeliveryStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeProviderDeliveryStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeProviderDeliveryStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

type fakeProviderDeliveryDB struct {
	providerRow     sqlc.ListModelProvidersWithKeysRow
	policyJSON      []byte
	instanceSecrets []sqlc.Secret
	projectRole     string
}

func (db *fakeProviderDeliveryDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("INSERT 1"), nil
}

func (db *fakeProviderDeliveryDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "model_providers"):
		return &fakeModelProviderRows{rows: []sqlc.ListModelProvidersWithKeysRow{db.providerRow}}, nil
	case strings.Contains(query, "-- name: ListInstanceSecretBindings "):
		return newPR9StructRows(db.instanceSecrets), nil
	default:
		return &secretEmptyRows{}, nil
	}
}

func (db *fakeProviderDeliveryDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "security_policy"):
		return secretSingleRow{vals: []any{db.policyJSON}}
	case strings.Contains(query, "provider_policy"):
		return secretSingleRow{vals: []any{[]byte(`{}`)}}
	case strings.Contains(query, "-- name: GetPlatformSettings "):
		return pr9StructRow[sqlc.PlatformSetting]{item: sqlc.PlatformSetting{SecretEnv: []byte(`{}`)}}
	case strings.Contains(query, "-- name: GetProjectMemberRole "):
		if db.projectRole == "" {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return secretSingleRow{vals: []any{db.projectRole}}
	case strings.Contains(query, "SELECT EXISTS"):
		return secretSingleRow{vals: []any{false}}
	case strings.Contains(query, "INSERT INTO audit_logs"):
		return secretSingleRow{vals: []any{int64(1)}}
	default:
		return secretSingleRow{err: pgx.ErrNoRows}
	}
}

type fakeModelProviderRows struct {
	pgx.Rows
	rows []sqlc.ListModelProvidersWithKeysRow
	idx  int
}

func (r *fakeModelProviderRows) Close()                                       {}
func (r *fakeModelProviderRows) Err() error                                   { return nil }
func (r *fakeModelProviderRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (r *fakeModelProviderRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeModelProviderRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeModelProviderRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	vals := []any{
		row.ID, row.TenantID, row.Type, row.Name, row.BaseUrl, row.ApiKeyEnc, row.ApiKeyLast4,
		row.Models, row.CreatedBy, row.CreatedAt, row.UpdatedAt, row.SecretID,
		row.AllowedProjectIds, row.CredentialMode, row.LastTestOk, row.LastTestErrorClass,
		row.LastTestLatencyMs, row.LastTestAutomatic, row.LastTestedAt,
		row.KeyEnc, row.KeyAllowedProjectIds, row.KeyBoundDestination, row.KeyAadVersion,
	}
	for i := range dest {
		if i < len(vals) {
			switch d := dest[i].(type) {
			case *pgtype.Text:
				if v, ok := vals[i].(pgtype.Text); ok {
					*d = v
				}
			default:
				assignScanValue(dest[i], vals[i])
			}
		}
	}
	return nil
}

func (r *fakeModelProviderRows) Values() ([]any, error) { return nil, nil }
func (r *fakeModelProviderRows) RawValues() [][]byte    { return nil }
func (r *fakeModelProviderRows) Conn() *pgx.Conn        { return nil }

func TestModelProviderDirectKeysAndT3SecretStoreKeyFailClosedOnReadiness(t *testing.T) {
	box, err := secret.New(bytes.Repeat([]byte{0x55}, 32))
	require.NoError(t, err)
	encKey, err := box.Seal([]byte("sk-direct-provider-secret"), secretPurpose("tnt_1", "sec_mp_1"))
	require.NoError(t, err)

	row := sqlc.ListModelProvidersWithKeysRow{
		ID:             "mdp_direct_1",
		TenantID:       "tnt_1",
		Type:           "openai",
		Name:           "direct-openai",
		BaseUrl:        "https://api.openai.com/v1",
		Models:         []byte(`[{"slug":"gpt-5"}]`),
		CredentialMode: domain.CredentialDirect,
		SecretID:       pgtype.Text{String: "sec_mp_1", Valid: true},
		KeyEnc:         encKey,
	}
	clk := clocktest.New(time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC))
	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1"}
	policyJSON := []byte(`{"instance_model_gateway":false,"allow_direct_model_keys":true}`)

	cases := []struct {
		name           string
		opts           lifecycle.ConfigOptions
		wantDirectKey  bool
		wantT3StoreKey bool
	}{
		{
			name: "all_readiness_false_blocks_both",
			opts: lifecycle.ConfigOptions{},
		},
		{
			name: "user_isolation_without_secret_injection_blocks_direct_and_t3_key",
			opts: lifecycle.ConfigOptions{UserIsolation: true},
		},
		{
			name:          "secret_injection_allows_direct_key_only",
			opts:          lifecycle.ConfigOptions{UserIsolation: true, SecretInjectionReady: true},
			wantDirectKey: true,
		},
		{
			name:           "t3_ephemeral_allows_t3_secret_store_key_only",
			opts:           lifecycle.ConfigOptions{UserIsolation: true, T3EphemeralReady: true},
			wantT3StoreKey: true,
		},
		{
			name: "t3_ephemeral_without_user_isolation_blocks_t3_key",
			opts: lifecycle.ConfigOptions{T3EphemeralReady: true},
		},
		{
			name:           "all_ready_allows_both",
			opts:           lifecycle.ConfigOptions{UserIsolation: true, SecretInjectionReady: true, T3EphemeralReady: true},
			wantDirectKey:  true,
			wantT3StoreKey: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := row
			if !tc.wantDirectKey {
				r.KeyEnc = []byte("invalid-ciphertext")
			}
			db := &fakeProviderDeliveryDB{providerRow: r, policyJSON: policyJSON}
			svc := NewModelProviderService(&fakeProviderDeliveryStore{db: db}, audit.NewRecorder(clk), box)

			cfg, err := svc.InstanceConfig(context.Background(), inst, tc.opts)
			require.NoError(t, err)
			if tc.wantDirectKey {
				require.Len(t, cfg.ModelProviders, 1)
				require.Equal(t, "sk-direct-provider-secret", cfg.ModelProviders[0].APIKey)
			} else {
				require.Empty(t, cfg.ModelProviders, "direct provider key must not be decrypted or delivered when gated off")
			}
			if tc.wantT3StoreKey {
				require.NotEmpty(t, cfg.T3SecretStoreKey)
			} else {
				require.Empty(t, cfg.T3SecretStoreKey, "T3SecretStoreKey must not be derived when T3EphemeralReady or UserIsolation is false")
			}
		})
	}

	t.Run("direct_ready_attempts_decryption", func(t *testing.T) {
		r := row
		r.KeyEnc = []byte("invalid-ciphertext")
		db := &fakeProviderDeliveryDB{providerRow: r, policyJSON: policyJSON}
		svc := NewModelProviderService(&fakeProviderDeliveryStore{db: db}, audit.NewRecorder(clk), box)
		_, err := svc.InstanceConfig(context.Background(), inst, lifecycle.ConfigOptions{UserIsolation: true, SecretInjectionReady: true})
		require.Error(t, err)
		require.False(t, errors.Is(err, pgx.ErrNoRows))
	})

	t.Run("legacy_substitute_fallback_to_direct_preserves_member_key_override", func(t *testing.T) {
		encMemberKey, err := box.Seal([]byte("sk-member-override"), secretPurpose("tnt_1", "sec_member_oai"))
		require.NoError(t, err)
		instWithOwner := sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: "usr_1"}
		memberSecret := sqlc.Secret{
			ID:        "sec_member_oai",
			TenantID:  "tnt_1",
			Scope:     domain.SecretScopeUser,
			OwnerID:   "usr_1",
			Type:      domain.SecretTypeEnv,
			Name:      "member-oai",
			EnvName:   "OPENAI_API_KEY",
			FileName:  "member-oai",
			ValueEnc:  encMemberKey,
			CreatedBy: pgtype.Text{String: "usr_1", Valid: true},
		}

		subRow := row
		subRow.CredentialMode = domain.CredentialSubstitute

		dbDirectFallback := &fakeProviderDeliveryDB{
			providerRow:     subRow,
			policyJSON:      policyJSON,
			instanceSecrets: []sqlc.Secret{memberSecret},
			projectRole:     "member",
		}
		svcDirectFallback := NewModelProviderService(&fakeProviderDeliveryStore{db: dbDirectFallback}, audit.NewRecorder(clk), box)
		cfgDirect, err := svcDirectFallback.InstanceConfig(context.Background(), instWithOwner, lifecycle.ConfigOptions{
			Substitute:           false,
			UserIsolation:        true,
			SecretInjectionReady: true,
		})
		require.NoError(t, err)
		require.Empty(t, cfgDirect.ManagedModelTypes, "DeliverDirect fallback must not mark type as managed")
		require.Len(t, cfgDirect.ModelProviders, 1)
		require.False(t, cfgDirect.ModelProviders[0].Substitute)
		require.Len(t, cfgDirect.Secrets, 1)
		require.Equal(t, "OPENAI_API_KEY", cfgDirect.Secrets[0].EnvName)
		exDirect, err := runtimeagent.Expand(cfgDirect)
		require.NoError(t, err)
		require.Equal(t, "sk-member-override", exDirect.Env["OPENAI_API_KEY"], "direct fallback must preserve member key override")

		dbSub := &fakeProviderDeliveryDB{
			providerRow:     subRow,
			policyJSON:      policyJSON,
			instanceSecrets: []sqlc.Secret{memberSecret},
			projectRole:     "member",
		}
		svcSub := NewModelProviderService(&fakeProviderDeliveryStore{db: dbSub}, audit.NewRecorder(clk), box)
		cfgSub, err := svcSub.InstanceConfig(context.Background(), instWithOwner, lifecycle.ConfigOptions{
			Substitute:           true,
			UserIsolation:        true,
			SecretInjectionReady: true,
		})
		require.NoError(t, err)
		require.Equal(t, []string{"openai"}, cfgSub.ManagedModelTypes)
		require.Len(t, cfgSub.ModelProviders, 1)
		require.True(t, cfgSub.ModelProviders[0].Substitute)
		require.Len(t, cfgSub.Secrets, 1)
		require.Empty(t, cfgSub.Secrets[0].EnvName, "DeliverSubstitute must withhold member OPENAI_API_KEY")
		cfgSub.Secrets[0].EnvName = "OPENAI_API_KEY"
		exSub, err := runtimeagent.Expand(cfgSub)
		require.NoError(t, err)
		require.NotEqual(t, "sk-member-override", exSub.Env["OPENAI_API_KEY"], "DeliverSubstitute must protect OPENAI_API_KEY in Expand")
	})
}
