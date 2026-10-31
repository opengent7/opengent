package k8s

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/imagebuild"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

const (
	testBuildID  = "cib_01jcz5m0000000000000000000"
	testTenantID = "tnt_01jcz5m0000000000000000000"
)

func testImageBuild() *v1alpha1.ImageBuild {
	name, _ := BuildName(testBuildID)
	secret, _ := BuildSecretName(testBuildID)
	return &v1alpha1.ImageBuild{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1alpha1.GroupVersion.String(), Kind: "ImageBuild"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: BuildNamespace, UID: "uid-ib", CreationTimestamp: metav1.NewTime(time.Now())},
		Spec: v1alpha1.ImageBuildSpec{
			BuildID: testBuildID, TenantID: testTenantID, Platform: domain.PlatformAMD64,
			BuilderImage: imagebuild.DefaultBuildKitImage, TrivyImage: imagebuild.DefaultTrivyImage,
			StepImage:        "registry.example/opengent/operator:v1",
			BaseImage:        "registry.example/opengent/platform/runtime@sha256:" + strings.Repeat("b", 64),
			DockerfileSHA256: strings.Repeat("c", 64),
			PushRepository:   "registry.example/opengent/t-x/java", PushTag: "staging-" + testBuildID, MaxAddedBytes: 4 << 30,
			Resources:      v1alpha1.InstanceResources{CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30},
			TimeoutSeconds: 1800, RuntimeClassName: "gvisor", EgressProxy: "10.43.0.53", InputSecret: secret,
		},
	}
}

