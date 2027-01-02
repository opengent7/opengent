package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type mutableTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *mutableTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *mutableTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestSSOOIDCCacheHitSkipDecryptAndKeyRotation(t *testing.T) {
	idpSrv := newFakeOIDCServer(t, 0, 0)
	svc, prov := newBenchOIDCService(t, idpSrv.server.URL)
	ctx := context.Background()

	svcNoBox, _ := newBenchOIDCService(t, idpSrv.server.URL)
	svcNoBox.box = &secret.Box{}
	svcNoBox.store = authTestStore{instanceErrorStore{q: sqlc.New(&ssoBenchDB{prov: sqlc.TenantSsoProvider{
		ID:                prov.ID,
		TenantID:          prov.TenantID,
		Issuer:            prov.Issuer,
		ClientID:          prov.ClientID,
		ClientSecretEnc:   []byte("corrupt-ciphertext-must-not-be-decrypted-on-authorize"),
		ClientSecretLast4: prov.ClientSecretLast4,
		GroupsClaim:       prov.GroupsClaim,
		RoleMappings:      prov.RoleMappings,
		DefaultRole:       prov.DefaultRole,
		Enabled:           true,
		Protocol:          ssoProtocolOIDC,
		IdentityRevision:  prov.IdentityRevision,
	}})}}

	for i := range 100 {
		res, err := svcNoBox.Authorize(ctx, "acme", "/projects", "", "Mozilla/5.0")
		if err != nil {
			t.Fatalf("Authorize[%d] without secret box failed: %v", i, err)
		}
		u, err := url.Parse(res.Location)
		if err != nil {
			t.Fatalf("parse authorize location: %v", err)
		}
		if u.Query().Get("client_id") != prov.ClientID || u.Query().Get("code_challenge_method") != "S256" || u.Query().Get("nonce") == "" {
			t.Fatalf("unexpected authorize URL: %s", res.Location)
		}
	}
	if got := idpSrv.discoveryHits.Load(); got != 1 {
		t.Fatalf("discoveryHits after 100 Authorize calls = %d, want 1", got)
	}
	if _, err := svcNoBox.oidcIdentity(ctx, "acme", prov, sqlc.OidcLoginState{CodeVerifier: "v", Nonce: "n"}, "n"); err == nil {
		t.Fatal("Callback must decrypt ClientSecretEnc and fail when secret box is unconfigured")
	}

	idpSrv.discoveryHits.Store(0)
	idpSrv.jwksHits.Store(0)
	for i := range 100 {
		res, err := svc.Authorize(ctx, "acme", "/projects", "", "Mozilla/5.0")
		if err != nil {
			t.Fatalf("Authorize[%d] err = %v", i, err)
		}
		u, err := url.Parse(res.Location)
		if err != nil {
			t.Fatal(err)
		}
		nonce := u.Query().Get("nonce")
		who, err := svc.oidcIdentity(ctx, "acme", prov, sqlc.OidcLoginState{CodeVerifier: "v", Nonce: nonce}, nonce)
		if err != nil {
			t.Fatalf("oidcIdentity[%d] err = %v", i, err)
		}
		if who.subject != "sub-bench-1" || who.email != "alice@acme.test" {
			t.Fatalf("unexpected identity: %+v", who)
		}
	}
	if got := idpSrv.discoveryHits.Load(); got != 1 {
		t.Fatalf("discoveryHits across 100 Authorize + 100 Callback = %d, want 1", got)
	}
	if got := idpSrv.jwksHits.Load(); got != 1 {
		t.Fatalf("jwksHits across 100 Callback = %d, want 1", got)
	}

	if _, err := svc.oidcProvider(ctx, "  "+idpSrv.server.URL+"///  "); err != nil {
		t.Fatalf("normalized issuer lookup failed: %v", err)
	}
	if got := idpSrv.discoveryHits.Load(); got != 1 {
		t.Fatalf("normalized issuer should hit cache, discoveryHits = %d", got)
	}

	idpSrv.rotateKey(t, "key-2")
	for i := range 10 {
		who, err := svc.oidcIdentity(ctx, "acme", prov, sqlc.OidcLoginState{CodeVerifier: "v", Nonce: "rot"}, "rot")
		if err != nil {
			t.Fatalf("oidcIdentity after key rotation [%d] err = %v", i, err)
		}
		if who.subject != "sub-bench-1" {
			t.Fatalf("unexpected subject after rotation: %s", who.subject)
		}
	}
	if got := idpSrv.discoveryHits.Load(); got != 1 {
		t.Fatalf("key rotation should not redo discovery, discoveryHits = %d", got)
	}
	if got := idpSrv.jwksHits.Load(); got != 2 {
		t.Fatalf("jwksHits after single key rotation = %d, want 2", got)
	}

	svc2, _ := newBenchOIDCService(t, idpSrv.server.URL)
	if _, err := svc2.oidcProvider(ctx, idpSrv.server.URL); err != nil {
		t.Fatalf("distinct SSOService lookup err = %v", err)
	}
	if got := idpSrv.discoveryHits.Load(); got != 2 {
		t.Fatalf("distinct SSOService must not share global cache, discoveryHits = %d, want 2", got)
	}
}

