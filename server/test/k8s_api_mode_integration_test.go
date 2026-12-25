//go:build integration

package test

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
)

func TestKubernetesAPIMode(t *testing.T) {
	runKubernetesAPIMode(t, true)
}

func runKubernetesAPIMode(t *testing.T, checkCredentialChanges bool) {
	t.Helper()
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

	installKubernetesManifest(t, adminCfg, true)
	quota := &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Name: "in-process-tunnel"},
		Spec:       corev1.ResourceQuotaSpec{Hard: corev1.ResourceList{corev1.ResourcePods: resource.MustParse("0")}},
	}
	if _, err := admin.CoreV1().ResourceQuotas(k8s.SystemNamespace).Create(ctx, quota, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	buildRuntimeTestImage(t, cli, goarchOfDocker(t, cli))
	image := pushToLocalRegistry(t, runtimeTestImage)

	lp := startLifecyclePlatform(t)
	lp.built.Targets.SetCustomImagesEnabled(true)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	target, platformCfg := createKubernetesAPITarget(t, lp, admin, adminCfg)
	tunnelCfg := apiServiceAccount(t, admin, adminCfg, k8s.TunnelServiceAccount)
	assertTunnelPermissions(t, tunnelCfg)
	allowRuntimeAgentIngress(t, admin, w.tenantA, w.p1)

	startKubernetesAPIRunner(t, lp)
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
	startTestOperator(t, lp, tunnelCfg, token, config.OperatorEntrypoint{
		Namespace: k8s.SystemNamespace, IdentitySecret: k8s.TunnelIdentity, ClusterName: "api-direct",
		LeaderElection: true, TunnelOnly: true,
	})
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
	harness := &k8sHarness{
		p:    &k8s.APIBootstrap{NodeProvider: node.New(lp.hub), Client: lp.built.Targets.K8sAPIClient},
		kube: admin, dyn: dynamic.NewForConfigOrDie(adminCfg), kubeContext: kubeContext, cert: cert, image: image,
		tenantID: w.tenantA, projectID: w.p1, nodeID: nodeID, targetID: target,
		caPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: lp.built.CA.Certificate().Raw})),
	}
	providertest.Run(t, harness)
	testBootstrapOnlyInSecret(t, harness, adminCfg)
	if !checkCredentialChanges {
		return
	}
	testAPIModeCustomImage(t, harness, admin, tunnelCfg, goarchOfDocker(t, cli))
	testAPIModeOutdatedManifest(t, admin, platformCfg, tunnelCfg, c, w, h, target)
	eventually(t, "the custom image warning clears after re-applying the manifest", func() bool {
		res := k8s.Check(ctx, platformCfg, time.Now())
		return res.OK() && len(res.Warnings) == 0
	})

	r := c.do(http.MethodPut, "/targets/"+target+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": adminCfg.Host, "ca_pem": string(platformCfg.CAData), "token": "not-a-valid-token-0000",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if last4 := c.do(http.MethodGet, "/targets/"+target+"/k8s-credential", nil, bearer(w.adminA), h).str("token_last4"); last4 == "0000" {
		t.Fatal("a failing credential replaced the healthy one")
	}

	bindings := admin.RbacV1().ClusterRoleBindings()
	binding, err := bindings.Get(ctx, "opengent-platform", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	subjects := binding.Subjects
	binding.Subjects = nil
	binding, err = bindings.Update(ctx, binding, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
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
	binding.Subjects = subjects
	if _, err := bindings.Update(ctx, binding, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "target ready after restoring permissions", func() bool {
		return c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).str("status") == "ready"
	})
	if !slices.Contains(notificationTypes(t, c, w.adminA), "k8s.credential.recovered") {
		t.Fatal("tenant admins must be notified when the credential recovers")
	}
}

func apiServiceAccount(t *testing.T, admin kubernetes.Interface, cfg *rest.Config, name string) *rest.Config {
	t.Helper()
	var tok *authenticationv1.TokenRequest
	eventually(t, "service account "+name, func() bool {
		var err error
		tok, err = admin.CoreV1().ServiceAccounts(k8s.SystemNamespace).CreateToken(t.Context(), name, &authenticationv1.TokenRequest{
			Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: ptrInt64(3600)},
		}, metav1.CreateOptions{})
		return err == nil
	})
	ca := cfg.CAData
	if len(ca) == 0 && cfg.CAFile != "" {
		var err error
		ca, err = os.ReadFile(cfg.CAFile)
		if err != nil {
			t.Fatal(err)
		}
	}
	return &rest.Config{Host: cfg.Host, BearerToken: tok.Status.Token, TLSClientConfig: rest.TLSClientConfig{CAData: ca}}
}

