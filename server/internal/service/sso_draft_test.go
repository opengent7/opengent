package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/auth/idp"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type ssoDraftRow struct {
	vals []any
	err  error
}

func (r ssoDraftRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.vals) {
		return fmt.Errorf("scan count mismatch: got %d dests, have %d vals", len(dest), len(r.vals))
	}
	for i := range dest {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer || dv.IsNil() {
			return fmt.Errorf("dest[%d] not pointer", i)
		}
		if r.vals[i] == nil {
			dv.Elem().Set(reflect.Zero(dv.Elem().Type()))
			continue
		}
		dv.Elem().Set(reflect.ValueOf(r.vals[i]))
	}
	return nil
}

type ssoDraftFakeDB struct {
	saved       *sqlc.TenantSsoProvider
	auditParams []string
	auditAction string
}

func (f *ssoDraftFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "INSERT INTO audit_logs") {
		for _, a := range args {
			if s, ok := a.(string); ok && s == "testTenantSSODraft" {
				f.auditAction = s
			}
			if b, ok := a.([]byte); ok {
				f.auditParams = append(f.auditParams, string(b))
			}
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (f *ssoDraftFakeDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}

func (f *ssoDraftFakeDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "FROM tenant_sso_providers") {
		if f.saved == nil {
			return ssoDraftRow{err: pgx.ErrNoRows}
		}
		p := f.saved
		return ssoDraftRow{vals: []any{
			p.ID, p.TenantID, p.Issuer, p.ClientID, p.ClientSecretEnc, p.ClientSecretLast4,
			p.GroupsClaim, p.RoleMappings, p.DefaultRole, p.Enabled, p.CreatedAt, p.UpdatedAt,
			p.Protocol, p.OrgID, p.AgentID, p.IdentityRevision,
		}}
	}
	return ssoDraftRow{err: pgx.ErrNoRows}
}

func ssoAdminCtx(tokenID, role string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID: "usr_1", SessionID: "ses_1", TokenID: tokenID,
	})
	return tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Slug: "acme", Role: role})
}