func TestSSOOIDCCacheSingleflightCoalescingAndWaiterCancel(t *testing.T) {
	idpSrv := newFakeOIDCServer(t, 0, 0)
	svc, _ := newBenchOIDCService(t, idpSrv.server.URL)

	canceledCtx, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	if _, err := svc.oidcProvider(canceledCtx, idpSrv.server.URL); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled ctx err = %v, want context.Canceled", err)
	}
	if got := idpSrv.discoveryHits.Load(); got != 0 {
		t.Fatalf("pre-canceled ctx must not hit upstream, discoveryHits = %d", got)
	}

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	idpSrv.mu.Lock()
	idpSrv.onDiscoveryStart = func(context.Context) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	}
	idpSrv.mu.Unlock()

	const waiters = 16
	waiter0Ctx, cancelWaiter0 := context.WithCancel(context.Background())
	providers := make([]*oidc.Provider, waiters)
	errsOut := make([]error, waiters)
	var wg sync.WaitGroup
	for i := range waiters {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := context.Background()
			if idx == 0 {
				ctx = waiter0Ctx
			}
			providers[idx], errsOut[idx] = svc.oidcProvider(ctx, idpSrv.server.URL)
		}(i)
	}

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("discovery never started")
	}
	time.Sleep(25 * time.Millisecond)
	cancelWaiter0()
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()

	if !errors.Is(errsOut[0], context.Canceled) {
		t.Fatalf("canceled waiter err = %v, want context.Canceled", errsOut[0])
	}
	var first *oidc.Provider
	for i := 1; i < waiters; i++ {
		if errsOut[i] != nil {
			t.Fatalf("sibling waiter[%d] aborted by canceled peer: %v", i, errsOut[i])
		}
		if providers[i] == nil {
			t.Fatalf("sibling waiter[%d] returned nil provider", i)
		}
		if first == nil {
			first = providers[i]
		} else if providers[i] != first {
			t.Fatalf("sibling waiter[%d] received distinct provider pointer", i)
		}
	}
	if got := idpSrv.discoveryHits.Load(); got != 1 {
		t.Fatalf("singleflight coalesced discoveryHits = %d, want 1", got)
	}

	idpSrvErr := newFakeOIDCServer(t, 0, 0)
	idpSrvErr.failDiscovery.Store(true)
	if _, err := svc.oidcProvider(context.Background(), idpSrvErr.server.URL); err == nil {
		t.Fatal("expected discovery error")
	}
	idpSrvErr.failDiscovery.Store(false)
	if _, err := svc.oidcProvider(context.Background(), idpSrvErr.server.URL); err != nil {
		t.Fatalf("discovery after transient failure err = %v", err)
	}
	if got := idpSrvErr.discoveryHits.Load(); got != 2 {
		t.Fatalf("errors must not be cached, discoveryHits = %d, want 2", got)
	}
}