func TestRenderBuildPod(t *testing.T) {
	pod, err := RenderBuildPod(testImageBuild())
	if err != nil {
		t.Fatal(err)
	}
	s := pod.Spec
	if pod.Name != "cib-01jcz5m0000000000000000000" || pod.Namespace != BuildNamespace || pod.Labels[LabelBuild] != testBuildID ||
		pod.Labels[LabelInstance] != "" || pod.Labels[LabelManagedBy] != ManagedBy {
		t.Fatalf("metadata: %+v", pod.ObjectMeta)
	}
	// 一次性、无 ServiceAccount 令牌、无服务环境变量、沙箱运行时、时长上限。
	if s.RestartPolicy != corev1.RestartPolicyNever || s.AutomountServiceAccountToken == nil || *s.AutomountServiceAccountToken ||
		s.EnableServiceLinks == nil || *s.EnableServiceLinks || s.RuntimeClassName == nil || *s.RuntimeClassName != "gvisor" ||
		s.ActiveDeadlineSeconds == nil || *s.ActiveDeadlineSeconds != 1800+45*60 {
		t.Fatalf("pod spec: %+v", s)
	}
	if s.HostNetwork || s.HostPID || s.HostIPC || s.ServiceAccountName != "" || s.ShareProcessNamespace != nil {
		t.Fatal("no host namespaces, no shared process namespace and the default service account")
	}
	if s.SecurityContext.RunAsNonRoot == nil || !*s.SecurityContext.RunAsNonRoot || *s.SecurityContext.RunAsUser != buildUID {
		t.Fatalf("pod security: %+v", s.SecurityContext)
	}
	if s.NodeSelector["kubernetes.io/arch"] != "amd64" || s.DNSPolicy != corev1.DNSNone || s.DNSConfig.Nameservers[0] != "10.43.0.53" {
		t.Fatalf("scheduling / dns: %v %v", s.NodeSelector, s.DNSConfig)
	}
	// 不挂载主机路径：只有 emptyDir（带大小上限）与构建 Secret 的子集。
	secretKeys := map[string][]string{}
	for _, v := range s.Volumes {
		switch {
		case v.EmptyDir != nil:
			if v.EmptyDir.SizeLimit == nil || v.EmptyDir.SizeLimit.Value() != 20<<30 {
				t.Fatalf("emptyDir %s without a size limit", v.Name)
			}
		case v.Secret != nil:
			for _, it := range v.Secret.Items {
				secretKeys[v.Name] = append(secretKeys[v.Name], it.Key)
			}
		default:
			t.Fatalf("unexpected volume %s: %+v", v.Name, v.VolumeSource)
		}
	}
	if strings.Join(secretKeys["prepare-input"], ",") != "spec.json,pull-token,db-token,rescan-token,request.json" ||
		strings.Join(secretKeys["check-input"], ",") != "spec.json,request.json" ||
		strings.Join(secretKeys["publish-input"], ",") != "push-token,nonce,request.json" {
		t.Fatalf("secret items: %v", secretKeys)
	}
	var names []string
	byName := map[string]corev1.Container{}
	for _, c := range append(append([]corev1.Container{}, s.InitContainers...), s.Containers...) {
		names = append(names, c.Name)
		byName[c.Name] = c
	}
	if strings.Join(names, ",") != strings.Join(BuildContainers(false), ",") || len(s.Containers) != 1 || s.Containers[0].Name != BuildContainerPublish {
		t.Fatalf("container order: %v", names)
	}
	// 卷的访问：令牌只进受信容器；不可信容器（build、smoke）之后运行的受信步骤所读的卷，不可信容器只能只读或看不到。
	writable := map[string]map[string]bool{}
	for name, c := range byName {
		writable[name] = map[string]bool{}
		for _, m := range c.VolumeMounts {
			if strings.HasSuffix(m.Name, "-input") && (name == BuildContainerBuild || name == BuildContainerSmoke || name == BuildContainerScan) {
				t.Fatalf("%s must not see the build secret", name)
			}
			if !m.ReadOnly {
				writable[name][m.Name] = true
			}
		}
	}
	for _, untrusted := range []string{BuildContainerBuild, BuildContainerSmoke} {
		for _, vol := range []string{"base", "checked", "trivy-db", "scan"} {
			if writable[untrusted][vol] {
				t.Errorf("%s can write %s", untrusted, vol)
			}
		}
	}
	if writable[BuildContainerScan]["checked"] || writable[BuildContainerScan]["trivy-db"] || writable[BuildContainerCheck]["work"] {
		t.Error("the scanner and check only read their inputs")
	}
	if _, ok := writable[BuildContainerBuild]["scratch"]; ok {
		t.Error("check's scratch volume is private")
	}
	// build 与 smoke（BuildKit，不可信）：只保留 rootless BuildKit 需要的能力；资源与临时磁盘有上限。
	build, smoke := byName[BuildContainerBuild], byName[BuildContainerSmoke]
	for _, c := range []corev1.Container{build, smoke} {
		bs := c.SecurityContext
		if c.Image != imagebuild.DefaultBuildKitImage || len(c.Env) != 1 || c.Env[0].Name != "BUILDKITD_FLAGS" || bs.Privileged != nil ||
			strings.Join(capNames(bs.Capabilities.Drop), ",") != "ALL" || strings.Join(capNames(bs.Capabilities.Add), ",") != "SETUID,SETGID" ||
			bs.SeccompProfile.Type != corev1.SeccompProfileTypeUnconfined || pod.Annotations["container.apparmor.security.beta.kubernetes.io/"+c.Name] != "unconfined" ||
			c.Resources.Limits.StorageEphemeral().Value() != 20<<30 {
			t.Fatalf("%s: %+v %v", c.Name, bs, pod.Annotations)
		}
	}
	if build.Resources.Limits.Cpu().MilliValue() != 2000 || build.Resources.Limits.Memory().Value() != 4<<30 {
		t.Fatalf("build limits: %v", build.Resources.Limits)
	}
	cmd := strings.Join(build.Command, " ")
	for _, want := range []string{
		"buildctl-daemonless.sh build --frontend dockerfile.v0", "--oci-layout base=/base/layout", "oci-layout://base@$(cat /base/digest)",
		"--opt platform=linux/amd64", "type=oci,dest=/work/out/image.tar",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("build command lacks %q: %s", want, cmd)
		}
	}
	smokeCmd := strings.Join(smoke.Command, " ")
	for _, want := range []string{"timeout 180 buildctl-daemonless.sh", "--local context=/checked/smoke", "oci-layout://smoke@$(cat /checked/digest)"} {
		if !strings.Contains(smokeCmd, want) {
			t.Errorf("smoke command lacks %q: %s", want, smokeCmd)
		}
	}
	if strings.Contains(smokeCmd, "--output") {
		t.Error("the smoke build exports nothing")
	}
	// scan：固定 digest 的 Trivy，离线参数，总是写退出状态。
	scan := byName[BuildContainerScan]
	script := strings.Join(scan.Command, " ")
	if scan.Image != imagebuild.DefaultTrivyImage || !strings.Contains(script, "'--offline-scan'") || !strings.Contains(script, "'--skip-db-update'") ||
		!strings.Contains(script, "echo nodb > /scan/exit") || !strings.Contains(script, "'/checked/image.tar'") || *scan.SecurityContext.AllowPrivilegeEscalation {
		t.Fatalf("scan: %s %+v", script, scan.SecurityContext)
	}
	// 受信步骤：Operator 镜像，只读根文件系统、禁止提权、drop ALL；prepare 与 publish 经代理的 CONNECT 端口访问仓库。
	for _, name := range []string{BuildContainerPrepare, BuildContainerCheck, BuildContainerPublish} {
		c := byName[name]
		sc := c.SecurityContext
		if c.Image != "registry.example/opengent/operator:v1" || c.Command[0] != stepEntrypoint || c.Args[0] != "build-step" || c.Args[1] != name ||
			*sc.AllowPrivilegeEscalation || !*sc.ReadOnlyRootFilesystem || strings.Join(capNames(sc.Capabilities.Drop), ",") != "ALL" ||
			len(sc.Capabilities.Add) != 0 {
			t.Fatalf("step %s: %+v %+v", c.Name, c, sc)
		}
	}
	for _, name := range []string{BuildContainerPrepare, BuildContainerPublish} {
		if c := byName[name]; len(c.Env) != 1 || c.Env[0].Value != "10.43.0.53:3128" {
			t.Fatalf("%s proxy: %v", name, c.Env)
		}
	}
	if !strings.Contains(strings.Join(byName[BuildContainerPublish].Args, " "), "--repository=registry.example/opengent/t-x/java --tag=staging-"+testBuildID) {
		t.Fatalf("publish args: %v", byName[BuildContainerPublish].Args)
	}

	// 不满足约束的规格被拒绝。
	for name, mutate := range map[string]func(*v1alpha1.ImageBuild){
		"builder not pinned":   func(ib *v1alpha1.ImageBuild) { ib.Spec.BuilderImage = "moby/buildkit:rootless" },
		"scanner not pinned":   func(ib *v1alpha1.ImageBuild) { ib.Spec.TrivyImage = "aquasec/trivy:latest" },
		"base not pinned":      func(ib *v1alpha1.ImageBuild) { ib.Spec.BaseImage = "x/runtime:v1" },
		"rescan not pinned":    func(ib *v1alpha1.ImageBuild) { ib.Spec.RescanImage = "x/java:staging" },
		"platform injection":   func(ib *v1alpha1.ImageBuild) { ib.Spec.Platform = "linux/amd64; rm -rf /" },
		"wrong namespace":      func(ib *v1alpha1.ImageBuild) { ib.Namespace = "default" },
		"no step image":        func(ib *v1alpha1.ImageBuild) { ib.Spec.StepImage = "" },
		"invalid build id":     func(ib *v1alpha1.ImageBuild) { ib.Spec.BuildID = "cib_X" },
		"missing input secret": func(ib *v1alpha1.ImageBuild) { ib.Spec.InputSecret = "" },
		"invalid cache claim":  func(ib *v1alpha1.ImageBuild) { ib.Spec.BaseCacheClaim = "cache/escape" },
	} {
		ib := testImageBuild()
		mutate(ib)
		if _, err := RenderBuildPod(ib); err == nil {
			t.Errorf("%s: must be rejected", name)
		}
	}
	// 没有出站代理（测试集群）：使用集群 DNS，不设置代理变量；没有沙箱时不设置 RuntimeClass。
	ib := testImageBuild()
	ib.Spec.EgressProxy, ib.Spec.RuntimeClassName = "", ""
	pod, _ = RenderBuildPod(ib)
	if pod.Spec.DNSConfig != nil || pod.Spec.RuntimeClassName != nil || len(pod.Spec.InitContainers[0].Env) != 0 {
		t.Fatalf("without proxy: %+v", pod.Spec)
	}
	// 重新扫描：prepare → scan → publish，不运行不可信容器，不推送。
	ib = testImageBuild()
	ib.Spec.RescanImage = "registry.example/opengent/t-x/java@sha256:" + strings.Repeat("d", 64)
	pod, err = RenderBuildPod(ib)
	if err != nil {
		t.Fatal(err)
	}
	names = nil
	for _, c := range append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...) {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "prepare,scan,publish" || len(pod.Annotations) != 0 ||
		strings.Contains(strings.Join(pod.Spec.Containers[0].Args, " "), "--repository") {
		t.Fatalf("rescan pod: %v %v %v", names, pod.Annotations, pod.Spec.Containers[0].Args)
	}
}

