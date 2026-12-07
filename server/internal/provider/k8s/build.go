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

// 构建流水线：prepare/check/publish 受信，build/smoke 不受信（无构建 Secret、对受信产物只读）；网络仅通出站代理。
const (
	BuildNamespace = "opengent-builds"
	// 构建 Pod 不带 LabelInstance，避免混入实例对账。
	LabelBuild = "opengent.io/build-id"

	BuildContainerPrepare = "prepare"
	BuildContainerBuild   = "build"
	BuildContainerCheck   = "check"
	BuildContainerSmoke   = "smoke"
	BuildContainerScan    = "scan"
	BuildContainerPublish = "publish"

	// 与 rootless BuildKit 用户（uid 1000）一致，保证各步骤共读写工作卷。
	buildUID       = 1000
	buildStateDir  = "/home/user/.local/share/buildkit"
	stepEntrypoint = "/usr/local/bin/opengent-operator"

	buildStepAllowance   = 45 * time.Minute
	buildStartTimeout    = 3 * time.Minute
	buildScheduleTimeout = 10 * time.Minute
	buildRetention       = time.Hour
)

func BuildName(buildID string) (string, error) {
	u, err := ulidOf(buildID, "cib_")
	if err != nil {
		return "", err
	}
	return "cib-" + u, nil
}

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

// rootless BuildKit 需 unconfined seccomp/AppArmor（不满足 baseline），须用 privileged；RBAC 仅允许 Operator/平台建 Pod。
func RenderBuildNamespace() *corev1.Namespace {
	return &corev1.Namespace{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{Name: BuildNamespace, Labels: map[string]string{
			LabelManagedBy: ManagedBy, LabelComponent: "image-build",
			"pod-security.kubernetes.io/enforce": "privileged",
		}},
	}
}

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

// 构建 Secret 内容（含令牌，不得写入日志）。
type BuildInputs struct {
	Spec        []byte
	PullToken   string
	PushToken   string
	DBToken     string
	RescanToken string
	Request     []byte
	Nonce       string
}

// 属主引用需由调用方在 ImageBuild 创建后补充。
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

const (
	smokeTimeout = 3 * time.Minute
	scanTimeout  = 20 * time.Minute
	trivyCache   = "/trivy-cache"
	trivyDBMount = "/trivy-db"
)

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

// 始终以 0 退出并把状态写至 ScanDir/exit，由 publish 回报 ok=false；
// 禁用 subPath 改为挂载整卷后建软链：Kata emptydir_mode="block-plain" 下 subPath 指向空宿主机目录。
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
	// rootless BuildKit 需 userns/mount（newuidmap 为 setuid，不能禁提权），须放宽 seccomp/AppArmor；多租户受 gVisor/Kata 隔离且无构建 Secret。
	buildkitSecurity := &corev1.SecurityContext{
		RunAsNonRoot:   &t,
		Capabilities:   &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: []corev1.Capability{"SETUID", "SETGID"}},
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined},
	}
	buildkitEnv := []corev1.EnvVar{{Name: "BUILDKITD_FLAGS", Value: "--oci-worker-no-process-sandbox"}}
	ociRef := func(alias, dir string) string {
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

type BuildObservation struct {
	Phase, Code, Message string
	DeletePod            bool
	Requeue              time.Duration
}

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

// 仅信任受信容器的终止消息；build/smoke 不可信，只看退出码与 OOM。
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
	out := BuildObservation{Phase: domain.BuildPreparing, Requeue: pendingRequeue}
	for i, name := range order {
		cs := status(name)
		if cs == nil || (cs.State.Running == nil && cs.State.Terminated == nil) {
			continue
		}
		next := ""
		if cs.State.Terminated != nil && i+1 < len(order) {
			next = order[i+1]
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

func buildFinishedLongAgo(ib *v1alpha1.ImageBuild, now time.Time) bool {
	if ib.Status.FinishedAt != nil {
		return now.Sub(ib.Status.FinishedAt.Time) > buildRetention
	}
	limit := time.Duration(ib.Spec.TimeoutSeconds)*time.Second + buildStepAllowance + buildRetention
	return now.Sub(ib.CreationTimestamp.Time) > limit
}
