//go:build integration

// 模型网关的有状态 continuation（plan-model-gateway-plugins.md §4.4、§5.2、§10“路由组”）：OpenAI Responses 的回复被上游保存后，
// previous_response_id 只发往产生它的连接、账户与路由组发布版本。覆盖：A→B 发布后旧 continuation 仍到 A、新请求到 B，继续得到的回复
// 仍绑定旧版本；并发发布仍是一个 409；撤销 A（连接停用、账户停用、路由组不再允许项目、路由组停用）后旧 continuation 403 且不回退到 B，
// 恢复后可继续；其他实例 / 其他租户 / 其他成员的绑定不可用（与未知相同）；绑定过期后 400 并被清理任务删除；store=false 不登记；
// conversation 不支持；连接改指向另一个后端时终止它的 continuation；尝试记录 continuation 与绑定的版本；数据库与日志中没有响应 ID
// 原文与正文。
package test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func TestModelGatewayContinuation(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	const (
		keyA = "sk-CONT-SECRET-AAAA"
		keyB = "sk-CONT-SECRET-BBBB"
	)
	type seen struct{ key, previous, model string }
	upSeen := make(chan seen, 64)
	var n atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Previous string `json:"previous_response_id"`
		}
		_ = json.Unmarshal(raw, &b)
		upSeen <- seen{strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), b.Previous, b.Model}
		id := fmt.Sprintf("resp_IT%04d", n.Add(1))
		usage := `{"input_tokens":11,"output_tokens":3,"total_tokens":14}`
		if !b.Stream {
			rw.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(rw, `{"id":%q,"object":"response","model":"gpt-x","status":"completed","output":[{"type":"message",`+
				`"content":[{"type":"output_text","text":"SECRET_ANSWER"}]}],"usage":%s}`, id, usage)
			return
		}
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(rw, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":%q,\"model\":\"gpt-x\"}}\n\n", id)
		_, _ = io.WriteString(rw, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"SECRET_ANSWER\"}\n\n")
		_, _ = fmt.Fprintf(rw, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":%q,\"model\":\"gpt-x\",\"usage\":%s}}\n\n", id, usage)
	}))
	defer upstream.Close()

	exec := func(sql string, args ...any) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// two OpenAI connections A and B (one account each) that both point at the fake upstream; the key tells them apart
	newConnection := func(name, key, model string) (string, string) {
		t.Helper()
		r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key": "opengent", "name": name, "upstream_provider": "openai", "upstream_base_url": "https://upstream.example.com",
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		id := r.str("id")
		r = c.do(http.MethodPost, "/model-gateway/providers/"+id+"/accounts",
			map[string]any{"account_label": name, "auth_kind": "api_key", "api_key": key}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		acct := r.str("id")
		expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+id+"/models", map[string]any{
			"backend_model": model, "model_slug": model, "protocols": []string{"responses"},
		}, bearer(w.adminA), h), http.StatusCreated, "")
		exec(`UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, upstream.URL, id)
		return id, acct
	}
	provA, acctA := newConnection("cont-a", keyA, "gpt-a-backend")
	provB, _ := newConnection("cont-b", keyB, "gpt-b-backend")
	member := func(provider, model string) map[string]any {
		return map[string]any{"provider_id": provider, "backend_model": model, "protocol": "responses"}
	}
	r := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "gpt", "model_slug": "gpt-slug", "allowed_project_ids": []string{w.p1}, "members": []any{member(provA, "gpt-a-backend")},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	groupID := r.str("id")
	r = c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	revA := r.body["revision"].(map[string]any)["id"].(string)

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	newInstance := func(tenantID, project, owner string) (string, *runtimeagent.Identity) {
		t.Helper()
		id := ids.New(ids.Instance)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: id, TenantID: tenantID, ProjectID: project, OwnerID: owner, Name: "ct-" + id[len(id)-6:], InstanceClass: "standard-2c4g",
				CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		install := service.InstallInfo{EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate())}
		env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: id, TenantID: tenantID}, false)
		if err != nil {
			t.Fatal(err)
		}
		identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
			InstanceID: id, EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: install.CAFingerprint,
			Token: env[service.EnvTunnelToken], Dir: filepath.Join(t.TempDir(), "identity"), Version: "test", Logger: discard,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id, identity
	}
	memberID := mustUserID(t, c, w.memberA)
	inst, identity := newInstance(w.tenantA, w.p1, memberID)
	_, identity2 := newInstance(w.tenantA, w.p1, memberID)
	_, identityB := newInstance(w.tenantB, w.pB, mustUserID(t, c, w.memberB))

	logs := &syncBuffer{}
	serve := func(ttl time.Duration) string {
		t.Helper()
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := lis.Addr().String()
		_ = lis.Close()
		gcfg := &config.Gateway{
			Tunnel:  config.Tunnel{CredentialListenAddr: addr, ServerName: "localhost", NodeCertTTL: time.Hour},
			Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
			ModelGateway: config.ModelGateway{
				Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
				ContinuationTTL: ttl,
			},
		}
		logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		stop, _, err := app.ServeCredentials(gcfg, db, lp.built.CA, clock.Real{}, logger)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		eventually(t, "credential proxy listening", func() bool {
			conn, err := net.Dial("tcp", addr)
			if err == nil {
				_ = conn.Close()
			}
			return err == nil
		})
		return addr
	}
	addr := serve(time.Hour)
	respID := regexp.MustCompile(`resp_IT\d{4}`)
	call := func(id *runtimeagent.Identity, at, body string) (int, string) {
		t.Helper()
		client, err := id.CredentialClient("localhost", "")
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, "https://"+at+"/m/responses/v1/responses", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw)
	}
	body := func(model, extra string) string {
		return `{"model":"` + model + `","stream":true,"input":"SECRET_PROMPT"` + extra + `}`
	}
	cont := func(prev string) string { return body("gpt-slug", `,"previous_response_id":"`+prev+`"`) }
	nextSeen := func() seen {
		t.Helper()
		select {
		case s := <-upSeen:
			return s
		case <-time.After(5 * time.Second):
			t.Fatal("the upstream was not called")
		}
		return seen{}
	}
	noUpstream := func(what string) {
		t.Helper()
		select {
		case s := <-upSeen:
			t.Fatalf("%s reached the upstream: %+v", what, s)
		default:
		}
	}
	// ok calls and returns the reply's response ID, checking which account served it and what it continued
	ok := func(id *runtimeagent.Identity, at, b, wantKey, wantPrev string) string {
		t.Helper()
		s, raw := call(id, at, b)
		if s != http.StatusOK || !strings.Contains(raw, "response.completed") {
			t.Fatalf("status %d: %s", s, raw)
		}
		if got := nextSeen(); got.key != wantKey || got.previous != wantPrev {
			t.Fatalf("upstream saw %+v, want key %s previous %q", got, wantKey, wantPrev)
		}
		return respID.FindString(raw)
	}
	refused := func(id *runtimeagent.Identity, at, b string, status int, code string) {
		t.Helper()
		s, raw := call(id, at, b)
		if s != status || !strings.Contains(raw, code) {
			t.Fatalf("status %d %s, want %d %s", s, raw, status, code)
		}
		if strings.Contains(raw, "resp_IT") {
			t.Fatalf("the error names the response: %s", raw)
		}
		noUpstream(code)
	}
	bindingOf := func(responseID string) (revision, provider, account string, found bool) {
		t.Helper()
		err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT revision_id, provider_id, account_id FROM model_continuation_bindings
				WHERE tenant_id = $1 AND response_hash = $2`, w.tenantA, domain.ContinuationHash(responseID)).Scan(&revision, &provider, &account)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", "", false
		}
		if err != nil {
			t.Fatal(err)
		}
		return revision, provider, account, true
	}

	// 1. a new conversation goes to A (revision 1) and its reply is bound to A
	r1 := ok(identity, addr, body("gpt-slug", ""), keyA, "")
	if rev, p, a, found := bindingOf(r1); !found || rev != revA || p != provA || a != acctA {
		t.Fatalf("binding of the first reply: %s %s %s %v", rev, p, a, found)
	}

	// 2. publish B; two concurrent publishes of the same draft version: one succeeds, the other 409
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"expected_version": 2, "members": []any{member(provB, "gpt-b-backend")}},
		bearer(w.adminA), h), http.StatusOK, "")
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	revisions := make([]string, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 3}, bearer(w.adminA), h)
			statuses[i] = res.status
			if rv, okRev := res.body["revision"].(map[string]any); okRev {
				revisions[i], _ = rv["id"].(string)
			}
		}()
	}
	wg.Wait()
	if statuses[0]+statuses[1] != http.StatusOK+http.StatusConflict {
		t.Fatalf("concurrent publish: %v", statuses)
	}
	revB := revisions[0] + revisions[1]

	// 3. a new request goes to B (revision 2); the old continuation still goes to A under revision 1, and so does its chain
	r2 := ok(identity, addr, body("gpt-slug", ""), keyB, "")
	r3 := ok(identity, addr, cont(r1), keyA, r1)
	if rev, p, _, _ := bindingOf(r3); rev != revA || p != provA {
		t.Fatalf("the continued reply is bound to %s / %s, want revision 1 on A", rev, p)
	}
	ok(identity, addr, cont(r3), keyA, r3)
	ok(identity, addr, cont(r2), keyB, r2)
	if rev, p, _, _ := bindingOf(r2); rev != revB || p != provB {
		t.Fatalf("the new conversation is bound to %s / %s, want revision 2 on B", rev, p)
	}

	// 4. other callers: another instance of the same member, another tenant; another model; conversation objects
	refused(identity2, addr, cont(r1), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	refused(identityB, addr, cont(r1), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	refused(identity, addr, cont("resp_UNKNOWN"), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	refused(identity, addr, body("gpt-other", `,"previous_response_id":"`+r1+`"`), http.StatusBadRequest, "INVALID_ARGUMENT")
	refused(identity, addr, body("gpt-slug", `,"conversation":"conv_1"`), http.StatusBadRequest, "CONTINUATION_UNSUPPORTED")

	// 5. bindings are scoped to the caller in the store as well (member, project, virtual key, tenant)
	creds := service.NewCredentialService(db, nil)
	mine := gateway.ContinuationCaller{TenantID: w.tenantA, ProjectID: w.p1, UserID: memberID, CallerKind: domain.LLMCallerInstance, InstanceID: inst}
	if _, err := creds.LookupContinuation(ctx, mine, domain.ContinuationHash(r2), time.Now()); err != nil {
		t.Fatalf("own binding: %v", err)
	}
	for name, mod := range map[string]func(*gateway.ContinuationCaller){
		"other member":  func(c *gateway.ContinuationCaller) { c.UserID = mustUserID(t, lp.c, w.adminA) },
		"other project": func(c *gateway.ContinuationCaller) { c.ProjectID = w.p2 },
		"virtual key":   func(c *gateway.ContinuationCaller) { c.CallerKind, c.VirtualKeyID = domain.LLMCallerVirtualKey, inst },
		"other tenant":  func(c *gateway.ContinuationCaller) { c.TenantID = w.tenantB },
	} {
		cc := mine
		mod(&cc)
		if _, err := creds.LookupContinuation(ctx, cc, domain.ContinuationHash(r2), time.Now()); !errors.Is(err, gateway.ErrContinuationNotFound) {
			t.Fatalf("%s: %v, want not found", name, err)
		}
	}
	if _, err := creds.LookupContinuation(ctx, mine, domain.ContinuationHash(r2), time.Now().Add(2*time.Hour)); !errors.Is(err, gateway.ErrContinuationNotFound) {
		t.Fatalf("after expiry: %v", err)
	}

	// 6. revoking A wins over the old snapshot: refused (403), never rerouted to B; restoring A resumes the conversation
	revoke := func(off, on func()) {
		t.Helper()
		off()
		refused(identity, addr, cont(r1), http.StatusForbidden, "CONTINUATION_REVOKED")
		on()
		ok(identity, addr, cont(r1), keyA, r1)
	}
	patch := func(path string, b map[string]any) func() {
		return func() { expect(t, c.do(http.MethodPatch, path, b, bearer(w.adminA), h), http.StatusOK, "") }
	}
	// (the connection's loopback test address does not pass the API's address check, so its status is set directly)
	providerStatus := func(status string) func() {
		return func() {
			exec(`UPDATE model_gateway_providers SET status = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, status, provA)
		}
	}
	revoke(providerStatus("disabled"), providerStatus("active"))
	revoke(patch("/model-gateway/providers/"+provA+"/accounts/"+acctA, map[string]any{"status": "disabled"}),
		patch("/model-gateway/providers/"+provA+"/accounts/"+acctA, map[string]any{"status": "active"}))
	revoke(patch("/model-route-groups/"+groupID, map[string]any{"allowed_project_ids": []string{w.p2}}),
		patch("/model-route-groups/"+groupID, map[string]any{"allowed_project_ids": []string{w.p1}}))
	revoke(patch("/model-route-groups/"+groupID, map[string]any{"status": "disabled"}),
		patch("/model-route-groups/"+groupID, map[string]any{"status": "published"}))

	// 7. a reply the upstream does not store is not bound
	s, raw := call(identity, addr, body("gpt-slug", `,"store":false`))
	if s != http.StatusOK {
		t.Fatalf("store=false: %d %s", s, raw)
	}
	nextSeen()
	unstored := respID.FindString(raw)
	if _, _, _, found := bindingOf(unstored); found {
		t.Fatal("a reply with store=false was bound")
	}
	refused(identity, addr, cont(unstored), http.StatusBadRequest, "CONTINUATION_EXPIRED")

	// 8. an expired binding: 400, and the cleanup task deletes it
	short := serve(time.Second)
	rShort := ok(identity, short, body("gpt-slug", ""), keyB, "")
	time.Sleep(1200 * time.Millisecond)
	refused(identity, short, cont(rShort), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	if _, err := service.NewLLMUsageService(db, discard).PruneUsage(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, found := bindingOf(rShort); found {
		t.Fatal("the expired binding was not pruned")
	}
	if _, _, _, found := bindingOf(r2); !found {
		t.Fatal("a live binding was pruned")
	}

	// 9. the ledger: continuation attempts carry the bound revision
	var attempts []string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT concat_ws('|', continuation, revision_id = $3, provider_id = $4, status) FROM llm_attempts
			WHERE tenant_id = $1 AND instance_id = $2 ORDER BY started_at, attempt_id`, w.tenantA, inst, revA, provA)
		if err != nil {
			return err
		}
		attempts, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"f|t|t|succeeded",                                                          // r1
		"f|f|f|succeeded",                                                          // r2 on B, revision 2
		"t|t|t|succeeded",                                                          // continue r1 on A, revision 1
		"t|t|t|succeeded",                                                          // continue r3
		"t|f|f|succeeded",                                                          // continue r2 on B, revision 2
		"t|t|t|succeeded", "t|t|t|succeeded", "t|t|t|succeeded", "t|t|t|succeeded", // after each restore
		"f|f|f|succeeded", // store=false
		"f|f|f|succeeded", // short TTL
	}
	if strings.Join(attempts, "\n") != strings.Join(want, "\n") {
		t.Fatalf("attempts:\n%s\nwant:\n%s", strings.Join(attempts, "\n"), strings.Join(want, "\n"))
	}

	// 10. pointing A at another backend ends its continuations explicitly (not sent to the new backend)
	// and invalidates saved native accounts so old credentials can never be sent to the new destination.
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+provA, map[string]any{"upstream_base_url": "https://upstream.example.com"},
		bearer(w.adminA), h), http.StatusOK, "")
	acctsAfterMove := c.do(http.MethodGet, "/model-gateway/providers/"+provA+"/accounts", nil, bearer(w.adminA), h)
	expect(t, acctsAfterMove, http.StatusOK, "")
	if len(items(acctsAfterMove)) != 0 {
		t.Fatalf("repointing unused native provider must invalidate saved accounts, got %v", acctsAfterMove.body)
	}
	if _, _, _, found := bindingOf(r1); found {
		t.Fatal("the binding of a connection pointed elsewhere was kept")
	}
	refused(identity, addr, cont(r1), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	if _, _, _, found := bindingOf(r2); !found {
		t.Fatal("another connection's binding was removed")
	}

	// 11. no response ID in clear text and no content in the database or the logs
	var dump string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce((SELECT string_agg(b::text, E'\n') FROM model_continuation_bindings b), '') || E'\n' ||
			coalesce((SELECT string_agg(e::text, E'\n') FROM llm_usage_events e WHERE tenant_id = ANY($1)), '') || E'\n' ||
			coalesce((SELECT string_agg(a::text, E'\n') FROM llm_attempts a WHERE tenant_id = ANY($1)), '') || E'\n' ||
			coalesce((SELECT string_agg(l::text, E'\n') FROM audit_logs l WHERE tenant_id = ANY($1)), '')`,
			[]string{w.tenantA, w.tenantB}).Scan(&dump)
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dump, domain.ContinuationRef(r1)) {
		t.Fatal("the ledger should keep the hash of a stored reply's id")
	}
	for _, leak := range []string{"resp_IT", "SECRET_", keyA, keyB, "og-ph-"} {
		if strings.Contains(dump, leak) || strings.Contains(logs.String(), leak) {
			t.Fatalf("%q leaked into the database or the logs", leak)
		}
	}
}
