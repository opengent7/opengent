//go:build integration

// K8s / K3s 构建机（自定义镜像 CI7a）：资源池中的 kubernetes 目标设为构建机后，控制面经隧道把构建派发给集群的隧道组件
// （真实的 operator.Agent）；集群用 simulatedKubelet 代替：按调和器渲染的构建 Pod 参数运行真实的受信步骤（prepare / publish，
// 读取隧道组件写入构建 Secret 的令牌），build 步骤由 fake 产物代替。验证：派发到 K8s 构建机、令牌只经构建 Secret 交给受信
// 步骤、产物推送到真实 Distribution 仓库的 staging 标签、日志与阶段回报、超级管理员才能设置角色。
package test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	corev1 "k8s.io/api/core/v1"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/imagebuild"
	"github.com/opengent7/opengent/server/internal/operator"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// simulatedKubelet 实现 operator.BuildCluster：Start 后按渲染出的 Pod 依次运行各容器——受信步骤（prepare / check / publish）
// 是真实的 imagebuild.RunStep，build、smoke 与 scan 由 fake 代替（scan 按 critical 生成报告）——把阶段写入 ImageBuild 的状态，
// 容器输出作为日志。卷映射为临时目录。与真实集群一样按构建 ID 区分构建：同一数据库中其他测试留下的排队构建也会派发到本
// 构建机（与本测试的构建同时进行），这些构建（不是 tenant 的）在创建时失败，不占用构建机。
type simulatedKubelet struct {
	mu       sync.Mutex
	builds   map[string]*simulatedBuild
	tenant   string
	dir      string
	t        *testing.T
	critical atomic.Bool
	noDB     atomic.Bool
}

// simulatedBuild 是一次构建在集群中的状态（受 simulatedKubelet.mu 保护）。
type simulatedBuild struct {
	ib     *v1alpha1.ImageBuild
	pod    *corev1.Pod
	logs   map[string]*bytes.Buffer
	inputs k8s.BuildInputs
	argsOf map[string][]string
}

func (k *simulatedKubelet) Start(ctx context.Context, ib *v1alpha1.ImageBuild, in k8s.BuildInputs) error {
	if ib.Spec.TenantID != k.tenant {
		return fmt.Errorf("build %s belongs to another test", ib.Spec.BuildID)
	}
	pod, err := k8s.RenderBuildPod(ib)
	if err != nil {
		return err
	}
	pod.Status.Phase = corev1.PodPending
	b := &simulatedBuild{ib: ib.DeepCopy(), pod: pod, inputs: in, logs: map[string]*bytes.Buffer{}, argsOf: map[string][]string{}}
	k.mu.Lock()
	if k.builds == nil {
		k.builds = map[string]*simulatedBuild{}
	}
	if _, ok := k.builds[ib.Spec.BuildID]; ok {
		k.mu.Unlock()
		return fmt.Errorf("build %s already exists", ib.Spec.BuildID)
	}
	k.builds[ib.Spec.BuildID] = b
	k.mu.Unlock()
	go k.run(context.WithoutCancel(ctx), b) // Pod 的生命周期独立于创建请求
	return nil
}

// build 返回构建的状态快照（ImageBuild、输入与各容器的参数）。
func (k *simulatedKubelet) build(id string) (*v1alpha1.ImageBuild, k8s.BuildInputs, map[string][]string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	b := k.builds[id]
	if b == nil {
		k.t.Fatalf("build %s did not run on the K8s builder", id)
	}
	args := map[string][]string{}
	for c, a := range b.argsOf {
		args[c] = a
	}
	return b.ib.DeepCopy(), b.inputs, args
}

func (k *simulatedKubelet) setStatus(b *simulatedBuild, phase, code, msg string, mutate func(*corev1.PodStatus)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	b.ib.Status.Phase, b.ib.Status.Code, b.ib.Status.Message = phase, code, msg
	if mutate != nil {
		mutate(&b.pod.Status)
	}
}

func (k *simulatedKubelet) setContainer(b *simulatedBuild, name string, state corev1.ContainerState) {
	k.mu.Lock()
	defer k.mu.Unlock()
	list := &b.pod.Status.InitContainerStatuses
	if name == k8s.BuildContainerPublish {
		list = &b.pod.Status.ContainerStatuses
	}
	for i := range *list {
		if (*list)[i].Name == name {
			(*list)[i].State = state
			return
		}
	}
	*list = append(*list, corev1.ContainerStatus{Name: name, State: state})
}

