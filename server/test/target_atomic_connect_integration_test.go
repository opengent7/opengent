//go:build integration

package test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	authorizationv1 "k8s.io/api/authorization/v1"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type countingSandboxDriver struct {
	calls        *atomic.Int32
	allow        *atomic.Bool
	warnings     []string
	strictWarn   string
	customImages bool
	onCheck      func(t sandbox.Target)
}

func (d countingSandboxDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause,
		Hosting: provider.HostingSelfHosted, UserIsolation: true, CustomImage: d.customImages,
	}
}

func (d countingSandboxDriver) Check(_ context.Context, t sandbox.Target) provider.SandboxCheck {
	d.calls.Add(1)
	if d.onCheck != nil {
		d.onCheck(t)
	}
	if !d.allow.Load() || (t.APIKey != "good-secret-key-9xYz" && t.APIKey != "rotated-good-key-7788") {
		return provider.SandboxCheck{Reachable: true, Authorized: false, Error: "401 unauthorized"}
	}
	return provider.SandboxCheck{Reachable: true, Authorized: true, Warnings: append([]string(nil), d.warnings...)}
}

func (d countingSandboxDriver) AccountWarnings() map[string]string {
	if d.strictWarn == "" {
		return nil
	}
	return map[string]string{d.strictWarn: "missing write:registries permission"}
}

type fixedProbeLimiter struct {
	limit int64
	used  atomic.Int64
}

func (l *fixedProbeLimiter) AllowN(_ context.Context, _ string, cost int) (bool, time.Duration, error) {
	if l.used.Add(int64(cost)) > l.limit {
		return false, 30 * time.Second, nil
	}
	return true, 0, nil
}

func waitForBlockedSQL(t *testing.T, sqlPattern string, want int) {
	t.Helper()
	waitForBlockedSQLOn(t, db, sqlPattern, want)
}

