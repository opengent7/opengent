//go:build integration

package test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// 需 OPENGENT_TEST_KUBECONTEXT 指向无 opengent-builds 的一次性集群。
func TestOperatorDefaultInstallWithoutBuilds(t *testing.T) {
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
	// 其他测试（TestKubernetesAPIMode）结束时以 --wait=false 删除构建命名空间：等它删除完成。
	deadline := time.Now().Add(3 * time.Minute)
	for {
		ns, err := admin.CoreV1().Namespaces().Get(ctx, k8s.BuildNamespace, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if ns.DeletionTimestamp.IsZero() {
			t.Skipf("namespace %s exists in this cluster; the default-install condition cannot be reproduced", k8s.BuildNamespace)
		}
		if time.Now().After(deadline) {
			t.Fatalf("namespace %s is still terminating", k8s.BuildNamespace)
		}
		time.Sleep(time.Second)
	}
	installCRD(t, adminCfg)
	if created := installCRDFile(t, adminCfg, "../internal/provider/k8s/crd/opengent.io_imagebuilds.yaml"); created {
		t.Cleanup(func() {
			gvr := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
			_ = dynamic.NewForConfigOrDie(adminCfg).Resource(gvr).Delete(context.Background(), "imagebuilds.opengent.io", metav1.DeleteOptions{})
		})
	}
	if ok, err := k8s.ImageBuildsInstalled(adminCfg); err != nil || !ok {
		t.Fatalf("the ImageBuild CRD must be installed (as the chart always does): %v %v", ok, err)
	}

	clusterRules, nsRules := chartOperatorRules(t)
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)

	for _, tc := range []struct {
		name   string
		builds config.OperatorBuilds
		stayUp time.Duration
	}{
		{"builds.enabled=false", config.OperatorBuildsOff, 2*time.Minute + 15*time.Second},
		{"builds.enabled=true without the build namespace", config.OperatorBuildsOn, 3 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			suffix := strings.ToLower(ids.New(ids.Node)[len(ids.New(ids.Node))-8:])
			opNS := "og-defbuilds-" + suffix
			restricted := operatorServiceAccount(t, admin, adminCfg, opNS, "og-test-operator-"+suffix, clusterRules, nsRules)

			target := c.do(http.MethodPost, "/targets", map[string]any{"name": "default-install-" + suffix, "type": "kubernetes"}, bearer(w.adminA), h).str("id")
			token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h).str("token")
			tokenFile := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
				t.Fatal(err)
			}
			healthAddr := freeLocalAddr(t)
			runCtx, cancel := context.WithCancel(ctx)
			exited := make(chan error, 1)
			go func() {
				exited <- app.RunOperatorWithConfig(runCtx, restricted, config.OperatorEntrypoint{
					Namespace: opNS, IdentitySecret: "identity", EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
					CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()), TokenFile: tokenFile, ClusterName: "default-install",
					LeaderElection: true, HealthAddr: healthAddr, MetricsAddr: "0", Image: "registry.example/opengent/operator:test",
					Builds: tc.builds,
				}, discard)
			}()
			stopped := false
			stop := func() error {
				if stopped {
					return nil
				}
				stopped = true
				cancel()
				select {
				case err := <-exited:
					return err
				case <-time.After(60 * time.Second):
					return errors.New("the operator did not stop")
				}
			}
			t.Cleanup(func() { _ = stop() })

			var nodeID string
			deadline := time.Now().Add(90 * time.Second)
			for nodeID == "" || !lp.hub.Connected(nodeID) {
				select {
				case err := <-exited:
					t.Fatalf("the operator exited before registering: %v", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("the operator did not register and connect to the tunnel hub")
				}
				items, _ := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
				if len(items) == 1 {
					nodeID, _ = items[0].(map[string]any)["id"].(string)
				}
				time.Sleep(200 * time.Millisecond)
			}
			for _, path := range []string{"/healthz", "/readyz"} {
				resp, err := http.Get("http://" + healthAddr + path) //nolint:gosec,noctx // 测试中的本地探针
				if err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s: %d", path, resp.StatusCode)
				}
			}

			scheme := kruntime.NewScheme()
			if err := clientgoscheme.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			if err := v1alpha1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			bc, err := ctrlclient.New(restricted, ctrlclient.Options{Scheme: scheme})
			if err != nil {
				t.Fatal(err)
			}
			builds := &k8s.BuildClient{Client: bc, Reader: bc, Clientset: kubernetes.NewForConfigOrDie(restricted)}
			name, _ := k8s.BuildName("cib_01jcz5m0000000000000000000")
			ib := &v1alpha1.ImageBuild{
				TypeMeta:   metav1.TypeMeta{APIVersion: v1alpha1.GroupVersion.String(), Kind: "ImageBuild"},
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: k8s.BuildNamespace},
				Spec:       v1alpha1.ImageBuildSpec{BuildID: "cib_01jcz5m0000000000000000000", TenantID: w.tenantA},
			}
			err = builds.Start(ctx, ib, k8s.BuildInputs{})
			if !errors.Is(err, k8s.ErrBuildsNotEnabled) || !strings.Contains(err.Error(), "builds.enabled=true") {
				t.Fatalf("starting a build on a cluster without builds: %v", err)
			}
			if _, err := admin.CoreV1().Namespaces().Get(ctx, k8s.BuildNamespace, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Fatalf("namespace %s must not be created: %v", k8s.BuildNamespace, err)
			}

			// 须等过 controller-runtime 2 分钟 informer 同步超时（旧实现在此退出）。
			select {
			case err := <-exited:
				t.Fatalf("the operator exited: %v", err)
			case <-time.After(tc.stayUp):
			}
			if !lp.hub.Connected(nodeID) {
				t.Fatal("the operator disconnected")
			}
			if err := stop(); err != nil {
				t.Fatalf("operator stopped with: %v", err)
			}
		})
	}
}

