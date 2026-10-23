//go:build integration

package test

import (
	"context"
	"encoding/pem"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// TestKubernetesAPIMode 覆盖 K8s API 直连（模式 B，M2 B2）：管理员执行平台给出的 RBAC 清单后，平台以受限的平台账号校验
// 凭据、部署集群内组件并在控制面调和实例；隧道组件（Operator 以隧道模式运行，使用受限的隧道账号）注册为集群节点、写入
// 期望状态并回报结果。整个一致性测试经它通过，证明两个受限账号的权限足够、调和确实发生在控制面。
func TestKubernetesAPIMode(t *testing.T) {
	kubeContext := os.Getenv("OPENGENT_TEST_KUBECONTEXT")
	if kubeContext == "" {
		t.Skip("set OPENGENT_TEST_KUBECONTEXT to a disposable cluster context")
	}
	ctx := context.Background()
	adminCfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	admin := kubernetes.NewForConfigOrDie(adminCfg)

	// 管理员执行 RBAC 清单（含 CRD 与组件账号）。
	manifest := filepath.Join(t.TempDir(), "rbac.yaml")
	if err := os.WriteFile(manifest, []byte(k8s.RBACManifest()), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("kubectl", "--context", kubeContext, "apply", "-f", manifest).CombinedOutput(); err != nil { //nolint:gosec // test-owned file
		t.Fatalf("apply rbac manifest: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		_, _ = exec.Command("kubectl", "--context", kubeContext, "delete", "--ignore-not-found", "--wait=false", //nolint:gosec // test-owned names
			"clusterrolebinding/opengent-platform", "clusterrole/opengent-platform",
			"clusterrolebinding/"+k8s.TunnelServiceAccount, "clusterrole/"+k8s.TunnelServiceAccount, "namespace/"+k8s.SystemNamespace,
			"namespace/"+k8s.BuildNamespace).CombinedOutput()
	})
	saToken := func(sa string) string {
		t.Helper()
		var tok *authenticationv1.TokenRequest
		eventually(t, "service account "+sa, func() bool {
			var err error
			tok, err = admin.CoreV1().ServiceAccounts(k8s.SystemNamespace).CreateToken(ctx, sa, &authenticationv1.TokenRequest{
				Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: ptrInt64(3600)},
			}, metav1.CreateOptions{})
			return err == nil
		})
		return tok.Status.Token
	}
	caPEM := string(adminCfg.CAData)
	if caPEM == "" && adminCfg.CAFile != "" {
		raw, _ := os.ReadFile(adminCfg.CAFile)
		caPEM = string(raw)
	}
	restricted := func(token string) *rest.Config {
		return &rest.Config{Host: adminCfg.Host, BearerToken: token, TLSClientConfig: rest.TLSClientConfig{CAData: []byte(caPEM)}}
	}

	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	buildRuntimeTestImage(t, cli, goarchOfDocker(t, cli))
	image := pushToLocalRegistry(t, runtimeTestImage)

	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "api-direct", "type": "kubernetes", "access_mode": "api"}, bearer(w.adminA), h).str("id")

	// 平台账号的凭据：校验全部通过。
	r := c.do(http.MethodPut, "/targets/"+target+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": adminCfg.Host, "ca_pem": caPEM, "token": saToken("opengent-platform"),
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if check := r.body["check"].(map[string]any); check["ok"] != true {
		t.Fatalf("credential check: %v", check)
	}
	instNS, _ := k8s.NamespaceName(w.tenantA, w.p1)
	t.Cleanup(func() { _ = admin.CoreV1().Namespaces().Delete(context.Background(), instNS, metav1.DeleteOptions{}) })
	allowRuntimeAgentIngress(t, admin, w.tenantA, w.p1)

	// 控制面同步：部署集群内组件（平台账号）、签发注册令牌、开始调和。
	runCtx, stopRunner := context.WithCancel(ctx)
	runnerDone := make(chan struct{})
	lp.built.K8sAPI.SetIntervals(3*time.Second, 3*time.Second)
	go func() { lp.built.K8sAPI.Run(runCtx); close(runnerDone) }()
	t.Cleanup(func() { stopRunner(); <-runnerDone })
	var token string
	eventually(t, "components deployed", func() bool {
		if _, err := admin.AppsV1().Deployments(k8s.SystemNamespace).Get(ctx, k8s.TunnelDeployment, metav1.GetOptions{}); err != nil {
			return false
		}
		if _, err := admin.AppsV1().DaemonSets(k8s.SystemNamespace).Get(ctx, k8s.EgressProxyApp, metav1.GetOptions{}); err != nil {
			return false
		}
		sec, err := admin.CoreV1().Secrets(k8s.SystemNamespace).Get(ctx, k8s.TunnelRegistration, metav1.GetOptions{})
		if err != nil {
			return false
		}
		token = string(sec.Data["token"])
		return strings.HasPrefix(token, "ogn_")
	})
	// 集群里部署的隧道组件拉不到开发版镜像；测试在进程中以隧道账号运行同一个组件（集群外）。
	if err := admin.AppsV1().Deployments(k8s.SystemNamespace).Delete(ctx, k8s.TunnelDeployment, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	tunCtx, stopTunnel := context.WithCancel(ctx)
	tunDone := make(chan struct{})
	go func() {
		_ = app.RunOperatorWithConfig(tunCtx, restricted(saToken(k8s.TunnelServiceAccount)), config.OperatorEntrypoint{
			Namespace: k8s.SystemNamespace, IdentitySecret: k8s.TunnelIdentity, EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr,
			ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()), TokenFile: tokenFile,
			ClusterName: "api-direct", HealthAddr: "0", MetricsAddr: "0", LeaderElection: true, TunnelOnly: true,
		}, discard)
		close(tunDone)
	}()
	t.Cleanup(func() { stopTunnel(); <-tunDone })
	var nodeID string
	eventually(t, "tunnel component connected", func() bool {
		items, _ := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		if len(items) == 1 {
			nodeID, _ = items[0].(map[string]any)["id"].(string)
		}
		return nodeID != "" && lp.hub.Connected(nodeID)
	})
	if c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).str("status") != "ready" {
		t.Fatal("the target must be ready once the tunnel component is connected")
	}

	cert, err := lp.built.CA.IssuePlatformClient("conformance", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	providertest.Run(t, &k8sHarness{
		p: node.New(lp.hub), kube: admin, kubeContext: kubeContext, cert: cert, image: image,
		tenantID: w.tenantA, projectID: w.p1, nodeID: nodeID,
		caPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: lp.built.CA.Certificate().Raw})),
	})

	// 在线轮换（M2 B3）：当前凭据健康时，未通过校验的新凭据不替换。
	r = c.do(http.MethodPut, "/targets/"+target+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": adminCfg.Host, "ca_pem": caPEM, "token": "not-a-valid-token-0000",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if last4 := c.do(http.MethodGet, "/targets/"+target+"/k8s-credential", nil, bearer(w.adminA), h).str("token_last4"); last4 == "0000" {
		t.Fatal("a failing credential replaced the healthy one")
	}

	// 吊销平台账号的权限：定期校验发现后目标 NotReady 并通知租户管理员；隧道组件保持在线。
	if out, err := exec.Command("kubectl", "--context", kubeContext, "delete", "clusterrolebinding/opengent-platform").CombinedOutput(); err != nil { //nolint:gosec // test-owned names
		t.Fatalf("revoke: %v\n%s", err, out)
	}
	eventually(t, "target not ready after revocation", func() bool {
		return c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).str("status") == "not_ready"
	})
	if !slices.Contains(notificationTypes(t, c, w.adminA), "k8s.credential.failed") {
		t.Fatal("tenant admins must be notified when the credential fails")
	}
	if !lp.hub.Connected(nodeID) {
		t.Fatal("the tunnel component must stay connected")
	}
	// 恢复权限：重新 Ready，并通知恢复。
	if out, err := exec.Command("kubectl", "--context", kubeContext, "apply", "-f", manifest).CombinedOutput(); err != nil { //nolint:gosec // test-owned file
		t.Fatalf("restore: %v\n%s", err, out)
	}
	eventually(t, "target ready after restoring permissions", func() bool {
		return c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).str("status") == "ready"
	})
	if !slices.Contains(notificationTypes(t, c, w.adminA), "k8s.credential.recovered") {
		t.Fatal("tenant admins must be notified when the credential recovers")
	}
}

func ptrInt64(v int64) *int64 { return &v }
