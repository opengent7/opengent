package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func d150TestBox(t *testing.T) *secret.Box {
	t.Helper()
	box, err := secret.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func scanProviderRow(p sqlc.ModelGatewayProvider, dest ...any) error {
	*dest[0].(*string) = p.ID
	*dest[1].(*string) = p.TenantID
	*dest[2].(*string) = p.PluginKey
	*dest[3].(*string) = p.PluginVersion
	*dest[4].(*string) = p.ProviderKind
	*dest[5].(*string) = p.Name
	*dest[6].(*string) = p.UpstreamProvider
	*dest[7].(*string) = p.UpstreamBaseUrl
	*dest[8].(*string) = p.BackendVersion
	*dest[9].(*string) = p.InferenceBaseUrl
	*dest[10].(*pgtype.Text) = p.InferenceSecretID
	*dest[11].(*string) = p.ManagementBaseUrl
	*dest[12].(*pgtype.Text) = p.ManagementSecretID
	*dest[13].(*string) = p.ExternalScopeRef
	*dest[14].(*string) = p.Status
	*dest[15].(*[]string) = p.AllowedProjectIds
	*dest[16].(*pgtype.Text) = p.CreatedBy
	*dest[17].(*pgtype.Timestamptz) = p.CreatedAt
	*dest[18].(*pgtype.Timestamptz) = p.UpdatedAt
	*dest[19].(*string) = p.Conversion
	*dest[20].(*string) = p.ModelSync
	*dest[21].(*bool) = p.AutoDisableMissing
	*dest[22].(*pgtype.Timestamptz) = p.LastSyncedAt
	*dest[23].(*string) = p.LastSyncResult
	*dest[24].(*[]byte) = p.LastSyncModels
	*dest[25].(*pgtype.Timestamptz) = p.LastSyncModelsAt
	*dest[26].(*bool) = p.LastSyncTruncated
	*dest[27].(*bool) = p.DisableOnEmptyList
	*dest[28].(*bool) = p.NotifyEmail
	*dest[29].(*string) = p.EffortRounding
	*dest[30].(*string) = p.ManagementScope
	*dest[31].(*string) = p.ManagementIdentity
	*dest[32].(*pgtype.Timestamptz) = p.ManagementCheckedAt
	*dest[33].(*string) = p.ManagementResult
	*dest[34].(*pgtype.Text) = p.DedicatedAttestedBy
	*dest[35].(*pgtype.Timestamptz) = p.DedicatedAttestedAt
	*dest[36].(*string) = p.ManagementBackendKey
	*dest[37].(*pgtype.Text) = p.InferenceHostKey
	*dest[38].(*pgtype.Text) = p.ManagementHostKey
	*dest[39].(*[]string) = p.ManagementGrants
	*dest[40].(*bool) = p.ReconcileQuotaPerUnit
	*dest[41].(*string) = p.ReconcileScope
	*dest[42].(*bool) = p.RotationDeleteOriginalKey
	*dest[43].(*bool) = p.SingleUpstreamAccount
	*dest[44].(*pgtype.Timestamptz) = p.BackendCostsSyncedAt
	*dest[45].(*string) = p.BaseApi
	*dest[46].(*string) = p.ChatBaseUrl
	*dest[47].(*string) = p.ResponsesBaseUrl
	*dest[48].(*string) = p.AnthropicBaseUrl
	*dest[49].(*string) = p.ModelsUrl
	*dest[50].(*string) = p.AuthHeader
	*dest[51].(*bool) = p.FetchModels
	*dest[52].(*pgtype.Numeric) = p.PriceRate
	*dest[53].(*bool) = p.CountFree
	*dest[54].(*[]byte) = p.UpstreamConfig
	*dest[55].(*string) = p.GeminiBaseUrl
	*dest[56].(*bool) = p.UseFirst
	*dest[57].(*bool) = p.NoStandIn
	*dest[58].(*pgtype.Timestamptz) = p.BackendCostsAttemptedAt
	*dest[59].(*pgtype.Timestamptz) = p.BackendCostsNextAttemptAt
	*dest[60].(*int32) = p.BackendCostsConsecutiveFailures
	return nil
}

func scanSecretRow(s sqlc.Secret, dest ...any) error {
	*dest[0].(*string) = s.ID
	*dest[1].(*string) = s.TenantID
	*dest[2].(*string) = s.Scope
	*dest[3].(*string) = s.ProjectID
	*dest[4].(*string) = s.OwnerID
	*dest[5].(*string) = s.Name
	*dest[6].(*string) = s.Type
	*dest[7].(*string) = s.EnvName
	*dest[8].(*string) = s.FileName
	*dest[9].(*string) = s.Description
	*dest[10].(*[]byte) = s.ValueEnc
	*dest[11].(*string) = s.Last4
	*dest[12].(*[]string) = s.AllowedProjectIds
	*dest[13].(*pgtype.Text) = s.CreatedBy
	*dest[14].(*pgtype.Timestamptz) = s.CreatedAt
	*dest[15].(*pgtype.Timestamptz) = s.UpdatedAt
	*dest[16].(*string) = s.Purpose
	*dest[17].(*int64) = s.ValueVersion
	*dest[18].(*pgtype.Text) = s.ProjectRefID
	*dest[19].(*string) = s.BoundDestination
	*dest[20].(*int16) = s.AadVersion
	return nil
}

func scanLegacyProviderRow(p sqlc.ModelProvider, dest ...any) error {
	*dest[0].(*string) = p.ID
	*dest[1].(*string) = p.TenantID
	*dest[2].(*string) = p.Type
	*dest[3].(*string) = p.Name
	*dest[4].(*string) = p.BaseUrl
	*dest[5].(*[]byte) = p.ApiKeyEnc
	*dest[6].(*string) = p.ApiKeyLast4
	*dest[7].(*[]byte) = p.Models
	*dest[8].(*pgtype.Text) = p.CreatedBy
	*dest[9].(*pgtype.Timestamptz) = p.CreatedAt
	*dest[10].(*pgtype.Timestamptz) = p.UpdatedAt
	*dest[11].(*pgtype.Text) = p.SecretID
	*dest[12].(*[]string) = p.AllowedProjectIds
	*dest[13].(*string) = p.CredentialMode
	*dest[14].(*pgtype.Bool) = p.LastTestOk
	*dest[15].(*string) = p.LastTestErrorClass
	*dest[16].(*int64) = p.LastTestLatencyMs
	*dest[17].(*bool) = p.LastTestAutomatic
	*dest[18].(*pgtype.Timestamptz) = p.LastTestedAt
	return nil
}

type d150Rows struct {
	pgx.Rows
	idx  int
	rows [][]any
}

func (r *d150Rows) Close()                                       {}
func (r *d150Rows) Err() error                                   { return nil }
func (r *d150Rows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *d150Rows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *d150Rows) RawValues() [][]byte                          { return nil }
func (r *d150Rows) Conn() *pgx.Conn                              { return nil }
func (r *d150Rows) Values() ([]any, error)                       { return nil, nil }
func (r *d150Rows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *d150Rows) Scan(dest ...any) error {
	cur := r.rows[r.idx-1]
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = cur[i].(string)
		case *pgtype.Text:
			*d = cur[i].(pgtype.Text)
		case *bool:
			*d = cur[i].(bool)
		case *int16:
			*d = cur[i].(int16)
		default:
			panic("unsupported scan type in d150Rows")
		}
	}
	return nil
}

