package service

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeOIDCKey struct {
	kid string
	key *rsa.PrivateKey
}

type fakeOIDCServer struct {
	server           *httptest.Server
	discoveryHits    atomic.Int64
	jwksHits         atomic.Int64
	tokenHits        atomic.Int64
	discoveryDelay   time.Duration
	jwksDelay        time.Duration
	mu               sync.RWMutex
	keys             []fakeOIDCKey
	activeIdx        int
	subject          string
	email            string
	groups           []string
	onDiscoveryStart func(ctx context.Context)
	jwksRedirectURL  string
	failDiscovery    atomic.Bool
}

func newFakeOIDCServer(tb testing.TB, discoveryDelay, jwksDelay time.Duration) *fakeOIDCServer {
	tb.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		tb.Fatalf("generate rsa key: %v", err)
	}
	f := &fakeOIDCServer{
		discoveryDelay: discoveryDelay,
		jwksDelay:      jwksDelay,
		keys:           []fakeOIDCKey{{kid: "key-1", key: key}},
		subject:        "sub-bench-1",
		email:          "alice@acme.test",
		groups:         []string{"eng"},
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			f.discoveryHits.Add(1)
			f.mu.RLock()
			hook := f.onDiscoveryStart
			f.mu.RUnlock()
			if hook != nil {
				hook(r.Context())
			}
			if f.discoveryDelay > 0 {
				select {
				case <-time.After(f.discoveryDelay):
				case <-r.Context().Done():
					return
				}
			}
			if f.failDiscovery.Load() {
				http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                f.server.URL,
				"authorization_endpoint":                f.server.URL + "/authorize",
				"token_endpoint":                        f.server.URL + "/token",
				"jwks_uri":                              f.server.URL + "/jwks",
				"response_types_supported":              []string{"code"},
				"subject_types_supported":               []string{"public"},
				"id_token_signing_alg_values_supported": []string{"RS256"},
			})
		case "/jwks":
			f.jwksHits.Add(1)
			f.mu.RLock()
			redirectTo := f.jwksRedirectURL
			f.mu.RUnlock()
			if redirectTo != "" {
				http.Redirect(w, r, redirectTo, http.StatusFound)
				return
			}
			if f.jwksDelay > 0 {
				select {
				case <-time.After(f.jwksDelay):
				case <-r.Context().Done():
					return
				}
			}
			f.mu.RLock()
			jwks := make([]map[string]any, 0, len(f.keys))
			for _, k := range f.keys {
				jwks = append(jwks, map[string]any{
					"kty": "RSA",
					"kid": k.kid,
					"alg": "RS256",
					"use": "sig",
					"n":   base64.RawURLEncoding.EncodeToString(k.key.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.key.E)).Bytes()),
				})
			}
			f.mu.RUnlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": jwks})
		case "/token":
			f.tokenHits.Add(1)
			_ = r.ParseForm()
			nonce := r.Form.Get("code")
			f.mu.RLock()
			active := f.keys[f.activeIdx]
			sub, email := f.subject, f.email
			groups := append([]string(nil), f.groups...)
			f.mu.RUnlock()
			now := time.Now()
			tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
				"iss":            f.server.URL,
				"aud":            "client_1",
				"sub":            sub,
				"email":          email,
				"email_verified": true,
				"name":           "Alice",
				"nonce":          nonce,
				"groups":         groups,
				"iat":            now.Unix(),
				"exp":            now.Add(5 * time.Minute).Unix(),
			})
			tok.Header["kid"] = active.kid
			signed, err := tok.SignedString(active.key)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok_bench",
				"token_type":   "Bearer",
				"id_token":     signed,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	tb.Cleanup(f.server.Close)
	return f
}

func (f *fakeOIDCServer) rotateKey(tb testing.TB, kid string) {
	tb.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		tb.Fatalf("generate rotated rsa key: %v", err)
	}
	f.mu.Lock()
	f.keys = append(f.keys, fakeOIDCKey{kid: kid, key: key})
	f.activeIdx = len(f.keys) - 1
	f.mu.Unlock()
}

type ssoBenchDB struct {
	prov sqlc.TenantSsoProvider
}

func (d *ssoBenchDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (d *ssoBenchDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}

func (d *ssoBenchDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetTenantBySlug "):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "tnt_1"
			*dest[1].(*string) = "Acme"
			*dest[2].(*string) = "acme"
			*dest[3].(*string) = domain.TenantActive
			return nil
		}}
	case strings.Contains(query, "-- name: GetTenantSSOProvider "):
		p := d.prov
		return ssoDraftRow{vals: []any{
			p.ID, p.TenantID, p.Issuer, p.ClientID, p.ClientSecretEnc, p.ClientSecretLast4,
			p.GroupsClaim, p.RoleMappings, p.DefaultRole, p.Enabled, p.CreatedAt, p.UpdatedAt,
			p.Protocol, p.OrgID, p.AgentID, p.IdentityRevision,
		}}
	default:
		return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
	}
}