func chartOperatorRules(t *testing.T) (cluster, namespaced []rbacv1.PolicyRule) {
	t.Helper()
	raw, err := os.ReadFile("../../deploy/helm/opengent-operator/templates/rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		kind := ""
		switch {
		case strings.Contains(doc, "\nkind: ClusterRole\n"):
			kind = "ClusterRole"
		case strings.Contains(doc, "\nkind: Role\n"):
			kind = "Role"
		default:
			continue
		}
		i := strings.Index(doc, "\nrules:\n")
		if i < 0 {
			t.Fatalf("%s without rules", kind)
		}
		var parsed struct {
			Rules []rbacv1.PolicyRule `json:"rules"`
		}
		if err := yaml.Unmarshal([]byte(doc[i+1:]), &parsed); err != nil {
			t.Fatalf("parse %s rules: %v", kind, err)
		}
		if kind == "ClusterRole" {
			cluster = parsed.Rules
		} else {
			namespaced = parsed.Rules
		}
	}
	if len(cluster) == 0 || len(namespaced) == 0 {
		t.Fatal("the chart's ClusterRole and Role were not found")
	}
	return cluster, namespaced
}

func operatorServiceAccount(t *testing.T, admin kubernetes.Interface, adminCfg *rest.Config, ns, clusterRole string,
	clusterRules, nsRules []rbacv1.PolicyRule,
) *rest.Config {
	t.Helper()
	ctx := context.Background()
	const sa = "opengent-operator"
	if _, err := admin.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = admin.RbacV1().ClusterRoleBindings().Delete(context.Background(), clusterRole, metav1.DeleteOptions{})
		_ = admin.RbacV1().ClusterRoles().Delete(context.Background(), clusterRole, metav1.DeleteOptions{})
		_ = admin.CoreV1().Namespaces().Delete(context.Background(), ns, metav1.DeleteOptions{})
	})
	if _, err := admin.CoreV1().ServiceAccounts(ns).Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: sa}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	subjects := []rbacv1.Subject{{Kind: "ServiceAccount", Name: sa, Namespace: ns}}
	if _, err := admin.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: clusterRole}, Rules: clusterRules}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: clusterRole}, Subjects: subjects,
		RoleRef: rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: clusterRole},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.RbacV1().Roles(ns).Create(ctx, &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: sa}, Rules: nsRules}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.RbacV1().RoleBindings(ns).Create(ctx, &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: sa}, Subjects: subjects,
		RoleRef: rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: sa},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	var tok *authenticationv1.TokenRequest
	eventually(t, "service account token", func() bool {
		var err error
		tok, err = admin.CoreV1().ServiceAccounts(ns).CreateToken(ctx, sa, &authenticationv1.TokenRequest{
			Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: ptrInt64(3600)},
		}, metav1.CreateOptions{})
		return err == nil
	})
	caData := adminCfg.CAData
	if len(caData) == 0 && adminCfg.CAFile != "" {
		raw, err := os.ReadFile(adminCfg.CAFile)
		if err != nil {
			t.Fatal(err)
		}
		caData = raw
	}
	return &rest.Config{Host: adminCfg.Host, BearerToken: tok.Status.Token, TLSClientConfig: rest.TLSClientConfig{CAData: caData}}
}

func freeLocalAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(fmt.Errorf("release %s: %w", addr, err))
	}
	return addr
}
