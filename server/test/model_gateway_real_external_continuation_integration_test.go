//go:build integration

// 外部 connector 上的有状态 continuation 真实上游验收（plan-model-gateway-plugins §5.2、§10“三个外部插件兼容性”，arch-model-gateway
// “有状态 continuation”，默认跳过）：CLIProxyAPI / New API / Sub2API 的上游是真实 OpenAI 兼容供应商（准备方式同各 connector 包的
// TestReal<X>UpstreamInference；验收时每个后端配置两个渠道 / 账户指向同一供应商，经一个只记录“哪个渠道、是否带 store /
// previous_response_id、响应 ID 的短哈希”的转发代理，以观察粘滞——代理不是本测试的一部分）。
//
//  1. 后端行为（直接经 connector，不经 Host）：store=true 的回复 → previous_response_id 继续（非流式、流式），记录回复 ID 的形态与
//     继续时回答是否用到上一轮的上下文（复述要求记住的词）。只记录，不断言：后端能否保证把 continuation 发回保存回复的上游账户，
//     由 connector manifest 的 responses.continuation 能力与兼容性记录决定（三个后端都不声明，见兼容性记录 responses_continuation_unsupported）。
//  2. 产品行为（实例经真实控制面 + Gateway `/m/responses/v1/responses` + PostgreSQL，conversion=opengent 与 conversion=backend，成员协议
//     Responses）：store=true 的非流式与流式回复照常返回，但不登记绑定；继续它们 400 CONTINUATION_EXPIRED、没有尝试、不调用后端；
//     此前登记到外部连接的绑定（直接写入数据库，模拟本修复之前的绑定）继续时 400 CONTINUATION_UNSUPPORTED、没有尝试。
//
// 最后在 Gateway 日志与整个数据库中查找正文标记、响应 ID 原文、占位凭据与 Key：都不能出现。
package test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/realupstreamtest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// 外部 continuation 验收中要记住的词（与其他正文标记一起做泄露检查）。
const (
	realExtContWord1 = "OGREALEXTWORDOTTER"
	realExtContWord2 = "OGREALEXTWORDHERON"
)

// realContBackend is one running external backend whose upstream is the real OpenAI-compatible provider.
type realContBackend struct {
	plugin, version, url, key, model string
	conn                             modelgateway.Plugin
}

// realContBackends reads the backends the operator started (each skipped when its URL is unset); the model is the
// backend's name for the OpenAI-compatible provider's model.
func realContBackends(t *testing.T) []realContBackend {
	t.Helper()
	openaiModel := realupstreamtest.Of(t, realupstreamtest.Providers(t), "openai").Models[0]
	var out []realContBackend
	for _, b := range []struct {
		plugin, version, urlEnv, keyEnv, model string
		conn                                   modelgateway.Plugin
	}{
		{
			cliproxyapi.PluginKey, cliproxyapi.BackendVersion, "OPENGENT_CLIPROXYAPI_REAL_URL", "OPENGENT_CLIPROXYAPI_REAL_KEY_FILE", "og-real-gpt",
			cliproxyapi.New(connector.Options{}),
		},
		{
			newapi.PluginKey, newapi.BackendVersion, "OPENGENT_NEWAPI_REAL_URL", "OPENGENT_NEWAPI_REAL_KEY_FILE", openaiModel,
			newapi.New(connector.Options{}),
		},
		{
			sub2api.PluginKey, sub2api.BackendVersion, "OPENGENT_SUB2API_REAL_URL", "OPENGENT_SUB2API_REAL_OPENAI_KEY_FILE", openaiModel,
			sub2api.New(connector.Options{}),
		},
	} {
		if os.Getenv(b.urlEnv) == "" {
			continue
		}
		out = append(out, realContBackend{b.plugin, b.version, os.Getenv(b.urlEnv), realupstreamtest.SecretFile(t, b.keyEnv), b.model, b.conn})
	}
	if len(out) == 0 {
		t.Skip("no real external backend is configured")
	}
	return out
}

