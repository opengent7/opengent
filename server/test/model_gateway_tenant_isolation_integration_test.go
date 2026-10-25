//go:build integration

// 外部 Token / group / account 的跨租户负向测试（plan-model-gateway-plugins.md §10“多租户”）：租户 A 与租户 B 配置“看起来相同”的外部
// 连接——同一个 CLIProxyAPI 后端地址、同一个推理 Key（外部 Token）与管理 Key、同一个 external_scope_ref、同一个后端分组
// （backend_route_ref）、同一个模型 slug——各自的路由组、账户与虚拟 Key。覆盖：
//
//  1. 管理接口：租户 B 的管理员对 A 的连接、账户、目录条目、操作、路由组、发布版本与虚拟 Key 的每个接口都与不存在的 ID 一样 404，
//     列表里没有 A 的对象，A 的对象没有被改动；
//  2. 引用：B 的路由组成员 / 虚拟 Key 引用 A 的连接或路由组时与不存在的 ID 同一个错误；数据库外键也拒绝 B 的行引用 A 的连接与操作；
//  3. 数据面的解析：以 B 的租户解密 A 的推理凭据、管理凭据、读取 A 的连接、托管轮换状态与托管对象，一律当作不存在；同名 slug 只解析到
//     本租户的连接；
//  4. 数据面：两个租户的虚拟 Key 调用同一 slug，各自只到本租户的连接（后端看到各自的 Key）；同一外部 Token 在 A 上的 403 冷却不影响 B；
//     上游对两个租户返回同一个响应 ID 时 continuation 绑定按租户分开、继续时各自回到本租户的账户；尝试与账本只归属调用方租户。
package test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// isoTenant 是一个租户中配置的对象。
type isoTenant struct {
	id, project string
	token       string
	h           opt
	// cpaSame 用两个租户共用的推理 Key（同一外部 Token），cpaOwn 用本租户自己的推理 Key；两者指向同一个 CLIProxyAPI。
	cpaSame, cpaOwn, native, nativeAcct, resp, respAcct string
	entrySame                                           string
	groupSame, groupOwn, groupResp, revResp             string
	vkID, vkToken                                       string
}

func (it isoTenant) providers() []string {
	return []string{it.cpaSame, it.cpaOwn, it.native, it.resp}
}