func TestD150EnvelopeAADVersionAndTamperDetection(t *testing.T) {
	box := d150TestBox(t)

	// aad_version=1 binds ciphertext cryptographically to bound_destination.
	enc, aadVer, err := sealSecretForDestination(box, "tnt_1", "sec_1", "sk-live-secret", "https://api.openai.com")
	if err != nil {
		t.Fatalf("sealSecretForDestination: %v", err)
	}
	if aadVer != 1 {
		t.Fatalf("aadVersion = %d, want 1", aadVer)
	}
	plain, err := openSecretValue(box, "tnt_1", "sec_1", enc, "https://api.openai.com", 1)
	if err != nil || string(plain) != "sk-live-secret" {
		t.Fatalf("openSecretValue matching dest = (%q, %v), want sk-live-secret", string(plain), err)
	}
	if _, err := openSecretValue(box, "tnt_1", "sec_1", enc, "https://attacker.example", 1); err == nil {
		t.Fatal("openSecretValue with tampered bound_destination must fail AEAD verification")
	}
	if _, err := openSecretValue(box, "tnt_1", "sec_1", enc, "https://api.openai.com", 0); err == nil {
		t.Fatal("openSecretValue opening aad_version=1 ciphertext as aad_version=0 must fail")
	}
	if _, err := openSecretValue(box, "tnt_1", "sec_1", enc, "", 1); err == nil {
		t.Fatal("openSecretValue with aad_version=1 and empty bound_destination must fail closed")
	}

	// Legacy aad_version=0 ciphertext remains decryptable.
	legacyEnc, err := sealSecret(box, "tnt_1", "sec_legacy", "sk-legacy-secret")
	if err != nil {
		t.Fatal(err)
	}
	legacyPlain, err := openSecretValue(box, "tnt_1", "sec_legacy", legacyEnc, "https://api.openai.com", 0)
	if err != nil || string(legacyPlain) != "sk-legacy-secret" {
		t.Fatalf("legacy aad_version=0 open = (%q, %v), want sk-legacy-secret", string(legacyPlain), err)
	}
}

