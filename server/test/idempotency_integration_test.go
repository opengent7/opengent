//go:build integration

package test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	apphttp "github.com/opengent7/opengent/server/internal/http"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
)

const testMasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

func idempotencyKey(key string) opt {
	return func(r *http.Request) { r.Header.Set("Idempotency-Key", key) }
}

func TestHTTPIdempotency(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey })
	w := setupWorld(t, c)
	key := "project-" + ids.New(ids.Operation)
	slug := "idem-" + ids.New(ids.Project)[4:14]
	body := map[string]any{"name": "Encrypted idempotent project", "slug": slug}
	opts := []opt{bearer(w.adminA), tenantHeader(w.slugA), idempotencyKey(key)}

	first := c.do(http.MethodPost, "/projects", body, opts...)
	expect(t, first, http.StatusCreated, "")
	replay := c.do(http.MethodPost, "/projects", body, opts...)
	expect(t, replay, http.StatusCreated, "")
	if replay.header.Get("Idempotent-Replayed") != "true" || !reflect.DeepEqual(first.body, replay.body) {
		t.Fatalf("replayed response differs: first=%v replay=%v headers=%v", first.body, replay.body, replay.header)
	}

	conflict := c.do(http.MethodPost, "/projects", map[string]any{"name": "Different", "slug": slug + "-different"}, opts...)
	expect(t, conflict, http.StatusConflict, "CONFLICT")

	list := c.do(http.MethodGet, "/projects", nil, bearer(w.adminA), tenantHeader(w.slugA))
	expect(t, list, http.StatusOK, "")
	created := 0
	for _, raw := range list.body["items"].([]any) {
		if raw.(map[string]any)["slug"] == slug {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("same key created %d projects", created)
	}

	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	var ciphertext []byte
	var fingerprint string
	if err := tx.QueryRowContext(ctx, `
		SELECT response_ciphertext, request_fingerprint FROM http_idempotency_records
		WHERE tenant_id = $1 AND idempotency_key = $2 AND status = 'completed'`, w.tenantA, key).Scan(&ciphertext, &fingerprint); err != nil {
		t.Fatal(err)
	}
	// 请求指纹是以主密钥派生密钥为键的 HMAC，不是请求的明文 SHA-256（请求体可能含凭据，读库者不能离线穷举）。
	rawBody, _ := json.Marshal(body)
	canonical := append([]byte("POST\n/api/v1/projects\n\n"), rawBody...)
	plain := sha256.Sum256(canonical)
	if fingerprint == hex.EncodeToString(plain[:]) {
		t.Fatal("request fingerprint is an unkeyed SHA-256 of the request")
	}
	masterKey, _ := secret.ParseMasterKey(testMasterKey)
	box, _ := secret.New(masterKey)
	fpKey, err := box.DeriveKey(apphttp.IdempotencyFingerprintLabel)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, fpKey)
	_, _ = mac.Write(canonical)
	if want := hex.EncodeToString(mac.Sum(nil)); fingerprint != want {
		t.Fatalf("request fingerprint = %s, want HMAC %s", fingerprint, want)
	}
	if bytes.Contains(ciphertext, []byte(slug)) || bytes.Contains(ciphertext, []byte("Encrypted idempotent project")) {
		t.Fatal("cached response contains plaintext response data")
	}
	var replayAudits int
	if err := tx.QueryRowContext(ctx, `
		SELECT count(*) FROM audit_logs
		WHERE action = 'createProject' AND params_digest->>'idempotent_replay' = 'true'`).Scan(&replayAudits); err != nil {
		t.Fatal(err)
	}
	if replayAudits != 1 {
		t.Fatalf("idempotent replay audits = %d, want 1", replayAudits)
	}

	badKey := "invalid-" + ids.New(ids.Operation)
	badOpts := []opt{bearer(w.adminA), tenantHeader(w.slugA), idempotencyKey(badKey)}
	invalid := map[string]any{"name": "Invalid project", "slug": "not a valid slug"}
	expect(t, c.do(http.MethodPost, "/projects", invalid, badOpts...), http.StatusBadRequest, "INVALID_ARGUMENT")
	badReplay := c.do(http.MethodPost, "/projects", invalid, badOpts...)
	expect(t, badReplay, http.StatusBadRequest, "INVALID_ARGUMENT")
	if badReplay.header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("failed response was not replayed: %v", badReplay.header)
	}
}

func TestOneTimeCredentialsBypassHTTPIdempotency(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	target := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "credential-idempotency", "type": "docker",
	}, bearer(w.adminA), h).str("id")

	registrationKey := "registration-" + ids.New(ids.Operation)
	registrationOpts := []opt{bearer(w.adminA), h, idempotencyKey(registrationKey)}
	firstRegistration := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, registrationOpts...)
	secondRegistration := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, registrationOpts...)
	expect(t, firstRegistration, http.StatusCreated, "")
	expect(t, secondRegistration, http.StatusCreated, "")
	if firstRegistration.str("token") == "" || firstRegistration.str("token") == secondRegistration.str("token") ||
		firstRegistration.header.Get("Idempotent-Replayed") != "" || secondRegistration.header.Get("Idempotent-Replayed") != "" {
		t.Fatal("registration token requests with the same key must return distinct, non-replayed credentials")
	}
	if got := countHTTPIdempotencyRecords(t, w.tenantA, registrationKey); got != 0 {
		t.Fatalf("registration credential idempotency records = %d, want 0", got)
	}

	_, nodeID := lp.setupFakeNodeForTarget(t, target)
	instanceID := insertRecoverableInstance(t, w, target, nodeID, mustUserID(t, c, w.memberA))

	connectKey := "connect-" + ids.New(ids.Operation)
	connectOpts := []opt{bearer(w.memberA), h, idempotencyKey(connectKey)}
	firstConnect := c.do(http.MethodPost, "/instances/"+instanceID+":connect", nil, connectOpts...)
	secondConnect := c.do(http.MethodPost, "/instances/"+instanceID+":connect", nil, connectOpts...)
	expect(t, firstConnect, http.StatusOK, "")
	expect(t, secondConnect, http.StatusOK, "")
	if firstConnect.str("pairing_credential") == "" || secondConnect.str("pairing_credential") == "" ||
		firstConnect.header.Get("Idempotent-Replayed") != "" || secondConnect.header.Get("Idempotent-Replayed") != "" {
		t.Fatal("connect requests with the same key must both execute without an idempotent replay")
	}
	if got := countHTTPIdempotencyRecords(t, w.tenantA, connectKey); got != 0 {
		t.Fatalf("connect credential idempotency records = %d, want 0", got)
	}
}