func (k *simulatedKubelet) run(ctx context.Context, b *simulatedBuild) {
	root := filepath.Join(k.dir, b.ib.Spec.BuildID)
	dirs := map[string]string{}
	for _, d := range []string{"input", "work", "base", "checked", "trivy", "scan", "scratch"} {
		dirs[d] = filepath.Join(root, d)
		_ = os.MkdirAll(dirs[d], 0o700)
	}
	for key, v := range map[string][]byte{
		imagebuild.InputSpec: b.inputs.Spec, imagebuild.InputPullToken: []byte(b.inputs.PullToken),
		imagebuild.InputPushToken: []byte(b.inputs.PushToken), imagebuild.InputNonce: []byte(b.inputs.Nonce),
		imagebuild.InputDBToken: []byte(b.inputs.DBToken), imagebuild.InputRescanToken: []byte(b.inputs.RescanToken),
		imagebuild.InputRequest: b.inputs.Request,
	} {
		_ = os.WriteFile(filepath.Join(dirs["input"], key), v, 0o600)
	}
	k.mu.Lock()
	containers := append(append([]corev1.Container{}, b.pod.Spec.InitContainers...), b.pod.Spec.Containers...)
	k.mu.Unlock()
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	for _, c := range containers {
		buf := &bytes.Buffer{}
		k.mu.Lock()
		b.logs[c.Name], b.argsOf[c.Name] = buf, c.Args
		k.mu.Unlock()
		k.setContainer(b, c.Name, running)
		phase := map[string]string{
			k8s.BuildContainerPrepare: domain.BuildPreparing, k8s.BuildContainerBuild: domain.BuildBuilding, k8s.BuildContainerPublish: domain.BuildPublishing,
		}[c.Name]
		if phase == "" || (phase == domain.BuildPublishing && b.ib.Spec.RescanImage != "") {
			phase = domain.BuildScanning
		}
		k.setStatus(b, phase, "", "", nil)
		w := &lockedWriter{mu: &k.mu, w: buf}
		code := 0
		switch c.Name {
		case k8s.BuildContainerBuild:
			if err := k.fakeBuild(dirs, w); err != nil {
				k.t.Errorf("fake build: %v", err)
				code = 1
			}
		case k8s.BuildContainerSmoke:
			_, _ = fmt.Fprintf(w, "#4 [smoke] ok   t3: 1.0.0\n")
		case k8s.BuildContainerScan:
			if err := k.fakeScan(dirs); err != nil {
				k.t.Errorf("fake scan: %v", err)
			}
		default: // 受信步骤：真实执行，卷换成临时目录
			args := append(append([]string(nil), c.Args[1:]...), "--input="+dirs["input"], "--work="+dirs["work"], "--base="+dirs["base"],
				"--checked="+dirs["checked"], "--trivy="+dirs["trivy"], "--scan="+dirs["scan"], "--scratch="+dirs["scratch"],
				"--termination-log="+filepath.Join(root, c.Name+".termination"), "--registry-wait=0s")
			code = imagebuild.RunStep(ctx, args, w)
		}
		raw, _ := os.ReadFile(filepath.Join(root, c.Name+".termination")) //nolint:gosec // 测试临时目录
		k.setContainer(b, c.Name, corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: int32(code), Message: string(raw)}})
		if code != 0 {
			k.mu.Lock()
			b.pod.Status.Phase = corev1.PodFailed
			pod := b.pod.DeepCopy()
			ib := b.ib.DeepCopy()
			k.mu.Unlock()
			o := k8s.ObserveBuild(ib, pod, time.Now())
			k.setStatus(b, o.Phase, o.Code, o.Message, nil)
			return
		}
	}
	k.setStatus(b, domain.BuildBuilt, "", "", func(s *corev1.PodStatus) { s.Phase = corev1.PodSucceeded })
}