func waitForBlockedSQLOn(t *testing.T, targetDB *store.Store, sqlPattern string, want int) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, targetDB.Pool().Config().ConnString())
	if err != nil {
		t.Fatalf("connect observer for pg_stat_activity: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		err := conn.QueryRow(ctx, `
			SELECT count(*)
			FROM pg_stat_activity
			WHERE datname = current_database()
			  AND pid <> pg_backend_pid()
			  AND wait_event_type = 'Lock'
			  AND query LIKE $1
		`, sqlPattern).Scan(&n)
		if err == nil && n >= want {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	var dump []string
	if rows, err := conn.Query(ctx, `
		SELECT coalesce(state, ''), coalesce(wait_event_type, ''), coalesce(wait_event, ''), left(coalesce(query, ''), 160)
		FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid()
	`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var st, wet, we, q string
			if rows.Scan(&st, &wet, &we, &q) == nil {
				dump = append(dump, st+"/"+wet+":"+we+" => "+q)
			}
		}
	}
	t.Fatalf("timed out waiting for %d blocked SQL session(s) matching %q; active=%v", want, sqlPattern, dump)
}

func TestSandboxPreCheckAndAtomicCreate(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.Tunnel.EnrollPublicAddr = "10.1.6.6:8443"
		cfg.Tunnel.HubPublicAddr = "10.1.6.6:8444"
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	var calls atomic.Int32
	var allow atomic.Bool
	allow.Store(false)
	var blockKeyMu sync.Mutex
	var blockOnKey string
	var probeEntered chan struct{}
	var probeRelease chan struct{}

	driverHook := func(st sandbox.Target) {
		blockKeyMu.Lock()
		bk, entered, rel := blockOnKey, probeEntered, probeRelease
		blockKeyMu.Unlock()
		if bk != "" && st.APIKey == bk {
			close(entered)
			<-rel
		}
	}

	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{
		"e2b":         countingSandboxDriver{calls: &calls, allow: &allow, customImages: true, onCheck: driverHook},
		"cubesandbox": countingSandboxDriver{calls: &calls, allow: &allow, customImages: true},
		"space":       countingSandboxDriver{calls: &calls, allow: &allow, customImages: false},
		"daytona":     countingSandboxDriver{calls: &calls, allow: &allow, warnings: []string{"daytona_registry_permission"}, strictWarn: "daytona_registry_permission"},
	})

	e2bCfg := map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:3000/v1",
		"sandbox_url": "http://10.0.0.5:3002", "max_concurrency": 5,
	}
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": "bad-key"},
	}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": "bad-key"},
	}, bearer(w.super), tenantHeader("platform-pool")), http.StatusNotFound, "NOT_FOUND")

	for _, badURL := range []string{"http://10.0.0.5:3000?leak=1", "http://10.0.0.5:3000#frag"} {
		expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
			"sandbox":    map[string]any{"driver": "e2b", "hosting": "self-hosted", "endpoint": badURL, "max_concurrency": 5},
			"credential": map[string]any{"api_key": "good-secret-key-9xYz"},
		}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": "   \t "},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "ws-key", "type": "sandbox", "sandbox": e2bCfg,
		"sandbox_credential": map[string]any{"api_key": "   "},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": map[string]any{
			"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://169.254.169.254", "max_concurrency": 5,
		},
		"credential": map[string]any{"api_key": "good-secret-key-9xYz"},
	}, bearer(w.adminA), h), http.StatusBadRequest, "ADDRESS_NOT_ALLOWED")
	if calls.Load() != 0 {
		t.Fatalf("invalid/metadata requests must not probe upstream, got %d calls", calls.Load())
	}

	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": map[string]any{
			"driver": "e2b", "hosting": "saas", "endpoint": "https://api.e2b.app", "max_concurrency": 5,
			"region": "us-east", "data_processor": "E2B", "acknowledge_data_processing": true,
		},
		"credential": map[string]any{"api_key": "good-secret-key-9xYz"},
	}, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")

	const secretKey = "good-secret-key-9xYz"
	const badKey = "bad-secret-key-0000"
	idem := func(k string) opt { return func(r *http.Request) { r.Header.Set("Idempotency-Key", k) } }
	r := c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": badKey},
	}, bearer(w.adminA), h, idem("probe-reuse-key"))
	expect(t, r, http.StatusOK, "")
	if r.body["ok"] != false || r.body["reachable"] != true || r.body["authorized"] != false {
		t.Fatalf("unexpected failed pre-check response: %v", r.body)
	}
	if list := c.do(http.MethodGet, "/targets", nil, bearer(w.adminA), h); len(list.body["items"].([]any)) != 0 {
		t.Fatalf("pre-check must not create targets, got %v", list.body["items"])
	}

	allow.Store(true)
	r = c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h, idem("probe-reuse-key"))
	expect(t, r, http.StatusOK, "")
	if r.body["ok"] != true {
		t.Fatalf("expected live ok=true without stale replay, got %v", r.body)
	}
	warns, _ := r.body["warnings"].([]any)
	if len(warns) != 1 || warns[0] != "platform_entry_private" {
		t.Fatalf("expected platform_entry_private warning, got %v", r.body)
	}
	if auditCount(t, "checkSandboxDriver", "", "success") < 2 {
		t.Fatal("checkSandboxDriver must be audited")
	}

	callsBefore := calls.Load()
	failCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-fail", "type": "sandbox",
		"sandbox":            e2bCfg,
		"sandbox_credential": map[string]any{"api_key": badKey},
		"visibility":         map[string]any{"mode": "projects", "project_ids": []string{w.p1}},
	}, bearer(w.adminA), h)
	expect(t, failCreate, http.StatusBadRequest, "INVALID_ARGUMENT")
	details := failCreate.body["error"].(map[string]any)["details"].(map[string]any)
	checkDetail := details["check"].(map[string]any)
	if details["field"] != "sandbox_credential" || checkDetail["ok"] != false || checkDetail["reachable"] != true {
		t.Fatalf("unexpected failed create details: %v", details)
	}
	if calls.Load() != callsBefore+1 {
		t.Fatalf("expected 1 probe on failed create, got %d", calls.Load()-callsBefore)
	}
	if list := c.do(http.MethodGet, "/targets", nil, bearer(w.adminA), h); len(list.body["items"].([]any)) != 0 {
		t.Fatalf("failed atomic create must not leave orphan targets: %v", list.body["items"])
	}
	if auditCount(t, "createTarget", "", "success") < 1 {
		t.Fatal("failed atomic create probe must leave an audit entry")
	}

	callsBefore = calls.Load()
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-cross-tenant", "type": "sandbox",
		"sandbox":            e2bCfg,
		"sandbox_credential": map[string]any{"api_key": secretKey},
		"visibility":         map[string]any{"mode": "projects", "project_ids": []string{w.pB}},
	}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	if calls.Load() != callsBefore {
		t.Fatalf("cross-tenant visibility must fail before probing, got %d probes", calls.Load()-callsBefore)
	}

	callsBefore = calls.Load()
	okCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-atomic", "type": "sandbox",
		"sandbox":            e2bCfg,
		"sandbox_credential": map[string]any{"api_key": secretKey},
		"visibility":         map[string]any{"mode": "projects", "project_ids": []string{w.p1}},
	}, bearer(w.adminA), h)
	expect(t, okCreate, http.StatusCreated, "")
	if calls.Load() != callsBefore+1 {
		t.Fatalf("expected exactly 1 probe on atomic create, got %d", calls.Load()-callsBefore)
	}
	targetID := okCreate.str("id")
	sb := okCreate.body["sandbox"].(map[string]any)
	if okCreate.str("status") != "ready" || okCreate.str("visibility") != "projects" || sb["key_last4"] != "9xYz" || sb["endpoint"] != "http://10.0.0.5:3000/v1" {
		t.Fatalf("unexpected atomic created target: %v", okCreate.body)
	}
	pids := okCreate.body["project_ids"].([]any)
	if len(pids) != 1 || pids[0] != w.p1 {
		t.Fatalf("expected atomic project_ids [%s], got %v", w.p1, pids)
	}
	if sb["check"].(map[string]any)["ok"] != true {
		t.Fatalf("expected saved check ok=true, got %v", sb["check"])
	}
	rawResp, _ := json.Marshal(okCreate.body)
	if strings.Contains(string(rawResp), "good-secret-key") {
		t.Fatal("create response must never echo plaintext api_key")
	}

	callsBefore = calls.Load()
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-atomic", "type": "sandbox",
		"sandbox":            e2bCfg,
		"sandbox_credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	if calls.Load() != callsBefore {
		t.Fatalf("duplicate name must fail before probing, got %d probes", calls.Load()-callsBefore)
	}

	expect(t, c.do(http.MethodPut, "/targets/"+targetID+"/sandbox-credential", map[string]any{
		"api_key": "   ",
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	rotFail := c.do(http.MethodPut, "/targets/"+targetID+"/sandbox-credential", map[string]any{
		"api_key": badKey,
	}, bearer(w.adminA), h)
	expect(t, rotFail, http.StatusBadRequest, "INVALID_ARGUMENT")
	rotDetails := rotFail.body["error"].(map[string]any)["details"].(map[string]any)
	if rotDetails["field"] != "api_key" || rotDetails["check"].(map[string]any)["ok"] != false {
		t.Fatalf("PUT rotation failure must map SandboxCheck DTO: %v", rotDetails)
	}

	probeEntered = make(chan struct{})
	probeRelease = make(chan struct{})
	blockKeyMu.Lock()
	blockOnKey = secretKey
	blockKeyMu.Unlock()

	var verifyResp response
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		verifyResp = c.do(http.MethodPost, "/targets/"+targetID+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	}()
	<-probeEntered
	rotOK := c.do(http.MethodPut, "/targets/"+targetID+"/sandbox-credential", map[string]any{
		"api_key": "rotated-good-key-7788",
	}, bearer(w.adminA), h)
	expect(t, rotOK, http.StatusOK, "")
	if rotOK.str("key_last4") != "7788" {
		t.Fatalf("expected rotated key_last4 7788, got %v", rotOK.body)
	}
	allow.Store(false)
	close(probeRelease)
	wg.Wait()
	blockKeyMu.Lock()
	blockOnKey = ""
	blockKeyMu.Unlock()
	expect(t, verifyResp, http.StatusOK, "")
	afterRace := c.do(http.MethodGet, "/targets/"+targetID, nil, bearer(w.adminA), h)
	expect(t, afterRace, http.StatusOK, "")
	afterSB := afterRace.body["sandbox"].(map[string]any)
	if afterRace.str("status") != "ready" || afterSB["key_last4"] != "7788" || afterSB["check"].(map[string]any)["ok"] != true {
		t.Fatalf("stale verify overwrote rotated credential health: %v", afterRace.body)
	}
	allow.Store(true)

	var leaked int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE params_digest::text LIKE '%secret-key%' OR params_digest::text LIKE '%rotated-good-key%' OR params_digest::text LIKE '%leak=1%'`).Scan(&leaked)
	}); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("audit_logs leaked secret or query param (%d rows)", leaked)
	}

	var planID string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT plan_id FROM tenants WHERE id = $1`, w.tenantA).Scan(&planID)
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": true}, bearer(w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": false}, bearer(w.super))
	})
	daytonaStrict := map[string]any{
		"driver": "daytona", "hosting": "saas", "endpoint": "https://app.daytona.io/api", "max_concurrency": 2,
		"region": "us", "data_processor": "Daytona Platforms Inc.", "acknowledge_data_processing": true,
		"settings": map[string]any{"strict_account_checks": true},
	}
	strictCheck := c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": daytonaStrict, "credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h)
	expect(t, strictCheck, http.StatusOK, "")
	if strictCheck.body["ok"] != false || !strings.HasPrefix(strictCheck.str("error"), "daytona_registry_permission:") {
		t.Fatalf("strict pre-check must fail with reason, got %v", strictCheck.body)
	}
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "daytona-strict-fail", "type": "sandbox",
		"sandbox":            daytonaStrict,
		"sandbox_credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	saasCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-saas", "type": "sandbox",
		"sandbox": map[string]any{
			"driver": "e2b", "hosting": "saas", "endpoint": "https://api.e2b.app", "max_concurrency": 2,
			"region": "us-east", "data_processor": "E2B", "acknowledge_data_processing": true,
		},
		"sandbox_credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h)
	expect(t, saasCreate, http.StatusCreated, "")
	saasID := saasCreate.str("id")
	expect(t, c.do(http.MethodPatch, "/targets/"+saasID, map[string]any{
		"sandbox": map[string]any{"region": "eu-west"},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/targets/"+saasID, map[string]any{
		"sandbox": map[string]any{"region": "eu-west", "acknowledge_data_processing": true},
	}, bearer(w.adminA), h), http.StatusOK, "")

	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "pool-bad-vis", "type": "docker",
		"visibility": map[string]any{"mode": "projects", "project_ids": []string{w.p1}},
	}, bearer(w.super), tenantHeader("platform-pool")), http.StatusBadRequest, "INVALID_ARGUMENT")

	built.Targets.SetProbeLimiter(&fixedProbeLimiter{limit: 1})
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h), http.StatusTooManyRequests, "RATE_LIMITED")
	expect(t, c.do(http.MethodPatch, "/targets/"+targetID, map[string]any{
		"sandbox": map[string]any{"options": map[string]any{"session_cap": "12h"}},
	}, bearer(w.adminA), h), http.StatusTooManyRequests, "RATE_LIMITED")

	built.Targets.SetProbeLimiter(nil)
	probeEntered = make(chan struct{})
	probeRelease = make(chan struct{})
	blockKeyMu.Lock()
	blockOnKey = "rotated-good-key-7788"
	blockKeyMu.Unlock()

	var optVerifyResp response
	wg.Add(1)
	go func() {
		defer wg.Done()
		optVerifyResp = c.do(http.MethodPost, "/targets/"+targetID+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	}()
	<-probeEntered
	blockKeyMu.Lock()
	blockOnKey = ""
	blockKeyMu.Unlock()
	expect(t, c.do(http.MethodPatch, "/targets/"+targetID, map[string]any{
		"sandbox": map[string]any{"options": map[string]any{"session_cap": "12h"}},
	}, bearer(w.adminA), h), http.StatusOK, "")
	allow.Store(false)
	close(probeRelease)
	wg.Wait()
	expect(t, optVerifyResp, http.StatusOK, "")
	afterOptRace := c.do(http.MethodGet, "/targets/"+targetID, nil, bearer(w.adminA), h)
	expect(t, afterOptRace, http.StatusOK, "")
	if afterOptRace.str("status") != "ready" {
		t.Fatalf("stale verify overwrote health after options change: %v", afterOptRace.body)
	}
	allow.Store(true)

	probeEntered = make(chan struct{})
	probeRelease = make(chan struct{})
	blockKeyMu.Lock()
	blockOnKey = "rotated-good-key-7788"
	blockKeyMu.Unlock()

	var optRaceResp response
	wg.Add(1)
	go func() {
		defer wg.Done()
		optRaceResp = c.do(http.MethodPatch, "/targets/"+targetID, map[string]any{
			"sandbox": map[string]any{
				"endpoint": "http://10.0.0.5:3000/v1",
				"options":  map[string]any{"session_cap": "24h"},
			},
		}, bearer(w.adminA), h)
	}()
	<-probeEntered
	blockKeyMu.Lock()
	blockOnKey = ""
	blockKeyMu.Unlock()

	expect(t, c.do(http.MethodPatch, "/targets/"+targetID, map[string]any{
		"sandbox": map[string]any{"endpoint": "http://10.0.0.9:3000/v1"},
	}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/targets/"+targetID+"/sandbox-credential", map[string]any{
		"api_key": secretKey,
	}, bearer(w.adminA), h), http.StatusOK, "")

	close(probeRelease)
	wg.Wait()
	expect(t, optRaceResp, http.StatusConflict, "CONFLICT")
	afterDestRace := c.do(http.MethodGet, "/targets/"+targetID, nil, bearer(w.adminA), h)
	expect(t, afterDestRace, http.StatusOK, "")
	afterDestSB := afterDestRace.body["sandbox"].(map[string]any)
	if afterDestSB["endpoint"] != "http://10.0.0.9:3000/v1" || afterDestSB["key_last4"] != "9xYz" || afterDestRace.str("status") != "ready" {
		t.Fatalf("stale options PATCH overwrote concurrent endpoint/credential update: %v", afterDestRace.body)
	}

	credlessCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-credless-race", "type": "sandbox", "sandbox": e2bCfg,
	}, bearer(w.adminA), h)
	expect(t, credlessCreate, http.StatusCreated, "")
	credlessID := credlessCreate.str("id")

	credTxReady := make(chan struct{})
	commitCredTx := make(chan struct{})
	var closeCommitCredTx sync.Once
	releaseCredTx := func() { closeCommitCredTx.Do(func() { close(commitCredTx) }) }
	defer releaseCredTx()
	credTxDone := make(chan struct{})
	var credTxErr error
	go func() {
		defer close(credTxDone)
		credTxErr = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: w.tenantA, ID: credlessID}); err != nil {
				return err
			}
			cur, err := q.GetTargetSandboxConfigForUpdate(ctx, sqlc.GetTargetSandboxConfigForUpdateParams{
				TenantID: w.tenantA, TargetID: credlessID,
			})
			if err != nil {
				return err
			}
			if _, err := q.UpdateTargetSandboxConfig(ctx, sqlc.UpdateTargetSandboxConfigParams{
				TenantID: w.tenantA, TargetID: credlessID,
				Driver: cur.Driver, Hosting: cur.Hosting, Endpoint: "http://10.0.0.9:3000/v1",
				SandboxUrl: cur.SandboxUrl, EgressPolicy: cur.EgressPolicy, Region: cur.Region,
				DataProcessor: cur.DataProcessor, MaxConcurrency: cur.MaxConcurrency,
				Options: cur.Options, Settings: cur.Settings, EgressMode: cur.EgressMode,
			}); err != nil {
				return err
			}
			if _, err := q.SetTargetSandboxCredential(ctx, sqlc.SetTargetSandboxCredentialParams{
				TenantID:      w.tenantA,
				TargetID:      credlessID,
				CredentialEnc: []byte("sealed-cred-placeholder"),
				KeyLast4:      "9xYz",
				CheckResult:   []byte(`{"reachable":true,"authorized":true,"checked_at":"2026-12-08T00:00:00Z"}`),
				CheckedAt:     pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
				Healthy:       true,
			}); err != nil {
				return err
			}
			close(credTxReady)
			<-commitCredTx
			return nil
		})
	}()
	select {
	case <-credTxReady:
	case <-credTxDone:
		t.Fatalf("concurrent credential transaction ended before acquiring its locks: %v", credTxErr)
	}

	var credlessPatchResp response
	credlessDone := make(chan struct{})
	go func() {
		defer close(credlessDone)
		credlessPatchResp = c.do(http.MethodPatch, "/targets/"+credlessID, map[string]any{
			"sandbox": map[string]any{
				"endpoint": "http://10.0.0.5:3000/v1",
				"options":  map[string]any{"session_cap": "24h"},
			},
		}, bearer(w.adminA), h)
	}()
	waitForBlockedSQL(t, "%-- name: LockTarget%FOR UPDATE%", 1)
	releaseCredTx()
	<-credTxDone
	if credTxErr != nil {
		t.Fatalf("concurrent credless endpoint+credential commit tx failed: %v", credTxErr)
	}
	<-credlessDone
	expect(t, credlessPatchResp, http.StatusConflict, "CONFLICT")
	afterCredlessRace := c.do(http.MethodGet, "/targets/"+credlessID, nil, bearer(w.adminA), h)
	expect(t, afterCredlessRace, http.StatusOK, "")
	afterCredlessSB := afterCredlessRace.body["sandbox"].(map[string]any)
	if afterCredlessSB["endpoint"] != "http://10.0.0.9:3000/v1" || afterCredlessSB["key_last4"] != "9xYz" || afterCredlessRace.str("status") != "ready" {
		t.Fatalf("stale credless PATCH overwrote concurrent endpoint/credential update: %v", afterCredlessRace.body)
	}
}

func TestPGTargetProbeBudgetMultiReplica(t *testing.T) {
	c, _ := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	clk := clocktest.New(time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC))
	replicaA := service.NewPGTargetProbeBudget(db, clk)
	replicaB := service.NewPGTargetProbeBudget(db, clk)
	ctx := context.Background()

	var releases []func()
	for i := range 2 {
		rel, err := replicaA.Acquire(ctx, w.tenantA)
		if err != nil {
			t.Fatalf("replicaA slot %d failed: %v", i, err)
		}
		releases = append(releases, rel)
	}
	for i := range 2 {
		rel, err := replicaB.Acquire(ctx, w.tenantA)
		if err != nil {
			t.Fatalf("replicaB slot %d failed: %v", i, err)
		}
		releases = append(releases, rel)
	}
	if _, err := replicaA.Acquire(ctx, w.tenantA); err == nil {
		t.Fatal("expected cross-replica concurrency cap on 5th probe")
	} else {
		var e *errs.Error
		if !errors.As(err, &e) || e.Code != errs.CodeRateLimited {
			t.Fatalf("expected RATE_LIMITED, got %v", err)
		}
	}
	relB, err := replicaB.Acquire(ctx, w.tenantB)
	if err != nil {
		t.Fatalf("tenant B should not be blocked by tenant A: %v", err)
	}
	relB()

	for _, rel := range releases {
		rel()
	}
	for i := range 16 {
		budget := replicaA
		if i%2 == 1 {
			budget = replicaB
		}
		rel, err := budget.Acquire(ctx, w.tenantA)
		if err != nil {
			t.Fatalf("probe %d/20 failed unexpectedly: %v", i+5, err)
		}
		rel()
	}
	if _, err := replicaB.Acquire(ctx, w.tenantA); err == nil {
		t.Fatal("expected cross-replica minute rate limit on 21st probe")
	}
	clk.Advance(61 * time.Second)
	relAfter, err := replicaA.Acquire(ctx, w.tenantA)
	if err != nil {
		t.Fatalf("expected probe to succeed after window reset: %v", err)
	}
	relAfter()

	prodBudget := service.NewPGTargetProbeBudget(db, nil)
	lockHeld := make(chan struct{})
	releaseLock := make(chan struct{})
	var closeReleaseLock sync.Once
	unlockBucket := func() { closeReleaseLock.Do(func() { close(releaseLock) }) }
	defer unlockBucket()
	lockDone := make(chan struct{})
	var lockReleaseDBTime time.Time
	var lockErr error
	go func() {
		defer close(lockDone)
		lockErr = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if err := q.EnsureTargetProbeBucket(ctx, sqlc.EnsureTargetProbeBucketParams{TenantID: w.tenantB, WindowStart: pgtype.Timestamptz{Time: time.Unix(0, 0).UTC(), Valid: true}}); err != nil {
				return err
			}
			if _, err := q.GetTargetProbeBucketForUpdate(ctx, w.tenantB); err != nil {
				return err
			}
			close(lockHeld)
			<-releaseLock
			var ts pgtype.Timestamptz
			if err := tx.QueryRow(ctx, `SELECT clock_timestamp()::timestamptz`).Scan(&ts); err != nil {
				return err
			}
			lockReleaseDBTime = ts.Time.UTC()
			return nil
		})
	}()
	<-lockHeld
	var (
		relDB   func()
		acqErr  error
		acqDone = make(chan struct{})
	)
	go func() {
		defer close(acqDone)
		relDB, acqErr = prodBudget.Acquire(ctx, w.tenantB)
	}()
	waitForBlockedSQL(t, "%-- name: GetTargetProbeBucketForUpdate%FOR UPDATE%", 1)
	time.Sleep(1 * time.Second)
	unlockBucket()
	<-lockDone
	if lockErr != nil {
		t.Fatalf("bucket lock holder tx failed: %v", lockErr)
	}
	<-acqDone
	if acqErr != nil {
		t.Fatalf("DB-clock Acquire after row lock wait failed: %v", acqErr)
	}
	defer relDB()
	var leaseExpiresAt time.Time
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT expires_at FROM target_probe_leases WHERE tenant_id = $1`, w.tenantB).Scan(&leaseExpiresAt)
	}); err != nil {
		t.Fatalf("read persisted probe lease: %v", err)
	}
	remaining := leaseExpiresAt.UTC().Sub(lockReleaseDBTime)
	if remaining < 45*time.Second-100*time.Millisecond || remaining > 47*time.Second {
		t.Fatalf("probe lease expiry must use post-lock clock_timestamp(), not tx start now(): remaining=%v (lease=%v, lockReleased=%v)",
			remaining, leaseExpiresAt.UTC(), lockReleaseDBTime)
	}
}