// realContBody is a Responses request: a new conversation (instructions) or a continuation of previous.
func realContBody(model, input, previous string, stream bool) []byte {
	v := map[string]any{"model": model, "store": true, "max_output_tokens": 1024, "input": input}
	if previous == "" {
		v["instructions"] = "You are a test. " + realupstreamtest.MarkerSystem
	} else {
		v["previous_response_id"] = previous
	}
	if stream {
		v["stream"] = true
	}
	b, _ := json.Marshal(v)
	return b
}

// realContResponseID is a Responses reply's id (the top-level id, or response.id of the stream's terminal event).
func realContResponseID(stream bool, raw string) string {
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
		if json.Unmarshal([]byte(strings.TrimSpace(data)), &ev) == nil && ev.Response.ID != "" && (ev.Type == "response.completed" || id == "") {
			id = ev.Response.ID
		}
	}
	return id
}

// idKind describes a response id without revealing it: its prefix kind and length.
func idKind(id string) string {
	switch {
	case id == "":
		return "none"
	case strings.HasPrefix(id, "resp_"):
		return fmt.Sprintf("resp_/%d", len(id))
	case strings.HasPrefix(id, "chatcmpl"):
		return fmt.Sprintf("chatcmpl/%d", len(id))
	}
	return fmt.Sprintf("other/%d", len(id))
}