func TestRenderBuildPodPersistentCaches(t *testing.T) {
	ib := testImageBuild()
	ib.Spec.BaseCacheClaim = "opengent-base-cache"
	ib.Spec.TrivyCacheClaim = "opengent-trivy-cache"
	pod, err := RenderBuildPod(ib)
	if err != nil {
		t.Fatal(err)
	}
	volumes := map[string]*corev1.Volume{}
	for i := range pod.Spec.Volumes {
		volumes[pod.Spec.Volumes[i].Name] = &pod.Spec.Volumes[i]
	}
	for name, claim := range map[string]string{"base-cache": "opengent-base-cache", "trivy-db": "opengent-trivy-cache"} {
		v := volumes[name]
		if v == nil || v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != claim {
			t.Fatalf("%s is not backed by PVC %q: %+v", name, claim, v)
		}
	}
	byName := map[string]corev1.Container{}
	for _, c := range append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...) {
		byName[c.Name] = c
	}
	prepare := byName[BuildContainerPrepare]
	if !containsArg(prepare.Args, "--base-cache=/base-cache") || !containsArg(prepare.Args, "--trivy-cache=/trivy") {
		t.Fatalf("prepare does not enable persistent caches: %v", prepare.Args)
	}
	for _, c := range []string{BuildContainerPrepare, BuildContainerBuild, BuildContainerCheck} {
		if !hasMount(byName[c], "base-cache") {
			t.Errorf("%s does not mount base cache", c)
		}
	}
	if hasWritableMount(byName[BuildContainerBuild], "base-cache") || hasWritableMount(byName[BuildContainerCheck], "base-cache") {
		t.Error("untrusted/build validation steps must mount the base cache read-only")
	}
	if !hasWritableMount(prepare, "trivy-db") {
		t.Error("prepare must write the vulnerability database cache")
	}
	if hasWritableMount(byName[BuildContainerScan], "trivy-db") || hasWritableMount(byName[BuildContainerPublish], "trivy-db") {
		t.Error("scan and publish must mount the vulnerability database cache read-only")
	}
}

