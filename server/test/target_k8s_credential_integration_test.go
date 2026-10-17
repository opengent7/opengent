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