func TestSSOOIDCCacheTTLExpirationAndLRUEviction(t *testing.T) {
	clk := &mutableTestClock{now: time.Unix(1_800_000_000, 0).UTC()}
	idpA := newFakeOIDCServer(t, 0, 0)
	idpB := newFakeOIDCServer(t, 0, 0)
	idpC := newFakeOIDCServer(t, 0, 0)

	svc, _ := newBenchOIDCService(t, idpA.server.URL)
	svc.clock = clk
	svc.oidcProviders.maxEntries = 2
	svc.oidcProviders.ttl = 10 * time.Minute
	ctx := context.Background()

	if _, err := svc.oidcProvider(ctx, idpA.server.URL); err != nil {
		t.Fatal(err)
	}
	clk.Advance(9*time.Minute + 59*time.Second)
	if _, err := svc.oidcProvider(ctx, idpA.server.URL); err != nil {
		t.Fatal(err)
	}
	if got := idpA.discoveryHits.Load(); got != 1 {
		t.Fatalf("before TTL expiry hits = %d, want 1", got)
	}
	clk.Advance(time.Second)
	if _, err := svc.oidcProvider(ctx, idpA.server.URL); err != nil {
		t.Fatal(err)
	}
	if got := idpA.discoveryHits.Load(); got != 2 {
		t.Fatalf("at exact TTL expiry hits = %d, want 2", got)
	}

	if _, err := svc.oidcProvider(ctx, idpB.server.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.oidcProvider(ctx, idpA.server.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.oidcProvider(ctx, idpC.server.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.oidcProvider(ctx, idpA.server.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.oidcProvider(ctx, idpC.server.URL); err != nil {
		t.Fatal(err)
	}
	if idpA.discoveryHits.Load() != 2 || idpC.discoveryHits.Load() != 1 {
		t.Fatalf("MRU entries A/C should remain cached: hitsA=%d hitsC=%d", idpA.discoveryHits.Load(), idpC.discoveryHits.Load())
	}
	if _, err := svc.oidcProvider(ctx, idpB.server.URL); err != nil {
		t.Fatal(err)
	}
	if got := idpB.discoveryHits.Load(); got != 2 {
		t.Fatalf("LRU entry B should have been evicted, hitsB = %d, want 2", got)
	}
}

type ssoPutCacheDB struct {
	mu    sync.Mutex
	saved *sqlc.TenantSsoProvider
}

func (d *ssoPutCacheDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (d *ssoPutCacheDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}

func (d *ssoPutCacheDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case strings.Contains(query, "-- name: GetTenantSSOProvider "):
		if d.saved == nil {
			return ssoDraftRow{err: pgx.ErrNoRows}
		}
		p := *d.saved
		return ssoDraftRow{vals: []any{
			p.ID, p.TenantID, p.Issuer, p.ClientID, p.ClientSecretEnc, p.ClientSecretLast4,
			p.GroupsClaim, p.RoleMappings, p.DefaultRole, p.Enabled, p.CreatedAt, p.UpdatedAt,
			p.Protocol, p.OrgID, p.AgentID, p.IdentityRevision,
		}}
	case strings.Contains(query, "-- name: UpsertTenantSSOProvider "):
		p := sqlc.TenantSsoProvider{
			ID:                args[0].(string),
			TenantID:          args[1].(string),
			Issuer:            args[2].(string),
			ClientID:          args[3].(string),
			ClientSecretEnc:   args[4].([]byte),
			ClientSecretLast4: args[5].(string),
			GroupsClaim:       args[6].(string),
			RoleMappings:      args[7].([]byte),
			DefaultRole:       args[8].(pgtype.Text),
			Enabled:           args[9].(bool),
			Protocol:          args[10].(string),
			OrgID:             args[11].(string),
			AgentID:           args[12].(string),
			IdentityRevision:  "rev-updated",
		}
		d.saved = &p
		return ssoDraftRow{vals: []any{
			p.ID, p.TenantID, p.Issuer, p.ClientID, p.ClientSecretEnc, p.ClientSecretLast4,
			p.GroupsClaim, p.RoleMappings, p.DefaultRole, p.Enabled, p.CreatedAt, p.UpdatedAt,
			p.Protocol, p.OrgID, p.AgentID, p.IdentityRevision,
		}}
	default:
		return ssoDraftRow{err: pgx.ErrNoRows}
	}
}

func TestSSOOIDCCachePutInvalidationInflightEvictAndUncachedTests(t *testing.T) {
	idpA := newFakeOIDCServer(t, 0, 0)
	idpB := newFakeOIDCServer(t, 0, 0)
	db := &ssoPutCacheDB{}
	box, err := secret.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	st := authTestStore{instanceErrorStore{q: sqlc.New(db)}}
	svc := NewSSOService(
		st, audit.NewRecorder(fixedClock(now)), box, nil, allowAllLimiter{}, fixedClock(now),
		"https://opengent.example.com", slog.New(slog.NewTextHandler(io.Discard, nil)), nil, true,
	)
	adminCtx := ssoAdminCtx("", authz.TenantAdmin)
	sec := "client-secret-1234"

	if _, err := svc.Put(adminCtx, SSOConfigInput{
		Protocol:     ssoProtocolOIDC,
		Issuer:       idpA.server.URL,
		ClientID:     "client_1",
		ClientSecret: &sec,
		DefaultRole:  authz.Member,
		Enabled:      true,
	}); err != nil {
		t.Fatalf("Put initial err = %v", err)
	}
	if _, err := svc.oidcProvider(context.Background(), idpA.server.URL); err != nil {
		t.Fatal(err)
	}
	if got := idpA.discoveryHits.Load(); got != 1 {
		t.Fatalf("initial cached discovery hitsA = %d, want 1", got)
	}

	for i := range 3 {
		res, err := svc.Test(adminCtx)
		if err != nil || !res.OK {
			t.Fatalf("Test[%d] = %+v, %v", i, res, err)
		}
	}
	if got := idpA.discoveryHits.Load(); got != 4 {
		t.Fatalf("Test must remain strictly uncached, hitsA = %d, want 4", got)
	}
	for i := range 3 {
		res, err := svc.TestDraft(adminCtx, SSOTestDraftInput{Protocol: ssoProtocolOIDC, Issuer: idpA.server.URL})
		if err != nil || !res.OK {
			t.Fatalf("TestDraft[%d] = %+v, %v", i, res, err)
		}
	}
	if got := idpA.discoveryHits.Load(); got != 7 {
		t.Fatalf("TestDraft must remain strictly uncached, hitsA = %d, want 7", got)
	}
	if _, err := svc.oidcProvider(context.Background(), idpA.server.URL); err != nil {
		t.Fatal(err)
	}
	if got := idpA.discoveryHits.Load(); got != 7 {
		t.Fatalf("cache entry should still serve hits after Test/TestDraft, hitsA = %d, want 7", got)
	}

	if _, err := svc.Put(adminCtx, SSOConfigInput{
		Protocol:    ssoProtocolOIDC,
		Issuer:      idpA.server.URL,
		ClientID:    "client_1",
		DefaultRole: authz.TenantAdmin,
		Enabled:     true,
	}); err != nil {
		t.Fatalf("Put same issuer err = %v", err)
	}
	if _, err := svc.oidcProvider(context.Background(), idpA.server.URL); err != nil {
		t.Fatal(err)
	}
	if got := idpA.discoveryHits.Load(); got != 8 {
		t.Fatalf("Put must evict current issuer, hitsA = %d, want 8", got)
	}

	if _, err := svc.oidcProvider(context.Background(), idpB.server.URL); err != nil {
		t.Fatal(err)
	}
	if got := idpB.discoveryHits.Load(); got != 1 {
		t.Fatalf("hitsB = %d, want 1", got)
	}
	sec2 := "client-secret-5678"
	if _, err := svc.Put(adminCtx, SSOConfigInput{
		Protocol:     ssoProtocolOIDC,
		Issuer:       idpB.server.URL,
		ClientID:     "client_2",
		ClientSecret: &sec2,
		DefaultRole:  authz.Member,
		Enabled:      true,
	}); err != nil {
		t.Fatalf("Put switching issuer err = %v", err)
	}
	if _, err := svc.oidcProvider(context.Background(), idpA.server.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.oidcProvider(context.Background(), idpB.server.URL); err != nil {
		t.Fatal(err)
	}
	if idpA.discoveryHits.Load() != 9 || idpB.discoveryHits.Load() != 2 {
		t.Fatalf("Put switching issuer must evict both old and new issuers: hitsA=%d hitsB=%d", idpA.discoveryHits.Load(), idpB.discoveryHits.Load())
	}

	idpInflight := newFakeOIDCServer(t, 0, 0)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	idpInflight.mu.Lock()
	idpInflight.onDiscoveryStart = func(context.Context) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	}
	idpInflight.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		_, err := svc.oidcProvider(context.Background(), idpInflight.server.URL)
		done <- err
	}()
	<-started
	svc.evictOIDCProvider(idpInflight.server.URL)
	idpInflight.mu.Lock()
	idpInflight.onDiscoveryStart = nil
	idpInflight.mu.Unlock()
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("in-flight caller err = %v", err)
	}
	if _, err := svc.oidcProvider(context.Background(), idpInflight.server.URL); err != nil {
		t.Fatal(err)
	}
	if got := idpInflight.discoveryHits.Load(); got != 2 {
		t.Fatalf("eviction during in-flight discovery must prevent stale cache population, hits = %d, want 2", got)
	}
}

func TestSSOOIDCCachePreservesSSRFGuardsAndZeroSecretStorage(t *testing.T) {
	entryType := reflect.TypeOf(oidcProviderEntry{})
	for i := range entryType.NumField() {
		f := entryType.Field(i)
		name := strings.ToLower(f.Name)
		typeName := strings.ToLower(f.Type.String())
		if strings.Contains(name, "secret") || strings.Contains(name, "token") || strings.Contains(typeName, "oauth2.config") {
			t.Fatalf("oidcProviderEntry must never store secrets or oauth2.Config: field %s (%s)", f.Name, f.Type)
		}
	}

	loopback := newFakeOIDCServer(t, 0, 0)
	prodSvc := NewSSOService(nil, nil, nil, nil, allowAllLimiter{}, fixedClock(time.Now()), "https://og.test", slog.New(slog.NewTextHandler(io.Discard, nil)), nil, false)
	for _, blocked := range []string{
		loopback.server.URL,
		"https://10.0.0.1",
		"https://169.254.169.254",
	} {
		if _, err := prodSvc.oidcProvider(context.Background(), blocked); err == nil {
			t.Fatalf("production OIDC cache allowed blocked issuer %s", blocked)
		}
	}

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://169.254.169.254/latest/meta-data", http.StatusFound)
	}))
	defer redirector.Close()
	devSvc := NewSSOService(nil, nil, nil, nil, allowAllLimiter{}, fixedClock(time.Now()), "https://og.test", slog.New(slog.NewTextHandler(io.Discard, nil)), nil, true)
	if _, err := devSvc.oidcProvider(context.Background(), redirector.URL); err == nil {
		t.Fatal("OIDC cache allowed redirect to metadata address")
	}

	var underLimitURL string
	underLimit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		pad := strings.Repeat("a", (1<<20)-4096)
		_, _ = fmt.Fprintf(w,
			`{"issuer":%q,"authorization_endpoint":"%s/authorize","token_endpoint":"%s/token","jwks_uri":"%s/jwks","padding":%q}`,
			underLimitURL, underLimitURL, underLimitURL, underLimitURL, pad,
		)
	}))
	underLimitURL = underLimit.URL
	defer underLimit.Close()
	if _, err := devSvc.oidcProvider(context.Background(), underLimit.URL); err != nil {
		t.Fatalf("OIDC cache rejected valid <1 MiB discovery response: %v", err)
	}

	var oversizedURL string
	oversized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		pad := strings.Repeat("a", (1<<20)+64)
		_, _ = fmt.Fprintf(w,
			`{"issuer":%q,"authorization_endpoint":"%s/authorize","token_endpoint":"%s/token","jwks_uri":"%s/jwks","padding":%q}`,
			oversizedURL, oversizedURL, oversizedURL, oversizedURL, pad,
		)
	}))
	oversizedURL = oversized.URL
	defer oversized.Close()
	if _, err := devSvc.oidcProvider(context.Background(), oversized.URL); err == nil {
		t.Fatal("OIDC cache allowed valid-issuer >1 MiB discovery response")
	}
	if len(devSvc.oidcProviders.entries) != 1 {
		t.Fatalf("rejected oversized issuer must never populate cache, len=%d want 1", len(devSvc.oidcProviders.entries))
	}

	var redirectTargetHits atomic.Int64
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectTargetHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"keys":[]}`)
	}))
	defer redirectTarget.Close()

	jwksInitIDP := newFakeOIDCServer(t, 0, 0)
	jwksInitIDP.mu.Lock()
	jwksInitIDP.jwksRedirectURL = redirectTarget.URL
	jwksInitIDP.mu.Unlock()
	initSvc, initProv := newBenchOIDCService(t, jwksInitIDP.server.URL)
	if _, err := initSvc.oidcIdentity(context.Background(), "acme", initProv, sqlc.OidcLoginState{CodeVerifier: "v", Nonce: "n1"}, "n1"); err == nil {
		t.Fatal("initial JWKS fetch must use guarded HTTP client and reject redirects")
	}
	if got := redirectTargetHits.Load(); got != 0 {
		t.Fatalf("redirect target received %d hits during initial JWKS fetch, want 0", got)
	}

	jwksRotIDP := newFakeOIDCServer(t, 0, 0)
	rotSvc, rotProv := newBenchOIDCService(t, jwksRotIDP.server.URL)
	if _, err := rotSvc.oidcIdentity(context.Background(), "acme", rotProv, sqlc.OidcLoginState{CodeVerifier: "v", Nonce: "n1"}, "n1"); err != nil {
		t.Fatalf("initial callback before rotation failed: %v", err)
	}
	jwksRotIDP.rotateKey(t, "key-redirect-test")
	jwksRotIDP.mu.Lock()
	jwksRotIDP.jwksRedirectURL = redirectTarget.URL
	jwksRotIDP.mu.Unlock()
	if _, err := rotSvc.oidcIdentity(context.Background(), "acme", rotProv, sqlc.OidcLoginState{CodeVerifier: "v", Nonce: "n2"}, "n2"); err == nil {
		t.Fatal("rotated JWKS refresh must use guarded HTTP client and reject redirects")
	}
	if got := redirectTargetHits.Load(); got != 0 {
		t.Fatalf("redirect target received %d hits during rotated JWKS refresh, want 0", got)
	}
	if got := jwksRotIDP.jwksHits.Load(); got < 2 {
		t.Fatalf("expected rotated JWKS refresh attempt on IdP, jwksHits = %d", got)
	}
}

type syncMatrixStore struct {
	Store
	mu              sync.Mutex
	txEvents        [][]string
	rollbacks       int
	commits         int
	newDBForAttempt func(events *[]string) sqlc.DBTX
}

func (s *syncMatrixStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	var events []string
	q := sqlc.New(s.newDBForAttempt(&events))
	err := fn(q)
	s.mu.Lock()
	s.txEvents = append(s.txEvents, events)
	if err != nil {
		s.rollbacks++
	} else {
		s.commits++
	}
	s.mu.Unlock()
	return err
}

func TestSSOSyncMembershipBoundaryMatrixUnit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	dbErr := errors.New("db connection reset")

	cases := []struct {
		name           string
		user           sqlc.User
		targetRole     string
		allowCreate    bool
		memberExists   bool
		memberRole     string
		memberStatus   string
		adminCount     int64
		membershipErr  error
		wantRole       string
		wantSSOReason  string
		wantErr        error
		wantTxCount    int
		wantRollbacks  int
		wantLockAdmins int
		wantCreated    bool
		wantUpdated    string
		wantRevokedBG  bool
	}{
		{
			name:           "unchanged active member uses lock-free fast path",
			user:           sqlc.User{ID: "usr_1", Status: "active", Kind: "human"},
			targetRole:     authz.Member,
			memberExists:   true,
			memberRole:     authz.Member,
			memberStatus:   "active",
			wantRole:       authz.Member,
			wantTxCount:    1,
			wantRollbacks:  0,
			wantLockAdmins: 0,
		},
		{
			name:           "unchanged active tenant admin uses lock-free fast path",
			user:           sqlc.User{ID: "usr_1", Status: "active", Kind: "human"},
			targetRole:     authz.TenantAdmin,
			memberExists:   true,
			memberRole:     authz.TenantAdmin,
			memberStatus:   "active",
			wantRole:       authz.TenantAdmin,
			wantTxCount:    1,
			wantRollbacks:  0,
			wantLockAdmins: 0,
		},
		{
			name:           "role promotion member to tenant_admin rolls back and retries slow path",
			user:           sqlc.User{ID: "usr_1", Status: "active", Kind: "human"},
			targetRole:     authz.TenantAdmin,
			memberExists:   true,
			memberRole:     authz.Member,
			memberStatus:   "active",
			adminCount:     1,
			wantRole:       authz.TenantAdmin,
			wantTxCount:    2,
			wantRollbacks:  1,
			wantLockAdmins: 1,
			wantUpdated:    authz.TenantAdmin,
		},
		{
			name:           "role demotion tenant_admin to member with multiple admins demotes and revokes break-glass",
			user:           sqlc.User{ID: "usr_1", Status: "active", Kind: "human"},
			targetRole:     authz.Member,
			memberExists:   true,
			memberRole:     authz.TenantAdmin,
			memberStatus:   "active",
			adminCount:     2,
			wantRole:       authz.Member,
			wantTxCount:    2,
			wantRollbacks:  1,
			wantLockAdmins: 1,
			wantUpdated:    authz.Member,
			wantRevokedBG:  true,
		},
		{
			name:           "role demotion tenant_admin to member preserves last admin",
			user:           sqlc.User{ID: "usr_1", Status: "active", Kind: "human"},
			targetRole:     authz.Member,
			memberExists:   true,
			memberRole:     authz.TenantAdmin,
			memberStatus:   "active",
			adminCount:     1,
			wantRole:       authz.TenantAdmin,
			wantTxCount:    2,
			wantRollbacks:  1,
			wantLockAdmins: 1,
		},
		{
			name:           "missing membership with allowCreate true creates on slow path",
			user:           sqlc.User{ID: "usr_1", Status: "active", Kind: "human"},
			targetRole:     authz.Member,
			allowCreate:    true,
			memberExists:   false,
			wantRole:       authz.Member,
			wantTxCount:    2,
			wantRollbacks:  1,
			wantLockAdmins: 1,
			wantCreated:    true,
		},
		{
			name:           "missing membership with allowCreate false rejects on slow path",
			user:           sqlc.User{ID: "usr_1", Status: "active", Kind: "human"},
			targetRole:     authz.Member,
			allowCreate:    false,
			memberExists:   false,
			wantSSOReason:  "membership_disabled",
			wantTxCount:    2,
			wantRollbacks:  2,
			wantLockAdmins: 1,
		},
		{
			name:           "disabled membership rejects on slow path without resurrecting",
			user:           sqlc.User{ID: "usr_1", Status: "active", Kind: "human"},
			targetRole:     authz.Member,
			allowCreate:    true,
			memberExists:   true,
			memberRole:     authz.Member,
			memberStatus:   "disabled",
			wantSSOReason:  "membership_disabled",
			wantTxCount:    2,
			wantRollbacks:  2,
			wantLockAdmins: 1,
		},
		{
			name:           "disabled user rejected immediately without locks",
			user:           sqlc.User{ID: "usr_1", Status: "disabled", Kind: "human"},
			targetRole:     authz.Member,
			wantSSOReason:  "account_disabled",
			wantTxCount:    1,
			wantRollbacks:  1,
			wantLockAdmins: 0,
		},
		{
			name:           "superadmin rejected immediately without locks",
			user:           sqlc.User{ID: "usr_1", Status: "active", Kind: "human", IsSuperAdmin: true},
			targetRole:     authz.Member,
			wantSSOReason:  "account_disabled",
			wantTxCount:    1,
			wantRollbacks:  1,
			wantLockAdmins: 0,
		},
		{
			name:           "non-human service account rejected immediately without locks",
			user:           sqlc.User{ID: "sa_1", Status: "active", Kind: "service_account"},
			targetRole:     authz.Member,
			wantSSOReason:  "account_disabled",
			wantTxCount:    1,
			wantRollbacks:  1,
			wantLockAdmins: 0,
		},
		{
			name:           "fast path query error does not retry",
			user:           sqlc.User{ID: "usr_1", Status: "active", Kind: "human"},
			targetRole:     authz.Member,
			membershipErr:  dbErr,
			wantErr:        dbErr,
			wantTxCount:    1,
			wantRollbacks:  1,
			wantLockAdmins: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				lockAdminsCalls int
				created         bool
				updatedRole     string
				revokedBG       bool
			)
			st := &syncMatrixStore{
				newDBForAttempt: func(events *[]string) sqlc.DBTX {
					return mockQueryDB{
						queryRow: func(query string, _ ...any) pgx.Row {
							switch {
							case strings.Contains(query, "-- name: GetSSOMembershipForUpdate "):
								*events = append(*events, "membership_lock")
								if tc.membershipErr != nil {
									return funcRow{scan: func(...any) error { return tc.membershipErr }}
								}
								if !tc.memberExists {
									return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
								}
								return funcRow{scan: func(dest ...any) error {
									*dest[0].(*string) = "tnt_1"
									*dest[1].(*string) = tc.user.ID
									*dest[2].(*string) = tc.memberRole
									*dest[3].(*string) = tc.memberStatus
									return nil
								}}
							case strings.Contains(query, "-- name: CreateMembership "):
								*events = append(*events, "create_membership")
								created = true
								return funcRow{scan: func(dest ...any) error {
									*dest[0].(*string) = "tnt_1"
									*dest[1].(*string) = tc.user.ID
									*dest[2].(*string) = tc.targetRole
									*dest[3].(*string) = "active"
									return nil
								}}
							case strings.Contains(query, "-- name: CountActiveTenantAdmins "):
								return funcRow{scan: func(dest ...any) error {
									*dest[0].(*int64) = tc.adminCount
									return nil
								}}
							default:
								t.Fatalf("unexpected queryRow: %s", query)
								return nil
							}
						},
						query: func(query string, _ ...any) (pgx.Rows, error) {
							switch {
							case strings.Contains(query, "-- name: ListProjectRolesOfUser "):
								revokedBG = true
								return emptyRows{}, nil
							case strings.Contains(query, "-- name: ListBreakGlassGrants "):
								return emptyRows{}, nil
							default:
								t.Fatalf("unexpected query: %s", query)
								return nil, nil
							}
						},
						exec: func(query string, args ...any) (pgconn.CommandTag, error) {
							switch {
							case strings.Contains(query, "-- name: LockTenantAdmins "):
								*events = append(*events, "lock_tenant_admins")
								lockAdminsCalls++
							case strings.Contains(query, "-- name: UpdateMembership "):
								*events = append(*events, "update_membership")
								if len(args) >= 3 {
									updatedRole = args[2].(string)
								}
							default:
								t.Fatalf("unexpected exec: %s", query)
							}
							return pgconn.NewCommandTag("OK"), nil
						},
					}
				},
			}
			svc := &SSOService{
				store:  st,
				clock:  fixedClock(now),
				logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			}

			var gotRole string
			err := svc.withSSOMembershipRetry(context.Background(), store.Scope{TenantID: "tnt_1"}, func(q *sqlc.Queries, useSlowPath bool) error {
				var serr error
				gotRole, serr = svc.syncMembershipWithQueries(context.Background(), q, "tnt_1", tc.user, tc.targetRole, tc.allowCreate, useSlowPath)
				return serr
			})

			for txIdx, evs := range st.txEvents {
				seenMemberLock := false
				for _, ev := range evs {
					if ev == "membership_lock" {
						seenMemberLock = true
					}
					if ev == "lock_tenant_admins" && seenMemberLock {
						t.Fatalf("DEADLOCK VIOLATION in tx[%d]: acquired LockTenantAdmins after membership lock (%v)", txIdx, evs)
					}
				}
			}

			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			} else if tc.wantSSOReason != "" {
				var se *SSOError
				if !errors.As(err, &se) || se.Reason != tc.wantSSOReason {
					t.Fatalf("err = %v, want SSOError(%q)", err, tc.wantSSOReason)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected err = %v", err)
				}
				if gotRole != tc.wantRole {
					t.Fatalf("role = %q, want %q", gotRole, tc.wantRole)
				}
			}
			if len(st.txEvents) != tc.wantTxCount {
				t.Fatalf("tx count = %d, want %d (events=%v)", len(st.txEvents), tc.wantTxCount, st.txEvents)
			}
			if st.rollbacks != tc.wantRollbacks {
				t.Fatalf("rollbacks = %d, want %d", st.rollbacks, tc.wantRollbacks)
			}
			if lockAdminsCalls != tc.wantLockAdmins {
				t.Fatalf("LockTenantAdmins calls = %d, want %d", lockAdminsCalls, tc.wantLockAdmins)
			}
			if created != tc.wantCreated {
				t.Fatalf("created = %v, want %v", created, tc.wantCreated)
			}
			if updatedRole != tc.wantUpdated {
				t.Fatalf("updatedRole = %q, want %q", updatedRole, tc.wantUpdated)
			}
			if revokedBG != tc.wantRevokedBG {
				t.Fatalf("revokedBreakGlass = %v, want %v", revokedBG, tc.wantRevokedBG)
			}
		})
	}
}

func TestSSOPutInvalidationWithMockTenantContext(t *testing.T) {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1", SessionID: "ses_1"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Slug: "acme", Role: authz.TenantAdmin})
	idpSrv := newFakeOIDCServer(t, 0, 0)
	var hitsBefore int64
	svc := NewSSOService(
		authTestStore{instanceErrorStore{q: sqlc.New(&ssoPutCacheDB{})}},
		audit.NewRecorder(fixedClock(time.Now())),
		mustSecretBox(t),
		nil,
		allowAllLimiter{},
		fixedClock(time.Now()),
		"https://og.test",
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		nil,
		true,
	)
	if _, err := svc.oidcProvider(context.Background(), idpSrv.server.URL+"/"); err != nil {
		t.Fatal(err)
	}
	hitsBefore = idpSrv.discoveryHits.Load()
	sec := "new-secret-1234"
	if _, err := svc.Put(ctx, SSOConfigInput{
		Protocol:     ssoProtocolOIDC,
		Issuer:       idpSrv.server.URL + "/",
		ClientID:     "client_1",
		ClientSecret: &sec,
		DefaultRole:  authz.Member,
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.oidcProvider(context.Background(), idpSrv.server.URL); err != nil {
		t.Fatal(err)
	}
	if idpSrv.discoveryHits.Load() != hitsBefore+1 {
		t.Fatalf("trailing-slash Put did not evict normalized cache entry: before=%d after=%d", hitsBefore, idpSrv.discoveryHits.Load())
	}
}

func mustSecretBox(t *testing.T) *secret.Box {
	t.Helper()
	b, err := secret.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}
