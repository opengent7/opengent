package k8s

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/imagebuild"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// K8s 构建机上的自定义镜像构建（CI7a，plan-custom-images.md 4.3 / 4.4）：每次构建是构建命名空间中的一个一次性 Pod，按顺序
// 运行 init 容器 prepare（受信，Operator 镜像的 build-step）→ build（不可信，rootless BuildKit）→ check（受信，结构检查与
// 规范化）→ smoke（不可信，BuildKit 中无网络运行冒烟）→ scan（Trivy，离线）→ 主容器 publish（受信）。各容器之间的约定见
// imagebuild 包：每个卷只挂载进需要它的容器，不可信容器对受信步骤的输出只读；规范、令牌与结果随机数在构建 Secret 中，按键
// 分别挂载进受信容器，build 与 smoke 不挂载。Pod 不挂载
// ServiceAccount 令牌与主机路径，网络由命名空间的 NetworkPolicy 限制为只能到出站代理（DNS 也指向代理），代理按 Pod 地址
// 套用租户的出站规则加上平台仓库；资源、临时磁盘与时长都有上限。
const (
	// BuildNamespace 是构建 Pod 所在的命名空间（只放构建，不放实例）。
	BuildNamespace = "opengent-builds"
	// LabelBuild 标记构建的对象（值为构建 ID）；构建 Pod 不带 LabelInstance，不会被当作实例。
	LabelBuild = "opengent.io/build-id"

	// 构建 Pod 的容器名。
	// BuildContainerPrepare 是准备基础镜像和输入的受信容器名。
	BuildContainerPrepare = "prepare"
	// BuildContainerBuild 是运行用户构建步骤的非受信容器名。
	BuildContainerBuild = "build"
	// BuildContainerCheck 是校验并规范化构建产物的受信容器名。
	BuildContainerCheck = "check"
	// BuildContainerSmoke 是运行产物冒烟检查的非受信容器名。
	BuildContainerSmoke = "smoke"
	// BuildContainerScan 是离线漏洞扫描容器名。
	BuildContainerScan = "scan"
	// BuildContainerPublish 是发布结果的受信主容器名。
	BuildContainerPublish = "publish"

	// buildUID 是 rootless BuildKit 镜像中的用户（uid 1000）；受信步骤以同一用户运行，三者都能读写工作卷。
	buildUID = 1000
	// buildStateDir 是 BuildKit 的状态目录（放在有上限的 emptyDir 中）。
	buildStateDir = "/home/user/.local/share/buildkit"
	// stepEntrypoint 是 Operator 镜像中的可执行文件。
	stepEntrypoint = "/usr/local/bin/opengent-operator"

	// buildStepAllowance 是 build 之外各步骤（拉取基础镜像与漏洞库、检查、冒烟、扫描、推送）的时长余量：Pod 的
	// activeDeadlineSeconds = build 步骤上限 + 余量。
	buildStepAllowance = 45 * time.Minute
	// buildStartTimeout 是容器因镜像不可用、配置错误而不能启动时等待的时间，之后以 PREPARE_FAILED 结束。
	buildStartTimeout = 3 * time.Minute
	// buildScheduleTimeout 是 Pod 无法调度（容量、架构或 RuntimeClass 不满足）时等待的时间。
	buildScheduleTimeout = 10 * time.Minute
	// buildRetention 是结束的 ImageBuild 保留的时间：正常情况下隧道组件回报结果后立即删除；隧道组件中断时由调和器清理。
	buildRetention = time.Hour
)

// BuildName 返回构建对象的名称 cib-<ULID>（ImageBuild 与 Pod 同名）。
func BuildName(buildID string) (string, error) {
	u, err := ulidOf(buildID, "cib_")
	if err != nil {
		return "", err
	}
	return "cib-" + u, nil
}

// BuildSecretName 返回构建 Secret 的名称。
func BuildSecretName(buildID string) (string, error) {
	n, err := BuildName(buildID)
	if err != nil {
		return "", err
	}
	return n + "-input", nil
}

func buildLabels(buildID, tenantID string) map[string]string {
	return map[string]string{
		LabelManagedBy: ManagedBy, LabelComponent: "image-build", LabelBuild: buildID, LabelTenant: tenantID,
	}
}

