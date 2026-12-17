//go:build integration

package test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func testSecretBox(t *testing.T, masterKeyB64 string) *secret.Box {
	t.Helper()
	if strings.TrimSpace(masterKeyB64) == "" {
		masterKeyB64 = gatewayMasterKey
	}
	key, err := secret.ParseMasterKey(masterKeyB64)
	if err != nil {
		t.Fatalf("parse test master key: %v", err)
	}
	box, err := secret.New(key)
	if err != nil {
		t.Fatalf("new test secret box: %v", err)
	}
	return box
}

func resealSecretForTestTx(ctx context.Context, tx pgx.Tx, box *secret.Box, tenantID, secretID, newBound string) error {
	if secretID == "" || newBound == "" {
		return nil
	}
	var (
		enc      []byte
		oldBound string
		aadVer   int16
	)
	if err := tx.QueryRow(ctx,
		`SELECT value_enc, bound_destination, aad_version FROM secrets WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
		tenantID, secretID,
	).Scan(&enc, &oldBound, &aadVer); err != nil {
		return err
	}
	purpose := "secret:" + tenantID + ":" + secretID
	if aadVer == 1 {
		purpose += ":dest:" + oldBound
	}
	plain, err := box.Open(enc, purpose)
	if err != nil {
		return err
	}
	defer clear(plain)
	newEnc, err := box.Seal(plain, "secret:"+tenantID+":"+secretID+":dest:"+newBound)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx,
		`UPDATE secrets SET value_enc = $3, bound_destination = $4, aad_version = 1 WHERE tenant_id = $1 AND id = $2`,
		tenantID, secretID, newEnc, newBound,
	)
	return err
}

// syncGatewayProviderSecretBindingsForTest re-seals provider secrets to match URLs rewritten
// directly via SQL in integration tests (e.g. pointing placeholder public URLs at httptest.Server).
// Under D-150, raw SQL URL repointing without re-sealing is intentionally rejected at runtime.
func syncGatewayProviderSecretBindingsForTest(t *testing.T, tenantID, providerID string) {
	t.Helper()
	box := testSecretBox(t, gatewayMasterKey)
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		p, err := q.GetModelGatewayProvider(ctx, sqlc.GetModelGatewayProviderParams{TenantID: tenantID, ID: providerID})
		if err != nil {
			return err
		}
		if p.ProviderKind == domain.GatewayKindExternal {
			if p.InferenceSecretID.Valid && p.InferenceBaseUrl != "" {
				if k, ok := domain.CredentialDestinationKey(p.InferenceBaseUrl); ok {
					if err := resealSecretForTestTx(ctx, tx, box, tenantID, p.InferenceSecretID.String, k); err != nil {
						return err
					}
				}
			}
			if p.ManagementSecretID.Valid && p.ManagementBaseUrl != "" {
				if k, ok := domain.CredentialDestinationKey(p.ManagementBaseUrl); ok {
					if err := resealSecretForTestTx(ctx, tx, box, tenantID, p.ManagementSecretID.String, k); err != nil {
						return err
					}
				}
			}
			return nil
		}
		cfg, _ := domain.ParseUpstreamCloudConfig(p.UpstreamConfig)
		keys, ok := domain.NativeProviderDestinationKeys(domain.SavedProviderURLSet{
			UpstreamProvider: p.UpstreamProvider,
			UpstreamBaseURL:  p.UpstreamBaseUrl,
			ChatBaseURL:      p.ChatBaseUrl,
			ResponsesBaseURL: p.ResponsesBaseUrl,
			AnthropicBaseURL: p.AnthropicBaseUrl,
			GeminiBaseURL:    p.GeminiBaseUrl,
			ModelsURL:        p.ModelsUrl,
		}, cfg)
		if !ok {
			return nil
		}
		bound := domain.SerializeBoundDestinations(keys)
		rows, err := tx.Query(ctx,
			`SELECT secret_id FROM model_gateway_accounts WHERE tenant_id = $1 AND provider_id = $2 AND secret_id IS NOT NULL`,
			tenantID, providerID,
		)
		if err != nil {
			return err
		}
		var secretIDs []string
		for rows.Next() {
			var sid string
			if err := rows.Scan(&sid); err != nil {
				rows.Close()
				return err
			}
			secretIDs = append(secretIDs, sid)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, sid := range secretIDs {
			if err := resealSecretForTestTx(ctx, tx, box, tenantID, sid, bound); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("syncGatewayProviderSecretBindingsForTest(%s): %v", providerID, err)
	}
}

// syncLegacyProviderSecretBindingForTest re-seals a legacy model_provider secret after a raw SQL
// base_url rewrite in integration tests so runtime egress/substitution tests reach their intended layer.
func syncLegacyProviderSecretBindingForTest(t *testing.T, tenantID, providerID string) {
	t.Helper()
	box := testSecretBox(t, gatewayMasterKey)
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		p, err := q.GetModelProvider(ctx, sqlc.GetModelProviderParams{TenantID: tenantID, ID: providerID})
		if err != nil {
			return err
		}
		if !p.SecretID.Valid {
			return nil
		}
		raw := domain.LegacyModelProviderEffectiveURL(p.Type, p.BaseUrl)
		k, ok := domain.CredentialDestinationKey(raw)
		if !ok {
			return nil
		}
		return resealSecretForTestTx(ctx, tx, box, tenantID, p.SecretID.String, k)
	}); err != nil {
		t.Fatalf("syncLegacyProviderSecretBindingForTest(%s): %v", providerID, err)
	}
}
