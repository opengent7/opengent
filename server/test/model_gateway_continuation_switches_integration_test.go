//go:build integration

// 产品负责人 2026-10-25 确认的第 157、189、191、195 项（D-083 / D-084 规则：已确认的做法为默认值，替代做法是管理员开关，修改写审计）：
//
//   - 157：租户策略 model_virtual_key_project_admins_loosen（默认关）——租户策略为 project_admins 时，项目管理员能否把本项目放宽为
//     all_members；
//   - 191：租户策略 continuation_model_mismatch（reject 默认 / ignore）——continuation 的模型名与绑定不同时拒绝还是按绑定继续；
//   - 195：外部连接的 single_upstream_account（默认关）——确认后 New API / Sub2API 连接的回复与自有连接一样登记绑定，撤销后已有的绑定
//     CONTINUATION_UNSUPPORTED；
//   - 189：路由组发布版本的仍有效 continuation 数（只有计数）。
//
// 每项覆盖默认行为不变、切换后的行为、非管理员 403、跨租户 404，并检查数据库与日志中没有响应 ID 原文与正文。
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// TestModelKeyIssuersProjectAdminsLoosen（第 157 项）：默认租户策略为 project_admins 时项目管理员不能把本项目放宽为 all_members；
// 租户管理员开启 model_virtual_key_project_admins_loosen 后可以（审计带开关值）；关闭后又不能。只有租户管理员能修改开关，
// 其他租户 404。
func TestModelKeyIssuersProjectAdminsLoosen(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	setPolicy := func(token, slug string, body map[string]any) response {
		t.Helper()
		in := map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}
		for k, v := range body {
			in[k] = v
		}
		return c.do(http.MethodPut, "/tenants/"+slug+"/security-policy", in, bearer(token))
	}
	r := c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["model_virtual_key_project_admins_loosen"] != false {
		t.Fatalf("default: %v", r.body["security_policy"])
	}
	expect(t, setPolicy(w.adminA, w.slugA, map[string]any{"model_virtual_key_issuers": "project_admins"}), http.StatusOK, "")

	// default: memberA (project admin of p2) cannot loosen p2, may still tighten it or go back to inherit
	loosen := func(want int, code string) {
		t.Helper()
		r := c.do(http.MethodPatch, "/projects/"+w.p2, map[string]any{"model_key_issuers": "all_members"}, bearer(w.memberA), h)
		expect(t, r, want, code)
		if want == http.StatusForbidden && r.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "tenant_admin_required" {
			t.Fatalf("reason: %v", r.body)
		}
	}
	loosen(http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p2, map[string]any{"model_key_issuers": "project_admins"}, bearer(w.memberA), h), http.StatusOK, "")

	// only tenant admins change the switch; another tenant's policy is not found
	expect(t, setPolicy(w.memberA, w.slugA, map[string]any{"model_virtual_key_project_admins_loosen": true}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, setPolicy(w.adminA, w.slugB, map[string]any{"model_virtual_key_project_admins_loosen": true}), http.StatusNotFound, "NOT_FOUND")
	r = setPolicy(w.adminA, w.slugA, map[string]any{"model_virtual_key_project_admins_loosen": true})
	expect(t, r, http.StatusOK, "")
	if p := r.body["security_policy"].(map[string]any); p["model_virtual_key_project_admins_loosen"] != true || p["model_virtual_key_issuers"] != "project_admins" {
		t.Fatalf("policy: %v", p)
	}
	if a := pluginAudits(t, "setTenantSecurityPolicy", w.tenantA, w.tenantA); !strings.Contains(a[len(a)-1], `"model_virtual_key_project_admins_loosen": true`) {
		t.Fatalf("policy audits: %v", a)
	}
	// switched: the project admin loosens p2; a plain member of p1 still cannot change p1; another tenant's project is not found
	loosen(http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"model_key_issuers": "all_members"}, bearer(w.memberA), h),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/projects/"+w.pB, map[string]any{"model_key_issuers": "all_members"}, bearer(w.memberA), h),
		http.StatusNotFound, "NOT_FOUND")
	if a := pluginAudits(t, "updateProject", w.p2, w.tenantA); !strings.Contains(a[len(a)-1], `"model_key_issuers": "all_members"`) {
		t.Fatalf("project audits: %v", a)
	}
	// switched back: refused again
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p2, map[string]any{"model_key_issuers": "inherit"}, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, setPolicy(w.adminA, w.slugA, map[string]any{"model_virtual_key_project_admins_loosen": false}), http.StatusOK, "")
	loosen(http.StatusForbidden, "PERMISSION_DENIED")
}