func TestD150TransientProbeSessionAndTokenParity(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	prov := sqlc.ModelGatewayProvider{
		ID:               "mgp_1",
		TenantID:         "tnt_1",
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		Name:             "Relay",
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		ChatBaseUrl:      "https://relay.example.com/v1",
		Status:           domain.GatewayStatusActive,
		FetchModels:      true,
		Conversion:       domain.GatewayConversionOpenGent,
		ModelSync:        domain.ModelSyncOff,
		EffortRounding:   domain.EffortRoundInherit,
		ManagementScope:  domain.GatewayManagementScopeNone,
	}
	db := mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetModelGatewayProvider "):
				return funcRow{scan: func(dest ...any) error { return scanProviderRow(prov, dest...) }}
			case strings.Contains(query, "-- name: GetTenantModelGatewayPluginState "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "mgpl_1"
					*dest[1].(*string) = domain.GatewayPluginOpenGent
					*dest[2].(*string) = domain.GatewayPluginAllowed
					*dest[3].(*string) = domain.GatewayPluginEnabled
					*dest[4].(*bool) = false
					*dest[5].(*pgtype.Text) = text(domain.GatewayPluginEnabled)
					return nil
				}}
			default:
				return errRow{err: pgx.ErrNoRows}
			}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: InsertAuditLog ") {
				return pgconn.NewCommandTag("INSERT 0 1"), nil
			}
			return pgconn.NewCommandTag("OK"), nil
		},
	}

	st := fullMockStore{q: sqlc.New(db)}
	prober := &fakeProbeClient{}
	svc := NewModelGatewayService(st, audit.NewRecorder(clk), d150TestBox(t)).
		WithModelSync(nil, clk, 0, nil).
		WithProbeClient(prober)

	sessionCtx := auth.WithIdentity(gatewayCtx(authz.TenantAdmin), auth.Identity{UserID: "usr_1", SessionID: "ses_1"})
	tokenCtx := auth.WithIdentity(gatewayCtx(authz.TenantAdmin), auth.Identity{UserID: "usr_1", TokenID: "tok_1"})

	// Both signed-in session and API token must get identical 409 CREDENTIAL_REBIND_REQUIRED on cross-host probe.
	for name, ctx := range map[string]context.Context{"session": sessionCtx, "token": tokenCtx} {
		_, err := svc.DetectProtocols(ctx, gateway.ProtocolDetectRequest{
			ProviderID:  "mgp_1",
			ChatBaseURL: "https://attacker.example/v1",
		})
		if errCode(err) != errs.CodeCredentialRebindRequired {
			t.Fatalf("%s cross-host DetectProtocols err = %v, want CREDENTIAL_REBIND_REQUIRED", name, err)
		}
		_, err = svc.FetchUpstreamModels(ctx, gateway.FetchModelsRequest{
			ProviderID: "mgp_1",
			ModelsURL:  "https://attacker.example/v1/models",
		})
		if errCode(err) != errs.CodeCredentialRebindRequired {
			t.Fatalf("%s cross-host FetchUpstreamModels err = %v, want CREDENTIAL_REBIND_REQUIRED", name, err)
		}
	}
	if prober.detectCalls != 0 || prober.fetchCalls != 0 {
		t.Fatalf("denied probes must never reach Gateway: detect=%d fetch=%d", prober.detectCalls, prober.fetchCalls)
	}

	// Same-origin /v1beta tweak with saved credentials succeeds for both session and token.
	if _, err := svc.DetectProtocols(sessionCtx, gateway.ProtocolDetectRequest{
		ProviderID:  "mgp_1",
		ChatBaseURL: "https://relay.example.com/v1beta",
	}); err != nil {
		t.Fatalf("same-origin /v1beta DetectProtocols failed: %v", err)
	}
	// Cross-host probe WITH transient api_key succeeds.
	if _, err := svc.FetchUpstreamModels(tokenCtx, gateway.FetchModelsRequest{
		ProviderID: "mgp_1",
		ModelsURL:  "https://new-relay.example/v1/models",
		APIKey:     "sk-transient-probe-1234",
	}); err != nil {
		t.Fatalf("cross-host FetchUpstreamModels with transient api_key failed: %v", err)
	}
}

