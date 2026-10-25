//go:build integration

package test

import (
	"context"
	"encoding/pem"
	"errors"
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
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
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
	// custom_image_pull_secret 告警只在平台开启构建服务时通知（第 86 项）；此处不需要真实的构建服务。
	lp.built.Targets.SetCustomImagesEnabled(true)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "api-direct", "type": "kubernetes", "access_mode": "api"}, bearer(w.adminA), h).str("id")

	// 平台账号的凭据：校验全部通过。
	platformToken := saToken("opengent-platform")
	r := c.do(http.MethodPut, "/targets/"+target+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": adminCfg.Host, "ca_pem": caPEM, "token": platformToken,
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
	tunnelToken := saToken(k8s.TunnelServiceAccount)
	go func() {
		_ = app.RunOperatorWithConfig(tunCtx, restricted(tunnelToken), config.OperatorEntrypoint{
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
	// 与生产相同的组装：控制面以平台账号写入引导 Secret，隧道组件（受限账号，不能写入它）只写 AgentInstance。
	harness := &k8sHarness{
		p:    &k8s.APIBootstrap{NodeProvider: node.New(lp.hub), Client: lp.built.Targets.K8sAPIClient},
		kube: admin, kubeContext: kubeContext, cert: cert, image: image,
		tenantID: w.tenantA, projectID: w.p1, nodeID: nodeID, targetID: target,
		caPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: lp.built.CA.Certificate().Raw})),
	}
	providertest.Run(t, harness)
	testBootstrapOnlyInSecret(t, harness, adminCfg)
	testAPIModeCustomImage(t, harness, admin, restricted(tunnelToken), goarchOfDocker(t, cli))
	testAPIModeOutdatedManifest(t, admin, restricted, platformToken, tunnelToken, c, w, h, target)
	if out, err := exec.Command("kubectl", "--context", kubeContext, "apply", "-f", manifest).CombinedOutput(); err != nil { //nolint:gosec // test-owned file
		t.Fatalf("re-apply the manifest: %v\n%s", err, out)
	}
	eventually(t, "the custom image warning clears after re-applying the manifest", func() bool {
		res := k8s.Check(ctx, restricted(platformToken), time.Now())
		return res.OK() && len(res.Warnings) == 0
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

// testAPIModeCustomImage：模式 B 中使用平台仓库镜像的实例（自定义镜像 CI2 / CI5）——隧道组件以受限账号写入实例命名空间的
// og-registry Secret（只能按名字 apply，不能读取或创建其他 Secret），Pod 以它拉取，并按镜像架构设置 kubernetes.io/arch 选择器。
// 仓库地址与镜像不同：kubelet 对镜像所在仓库匿名拉取，这里只验证 Secret 的写入与引用。
func testAPIModeCustomImage(t *testing.T, h *k8sHarness, admin kubernetes.Interface, tunnelCfg *rest.Config, arch string) {
	t.Helper()
	ctx := context.Background()
	req := h.NewInstance(t)
	req.AttemptID, req.Arch = "op_registry.1", arch
	req.RegistryAuth = &provider.RegistryAuth{Server: "registry.opengent.test", Username: "robot-api-mode", Password: "robot-secret"}
	t.Cleanup(func() {
		_ = h.p.Delete(context.Background(), provider.DeleteRequest{AttemptID: "op_registry.9", Instance: req.Instance})
	})
	if err := h.p.Ensure(ctx, req); err != nil {
		t.Fatal(err)
	}
	waitObserved(t, h, req.Instance, "running with the pull secret", func(o providertest.Observation) bool { return o.Running })
	ns, name := h.names(req.Instance)
	sec, err := admin.CoreV1().Secrets(ns).Get(ctx, k8s.RegistrySecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sec.Type != corev1.SecretTypeDockerConfigJson || !strings.Contains(string(sec.Data[corev1.DockerConfigJsonKey]), "robot-api-mode") {
		t.Fatalf("pull secret: type %s", sec.Type)
	}
	sts, err := admin.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod := sts.Spec.Template.Spec
	if pod.NodeSelector[k8s.LabelArch] != arch || len(pod.ImagePullSecrets) != 1 || pod.ImagePullSecrets[0].Name != k8s.RegistrySecretName {
		t.Fatalf("pod template: nodeSelector %v, imagePullSecrets %v", pod.NodeSelector, pod.ImagePullSecrets)
	}
	// 隧道账号只能写这一个名字：读取它、创建其他 Secret 都被拒绝。
	tunnel := kubernetes.NewForConfigOrDie(tunnelCfg)
	if _, err := tunnel.CoreV1().Secrets(ns).Get(ctx, k8s.RegistrySecretName, metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("the tunnel account read the pull secret: %v", err)
	}
	other := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "not-og-registry", Namespace: ns}}
	if _, err := tunnel.CoreV1().Secrets(ns).Create(ctx, other, metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("the tunnel account created another secret: %v", err)
	}
	if err := h.p.Delete(ctx, provider.DeleteRequest{AttemptID: "op_registry.2", Instance: req.Instance}); err != nil {
		t.Fatal(err)
	}
	waitObserved(t, h, req.Instance, "deleted", func(o providertest.Observation) bool { return !o.Exists })
}

// testAPIModeOutdatedManifest：RBAC 清单早于 og-registry 权限的集群（去掉隧道组件的 og-registry 规则与平台的
// SubjectAccessReview 权限）：凭据仍然健康、目标保持 Ready，只给出告警并通知租户管理员；写入拉取 Secret 以可判定的错误失败。
func testAPIModeOutdatedManifest(t *testing.T, admin kubernetes.Interface, restricted func(string) *rest.Config, platformToken, tunnelToken string,
	c *client, w world, h opt, target string,
) {
	t.Helper()
	ctx := context.Background()
	strip := func(name string, drop func(rbacv1.PolicyRule) bool) {
		t.Helper()
		role, err := admin.RbacV1().ClusterRoles().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		role.Rules = slices.DeleteFunc(role.Rules, drop)
		if _, err := admin.RbacV1().ClusterRoles().Update(ctx, role, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	strip(k8s.TunnelServiceAccount, func(r rbacv1.PolicyRule) bool { return slices.Contains(r.Resources, "secrets") })
	strip("opengent-platform", func(r rbacv1.PolicyRule) bool { return slices.Contains(r.Resources, "subjectaccessreviews") })

	eventually(t, "a non-fatal warning for custom images", func() bool {
		res := k8s.Check(ctx, restricted(platformToken), time.Now())
		return res.OK() && slices.Equal(res.WarningCodes(), []string{k8s.WarningCustomImagePullSecret})
	})
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	tc, err := ctrlclient.New(restricted(tunnelToken), ctrlclient.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	spec := k8s.EnsureSpec{
		AttemptID: "op_outdated.1", InstanceID: ids.New(ids.Instance), TenantID: w.tenantA, ProjectID: w.p1, Image: "registry.opengent.test/x@sha256:" + strings.Repeat("0", 64),
		Resources: v1alpha1.InstanceResources{CPUMillis: 100, MemoryBytes: 64 << 20, DiskBytes: 1 << 30},
		Registry:  &k8s.RegistryCredential{Server: "registry.opengent.test", Username: "robot", Password: "pw"},
	}
	eventually(t, "the tunnel account is denied the pull secret", func() bool {
		_, err := k8s.NewCluster(tc).Ensure(ctx, spec)
		return errors.Is(err, k8s.ErrRegistrySecretForbidden)
	})
	if _, err := k8s.NewCluster(tc).Find(ctx, spec.InstanceID); !errors.Is(err, k8s.ErrNotFound) {
		t.Fatalf("an agent instance was written without its pull secret: %v", err)
	}
	// 定期校验（3 秒）记录告警并通知租户管理员；目标保持 Ready。
	eventually(t, "tenant admins are told to re-apply the manifest", func() bool {
		return slices.Contains(notificationTypes(t, c, w.adminA), "k8s.custom.image.permission.missing")
	})
	if got := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).str("status"); got != "ready" {
		t.Fatalf("target status = %q: a missing custom image permission must not make the cluster not ready", got)
	}
	// 凭据接口返回告警（机器详情的凭据卡片显示）。
	check := c.do(http.MethodGet, "/targets/"+target+"/k8s-credential", nil, bearer(w.adminA), h).body["check"].(map[string]any)
	if ws, _ := check["warnings"].([]any); check["ok"] != true || len(ws) != 1 || ws[0].(map[string]any)["code"] != k8s.WarningCustomImagePullSecret {
		t.Fatalf("credential check: %v", check)
	}
}

func waitObserved(t *testing.T, h *k8sHarness, inst provider.Instance, what string, ok func(providertest.Observation) bool) {
	t.Helper()
	deadline := time.Now().Add(h.Timeout())
	for time.Now().Before(deadline) {
		o, err := h.Observe(context.Background(), inst)
		if err == nil && ok(o) {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for instance %s to be %s", inst.ID, what)
}