// TestModelGatewayContinuationSwitches covers items 191, 195 and 189 on a real control plane, Gateway and PostgreSQL.
//
//nolint:gosec // 测试用的假密钥
func TestModelGatewayContinuationSwitches(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	const (
		nativeKey = "sk-CSW-SECRET-NATIVE"
		extKey    = "sk-CSW-SECRET-EXTERNAL"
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
		id := fmt.Sprintf("resp_CSW%04d", n.Add(1))
		usage := `{"input_tokens":11,"output_tokens":3,"total_tokens":14}`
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

	// a native connection (one account) behind native-slug, and a New API connection behind ext-slug; both point at the fake
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "csw-native", "upstream_provider": "openai", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeID := r.str("id")
	if r.body["single_upstream_account"] != false {
		t.Fatalf("default attestation: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": nativeKey}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/models", map[string]any{
		"backend_model": "gpt-native-backend", "model_slug": "native-slug", "protocols": []string{"responses"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	// the attestation only exists for New API and Sub2API connections
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID, map[string]any{"single_upstream_account": true}, bearer(w.adminA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "csw-native-2", "upstream_provider": "openai", "single_upstream_account": true,
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	enableGatewayPlugin(t, c, w.adminA, h, "new-api")
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "new-api", "name": "csw-nap", "backend_version": "v1.0.0-rc.44", "inference_base_url": "https://newapi.example.com",
		"inference_api_key": extKey,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	extID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+extID+"/models", map[string]any{
		"backend_model": "gpt-ext-backend", "model_slug": "ext-slug", "protocols": []string{"responses"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	exec(`UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, upstream.URL, nativeID)
	exec(`UPDATE model_gateway_providers SET inference_base_url = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, upstream.URL, extID)

	publish := func(name, slug, provider, model string) (string, string) {
		t.Helper()
		r := c.do(http.MethodPost, "/model-route-groups", map[string]any{
			"name": name, "model_slug": slug, "allowed_project_ids": []string{w.p1},
			"members": []any{map[string]any{"provider_id": provider, "backend_model": model, "protocol": "responses"}},
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		group := r.str("id")
		r = c.do(http.MethodPost, "/model-route-groups/"+group+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		if _, has := r.body["revision"].(map[string]any)["active_continuations"]; has {
			t.Fatalf("the publish response carries a count: %v", r.body["revision"])
		}
		return group, r.body["revision"].(map[string]any)["id"].(string)
	}
	nativeGroup, nativeRev := publish("csw-native", "native-slug", nativeID, "gpt-native-backend")
	_, extRev := publish("csw-ext", "ext-slug", extID, "gpt-ext-backend")

	// instances and the Gateway
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	newInstance := func(tenantID, project, owner string) *runtimeagent.Identity {
		t.Helper()
		id := ids.New(ids.Instance)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: id, TenantID: tenantID, ProjectID: project, OwnerID: owner, Name: "csw-" + id[len(id)-6:], InstanceClass: "standard-2c4g",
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
		return identity
	}
	memberID := mustUserID(t, c, w.memberA)
	identity := newInstance(w.tenantA, w.p1, memberID)
	identity2 := newInstance(w.tenantA, w.p1, memberID)
	identityB := newInstance(w.tenantB, w.pB, mustUserID(t, c, w.memberB))

	logs := &syncBuffer{}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	_ = lis.Close()
	const ttl = 3 * time.Hour
	stop, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: addr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour, ContinuationTTL: ttl,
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

	respID := regexp.MustCompile(`resp_CSW\d{4}`)
	call := func(id *runtimeagent.Identity, body string) (int, string) {
		t.Helper()
		client, err := id.CredentialClient("localhost", "")
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, "https://"+addr+"/m/responses/v1/responses", strings.NewReader(body))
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
	cont := func(model, prev string) string { return body(model, `,"previous_response_id":"`+prev+`"`) }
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
	ok := func(id *runtimeagent.Identity, b, wantKey, wantPrev, wantModel string) string {
		t.Helper()
		s, raw := call(id, b)
		if s != http.StatusOK || !strings.Contains(raw, "response.completed") {
			t.Fatalf("status %d: %s", s, raw)
		}
		if got := nextSeen(); got.key != wantKey || got.previous != wantPrev || got.model != wantModel {
			t.Fatalf("upstream saw %+v, want key %s previous %q model %s", got, wantKey, wantPrev, wantModel)
		}
		return respID.FindString(raw)
	}
	refused := func(id *runtimeagent.Identity, b string, status int, code string) {
		t.Helper()
		s, raw := call(id, b)
		if s != status || !strings.Contains(raw, code) {
			t.Fatalf("status %d %s, want %d %s", s, raw, status, code)
		}
		if strings.Contains(raw, "resp_CSW") {
			t.Fatalf("the error names the response: %s", raw)
		}
		select {
		case s := <-upSeen:
			t.Fatalf("%s reached the upstream: %+v", code, s)
		default:
		}
	}
	type binding struct {
		revision, provider, account string
		ttl                         time.Duration
	}
	bindingOf := func(responseID string) (binding, bool) {
		t.Helper()
		var b binding
		var created, expires time.Time
		err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT revision_id, provider_id, account_id, created_at, expires_at FROM model_continuation_bindings
				WHERE tenant_id = $1 AND response_hash = $2`, w.tenantA, domain.ContinuationHash(responseID)).
				Scan(&b.revision, &b.provider, &b.account, &created, &expires)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return b, false
		}
		if err != nil {
			t.Fatal(err)
		}
		b.ttl = expires.Sub(created)
		return b, true
	}
	setPolicy := func(token string, body map[string]any) response {
		t.Helper()
		in := map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}
		for k, v := range body {
			in[k] = v
		}
		return c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", in, bearer(token))
	}

	// --- 191: continuation_model_mismatch. Default reject: another model name is refused without a call.
	r1 := ok(identity, body("native-slug", ""), nativeKey, "", "gpt-native-backend")
	r = c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA))
	if r.body["security_policy"].(map[string]any)["continuation_model_mismatch"] != "reject" {
		t.Fatalf("default: %v", r.body["security_policy"])
	}
	refused(identity, cont("ext-slug", r1), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, setPolicy(w.memberA, map[string]any{"continuation_model_mismatch": "ignore"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, setPolicy(w.adminA, map[string]any{"continuation_model_mismatch": "anyway"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugB+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "continuation_model_mismatch": "ignore",
	}, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")
	r = setPolicy(w.adminA, map[string]any{"continuation_model_mismatch": "ignore"})
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["continuation_model_mismatch"] != "ignore" {
		t.Fatalf("policy: %v", r.body["security_policy"])
	}
	if a := pluginAudits(t, "setTenantSecurityPolicy", w.tenantA, w.tenantA); !strings.Contains(a[len(a)-1], `"continuation_model_mismatch": "ignore"`) {
		t.Fatalf("policy audits: %v", a)
	}
	// ignore: the continuation goes on the bound route (native connection, its backend model), whatever the request names;
	// the caller checks are unchanged
	r2 := ok(identity, cont("ext-slug", r1), nativeKey, r1, "gpt-native-backend")
	if b, found := bindingOf(r2); !found || b.revision != nativeRev || b.provider != nativeID {
		t.Fatalf("binding of the continued reply: %+v %v", b, found)
	}
	refused(identity2, cont("ext-slug", r1), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	refused(identityB, cont("ext-slug", r1), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	expect(t, setPolicy(w.adminA, map[string]any{"continuation_model_mismatch": "reject"}), http.StatusOK, "")
	refused(identity, cont("ext-slug", r2), http.StatusBadRequest, "INVALID_ARGUMENT")
	// (the ledger keeps the request's model name)
	var requested string
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT requested_model FROM llm_attempts WHERE tenant_id = $1 AND continuation
		ORDER BY started_at DESC LIMIT 1`, []any{w.tenantA}, &requested)
	if requested != "ext-slug" {
		t.Fatalf("requested model of the ignored-mismatch continuation: %q", requested)
	}

	// --- 195: single_upstream_account. Default off: an external reply is not bound; continuing it is CONTINUATION_EXPIRED.
	e1 := ok(identity, body("ext-slug", ""), extKey, "", "gpt-ext-backend")
	if _, found := bindingOf(e1); found {
		t.Fatal("an external reply was bound by default")
	}
	refused(identity, cont("ext-slug", e1), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	// only tenant admins attest; another tenant's connection is not found
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+extID, map[string]any{"single_upstream_account": true}, bearer(w.memberA), h),
		http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "csw-b", "upstream_provider": "openai", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.super), tenantHeader(w.slugB))
	expect(t, r, http.StatusCreated, "")
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+r.str("id"), map[string]any{"single_upstream_account": true}, bearer(w.adminA), h),
		http.StatusNotFound, "NOT_FOUND")
	// (the connection's loopback test address does not pass the API's address check: it is swapped around the change)
	attest := func(v bool) response {
		t.Helper()
		exec(`UPDATE model_gateway_providers SET inference_base_url = 'https://newapi.example.com' WHERE tenant_id = $1 AND id = $2`, w.tenantA, extID)
		r := c.do(http.MethodPatch, "/model-gateway/providers/"+extID, map[string]any{"single_upstream_account": v}, bearer(w.adminA), h)
		exec(`UPDATE model_gateway_providers SET inference_base_url = $2 WHERE tenant_id = $1 AND id = $3`, w.tenantA, upstream.URL, extID)
		return r
	}
	r = attest(true)
	expect(t, r, http.StatusOK, "")
	if r.body["single_upstream_account"] != true {
		t.Fatalf("attestation: %v", r.body)
	}
	if a := pluginAudits(t, "updateModelGatewayProvider", extID, w.tenantA); !strings.Contains(a[len(a)-1], `"single_upstream_account": true`) {
		t.Fatalf("connection audits: %v", a)
	}
	// on: bound like a native reply (hash only, no account, the configured TTL), continued once on the connection with
	// previous_response_id; other callers and another model are refused as for native bindings
	e2 := ok(identity, body("ext-slug", ""), extKey, "", "gpt-ext-backend")
	if b, found := bindingOf(e2); !found || b.revision != extRev || b.provider != extID || b.account != "" || b.ttl != ttl {
		t.Fatalf("external binding: %+v %v", b, found)
	}
	e3 := ok(identity, cont("ext-slug", e2), extKey, e2, "gpt-ext-backend")
	if _, found := bindingOf(e3); !found {
		t.Fatal("the continued external reply was not bound")
	}
	refused(identity2, cont("ext-slug", e2), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	refused(identityB, cont("ext-slug", e2), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	refused(identity, cont("native-slug", e2), http.StatusBadRequest, "INVALID_ARGUMENT")
	refused(identity, cont("ext-slug", "resp_UNKNOWN"), http.StatusBadRequest, "CONTINUATION_EXPIRED")
	// revocation wins as for native bindings
	exec(`UPDATE model_gateway_providers SET status = 'disabled' WHERE tenant_id = $1 AND id = $2`, w.tenantA, extID)
	refused(identity, cont("ext-slug", e2), http.StatusForbidden, "CONTINUATION_REVOKED")
	exec(`UPDATE model_gateway_providers SET status = 'active' WHERE tenant_id = $1 AND id = $2`, w.tenantA, extID)

	// --- 189: the revisions list and detail count the live bindings per revision (counts only); tenant admins only. An
	// expired binding (not yet pruned) is not counted.
	exec(`INSERT INTO model_continuation_bindings (id, tenant_id, project_id, user_id, caller_kind, instance_id, response_hash,
		route_group_id, revision_id, member_index, provider_id, account_id, expires_at, created_at)
		SELECT $1, tenant_id, project_id, user_id, caller_kind, instance_id, $2, route_group_id, revision_id, member_index, provider_id,
		account_id, now() - interval '1 minute', now() - interval '2 minutes'
		FROM model_continuation_bindings WHERE tenant_id = $3 AND revision_id = $4 LIMIT 1`,
		ids.New(ids.ModelContinuation), domain.ContinuationHash("resp_EXPIRED"), w.tenantA, nativeRev)
	r = c.do(http.MethodGet, "/model-route-groups/"+nativeGroup+"/revisions", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	items := r.body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["active_continuations"].(float64) != 2 {
		t.Fatalf("revisions: %v", items)
	}
	r = c.do(http.MethodGet, "/model-route-groups/"+nativeGroup+"/revisions/"+nativeRev, nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["active_continuations"].(float64) != 2 {
		t.Fatalf("revision: %v", r.body)
	}
	for k := range r.body {
		if strings.Contains(k, "response") || strings.Contains(k, "instance") || strings.Contains(k, "user") {
			t.Fatalf("the revision exposes %s", k)
		}
	}
	expect(t, c.do(http.MethodGet, "/model-route-groups/"+nativeGroup+"/revisions", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-route-groups/"+nativeGroup+"/revisions", nil, bearer(w.super), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	// --- 195 off again: no new bindings; existing external bindings answer CONTINUATION_UNSUPPORTED without a call
	expect(t, attest(false), http.StatusOK, "")
	if a := pluginAudits(t, "updateModelGatewayProvider", extID, w.tenantA); !strings.Contains(a[len(a)-1], `"single_upstream_account": false`) {
		t.Fatalf("connection audits: %v", a)
	}
	refused(identity, cont("ext-slug", e2), http.StatusBadRequest, "CONTINUATION_UNSUPPORTED")
	refused(identity, cont("ext-slug", e3), http.StatusBadRequest, "CONTINUATION_UNSUPPORTED")
	e4 := ok(identity, body("ext-slug", ""), extKey, "", "gpt-ext-backend")
	if _, found := bindingOf(e4); found {
		t.Fatal("an external reply was bound after the attestation was withdrawn")
	}

	// no response ID in clear text and no content in the database or the logs
	var dump string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce((SELECT string_agg(b::text, E'\n') FROM model_continuation_bindings b WHERE tenant_id = ANY($1)), '') || E'\n' ||
			coalesce((SELECT string_agg(e::text, E'\n') FROM llm_usage_events e WHERE tenant_id = ANY($1)), '') || E'\n' ||
			coalesce((SELECT string_agg(a::text, E'\n') FROM llm_attempts a WHERE tenant_id = ANY($1)), '') || E'\n' ||
			coalesce((SELECT string_agg(l::text, E'\n') FROM audit_logs l WHERE tenant_id = ANY($1)), '')`,
			[]string{w.tenantA, w.tenantB}).Scan(&dump)
	}); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"resp_CSW", "SECRET_", nativeKey, extKey, "og-ph-"} {
		if strings.Contains(dump, leak) || strings.Contains(logs.String(), leak) {
			t.Fatalf("%q leaked into the database or the logs", leak)
		}
	}
}