func TestD150UpdateProviderNativeMultiAccountRebind(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	prov := sqlc.ModelGatewayProvider{
		ID:               "mgp_1",
		TenantID:         "tnt_1",
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		Name:             "Relay",
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		ChatBaseUrl:      "https://relay-a.example.com/v1",
		Status:           domain.GatewayStatusActive,
		FetchModels:      true,
		Conversion:       domain.GatewayConversionOpenGent,
		ModelSync:        domain.ModelSyncOff,
		EffortRounding:   domain.EffortRoundInherit,
		ManagementScope:  domain.GatewayManagementScopeNone,
	}
	// Both an active account AND a disabled account holding stored encrypted credentials!
	savedAccounts := [][]any{
		{"mga_active", text("sec_active"), "Active Key", domain.AccountAuthAPIKey, domain.AccountStatusActive},
		{"mga_disabled", text("sec_disabled"), "Disabled Key", domain.AccountAuthAPIKey, domain.AccountStatusDisabled},
	}

	var rotatedDest map[string]string
	var rotatedAAD map[string]int16
	var clearedAccounts []string
	var deletedSecrets []string

	makeSvc := func() *ModelGatewayService {
		rotatedDest = map[string]string{}
		rotatedAAD = map[string]int16{}
		clearedAccounts = nil
		deletedSecrets = nil
		db := mockQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetModelGatewayProviderForUpdate "):
					return funcRow{scan: func(dest ...any) error { return scanProviderRow(prov, dest...) }}
				case strings.Contains(query, "-- name: GetTenantModelGatewayPluginState "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "mgpl_1"
						*dest[1].(*string) = domain.GatewayPluginOpenGent
						*dest[2].(*string) = domain.GatewayPluginAllowed
						*dest[3].(*string) = domain.GatewayPluginEnabled
						*dest[4].(*bool) = false
						*dest[5].(*pgtype.Text) = text(domain.GatewayPluginEnabled)
						return nil
					}}
				case strings.Contains(query, "-- name: RotateModelGatewaySecret "):
					secID := args[5].(string)
					rotatedDest[secID] = args[2].(string)
					rotatedAAD[secID] = args[3].(int16)
					return funcRow{scan: func(dest ...any) error { return scanSecretRow(sqlc.Secret{ID: secID}, dest...) }}
				case strings.Contains(query, "-- name: UpdateModelGatewayProvider "):
					updated := prov
					updated.ChatBaseUrl = args[7].(string)
					return funcRow{scan: func(dest ...any) error { return scanProviderRow(updated, dest...) }}
				default:
					return errRow{err: pgx.ErrNoRows}
				}
			},
			query: func(query string, _ ...any) (pgx.Rows, error) {
				if strings.Contains(query, "-- name: ListModelGatewayAccountsForUpdate ") {
					return &d150Rows{rows: savedAccounts}, nil
				}
				return &d150Rows{}, nil
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: DeleteModelContinuationBindingsForProvider "):
					return pgconn.NewCommandTag("DELETE 0"), nil
				case strings.Contains(query, "-- name: ClearModelGatewayAccountCredential "):
					clearedAccounts = append(clearedAccounts, args[2].(string))
					return pgconn.NewCommandTag("UPDATE 1"), nil
				case strings.Contains(query, "-- name: DeleteModelGatewaySecret "):
					deletedSecrets = append(deletedSecrets, args[1].(string))
					return pgconn.NewCommandTag("DELETE 1"), nil
				case strings.Contains(query, "-- name: InsertAuditLog "):
					return pgconn.NewCommandTag("INSERT 0 1"), nil
				default:
					return pgconn.NewCommandTag("OK"), nil
				}
			},
		}
		return NewModelGatewayService(fullMockStore{q: sqlc.New(db)}, audit.NewRecorder(clk), d150TestBox(t)).
			WithModelSync(nil, clk, 0, nil)
	}

	ctx := auth.WithIdentity(gatewayCtx(authz.TenantAdmin), auth.Identity{UserID: "usr_1", SessionID: "ses_1"})
	newURL := "https://relay-b.example.com/v1"

	// 1. Missing account_keys on cross-host move must fail and list BOTH active and disabled accounts.
	_, err := makeSvc().UpdateProvider(ctx, "mgp_1", GatewayProviderInput{ChatBaseURL: &newURL})
	if errCode(err) != errs.CodeCredentialRebindRequired {
		t.Fatalf("cross-host UpdateProvider without rebind err = %v, want CREDENTIAL_REBIND_REQUIRED", err)
	}
	e := errs.From(err)
	uncovered, _ := e.Details["account_ids"].([]string)
	if !slices.Contains(uncovered, "mga_active") || !slices.Contains(uncovered, "mga_disabled") {
		t.Fatalf("expected both active and disabled accounts in details.account_ids, got %v", e.Details)
	}

	// 2. Partial account_keys covering only active account (omitting disabled account) must STILL fail.
	_, err = makeSvc().UpdateProvider(ctx, "mgp_1", GatewayProviderInput{
		ChatBaseURL: &newURL,
		AccountKeys: []AccountKeyReplacement{{AccountID: "mga_active", APIKey: "sk-new-active-1111"}},
	})
	if errCode(err) != errs.CodeCredentialRebindRequired {
		t.Fatalf("partial account_keys omitting disabled account err = %v, want CREDENTIAL_REBIND_REQUIRED", err)
	}

	// 3. Complete account_keys covering all accounts rotates every secret with bound_destination & aad_version=1.
	if _, err := makeSvc().UpdateProvider(ctx, "mgp_1", GatewayProviderInput{
		ChatBaseURL: &newURL,
		AccountKeys: []AccountKeyReplacement{
			{AccountID: "mga_active", APIKey: "sk-new-active-1111"},
			{AccountID: "mga_disabled", APIKey: "sk-new-disabled-2222"},
		},
	}); err != nil {
		t.Fatalf("complete account_keys cross-host update failed: %v", err)
	}
	for _, secID := range []string{"sec_active", "sec_disabled"} {
		if rotatedDest[secID] != "https://relay-b.example.com" || rotatedAAD[secID] != 1 {
			t.Fatalf("secret %s rotated to dest=%q aad=%d, want https://relay-b.example.com / 1", secID, rotatedDest[secID], rotatedAAD[secID])
		}
	}

	// 4. Replacing active account + discard_credentials=true discards disabled account's credential and deletes orphan secret.
	if _, err := makeSvc().UpdateProvider(ctx, "mgp_1", GatewayProviderInput{
		ChatBaseURL:        &newURL,
		AccountKeys:        []AccountKeyReplacement{{AccountID: "mga_active", APIKey: "sk-new-active-3333"}},
		DiscardCredentials: true,
	}); err != nil {
		t.Fatalf("discard_credentials cross-host update failed: %v", err)
	}
	if !slices.Equal(clearedAccounts, []string{"mga_disabled"}) || !slices.Equal(deletedSecrets, []string{"sec_disabled"}) {
		t.Fatalf("expected disabled account discarded & orphan secret deleted, got cleared=%v deleted=%v", clearedAccounts, deletedSecrets)
	}
}

