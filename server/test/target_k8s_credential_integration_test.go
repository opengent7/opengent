//go:build integration

package test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	authorizationv1 "k8s.io/api/authorization/v1"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestTargetK8sCredential 覆盖 K8s API 直连凭据（M2 B1，需求文档 §8.3.1 模式 B）：只有 API 直连的 kubernetes 目标能填写，
// 不能生成注册令牌；凭据加密保存、只返回地址与末 4 位；校验逐项列出缺少的权限，补齐后重新校验通过；成员 403、其他租户
// 404；生产模式拒绝跳过 TLS 校验；RLS。
func TestTargetK8sCredential(t *testing.T) {
	const token = "eyJhbGciOiJSUzI1NiJ9.secret-service-account-token-Wq7Z"
	var allowAll atomic.Bool
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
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
			review.Status.Allowed = allowAll.Load() || !(a.Resource == "daemonsets" && a.Verb == "create")
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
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

	c, _ := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Mode = config.ModeProduction
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	// 接入方式：api 只适用于 kubernetes；API 直连的目标不生成注册令牌；agent 目标不能填写凭据。
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{"name": "d", "type": "docker", "access_mode": "api"}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "k8s-api", "type": "kubernetes", "access_mode": "api"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	if r.str("access_mode") != "api" {
		t.Fatalf("target: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
	agent := c.do(http.MethodPost, "/targets", map[string]any{"name": "k8s-agent", "type": "kubernetes"}, bearer(w.adminA), h).str("id")
	cred := map[string]any{"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": token}
	expect(t, c.do(http.MethodPut, "/targets/"+agent+"/k8s-credential", cred, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodGet, "/targets/"+target+"/k8s-credential", nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	// 权限：成员 403，其他租户 404。
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/k8s-credential", cred, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/k8s-credential", cred, bearer(w.adminA), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	// 生产模式拒绝跳过 TLS 校验；kubeconfig 的 exec 插件被拒绝。
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": api.URL, "token": token, "insecure_skip_tls_verify": true,
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 保存并校验：缺少的权限逐项列出；响应与存储中都没有 Token。
	r = c.do(http.MethodPut, "/targets/"+target+"/k8s-credential", cred, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	check := r.body["check"].(map[string]any)
	if r.str("token_last4") != "Wq7Z" || r.str("api_server") != api.URL || check["ok"] != false || check["version"] != "v1.31.2" {
		t.Fatalf("credential: %v", r.body)
	}
	if missing, _ := check["missing"].([]any); len(missing) != 1 || missing[0] != "create daemonsets.apps in opengent-system" {
		t.Fatalf("missing: %v", check)
	}
	raw, _ := json.Marshal(r.body)
	if strings.Contains(string(raw), "secret-service-account-token") {
		t.Fatal("the response must not contain the token")
	}
	var enc []byte
	if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT credential_enc FROM target_k8s_credentials WHERE target_id = $1`, target).Scan(&enc)
	}); err != nil {
		t.Fatal(err)
	}
	if len(enc) == 0 || strings.Contains(string(enc), "secret-service-account-token") {
		t.Fatal("the credential must be stored encrypted")
	}

	// 管理员补齐权限后重新校验通过。
	allowAll.Store(true)
	r = c.do(http.MethodPost, "/targets/"+target+"/k8s-credential:verify", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if check := r.body["check"].(map[string]any); check["ok"] != true || len(check["missing"].([]any)) != 0 {
		t.Fatalf("verify: %v", r.body)
	}
	if g := c.do(http.MethodGet, "/targets/"+target+"/k8s-credential", nil, bearer(w.adminA), h); g.body["check"].(map[string]any)["ok"] != true {
		t.Fatalf("get: %v", g.body)
	}

	// RBAC 清单。
	m := c.do(http.MethodGet, "/targets/"+target+"/k8s-rbac", nil, bearer(w.adminA), h)
	expect(t, m, http.StatusOK, "")
	if !strings.Contains(m.str("manifest"), "kind: ClusterRole") || !strings.Contains(m.str("manifest"), "opengent-platform") {
		t.Fatalf("manifest: %v", m.body)
	}
	for _, a := range []string{"setTargetK8sCredential", "verifyTargetK8sCredential"} {
		if auditCount(t, a, target, "success") < 1 {
			t.Fatalf("%s must be audited", a)
		}
	}

	// RLS：其他租户与无作用域读不到凭据。
	count := func(scope store.Scope) int {
		var n int
		if err := db.WithScopeTx(context.Background(), scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(context.Background(), `SELECT count(*) FROM target_k8s_credentials WHERE target_id = $1`, target).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if own, other, none := count(store.Scope{TenantID: w.tenantA}), count(store.Scope{TenantID: w.tenantB}), count(store.Scope{}); own != 1 || other != 0 || none != 0 {
		t.Fatalf("visible credentials: own %d, other tenant %d, no scope %d", own, other, none)
	}
}

// TestTargetK8sCredentialWarnings 覆盖凭据告警（待确认第 86 项）：缺少隧道组件 og-registry 权限时凭据仍健康，
// check.warnings 列出 custom_image_pull_secret，message 按 Accept-Language 本地化、原文在 detail；告警变化写审计；
// 通知租户管理员只在平台开启构建服务时进行；成员 403、其他租户 404。
func TestTargetK8sCredentialWarnings(t *testing.T) {
	const token = "eyJhbGciOiJSUzI1NiJ9.warning-test-service-account-token"
	var tunnelSecret atomic.Bool
	tunnelSecret.Store(true)
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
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
			review.Status.Allowed = true
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
			var review authorizationv1.SubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			review.Status.Allowed = tunnelSecret.Load()
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/storageclasses"):
			_, _ = io.WriteString(w, `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[]}`)
		case strings.HasSuffix(r.URL.Path, "/runtimeclasses"):
			_, _ = io.WriteString(w, `{"kind":"RuntimeClassList","apiVersion":"node.k8s.io/v1","items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}))

	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	lang := func(l string) opt { return func(r *http.Request) { r.Header.Set("Accept-Language", l) } }
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "k8s-warn", "type": "kubernetes", "access_mode": "api"}, bearer(w.adminA), h).str("id")
	cred := map[string]any{"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": token}
	r := c.do(http.MethodPut, "/targets/"+target+"/k8s-credential", cred, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if check := r.body["check"].(map[string]any); check["ok"] != true || len(check["warnings"].([]any)) != 0 {
		t.Fatalf("healthy credential without warnings: %v", check)
	}

	// 定期校验（直接调用，与 K8sAPIRunner 相同的入口）。
	recheck := func() {
		t.Helper()
		var rows []sqlc.ListK8sAPITargetsRow
		if err := db.WithScope(context.Background(), store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListK8sAPITargets(context.Background())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ID != target {
				continue
			}
			p, err := k8s.Parse(k8s.Credential{Kind: k8s.CredentialToken, APIServer: api.URL, CAPEM: caPEM, Token: token}, false)
			if err != nil {
				t.Fatal(err)
			}
			healthy, err := built.Targets.RecheckK8sCredential(context.Background(), row, p)
			if err != nil || !healthy {
				t.Fatalf("recheck: healthy %v, %v", healthy, err)
			}
			return
		}
		t.Fatal("target not listed for recheck")
	}
	const notice = "k8s.custom.image.permission.missing"
	notified := func() int {
		n := 0
		for _, typ := range notificationTypes(t, c, w.adminA) {
			if typ == notice {
				n++
			}
		}
		return n
	}

	// 构建服务关闭（测试默认）：告警出现时写审计，但不通知。
	warningsAudit := auditCount(t, "k8sCredentialWarningsChanged", target, "success")
	tunnelSecret.Store(false)
	recheck()
	if got := auditCount(t, "k8sCredentialWarningsChanged", target, "success"); got != warningsAudit+1 {
		t.Fatalf("warning change audits = %d, want %d", got, warningsAudit+1)
	}
	if n := notified(); n != 0 {
		t.Fatalf("notifications without the build service = %d, want 0", n)
	}
	// 告警消除后，开启构建服务再出现：通知一次（每次出现一次）。
	tunnelSecret.Store(true)
	recheck()
	built.Targets.SetCustomImagesEnabled(true)
	tunnelSecret.Store(false)
	recheck()
	if n := notified(); n != 1 {
		t.Fatalf("notifications with the build service = %d, want 1", n)
	}
	recheck()
	if n := notified(); n != 1 {
		t.Fatalf("a persisting warning must not notify again: %d", n)
	}

	// 接口：告警按 Accept-Language 本地化，凭据仍健康。
	for _, tc := range []struct{ lang, want string }{{"en-US", "re-apply it"}, {"zh-CN", "重新获取并执行"}} {
		g := c.do(http.MethodGet, "/targets/"+target+"/k8s-credential", nil, bearer(w.adminA), h, lang(tc.lang))
		expect(t, g, http.StatusOK, "")
		check := g.body["check"].(map[string]any)
		ws := check["warnings"].([]any)
		if check["ok"] != true || len(ws) != 1 {
			t.Fatalf("%s: %v", tc.lang, check)
		}
		wn := ws[0].(map[string]any)
		if wn["code"] != "custom_image_pull_secret" || !strings.Contains(wn["message"].(string), tc.want) ||
			!strings.Contains(wn["detail"].(string), "og-registry") {
			t.Fatalf("%s: warning %v", tc.lang, wn)
		}
	}
	v := c.do(http.MethodPost, "/targets/"+target+"/k8s-credential:verify", nil, bearer(w.adminA), h, lang("en-US"))
	expect(t, v, http.StatusOK, "")
	if ws := v.body["check"].(map[string]any)["warnings"].([]any); len(ws) != 1 {
		t.Fatalf("verify warnings: %v", v.body)
	}
	if g := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h); g.str("status") == "not_ready" {
		t.Fatalf("a warning must not make the target not ready: %v", g.body)
	}
	// 权限：成员 403，其他租户 404。
	expect(t, c.do(http.MethodGet, "/targets/"+target+"/k8s-credential", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/targets/"+target+"/k8s-credential", nil, bearer(w.adminA), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/targets/"+target+"/k8s-credential", nil, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	// 第 88 项：构建服务由关闭变为开启时，对已存在的告警补发一次通知。默认不补发；平台设置开启后补发一次，同一状态重复启动
	// 不再补发。
	preserveImageBuildSettings(t)
	record := func(on bool) int {
		t.Helper()
		n, err := built.Targets.RecordImageBuildService(context.Background(), on)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	record(false)
	if n := record(true); n != 0 || notified() != 1 {
		t.Fatalf("default must not notify existing warnings: %d, notifications %d", n, notified())
	}
	record(false)
	expect(t, setImageBuildSwitches(t, c, w.super, map[string]any{"notify_existing_k8s_warnings": true}), http.StatusOK, "")
	if n := record(true); n < 1 || notified() != 2 || auditCount(t, "notifyExistingK8sCredentialWarning", target, "success") != 1 {
		t.Fatalf("existing warning not notified once: %d, notifications %d", n, notified())
	}
	if n := record(true); n != 0 || notified() != 2 {
		t.Fatalf("an unchanged build service state must not notify again: %d", n)
	}

	// 补齐权限后重新校验：告警消失。
	tunnelSecret.Store(true)
	v = c.do(http.MethodPost, "/targets/"+target+"/k8s-credential:verify", nil, bearer(w.adminA), h)
	if ws := v.body["check"].(map[string]any)["warnings"].([]any); len(ws) != 0 {
		t.Fatalf("warnings after the fix: %v", v.body)
	}
}
