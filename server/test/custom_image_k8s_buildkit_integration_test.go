//go:build integration

package test

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	dockerclient "github.com/moby/moby/client"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/yaml"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/operator"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// TestCustomImageBuildOnKubernetesRealBuildKit 在真实集群上执行一次 K8s 构建机的构建（自定义镜像 CI7a，模式 B 的拓扑）：
// 控制面的 RunPlatformReconciler 创建构建 Pod，隧道侧（operator.Agent + 出站策略控制器）写入 ImageBuild 与构建 Secret、
// 跟随日志；Pod 中真实的受信步骤（Operator 镜像的 build-step）经集群内真实的出站代理（CONNECT）访问仓库，rootless
// BuildKit 在命名空间 NetworkPolicy 之下构建，产物推送到集群内的 registry:2。
//
// 需要：OPENGENT_TEST_K8S_BUILDKIT=1、OPENGENT_TEST_KUBECONTEXT（一次性集群，节点运行时与本机 Docker 共用镜像，例如
// OrbStack），以及两个本地镜像（与本机 Docker 同架构）：
//
//	OPENGENT_TEST_STEP_IMAGE：含 /usr/local/bin/opengent-operator 的镜像（例如 FROM moby/buildkit:v0.25.1-rootless 加上
//	  GOOS=linux CGO_ENABLED=0 go build ./cmd/operator 的产物）；
//	OPENGENT_TEST_EGRESS_IMAGE：含 /usr/local/bin/opengent-egress-unprivileged 的镜像（例如 FROM alpine:3 加上 ./cmd/egress）。
//
// 本机还需要 debian:trixie-slim、registry:2 与 moby/buildkit:v0.25.1-rootless（或能拉取）。构建 Pod 以集群默认运行时运行
// （本机通常没有 gVisor）。
func TestCustomImageBuildOnKubernetesRealBuildKit(t *testing.T) {
	if os.Getenv("OPENGENT_TEST_K8S_BUILDKIT") != "1" {
		t.Skip("set OPENGENT_TEST_K8S_BUILDKIT=1 (with OPENGENT_TEST_KUBECONTEXT and the test images) to run a real K8s build")
	}
	kubeContext, stepImage, egressImage := os.Getenv("OPENGENT_TEST_KUBECONTEXT"), os.Getenv("OPENGENT_TEST_STEP_IMAGE"), os.Getenv("OPENGENT_TEST_EGRESS_IMAGE")
	if kubeContext == "" || stepImage == "" || egressImage == "" {
		t.Skip("OPENGENT_TEST_KUBECONTEXT, OPENGENT_TEST_STEP_IMAGE and OPENGENT_TEST_EGRESS_IMAGE are required")
	}
	ctx, cancelAll := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancelAll()
	restCfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	kube := kubernetes.NewForConfigOrDie(restCfg)
	installCRD(t, restCfg)
	if created := installCRDFile(t, restCfg, "../internal/provider/k8s/crd/opengent.io_imagebuilds.yaml"); created {
		t.Cleanup(func() {
			gvr := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
			_ = dynamic.NewForConfigOrDie(restCfg).Resource(gvr).Delete(context.Background(), "imagebuilds.opengent.io", metav1.DeleteOptions{})
		})
	}

	// 出站代理：与模式 B 部署的组件相同（DaemonSet + Service），ServiceAccount 只能读取策略 ConfigMap 与 Service。
	deployEgressProxy(t, kube, restCfg, egressImage)
	t.Cleanup(func() { deleteNamespaceAndWait(t, kube, k8s.BuildNamespace) })

	// 仓库：集群内的 registry:2（Pod 地址对本机与 Pod 都可达，私有地址按 http 访问）。
	regHost := deployTestRegistry(t, kube)
	direct := remote.WithTransport(&http.Transport{Proxy: nil})
	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	// 模拟 Runtime 镜像：Debian 加上平台组件的替身（冒烟检查实际执行它们），与 Docker 构建机的真实测试相同。
	baseImg, err := withRuntimeStubs(savedDockerImage(t, cli, buildkitBase))
	if err != nil {
		t.Fatal(err)
	}
	// 漏洞库：OPENGENT_TEST_TRIVY_CACHE（Trivy 缓存目录，含 db/）存在时打包为 OCI 制品推送到集群内仓库，构建 Pod 每次下载。
	var dbRepos []string
	trivyCache := os.Getenv("OPENGENT_TEST_TRIVY_CACHE")
	if trivyCache != "" {
		dbRepos = []string{pushTrivyCache(t, filepath.Join(trivyCache, "db"), regHost+"/opengent/platform/trivy-db:2", direct)}
	}
	baseTag, _ := name.NewTag(regHost + "/opengent/platform/runtime:base")
	if err := remote.Write(baseTag, baseImg, direct); err != nil {
		t.Fatal(err)
	}
	baseDigest, _ := baseImg.Digest()
	baseManifest, _ := baseImg.Manifest()

	// 模式 B 的调和器（控制面）与隧道侧（构建受理、出站策略）。
	runCtx, stop := context.WithCancel(ctx)
	reconciled := make(chan struct{})
	go func() {
		_ = k8s.RunPlatformReconciler(runCtx, rest.CopyConfig(restCfg), k8s.SystemNamespace, 0, discard)
		close(reconciled)
	}()
	t.Cleanup(func() { stop(); <-reconciled })
	mgr, egress := tunnelSideManager(t, restCfg)
	mgrDone := make(chan struct{})
	go func() { _ = mgr.Start(runCtx); close(mgrDone) }()
	t.Cleanup(func() { stop(); <-mgrDone })
	if !mgr.GetCache().WaitForCacheSync(runCtx) {
		t.Fatal("cache did not sync")
	}
	egress.SetPolicy(&tunnelv1.EgressPolicy{Version: "ci7a-test", Policies: map[string]*tunnelv1.EgressRules{}})

	agent := operator.New(noInstances{}, func(context.Context) *tunnelv1.NodeInfo { return nil }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := &msgRecorder{}
	agent.SetSender(rec)
	agent.SetBuilds(operator.BuildOptions{
		Cluster:   &k8s.BuildClient{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Clientset: kube},
		StepImage: stepImage, Egress: egress,
		EgressProxy: func(ctx context.Context) string { return egress.ProxyIP(ctx, mgr.GetAPIReader()) },
	})

	spec := domain.CustomImageSpec{
		Version: 1, Env: map[string]string{"JAVA_OPTS": "-Xmx1g"}, Files: []domain.CustomImageFile{{Path: "/etc/og-test/config", Content: "x=1\n"}},
		Run: []string{
			"echo built-on-k8s > /etc/og-test/run && test -f /etc/og-test/config",
			// 隔离：绕过出站代理直连仓库被 NetworkPolicy 拒绝；不在规则中的域名解析失败（DNS 指向代理）。
			"if timeout 5 bash -c 'exec 3<>/dev/tcp/" + strings.ReplaceAll(regHost, ":", "/") + "'; then echo DIRECT-CONNECT-OPEN; exit 1; fi; echo direct-connect-blocked",
			"if getent hosts example.com; then echo DNS-OPEN; exit 1; fi; echo dns-blocked",
		},
	}
	rendered, _, err := domain.RenderCustomImage(spec)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(rendered.Dockerfile))
	raw, _ := json.Marshal(spec)
	const buildID, tenantID = "cib_01k8sbu11dk1t000000000000a", "tnt_01k8sbu11dk1t000000000000a"
	repo := regHost + "/opengent/t-k8sbuildtest/real"
	agent.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: &tunnelv1.RunImageBuild{
		BuildId: buildID, TenantId: tenantID, Spec: raw, DockerfileSha256: hex.EncodeToString(sum[:]),
		BaseImage: regHost + "/opengent/platform/runtime@" + baseDigest.String(), Platform: "linux/" + runtime.GOARCH,
		Limits: &tunnelv1.Resources{CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 8 << 30}, TimeoutSeconds: 900, LogLimitBytes: 10 << 20,
		PushRepository: repo, PushTag: domain.StagingTag(buildID), PushToken: "unused-token-for-registry2", MaxAddedBytes: 1 << 30,
		Scan: &tunnelv1.ImageScanConfig{DbRepositories: dbRepos},
	}}})
	var final *tunnelv1.ImageBuildStatus
	deadline := time.Now().Add(18 * time.Minute)
	for final == nil && time.Now().Before(deadline) {
		for _, m := range rec.snapshot() {
			if s := m.GetImageBuildStatus(); s != nil && domain.BuildFinished(s.GetPhase()) {
				final = s
			}
		}
		time.Sleep(time.Second)
	}
	agent.Wait()
	var logs strings.Builder
	var phases []string
	for _, m := range rec.snapshot() {
		logs.Write(m.GetImageBuildLog().GetData())
		if s := m.GetImageBuildStatus(); s != nil {
			phases = append(phases, s.GetPhase())
		}
	}
	if final == nil || final.GetPhase() != domain.BuildBuilt {
		t.Fatalf("build result %+v\n%s", final, logs.String())
	}
	t.Logf("phases %v; build log:\n%s", phases, logs.String())
	if strings.Join(phases, ",") != "building,scanning,publishing,built" {
		t.Errorf("phases: %v", phases)
	}
	// 冒烟在真实的 BuildKit（agent 用户、--network=none）中执行；有漏洞库时扫描由真实的 Trivy 完成，否则扫描结果为失败。
	if final.GetScan() == nil || final.GetScan().GetOk() != (trivyCache != "") {
		t.Fatalf("scan result %+v (trivy cache %q)", final.GetScan(), trivyCache)
	}
	if trivyCache != "" && final.GetScan().GetDbUpdatedAt() == "" {
		t.Errorf("scan result without the database time: %+v", final.GetScan())
	}
	for _, want := range []string{
		"[opengent] starting the build pod", "[prepare] pulling base image", "load build definition from Dockerfile",
		"direct-connect-blocked", "dns-blocked", "exporting to oci image format", "[check] the image passed the structural checks",
		"[smoke] ok   og-init-selfcheck", "[smoke] ok   env.JAVA_OPTS", "[smoke] ok   login-shell-path", "[publish] pushed",
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q", want)
		}
	}
	// 产物：基础层原样保留，新增层包含 run 写入的文件与环境变量脚本；入口不变。
	ref, _ := name.NewDigest(repo + "@" + final.GetImageDigest())
	img, err := remote.Image(ref, direct)
	if err != nil {
		t.Fatal(err)
	}
	mf, _ := img.Manifest()
	if len(mf.Layers) <= len(baseManifest.Layers) {
		t.Fatalf("no new layers: %d", len(mf.Layers))
	}
	for i, l := range baseManifest.Layers {
		if mf.Layers[i].Digest != l.Digest {
			t.Fatalf("base layer %d changed", i)
		}
	}
	found := map[string]string{}
	layers, _ := img.Layers()
	for _, l := range layers[len(baseManifest.Layers):] {
		rc, err := l.Uncompressed()
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(rc)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(h.Name, "etc/og-test/") || h.Name == "etc/profile.d/50-opengent-image.sh" {
				b, _ := io.ReadAll(tr)
				found[h.Name] = string(b)
			}
		}
		_ = rc.Close()
	}
	if found["etc/og-test/run"] != "built-on-k8s\n" || found["etc/og-test/config"] != "x=1\n" ||
		!strings.Contains(found["etc/profile.d/50-opengent-image.sh"], "JAVA_OPTS") {
		t.Fatalf("new layers: %v", found)
	}
	cfg, _ := img.ConfigFile()
	if strings.Join(cfg.Config.Entrypoint, " ") != "tini -- /opt/opengent/runtime/og-init" {
		t.Fatalf("entrypoint: %v", cfg.Config.Entrypoint)
	}
	// 清理：ImageBuild 被删除，属主引用级联删除 Pod 与构建 Secret；出站策略中不再有该构建。
	eventually(t, "build objects removed", func() bool {
		pods, _ := kube.CoreV1().Pods(k8s.BuildNamespace).List(ctx, metav1.ListOptions{LabelSelector: k8s.LabelBuild + "=" + buildID})
		secs, _ := kube.CoreV1().Secrets(k8s.BuildNamespace).List(ctx, metav1.ListOptions{LabelSelector: k8s.LabelBuild + "=" + buildID})
		return pods != nil && secs != nil && len(pods.Items) == 0 && len(secs.Items) == 0
	})
	cm, err := kube.CoreV1().ConfigMaps(k8s.SystemNamespace).Get(ctx, k8s.EgressPolicyConfigMap, metav1.GetOptions{})
	if err != nil || strings.Contains(cm.Data["policy.json"], buildID) {
		t.Fatalf("egress policy still lists the build: %v %v", err, cm.Data)
	}
}