func TestHTTPIdempotencyConcurrentReservation(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey })
	w := setupWorld(t, c)
	userID := mustUserID(t, c, w.adminA)
	master, err := secret.ParseMasterKey(testMasterKey)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New(master)
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewHTTPIdempotencyService(db, box, clock.Real{}, audit.NewRecorder(clock.Real{}))
	key := "concurrent-" + ids.New(ids.Operation)

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.Reserve(context.Background(), w.tenantA, userID, key, "same-request")
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	succeeded, conflicted := 0, 0
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case errs.From(err).Code == errs.CodeConflict:
			conflicted++
		default:
			t.Fatalf("reservation: %v", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent reservations: succeeded=%d conflicted=%d", succeeded, conflicted)
	}
}

func TestHTTPIdempotencyRejectsReplayAfterAuthorizationChange(t *testing.T) {
	t.Run("tenant admin demoted", func(t *testing.T) {
		c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey })
		w := setupWorld(t, c)
		key := "tenant-role-" + ids.New(ids.Operation)
		body := map[string]any{"name": "Before demotion", "slug": "before-demotion-" + ids.New(ids.Project)[4:12]}
		opts := []opt{bearer(w.adminA), tenantHeader(w.slugA), idempotencyKey(key)}
		expect(t, c.do(http.MethodPost, "/projects", body, opts...), http.StatusCreated, "")

		execPlatform(t, `UPDATE memberships SET role = 'member' WHERE tenant_id = $1 AND user_id = $2`,
			w.tenantA, mustUserID(t, c, w.adminA))
		replay := c.do(http.MethodPost, "/projects", body, opts...)
		expect(t, replay, http.StatusConflict, "CONFLICT")
		if replay.header.Get("Idempotent-Replayed") != "" {
			t.Fatalf("authorization-changed response was replayed: %v", replay.header)
		}
	})

	t.Run("project membership removed", func(t *testing.T) {
		c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey })
		w := setupWorld(t, c)
		key := "project-role-" + ids.New(ids.Operation)
		body := map[string]any{"description": "before removal"}
		opts := []opt{bearer(w.memberA), tenantHeader(w.slugA), idempotencyKey(key)}
		expect(t, c.do(http.MethodPatch, "/projects/"+w.p2, body, opts...), http.StatusOK, "")

		execPlatform(t, `DELETE FROM project_members WHERE tenant_id = $1 AND project_id = $2 AND user_id = $3`,
			w.tenantA, w.p2, mustUserID(t, c, w.memberA))
		replay := c.do(http.MethodPatch, "/projects/"+w.p2, body, opts...)
		expect(t, replay, http.StatusConflict, "CONFLICT")
		if replay.header.Get("Idempotent-Replayed") != "" {
			t.Fatalf("authorization-changed response was replayed: %v", replay.header)
		}
	})
}

func TestPruneRequestStateExpiresHTTPIdempotency(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey })
	w := setupWorld(t, c)
	key := "prune-" + ids.New(ids.Operation)
	body := map[string]any{
		"name": "Idempotency pruning",
		"slug": "prune-" + ids.New(ids.Project)[4:14],
	}
	expect(t, c.do(http.MethodPost, "/projects", body,
		bearer(w.adminA), tenantHeader(w.slugA), idempotencyKey(key)), http.StatusCreated, "")

	now := time.Now().UTC()
	execPlatform(t, `UPDATE http_idempotency_records SET expires_at = $1 WHERE tenant_id = $2 AND idempotency_key = $3`,
		now.Add(time.Hour), w.tenantA, key)
	if err := service.PruneRequestState(context.Background(), db, now); err != nil {
		t.Fatal(err)
	}
	if got := countHTTPIdempotencyRecords(t, w.tenantA, key); got != 1 {
		t.Fatalf("unexpired idempotency records = %d, want 1", got)
	}

	execPlatform(t, `UPDATE http_idempotency_records SET expires_at = $1 WHERE tenant_id = $2 AND idempotency_key = $3`,
		now.Add(-time.Second), w.tenantA, key)
	if err := service.PruneRequestState(context.Background(), db, now); err != nil {
		t.Fatal(err)
	}
	if got := countHTTPIdempotencyRecords(t, w.tenantA, key); got != 0 {
		t.Fatalf("expired idempotency records = %d, want 0", got)
	}
}

func countHTTPIdempotencyRecords(t *testing.T, tenantID, key string) int {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM http_idempotency_records WHERE tenant_id = $1 AND idempotency_key = $2`,
		tenantID, key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