// RenderBuildNamespace 渲染构建命名空间。rootless BuildKit 需要 Unconfined 的 seccomp / AppArmor（创建用户命名空间与挂载），
// 不满足 Pod Security baseline，因此命名空间为 privileged；能在其中创建 Pod 的只有 Operator / 平台（RBAC 只授予它们），
// Pod 的其他加固由渲染保证。
func RenderBuildNamespace() *corev1.Namespace {
	return &corev1.Namespace{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{Name: BuildNamespace, Labels: map[string]string{
			LabelManagedBy: ManagedBy, LabelComponent: "image-build",
			"pod-security.kubernetes.io/enforce": "privileged",
		}},
	}
}

// RenderBuildNetworkPolicy 渲染构建命名空间的 NetworkPolicy：选择命名空间中的全部 Pod，不允许任何入站；出站只允许出站代理
// （DNS、CONNECT、HTTP / HTTPS 透明入口）。在创建第一个构建 Pod 之前应用，Pod 从启动起就受限。
func RenderBuildNetworkPolicy() *networkingv1.NetworkPolicy {
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(p int32, proto *corev1.Protocol) networkingv1.NetworkPolicyPort {
		v := intstr.FromInt32(p)
		return networkingv1.NetworkPolicyPort{Port: &v, Protocol: proto}
	}
	return &networkingv1.NetworkPolicy{
		TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"},
		ObjectMeta: metav1.ObjectMeta{Name: BuildNamespace, Namespace: BuildNamespace, Labels: map[string]string{
			LabelManagedBy: ManagedBy, LabelComponent: "image-build",
		}},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Egress: []networkingv1.NetworkPolicyEgressRule{{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": SystemNamespace}},
					PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": EgressProxyApp}},
				}},
				Ports: []networkingv1.NetworkPolicyPort{
					port(EgressDNSPort, &udp), port(EgressDNSPort, &tcp), port(EgressConnectPort, &tcp),
					port(EgressHTTPPort, &tcp), port(EgressHTTPSPort, &tcp),
				},
			}},
		},
	}
}

// BuildInputs 是构建 Secret 的内容（隧道组件从 RunImageBuild 得到，不写日志）。
type BuildInputs struct {
	Spec      []byte
	PullToken string
	PushToken string
	// DBToken 是漏洞库在平台仓库时的拉取令牌；RescanToken 是重新扫描时产物仓库的拉取令牌。
	DBToken     string
	RescanToken string
	// Request 是 imagebuild.BuildRequest 的 JSON（限额、存储配额、漏洞库来源）。
	Request []byte
	// Nonce 是 publish 结果行的随机数。
	Nonce string
}

// RenderBuildSecret 渲染构建 Secret（属主引用由调用方在 ImageBuild 创建后设置）。
func RenderBuildSecret(ib *v1alpha1.ImageBuild, in BuildInputs) (*corev1.Secret, error) {
	name, err := BuildSecretName(ib.Spec.BuildID)
	if err != nil {
		return nil, err
	}
	return &corev1.Secret{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: BuildNamespace, Labels: buildLabels(ib.Spec.BuildID, ib.Spec.TenantID)},
		Type:       corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			imagebuild.InputSpec: in.Spec, imagebuild.InputPullToken: []byte(in.PullToken),
			imagebuild.InputPushToken: []byte(in.PushToken), imagebuild.InputNonce: []byte(in.Nonce),
			imagebuild.InputDBToken: []byte(in.DBToken), imagebuild.InputRescanToken: []byte(in.RescanToken),
			imagebuild.InputRequest: in.Request,
		},
	}, nil
}