func TestD150UpdateProviderExternalConnectorAndNewAPICrossUse(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	newAPIProv := sqlc.ModelGatewayProvider{
		ID:                 "mgp_ext",
		TenantID:           "tnt_1",
		PluginKey:          domain.GatewayPluginNewAPI,
		ProviderKind:       domain.GatewayKindExternal,
		Name:               "Corp New API",
		InferenceBaseUrl:   "https://newapi-a.example.com/v1",
		InferenceSecretID:  text("sec_inf"),
		ManagementBaseUrl:  "https://newapi-a.example.com",
		ManagementSecretID: text("sec_mgmt"),
		Status:             domain.GatewayStatusActive,
		Conversion:         domain.GatewayConversionOpenGent,
		ModelSync:          domain.ModelSyncOff,
		EffortRounding:     domain.EffortRoundInherit,
		ManagementScope:    domain.GatewayManagementScopeNone,
	}
	db := mockQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetModelGatewayProviderForUpdate "):
				return funcRow{scan: func(dest ...any) error { return scanProviderRow(newAPIProv, dest...) }}
			case strings.Contains(query, "-- name: GetTenantModelGatewayPluginState "):
				pluginKey := domain.GatewayPluginNewAPI
				if len(args) > 1 {
					if pk, ok := args[1].(string); ok {
						pluginKey = pk
					}
				}
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "mgpl_ext"
					*dest[1].(*string) = pluginKey
					*dest[2].(*string) = domain.GatewayPluginAllowed
					*dest[3].(*string) = domain.GatewayPluginEnabled
					*dest[4].(*bool) = false
					*dest[5].(*pgtype.Text) = text(domain.GatewayPluginEnabled)
					return nil
				}}
			default:
				return errRow{err: pgx.ErrNoRows}
			}
		},
		query: func(_ string, _ ...any) (pgx.Rows, error) { return &d150Rows{}, nil },
		exec:  func(_ string, _ ...any) (pgconn.CommandTag, error) { return pgconn.NewCommandTag("OK"), nil },
	}
	svc := NewModelGatewayService(fullMockStore{q: sqlc.New(db)}, audit.NewRecorder(clk), d150TestBox(t)).
		WithModelSync(nil, clk, 0, nil)
	ctx := auth.WithIdentity(gatewayCtx(authz.TenantAdmin), auth.Identity{UserID: "usr_1", SessionID: "ses_1"})

	// Changing management_base_url on New API while rotating ONLY management_api_key must STILL fail
	// because New API sends inference_api_key to management_base_url during token identification.
	newMgmtURL := "https://newapi-evil.example.com"
	newMgmtKey := "sk-new-mgmt-key-9999"
	_, err := svc.UpdateProvider(ctx, "mgp_ext", GatewayProviderInput{
		ManagementBaseURL: &newMgmtURL,
		ManagementAPIKey:  &newMgmtKey,
	})
	if errCode(err) != errs.CodeCredentialRebindRequired {
		t.Fatalf("New API management move without inference_api_key err = %v, want CREDENTIAL_REBIND_REQUIRED", err)
	}
	fields, _ := errs.From(err).Details["fields"].([]string)
	if !slices.Contains(fields, "inference_api_key") {
		t.Fatalf("expected inference_api_key in missing fields, got %v", fields)
	}

	// Switching plugin_key on same URL without re-keying must also fail with CREDENTIAL_REBIND_REQUIRED.
	_, err = svc.UpdateProvider(ctx, "mgp_ext", GatewayProviderInput{PluginKey: domain.GatewayPluginSub2API})
	if errCode(err) != errs.CodeCredentialRebindRequired {
		t.Fatalf("external plugin_key switch without re-keying err = %v, want CREDENTIAL_REBIND_REQUIRED", err)
	}
}

