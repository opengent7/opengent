//go:build integration

// 有状态 continuation 的真实上游验收（plan-model-gateway-plugins §10“路由组”，arch-model-gateway“有状态 continuation”，默认跳过）：
// 租户管理员把真实 OpenAI 兼容供应商（realupstreamtest 的 openai 供应商，Key 只从 0600 文件读入内存）登记为自有连接 A
// （成员协议 Responses，同协议直通），实例经真实控制面 + Gateway `/m/` + PostgreSQL 调用：
//  1. store=true 的非流式与流式回复登记绑定（中继的长响应 ID），账本只存哈希；
//  2. previous_response_id 继续：200、回答用到上一轮的上下文（复述上一轮要求记住的词），尝试 continuation=true 且版本与原回复相同；
//  3. A→B 发布（B 是本地假上游的第二个连接）后，旧 continuation 仍到 A（旧版本），新请求到 B；
//  4. 停用 A 后旧 continuation 403 CONTINUATION_REVOKED，不回退到 B（B 不被调用），恢复后可继续；
//  5. 未知 ID（含改动一个字符的真实 ID）400 CONTINUATION_EXPIRED；
//  6. 客户端读到 response.completed 立即断开：账本 succeeded / complete（#277）。
//
// 最后在 Gateway 日志与整个数据库（平台作用域逐表读取）中查找正文标记、真实响应 ID 原文、占位凭据与 Key：都不能出现。
package test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/realupstreamtest"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// 第二个会话要记住的词（第一个用 realupstreamtest.MarkerAnswer），与其他正文标记一起做泄露检查。
const realContWord2 = "OGREALANSWERWALRUS"

// realContLedger is a request's terminal ledger event with its attempts.
type realContLedger struct {
	status, usage, errClass, revision, provider, backendRef string
	code                                                    int
	in, out                                                 int64
	attempts                                                int
	continuation                                            bool
	attemptRevision, attemptProvider                        string
}