var (
	platformPattern = regexp.MustCompile(`^linux/(amd64|arm64)$`)
	digestRef       = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	claimName       = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

// 冒烟与扫描步骤的上限（与 Docker 构建机相同）。
const (
	smokeTimeout = 3 * time.Minute
	scanTimeout  = 20 * time.Minute
	// trivyCache 是扫描容器的 Trivy 缓存目录（可写的 emptyDir；db、java-db 是指向只读漏洞库的链接）。
	trivyCache = "/trivy-cache"
	// trivyDBMount 是扫描容器中只读挂载漏洞库卷（prepare 写入的 db、java-db）的位置。
	trivyDBMount = "/trivy-db"
)

// BuildContainers 返回构建 Pod 中容器的执行顺序（最后一个是主容器 publish）：构建为 prepare → build → check → smoke →
// scan → publish，重新扫描为 prepare → scan → publish。
func BuildContainers(rescan bool) []string {
	if rescan {
		return []string{BuildContainerPrepare, BuildContainerScan, BuildContainerPublish}
	}
	return []string{BuildContainerPrepare, BuildContainerBuild, BuildContainerCheck, BuildContainerSmoke, BuildContainerScan, BuildContainerPublish}
}

func shellQuote(args []string) string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		out = append(out, "'"+strings.ReplaceAll(a, "'", `'\''`)+"'")
	}
	return strings.Join(out, " ")
}

// scanScript 在 Trivy 容器中运行离线扫描：总是以 0 退出（扫描失败不结束构建，由 publish 回报 ok = false），退出状态写到
// ScanDir/exit（没有漏洞库时为 nodb）。漏洞库卷整体只读挂载在 trivyDBMount，先在可写的缓存目录中链接 db、java-db（链接失败时
// 按没有漏洞库处理）；不用 subPath 挂载，因为 Kata 以块设备挂载 emptyDir（emptydir_mode = "block-plain"）时 subPath 指向主机上的空目录。
func scanScript() string {
	in := imagebuild.CheckedDir + "/" + imagebuild.CheckedTar
	out := imagebuild.ScanDir + "/" + imagebuild.ScanReport
	exit := imagebuild.ScanDir + "/" + imagebuild.ScanExit
	withJava := shellQuote(imagebuild.TrivyArgs(in, out, trivyCache, scanTimeout, true))
	noJava := shellQuote(imagebuild.TrivyArgs(in, out, trivyCache, scanTimeout, false))
	link := ""
	for _, kind := range []string{imagebuild.VulnDB.Kind, imagebuild.JavaDB.Kind} {
		link += "rm -rf " + trivyCache + "/" + kind + "; ln -s " + trivyDBMount + "/" + kind + " " + trivyCache + "/" + kind + "\n"
	}
	return link +
		"if [ ! -s " + trivyCache + "/db/trivy.db ]; then echo nodb > " + exit + "; exit 0; fi\n" +
		"if [ -s " + trivyCache + "/java-db/trivy-java.db ]; then trivy " + withJava + "; else trivy " + noJava + "; fi\n" +
		"echo $? > " + exit + "\nexit 0\n"
}