func containsArg(args []string, want string) bool {
	return slices.Contains(args, want)
}

func hasMount(c corev1.Container, name string) bool {
	for _, m := range c.VolumeMounts {
		if m.Name == name {
			return true
		}
	}
	return false
}

func hasWritableMount(c corev1.Container, name string) bool {
	for _, m := range c.VolumeMounts {
		if m.Name == name {
			return !m.ReadOnly
		}
	}
	return false
}

func capNames(cs []corev1.Capability) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, string(c))
	}
	return out
}

// Kata 的 emptydir_mode = "block-plain"（rootless BuildKit 在 Kata 中需要，见 ops-image-build.md）把 emptyDir 作为客户机中的
// 块设备挂载，而 subPath 由 kubelet 在主机侧解析、经 virtio-fs 共享，看到的是主机上的空目录（2026-10-26 Kata 构建机验收：
// 扫描步骤因此找不到漏洞库）。构建 Pod 的任何挂载都不能用 subPath；扫描容器把只读的漏洞库卷整体挂载，在可写的缓存目录中链接。
func TestRenderBuildPodWithoutSubPath(t *testing.T) {
	for _, rescan := range []bool{false, true} {
		ib := testImageBuild()
		if rescan {
			ib.Spec.RescanImage = "registry.example/opengent/t-x/java@sha256:" + strings.Repeat("d", 64)
		}
		pod, err := RenderBuildPod(ib)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...) {
			for _, m := range c.VolumeMounts {
				if m.SubPath != "" || m.SubPathExpr != "" {
					t.Errorf("rescan=%v: %s mounts %s with subPath %q", rescan, c.Name, m.Name, m.SubPath+m.SubPathExpr)
				}
				if c.Name == BuildContainerScan && m.Name == "trivy-db" && (!m.ReadOnly || m.MountPath != trivyDBMount) {
					t.Errorf("rescan=%v: the scanner mounts the vulnerability databases at %s (read-only %v)", rescan, m.MountPath, m.ReadOnly)
				}
			}
		}
	}
	script := scanScript()
	for _, kind := range []string{imagebuild.VulnDB.Kind, imagebuild.JavaDB.Kind} {
		if !strings.Contains(script, "ln -s "+trivyDBMount+"/"+kind+" "+trivyCache+"/"+kind) {
			t.Errorf("the scan script does not link %s into the cache directory:\n%s", kind, script)
		}
	}
}