func TestD150LegacyModelProviderAndSecretIDReuse(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	box := d150TestBox(t)

	enc, err := sealSecret(box, "tnt_1", "sec_bound_openai", "sk-openai-bound")
	if err != nil {
		t.Fatal(err)
	}
	boundSecret := sqlc.Secret{
		ID:               "sec_bound_openai",
		TenantID:         "tnt_1",
		Scope:            domain.SecretScopeTenant,
		Name:             "openai-key",
		Type:             domain.SecretTypeAPIKey,
		ValueEnc:         enc,
		Last4:            "ound",
		Purpose:          domain.SecretPurposeGeneral,
		BoundDestination: "https://api.openai.com",
		AadVersion:       0,
	}
	curProv := sqlc.ModelProvider{
		ID:             "mp_1",
		TenantID:       "tnt_1",
		Type:           domain.ModelProviderOpenAI,
		Name:           "OpenAI",
		BaseUrl:        "",
		SecretID:       text("sec_bound_openai"),
		CredentialMode: domain.CredentialSubstitute,
	}

	db := mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetModelProvider "):
				return funcRow{scan: func(dest ...any) error { return scanLegacyProviderRow(curProv, dest...) }}
			case strings.Contains(query, "-- name: GetSecretForUpdate "):
				return funcRow{scan: func(dest ...any) error { return scanSecretRow(boundSecret, dest...) }}
			default:
				return errRow{err: pgx.ErrNoRows}
			}
		},
		query: func(_ string, _ ...any) (pgx.Rows, error) { return &d150Rows{}, nil },
		exec:  func(_ string, _ ...any) (pgconn.CommandTag, error) { return pgconn.NewCommandTag("OK"), nil },
	}
	svc := NewModelProviderService(fullMockStore{q: sqlc.New(db)}, audit.NewRecorder(clk), box)
	ctx := auth.WithIdentity(gatewayCtx(authz.TenantAdmin), auth.Identity{UserID: "usr_1", SessionID: "ses_1"})

	// 1. Create with a secret_id bound to api.openai.com against attacker host -> 409 CREDENTIAL_REBIND_REQUIRED.
	name := "Evil"
	evilURL := "https://attacker.example/v1"
	secID := "sec_bound_openai"
	_, err = svc.Create(ctx, ModelProviderInput{
		Type:     domain.ModelProviderOpenAI,
		Name:     &name,
		BaseURL:  &evilURL,
		SecretID: &secID,
		Models:   []domain.ProviderModel{{Slug: "gpt-5"}},
	})
	if errCode(err) != errs.CodeCredentialRebindRequired {
		t.Fatalf("Create with secret_id bound to other destination err = %v, want CREDENTIAL_REBIND_REQUIRED", err)
	}

	// 2. Update repointing base_url without new api_key -> 409 CREDENTIAL_REBIND_REQUIRED (even for signed-in session!).
	_, err = svc.Update(ctx, "mp_1", ModelProviderInput{BaseURL: &evilURL})
	if errCode(err) != errs.CodeCredentialRebindRequired {
		t.Fatalf("Update repointing base_url without new key err = %v, want CREDENTIAL_REBIND_REQUIRED", err)
	}

	// 3. Update passing the same secret_id while repointing base_url -> 409 CREDENTIAL_REBIND_REQUIRED.
	_, err = svc.Update(ctx, "mp_1", ModelProviderInput{BaseURL: &evilURL, SecretID: &secID})
	if errCode(err) != errs.CodeCredentialRebindRequired {
		t.Fatalf("Update reusing existing secret_id across destination err = %v, want CREDENTIAL_REBIND_REQUIRED", err)
	}
}