// fakeBuild 代替不可信的 build 容器：在 prepare 写出的基础镜像上追加一层，按 BuildKit 的 --output type=oci 写出 tar。
func (k *simulatedKubelet) fakeBuild(dirs map[string]string, log io.Writer) error {
	_, _ = fmt.Fprintf(log, "#1 [internal] load build definition from Dockerfile\n#2 RUN apt-get install postgresql-client\n")
	digest, err := os.ReadFile(filepath.Join(dirs["base"], imagebuild.Digest)) //nolint:gosec // 测试临时目录
	if err != nil {
		return err
	}
	idx, err := layout.ImageIndexFromPath(filepath.Join(dirs["base"], imagebuild.Layout))
	if err != nil {
		return err
	}
	h, _ := v1.NewHash(string(digest))
	base, err := idx.Image(h)
	if err != nil {
		return err
	}
	l, _ := random.Layer(4096, "application/vnd.oci.image.layer.v1.tar+gzip")
	img, err := mutate.AppendLayers(base, l)
	if err != nil {
		return err
	}
	lp, err := layout.Write(filepath.Join(dirs["scratch"], "fake-oci"), empty.Index)
	if err != nil {
		return err
	}
	if err := lp.AppendImage(img); err != nil {
		return err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	root := string(lp)
	if err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		b, err := os.ReadFile(p) //nolint:gosec // 测试文件
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(b)
		return err
	}); err != nil {
		return err
	}
	_ = tw.Close()
	_ = os.RemoveAll(filepath.Join(dirs["scratch"], "fake-oci"))
	return os.WriteFile(filepath.Join(dirs["work"], imagebuild.WorkOut, imagebuild.OutputFile), buf.Bytes(), 0o600)
}

// fakeScan 代替 Trivy 容器：读取 check 写出的 docker-archive，critical 时新增层（最后一层）中有一个有修复版本的 CRITICAL
// 漏洞；基础层中总有一个（不阻断）。
func (k *simulatedKubelet) fakeScan(dirs map[string]string) error {
	if _, err := os.Stat(filepath.Join(dirs["trivy"], "db", "trivy.db")); err != nil || k.noDB.Load() {
		return os.WriteFile(filepath.Join(dirs["scan"], imagebuild.ScanExit), []byte("nodb\n"), 0o600)
	}
	img, err := tarball.ImageFromPath(filepath.Join(dirs["checked"], imagebuild.CheckedTar), nil)
	if err != nil {
		return err
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return err
	}
	diffs := cfg.RootFS.DiffIDs
	vulns := []any{map[string]any{
		"VulnerabilityID": "CVE-2011-3374", "PkgName": "apt", "InstalledVersion": "3.0.3", "Severity": "CRITICAL", "FixedVersion": "3.1",
		"Layer": map[string]any{"DiffID": diffs[0].String()},
	}}
	if k.critical.Load() {
		vulns = append(vulns, map[string]any{
			"VulnerabilityID": "CVE-2019-10744", "PkgName": "lodash", "InstalledVersion": "4.17.11", "FixedVersion": "4.17.12",
			"Severity": "CRITICAL", "Status": "fixed", "Layer": map[string]any{"DiffID": diffs[len(diffs)-1].String()},
		})
	}
	raw, _ := json.Marshal(map[string]any{"Results": []any{map[string]any{"Target": "Node.js", "Type": "node-pkg", "Vulnerabilities": vulns}}})
	if err := os.WriteFile(filepath.Join(dirs["scan"], imagebuild.ScanReport), raw, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dirs["scan"], imagebuild.ScanExit), []byte("0\n"), 0o600)
}

func (k *simulatedKubelet) Get(_ context.Context, id string) (*v1alpha1.ImageBuild, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if b := k.builds[id]; b != nil {
		return b.ib.DeepCopy(), nil
	}
	return nil, nil
}

func (k *simulatedKubelet) Pod(_ context.Context, id string) (*corev1.Pod, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if b := k.builds[id]; b != nil {
		return b.pod.DeepCopy(), nil
	}
	return nil, nil
}