func TestK8sPreCheckAndAtomicCreate(t *testing.T) {
	const token = "eyJhbGciOiJSUzI1NiJ9.atomic-k8s-secret-token-Ab9Z"
	const rotatedToken = "eyJhbGciOiJSUzI1NiJ9.rotated-k8s-secret-token-Xy12"
	var allowAll atomic.Bool
	var tunnelSecret atomic.Bool
	var blockMu sync.Mutex
	var blockOnAuth string
	var k8sProbeEntered chan struct{}
	var k8sProbeRelease chan struct{}
	var failOldToken atomic.Bool

	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.URL.Path == "/version" {
			blockMu.Lock()
			ba, ent, rel := blockOnAuth, k8sProbeEntered, k8sProbeRelease
			blockMu.Unlock()
			if ba != "" && auth == ba {
				close(ent)
				<-rel
			}
		}
		if auth != "Bearer "+token && auth != "Bearer "+rotatedToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if auth == "Bearer "+token && failOldToken.Load() {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"31","gitVersion":"v1.31.2"}`)
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			var review authorizationv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			a := review.Spec.ResourceAttributes
			review.Status.Allowed = allowAll.Load() || a.Resource != "daemonsets" || a.Verb != "create"
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
			var review authorizationv1.SubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			review.Status.Allowed = tunnelSecret.Load()
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/storageclasses"):
			_, _ = io.WriteString(w, `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[{"metadata":{"name":"local-path"},"provisioner":"x"}]}`)
		case strings.HasSuffix(r.URL.Path, "/runtimeclasses"):
			_, _ = io.WriteString(w, `{"kind":"RuntimeClassList","apiVersion":"node.k8s.io/v1","items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}))

	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Mode = config.ModeProduction
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	built.Targets.SetCustomImagesEnabled(true)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	expect(t, c.do(http.MethodGet, "/k8s-rbac", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/k8s-rbac", nil, bearer(w.super), tenantHeader("platform-pool")), http.StatusNotFound, "NOT_FOUND")
	rbac := c.do(http.MethodGet, "/k8s-rbac", nil, bearer(w.adminA), h)
	expect(t, rbac, http.StatusOK, "")
	if !strings.Contains(rbac.str("manifest"), "kind: ClusterRole") || !strings.Contains(rbac.str("manifest"), "opengent-platform") {
		t.Fatalf("unexpected pre-create rbac manifest: %v", rbac.body)
	}

	cred := map[string]any{"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": token}
	expect(t, c.do(http.MethodPost, "/k8s-credential:check", map[string]any{
		"kind": "kubeconfig", "kubeconfig": "{not-yaml",
	}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/k8s-credential:check", cred, bearer(w.super), tenantHeader("platform-pool")), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/k8s-credential:check", cred, bearer(w.adminA), h), http.StatusBadRequest, "ADDRESS_NOT_ALLOWED")
	built.Targets.SetBlockLoopback(false)
	expectInvalidField(t, c.do(http.MethodPost, "/k8s-credential:check", map[string]any{
		"kind": "token", "api_server": api.URL + "?token=leak", "ca_pem": caPEM, "token": token,
	}, bearer(w.adminA), h), "api_server")
	expectInvalidField(t, c.do(http.MethodPost, "/k8s-credential:check", map[string]any{
		"kind": "token", "api_server": api.URL, "token": token,
	}, bearer(w.adminA), h), "ca_pem")
	expectInvalidField(t, c.do(http.MethodPost, "/k8s-credential:check", map[string]any{
		"kind": "token", "api_server": api.URL, "token": token, "insecure_skip_tls_verify": true,
	}, bearer(w.adminA), h), "insecure_skip_tls_verify")

	idem := func(k string) opt { return func(r *http.Request) { r.Header.Set("Idempotency-Key", k) } }
	chk := c.do(http.MethodPost, "/k8s-credential:check", cred, bearer(w.adminA), h, idem("k8s-probe"))
	expect(t, chk, http.StatusOK, "")
	if chk.body["ok"] != false || chk.body["reachable"] != true {
		t.Fatalf("expected missing-permission k8s check, got %v", chk.body)
	}
	if missing := chk.body["missing"].([]any); len(missing) != 1 || missing[0] != "create daemonsets.apps in opengent-system" {
		t.Fatalf("unexpected missing permissions: %v", missing)
	}

	failCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-direct-fail", "type": "kubernetes", "access_mode": "api",
		"k8s_credential": cred,
		"visibility":     map[string]any{"mode": "projects", "project_ids": []string{w.p1}},
	}, bearer(w.adminA), h)
	expect(t, failCreate, http.StatusBadRequest, "INVALID_ARGUMENT")
	details := failCreate.body["error"].(map[string]any)["details"].(map[string]any)
	if details["field"] != "k8s_credential" || details["check"].(map[string]any)["ok"] != false {
		t.Fatalf("unexpected k8s failed create details: %v", details)
	}
	if list := c.do(http.MethodGet, "/targets", nil, bearer(w.adminA), h); len(list.body["items"].([]any)) != 0 {
		t.Fatalf("failed atomic k8s create must not leave orphan targets: %v", list.body["items"])
	}

	allowAll.Store(true)
	chk2 := c.do(http.MethodPost, "/k8s-credential:check", cred, bearer(w.adminA), h, idem("k8s-probe"))
	expect(t, chk2, http.StatusOK, "")
	if chk2.body["ok"] != true {
		t.Fatalf("expected live k8s check ok=true, got %v", chk2.body)
	}
	if ws := chk2.body["warnings"].([]any); len(ws) != 1 || ws[0].(map[string]any)["code"] != k8s.WarningCustomImagePullSecret {
		t.Fatalf("expected custom_image_pull_secret warning, got %v", ws)
	}

	okCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-direct-ok", "type": "kubernetes", "access_mode": "api",
		"k8s_credential": cred,
		"visibility":     map[string]any{"mode": "projects", "project_ids": []string{w.p1}},
	}, bearer(w.adminA), h)
	expect(t, okCreate, http.StatusCreated, "")
	targetID := okCreate.str("id")
	if okCreate.str("status") != "pending" || okCreate.str("visibility") != "projects" || okCreate.str("access_mode") != "api" {
		t.Fatalf("unexpected atomic k8s target: %v", okCreate.body)
	}
	countWarnNotices := func() int {
		n := 0
		for _, typ := range notificationTypes(t, c, w.adminA) {
			if typ == "k8s.custom.image.permission.missing" {
				n++
			}
		}
		return n
	}
	if got := countWarnNotices(); got != 1 {
		t.Fatalf("expected 1 initial custom_image_pull_secret notification on atomic create, got %d", got)
	}
	var k8sRow sqlc.ListK8sAPITargetsRow
	if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListK8sAPITargets(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.ID == targetID {
				k8sRow = r
				return nil
			}
		}
		return pgx.ErrNoRows
	}); err != nil {
		t.Fatal(err)
	}
	parsedForRecheck, err := k8s.Parse(k8s.Credential{Kind: k8s.CredentialToken, APIServer: api.URL, CAPEM: caPEM, Token: token}, false)
	if err != nil {
		t.Fatal(err)
	}
	if healthy, err := built.Targets.RecheckK8sCredential(ctx, k8sRow, parsedForRecheck); err != nil || !healthy {
		t.Fatalf("recheck failed: %v %v", healthy, err)
	}
	if got := countWarnNotices(); got != 1 {
		t.Fatalf("recheck must not duplicate initial warning notification, got %d", got)
	}

	rotFail := c.do(http.MethodPut, "/targets/"+targetID+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": "wrong-token-0000",
	}, bearer(w.adminA), h)
	expect(t, rotFail, http.StatusBadRequest, "INVALID_ARGUMENT")
	rotCheck := rotFail.body["error"].(map[string]any)["details"].(map[string]any)["check"].(map[string]any)
	if rotCheck["ok"] != false || rotCheck["missing"] == nil || rotCheck["storage_classes"] == nil || rotCheck["runtime_classes"] == nil {
		t.Fatalf("PUT rotation failure must return full K8sCredentialCheck DTO with non-nil arrays: %v", rotCheck)
	}

	k8sProbeEntered = make(chan struct{})
	k8sProbeRelease = make(chan struct{})
	blockMu.Lock()
	blockOnAuth = "Bearer " + token
	blockMu.Unlock()

	var k8sVerifyResp response
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		k8sVerifyResp = c.do(http.MethodPost, "/targets/"+targetID+"/k8s-credential:verify", nil, bearer(w.adminA), h)
	}()
	<-k8sProbeEntered
	rotOK := c.do(http.MethodPut, "/targets/"+targetID+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": rotatedToken,
	}, bearer(w.adminA), h)
	expect(t, rotOK, http.StatusOK, "")
	if rotOK.str("token_last4") != "Xy12" {
		t.Fatalf("expected rotated token_last4 Xy12, got %v", rotOK.body)
	}
	failOldToken.Store(true)
	close(k8sProbeRelease)
	wg.Wait()
	blockMu.Lock()
	blockOnAuth = ""
	blockMu.Unlock()
	expect(t, k8sVerifyResp, http.StatusOK, "")

	gotCred := c.do(http.MethodGet, "/targets/"+targetID+"/k8s-credential", nil, bearer(w.adminA), h)
	expect(t, gotCred, http.StatusOK, "")
	if gotCred.str("token_last4") != "Xy12" || gotCred.body["check"].(map[string]any)["ok"] != true {
		t.Fatalf("stale k8s verify overwrote rotated credential health: %v", gotCred.body)
	}

	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-agent-bad", "type": "kubernetes", "access_mode": "agent", "k8s_credential": cred,
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	if auditCount(t, "checkK8sCredential", "", "success") < 2 {
		t.Fatal("checkK8sCredential must be audited")
	}
	var leaked int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE params_digest::text LIKE '%atomic-k8s-secret-token%' OR params_digest::text LIKE '%rotated-k8s-secret-token%'`).Scan(&leaked)
	}); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("audit_logs leaked k8s token (%d rows)", leaked)
	}

	emptyTarget := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-empty-race", "type": "kubernetes", "access_mode": "api",
	}, bearer(w.adminA), h)
	expect(t, emptyTarget, http.StatusCreated, "")
	emptyID := emptyTarget.str("id")

	txReady := make(chan struct{})
	commitTx := make(chan struct{})
	var closeCommitTx sync.Once
	releaseK8sTx := func() { closeCommitTx.Do(func() { close(commitTx) }) }
	defer releaseK8sTx()
	txDone := make(chan struct{})
	var txErr error
	go func() {
		defer close(txDone)
		txErr = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: w.tenantA, ID: emptyID}); err != nil {
				return err
			}
			if _, err := q.UpsertTargetK8sCredential(ctx, sqlc.UpsertTargetK8sCredentialParams{
				TargetID:      emptyID,
				TenantID:      w.tenantA,
				Kind:          k8s.CredentialToken,
				ApiServer:     api.URL,
				TokenLast4:    "Xy12",
				Insecure:      false,
				CredentialEnc: []byte("sealed-healthy-placeholder"),
				CheckResult:   []byte(`{"ok":true,"reachable":true,"missing":[],"storage_classes":[],"runtime_classes":[],"warnings":[],"checked_at":"2026-12-08T00:00:00Z"}`),
				CheckedAt:     pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
				CreatedBy:     pgtype.Text{},
				Healthy:       true,
			}); err != nil {
				return err
			}
			close(txReady)
			<-commitTx
			return nil
		})
	}()
	<-txReady

	var rBad response
	badDone := make(chan struct{})
	go func() {
		defer close(badDone)
		rBad = c.do(http.MethodPut, "/targets/"+emptyID+"/k8s-credential", map[string]any{
			"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": "bad-token-race-0000",
		}, bearer(w.adminA), h)
	}()
	waitForBlockedSQL(t, "%-- name: LockTarget%FOR UPDATE%", 1)
	releaseK8sTx()
	<-txDone
	if txErr != nil {
		t.Fatalf("concurrent healthy commit tx failed: %v", txErr)
	}
	<-badDone
	expect(t, rBad, http.StatusBadRequest, "INVALID_ARGUMENT")
	finalEmpty := c.do(http.MethodGet, "/targets/"+emptyID+"/k8s-credential", nil, bearer(w.adminA), h)
	expect(t, finalEmpty, http.StatusOK, "")
	if finalEmpty.str("token_last4") != "Xy12" || finalEmpty.body["check"].(map[string]any)["ok"] != true {
		t.Fatalf("concurrent first PUT left unhealthy credential: %v", finalEmpty.body)
	}

	emptyTarget2 := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-empty-warn-race", "type": "kubernetes", "access_mode": "api",
	}, bearer(w.adminA), h)
	expect(t, emptyTarget2, http.StatusCreated, "")
	emptyID2 := emptyTarget2.str("id")
	tunnelSecret.Store(false)
	noticesBeforeFirstPut := countWarnNotices()

	putGateHeld := make(chan struct{})
	putGateRelease := make(chan struct{})
	var closePutGate sync.Once
	unlockPutGate := func() { closePutGate.Do(func() { close(putGateRelease) }) }
	defer unlockPutGate()
	putGateDone := make(chan struct{})
	go func() {
		defer close(putGateDone)
		_ = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: w.tenantA, ID: emptyID2}); err != nil {
				return err
			}
			close(putGateHeld)
			<-putGateRelease
			return nil
		})
	}()
	<-putGateHeld
	var p1, p2 response
	var putWG sync.WaitGroup
	putWG.Add(2)
	go func() {
		defer putWG.Done()
		p1 = c.do(http.MethodPut, "/targets/"+emptyID2+"/k8s-credential", map[string]any{
			"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": rotatedToken,
		}, bearer(w.adminA), h)
	}()
	go func() {
		defer putWG.Done()
		p2 = c.do(http.MethodPut, "/targets/"+emptyID2+"/k8s-credential", map[string]any{
			"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": rotatedToken,
		}, bearer(w.adminA), h)
	}()
	waitForBlockedSQL(t, "%-- name: LockTarget%FOR UPDATE%", 2)
	unlockPutGate()
	<-putGateDone
	putWG.Wait()
	expect(t, p1, http.StatusOK, "")
	expect(t, p2, http.StatusOK, "")
	if got := countWarnNotices() - noticesBeforeFirstPut; got != 1 {
		t.Fatalf("concurrent first healthy PUTs duplicated warning notifications: got %d, want 1", got)
	}

	tunnelSecret.Store(true)
	expect(t, c.do(http.MethodPost, "/targets/"+emptyID2+"/k8s-credential:verify", nil, bearer(w.adminA), h), http.StatusOK, "")
	noticesBefore := countWarnNotices()
	tunnelSecret.Store(false)

	verGateHeld := make(chan struct{})
	verGateRelease := make(chan struct{})
	var closeVerGate sync.Once
	unlockVerGate := func() { closeVerGate.Do(func() { close(verGateRelease) }) }
	defer unlockVerGate()
	verGateDone := make(chan struct{})
	go func() {
		defer close(verGateDone)
		_ = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.GetTargetK8sCredentialForUpdate(ctx, sqlc.GetTargetK8sCredentialForUpdateParams{
				TenantID: w.tenantA, TargetID: emptyID2,
			}); err != nil {
				return err
			}
			close(verGateHeld)
			<-verGateRelease
			return nil
		})
	}()
	<-verGateHeld
	var v1, v2 response
	var verWG sync.WaitGroup
	verWG.Add(2)
	go func() {
		defer verWG.Done()
		v1 = c.do(http.MethodPost, "/targets/"+emptyID2+"/k8s-credential:verify", nil, bearer(w.adminA), h)
	}()
	go func() {
		defer verWG.Done()
		v2 = c.do(http.MethodPost, "/targets/"+emptyID2+"/k8s-credential:verify", nil, bearer(w.adminA), h)
	}()
	waitForBlockedSQL(t, "%-- name: SetTargetK8sCredentialCheckIfMatches%FOR UPDATE%", 2)
	unlockVerGate()
	<-verGateDone
	verWG.Wait()
	expect(t, v1, http.StatusOK, "")
	expect(t, v2, http.StatusOK, "")
	if got := countWarnNotices() - noticesBefore; got != 1 {
		t.Fatalf("concurrent manual K8s verifies duplicated warning notifications: got %d, want 1", got)
	}
}