// 重新扫描不推送，ImageBuild 没有推送目标：CRD 不能要求 pushRepository / pushTag（2026-10-26 Kata 构建机验收发现：
// 真实 API Server 按 CRD 校验，K8s 构建机上的 :rescan 一律以 PREPARE_FAILED "spec.pushTag ... at least 1 chars long" 结束；
// fake client 不校验 CRD，单元测试没有发现）。构建仍然必须有推送目标，由 RenderBuildPod 检查。
func TestImageBuildCRDAllowsRescanWithoutPushTarget(t *testing.T) {
	raw, err := os.ReadFile("crd/opengent.io_imagebuilds.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var crd struct {
		Spec struct {
			Versions []struct {
				Schema struct {
					OpenAPIV3Schema struct {
						Properties struct {
							Spec struct {
								Required []string `json:"required"`
							} `json:"spec"`
						} `json:"properties"`
					} `json:"openAPIV3Schema"`
				} `json:"schema"`
			} `json:"versions"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatal(err)
	}
	for _, v := range crd.Spec.Versions {
		required := v.Schema.OpenAPIV3Schema.Properties.Spec.Required
		if slices.Contains(required, "pushRepository") || slices.Contains(required, "pushTag") {
			t.Fatalf("the CRD requires the push target: %v", required)
		}
	}
	ib := testImageBuild()
	ib.Spec.RescanImage = "registry.example/opengent/t-x/java@sha256:" + strings.Repeat("d", 64)
	ib.Spec.PushRepository, ib.Spec.PushTag = "", ""
	b, err := json.Marshal(ib.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"pushRepository"`) || strings.Contains(string(b), `"pushTag"`) {
		t.Fatalf("a rescan sends an empty push target: %s", b)
	}
	if _, err := RenderBuildPod(ib); err != nil {
		t.Fatalf("rescan without a push target: %v", err)
	}
	ib.Spec.RescanImage = ""
	if _, err := RenderBuildPod(ib); err == nil {
		t.Fatal("a build without a push target must be rejected")
	}
}

func TestRenderBuildNetworkPolicyAndNamespace(t *testing.T) {
	np := RenderBuildNetworkPolicy()
	if np.Namespace != BuildNamespace || len(np.Spec.PodSelector.MatchLabels) != 0 || len(np.Spec.Ingress) != 0 ||
		len(np.Spec.PolicyTypes) != 2 || len(np.Spec.Egress) != 1 {
		t.Fatalf("policy: %+v", np.Spec)
	}
	to := np.Spec.Egress[0].To[0]
	if to.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != SystemNamespace ||
		to.PodSelector.MatchLabels["app.kubernetes.io/name"] != EgressProxyApp || to.IPBlock != nil {
		t.Fatalf("egress peer: %+v", to)
	}
	ports := map[int32]bool{}
	for _, p := range np.Spec.Egress[0].Ports {
		ports[p.Port.IntVal] = true
	}
	if len(ports) != 4 || !ports[EgressDNSPort] || !ports[EgressConnectPort] || !ports[EgressHTTPPort] || !ports[EgressHTTPSPort] {
		t.Fatalf("ports: %v", ports)
	}
	ns := RenderBuildNamespace()
	if ns.Name != BuildNamespace || ns.Labels["pod-security.kubernetes.io/enforce"] != "privileged" {
		t.Fatalf("namespace: %+v", ns.ObjectMeta)
	}
}

func TestRenderBuildSecret(t *testing.T) {
	sec, err := RenderBuildSecret(testImageBuild(), BuildInputs{Spec: []byte(`{"version":1}`), PullToken: "p", PushToken: "q", Nonce: "n"})
	if err != nil {
		t.Fatal(err)
	}
	if sec.Name != "cib-01jcz5m0000000000000000000-input" || sec.Namespace != BuildNamespace || string(sec.Data["push-token"]) != "q" ||
		string(sec.Data["spec.json"]) != `{"version":1}` || string(sec.Data["nonce"]) != "n" {
		t.Fatalf("secret: %+v", sec)
	}
}

func terminated(name string, code int32, reason, msg string) corev1.ContainerStatus {
	return corev1.ContainerStatus{Name: name, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason, Message: msg}}}
}

func running(name string, since time.Time) corev1.ContainerStatus {
	return corev1.ContainerStatus{Name: name, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(since)}}}
}

func waiting(name, reason string) corev1.ContainerStatus {
	return corev1.ContainerStatus{Name: name, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}}
}