//nolint:gosec // 测试用的假密钥
func TestModelGatewayExternalTenantIsolation(t *testing.T) {
	const (
		sharedKey  = "sk-cpa-ISO-SECRET-SHARED"
		ownKeyA    = "sk-cpa-ISO-SECRET-OWN-A"
		ownKeyB    = "sk-cpa-ISO-SECRET-OWN-B"
		cpaMgmt    = "cpa-mgmt-ISO-SECRET-MANAGEMENT"
		cpaModel   = "cpa-claude"
		scopeRef   = "backend-user-7"
		groupRef   = "group-shared"
		responseID = "resp_ISOSAME0001"
	)
	// the control plane has a Gateway client (connection tests and management reads reach the tenant check); nothing
	// listens on its address
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := lis.Addr().String()
	_ = lis.Close()
	c, _ := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = vkMasterKey
		cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL = true, vkPublicURL
		cfg.Tunnel.CredentialAddr = credAddr
	})
	w := setupWorld(t, c)
	ctx := context.Background()

	cpa := cliproxyapitest.New(t, cliproxyapitest.Options{
		InferenceKeys: []string{sharedKey, ownKeyA, ownKeyB}, ManagementKey: cpaMgmt, Models: []string{cpaModel},
	})
	fixture, err := os.ReadFile("../internal/modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var nativeSeen, respSeen []string
	nativeUp := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		nativeSeen = append(nativeSeen, r.Header.Get("X-Api-Key"))
		mu.Unlock()
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write(fixture)
	}))
	defer nativeUp.Close()
	// the OpenAI upstream answers every request with the same response ID, whichever tenant's account calls it
	respUp := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			Previous string `json:"previous_response_id"`
		}
		_ = json.Unmarshal(raw, &b)
		mu.Lock()
		respSeen = append(respSeen, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+"|"+b.Previous)
		mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(rw, `{"id":"`+responseID+`","object":"response","model":"gpt-x","status":"completed","output":[{"type":"message",`+
			`"content":[{"type":"output_text","text":"SECRET_ANSWER"}]}],"usage":{"input_tokens":11,"output_tokens":3,"total_tokens":14}}`)
	}))
	defer respUp.Close()

	// 两个租户：外观相同的外部连接、自有账户、目录条目与路由组；A 由租户管理员配置，B 由超级管理员以 B 的租户头配置。
	configure := func(tenantID, project, token string, h opt, ownKey, tag string) isoTenant {
		t.Helper()
		it := isoTenant{id: tenantID, project: project, token: token, h: h}
		enableGatewayPlugin(t, c, token, h, "cliproxyapi")
		create := func(path string, body map[string]any) string {
			t.Helper()
			r := c.do(http.MethodPost, path, body, bearer(token), h)
			expect(t, r, http.StatusCreated, "")
			return r.str("id")
		}
		cpaConn := func(name, key string) string {
			id := create("/model-gateway/providers", map[string]any{
				"plugin_key": "cliproxyapi", "name": name, "backend_version": "v8.0.36", "inference_base_url": "https://cpa.example.com",
				"inference_api_key": key, "management_base_url": "https://cpa.example.com", "management_api_key": cpaMgmt,
				"external_scope_ref": scopeRef,
			})
			return id
		}
		it.cpaSame, it.cpaOwn = cpaConn("cpa-same", sharedKey), cpaConn("cpa-own", ownKey)
		it.entrySame = create("/model-gateway/providers/"+it.cpaSame+"/models", map[string]any{
			"backend_model": cpaModel, "backend_route_ref": groupRef, "model_slug": "iso-same", "protocols": []string{"anthropic"},
		})
		create("/model-gateway/providers/"+it.cpaOwn+"/models", map[string]any{
			"backend_model": cpaModel, "backend_route_ref": groupRef, "model_slug": "iso-own", "protocols": []string{"anthropic"},
		})
		it.native = create("/model-gateway/providers", map[string]any{"plugin_key": "opengent", "name": "native", "upstream_provider": "anthropic"})
		it.nativeAcct = create("/model-gateway/providers/"+it.native+"/accounts",
			map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "sk-ant-ISO-SECRET-NATIVE-" + tag})
		create("/model-gateway/providers/"+it.native+"/models", map[string]any{
			"backend_model": "claude-backend", "model_slug": "iso-same", "protocols": []string{"anthropic"},
		})
		it.resp = create("/model-gateway/providers", map[string]any{"plugin_key": "opengent", "name": "resp", "upstream_provider": "openai"})
		it.respAcct = create("/model-gateway/providers/"+it.resp+"/accounts",
			map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "sk-ISO-SECRET-RESP-" + tag})
		create("/model-gateway/providers/"+it.resp+"/models", map[string]any{
			"backend_model": "gpt-backend", "model_slug": "iso-resp", "protocols": []string{"responses"},
		})
		group := func(slug string, members ...map[string]any) (string, string) {
			t.Helper()
			id := create("/model-route-groups", map[string]any{"name": slug, "model_slug": slug, "members": members})
			r := c.do(http.MethodPost, "/model-route-groups/"+id+":publish", map[string]any{"expected_version": 1}, bearer(token), h)
			expect(t, r, http.StatusOK, "")
			return id, r.body["revision"].(map[string]any)["id"].(string)
		}
		member := func(provider, model string, extra ...string) map[string]any {
			m := map[string]any{"provider_id": provider, "backend_model": model, "protocol": "anthropic"}
			if len(extra) > 0 {
				m["backend_route_ref"], m["protocol"] = extra[0], extra[1]
			}
			return m
		}
		it.groupSame, _ = group("iso-same", member(it.cpaSame, cpaModel, groupRef, "anthropic"), member(it.native, "claude-backend"))
		it.groupOwn, _ = group("iso-own", member(it.cpaOwn, cpaModel, groupRef, "anthropic"))
		it.groupResp, it.revResp = group("iso-resp", member(it.resp, "gpt-backend", "", "responses"))
		// the management API refuses loopback addresses: point the connections at the local fakes
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			for _, id := range []string{it.cpaSame, it.cpaOwn} {
				if _, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET inference_base_url = $3, management_base_url = $3
					WHERE tenant_id = $1 AND id = $2`, tenantID, id, cpa.URL); err != nil {
					return err
				}
			}
			for id, u := range map[string]string{it.native: nativeUp.URL, it.resp: respUp.URL} {
				if _, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET upstream_base_url = $3 WHERE tenant_id = $1 AND id = $2`,
					tenantID, id, u); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return it
	}
	a := configure(w.tenantA, w.p1, w.adminA, tenantHeader(w.slugA), ownKeyA, "A")
	b := configure(w.tenantB, w.pB, w.super, tenantHeader(w.slugB), ownKeyB, "B")

	// virtual keys: one member of each tenant
	for _, x := range []struct {
		it            *isoTenant
		admin, member string
		slug          string
	}{{&a, w.adminA, w.memberA, w.slugA}, {&b, w.super, w.memberB, w.slugB}} {
		expect(t, c.do(http.MethodPut, "/tenants/"+x.slug+"/security-policy", map[string]any{
			"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_model_virtual_keys": true,
		}, bearer(x.admin)), http.StatusOK, "")
		r := c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": x.it.project, "name": "iso"}, bearer(x.member), x.it.h)
		expect(t, r, http.StatusCreated, "")
		x.it.vkID, x.it.vkToken = r.str("id"), r.str("token")
	}
	// an operation and a managed (adopted) key of tenant A's shared-Token connection
	key, _ := secret.ParseMasterKey(vkMasterKey)
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	creds := service.NewCredentialService(db, box)
	opA := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO model_gateway_operations (id, tenant_id, provider_id, type, status, phase, started_at, finished_at)
			VALUES ($1, $2, $3, 'rotate_inference_key', 'succeeded', 'done', now(), now())`, opA, w.tenantA, a.cpaSame)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const keyHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	refA, err := creds.CreateManagedRef(ctx, w.tenantA, a.cpaSame, opA, gateway.ManagedRef{
		Origin: domain.ManagedRefAdopted, Name: "default", KeyHash: keyHash, Status: domain.ManagedRefActive,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. every management endpoint with tenant B's header on tenant A's objects answers like an unknown ID
	missing := map[string]string{
		a.cpaSame: ids.New(ids.ModelGatewayProvider), a.native: ids.New(ids.ModelGatewayProvider), a.nativeAcct: ids.New(ids.ModelGatewayAccount),
		a.entrySame: ids.New(ids.ModelCatalogEntry), opA: ids.New(ids.Operation), a.groupResp: ids.New(ids.ModelRouteGroup),
		a.revResp: ids.New(ids.ModelRouteRevision), a.vkID: ids.New(ids.ModelVirtualKey),
	}
	sameAsUnknown := func(method, path string, body map[string]any) {
		t.Helper()
		unknown := path
		for other, fake := range missing {
			unknown = strings.ReplaceAll(unknown, other, fake)
		}
		got := c.do(method, path, body, bearer(w.super), b.h)
		want := c.do(method, unknown, body, bearer(w.super), b.h)
		if got.status != http.StatusNotFound || got.code() != "NOT_FOUND" {
			t.Fatalf("%s %s: %d %v, want 404 NOT_FOUND", method, path, got.status, got.body)
		}
		if got.body["error"].(map[string]any)["message"] != want.body["error"].(map[string]any)["message"] || want.status != got.status {
			t.Fatalf("%s %s: %v differs from an unknown ID's %d %v", method, path, got.body, want.status, want.body)
		}
	}
	p := "/model-gateway/providers/" + a.cpaSame
	for _, e := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodGet, p, nil},
		{http.MethodPatch, p, map[string]any{"name": "taken-over"}},
		{http.MethodDelete, p, nil},
		{http.MethodPost, p + ":test", nil},
		{http.MethodGet, p + "/upstream-models", nil},
		{http.MethodPost, p + ":check-management", nil},
		{http.MethodGet, p + "/capabilities", nil},
		{http.MethodGet, p + "/external-quota", nil},
		{http.MethodGet, p + "/external-usage", nil},
		{http.MethodGet, p + "/reconciliation", nil},
		{http.MethodGet, p + "/external-pricing", nil},
		{http.MethodGet, p + "/external-accounts", nil},
		{http.MethodGet, p + "/external-routes", nil},
		{http.MethodPost, p + ":sync-models", nil},
		{http.MethodGet, p + "/model-sync", nil},
		{http.MethodPost, p + ":rotate-inference-key", nil},
		{http.MethodGet, p + "/operations", nil},
		{http.MethodGet, p + "/models", nil},
		{http.MethodPost, p + "/models", map[string]any{"backend_model": "m", "model_slug": "m", "protocols": []string{"anthropic"}}},
		{http.MethodGet, p + "/models/" + a.entrySame, nil},
		{http.MethodPatch, p + "/models/" + a.entrySame, map[string]any{"enabled": false}},
		{http.MethodDelete, p + "/models/" + a.entrySame, nil},
		// tenant A's catalog entry and account through tenant B's own connections
		{http.MethodGet, "/model-gateway/providers/" + b.cpaSame + "/models/" + a.entrySame, nil},
		{http.MethodGet, "/model-gateway/providers/" + b.native + "/accounts/" + a.nativeAcct, nil},
		{http.MethodGet, "/model-gateway/providers/" + a.native + "/accounts", nil},
		{http.MethodPost, "/model-gateway/providers/" + a.native + "/accounts", map[string]any{"account_label": "x", "auth_kind": "api_key", "api_key": "sk-x-0000"}},
		{http.MethodGet, "/model-gateway/providers/" + a.native + "/accounts/" + a.nativeAcct, nil},
		{http.MethodPatch, "/model-gateway/providers/" + a.native + "/accounts/" + a.nativeAcct, map[string]any{"account_label": "x"}},
		{http.MethodDelete, "/model-gateway/providers/" + a.native + "/accounts/" + a.nativeAcct, nil},
		{http.MethodGet, "/model-gateway/operations/" + opA, nil},
		{http.MethodPost, "/model-gateway/virtual-keys/" + a.vkID + ":revoke", nil},
		{http.MethodGet, "/model-route-groups/" + a.groupResp, nil},
		{http.MethodPatch, "/model-route-groups/" + a.groupResp, map[string]any{"name": "taken-over"}},
		{http.MethodDelete, "/model-route-groups/" + a.groupResp, nil},
		{http.MethodPost, "/model-route-groups/" + a.groupResp + ":publish", map[string]any{"expected_version": 1}},
		{http.MethodGet, "/model-route-groups/" + a.groupResp + "/revisions", nil},
		{http.MethodGet, "/model-route-groups/" + a.groupResp + "/revisions/" + a.revResp, nil},
		{http.MethodGet, "/model-route-groups/" + b.groupResp + "/revisions/" + a.revResp, nil},
	} {
		sameAsUnknown(e.method, e.path, e.body)
	}
	// tenant B's lists hold none of tenant A's objects
	aIDs := append(a.providers(), a.groupSame, a.groupOwn, a.groupResp, a.vkID, a.nativeAcct, a.entrySame, opA)
	lists := []string{
		"/model-gateway/providers", "/model-route-groups", "/model-gateway/virtual-keys",
		"/model-gateway/providers/" + b.cpaSame + "/operations", "/model-gateway/providers/" + b.cpaSame + "/models",
		"/model-gateway/providers/" + b.native + "/accounts",
	}
	for _, path := range lists {
		r := c.do(http.MethodGet, path, nil, bearer(w.super), b.h)
		expect(t, r, http.StatusOK, "")
		for _, id := range aIDs {
			if strings.Contains(r.raw(), id) {
				t.Fatalf("%s lists tenant A's %s: %s", path, id, r.raw())
			}
		}
	}
	// tenant A's objects are untouched
	r := c.do(http.MethodGet, "/model-gateway/providers/"+a.cpaSame, nil, bearer(w.adminA), a.h)
	expect(t, r, http.StatusOK, "")
	if r.str("name") != "cpa-same" || r.str("status") != "active" {
		t.Fatalf("tenant A's connection changed: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+a.native+"/accounts/"+a.nativeAcct, nil, bearer(w.adminA), a.h), http.StatusOK, "")
	r = c.do(http.MethodGet, "/model-route-groups/"+a.groupResp, nil, bearer(w.adminA), a.h)
	expect(t, r, http.StatusOK, "")
	if r.str("name") != "iso-resp" || r.str("status") != "published" {
		t.Fatalf("tenant A's route group changed: %v", r.body)
	}

	// 2. references: tenant B naming tenant A's connection (same model and group) or route group gets the unknown ID's error
	invalidLike := func(token, path, method string, body func(id string) map[string]any, other, field string) {
		t.Helper()
		got := c.do(method, path, body(other), bearer(token), b.h)
		want := c.do(method, path, body(missing[other]), bearer(token), b.h)
		expect(t, got, http.StatusBadRequest, "INVALID_ARGUMENT")
		expect(t, want, http.StatusBadRequest, "INVALID_ARGUMENT")
		gd, _ := got.body["error"].(map[string]any)["details"].(map[string]any)
		wd, _ := want.body["error"].(map[string]any)["details"].(map[string]any)
		gm := strings.ReplaceAll(got.body["error"].(map[string]any)["message"].(string), other, missing[other])
		if gd["field"] != field || wd["field"] != field || gm != want.body["error"].(map[string]any)["message"] {
			t.Fatalf("%s %s: %v differs from an unknown ID's %v", method, path, got.body, want.body)
		}
	}
	memberOf := func(id string) map[string]any {
		return map[string]any{"name": "steal", "model_slug": "steal", "members": []any{
			map[string]any{"provider_id": id, "backend_model": cpaModel, "backend_route_ref": groupRef, "protocol": "anthropic"},
		}}
	}
	invalidLike(w.super, "/model-route-groups", http.MethodPost, memberOf, a.cpaSame, "members[0].provider_id")
	invalidLike(w.super, "/model-route-groups/"+b.groupOwn, http.MethodPatch, func(id string) map[string]any {
		return map[string]any{"members": memberOf(id)["members"]}
	}, a.cpaSame, "members[0].provider_id")
	missing[a.groupSame] = ids.New(ids.ModelRouteGroup)
	invalidLike(w.memberB, "/me/model-keys", http.MethodPost, func(id string) map[string]any {
		return map[string]any{"project_id": w.pB, "route_group_ids": []string{id}}
	}, a.groupSame, "route_group_ids")
	// tenant B's own draft and keys did not change
	r = c.do(http.MethodGet, "/model-route-groups/"+b.groupOwn, nil, bearer(w.super), b.h)
	expect(t, r, http.StatusOK, "")
	if ms, _ := r.body["members"].([]any); len(ms) != 1 || ms[0].(map[string]any)["provider_id"] != b.cpaOwn {
		t.Fatalf("tenant B's draft members %v", r.body)
	}
	// the database refuses tenant B's rows pointing at tenant A's connection or operation (composite foreign keys)
	refused := func(sql string, args ...any) {
		t.Helper()
		err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "foreign key") {
			t.Fatalf("%s: %v, want a foreign key violation", sql, err)
		}
	}
	refused(`INSERT INTO model_route_members (id, tenant_id, route_group_id, provider_id, backend_model, backend_route_ref, protocol, priority)
		VALUES ($1, $2, $3, $4, $5, $6, 'anthropic', 9)`, ids.New(ids.ModelRouteMember), w.tenantB, b.groupOwn, a.cpaSame, cpaModel, groupRef)
	refused(`INSERT INTO model_gateway_managed_refs (id, tenant_id, provider_id, kind, seq, origin, status, operation_id)
		VALUES ($1, $2, $3, 'backend_token', 1, 'issued', 'creating', $4)`, ids.New(ids.ModelGatewayManagedRef), w.tenantB, b.cpaSame, opA)

	// 3. the data plane's resolvers under tenant B treat tenant A's IDs as unknown
	if _, err := creds.ModelCredential(ctx, w.tenantB, a.cpaSame, ""); !errors.Is(err, gateway.ErrCredentialDenied) {
		t.Fatalf("tenant A's inference Token under tenant B: %v", err)
	}
	if _, err := creds.ModelCredential(ctx, w.tenantB, a.native, a.nativeAcct); !errors.Is(err, gateway.ErrCredentialDenied) {
		t.Fatalf("tenant A's account under tenant B: %v", err)
	}
	if _, err := creds.ModelCredential(ctx, w.tenantB, b.native, a.nativeAcct); !errors.Is(err, gateway.ErrCredentialDenied) {
		t.Fatalf("tenant A's account through tenant B's connection: %v", err)
	}
	if _, err := creds.ModelManagementCredential(ctx, w.tenantB, a.cpaSame); !errors.Is(err, gateway.ErrManagementNotConfigured) {
		t.Fatalf("tenant A's management key under tenant B: %v", err)
	}
	if _, err := creds.ModelConnectionProbe(ctx, w.tenantB, a.cpaSame); !errors.Is(err, gateway.ErrModelConnectionNotFound) {
		t.Fatalf("tenant A's connection under tenant B: %v", err)
	}
	if _, err := creds.KeyRotationState(ctx, w.tenantB, a.cpaSame); !errors.Is(err, gateway.ErrRotationConflict) {
		t.Fatalf("tenant A's rotation state under tenant B: %v", err)
	}
	// tenant B's connection with the same Token, host and scope ref has no managed refs of its own
	st, err := creds.KeyRotationState(ctx, w.tenantB, b.cpaSame)
	if err != nil || len(st.Refs) != 0 {
		t.Fatalf("tenant B's rotation state %+v: %v", st, err)
	}
	if _, err := creds.CreateManagedRef(ctx, w.tenantB, b.cpaSame, opA, gateway.ManagedRef{Origin: domain.ManagedRefAdopted, Status: domain.ManagedRefCreating}); err == nil {
		t.Fatal("tenant B registered a managed ref under tenant A's operation")
	}
	if _, err := creds.CreateManagedRef(ctx, w.tenantB, a.cpaSame, opA, gateway.ManagedRef{Origin: domain.ManagedRefAdopted, Status: domain.ManagedRefCreating}); err == nil {
		t.Fatal("tenant B registered a managed ref on tenant A's connection")
	}
	hijack := refA
	hijack.Status = domain.ManagedRefRevoked
	if err := creds.UpdateManagedRef(ctx, w.tenantB, hijack); err != nil {
		t.Fatal(err)
	}
	st, err = creds.KeyRotationState(ctx, w.tenantA, a.cpaSame)
	if err != nil || len(st.Refs) != 1 || st.Refs[0].ID != refA.ID || st.Refs[0].Status != domain.ManagedRefActive || st.Refs[0].KeyHash != keyHash {
		t.Fatalf("tenant A's managed ref changed: %+v %v", st, err)
	}
	// the same slug resolves to the caller tenant's connections only
	for _, x := range []isoTenant{a, b} {
		rt, err := creds.ResolveModelRoute(ctx, gateway.Upstream{TenantID: x.id, ProjectID: x.project}, "iso-same")
		if err != nil || rt.RouteGroupID != x.groupSame || len(rt.Members) != 2 {
			t.Fatalf("route of %s: %+v %v", x.id, rt, err)
		}
		for _, m := range rt.Members {
			if !slices.Contains(x.providers(), m.ProviderID) {
				t.Fatalf("tenant %s routes to %s", x.id, m.ProviderID)
			}
		}
	}
	if _, err := creds.ResolveContinuationRoute(ctx, gateway.Upstream{TenantID: w.tenantB, ProjectID: w.pB}, "iso-resp", gateway.ContinuationBinding{
		RouteGroupID: a.groupResp, RevisionID: a.revResp, ProviderID: a.resp, AccountID: a.respAcct,
	}); !errors.Is(err, gateway.ErrContinuationRevoked) {
		t.Fatalf("tenant A's binding under tenant B: %v", err)
	}

	// 4. the data plane through the virtual-key entry (one Gateway, both tenants)
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	var logs syncBuffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	gcfg := &config.Gateway{
		Tunnel:  config.Tunnel{ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: vkMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour, PublicURL: vkPublicURL,
		},
	}
	proxy, err := app.NewCredentialProxy(gcfg, db, ca, clock.Real{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	entryHandler, err := app.NewModelKeyEntry(gcfg.ModelGateway, proxy, db, clock.Real{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	entry := httptest.NewServer(entryHandler)
	defer entry.Close()
	calls := 0
	call := func(x isoTenant, path, body, contains string) string {
		t.Helper()
		calls++
		req, _ := http.NewRequest(http.MethodPost, entry.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+x.vkToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), contains) {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, raw)
		}
		return string(raw)
	}
	// every call has its own prompt: no session affinity carries one call's choice to the next
	messages := func(slug string) string {
		return `{"model":"` + slug + `","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"SECRET_PROMPT ` +
			ids.New(ids.ModelRequest) + `"}]}`
	}
	cpaKeys := func(from int) []string {
		var out []string
		for _, r := range cpa.Requests()[from:] {
			out = append(out, strings.TrimPrefix(r.Authorization, "Bearer "))
		}
		return out
	}
	natives := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(nativeSeen)
	}
	// 4a. the same slug on the same backend host: each tenant's virtual key reaches its own connection's Token
	call(b, "/m/anthropic/v1/messages", messages("iso-own"), "message_stop")
	call(a, "/m/anthropic/v1/messages", messages("iso-own"), "message_stop")
	if got := cpaKeys(0); !slices.Equal(got, []string{ownKeyB, ownKeyA}) {
		t.Fatalf("CLIProxyAPI saw keys %v", got)
	}
	// 4b. the same external Token in both tenants: tenant A's 403 rests tenant A's connection only
	seen := len(cpa.Requests())
	call(a, "/m/anthropic/v1/messages", messages("iso-same"), "message_stop")
	call(b, "/m/anthropic/v1/messages", messages("iso-same"), "message_stop")
	cpa.Fail(cpaModel, cliproxyapitest.Failure{Status: http.StatusForbidden, Body: `{"error":"SECRET_FORBIDDEN"}`})
	call(a, "/m/anthropic/v1/messages", messages("iso-same"), "message_stop") // 403, then tenant A's own account
	cpa.Recover()
	call(b, "/m/anthropic/v1/messages", messages("iso-same"), "message_stop") // tenant B's connection is not resting
	call(a, "/m/anthropic/v1/messages", messages("iso-same"), "message_stop") // tenant A's connection is: its own account first
	if got := cpaKeys(seen); !slices.Equal(got, []string{sharedKey, sharedKey, sharedKey, sharedKey}) {
		t.Fatalf("CLIProxyAPI saw %v", got)
	}
	if got := natives(); !slices.Equal(got, []string{"sk-ant-ISO-SECRET-NATIVE-A", "sk-ant-ISO-SECRET-NATIVE-A"}) {
		t.Fatalf("native upstream saw %v", got)
	}
	// 4c. the upstream returns the same response ID to both tenants: one binding per tenant, each continued on its own account
	const stored = `{"model":"iso-resp","input":"SECRET_PROMPT"}`
	const next = `{"model":"iso-resp","previous_response_id":"` + responseID + `","input":"SECRET_PROMPT again"}`
	call(a, "/m/responses/v1/responses", stored, responseID)
	call(b, "/m/responses/v1/responses", stored, responseID)
	call(b, "/m/responses/v1/responses", next, responseID)
	call(a, "/m/responses/v1/responses", next, responseID)
	mu.Lock()
	gotResp := slices.Clone(respSeen)
	mu.Unlock()
	wantResp := []string{
		"sk-ISO-SECRET-RESP-A|", "sk-ISO-SECRET-RESP-B|", "sk-ISO-SECRET-RESP-B|" + responseID, "sk-ISO-SECRET-RESP-A|" + responseID,
	}
	if want := wantResp; !slices.Equal(gotResp, want) {
		t.Fatalf("OpenAI upstream saw %v, want %v", gotResp, want)
	}
	var bindings []string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT concat_ws('|', tenant_id, provider_id, account_id, virtual_key_id) FROM model_continuation_bindings
			WHERE response_hash = $1 ORDER BY tenant_id = $2 DESC`, domain.ContinuationHash(responseID), w.tenantA)
		if err != nil {
			return err
		}
		bindings, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// the continuations' replies carry the same ID again: already bound in each tenant, not rebound across
	if want := []string{w.tenantA + "|" + a.resp + "|" + a.respAcct + "|" + a.vkID, w.tenantB + "|" + b.resp + "|" + b.respAcct + "|" + b.vkID}; !slices.Equal(bindings, want) {
		t.Fatalf("bindings %v, want %v", bindings, want)
	}

	// 4d. attempts and ledger events belong to the caller's tenant only
	type attribution struct{ attempts, events map[string]string }
	var attr attribution
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		read := func(sql string) (map[string]string, error) {
			rows, err := tx.Query(ctx, sql, w.tenantA, w.tenantB)
			if err != nil {
				return nil, err
			}
			out := map[string]string{}
			for rows.Next() {
				var tenant, provider, key string
				if err := rows.Scan(&tenant, &provider, &key); err != nil {
					return nil, err
				}
				out[tenant+"|"+provider+"|"+key] = "x"
			}
			return out, rows.Err()
		}
		var err error
		if attr.attempts, err = read(`SELECT tenant_id, provider_id, coalesce(virtual_key_id, '') FROM llm_attempts
			WHERE tenant_id IN ($1, $2) AND caller_kind = 'virtual_key'`); err != nil {
			return err
		}
		attr.events, err = read(`SELECT tenant_id, coalesce(provider_id, ''), coalesce(virtual_key_id, '') FROM llm_usage_events
			WHERE tenant_id IN ($1, $2) AND caller_kind = 'virtual_key'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for name, rows := range map[string]map[string]string{"attempts": attr.attempts, "events": attr.events} {
		if len(rows) == 0 {
			t.Fatalf("no %s", name)
		}
		for row := range rows {
			parts := strings.Split(row, "|")
			owner := map[string]isoTenant{w.tenantA: a, w.tenantB: b}[parts[0]]
			if !slices.Contains(owner.providers(), parts[1]) || parts[2] != owner.vkID {
				t.Fatalf("%s row %s is attributed across tenants", name, row)
			}
		}
	}
	var leaked int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM llm_attempts WHERE provider_id = ANY($1))
			+ (SELECT count(*) FROM llm_usage_events WHERE provider_id = ANY($1))
			+ (SELECT count(*) FROM model_continuation_bindings WHERE provider_id = ANY($1))
			+ (SELECT count(*) FROM model_gateway_managed_refs)`, a.providers()).Scan(&leaked)
	}); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("tenant B reads %d rows of tenant A's connections", leaked)
	}
	for _, s := range []string{sharedKey, ownKeyA, ownKeyB, cpaMgmt, "SECRET_", responseID} {
		if strings.Contains(logs.String(), s) {
			t.Fatalf("%q leaked into the Gateway logs", s)
		}
	}
	if calls != 11 {
		t.Fatalf("%d calls", calls)
	}
}