// RenderBuildPod 把 ImageBuild 渲染为一次性构建 Pod（纯函数）。
func RenderBuildPod(ib *v1alpha1.ImageBuild) (*corev1.Pod, error) {
	s := ib.Spec
	name, err := BuildName(s.BuildID)
	if err != nil {
		return nil, err
	}
	if !platformPattern.MatchString(s.Platform) {
		return nil, fmt.Errorf("unsupported platform %q", s.Platform)
	}
	if !digestRef.MatchString(s.BuilderImage) || !digestRef.MatchString(s.BaseImage) || !digestRef.MatchString(s.TrivyImage) {
		return nil, fmt.Errorf("builder, scanner and base images must be pinned by digest")
	}
	if s.RescanImage != "" && !digestRef.MatchString(s.RescanImage) {
		return nil, fmt.Errorf("the rescanned image must be pinned by digest")
	}
	if s.StepImage == "" || s.InputSecret == "" || s.TimeoutSeconds <= 0 {
		return nil, fmt.Errorf("step image, input secret and timeout are required")
	}
	if (s.BaseCacheClaim != "" && !claimName.MatchString(s.BaseCacheClaim)) || (s.TrivyCacheClaim != "" && !claimName.MatchString(s.TrivyCacheClaim)) {
		return nil, fmt.Errorf("cache PVC names must be DNS labels")
	}
	if ib.Namespace != "" && ib.Namespace != BuildNamespace {
		return nil, fmt.Errorf("image build %s is in namespace %s, want %s", s.BuildID, ib.Namespace, BuildNamespace)
	}
	rescan := s.RescanImage != ""
	if !rescan && (s.PushRepository == "" || s.PushTag == "") {
		return nil, fmt.Errorf("the push repository and tag are required")
	}
	f, t := false, true
	uid := int64(buildUID)
	grace := int64(10)
	deadline := int64(s.TimeoutSeconds) + int64(buildStepAllowance/time.Second)
	disk := *resource.NewQuantity(s.Resources.DiskBytes, resource.BinarySI)
	emptyDir := func(name string) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &disk}}}
	}
	secretItems := func(name string, keys ...string) corev1.Volume {
		items := make([]corev1.KeyToPath, 0, len(keys))
		for _, k := range keys {
			items = append(items, corev1.KeyToPath{Key: k, Path: k})
		}
		mode := int32(0o440)
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: s.InputSecret, Items: items, DefaultMode: &mode,
		}}}
	}
	mount := func(vol, path string, ro bool) corev1.VolumeMount {
		return corev1.VolumeMount{Name: vol, MountPath: path, ReadOnly: ro}
	}
	stepSecurity := &corev1.SecurityContext{
		AllowPrivilegeEscalation: &f, ReadOnlyRootFilesystem: &t, RunAsNonRoot: &t,
		Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
	limits := func(cpuMillis, memBytes int64) corev1.ResourceRequirements {
		return corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU: *resource.NewMilliQuantity(cpuMillis, resource.DecimalSI), corev1.ResourceMemory: *resource.NewQuantity(memBytes, resource.BinarySI),
			},
		}
	}
	var env []corev1.EnvVar
	if s.EgressProxy != "" {
		env = append(env, corev1.EnvVar{Name: imagebuild.EnvProxy, Value: net.JoinHostPort(s.EgressProxy, strconv.Itoa(EgressConnectPort))})
	}
	cpu := *resource.NewMilliQuantity(s.Resources.CPUMillis, resource.DecimalSI)
	mem := *resource.NewQuantity(s.Resources.MemoryBytes, resource.BinarySI)
	// rootless BuildKit 需要创建用户命名空间（newuidmap 是 setuid 程序，不能禁止提权），默认 seccomp / AppArmor 禁止
	// unshare 与 mount；放宽只作用于 build 与 smoke 两个容器（与 Docker 构建机相同）。多租户部署时 Pod 运行在 gVisor / Kata
	// 中，放宽的系统调用只到达沙箱内核。这两个容器都不挂载构建 Secret。
	buildkitSecurity := &corev1.SecurityContext{
		RunAsNonRoot:   &t,
		Capabilities:   &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: []corev1.Capability{"SETUID", "SETGID"}},
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined},
	}
	buildkitEnv := []corev1.EnvVar{{Name: "BUILDKITD_FLAGS", Value: "--oci-worker-no-process-sandbox"}}
	ociRef := func(alias, dir string) string {
		// 镜像的 manifest digest 由受信步骤写出（基础镜像按架构解析后才知道）。
		return `--opt "context:` + alias + `=oci-layout://` + alias + `@$(cat ` + dir + "/" + imagebuild.Digest + `)"`
	}
	buildArgs := strings.Join([]string{
		"exec buildctl-daemonless.sh build --frontend dockerfile.v0",
		"--local context=" + imagebuild.WorkDir + "/" + imagebuild.WorkContext,
		"--local dockerfile=" + imagebuild.WorkDir + "/" + imagebuild.WorkContext,
		"--oci-layout base=" + imagebuild.BaseDir + "/" + imagebuild.Layout,
		ociRef("base", imagebuild.BaseDir),
		"--opt platform=" + s.Platform,
		"--output type=oci,dest=" + imagebuild.WorkDir + "/" + imagebuild.WorkOut + "/" + imagebuild.OutputFile,
		"--progress plain",
	}, " ")
	smokeArgs := strings.Join([]string{
		"exec timeout " + strconv.Itoa(int(smokeTimeout/time.Second)) + " buildctl-daemonless.sh build --frontend dockerfile.v0",
		"--local context=" + imagebuild.CheckedDir + "/" + imagebuild.SmokeDir,
		"--local dockerfile=" + imagebuild.CheckedDir + "/" + imagebuild.SmokeDir,
		"--oci-layout smoke=" + imagebuild.CheckedDir + "/" + imagebuild.Layout,
		ociRef("smoke", imagebuild.CheckedDir),
		"--opt platform=" + s.Platform,
		"--progress plain",
	}, " ")
	stepArgs := func(step string, extra ...string) []string {
		return append([]string{"build-step", step, "--platform=" + s.Platform}, extra...)
	}
	prepareArgs := stepArgs("prepare", "--base-image="+s.BaseImage, "--dockerfile-sha256="+s.DockerfileSHA256)
	if s.BaseCacheClaim != "" {
		prepareArgs = append(prepareArgs, "--base-cache=/base-cache")
	}
	if s.TrivyCacheClaim != "" {
		prepareArgs = append(prepareArgs, "--trivy-cache="+imagebuild.TrivyDir)
	}
	prepare := corev1.Container{
		Name: BuildContainerPrepare, Image: s.StepImage, Command: []string{stepEntrypoint},
		Args: prepareArgs,
		Env:  env, Resources: limits(1000, 1<<30), SecurityContext: stepSecurity,
		VolumeMounts: []corev1.VolumeMount{
			mount("work", imagebuild.WorkDir, false), mount("base", imagebuild.BaseDir, false), mount("trivy-db", imagebuild.TrivyDir, false),
			mount("checked", imagebuild.CheckedDir, false), mount("prepare-input", imagebuild.InputDir, true),
		},
	}
	build := corev1.Container{
		Name: BuildContainerBuild, Image: s.BuilderImage, Command: []string{"/bin/sh", "-c", buildArgs}, Env: buildkitEnv,
		Resources: corev1.ResourceRequirements{
			Limits:   corev1.ResourceList{corev1.ResourceCPU: cpu, corev1.ResourceMemory: mem, corev1.ResourceEphemeralStorage: disk},
			Requests: corev1.ResourceList{corev1.ResourceCPU: cpu, corev1.ResourceMemory: mem},
		},
		SecurityContext: buildkitSecurity,
		VolumeMounts: []corev1.VolumeMount{
			mount("work", imagebuild.WorkDir, false), mount("base", imagebuild.BaseDir, true), mount("buildkit-state", buildStateDir, false),
		},
	}
	checkC := corev1.Container{
		Name: BuildContainerCheck, Image: s.StepImage, Command: []string{stepEntrypoint},
		Args:      stepArgs("check", "--max-output-bytes="+strconv.FormatInt(s.Resources.DiskBytes, 10)),
		Resources: limits(1000, 2<<30), SecurityContext: stepSecurity,
		VolumeMounts: []corev1.VolumeMount{
			mount("work", imagebuild.WorkDir, true), mount("base", imagebuild.BaseDir, true), mount("checked", imagebuild.CheckedDir, false),
			mount("scratch", imagebuild.ScratchDir, false), mount("check-input", imagebuild.InputDir, true),
		},
	}
	if s.BaseCacheClaim != "" {
		prepare.VolumeMounts = append(prepare.VolumeMounts, mount("base-cache", "/base-cache", false))
		build.VolumeMounts = append(build.VolumeMounts, mount("base-cache", "/base-cache", true))
		checkC.VolumeMounts = append(checkC.VolumeMounts, mount("base-cache", "/base-cache", true))
	}
	smoke := corev1.Container{
		Name: BuildContainerSmoke, Image: s.BuilderImage, Command: []string{"/bin/sh", "-c", smokeArgs}, Env: buildkitEnv,
		Resources: corev1.ResourceRequirements{
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi"), corev1.ResourceEphemeralStorage: disk},
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("256Mi")},
		},
		SecurityContext: buildkitSecurity,
		VolumeMounts:    []corev1.VolumeMount{mount("checked", imagebuild.CheckedDir, true), mount("smoke-state", buildStateDir, false)},
	}
	scan := corev1.Container{
		Name: BuildContainerScan, Image: s.TrivyImage, Command: []string{"/bin/sh", "-c", scanScript()},
		Env:       []corev1.EnvVar{{Name: "HOME", Value: "/tmp"}},
		Resources: limits(1000, 2<<30), SecurityContext: stepSecurity,
		VolumeMounts: []corev1.VolumeMount{
			mount("checked", imagebuild.CheckedDir, true), mount("scan", imagebuild.ScanDir, false),
			mount("trivy-cache", trivyCache, false), mount("scan-tmp", "/tmp", false), mount("trivy-db", trivyDBMount, true),
		},
	}
	publishArgs := stepArgs("publish")
	if !rescan {
		publishArgs = append(publishArgs, "--repository="+s.PushRepository, "--tag="+s.PushTag)
	}
	publish := corev1.Container{
		Name: BuildContainerPublish, Image: s.StepImage, Command: []string{stepEntrypoint}, Args: publishArgs,
		Env: env, Resources: limits(1000, 1<<30), SecurityContext: stepSecurity,
		VolumeMounts: []corev1.VolumeMount{
			mount("checked", imagebuild.CheckedDir, true), mount("scan", imagebuild.ScanDir, true), mount("trivy-db", imagebuild.TrivyDir, true),
			mount("publish-input", imagebuild.InputDir, true),
		},
	}
	inits := []corev1.Container{prepare, build, checkC, smoke, scan}
	volumes := []corev1.Volume{
		emptyDir("work"), emptyDir("base"), emptyDir("buildkit-state"), emptyDir("checked"), emptyDir("scratch"),
		emptyDir("smoke-state"), emptyDir("trivy-db"), emptyDir("trivy-cache"), emptyDir("scan-tmp"), emptyDir("scan"),
		secretItems("prepare-input", imagebuild.InputSpec, imagebuild.InputPullToken, imagebuild.InputDBToken, imagebuild.InputRescanToken, imagebuild.InputRequest),
		secretItems("check-input", imagebuild.InputSpec, imagebuild.InputRequest),
		secretItems("publish-input", imagebuild.InputPushToken, imagebuild.InputNonce, imagebuild.InputRequest),
	}
	if s.BaseCacheClaim != "" {
		volumes = append(volumes, corev1.Volume{Name: "base-cache", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: s.BaseCacheClaim}}})
	}
	if s.TrivyCacheClaim != "" {
		for i := range volumes {
			if volumes[i].Name == "trivy-db" {
				volumes[i].VolumeSource = corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: s.TrivyCacheClaim}}
				break
			}
		}
	}
	if rescan {
		inits = []corev1.Container{prepare, scan}
		volumes = []corev1.Volume{
			emptyDir("work"), emptyDir("base"), emptyDir("checked"), emptyDir("trivy-db"), emptyDir("trivy-cache"), emptyDir("scan-tmp"), emptyDir("scan"),
			secretItems("prepare-input", imagebuild.InputSpec, imagebuild.InputPullToken, imagebuild.InputDBToken, imagebuild.InputRescanToken, imagebuild.InputRequest),
			secretItems("publish-input", imagebuild.InputPushToken, imagebuild.InputNonce, imagebuild.InputRequest),
		}
		if s.BaseCacheClaim != "" {
			volumes = append(volumes, corev1.Volume{Name: "base-cache", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: s.BaseCacheClaim}}})
		}
		if s.TrivyCacheClaim != "" {
			for i := range volumes {
				if volumes[i].Name == "trivy-db" {
					volumes[i].VolumeSource = corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: s.TrivyCacheClaim}}
					break
				}
			}
		}
	}
	_, arch, _ := strings.Cut(s.Platform, "/")
	annotations := map[string]string{}
	if !rescan {
		// K8s 1.30 之前只认注解（字段在 1.30 引入，之后注解仍然有效）。
		annotations["container.apparmor.security.beta.kubernetes.io/"+BuildContainerBuild] = "unconfined"
		annotations["container.apparmor.security.beta.kubernetes.io/"+BuildContainerSmoke] = "unconfined"
	}
	pod := &corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: BuildNamespace, Labels: buildLabels(s.BuildID, s.TenantID), Annotations: annotations,
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			ActiveDeadlineSeconds:         &deadline,
			TerminationGracePeriodSeconds: &grace,
			AutomountServiceAccountToken:  &f,
			EnableServiceLinks:            &f,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsUser: &uid, RunAsGroup: &uid, FSGroup: &uid, RunAsNonRoot: &t,
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			NodeSelector:   map[string]string{"kubernetes.io/os": "linux", "kubernetes.io/arch": arch},
			InitContainers: inits,
			Containers:     []corev1.Container{publish},
			Volumes:        volumes,
		},
	}
	if s.RuntimeClassName != "" {
		pod.Spec.RuntimeClassName = &s.RuntimeClassName
	}
	if s.EgressProxy != "" {
		pod.Spec.DNSPolicy = corev1.DNSNone
		pod.Spec.DNSConfig = &corev1.PodDNSConfig{Nameservers: []string{s.EgressProxy}, Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: ptr("1")}}}
	}
	return pod, nil
}