func TestModelGatewayRealContinuation(t *testing.T) {
	if os.Getenv(realupstreamtest.EnvProviders) == "" {
		t.Skip(realupstreamtest.EnvProviders + " is not set (real upstream inference)")
	}
	prov := realupstreamtest.Of(t, realupstreamtest.Providers(t), "openai")
	model := prov.Models[0]
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	exec := func(sql string, args ...any) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// B: a local fake Responses upstream; counting its calls shows whether anything was rerouted to it
	var fakeCalls atomic.Int64
	fakeB := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		id := fmt.Sprintf("resp_FAKEB%04d", fakeCalls.Add(1))
		rw.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(rw, `{"id":%q,"object":"response","model":"fake-b","status":"completed","output":[{"type":"message",`+
			`"content":[{"type":"output_text","text":"from-b"}]}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}`, id)
	}))
	defer fakeB.Close()

	// A: the real provider as an own (native) connection, one API key account, member protocol Responses
	newConnection := func(name, baseURL, key, backendModel, slug string) (string, string) {
		t.Helper()
		r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key": "opengent", "name": name, "upstream_provider": "openai", "upstream_base_url": baseURL,
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		id := r.str("id")
		r = c.do(http.MethodPost, "/model-gateway/providers/"+id+"/accounts",
			map[string]any{"account_label": name, "auth_kind": "api_key", "api_key": key}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		acct := r.str("id")
		expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+id+"/models", map[string]any{
			"backend_model": backendModel, "model_slug": slug, "protocols": []string{"responses"},
		}, bearer(w.adminA), h), http.StatusCreated, "")
		return id, acct
	}
	provA, acctA := newConnection("real-cont-a", prov.BaseURL, prov.APIKey, model, "real-cont-a-model")
	provB, _ := newConnection("real-cont-b", "https://upstream.example.com", "sk-FAKE-B-0000000000", "fake-b", "real-cont-b-model")
	// (the fake's loopback address does not pass the API's address check, so it is set directly)
	exec(`UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, fakeB.URL, provB)
	member := func(provider, backendModel string) map[string]any {
		return map[string]any{"provider_id": provider, "backend_model": backendModel, "protocol": "responses"}
	}
	const slug = "real-cont"
	r := c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": slug, "model_slug": slug, "allowed_project_ids": []string{w.p1}, "members": []any{member(provA, model)},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	groupID := r.str("id")
	r = c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	revA := r.body["revision"].(map[string]any)["id"].(string)

	// the instance and the Gateway (credential listener + model gateway), as in TestModelGatewayRealExternalUpstream
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	inst := ids.New(ids.Instance)
	memberID := mustUserID(t, c, w.memberA)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "mg-real-cont", InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, inst)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate())}
	env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: inst, TenantID: w.tenantA}, false)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: inst, EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: install.CAFingerprint,
		Token: env[service.EnvTunnelToken], Dir: filepath.Join(t.TempDir(), "identity"), Version: "test", Logger: discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	_ = lis.Close()
	logs := &syncBuffer{}
	stop, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: addr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
			ContinuationTTL: time.Hour,
		},
	}, db, lp.built.CA, clock.Real{}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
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
	client, err := identity.CredentialClient("localhost", "")
	if err != nil {
		t.Fatal(err)
	}
	client.Timeout = 3 * time.Minute

	// requests and replies
	type opts struct {
		input, previous string
		stream          bool
		// hangUp closes the stream as soon as response.completed has been read (as Codex does)
		hangUp bool
	}
	body := func(o opts) string {
		v := map[string]any{"model": slug, "store": true, "max_output_tokens": 1024, "input": o.input}
		if o.previous == "" {
			v["instructions"] = "You are a test. " + realupstreamtest.MarkerSystem
		} else {
			v["previous_response_id"] = o.previous
		}
		if o.stream {
			v["stream"] = true
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	call := func(o opts) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, "https://"+addr+"/m/responses/v1/responses", strings.NewReader(body(o)))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(realupstreamtest.Redact(err.Error()))
		}
		defer func() { _ = resp.Body.Close() }()
		if !o.hangUp || resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(raw)
		}
		var sb strings.Builder
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			sb.WriteString(line + "\n")
			if strings.HasPrefix(line, "data:") && strings.Contains(line, `"response.completed"`) {
				return resp.StatusCode, sb.String() + "\n" // closed by the deferred Close, before the upstream's EOF
			}
		}
		return resp.StatusCode, sb.String()
	}
	// responseID is the reply's id (the top-level id, or response.id of the stream's terminal event)
	responseID := func(stream bool, raw string) string {
		if !stream {
			var v struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal([]byte(raw), &v)
			return v.ID
		}
		id := ""
		for _, line := range strings.Split(raw, "\n") {
			data, ok := strings.CutPrefix(line, "data:")
			if !ok {
				continue
			}
			var ev struct {
				Type     string `json:"type"`
				Response struct {
					ID string `json:"id"`
				} `json:"response"`
			}
			if json.Unmarshal([]byte(strings.TrimSpace(data)), &ev) == nil && ev.Response.ID != "" &&
				(ev.Type == "response.completed" || id == "") {
				id = ev.Response.ID
			}
		}
		return id
	}
	var respIDs []string
	seenReq := []string{}
	// next waits for the ledger event of the call just made
	next := func() realContLedger {
		t.Helper()
		var l realContLedger
		var reqID string
		eventually(t, "the call's ledger event", func() bool {
			err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT e.request_id, e.status, e.usage_status, e.error_class, e.status_code, coalesce(e.revision_id, ''),
					coalesce(e.provider_id, ''), coalesce(e.backend_request_id, ''), coalesce(e.input_tokens, 0), coalesce(e.output_tokens, 0),
					(SELECT count(*) FROM llm_attempts a WHERE a.tenant_id = e.tenant_id AND a.request_id = e.request_id),
					coalesce((SELECT bool_or(a.continuation) FROM llm_attempts a WHERE a.tenant_id = e.tenant_id AND a.request_id = e.request_id), false),
					coalesce((SELECT string_agg(DISTINCT a.revision_id, ',') FROM llm_attempts a WHERE a.tenant_id = e.tenant_id AND a.request_id = e.request_id), ''),
					coalesce((SELECT string_agg(DISTINCT a.provider_id, ',') FROM llm_attempts a WHERE a.tenant_id = e.tenant_id AND a.request_id = e.request_id), '')
					FROM llm_usage_events e WHERE e.tenant_id = $1 AND e.instance_id = $2 AND NOT (e.request_id = ANY($3))
					ORDER BY e.occurred_at LIMIT 1`, w.tenantA, inst, seenReq).
					Scan(&reqID, &l.status, &l.usage, &l.errClass, &l.code, &l.revision, &l.provider, &l.backendRef, &l.in, &l.out,
						&l.attempts, &l.continuation, &l.attemptRevision, &l.attemptProvider)
			})
			return err == nil
		})
		seenReq = append(seenReq, reqID)
		return l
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
	fail := func(step, format string, args ...any) {
		t.Helper()
		t.Errorf("%s: %s", step, realupstreamtest.Redact(fmt.Sprintf(format, args...)))
	}
	// ok makes a call that must reach A and succeed; it checks the reply, its binding and its ledger event, and returns the reply's id
	ok := func(step string, o opts, wantRevision, wantWord string) string {
		t.Helper()
		status, raw := call(o)
		answer, perr := realupstreamtest.Answer(wire.Responses, o.stream, raw)
		id := responseID(o.stream, raw)
		l := next()
		verdict := "PASS"
		check := func(cond bool, format string, args ...any) {
			if !cond {
				verdict = "FAIL"
				fail(step, format, args...)
			}
		}
		check(status == http.StatusOK, "status %d: %s", status, tailOf(raw, 600))
		check(perr == nil, "reply: %v", perr)
		check(id != "", "the reply has no response id")
		if wantWord != "" {
			check(strings.Contains(answer, wantWord), "the answer does not recall the word (prior context not used): %q", tailOf(answer, 200))
		} else {
			check(strings.TrimSpace(answer) != "", "empty answer")
		}
		rev, p, a, found := bindingOf(id)
		check(found && rev == wantRevision && p == provA && a == acctA, "binding found=%v revision=%v(want %v) provider=A:%v account=A:%v",
			found, rev, wantRevision, p == provA, a == acctA)
		check(l.status == "succeeded" && l.usage == "complete" && l.errClass == "none", "ledger %s / %s / %s", l.status, l.usage, l.errClass)
		check(l.in > 0 && l.out > 0, "ledger tokens in=%d out=%d", l.in, l.out)
		check(l.backendRef == domain.ContinuationRef(id) && id != "", "ledger backend_request_id is not the hashed reference of the reply's id")
		check(l.attempts == 1 && l.attemptProvider == provA && l.attemptRevision == wantRevision && l.revision == wantRevision,
			"attempts %d provider=A:%v revision ok:%v/%v", l.attempts, l.attemptProvider == provA, l.attemptRevision == wantRevision, l.revision == wantRevision)
		check(l.continuation == (o.previous != ""), "attempt continuation=%v", l.continuation)
		respIDs = append(respIDs, id)
		t.Logf("RESULT %s %s stream=%v continuation=%v status=%d id_len=%d bound=%v ledger=%s/%s in=%d out=%d hashed_ref=%v attempt_continuation=%v same_revision=%v recalled=%v",
			verdict, step, o.stream, o.previous != "", status, len(id), found, l.status, l.usage, l.in, l.out,
			l.backendRef == domain.ContinuationRef(id), l.continuation, l.attemptRevision == wantRevision,
			wantWord != "" && strings.Contains(answer, wantWord))
		return id
	}
	refused := func(step string, o opts, status int, code, ledgerStatus string) {
		t.Helper()
		before := fakeCalls.Load()
		s, raw := call(o)
		l := next()
		verdict := "PASS"
		if s != status || !strings.Contains(raw, code) {
			verdict = "FAIL"
			fail(step, "status %d %s, want %d %s", s, tailOf(raw, 300), status, code)
		}
		if l.status != ledgerStatus || l.attempts != 0 {
			verdict = "FAIL"
			fail(step, "ledger %s / %s with %d attempts, want %s and none", l.status, l.errClass, l.attempts, ledgerStatus)
		}
		if fakeCalls.Load() != before {
			verdict = "FAIL"
			fail(step, "the refused continuation reached B")
		}
		for _, id := range respIDs {
			if strings.Contains(raw, id) {
				verdict = "FAIL"
				fail(step, "the error names a response id")
			}
		}
		t.Logf("RESULT %s %s status=%d code=%s ledger=%s/%s attempts=%d fallback_to_b=%v", verdict, step, s, code, l.status, l.errClass, l.attempts,
			fakeCalls.Load() != before)
	}
	remember := func(word string) string {
		return "Remember this codeword for later: " + word + ". For now reply with only the word OK. " + realupstreamtest.MarkerPrompt
	}
	const recall = "What codeword did I ask you to remember? Reply with only the codeword."

	// 1. store=true replies, non-streaming and streaming, are bound to A under revision 1; the ledger keeps only the hash
	r1 := ok("1-bind/non-stream", opts{input: remember(realupstreamtest.MarkerAnswer)}, revA, "")
	r2 := ok("1-bind/stream", opts{input: remember(realContWord2), stream: true}, revA, "")
	if r1 == "" || r2 == "" {
		t.Fatal("no response id to continue (see above)")
	}

	// 2. continuing them: 200, the answer recalls the word of its own conversation, continuation=true on the same revision
	r3 := ok("2-continue/non-stream-of-non-stream", opts{input: recall, previous: r1}, revA, realupstreamtest.MarkerAnswer)
	ok("2-continue/stream-of-stream", opts{input: recall, previous: r2, stream: true}, revA, realContWord2)
	ok("2-continue/stream-of-non-stream", opts{input: recall, previous: r1, stream: true}, revA, realupstreamtest.MarkerAnswer)

	// 6. a client that hangs up right after response.completed: the request is complete (#277), and the reply is still bound
	ok("6-hang-up-after-completed/new", opts{input: remember(realupstreamtest.MarkerAnswer), stream: true, hangUp: true}, revA, "")
	ok("6-hang-up-after-completed/continuation", opts{input: recall, previous: r2, stream: true, hangUp: true}, revA, realContWord2)

	// 5. unknown ids: 400 CONTINUATION_EXPIRED, nothing dispatched
	refused("5-unknown/random", opts{input: recall, previous: "resp_" + strings.Repeat("Z", 420)}, http.StatusBadRequest, "CONTINUATION_EXPIRED", "failed")
	altered := r1[:len(r1)-1] + map[bool]string{true: "A", false: "B"}[!strings.HasSuffix(r1, "A")]
	refused("5-unknown/real-id-one-char-changed", opts{input: recall, previous: altered}, http.StatusBadRequest, "CONTINUATION_EXPIRED", "failed")

	// 3. publish B: a new request goes to B (revision 2); the old continuation stays on A under revision 1, and so does its chain
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"expected_version": 2, "members": []any{member(provB, "fake-b")}},
		bearer(w.adminA), h), http.StatusOK, "")
	r = c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 3}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	revB := r.body["revision"].(map[string]any)["id"].(string)
	before := fakeCalls.Load()
	s, raw := call(opts{input: "hello " + realupstreamtest.MarkerPrompt})
	l := next()
	newToB := s == http.StatusOK && strings.Contains(raw, "from-b") && fakeCalls.Load() == before+1 && l.provider == provB && l.revision == revB
	if !newToB {
		fail("3-publish-b/new-request", "status %d, fake calls %d, ledger provider=B:%v revision=B:%v", s, fakeCalls.Load()-before, l.provider == provB, l.revision == revB)
	}
	t.Logf("RESULT %s 3-publish-b/new-request status=%d served_by_b=%v revision_b=%v", map[bool]string{true: "PASS", false: "FAIL"}[newToB], s,
		fakeCalls.Load() == before+1 && l.provider == provB, l.revision == revB)
	r4 := ok("3-publish-b/old-continuation-on-a", opts{input: recall, previous: r3}, revA, realupstreamtest.MarkerAnswer)
	if fakeCalls.Load() != before+1 {
		fail("3-publish-b/old-continuation-on-a", "the old continuation reached B")
	}
	ok("3-publish-b/chain-stays-on-a", opts{input: recall, previous: r4, stream: true}, revA, realupstreamtest.MarkerAnswer)

	// 4. revoking A (connection disabled) wins over the old snapshot: 403, never rerouted to B; re-enabling A resumes it
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+provA, map[string]any{"status": "disabled"}, bearer(w.adminA), h), http.StatusOK, "")
	refused("4-revoke-a/continuation", opts{input: recall, previous: r4}, http.StatusForbidden, "CONTINUATION_REVOKED", "denied")
	refused("4-revoke-a/continuation-stream", opts{input: recall, previous: r2, stream: true}, http.StatusForbidden, "CONTINUATION_REVOKED", "denied")
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+provA, map[string]any{"status": "active"}, bearer(w.adminA), h), http.StatusOK, "")
	ok("4-revoke-a/restored", opts{input: recall, previous: r4}, revA, realupstreamtest.MarkerAnswer)

	// no content marker, response id, placeholder or key in the gateway logs or anywhere in the database
	var dump strings.Builder
	var tables []string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`)
		if err != nil {
			return err
		}
		tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, tbl := range tables {
		_ = db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			var s string
			// table names come from information_schema, not from input
			if err := tx.QueryRow(ctx, `SELECT coalesce(string_agg(t::text, E'\n'), '') FROM `+pgx.Identifier{tbl}.Sanitize()+` t`).Scan(&s); err != nil {
				return err
			}
			read++
			dump.WriteString(s)
			return nil
		})
	}
	all := logs.String() + dump.String()
	leaks := 0
	for _, m := range append(realupstreamtest.Markers, realContWord2, "og-ph-placeholder", "Remember this codeword", "What codeword") {
		if strings.Contains(all, m) {
			leaks++
			t.Errorf("%q reached the gateway logs or the database", m)
		}
	}
	for i, id := range respIDs {
		if strings.Contains(all, id) {
			leaks++
			t.Errorf("response id #%d (length %d) reached the gateway logs or the database in clear text", i, len(id))
		}
	}
	if realupstreamtest.LeaksSecret(all) {
		leaks++
		t.Error("a key reached the gateway logs or the database")
	}
	t.Logf("RESULT %s no-plaintext: checked %d gateway log bytes and %d of %d tables (%d bytes) for content markers, %d response ids, the placeholder and the key",
		map[bool]string{true: "PASS", false: "FAIL"}[leaks == 0], len(logs.String()), read, len(tables), dump.Len(), len(respIDs))
}

func tailOf(s string, n int) string {
	s = realupstreamtest.Redact(s)
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