func newBenchOIDCService(tb testing.TB, issuer string) (*SSOService, sqlc.TenantSsoProvider) {
	tb.Helper()
	box, err := secret.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		tb.Fatal(err)
	}
	sealed, err := box.Seal([]byte("bench-client-secret-1234"), "tenant_sso:tnt_1")
	if err != nil {
		tb.Fatal(err)
	}
	prov := sqlc.TenantSsoProvider{
		ID:                "sso_1",
		TenantID:          "tnt_1",
		Issuer:            issuer,
		ClientID:          "client_1",
		ClientSecretEnc:   sealed,
		ClientSecretLast4: "1234",
		GroupsClaim:       "groups",
		RoleMappings:      []byte(`[{"group":"eng","role":"member"}]`),
		DefaultRole:       pgtype.Text{String: "member", Valid: true},
		Enabled:           true,
		Protocol:          ssoProtocolOIDC,
		IdentityRevision:  "rev-1",
	}
	now := time.Now().UTC()
	st := authTestStore{instanceErrorStore{q: sqlc.New(&ssoBenchDB{prov: prov})}}
	signer, err := auth.NewTokenSigner([]byte("0123456789abcdef0123456789abcdef"), 15*time.Minute, fixedClock(now))
	if err != nil {
		tb.Fatal(err)
	}
	aud := audit.NewRecorder(fixedClock(now))
	authSvc := &AuthService{
		store:   st,
		signer:  signer,
		audit:   aud,
		clock:   fixedClock(now),
		limiter: allowAllLimiter{},
		cfg:     AuthConfig{RefreshTokenTTL: 24 * time.Hour},
	}
	svc := NewSSOService(
		st, aud, box, authSvc, allowAllLimiter{}, fixedClock(now),
		"https://opengent.example.com", slog.New(slog.NewTextHandler(io.Discard, nil)), nil, true,
	)
	return svc, prov
}

func BenchmarkSSOAuthorizeOIDC_20msRTT(b *testing.B) {
	idpSrv := newFakeOIDCServer(b, 20*time.Millisecond, 20*time.Millisecond)
	svc, _ := newBenchOIDCService(b, idpSrv.server.URL)
	ctx := context.Background()

	if _, err := svc.Authorize(ctx, "acme", "/projects", "", "Mozilla/5.0"); err != nil {
		b.Fatalf("warmup Authorize: %v", err)
	}
	idpSrv.discoveryHits.Store(0)
	b.ResetTimer()
	for range b.N {
		res, err := svc.Authorize(ctx, "acme", "/projects", "", "Mozilla/5.0")
		if err != nil {
			b.Fatalf("Authorize: %v", err)
		}
		if res.Location == "" {
			b.Fatal("empty authorize location")
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(idpSrv.discoveryHits.Load())/float64(b.N), "discovery_reqs/op")
}

func BenchmarkSSOCallbackOIDC_20msRTT(b *testing.B) {
	idpSrv := newFakeOIDCServer(b, 20*time.Millisecond, 20*time.Millisecond)
	svc, prov := newBenchOIDCService(b, idpSrv.server.URL)
	ctx := context.Background()

	st := sqlc.OidcLoginState{CodeVerifier: "verifier-1", Nonce: "nonce-1"}
	if _, err := svc.oidcIdentity(ctx, "acme", prov, st, st.Nonce); err != nil {
		b.Fatalf("warmup oidcIdentity: %v", err)
	}
	idpSrv.discoveryHits.Store(0)
	idpSrv.jwksHits.Store(0)
	b.ResetTimer()
	for range b.N {
		who, err := svc.oidcIdentity(ctx, "acme", prov, st, st.Nonce)
		if err != nil {
			b.Fatalf("oidcIdentity: %v", err)
		}
		if who.subject != "sub-bench-1" {
			b.Fatalf("unexpected subject: %s", who.subject)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(idpSrv.discoveryHits.Load())/float64(b.N), "discovery_reqs/op")
	b.ReportMetric(float64(idpSrv.jwksHits.Load())/float64(b.N), "jwks_reqs/op")
}

func BenchmarkSSOAuthorizeAndCallbackOIDC_20msRTT(b *testing.B) {
	idpSrv := newFakeOIDCServer(b, 20*time.Millisecond, 20*time.Millisecond)
	svc, prov := newBenchOIDCService(b, idpSrv.server.URL)
	ctx := context.Background()

	warmRes, err := svc.Authorize(ctx, "acme", "/projects", "", "Mozilla/5.0")
	if err != nil {
		b.Fatalf("warmup Authorize: %v", err)
	}
	u, err := url.Parse(warmRes.Location)
	if err != nil {
		b.Fatal(err)
	}
	warmNonce := u.Query().Get("nonce")
	if _, err := svc.oidcIdentity(ctx, "acme", prov, sqlc.OidcLoginState{CodeVerifier: "v", Nonce: warmNonce}, warmNonce); err != nil {
		b.Fatalf("warmup oidcIdentity: %v", err)
	}
	idpSrv.discoveryHits.Store(0)
	idpSrv.jwksHits.Store(0)
	b.ResetTimer()
	for range b.N {
		res, err := svc.Authorize(ctx, "acme", "/projects", "", "Mozilla/5.0")
		if err != nil {
			b.Fatalf("Authorize: %v", err)
		}
		parsed, err := url.Parse(res.Location)
		if err != nil {
			b.Fatal(err)
		}
		nonce := parsed.Query().Get("nonce")
		who, err := svc.oidcIdentity(ctx, "acme", prov, sqlc.OidcLoginState{CodeVerifier: "v", Nonce: nonce}, nonce)
		if err != nil {
			b.Fatalf("oidcIdentity: %v", err)
		}
		if who.subject != "sub-bench-1" {
			b.Fatalf("unexpected subject: %s", who.subject)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(idpSrv.discoveryHits.Load())/float64(b.N), "discovery_reqs/op")
	b.ReportMetric(float64(idpSrv.jwksHits.Load())/float64(b.N), "jwks_reqs/op")
}