// BuildObservation 是由构建 Pod 推导出的状态。
type BuildObservation struct {
	Phase, Code, Message string
	// DeletePod 表示调和器应删除 Pod（超时、不能启动）。
	DeletePod bool
	// Requeue 是进行中时下次检查的间隔。
	Requeue time.Duration
}

// Finished 报告阶段是否为结束状态。
func (o BuildObservation) Finished() bool { return domain.BuildFinished(o.Phase) }

func buildFailed(code, format string, args ...any) BuildObservation {
	return BuildObservation{Phase: domain.BuildFailed, Code: code, Message: fmt.Sprintf(format, args...)}
}

func containerStatus(statuses []corev1.ContainerStatus, name string) *corev1.ContainerStatus {
	for i := range statuses {
		if statuses[i].Name == name {
			return &statuses[i]
		}
	}
	return nil
}

func stepOutcome(cs *corev1.ContainerStatus, defaultCode string) BuildObservation {
	term := cs.State.Terminated
	if o, ok := imagebuild.ParseStepOutcome(term.Message); ok && o.Phase != "ok" && domain.BuildFinished(o.Phase) && o.Code != "" {
		return BuildObservation{Phase: o.Phase, Code: truncateText(o.Code, 64), Message: truncateText(o.Message, 500)}
	}
	if term.Reason == "OOMKilled" {
		return buildFailed(defaultCode, "the %s step ran out of memory", cs.Name)
	}
	return buildFailed(defaultCode, "the %s step exited with status %d", cs.Name, term.ExitCode)
}