// installCRDFile 安装 path 中的 CRD 并等待生效；返回是否由本次创建。
func installCRDFile(t *testing.T, cfg *rest.Config, path string) bool {
	t.Helper()
	ctx := context.Background()
	raw, err := os.ReadFile(path) //nolint:gosec // 测试夹具
	if err != nil {
		t.Fatal(err)
	}
	crd := &unstructured.Unstructured{}
	if err := yaml.Unmarshal(raw, &crd.Object); err != nil {
		t.Fatal(err)
	}
	dyn := dynamic.NewForConfigOrDie(cfg)
	gvr := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	created := true
	if _, err := dyn.Resource(gvr).Create(ctx, crd, metav1.CreateOptions{}); apierrors.IsAlreadyExists(err) {
		created = false
	} else if err != nil {
		t.Fatal(err)
	}
	eventually(t, "CRD established", func() bool {
		obj, err := dyn.Resource(gvr).Get(ctx, crd.GetName(), metav1.GetOptions{})
		if err != nil {
			return false
		}
		conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
		for _, c := range conds {
			if m, _ := c.(map[string]any); m["type"] == "Established" && m["status"] == "True" {
				return true
			}
		}
		return false
	})
	return created
}

// deployEgressProxy 部署出站代理（RenderComponents 中的 DaemonSet 与 Service）及其最小权限，结束时删除。
func deployEgressProxy(t *testing.T, kube kubernetes.Interface, cfg *rest.Config, image string) {
	t.Helper()
	ctx := context.Background()
	createdNS := false
	if _, err := kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: k8s.SystemNamespace}}, metav1.CreateOptions{}); err == nil {
		createdNS = true
	} else if !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	ns := k8s.SystemNamespace
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: k8s.EgressServiceAccount, Namespace: ns}}
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: k8s.EgressServiceAccount, Namespace: ns},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get", "list", "watch"}},
			{APIGroups: []string{""}, Resources: []string{"services"}, Verbs: []string{"get"}},
		},
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: k8s.EgressServiceAccount, Namespace: ns},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: k8s.EgressServiceAccount},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: k8s.EgressServiceAccount, Namespace: ns}},
	}
	for _, f := range []func() error{
		func() error {
			_, err := kube.CoreV1().ServiceAccounts(ns).Create(ctx, sa, metav1.CreateOptions{})
			return err
		},
		func() error { _, err := kube.RbacV1().Roles(ns).Create(ctx, role, metav1.CreateOptions{}); return err },
		func() error {
			_, err := kube.RbacV1().RoleBindings(ns).Create(ctx, binding, metav1.CreateOptions{})
			return err
		},
	} {
		if err := f(); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}
	scheme := kruntime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	c, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range k8s.RenderComponents(k8s.ComponentSpec{EgressImage: image, OperatorImage: "unused"}) {
		switch o.(type) {
		case *appsv1.DaemonSet, *corev1.Service:
			if err := k8s.Apply(ctx, c, o); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_ = kube.AppsV1().DaemonSets(ns).Delete(bg, k8s.EgressProxyApp, metav1.DeleteOptions{})
		_ = kube.CoreV1().Services(ns).Delete(bg, k8s.EgressService, metav1.DeleteOptions{})
		_ = kube.CoreV1().ConfigMaps(ns).Delete(bg, k8s.EgressPolicyConfigMap, metav1.DeleteOptions{})
		_ = kube.RbacV1().RoleBindings(ns).Delete(bg, k8s.EgressServiceAccount, metav1.DeleteOptions{})
		_ = kube.RbacV1().Roles(ns).Delete(bg, k8s.EgressServiceAccount, metav1.DeleteOptions{})
		_ = kube.CoreV1().ServiceAccounts(ns).Delete(bg, k8s.EgressServiceAccount, metav1.DeleteOptions{})
		if createdNS {
			deleteNamespaceAndWait(t, kube, ns)
		}
	})
	eventually(t, "egress proxy ready", func() bool {
		ds, err := kube.AppsV1().DaemonSets(ns).Get(ctx, k8s.EgressProxyApp, metav1.GetOptions{})
		return err == nil && ds.Status.DesiredNumberScheduled > 0 && ds.Status.NumberReady == ds.Status.DesiredNumberScheduled
	})
}