func assertTunnelPermissions(t *testing.T, cfg *rest.Config) {
	t.Helper()
	reviews := kubernetes.NewForConfigOrDie(cfg).AuthorizationV1().SelfSubjectAccessReviews()
	for _, attr := range []authorizationv1.ResourceAttributes{
		{Verb: "get", Resource: "secrets", Name: "opengent-platform-token", Namespace: k8s.SystemNamespace},
		{Verb: "get", Resource: "persistentvolumeclaims"},
		{Verb: "list", Resource: "persistentvolumeclaims"},
		{Verb: "create", Resource: "pods"},
		{Verb: "list", Group: "apps", Resource: "statefulsets"},
		{Verb: "update", Group: "opengent.io", Resource: "agentinstances", Subresource: "status"},
		{Verb: "patch", Group: "opengent.io", Resource: "agentinstances", Subresource: "status"},
	} {
		review, err := reviews.Create(t.Context(), &authorizationv1.SelfSubjectAccessReview{
			Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &attr},
		}, metav1.CreateOptions{})
		if err != nil || review.Status.Allowed || review.Status.EvaluationError != "" {
			t.Fatalf("missing denial for tunnel %s %s/%s: %v", attr.Verb, attr.Resource, attr.Subresource, err)
		}
	}
}

func createKubernetesAPITarget(t *testing.T, lp *lifecyclePlatform, admin kubernetes.Interface, cfg *rest.Config) (string, *rest.Config) {
	t.Helper()
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "api-direct", "type": "kubernetes", "access_mode": "api"}, bearer(w.adminA), h).str("id")
	platformCfg := apiServiceAccount(t, admin, cfg, "opengent-platform")
	eventually(t, "platform RBAC propagated", func() bool {
		return k8s.Check(t.Context(), platformCfg, time.Now()).OK()
	})
	r := c.do(http.MethodPut, "/targets/"+target+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": cfg.Host, "ca_pem": string(platformCfg.CAData), "token": platformCfg.BearerToken,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if check := r.body["check"].(map[string]any); check["ok"] != true {
		t.Fatal("platform credential check failed")
	}
	return target, platformCfg
}

func startKubernetesAPIRunner(t *testing.T, lp *lifecyclePlatform) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	lp.built.K8sAPI.SetIntervals(3*time.Second, 3*time.Second)
	go func() { lp.built.K8sAPI.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func ptrInt64(v int64) *int64 { return &v }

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

func testAPIModeOutdatedManifest(t *testing.T, admin kubernetes.Interface, platformCfg, tunnelCfg *rest.Config,
	c *client, w world, h opt, target string,
) {
	t.Helper()
	ctx := context.Background()
	var originalRoles []*rbacv1.ClusterRole
	strip := func(name string, drop func(rbacv1.PolicyRule) bool) {
		t.Helper()
		role, err := admin.RbacV1().ClusterRoles().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		original := role.DeepCopy()
		originalRoles = append(originalRoles, original)
		role.Rules = slices.DeleteFunc(role.Rules, drop)
		if _, err := admin.RbacV1().ClusterRoles().Update(ctx, role, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	strip(k8s.TunnelServiceAccount, func(r rbacv1.PolicyRule) bool { return slices.Contains(r.Resources, "secrets") })
	strip("opengent-platform", func(r rbacv1.PolicyRule) bool { return slices.Contains(r.Resources, "subjectaccessreviews") })

	eventually(t, "a non-fatal warning for custom images", func() bool {
		res := k8s.Check(ctx, platformCfg, time.Now())
		return res.OK() && slices.Equal(res.WarningCodes(), []string{k8s.WarningCustomImagePullSecret})
	})
	scheme, err := k8s.ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	tc, err := ctrlclient.New(tunnelCfg, ctrlclient.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	spec := k8s.EnsureSpec{
		AttemptID: "op_outdated.1", InstanceID: ids.New(ids.Instance), TenantID: w.tenantA, ProjectID: w.p1, Image: "registry.opengent.test/x@sha256:" + strings.Repeat("0", 64),
		Resources: v1alpha1.InstanceResources{CPUMillis: 100, MemoryBytes: 64 << 20, DiskBytes: 1 << 30},
		Registry:  &k8s.RegistryCredential{Server: "registry.opengent.test", Username: "robot", Password: "pw"},
	}
	eventually(t, "the tunnel account is denied the pull secret", func() bool {
		_, err := k8s.NewCluster(tc).WithTunnelOnly(true).Ensure(ctx, spec)
		return errors.Is(err, k8s.ErrRegistrySecretForbidden)
	})
	if _, err := k8s.NewCluster(tc).WithTunnelOnly(true).Find(ctx, spec.InstanceID); !errors.Is(err, k8s.ErrNotFound) {
		t.Fatalf("an agent instance was written without its pull secret: %v", err)
	}
	eventually(t, "tenant admins are told to re-apply the manifest", func() bool {
		return slices.Contains(notificationTypes(t, c, w.adminA), "k8s.custom.image.permission.missing")
	})
	if got := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).str("status"); got != "ready" {
		t.Fatalf("target status = %q: a missing custom image permission must not make the cluster not ready", got)
	}
	check := c.do(http.MethodGet, "/targets/"+target+"/k8s-credential", nil, bearer(w.adminA), h).body["check"].(map[string]any)
	if ws, _ := check["warnings"].([]any); check["ok"] != true || len(ws) != 1 || ws[0].(map[string]any)["code"] != k8s.WarningCustomImagePullSecret {
		t.Fatalf("credential check: %v", check)
	}
	for _, original := range originalRoles {
		roles := admin.RbacV1().ClusterRoles()
		current, err := roles.Get(ctx, original.Name, metav1.GetOptions{})
		if err != nil || current.UID != original.UID {
			t.Fatalf("cannot restore role %s: %v", original.Name, err)
		}
		current.Rules = original.Rules
		if _, err := roles.Update(ctx, current, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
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