func TestObserveBuild(t *testing.T) {
	now := time.Now()
	ib := testImageBuild()
	pod := func(age time.Duration, phase corev1.PodPhase, reason string, init []corev1.ContainerStatus, main ...corev1.ContainerStatus) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(now.Add(-age))},
			Status:     corev1.PodStatus{Phase: phase, Reason: reason, InitContainerStatuses: init, ContainerStatuses: main},
		}
	}
	ok := terminated(BuildContainerPrepare, 0, "Completed", `{"phase":"ok"}`)
	cases := []struct {
		name             string
		pod              *corev1.Pod
		phase, code, msg string
		deletePod        bool
	}{
		{"no pod yet", nil, domain.BuildPreparing, "", "", false},
		{"prepare running", pod(time.Second, corev1.PodPending, "", []corev1.ContainerStatus{running(BuildContainerPrepare, now)}), domain.BuildPreparing, "", "", false},
		{"build running", pod(time.Minute, corev1.PodPending, "", []corev1.ContainerStatus{ok, running(BuildContainerBuild, now.Add(-time.Minute))}), domain.BuildBuilding, "", "", false},
		{
			"build step timeout", pod(time.Hour, corev1.PodPending, "", []corev1.ContainerStatus{ok, running(BuildContainerBuild, now.Add(-31*time.Minute))}),
			domain.BuildFailed, domain.BuildErrTimeout, "exceeded", true,
		},
		{"build done, check starting", pod(time.Minute, corev1.PodPending, "", []corev1.ContainerStatus{ok, terminated(BuildContainerBuild, 0, "Completed", "")},
			waiting(BuildContainerPublish, "PodInitializing")), domain.BuildScanning, "", "", false},
		{"smoke running", pod(time.Minute, corev1.PodPending, "", []corev1.ContainerStatus{
			ok, terminated(BuildContainerBuild, 0, "", ""),
			terminated(BuildContainerCheck, 0, "", ""), running(BuildContainerSmoke, now),
		}), domain.BuildScanning, "", "", false},
		{
			"check rejected", pod(time.Minute, corev1.PodFailed, "", []corev1.ContainerStatus{
				ok, terminated(BuildContainerBuild, 0, "", ""),
				terminated(BuildContainerCheck, 1, "Error", `{"phase":"rejected","code":"IMAGE_PROTECTED_PATH","message":"/etc/ld.so.preload"}`),
			}),
			domain.BuildRejected, domain.BuildErrProtectedPath, "ld.so.preload", false,
		},
		{
			"smoke failed", pod(time.Minute, corev1.PodFailed, "", []corev1.ContainerStatus{
				ok, terminated(BuildContainerBuild, 0, "", ""),
				terminated(BuildContainerCheck, 0, "", ""), terminated(BuildContainerSmoke, 1, "Error", `{"phase":"built"}`),
			}),
			domain.BuildRejected, domain.BuildErrSmokeFailed, "smoke checks failed", false,
		},
		{
			"smoke out of memory", pod(time.Minute, corev1.PodFailed, "", []corev1.ContainerStatus{
				ok, terminated(BuildContainerBuild, 0, "", ""),
				terminated(BuildContainerCheck, 0, "", ""), terminated(BuildContainerSmoke, 137, "OOMKilled", ""),
			}),
			domain.BuildFailed, domain.BuildErrSmokeFailed, "could not run", false,
		},
		{
			"scanner crashed", pod(time.Minute, corev1.PodFailed, "", []corev1.ContainerStatus{
				ok, terminated(BuildContainerBuild, 0, "", ""),
				terminated(BuildContainerCheck, 0, "", ""), terminated(BuildContainerSmoke, 0, "", ""), terminated(BuildContainerScan, 137, "OOMKilled", ""),
			}),
			domain.BuildFailed, domain.BuildErrPublishFailed, "scan step failed", false,
		},
		{"publish running", pod(time.Minute, corev1.PodRunning, "", nil, running(BuildContainerPublish, now)), domain.BuildPublishing, "", "", false},
		{"succeeded", pod(time.Minute, corev1.PodSucceeded, "", nil), domain.BuildBuilt, "", "", false},
		{
			"prepare failed with an outcome", pod(time.Minute, corev1.PodFailed, "", []corev1.ContainerStatus{
				terminated(BuildContainerPrepare, 1, "Error", `{"phase":"failed","code":"PREPARE_FAILED","message":"pull base image: x"}`),
			}),
			domain.BuildFailed, domain.BuildErrPrepareFailed, "pull base image", false,
		},
		{
			"prepare killed", pod(time.Minute, corev1.PodFailed, "", []corev1.ContainerStatus{terminated(BuildContainerPrepare, 137, "OOMKilled", "")}),
			domain.BuildFailed, domain.BuildErrPrepareFailed, "out of memory", false,
		},
		{"build command failed", pod(time.Minute, corev1.PodFailed, "", []corev1.ContainerStatus{ok, terminated(BuildContainerBuild, 1, "Error",
			`{"phase":"built","code":"X"}`)}), domain.BuildFailed, domain.BuildErrFailed, "build command failed", false},
		{
			"build out of memory", pod(time.Minute, corev1.PodFailed, "", []corev1.ContainerStatus{ok, terminated(BuildContainerBuild, 137, "OOMKilled", "")}),
			domain.BuildFailed, domain.BuildErrFailed, "ran out of memory", false,
		},
		{
			"publish rejected", pod(time.Minute, corev1.PodFailed, "", []corev1.ContainerStatus{ok, terminated(BuildContainerBuild, 0, "", "")},
				terminated(BuildContainerPublish, 1, "Error", `{"phase":"rejected","code":"IMAGE_BASE_MODIFIED","message":"m"}`)),
			domain.BuildRejected, domain.BuildErrBaseModified, "m", false,
		},
		{
			"publish crashed without an outcome", pod(time.Minute, corev1.PodFailed, "", nil, terminated(BuildContainerPublish, 2, "Error", "")),
			domain.BuildFailed, domain.BuildErrPublishFailed, "status 2", false,
		},
		{"deadline exceeded", pod(time.Hour, corev1.PodFailed, "DeadlineExceeded", nil), domain.BuildFailed, domain.BuildErrTimeout, "time limit", false},
		{"evicted", pod(time.Hour, corev1.PodFailed, "Evicted", nil), domain.BuildFailed, domain.BuildErrFailed, "evicted", false},
		{
			"image pull backoff, still waiting", pod(time.Minute, corev1.PodPending, "", []corev1.ContainerStatus{waiting(BuildContainerPrepare, "ImagePullBackOff")}),
			domain.BuildPreparing, "", "", false,
		},
		{
			"image pull backoff, given up", pod(5*time.Minute, corev1.PodPending, "", []corev1.ContainerStatus{waiting(BuildContainerPrepare, "ImagePullBackOff")}),
			domain.BuildFailed, domain.BuildErrPrepareFailed, "cannot start the prepare step", true,
		},
		{
			"invalid image name", pod(time.Second, corev1.PodPending, "", []corev1.ContainerStatus{waiting(BuildContainerPrepare, "InvalidImageName")}),
			domain.BuildFailed, domain.BuildErrPrepareFailed, "InvalidImageName", true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := ObserveBuild(ib, c.pod, now)
			if o.Phase != c.phase || o.Code != c.code || !strings.Contains(o.Message, c.msg) || o.DeletePod != c.deletePod {
				t.Fatalf("observation: %+v", o)
			}
			if !o.Finished() && o.Requeue <= 0 {
				t.Fatal("an unfinished build must be requeued")
			}
		})
	}
	// 重新扫描没有 building / publishing 阶段。
	rescan := testImageBuild()
	rescan.Spec.RescanImage = "registry.example/x@sha256:" + strings.Repeat("e", 64)
	if o := ObserveBuild(rescan, pod(time.Minute, corev1.PodRunning, "", []corev1.ContainerStatus{ok, terminated(BuildContainerScan, 0, "", "")},
		running(BuildContainerPublish, now)), now); o.Phase != domain.BuildScanning {
		t.Fatalf("rescan publish: %+v", o)
	}
	unschedulable := pod(11*time.Minute, corev1.PodPending, "", nil)
	unschedulable.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes"}}
	if o := ObserveBuild(ib, unschedulable, now); o.Code != domain.BuildErrPrepareFailed || !o.DeletePod || !strings.Contains(o.Message, "0/3 nodes") {
		t.Fatalf("unschedulable: %+v", o)
	}
	// build 步骤的剩余时间决定下次检查。
	if o := ObserveBuild(ib, pod(time.Hour, corev1.PodPending, "", []corev1.ContainerStatus{ok, running(BuildContainerBuild, now.Add(-1798*time.Second))}), now); o.Requeue > 3*time.Second {
		t.Fatalf("requeue near the timeout: %v", o.Requeue)
	}
}