// Logs 与 kubelet 相同，从头给出容器的输出：follow 时随输出增长继续给出，容器结束且读完后 EOF；否则只给出当前的输出。
func (k *simulatedKubelet) Logs(ctx context.Context, id, container string, follow bool) (io.ReadCloser, error) {
	k.mu.Lock()
	b := k.builds[id]
	var buf *bytes.Buffer
	if b != nil {
		buf = b.logs[container]
	}
	k.mu.Unlock()
	if buf == nil {
		return nil, fmt.Errorf("container %q in build %s is not running", container, id)
	}
	return io.NopCloser(&simulatedLogStream{ctx: ctx, k: k, b: b, container: container, buf: buf, follow: follow}), nil
}

type simulatedLogStream struct {
	ctx       context.Context // 读取的生命周期，与真实的日志流相同
	k         *simulatedKubelet
	b         *simulatedBuild
	container string
	buf       *bytes.Buffer
	follow    bool
	off       int
}

func (s *simulatedLogStream) Read(p []byte) (int, error) {
	for {
		s.k.mu.Lock()
		data := s.buf.Bytes()
		finished := !s.follow || s.b.pod.Status.Phase == corev1.PodFailed || s.b.pod.Status.Phase == corev1.PodSucceeded
		for _, cs := range append(append([]corev1.ContainerStatus{}, s.b.pod.Status.InitContainerStatuses...), s.b.pod.Status.ContainerStatuses...) {
			if cs.Name == s.container && cs.State.Terminated != nil {
				finished = true
			}
		}
		n := copy(p, data[min(s.off, len(data)):])
		s.k.mu.Unlock()
		s.off += n
		switch {
		case n > 0:
			return n, nil
		case finished:
			return 0, io.EOF
		}
		select {
		case <-s.ctx.Done():
			return 0, s.ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (k *simulatedKubelet) Delete(context.Context, string) error   { return nil }
func (k *simulatedKubelet) List(context.Context) ([]string, error) { return nil, nil }
func (k *simulatedKubelet) RuntimeClass(_ context.Context, h string) (string, error) {
	if h == "runsc" {
		return "gvisor", nil
	}
	return "", fmt.Errorf("no runtime class for %q", h)
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// noInstances 让 operator.Agent 只作为构建机运行。
type noInstances struct{}

func (noInstances) Ensure(context.Context, k8s.EnsureSpec) (*v1alpha1.AgentInstance, error) {
	return nil, fmt.Errorf("not used")
}

func (noInstances) Stop(context.Context, string, string, time.Duration) (*v1alpha1.AgentInstance, error) {
	return nil, fmt.Errorf("not used")
}

func (noInstances) WithdrawAttempt(context.Context, string, string, string, string) (*v1alpha1.AgentInstance, bool, error) {
	return nil, false, fmt.Errorf("not used")
}
func (noInstances) Delete(context.Context, string, string) error { return nil }
func (noInstances) WaitResult(context.Context, string, string, func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
	return k8s.Result{}, fmt.Errorf("not used")
}

func (noInstances) WaitStopped(context.Context, string, string) (k8s.Result, error) {
	return k8s.Result{}, fmt.Errorf("not used")
}
func (noInstances) WaitGone(context.Context, string) error { return nil }
func (noInstances) Find(context.Context, string) (*v1alpha1.AgentInstance, error) {
	return nil, k8s.ErrNotFound
}

func (noInstances) FindDirect(context.Context, string) (*v1alpha1.AgentInstance, error) {
	return nil, k8s.ErrNotFound
}
func (noInstances) List(context.Context) ([]v1alpha1.AgentInstance, error) { return nil, nil }
func (noInstances) Dial(context.Context, string, uint32) (net.Conn, error) {
	return nil, fmt.Errorf("not used")
}

func TestCustomImageBuildOnKubernetesBuilder(t *testing.T) {
	reg := startTokenRegistry(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ImageBuild.Enabled = true
		cfg.ImageBuild.RequireSandboxedBuilders = true
		// 漏洞库在平台仓库的 platform 命名空间（控制面签发只读的 db_auth），构建 Pod 每次下载。
		cfg.ImageBuild.TrivyDBRepository, cfg.ImageBuild.TrivyJavaDBRepository = reg.host+"/opengent/platform/trivy-db:2", ""
		cfg.Registry = config.Registry{
			Enabled: true, Host: reg.host, URL: "http://" + reg.host, Namespace: "opengent", Service: "opengent-registry", Issuer: "opengent",
			TokenKeyFile: reg.keyFile, TokenCertFile: reg.certFile, PullTokenTTL: 10 * time.Minute, RobotTokenTTL: 5 * time.Minute,
			RobotTTL: 60 * 24 * time.Hour, RobotRotateBefore: 30 * 24 * time.Hour,
		}
	})
	c, w := lp.c, lp.w
	hA, ph := tenantHeader(w.slugA), tenantHeader("platform-pool")

	baseImg, err := random.Image(2048, 2)
	if err != nil {
		t.Fatal(err)
	}
	baseTag, _ := name.NewTag(reg.host + "/opengent/platform/runtime:test")
	if err := remote.Write(baseTag, baseImg, reg.auth(t, "opengent/platform/runtime", "push", "pull")); err != nil {
		t.Fatal(err)
	}
	baseDigest, _ := baseImg.Digest()
	pushTrivyDB(t, reg)
	useDefaultRuntime(t, c, w.super, reg.host+"/opengent/platform/runtime@"+baseDigest.String())

	// 构建机：资源池中的 K8s 集群；SSH 机器不能作为构建机。
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "k3s-builder-" + w.slugA, "type": "kubernetes"}, bearer(w.super), ph).str("id")
	r := c.do(http.MethodPatch, "/targets/"+target, map[string]any{"role": "builder"}, bearer(w.super), ph)
	expect(t, r, http.StatusOK, "")
	if r.str("role") != "builder" {
		t.Fatalf("target role: %v", r.body)
	}
	sshTarget := c.do(http.MethodPost, "/targets", map[string]any{"name": "ssh-" + w.slugA, "type": "ssh"}, bearer(w.super), ph)
	if id := sshTarget.str("id"); id != "" {
		expect(t, c.do(http.MethodPatch, "/targets/"+id, map[string]any{"role": "builder"}, bearer(w.super), ph), http.StatusBadRequest, "INVALID_ARGUMENT")
	}

	// 同一数据库中其他测试留下的构建机（隧道已断开、心跳仍在宽限期内）不参与本测试的派发；结束后本构建机同样退出。
	cordonOtherBuilders := func(keep string) {
		t.Helper()
		if _, err := platformExec(`UPDATE target_nodes SET cordoned = true WHERE target_id <> $1 AND target_id IN (
			SELECT id FROM execution_targets WHERE role = 'builder' OR build_enabled)`, keep); err != nil {
			t.Fatal(err)
		}
	}
	cordonOtherBuilders(target)
	t.Cleanup(func() { cordonOtherBuilders("") })
	// 集群的隧道组件：真实的 operator.Agent，构建 Pod 由 simulatedKubelet 执行。
	token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.super), ph).str("token")
	kubelet := &simulatedKubelet{tenant: w.tenantA, dir: t.TempDir(), t: t}
	agent := operator.New(noInstances{}, func(context.Context) *tunnelv1.NodeInfo { return nil }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	agent.SetBuilds(operator.BuildOptions{
		Cluster: kubelet, StepImage: "registry.example/opengent/operator:test", AllowNoEgress: true,
		PollInterval: 50 * time.Millisecond,
	})
	info := &tunnelv1.NodeInfo{
		Hostname: "k3s-builder", AgentVersion: "0.1.0-test", Os: "linux", Arch: "amd64", FormFactor: "kubernetes",
		SandboxRuntimes: []string{"runc", "runsc"}, Capacity: &tunnelv1.Resources{CpuMillis: 16000, MemoryBytes: 64 << 30},
		Cluster: &tunnelv1.ClusterInfo{Version: "v1.36.2+k3s1", RuntimeClasses: []*tunnelv1.RuntimeClass{{Name: "gvisor", Handler: "runsc"}}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e, err := tunnel.Enroll(ctx, lp.enrollAddr, "localhost", tunnel.CertificateFingerprint(lp.built.CA.Certificate()), token, info)
	if err != nil {
		t.Fatal(err)
	}
	tun := tunnel.NewAgent(tunnel.AgentConfig{
		Address: lp.hubAddr, ServerName: "localhost", CA: e.CA, Certs: tunnel.NewMemoryCertStore(e.Cert),
		Node: func() *tunnelv1.NodeInfo { return info }, Reconcile: agent.Reconcile, Heartbeat: agent.Heartbeat, Handler: agent,
		Backoff: tunnel.Backoff{Initial: 50 * time.Millisecond, Max: 300 * time.Millisecond}, Logger: discard,
	})
	agent.SetSender(tun)
	actx, acancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = tun.Run(actx); close(done) }()
	t.Cleanup(func() { acancel(); <-done; agent.Wait() })

	spec := map[string]any{"version": 1, "apt": []string{"postgresql-client"}, "files": []map[string]any{{"path": "/etc/pip.conf", "content": "[global]\n"}}}
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "java", "name": "Java", "spec": spec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	image := r.str("id")
	r = c.do(http.MethodPost, "/custom-images/"+image+":build", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	build := r.str("id")
	waitBuild := func(id string) response {
		t.Helper()
		var last response
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			last = c.do(http.MethodGet, "/custom-image-builds/"+id, nil, bearer(w.adminA), hA)
			if s := last.str("status"); s == domain.BuildSucceeded || s == domain.BuildFailed || s == domain.BuildRejected {
				return last
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("build %s did not finish: %v", id, last.body)
		return last
	}
	// 结构检查、冒烟、扫描（基础层的 CRITICAL 不阻断）后由控制面的门禁判定通过（租户公用镜像没有验证项目，跳过在线验证）。
	r = waitBuild(build)
	if r.str("status") != domain.BuildSucceeded || r.str("scan_status") != domain.ScanPassed || r.str("scan_db_version") == "" {
		logs := c.do(http.MethodGet, "/custom-image-builds/"+build+"/logs", nil, bearer(w.adminA), hA)
		t.Fatalf("build: %v\nlogs: %v", r.body, logs.body)
	}
	scanRep := c.do(http.MethodGet, "/custom-image-builds/"+build+"/scan", nil, bearer(w.adminA), hA)
	if vulns := scanRep.body["vulnerabilities"].([]any); len(vulns) != 1 || vulns[0].(map[string]any)["layer"] != "base" {
		t.Fatalf("scan report: %v", scanRep.body)
	}
	repo := "opengent/t-" + strings.ToLower(strings.TrimPrefix(w.tenantA, "tnt_")) + "/java"
	ref := r.str("image_ref")
	tag, _ := name.NewTag(reg.host + "/" + repo + ":" + domain.StagingTag(build))
	desc, err := remote.Head(tag, reg.auth(t, repo, "pull"))
	if err != nil || reg.host+"/"+repo+"@"+desc.Digest.String() != ref {
		t.Fatalf("staging tag: %v %v (ref %s)", desc, err, ref)
	}
	var builderTarget, builderNode string
	if err := platformRow(`SELECT builder_target_id, builder_node_id FROM custom_image_builds WHERE id = $1`, build).Scan(&builderTarget, &builderNode); err != nil {
		t.Fatal(err)
	}
	if builderTarget != target || builderNode != e.NodeID {
		t.Fatalf("dispatched to %s/%s, want the K8s builder %s/%s", builderTarget, builderNode, target, e.NodeID)
	}
	// 写入集群的期望状态：沙箱 RuntimeClass、限额、推送目标；令牌只在构建 Secret 的输入中（推送令牌只对本仓库）。
	ib, in, argsOf := kubelet.build(build)
	prepareArgs := strings.Join(argsOf[k8s.BuildContainerPrepare], " ")
	if ib.Spec.RuntimeClassName != "gvisor" || ib.Spec.PushRepository != reg.host+"/"+repo || ib.Spec.Resources.CPUMillis != 2000 ||
		ib.Spec.TimeoutSeconds != 30*60 || in.PushToken == "" || in.PullToken == "" {
		t.Fatalf("image build %+v inputs %+v", ib.Spec, in)
	}
	if strings.Contains(prepareArgs, in.PushToken) || strings.Contains(prepareArgs, in.PullToken) {
		t.Fatal("tokens must not appear in the pod spec")
	}
	pushOnly := remote.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: in.PushToken}))
	otherTag, _ := name.NewTag(reg.host + "/opengent/t-other/java:x")
	if err := remote.Write(otherTag, baseImg, pushOnly); err == nil {
		t.Fatal("the push token must only grant the build's repository")
	}
	// 日志：受信步骤与 build 的输出，令牌被掩码。
	logs := c.do(http.MethodGet, "/custom-image-builds/"+build+"/logs", nil, bearer(w.adminA), hA)
	var text strings.Builder
	for _, it := range logs.body["items"].([]any) {
		text.WriteString(it.(map[string]any)["text"].(string))
	}
	for _, want := range []string{
		"[opengent] starting the build pod", "[prepare] pulling base image", "[prepare] downloading the db vulnerability database",
		"RUN apt-get install postgresql-client", "[check] the image passed the structural checks", "[smoke] ok", "[scan] 1 vulnerabilities",
		"[publish] checking the image storage quota", "[publish] pushed",
	} {
		if !strings.Contains(text.String(), want) {
			t.Fatalf("log lacks %q:\n%s", want, text.String())
		}
	}
	if strings.Contains(text.String(), imagebuild.ResultPrefix) || strings.Contains(text.String(), in.PushToken) ||
		(in.DBToken != "" && strings.Contains(text.String(), in.DBToken)) {
		t.Fatalf("result line or token in the log:\n%s", text.String())
	}
	if in.DBToken == "" {
		t.Fatal("the platform registry's vulnerability database is pulled with db_auth")
	}

	// 新增层中有修复版本的 CRITICAL：门禁阻断（产物已推送，供豁免或重新扫描）。
	kubelet.critical.Store(true)
	blocked := c.do(http.MethodPost, "/custom-images/"+image+":build", nil, bearer(w.adminA), hA).str("id")
	r = waitBuild(blocked)
	if r.str("status") != domain.BuildRejected || r.str("error_code") != domain.BuildErrScanBlocked || r.str("scan_status") != domain.ScanBlocked ||
		r.str("image_ref") == "" {
		t.Fatalf("blocked build: %v", r.body)
	}
	r = c.do(http.MethodPost, "/custom-image-builds/"+blocked+":waive-scan", map[string]any{"reason": "assessed"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	kubelet.critical.Store(false)
	img2 := c.do(http.MethodPost, "/custom-images", map[string]any{"key": "tools", "name": "Tools", "spec": map[string]any{"version": 1, "apt": []string{"jq"}}}, bearer(w.adminA), hA).str("id")
	// 漏洞库不可用：扫描失败阻断；修复后在 K8s 构建机上重新扫描（prepare → scan → publish，不构建、不推送），产物不变。
	kubelet.noDB.Store(true)
	failed := c.do(http.MethodPost, "/custom-images/"+img2+":build", nil, bearer(w.adminA), hA).str("id")
	r = waitBuild(failed)
	if r.str("error_code") != domain.BuildErrScanFailed || r.str("scan_status") != domain.ScanFailed {
		t.Fatalf("scan failure: %v", r.body)
	}
	kubelet.noDB.Store(false)
	r = c.do(http.MethodPost, "/custom-image-builds/"+failed+":rescan", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	rescan := r.str("id")
	r = waitBuild(rescan)
	if r.str("status") != domain.BuildSucceeded || r.str("scan_status") != domain.ScanPassed ||
		r.str("image_ref") != c.do(http.MethodGet, "/custom-image-builds/"+failed, nil, bearer(w.adminA), hA).str("image_ref") {
		t.Fatalf("rescanned: %v", r.body)
	}
	if rescanned, _, _ := kubelet.build(rescan); rescanned.Spec.RescanImage == "" {
		t.Fatal("the rescan must run as a rescan pod")
	}
}

// pushTrivyDB 把一个漏洞库制品（单层：trivy.db 与 metadata.json）推送到平台仓库的 platform 命名空间。
func pushTrivyDB(t *testing.T, reg tokenRegistry) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	meta := fmt.Sprintf(`{"Version":2,"NextUpdate":"%s","UpdatedAt":"%s"}`,
		time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339), time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	for n, c := range map[string]string{"trivy.db": "db", "metadata.json": meta} {
		_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(c)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(c))
	}
	_ = tw.Close()
	_ = gz.Close()
	b := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil })
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, l)
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := name.NewTag(reg.host + "/opengent/platform/trivy-db:2")
	if err := remote.Write(tag, img, reg.auth(t, "opengent/platform/trivy-db", "push", "pull")); err != nil {
		t.Fatal(err)
	}
}