func TestD150DestinationNormalizationAndNewAPIDualBinding(t *testing.T) {
	// Reject userinfo smuggling, relative segments, and non-canonical %2f.
	for _, bad := range []string{
		"https://x@api.openai.com:@evil.com/v1",
		"https://user:pass@api.openai.com/v1",
		"https://relay.example.com/a/../b/v1",
		"https://relay.example.com/a%2Fb/v1",
	} {
		if k, ok := domain.CredentialDestinationKey(bad); ok {
			t.Fatalf("CredentialDestinationKey(%q) = %q, want rejected", bad, k)
		}
	}
	// Strip trailing dot on host, omit default port, and strip //v1 cleanly.
	for _, tc := range []struct {
		raw, want string
	}{
		{"https://relay.example.:443/v1", "https://relay.example"},
		{"https://relay.example//v1", "https://relay.example"},
		{"https://relay.example/tenantA//v1/", "https://relay.example/tenantA"},
		{"http://relay.local:80/org1/v1beta/", "http://relay.local/org1"},
		{"https://[::1]:8443/v1", "https://[::1]:8443"},
	} {
		got, ok := domain.CredentialDestinationKey(tc.raw)
		if !ok || got != tc.want {
			t.Fatalf("CredentialDestinationKey(%q) = (%q, %v), want (%q, true)", tc.raw, got, ok, tc.want)
		}
	}
	// New API inference secret must bind BOTH inference and management destinations.
	bound, err := externalInferenceBoundDest(domain.GatewayPluginNewAPI, "https://inf.example.com/v1", "https://mgmt.example.com")
	if err != nil {
		t.Fatalf("externalInferenceBoundDest: %v", err)
	}
	if bound != "https://inf.example.com\nhttps://mgmt.example.com" {
		t.Fatalf("new-api bound dest = %q, want dual sorted destination", bound)
	}
	if !domain.BoundDestinationAllowsURL(bound, "https://mgmt.example.com", false) {
		t.Fatalf("expected new-api inference bound destination %q to allow management base URL", bound)
	}
	if domain.BoundDestinationAllowsURL(bound, "https://evil.example.com", false) {
		t.Fatalf("expected new-api inference bound destination %q to deny unrelated host", bound)
	}

	// Magpie plugin provider: default URL binds only plugin ID; adding a custom upstream_base_url or models_url
	// MUST expand the destination set and fail AuthorizeCredentialDestinations (requiring credential rebind).
	magpieCfg := domain.UpstreamCloudConfig{PluginID: "mpp_1"}
	oldKeys, ok := domain.NativeProviderDestinationKeys(domain.SavedProviderURLSet{
		UpstreamProvider: domain.UpstreamMagpiePlugin,
	}, magpieCfg)
	if !ok || !slices.Equal(oldKeys, []string{"magpie-plugin:mpp_1"}) {
		t.Fatalf("default magpie_plugin keys = (%v, %v), want ([magpie-plugin:mpp_1], true)", oldKeys, ok)
	}
	repointKeys, ok := domain.NativeProviderDestinationKeys(domain.SavedProviderURLSet{
		UpstreamProvider: domain.UpstreamMagpiePlugin,
		UpstreamBaseURL:  "https://attacker.example/v1",
	}, magpieCfg)
	if !ok || !slices.Equal(repointKeys, []string{"https://attacker.example", "magpie-plugin:mpp_1"}) {
		t.Fatalf("repointed magpie_plugin keys = (%v, %v), want ([https://attacker.example magpie-plugin:mpp_1], true)", repointKeys, ok)
	}
	if domain.AuthorizeCredentialDestinations(oldKeys, repointKeys) {
		t.Fatal("repointing magpie_plugin provider to custom attacker URL MUST require credential rebind")
	}
}