// ---------- 调和器（fake client） ----------

func buildScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

// fakeBuildClient 是带 ImageBuild 状态子资源的 fake client。fake client 的 server-side apply 不支持 NetworkPolicy
// （类型转换器报错），这里把 NetworkPolicy 的 apply 转为创建。
func fakeBuildClient(t *testing.T, objs ...client.Object) client.WithWatch {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(buildScheme(t)).WithObjects(objs...).WithStatusSubresource(&v1alpha1.ImageBuild{}).
		WithInterceptorFuncs(interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if obj.GetUID() == "" { // API Server 分配 UID，fake client 不分配
				obj.SetUID(types.UID("uid-" + obj.GetName()))
			}
			return c.Create(ctx, obj, opts...)
		}, Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "NetworkPolicy" {
				np := &networkingv1.NetworkPolicy{}
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.UnstructuredContent(), np); err != nil {
					return err
				}
				if err := c.Create(ctx, np); apierrors.IsAlreadyExists(err) {
					return nil
				} else if err != nil {
					return err
				}
				return nil
			}
			return c.Apply(ctx, obj, opts...)
		}}).Build()
}

func TestBuildReconciler(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	ib := testImageBuild()
	c := fakeBuildClient(t, ib)
	r := &BuildReconciler{Client: c, Now: func() time.Time { return now }}
	req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ib)}
	get := func() *v1alpha1.ImageBuild {
		t.Helper()
		out := &v1alpha1.ImageBuild{}
		if err := c.Get(ctx, req.NamespacedName, out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 第一次调和：命名空间、NetworkPolicy 与 Pod（属主为 ImageBuild），状态 preparing 并记录 Pod。
	res, err := r.Reconcile(ctx, req)
	if err != nil || res.RequeueAfter <= 0 {
		t.Fatalf("reconcile: %v %v", res, err)
	}
	pod := &corev1.Pod{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: BuildNamespace, Name: ib.Name}, pod); err != nil {
		t.Fatal(err)
	}
	if len(pod.OwnerReferences) != 1 || pod.OwnerReferences[0].Kind != "ImageBuild" || !*pod.OwnerReferences[0].Controller {
		t.Fatalf("owner: %+v", pod.OwnerReferences)
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: BuildNamespace, Name: BuildNamespace}, &networkingv1.NetworkPolicy{}); err != nil {
		t.Fatalf("network policy: %v", err)
	}
	if err := c.Get(ctx, client.ObjectKey{Name: BuildNamespace}, &corev1.Namespace{}); err != nil {
		t.Fatalf("namespace: %v", err)
	}
	st := get().Status
	if st.Phase != domain.BuildPreparing || st.PodUID == "" || st.PodUID != string(pod.UID) {
		t.Fatalf("status: %+v", st)
	}

	// build 步骤运行超过上限：删除 Pod，以 BUILD_TIMEOUT 结束，记录结束时间。
	pod.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{
		terminated(BuildContainerPrepare, 0, "Completed", ""), running(BuildContainerBuild, now.Add(-time.Hour)),
	}}
	if err := c.Status().Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	st = get().Status
	if st.Phase != domain.BuildFailed || st.Code != domain.BuildErrTimeout || st.FinishedAt == nil {
		t.Fatalf("timeout status: %+v", st)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(pod), &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the pod must be deleted: %v", err)
	}
	// 结束后不再改动；超过保留时间后删除 ImageBuild。
	if _, err := r.Reconcile(ctx, req); err != nil || get().Status.Code != domain.BuildErrTimeout {
		t.Fatalf("finished build changed: %v", err)
	}
	r.Now = func() time.Time { return now.Add(2 * time.Hour) }
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, req.NamespacedName, &v1alpha1.ImageBuild{}); !apierrors.IsNotFound(err) {
		t.Fatalf("an old finished build must be deleted: %v", err)
	}
}