func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// failedContainer 由失败的容器推导结果。只信任受信容器（prepare / check / publish）的终止消息；build 与 smoke（不可信）
// 只看退出码与 OOM。
func failedContainer(cs *corev1.ContainerStatus) BuildObservation {
	term := cs.State.Terminated
	switch cs.Name {
	case BuildContainerPrepare:
		return stepOutcome(cs, domain.BuildErrPrepareFailed)
	case BuildContainerBuild:
		if term.Reason == "OOMKilled" {
			return buildFailed(domain.BuildErrFailed, "the build ran out of memory")
		}
		return buildFailed(domain.BuildErrFailed, "a build command failed; see the build log")
	case BuildContainerSmoke:
		if term.Reason == "OOMKilled" {
			return buildFailed(domain.BuildErrSmokeFailed, "the smoke checks could not run")
		}
		return BuildObservation{Phase: domain.BuildRejected, Code: domain.BuildErrSmokeFailed, Message: "the smoke checks failed; see the build log"}
	case BuildContainerScan:
		return buildFailed(domain.BuildErrPublishFailed, "the scan step failed")
	}
	return stepOutcome(cs, domain.BuildErrPublishFailed)
}

// ObserveBuild 由构建 Pod（可能为 nil）推导构建状态。build 步骤超过 TimeoutSeconds、容器不能启动或 Pod 无法调度时返回失败
// 并要求删除 Pod。
func ObserveBuild(ib *v1alpha1.ImageBuild, pod *corev1.Pod, now time.Time) BuildObservation {
	if pod == nil {
		return BuildObservation{Phase: domain.BuildPreparing, Requeue: pendingRequeue}
	}
	st := pod.Status
	order := BuildContainers(ib.Spec.RescanImage != "")
	status := func(name string) *corev1.ContainerStatus {
		if name == BuildContainerPublish {
			return containerStatus(st.ContainerStatuses, name)
		}
		return containerStatus(st.InitContainerStatuses, name)
	}
	switch st.Phase {
	case corev1.PodSucceeded:
		return BuildObservation{Phase: domain.BuildBuilt}
	case corev1.PodFailed:
		switch st.Reason {
		case "DeadlineExceeded":
			return buildFailed(domain.BuildErrTimeout, "the build exceeded its time limit")
		case "Evicted":
			return buildFailed(domain.BuildErrFailed, "the build exceeded its disk or memory limit and was evicted")
		}
		for _, name := range order {
			if cs := status(name); cs != nil && cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
				return failedContainer(cs)
			}
		}
		return buildFailed(domain.BuildErrFailed, "the build pod failed: %s", truncateText(st.Reason+" "+st.Message, 400))
	}
	age := now.Sub(pod.CreationTimestamp.Time)
	for _, c := range st.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable && age > buildScheduleTimeout {
			o := buildFailed(domain.BuildErrPrepareFailed, "no node in the cluster can run the build: %s", truncateText(c.Message, 300))
			o.DeletePod = true
			return o
		}
	}
	all := append(append([]corev1.ContainerStatus{}, st.InitContainerStatuses...), st.ContainerStatuses...)
	for _, cs := range all {
		w := cs.State.Waiting
		if w == nil || !podFailureReasons[w.Reason] {
			continue
		}
		if w.Reason == "InvalidImageName" || age > buildStartTimeout {
			o := buildFailed(domain.BuildErrPrepareFailed, "the build machine cannot start the %s step: %s", cs.Name, w.Reason)
			o.DeletePod = true
			return o
		}
	}
	// 当前阶段取最后一个已启动的容器。
	out := BuildObservation{Phase: domain.BuildPreparing, Requeue: pendingRequeue}
	for i, name := range order {
		cs := status(name)
		if cs == nil || (cs.State.Running == nil && cs.State.Terminated == nil) {
			continue
		}
		next := ""
		if cs.State.Terminated != nil && i+1 < len(order) {
			next = order[i+1] // 已结束：下一个容器即将启动
		}
		out.Phase = phaseOf(name, ib.Spec.RescanImage != "")
		if next != "" {
			out.Phase = phaseOf(next, ib.Spec.RescanImage != "")
		}
		if name == BuildContainerBuild && cs.State.Running != nil {
			left := time.Duration(ib.Spec.TimeoutSeconds)*time.Second - now.Sub(cs.State.Running.StartedAt.Time)
			if left <= 0 {
				o := buildFailed(domain.BuildErrTimeout, "the build step exceeded %s", time.Duration(ib.Spec.TimeoutSeconds)*time.Second)
				o.DeletePod = true
				return o
			}
			out.Requeue = min(pendingRequeue, left)
		}
	}
	return out
}

// phaseOf 返回容器对应的构建阶段（重新扫描只有 preparing 与 scanning）。
func phaseOf(container string, rescan bool) string {
	switch container {
	case BuildContainerPrepare:
		return domain.BuildPreparing
	case BuildContainerBuild:
		return domain.BuildBuilding
	case BuildContainerPublish:
		if rescan {
			return domain.BuildScanning
		}
		return domain.BuildPublishing
	}
	return domain.BuildScanning
}

// buildFinishedLongAgo 报告结束的构建是否已超过保留时间（隧道组件没有删除它）。
func buildFinishedLongAgo(ib *v1alpha1.ImageBuild, now time.Time) bool {
	if ib.Status.FinishedAt != nil {
		return now.Sub(ib.Status.FinishedAt.Time) > buildRetention
	}
	// 没有结束时间（调和器从未运行或状态丢失）：按 Pod 的最长存活时间加保留时间判断。
	limit := time.Duration(ib.Spec.TimeoutSeconds)*time.Second + buildStepAllowance + buildRetention
	return now.Sub(ib.CreationTimestamp.Time) > limit
}