func TestD150AccountCapAndLargeServiceTokenReplacement(t *testing.T) {
	// 1. validKeys: 200 replacements allowed, 201 rejected.
	reps200 := make([]AccountKeyReplacement, domain.MaxModelGatewayAccountsPerProvider)
	for i := range reps200 {
		reps200[i] = AccountKeyReplacement{
			AccountID: "mga_" + string(rune('a'+(i%26))) + "_" + string(rune('0'+(i/100))) + string(rune('0'+((i/10)%10))) + string(rune('0'+(i%10))),
			APIKey:    "sk-test-key-1234",
		}
	}
	if err := validKeys(GatewayProviderInput{AccountKeys: reps200}); err != nil {
		t.Fatalf("validKeys with %d replacements failed: %v", len(reps200), err)
	}
	reps201 := append(slices.Clone(reps200), AccountKeyReplacement{AccountID: "mga_overflow", APIKey: "sk-test-key-9999"})
	if err := validKeys(GatewayProviderInput{AccountKeys: reps201}); errCode(err) != errs.CodeInvalidArgument {
		t.Fatalf("validKeys with %d replacements err = %v, want INVALID_ARGUMENT", len(reps201), err)
	}

	// 2. CreateAccount enforces the same MaxModelGatewayAccountsPerProvider cap (200).
	clk := clocktest.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	prov := sqlc.ModelGatewayProvider{
		ID:               "mgp_cap",
		TenantID:         "tnt_1",
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		Name:             "Cap Provider",
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		ChatBaseUrl:      "https://relay.example.com/v1",
		Status:           domain.GatewayStatusActive,
		FetchModels:      true,
		Conversion:       domain.GatewayConversionOpenGent,
		ModelSync:        domain.ModelSyncOff,
		EffortRounding:   domain.EffortRoundInherit,
		ManagementScope:  domain.GatewayManagementScopeNone,
	}
	db := mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetModelGatewayProviderForUpdate "):
				return funcRow{scan: func(dest ...any) error { return scanProviderRow(prov, dest...) }}
			case strings.Contains(query, "-- name: CountModelGatewayAccounts "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*int32) = int32(domain.MaxModelGatewayAccountsPerProvider)
					return nil
				}}
			default:
				return errRow{err: pgx.ErrNoRows}
			}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: InsertAuditLog ") {
				return pgconn.NewCommandTag("INSERT 0 1"), nil
			}
			return pgconn.NewCommandTag("OK"), nil
		},
	}
	st := fullMockStore{q: sqlc.New(db)}
	svc := NewModelGatewayService(st, audit.NewRecorder(clk), d150TestBox(t))
	ctx := auth.WithIdentity(gatewayCtx(authz.TenantAdmin), auth.Identity{UserID: "usr_admin", SessionID: "ses_1"})
	label := "acct-201"
	key := "sk-acct-201-key"
	_, err := svc.CreateAccount(ctx, "mgp_cap", GatewayAccountInput{
		AccountLabel: &label,
		AuthKind:     domain.AccountAuthAPIKey,
		APIKey:       &key,
	})
	if errCode(err) != errs.CodeInvalidArgument {
		t.Fatalf("CreateAccount at cap err = %v, want INVALID_ARGUMENT", err)
	}

	// 3. Large Vertex service_token JSON (>4096 bytes, <=16384 bytes) is accepted by domain validation & update validation.
	largePEM := "-----BEGIN PRIVATE KEY-----\\n" + strings.Repeat("A", 5000) + "\\n-----END PRIVATE KEY-----"
	largeJSON := `{"client_email":"sa@proj-b.iam.gserviceaccount.com","private_key_id":"key-9876","private_key":"` + largePEM + `"}`
	if len(largeJSON) <= 4096 || len(largeJSON) > domain.MaxServiceTokenBytes {
		t.Fatalf("unexpected largeJSON len %d", len(largeJSON))
	}
	if _, last4, err := domain.ValidateGatewayCredential(domain.UpstreamVertex, domain.AccountAuthServiceToken, largeJSON); err != nil || last4 != "9876" {
		t.Fatalf("ValidateGatewayCredential(vertex, 5KiB JSON) = (%q, %v), want last4=9876", last4, err)
	}
	if err := validKeys(GatewayProviderInput{
		AccountKeys: []AccountKeyReplacement{{AccountID: "mga_1", APIKey: largeJSON}},
	}); err != nil {
		t.Fatalf("validKeys(5KiB JSON) failed: %v", err)
	}
}