func TestSSOTestDraftBoundaryMatrix(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	box, err := secret.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	savedSecret := "saved-super-secret-value"
	sealed, err := box.Seal([]byte(savedSecret), "tenant_sso:tnt_1")
	if err != nil {
		t.Fatal(err)
	}
	savedFeishu := &sqlc.TenantSsoProvider{
		ID: "sso_1", TenantID: "tnt_1", Protocol: idp.Feishu, Issuer: "feishu:cli_saved",
		ClientID: "cli_saved", ClientSecretEnc: sealed, ClientSecretLast4: "alue",
		GroupsClaim: "groups", RoleMappings: []byte("[]"),
		DefaultRole: pgtype.Text{String: "member", Valid: true}, Enabled: true,
	}

	var oidcURL string
	oidcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/openid-configuration" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 oidcURL,
				"authorization_endpoint": oidcURL + "/auth",
				"token_endpoint":         oidcURL + "/token",
				"jwks_uri":               oidcURL + "/jwks",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer oidcSrv.Close()
	oidcURL = oidcSrv.URL

	badOIDCSrv := httptest.NewServer(http.NotFoundHandler())
	defer badOIDCSrv.Close()

	var seenFeishuSecret string
	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AppID     string `json:"app_id"`
			AppSecret string `json:"app_secret"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenFeishuSecret = body.AppSecret
		w.Header().Set("Content-Type", "application/json")
		if body.AppSecret == "wrong" {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 10003, "msg": "invalid secret"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_ok", "expire": 7200})
	}))
	defer feishuSrv.Close()

	strPtr := func(s string) *string { return &s }

	cases := []struct {
		name        string
		dev         bool
		ctx         context.Context
		saved       *sqlc.TenantSsoProvider
		in          SSOTestDraftInput
		wantCode    errs.Code
		wantOK      bool
		wantAuthURL string
		wantSecret  string
	}{
		{
			name: "non-human token denied", dev: true, ctx: ssoAdminCtx("tok_1", authz.TenantAdmin),
			in: SSOTestDraftInput{Protocol: "oidc", Issuer: oidcURL}, wantCode: errs.CodePermissionDenied,
		},
		{
			name: "member role denied", dev: true, ctx: ssoAdminCtx("", authz.Member),
			in: SSOTestDraftInput{Protocol: "oidc", Issuer: oidcURL}, wantCode: errs.CodePermissionDenied,
		},
		{
			name: "oidc metadata address blocked in prod", dev: false, ctx: ssoAdminCtx("", authz.TenantAdmin),
			in: SSOTestDraftInput{Protocol: "oidc", Issuer: "https://169.254.169.254"}, wantCode: errs.CodeAddressNotAllowed,
		},
		{
			name: "oidc http rejected in prod", dev: false, ctx: ssoAdminCtx("", authz.TenantAdmin),
			in: SSOTestDraftInput{Protocol: "oidc", Issuer: "http://login.example.com"}, wantCode: errs.CodeInvalidArgument,
		},
		{
			name: "oidc valid discovery succeeds without saved config", dev: true, ctx: ssoAdminCtx("", authz.TenantAdmin),
			in: SSOTestDraftInput{Protocol: "oidc", Issuer: oidcURL}, wantOK: true, wantAuthURL: oidcURL + "/auth",
		},
		{
			name: "oidc discovery failure returns redacted result", dev: true, ctx: ssoAdminCtx("", authz.TenantAdmin),
			in: SSOTestDraftInput{Protocol: "oidc", Issuer: badOIDCSrv.URL}, wantOK: false,
		},
		{
			name: "feishu draft secret succeeds and never leaks into audit", dev: true, ctx: ssoAdminCtx("", authz.TenantAdmin),
			in:         SSOTestDraftInput{Protocol: idp.Feishu, ClientID: "cli_new", ClientSecret: strPtr("fresh-draft-secret-xyz")},
			wantOK:     true,
			wantSecret: "fresh-draft-secret-xyz",
		},
		{
			name: "feishu draft secret rejected by upstream returns ok false", dev: true, ctx: ssoAdminCtx("", authz.TenantAdmin),
			in:         SSOTestDraftInput{Protocol: idp.Feishu, ClientID: "cli_new", ClientSecret: strPtr("wrong")},
			wantOK:     false,
			wantSecret: "wrong",
		},
		{
			name: "feishu reuses saved secret when protocol and client_id match", dev: true, ctx: ssoAdminCtx("", authz.TenantAdmin),
			saved:      savedFeishu,
			in:         SSOTestDraftInput{Protocol: idp.Feishu, ClientID: "cli_saved"},
			wantOK:     true,
			wantSecret: savedSecret,
		},
		{
			name: "feishu refuses saved secret reuse when client_id changed", dev: true, ctx: ssoAdminCtx("", authz.TenantAdmin),
			saved:    savedFeishu,
			in:       SSOTestDraftInput{Protocol: idp.Feishu, ClientID: "cli_other"},
			wantCode: errs.CodeInvalidArgument,
		},
		{
			name: "wecom refuses saved secret reuse when protocol changed", dev: true, ctx: ssoAdminCtx("", authz.TenantAdmin),
			saved:    savedFeishu,
			in:       SSOTestDraftInput{Protocol: idp.WeCom, ClientID: "cli_saved", AgentID: "1000001"},
			wantCode: errs.CodeInvalidArgument,
		},
		{
			name: "wecom invalid agent_id rejected", dev: true, ctx: ssoAdminCtx("", authz.TenantAdmin),
			in:       SSOTestDraftInput{Protocol: idp.WeCom, ClientID: "ww_corp", AgentID: "abc", ClientSecret: strPtr("s")},
			wantCode: errs.CodeInvalidArgument,
		},
		{
			name: "oversized client_secret rejected", dev: true, ctx: ssoAdminCtx("", authz.TenantAdmin),
			in:       SSOTestDraftInput{Protocol: idp.Feishu, ClientID: "cli_1", ClientSecret: strPtr(strings.Repeat("a", 1025))},
			wantCode: errs.CodeInvalidArgument,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seenFeishuSecret = ""
			db := &ssoDraftFakeDB{saved: tc.saved}
			svc := newTestSSOV2Service(sqlc.New(db), now)
			svc.box = box
			svc.development = tc.dev
			svc.client = oidcSrv.Client()
			svc.idpEndpoints = idp.Endpoints{FeishuOpen: feishuSrv.URL, FeishuAccounts: "https://accounts.feishu.cn"}

			res, err := svc.TestDraft(tc.ctx, tc.in)
			if tc.wantCode != "" {
				if err == nil || errs.From(err).Code != tc.wantCode {
					t.Fatalf("TestDraft() err = %v, want code %s", err, tc.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("TestDraft() unexpected err = %v", err)
			}
			if res.OK != tc.wantOK {
				t.Fatalf("TestDraft() OK = %v (err=%q), want %v", res.OK, res.Error, tc.wantOK)
			}
			if tc.wantAuthURL != "" && res.AuthorizationEndpoint != tc.wantAuthURL {
				t.Fatalf("AuthorizationEndpoint = %q, want %q", res.AuthorizationEndpoint, tc.wantAuthURL)
			}
			if tc.wantSecret != "" && seenFeishuSecret != tc.wantSecret {
				t.Fatalf("upstream saw secret %q, want %q", seenFeishuSecret, tc.wantSecret)
			}
			if db.auditAction != "testTenantSSODraft" {
				t.Fatalf("expected audit action testTenantSSODraft, got %q", db.auditAction)
			}
			for _, raw := range db.auditParams {
				if strings.Contains(raw, "fresh-draft-secret") || strings.Contains(raw, savedSecret) {
					t.Fatalf("audit params leaked plaintext secret: %s", raw)
				}
			}
		})
	}
}

type platformVerificationFakeDB struct {
	savedRaw    []byte
	auditAction string
}

func (f *platformVerificationFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "INSERT INTO audit_logs") {
		for _, a := range args {
			if s, ok := a.(string); ok && s == "updateRuntimeVerificationSettings" {
				f.auditAction = s
			}
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (f *platformVerificationFakeDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}

func (f *platformVerificationFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "SET verification = $1") {
		if len(args) > 0 {
			if b, ok := args[0].([]byte); ok {
				f.savedRaw = append([]byte(nil), b...)
			}
		}
		now := pgtype.Timestamptz{Time: time.Unix(1_800_000_000, 0).UTC(), Valid: true}
		return ssoDraftRow{vals: []any{
			"default",
			[]byte(`{"display_name":"Acme"}`),
			"en-US",
			"UTC",
			now,
			now,
			f.savedRaw,
			[]byte("{}"),
			[]byte("{}"),
			[]byte("{}"),
			false,
			[]byte("{}"),
			[]byte("{}"),
			[]byte("{}"),
			[]byte("{}"),
			[]byte("{}"),
			"",
			int64(0),
			false,
			[]byte("{}"),
			[]byte("{}"),
			[]byte("{}"),
			int64(0),
			int64(0),
			"disabled",
			[]byte("[]"),
			pgtype.Timestamptz{},
		}}
	}
	return ssoDraftRow{err: pgx.ErrNoRows}
}

func TestUpdateRuntimeVerificationSettingsClearAndAuth(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	db := &platformVerificationFakeDB{}
	svc := NewPlatformService(authTestStore{instanceErrorStore{q: sqlc.New(db)}}, audit.NewRecorder(fixedClock(now)), DeploymentInfo{
		PublicURL: "https://og.test", EnvDomain: "env.og.test",
	})

	memberCtx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1", SessionID: "ses_1"})
	if _, err := svc.UpdateRuntimeVerificationSettings(memberCtx, nil); err == nil || errs.From(err).Code != errs.CodePermissionDenied {
		t.Fatalf("non-super-admin should fail with PERMISSION_DENIED, got %v", err)
	}

	superCtx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_super", SessionID: "ses_1", IsSuperAdmin: true})
	got, err := svc.UpdateRuntimeVerificationSettings(superCtx, nil)
	if err != nil {
		t.Fatalf("clear verification failed: %v", err)
	}
	if string(db.savedRaw) != "{}" {
		t.Fatalf("saved verification = %q, want {}", string(db.savedRaw))
	}
	if got.Verification != nil {
		t.Fatalf("expected nil verification after clear, got %+v", got.Verification)
	}
	if got.Branding.DisplayName != "Acme" || got.DefaultLocale != "en-US" {
		t.Fatalf("branding/locale unexpectedly modified: %+v", got)
	}
	if db.auditAction != "updateRuntimeVerificationSettings" {
		t.Fatalf("expected audit action updateRuntimeVerificationSettings, got %q", db.auditAction)
	}
}