// deployTestRegistry 在一次性命名空间中运行 registry:2，返回 Pod 地址 host:port。
func deployTestRegistry(t *testing.T, kube kubernetes.Interface) string {
	t.Helper()
	ctx := context.Background()
	const ns = "og-ci7a-test-registry"
	if _, err := kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteNamespaceAndWait(t, kube, ns) })
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "registry", Namespace: ns},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "registry", Image: "registry:2", ImagePullPolicy: corev1.PullIfNotPresent, Ports: []corev1.ContainerPort{{ContainerPort: 5000}},
		}}},
	}
	if _, err := kube.CoreV1().Pods(ns).Create(ctx, pod, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	var ip string
	eventually(t, "registry running", func() bool {
		p, err := kube.CoreV1().Pods(ns).Get(ctx, "registry", metav1.GetOptions{})
		if err != nil || p.Status.Phase != corev1.PodRunning || p.Status.PodIP == "" {
			return false
		}
		ip = p.Status.PodIP
		resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 3 * time.Second}).Get("http://" + ip + ":5000/v2/")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	return ip + ":5000"
}

// tunnelSideManager 返回隧道侧的 manager（与 Operator 相同的缓存设置）与出站策略控制器。
func tunnelSideManager(t *testing.T, cfg *rest.Config) (ctrl.Manager, *operator.Egress) {
	t.Helper()
	scheme := kruntime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	managed := labels.SelectorFromSet(labels.Set{k8s.LabelManagedBy: k8s.ManagedBy})
	mgr, err := ctrl.NewManager(rest.CopyConfig(cfg), ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		Cache: cache.Options{ByObject: map[ctrlclient.Object]cache.ByObject{
			&corev1.Pod{}: {Label: managed}, &appsv1.StatefulSet{}: {Label: managed},
		}},
		Client:     ctrlclient.Options{Cache: &ctrlclient.CacheOptions{DisableFor: []ctrlclient.Object{&corev1.Secret{}}}},
		Controller: ctrlconfig.Controller{SkipNameValidation: ptrTo(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	egress := operator.NewEgress(mgr.GetClient(), k8s.SystemNamespace, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := egress.SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	return mgr, egress
}

func ptrTo[T any](v T) *T { return &v }

// pushTrivyCache 把 Trivy 缓存中的漏洞库（trivy.db 与 metadata.json）打包为单层 OCI 制品推送到 ref，返回 ref。
func pushTrivyCache(t *testing.T, dir, ref string, opts ...remote.Option) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db.tar.gz")
	f, err := os.Create(path) //nolint:gosec // 临时目录
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, n := range []string{"metadata.json", "trivy.db"} {
		src, err := os.Open(filepath.Join(dir, n)) //nolint:gosec // 测试夹具
		if err != nil {
			t.Fatal(err)
		}
		st, _ := src.Stat()
		_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: st.Size(), Typeflag: tar.TypeReg})
		if _, err := io.Copy(tw, src); err != nil {
			t.Fatal(err)
		}
		_ = src.Close()
	}
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()
	l, err := tarball.LayerFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, l)
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := name.NewTag(ref)
	if err := remote.Write(tag, img, opts...); err != nil {
		t.Fatal(err)
	}
	return ref
}

// deleteNamespaceAndWait 删除命名空间并等待它消失（之后的测试可能在同名命名空间中创建资源）。
func deleteNamespaceAndWait(t *testing.T, kube kubernetes.Interface, ns string) {
	t.Helper()
	ctx := context.Background()
	if err := kube.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{}); apierrors.IsNotFound(err) {
		return
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return
		}
		time.Sleep(time.Second)
	}
	t.Logf("namespace %s is still terminating", ns)
}

// savedDockerImage 读取本机 Docker 中的镜像（不存在时拉取）。
func savedDockerImage(t *testing.T, cli *dockerclient.Client, ref string) v1.Image {
	t.Helper()
	ctx := context.Background()
	pull, err := cli.ImagePull(ctx, ref, dockerclient.ImagePullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pull.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	saved, err := cli.ImageSave(ctx, []string{ref})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.tar")
	f, err := os.Create(path) //nolint:gosec // 临时目录
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(f, saved)
	_ = saved.Close()
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	img, err := tarball.ImageFromPath(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return img
}