func TestModelGatewayRealExternalContinuation(t *testing.T) {
	if os.Getenv(realupstreamtest.EnvProviders) == "" {
		t.Skip(realupstreamtest.EnvProviders + " is not set (real upstream inference)")
	}
	backends := realContBackends(t)
	const remember = "Remember this codeword for later: %s. For now reply with only the word OK. " + realupstreamtest.MarkerPrompt
	const recall = "What codeword did I ask you to remember? Reply with only the codeword."
	var respIDs []string

	// 1. the backend's own behaviour, straight through the connector
	for _, b := range backends {
		base, err := url.Parse(b.url)
		if err != nil {
			t.Fatal(err)
		}
		direct := func(body []byte) (int, string) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			meta, _ := meter.ReadRequestMeta(body)
			w := httptest.NewRecorder()
			res, err := b.conn.Call(ctx, modelgateway.CallRequest{
				Upstream: modelgateway.Upstream{BaseURL: base, Protocol: wire.Responses, Model: b.model, Credential: modelgateway.Credential{Value: b.key}},
				Protocol: wire.Responses, Method: http.MethodPost, Path: "v1/responses", Body: body, Meta: meta,
				RequestID: "lrq_REALEXTCONT", AttemptID: "lat_REALEXTCONT",
			}, w)
			if err != nil {
				return res.StatusCode, "error " + string(modelgateway.Classify(err))
			}
			return res.StatusCode, w.Body.String()
		}
		s, raw := direct(realContBody(b.model, fmt.Sprintf(remember, realExtContWord1), "", false))
		first := realContResponseID(false, raw)
		respIDs = append(respIDs, first)
		t.Logf("RESULT INFO %s backend-direct store=true status=%d reply_id=%s", b.plugin, s, idKind(first))
		if s != http.StatusOK || first == "" {
			t.Errorf("%s: the backend did not answer a stored Responses request: %d %s", b.plugin, s, tailOf(raw, 300))
			continue
		}
		distinct := map[string]bool{first: true}
		for _, stream := range []bool{false, true} {
			s, raw := direct(realContBody(b.model, recall, first, stream))
			answer, perr := realupstreamtest.Answer(wire.Responses, stream, raw)
			id := realContResponseID(stream, raw)
			respIDs, distinct[id] = append(respIDs, id), true
			t.Logf("RESULT INFO %s backend-direct previous_response_id stream=%v status=%d reply_id=%s parse_ok=%v recalled=%v", b.plugin, stream, s,
				idKind(id), perr == nil, strings.Contains(answer, realExtContWord1))
		}
		t.Logf("RESULT INFO %s backend-direct distinct reply ids %d of 3", b.plugin, len(distinct))
	}

	// 2. the product: through the real control plane, Gateway and PostgreSQL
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
	type conn struct{ provider, slug, group, revision string }
	conns := map[string]conn{}
	for _, b := range backends {
		enableGatewayPlugin(t, c, w.adminA, h, b.plugin)
		r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key": b.plugin, "name": "real-cont-" + b.plugin, "backend_version": b.version, "inference_base_url": "https://" + b.plugin + ".example.com",
			"inference_api_key": b.key,
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		id := r.str("id")
		slug := "real-cont-" + b.plugin
		expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+id+"/models", map[string]any{
			"backend_model": b.model, "model_slug": slug, "protocols": []string{"responses"},
		}, bearer(w.adminA), h), http.StatusCreated, "")
		r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
			"name": slug, "model_slug": slug, "allowed_project_ids": []string{w.p1}, "members": []any{
				map[string]any{"provider_id": id, "backend_model": b.model, "protocol": "responses"},
			},
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		group := r.str("id")
		r = c.do(http.MethodPost, "/model-route-groups/"+group+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		conns[b.plugin] = conn{provider: id, slug: slug, group: group, revision: r.body["revision"].(map[string]any)["id"].(string)}
		// the API checks the address (no private ones); the connection then points at the running backend
		exec(`UPDATE model_gateway_providers SET inference_base_url = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, b.url, id)
	}

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	inst := ids.New(ids.Instance)
	memberID := mustUserID(t, c, w.memberA)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "mg-real-ext-cont", InstanceClass: "standard-2c4g",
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

	call := func(body []byte) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, "https://"+addr+"/m/responses/v1/responses", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(realupstreamtest.Redact(err.Error()))
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	type ledger struct {
		status, errClass string
		attempts         int
		continuation     bool
	}
	seen := []string{}
	next := func() ledger {
		t.Helper()
		var l ledger
		var reqID string
		eventually(t, "the call's ledger event", func() bool {
			return db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT e.request_id, e.status, e.error_class,
					(SELECT count(*) FROM llm_attempts a WHERE a.tenant_id = e.tenant_id AND a.request_id = e.request_id),
					coalesce((SELECT bool_or(a.continuation) FROM llm_attempts a WHERE a.tenant_id = e.tenant_id AND a.request_id = e.request_id), false)
					FROM llm_usage_events e WHERE e.tenant_id = $1 AND e.instance_id = $2 AND NOT (e.request_id = ANY($3))
					ORDER BY e.occurred_at LIMIT 1`, w.tenantA, inst, seen).Scan(&reqID, &l.status, &l.errClass, &l.attempts, &l.continuation)
			}) == nil
		})
		seen = append(seen, reqID)
		return l
	}
	bound := func(responseID string) bool {
		t.Helper()
		n := 0
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM model_continuation_bindings WHERE tenant_id = $1 AND response_hash = $2`,
				w.tenantA, domain.ContinuationHash(responseID)).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	verdict := func(ok bool) string { return map[bool]string{true: "PASS", false: "FAIL"}[ok] }

	for _, b := range backends {
		cn := conns[b.plugin]
		for _, conv := range []string{domain.GatewayConversionOpenGent, domain.GatewayConversionBackend} {
			if conv == domain.GatewayConversionBackend {
				exec(`UPDATE model_gateway_providers SET inference_base_url = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, "https://"+b.plugin+".example.com", cn.provider)
				expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+cn.provider, map[string]any{"conversion": "backend"}, bearer(w.adminA), h), http.StatusOK, "")
				exec(`UPDATE model_gateway_providers SET inference_base_url = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, b.url, cn.provider)
			}
			step := b.plugin + " conversion=" + conv
			// new stored replies: answered, not bound
			var replies []string
			for i, stream := range []bool{false, true} {
				word := []string{realExtContWord1, realExtContWord2}[i]
				s, raw := call(realContBody(cn.slug, fmt.Sprintf(remember, word), "", stream))
				answer, perr := realupstreamtest.Answer(wire.Responses, stream, raw)
				id := realContResponseID(stream, raw)
				replies, respIDs = append(replies, id), append(respIDs, id)
				l := next()
				ok := s == http.StatusOK && perr == nil && strings.TrimSpace(answer) != "" && id != "" && l.status == domain.LLMStatusSucceeded &&
					l.attempts == 1 && !l.continuation && !bound(id)
				if !ok {
					t.Errorf("%s new stream=%v: status %d reply %v ledger %+v bound %v: %s", step, stream, s, perr, l, bound(id), tailOf(raw, 300))
				}
				t.Logf("RESULT %s %s new store=true stream=%v status=%d reply_id=%s ledger=%s attempts=%d bound=%v", verdict(ok), step, stream, s,
					idKind(id), l.status, l.attempts, bound(id))
			}
			// continuing them: nothing was bound, so CONTINUATION_EXPIRED without an attempt
			for i, stream := range []bool{false, true} {
				if replies[i] == "" {
					continue
				}
				s, raw := call(realContBody(cn.slug, recall, replies[i], stream))
				l := next()
				ok := s == http.StatusBadRequest && strings.Contains(raw, "CONTINUATION_EXPIRED") && l.status == domain.LLMStatusFailed && l.attempts == 0
				if !ok {
					t.Errorf("%s continue stream=%v: status %d ledger %+v: %s", step, stream, s, l, tailOf(raw, 300))
				}
				t.Logf("RESULT %s %s previous_response_id stream=%v status=%d ledger=%s/%s attempts=%d", verdict(ok), step, stream, s, l.status, l.errClass, l.attempts)
			}
			// a binding to the external connection recorded before this fix: CONTINUATION_UNSUPPORTED, never sent to the backend
			if replies[0] == "" {
				continue
			}
			if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
				now := time.Now().UTC()
				_, err := q.CreateModelContinuationBinding(ctx, sqlc.CreateModelContinuationBindingParams{
					ID: ids.New(ids.ModelContinuation), TenantID: w.tenantA, ProjectID: w.p1, UserID: memberID, CallerKind: domain.LLMCallerInstance,
					InstanceID: pgtype.Text{String: inst, Valid: true}, ResponseHash: domain.ContinuationHash(replies[0]), RouteGroupID: cn.group,
					RevisionID: cn.revision, ProviderID: cn.provider,
					ExpiresAt: pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}, CreatedAt: pgtype.Timestamptz{Time: now, Valid: true},
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			s, raw := call(realContBody(cn.slug, recall, replies[0], false))
			l := next()
			ok := s == http.StatusBadRequest && strings.Contains(raw, "CONTINUATION_UNSUPPORTED") && l.status == domain.LLMStatusFailed && l.attempts == 0
			if !ok {
				t.Errorf("%s stale binding: status %d ledger %+v: %s", step, s, l, tailOf(raw, 300))
			}
			t.Logf("RESULT %s %s stale-binding previous_response_id status=%d ledger=%s/%s attempts=%d", verdict(ok), step, s, l.status, l.errClass, l.attempts)
			// (CLIProxyAPI may answer two requests with the same chat completion id: drop the seeded binding)
			exec(`DELETE FROM model_continuation_bindings WHERE tenant_id = $1 AND response_hash = $2`, w.tenantA, domain.ContinuationHash(replies[0]))
		}
	}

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
	for _, m := range append(realupstreamtest.Markers, realExtContWord1, realExtContWord2, "og-ph-placeholder", "Remember this codeword", "What codeword") {
		if strings.Contains(all, m) {
			leaks++
			t.Errorf("%q reached the gateway logs or the database", m)
		}
	}
	for i, id := range respIDs {
		if id != "" && strings.Contains(all, id) {
			leaks++
			t.Errorf("response id #%d (%s) reached the gateway logs or the database in clear text", i, idKind(id))
		}
	}
	if realupstreamtest.LeaksSecret(all) {
		leaks++
		t.Error("a key reached the gateway logs or the database")
	}
	t.Logf("RESULT %s no-plaintext: checked %d gateway log bytes and %d of %d tables (%d bytes) for content markers, %d response ids, the placeholder and the keys",
		verdict(leaks == 0), len(logs.String()), read, len(tables), dump.Len(), len(respIDs))
}