func TestBuildReconcilerDoesNotRecreateADeletedPod(t *testing.T) {
	ctx := context.Background()
	ib := testImageBuild()
	ib.Status = v1alpha1.ImageBuildStatus{Phase: domain.BuildBuilding, PodUID: "uid-gone"}
	c := fakeBuildClient(t, ib)
	r := &BuildReconciler{Client: c, Reader: c}
	req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ib)}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	out := &v1alpha1.ImageBuild{}
	_ = c.Get(ctx, req.NamespacedName, out)
	if out.Status.Phase != domain.BuildFailed || !strings.Contains(out.Status.Message, "deleted") {
		t.Fatalf("status: %+v", out.Status)
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: BuildNamespace, Name: ib.Name}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatal("the pod must not be recreated")
	}
}

func TestBuildReconcilerRejectsAnInvalidSpec(t *testing.T) {
	ctx := context.Background()
	ib := testImageBuild()
	ib.Spec.BaseImage = "registry.example/runtime:latest"
	c := fakeBuildClient(t, ib)
	r := &BuildReconciler{Client: c}
	req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ib)}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	out := &v1alpha1.ImageBuild{}
	_ = c.Get(ctx, req.NamespacedName, out)
	if out.Status.Phase != domain.BuildFailed || out.Status.Code != domain.BuildErrPrepareFailed {
		t.Fatalf("status: %+v", out.Status)
	}
}

func TestRuntimeClassForBuilds(t *testing.T) {
	s := runtime.NewScheme()
	_ = nodev1.AddToScheme(s)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(&nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "gvisor"}, Handler: "runsc"}).Build()
	b := &BuildClient{Reader: c}
	if rc, err := b.RuntimeClass(context.Background(), "runsc"); err != nil || rc != "gvisor" {
		t.Fatalf("%q %v", rc, err)
	}
	if rc, err := b.RuntimeClass(context.Background(), ""); err != nil || rc != "" {
		t.Fatalf("default runtime: %q %v", rc, err)
	}
	if _, err := b.RuntimeClass(context.Background(), "kata-runtime"); err == nil {
		t.Fatal("a missing runtime class must fail")
	}
}

func TestBuildClientLifecycle(t *testing.T) {
	ctx := context.Background()
	c := fake.NewClientBuilder().WithScheme(buildScheme(t)).Build()
	b := &BuildClient{Client: c, Reader: c}
	ib := testImageBuild()
	ib.UID, ib.CreationTimestamp = "", metav1.Time{}
	if err := b.Start(ctx, ib, BuildInputs{Spec: []byte("{}"), PullToken: "p", PushToken: "q", Nonce: "n"}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(ctx, testBuildID)
	if err != nil || got == nil || got.Spec.PushTag != ib.Spec.PushTag {
		t.Fatalf("get: %+v %v", got, err)
	}
	sec := &corev1.Secret{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: BuildNamespace, Name: ib.Spec.InputSecret}, sec); err != nil {
		t.Fatal(err)
	}
	if len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].Name != ib.Name || *sec.OwnerReferences[0].BlockOwnerDeletion {
		t.Fatalf("secret owner: %+v", sec.OwnerReferences)
	}
	ids, err := b.List(ctx)
	if err != nil || len(ids) != 1 || ids[0] != testBuildID {
		t.Fatalf("list: %v %v", ids, err)
	}
	if err := b.Delete(ctx, testBuildID); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Get(ctx, testBuildID); got != nil {
		t.Fatal("the build must be deleted")
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(sec), &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatal("the build secret must be deleted")
	}
	if err := b.Delete(ctx, testBuildID); err != nil {
		t.Fatalf("delete is idempotent: %v", err)
	}
}
