package operator

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/imagebuild"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 自定义镜像构建：令牌只写入构建 Secret，不进入 ImageBuild、日志与 build 容器，结束后删除 ImageBuild 级联清理。

type BuildCluster interface {
	Start(ctx context.Context, ib *v1alpha1.ImageBuild, in k8s.BuildInputs) error
	Get(ctx context.Context, buildID string) (*v1alpha1.ImageBuild, error)
	Pod(ctx context.Context, buildID string) (*corev1.Pod, error)
	Logs(ctx context.Context, buildID, container string, follow bool) (io.ReadCloser, error)
	Delete(ctx context.Context, buildID string) error
	List(ctx context.Context) ([]string, error)
	RuntimeClass(ctx context.Context, handler string) (string, error)
}

type BuildEgress interface {
	SetBuild(buildID, tenantID string, rules *tunnelv1.EgressRules)
	ClearBuild(buildID string)
}

type BuildOptions struct {
	Cluster       BuildCluster
	StepImage     string
	BuildKitImage string
	TrivyImage    string
	// 默认关闭（K8s 默认无跨构建漏洞库缓存，每次下载约数百 MB，报告中 java_db=false）。
	ScanJavaDB                      bool
	BaseCacheClaim, TrivyCacheClaim string
	Egress                          BuildEgress
	// 返回空时构建失败（强制经出站代理），除非 AllowNoEgress。
	EgressProxy   func(ctx context.Context) string
	AllowNoEgress bool
	PollInterval  time.Duration
	StartTimeout  time.Duration
	Ping          http.RoundTripper
	Lookup        func(ctx context.Context, host string) ([]netip.Addr, error)
}

var (
	errBuildCancelled = errors.New("build cancelled")
	errBuildTimeout   = errors.New("build timed out")
)

type buildRunner struct {
	opts BuildOptions

	mu      sync.Mutex
	running map[string]context.CancelCauseFunc
}

func (a *Agent) SetBuilds(opts BuildOptions) {
	if opts.BuildKitImage == "" {
		opts.BuildKitImage = imagebuild.DefaultBuildKitImage
	}
	if opts.TrivyImage == "" {
		opts.TrivyImage = imagebuild.DefaultTrivyImage
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 2 * time.Second
	}
	if opts.StartTimeout <= 0 {
		opts.StartTimeout = 5 * time.Minute
	}
	a.builds = &buildRunner{opts: opts, running: map[string]context.CancelCauseFunc{}}
}

// 重启或换主后日志序号无法续接，直接删除遗留构建交控制面按失联结束。
func (a *Agent) CleanupOrphanBuilds(ctx context.Context) {
	if a.builds == nil {
		return
	}
	ids, err := a.builds.opts.Cluster.List(ctx)
	if err != nil {
		a.logger.WarnContext(ctx, "list leftover builds", "error", err)
		return
	}
	for _, id := range ids {
		if err := a.builds.opts.Cluster.Delete(ctx, id); err != nil {
			a.logger.WarnContext(ctx, "remove leftover build", "build_id", id, "error", err)
		}
	}
}

func (a *Agent) activeBuilds() []string {
	if a.builds == nil {
		return nil
	}
	a.builds.mu.Lock()
	defer a.builds.mu.Unlock()
	out := make([]string, 0, len(a.builds.running))
	for id := range a.builds.running {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func (a *Agent) cancelBuild(buildID, reason string) {
	if a.builds == nil {
		return
	}
	a.builds.mu.Lock()
	cancel := a.builds.running[buildID]
	a.builds.mu.Unlock()
	if cancel == nil {
		return
	}
	if reason == "timeout" {
		cancel(errBuildTimeout)
	} else {
		cancel(errBuildCancelled)
	}
}

func (a *Agent) startBuild(_ context.Context, m *tunnelv1.RunImageBuild) {
	leaderCtx := a.leaderContext()
	if leaderCtx.Err() != nil {
		return
	}
	if a.builds == nil {
		a.sendBuildStatus(&tunnelv1.ImageBuildStatus{
			BuildId: m.GetBuildId(), TenantId: m.GetTenantId(), Phase: domain.BuildFailed,
			ErrorCode: domain.BuildErrPrepareFailed, Message: k8s.ErrBuildsNotEnabled.Error() + " (the Operator runs with builds.enabled=false): " + k8s.BuildsEnableHint,
		})
		return
	}
	ctx, cancel := context.WithCancelCause(leaderCtx)
	a.builds.mu.Lock()
	if _, ok := a.builds.running[m.GetBuildId()]; ok {
		a.builds.mu.Unlock()
		cancel(nil)
		return
	}
	a.builds.running[m.GetBuildId()] = cancel
	a.builds.mu.Unlock()
	a.wgMu.Lock()
	if leaderCtx.Err() != nil {
		a.wgMu.Unlock()
		a.builds.mu.Lock()
		delete(a.builds.running, m.GetBuildId())
		a.builds.mu.Unlock()
		cancel(nil)
		return
	}
	a.wg.Add(1)
	a.wgMu.Unlock()
	go func() {
		defer a.wg.Done()
		defer func() {
			a.builds.mu.Lock()
			delete(a.builds.running, m.GetBuildId())
			a.builds.mu.Unlock()
			cancel(nil)
		}()
		a.runBuild(ctx, m)
	}()
}

func (a *Agent) runBuild(ctx context.Context, m *tunnelv1.RunImageBuild) {
	r := a.builds
	secrets := []string{m.GetPushToken(), m.GetBaseAuth().GetToken(), m.GetRescanAuth().GetToken(), m.GetScan().GetDbAuth().GetToken()}
	log := imagebuild.NewLogChunker(m.GetBuildId(), m.GetTenantId(), m.GetLogLimitBytes(),
		secrets,
		func(l *tunnelv1.ImageBuildLog) {
			a.sendReliable(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_ImageBuildLog{ImageBuildLog: l}})
		})
	defer func() {
		if r.opts.Egress != nil {
			r.opts.Egress.ClearBuild(m.GetBuildId())
		}
		// 失主/停机时交新 Leader CleanupOrphanBuilds 收尾，防阻塞 Wait 拖延 Lease 释放。
		if lctx := a.leaderContext(); lctx.Err() == nil {
			cctx, cancel := context.WithTimeout(lctx, 2*time.Minute)
			defer cancel()
			if err := r.opts.Cluster.Delete(cctx, m.GetBuildId()); err != nil {
				a.logger.Warn("clean up build", "build_id", m.GetBuildId(), "error", err)
			}
		}
	}()
	st, err := a.executeBuild(ctx, m, log)
	if a.leaderContext().Err() != nil {
		return
	}
	if err != nil {
		var f *imagebuild.Failure
		switch cause := context.Cause(ctx); {
		case errors.Is(cause, errBuildCancelled):
			st = &tunnelv1.ImageBuildStatus{Phase: domain.BuildCancelled}
			_, _ = fmt.Fprintf(log, "\n[opengent] build cancelled\n")
		case errors.Is(cause, errBuildTimeout):
			st = &tunnelv1.ImageBuildStatus{Phase: domain.BuildFailed, ErrorCode: domain.BuildErrTimeout, Message: "the build exceeded its time limit"}
			_, _ = fmt.Fprintf(log, "\n[opengent] build timed out\n")
		case errors.As(err, &f):
			st = &tunnelv1.ImageBuildStatus{Phase: f.Phase, ErrorCode: f.Code, Message: f.Message}
			_, _ = fmt.Fprintf(log, "\n[opengent] %s: %s\n", f.Code, f.Message)
		default:
			st = &tunnelv1.ImageBuildStatus{Phase: domain.BuildFailed, ErrorCode: domain.BuildErrFailed, Message: "internal error on the build machine"}
			a.logger.Warn("image build failed", "build_id", m.GetBuildId(), "error", imagebuild.Redact(err.Error(), secrets...))
		}
	}
	log.Close()
	// 状态消息不经过日志分块器，上游错误中的凭据必须在此单独掩码。
	st.Message = imagebuild.Redact(st.Message, secrets...)
	st.BuildId, st.TenantId = m.GetBuildId(), m.GetTenantId()
	a.sendBuildStatus(st)
}

func newNonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (a *Agent) executeBuild(ctx context.Context, m *tunnelv1.RunImageBuild, log io.Writer) (*tunnelv1.ImageBuildStatus, error) {
	r := a.builds
	o := r.opts
	if o.StepImage == "" {
		return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "the operator image is not configured (OPENGENT_OPERATOR_IMAGE)")
	}
	podName, err := k8s.BuildName(m.GetBuildId())
	if err != nil {
		return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "invalid build id")
	}
	proxy := ""
	if o.EgressProxy != nil {
		proxy = o.EgressProxy(ctx)
	}
	if proxy == "" && !o.AllowNoEgress {
		return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "the cluster has no egress proxy (builds can only reach the network through it)")
	}
	rc, err := o.Cluster.RuntimeClass(ctx, m.GetSandboxRuntime())
	if err != nil {
		return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "sandbox runtime %s: %v", m.GetSandboxRuntime(), err)
	}
	nonce, err := newNonce()
	if err != nil {
		return nil, err
	}
	request := imagebuild.BuildRequest{
		MaxAddedBytes: m.GetMaxAddedBytes(), StorageLimited: m.GetStorageLimited(), StorageRemainingBytes: m.GetStorageRemainingBytes(),
		StoredLayers: m.GetStoredLayers(), DBRepositories: m.GetScan().GetDbRepositories(), DBServer: m.GetScan().GetDbAuth().GetServer(),
		RescanImage: m.GetRescanImage(),
	}
	if o.ScanJavaDB {
		request.JavaDBRepositories = m.GetScan().GetJavaDbRepositories()
	}
	reqJSON, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	if o.Egress != nil {
		o.Egress.SetBuild(m.GetBuildId(), m.GetTenantId(), buildEgressRules(ctx, m, request, o.Ping, o.Lookup))
	}
	limits := m.GetLimits()
	cpu, mem, disk := limits.GetCpuMillis(), limits.GetMemoryBytes(), limits.GetDiskBytes()
	if cpu <= 0 || mem <= 0 || disk <= 0 {
		cpu, mem, disk = 2000, 4<<30, 20<<30
	}
	timeout := time.Duration(m.GetTimeoutSeconds()) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	secretName, _ := k8s.BuildSecretName(m.GetBuildId())
	ib := &v1alpha1.ImageBuild{
		TypeMeta: metav1.TypeMeta{APIVersion: v1alpha1.GroupVersion.String(), Kind: "ImageBuild"},
		ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: k8s.BuildNamespace, Labels: map[string]string{
			k8s.LabelManagedBy: k8s.ManagedBy, k8s.LabelComponent: "image-build", k8s.LabelBuild: m.GetBuildId(), k8s.LabelTenant: m.GetTenantId(),
		}},
		Spec: v1alpha1.ImageBuildSpec{
			BuildID: m.GetBuildId(), TenantID: m.GetTenantId(), Platform: m.GetPlatform(),
			BuilderImage: o.BuildKitImage, TrivyImage: o.TrivyImage, StepImage: o.StepImage, RescanImage: m.GetRescanImage(),
			BaseImage: m.GetBaseImage(), DockerfileSHA256: m.GetDockerfileSha256(),
			PushRepository: m.GetPushRepository(), PushTag: m.GetPushTag(), MaxAddedBytes: m.GetMaxAddedBytes(),
			Resources: v1alpha1.InstanceResources{
				CPUMillis: cpu, MemoryBytes: mem, DiskBytes: disk,
			},
			TimeoutSeconds:   int32(timeout / time.Second), //nolint:gosec // 平台设置，分钟数有限
			RuntimeClassName: rc, EgressProxy: proxy, InputSecret: secretName,
			BaseCacheClaim: o.BaseCacheClaim, TrivyCacheClaim: o.TrivyCacheClaim,
		},
	}
	_, _ = fmt.Fprintf(log, "[opengent] starting the build pod %s/%s (runtime %s)\n", k8s.BuildNamespace, podName, runtimeName(rc))
	err = o.Cluster.Start(ctx, ib, k8s.BuildInputs{
		Spec: m.GetSpec(), PullToken: m.GetBaseAuth().GetToken(), PushToken: m.GetPushToken(), Nonce: nonce,
		DBToken: m.GetScan().GetDbAuth().GetToken(), RescanToken: m.GetRescanAuth().GetToken(), Request: reqJSON,
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, k8s.ErrNoBuildCRD) || errors.Is(err, k8s.ErrBuildsNotEnabled) {
			return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "%v", err)
		}
		return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "create the build: %s", imagebuild.Redact(err.Error(), m.GetPushToken(), m.GetBaseAuth().GetToken()))
	}
	// 本地兜底超时：activeDeadlineSeconds 加余量（控制面另有整次构建截止时间）。
	wctx, cancel := context.WithTimeoutCause(ctx, timeout+35*time.Minute, errBuildTimeout)
	defer cancel()
	sctx, stopLogs := context.WithCancel(wctx)
	rescan := m.GetRescanImage() != ""
	logsDone := make(chan *tunnelv1.ImageBuildStatus, 1)
	logsStopped := make(chan struct{})
	go func() {
		defer close(logsStopped)
		logsDone <- r.streamLogs(sctx, m.GetBuildId(), nonce, rescan, log)
	}()
	defer func() {
		stopLogs()
		// 提前失败或取消也必须等待日志退出，否则最终日志关闭后仍可能写入。
		<-logsStopped
	}()

	started := time.Now()
	reported := domain.BuildPreparing
	var final *v1alpha1.ImageBuild
	for final == nil {
		select {
		case <-wctx.Done():
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrTimeout, "the build exceeded its time limit")
		case <-time.After(o.PollInterval):
		}
		cur, err := o.Cluster.Get(wctx, m.GetBuildId())
		switch {
		case err != nil:
			a.logger.Debug("read build status", "build_id", m.GetBuildId(), "error", err)
			continue
		case cur == nil:
			return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrBuilderLost, "the build was removed from the cluster")
		case cur.Status.Phase == "" && time.Since(started) > o.StartTimeout:
			return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrPrepareFailed,
				"the build pod was not created within %s (is the cluster's reconciler running?)", o.StartTimeout)
		case domain.BuildFinished(cur.Status.Phase):
			final = cur
		case cur.Status.Phase != reported && (cur.Status.Phase == domain.BuildBuilding || cur.Status.Phase == domain.BuildScanning ||
			cur.Status.Phase == domain.BuildPublishing):
			if _, err := domain.NextBuildStatus(reported, cur.Status.Phase); err == nil {
				reported = cur.Status.Phase
				a.sendBuildStatus(&tunnelv1.ImageBuildStatus{BuildId: m.GetBuildId(), TenantId: m.GetTenantId(), Phase: reported})
			}
		}
	}
	// 等待日志读完：成功时 publish 的结果行在其中（最多 1 分钟）；失败时 Pod 可能已被删除，只等几秒。
	grace := 5 * time.Second
	if final.Status.Phase == domain.BuildBuilt {
		grace = time.Minute
	}
	var res *tunnelv1.ImageBuildStatus
	select {
	case res = <-logsDone:
	case <-time.After(grace):
		stopLogs()
		res = <-logsDone
	}
	if final.Status.Phase != domain.BuildBuilt {
		code := final.Status.Code
		if code == "" {
			code = domain.BuildErrFailed
		}
		return nil, imagebuild.Fail(final.Status.Phase, code, "%s", final.Status.Message)
	}
	if res == nil || res.GetPhase() != domain.BuildBuilt || !digestPattern(res.GetImageDigest()) || res.GetScan() == nil {
		return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "the publish step reported no result")
	}
	if rescan {
		if ref, err := name.NewDigest(m.GetRescanImage()); err != nil || ref.DigestStr() != res.GetImageDigest() {
			return nil, imagebuild.Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "the rescanned image does not match its digest")
		}
	}
	return &tunnelv1.ImageBuildStatus{
		Phase: domain.BuildBuilt, ImageDigest: res.GetImageDigest(), AddedBytes: res.GetAddedBytes(), Layers: res.GetLayers(),
		Scan: res.GetScan(), StrippedFiles: res.GetStrippedFiles(),
	}, nil
}

func digestPattern(d string) bool {
	h, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(h) != 64 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}

func runtimeName(rc string) string {
	if rc == "" {
		return "cluster default"
	}
	return rc
}

// 仅识别带本次 nonce 的 publish 结果行（防 build 容器伪造）且不写入用户日志。
func (r *buildRunner) streamLogs(ctx context.Context, buildID, nonce string, rescan bool, out io.Writer) *tunnelv1.ImageBuildStatus {
	collector := imagebuild.NewResultCollector(nonce)
	res := func() *tunnelv1.ImageBuildStatus {
		st, _ := collector.Result()
		return st
	}
	for _, c := range k8s.BuildContainers(rescan) {
		if !r.waitStarted(ctx, buildID, c) {
			return res()
		}
		var results *imagebuild.ResultCollector
		if c == k8s.BuildContainerPublish {
			results = collector
		}
		r.readContainer(ctx, buildID, c, out, results)
		if ctx.Err() != nil {
			return res()
		}
	}
	return res()
}

// K8s Follow 日志流可能提前断开或丢末尾行（导致丢失 publish 结果行报 PUBLISH_FAILED）；
// 容器运行中断流重连，结束后再全量读一次（Follow=false）并按已处理字节数去重。
func (r *buildRunner) readContainer(ctx context.Context, buildID, container string, out io.Writer, results *imagebuild.ResultCollector) {
	lc := newLogCopier(out, results)
	defer lc.finish()
	opened := false
	var lastErr error
	for {
		rc, err := r.opts.Cluster.Logs(ctx, buildID, container, true)
		if err == nil {
			opened = true
			err = lc.copyFrom(rc)
			_ = rc.Close()
		}
		if err != nil {
			lastErr = err
		}
		if ctx.Err() != nil {
			return
		}
		if r.containerDone(ctx, buildID, container) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.opts.PollInterval / 2):
		}
	}
	rc, err := r.opts.Cluster.Logs(ctx, buildID, container, false)
	if err == nil {
		opened = true
		err = lc.copyFrom(rc)
		_ = rc.Close()
	}
	if err != nil {
		lastErr = err
	}
	if !opened && lastErr != nil && ctx.Err() == nil {
		lc.finish()
		_, _ = fmt.Fprintf(out, "[opengent] could not read the %s log: %v\n", container, lastErr)
	}
}

func (r *buildRunner) containerDone(ctx context.Context, buildID, container string) bool {
	if ctx.Err() != nil {
		return true
	}
	pod, err := r.opts.Cluster.Pod(ctx, buildID)
	if err != nil {
		return false
	}
	if pod == nil || pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded || !pod.DeletionTimestamp.IsZero() {
		return true
	}
	statuses := pod.Status.InitContainerStatuses
	if container == k8s.BuildContainerPublish {
		statuses = pod.Status.ContainerStatuses
	}
	for _, cs := range statuses {
		if cs.Name == container {
			return cs.State.Terminated != nil
		}
	}
	return false
}

// Pod 尚未创建（NotFound）时继续等待，直到容器启动或 Pod 终结。
func (r *buildRunner) waitStarted(ctx context.Context, buildID, container string) bool {
	for {
		pod, err := r.opts.Cluster.Pod(ctx, buildID)
		if err == nil && pod != nil {
			statuses := pod.Status.InitContainerStatuses
			if container == k8s.BuildContainerPublish {
				statuses = pod.Status.ContainerStatuses
			}
			for _, cs := range statuses {
				if cs.Name == container && (cs.State.Running != nil || cs.State.Terminated != nil) {
					return true
				}
			}
			if pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded || !pod.DeletionTimestamp.IsZero() {
				return false
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(r.opts.PollInterval / 2):
		}
	}
}

const maxLogLine = 64 << 10

// 跨重连按字节偏移去重，未换行尾部留到下次读取或 finish，防读边界拆断结果行。
type logCopier struct {
	out     io.Writer
	results *imagebuild.ResultCollector
	read    int64
	pending []byte
	long    bool
}

func newLogCopier(out io.Writer, results *imagebuild.ResultCollector) *logCopier {
	return &logCopier{out: out, results: results}
}

// 从头跳过已处理字节；若因 kubelet 轮转短于已处理偏移则视为无新内容。
func (c *logCopier) copyFrom(rc io.Reader) error {
	if c.read > 0 {
		if _, err := io.CopyN(io.Discard, rc, c.read); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := rc.Read(buf)
		if n > 0 {
			c.read += int64(n)
			c.feed(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (c *logCopier) feed(p []byte) {
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			c.pending = append(c.pending, p...)
			if len(c.pending) >= maxLogLine {
				_, _ = c.out.Write(c.pending)
				c.pending, c.long = c.pending[:0], true
			}
			return
		}
		c.pending = append(c.pending, p[:i+1]...)
		c.emit()
		p = p[i+1:]
	}
}

func (c *logCopier) emit() {
	whole := !c.long && len(c.pending) <= maxLogLine
	isResult := c.results != nil && whole && bytes.HasPrefix(c.pending, []byte(imagebuild.ResultPrefix)) && c.results.Add(string(c.pending))
	if !isResult {
		_, _ = c.out.Write(c.pending)
	}
	c.pending, c.long = c.pending[:0], false
}

func (c *logCopier) finish() {
	if len(c.pending) > 0 {
		c.emit()
	}
}

// 合并租户规则与平台仓库（同 Pod 共网，但 build 容器不持有推拉令牌）。
func buildEgressRules(ctx context.Context, m *tunnelv1.RunImageBuild, req imagebuild.BuildRequest, ping http.RoundTripper,
	lookup func(ctx context.Context, host string) ([]netip.Addr, error),
) *tunnelv1.EgressRules {
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		}
	}
	out := &tunnelv1.EgressRules{}
	if m.GetEgress() != nil {
		out.Rules = append(out.Rules, m.GetEgress().GetRules()...)
	}
	seen := map[string]bool{}
	add := func(hostport string) {
		if hostport == "" || seen[hostport] {
			return
		}
		seen[hostport] = true
		for _, r := range domain.PlatformEndpointEgressRules(hostport) {
			p, err := r.Proxy()
			if err != nil {
				continue
			}
			pr := &tunnelv1.EgressRule{Domain: p.Domain, Action: p.Action, Platform: p.Platform}
			if p.CIDR.IsValid() {
				pr.Cidr = p.CIDR.String()
			}
			for _, port := range p.Ports {
				pr.Ports = append(pr.Ports, uint32(port))
			}
			out.Rules = append(out.Rules, pr)
		}
	}
	type endpoint struct {
		repo      string
		anonymous bool
	}
	var eps []endpoint
	if m.GetRescanImage() == "" {
		eps = append(eps, endpoint{repo: m.GetPushRepository()})
	} else if ref, err := name.NewDigest(m.GetRescanImage()); err == nil {
		eps = append(eps, endpoint{repo: ref.Context().Name(), anonymous: m.GetRescanAuth().GetToken() == ""})
	}
	if base, err := name.NewDigest(m.GetBaseImage()); err == nil {
		eps = append(eps, endpoint{repo: base.Context().Name(), anonymous: m.GetBaseAuth().GetToken() == ""})
	}
	for _, repo := range append(append([]string(nil), req.DBRepositories...), req.JavaDBRepositories...) {
		if ref, err := name.ParseReference(repo); err == nil {
			eps = append(eps, endpoint{repo: ref.Context().Name(), anonymous: req.DBServer == "" || ref.Context().RegistryStr() != req.DBServer})
		}
	}
	for _, ep := range eps {
		ref, err := name.NewRepository(ep.repo)
		if err != nil {
			continue
		}
		reg := ref.Registry
		hp := registryHostPort(reg)
		if seen[hp] {
			continue
		}
		add(hp)
		addPrivate(ctx, hp, lookup, out)
		if ep.anonymous {
			add(tokenRealm(ctx, reg, ping))
		}
	}
	return out
}

// 仅对平台/基础镜像仓库解析出的私有 IP 追加 /32 CIDR（出站代理仅按显式 CIDR 放行私网）。
func addPrivate(ctx context.Context, hostport string, lookup func(context.Context, string) ([]netip.Addr, error), out *tunnelv1.EgressRules) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return // IP 字面量已由 PlatformEndpointEgressRules 处理
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := lookup(lctx, host)
	if err != nil {
		return
	}
	for _, a := range addrs {
		a = a.Unmap()
		if !egress.IsPrivate(a) || egress.IsMetadata(a) {
			continue
		}
		out.Rules = append(out.Rules, &tunnelv1.EgressRule{Cidr: netip.PrefixFrom(a, a.BitLen()).String(), Ports: []uint32{uint32(n)}, Action: egress.ActionAllow})
	}
}

func registryHostPort(reg name.Registry) string {
	host := reg.RegistryStr()
	if host == name.DefaultRegistry {
		host = "registry-1.docker.io" // go-containerregistry 访问 Docker Hub 的实际地址
	}
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	if reg.Scheme() == "http" {
		return net.JoinHostPort(host, "80")
	}
	return net.JoinHostPort(host, "443")
}

func tokenRealm(ctx context.Context, reg name.Registry, rt http.RoundTripper) string {
	if rt == nil {
		rt = http.DefaultTransport
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	host := registryHostPort(reg)
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, reg.Scheme()+"://"+host+"/v2/", nil)
	if err != nil {
		return ""
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return ""
	}
	_ = resp.Body.Close()
	return realmHostPort(resp.Header.Get("WWW-Authenticate"))
}

func realmHostPort(challenge string) string {
	scheme, params, ok := strings.Cut(strings.TrimSpace(challenge), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	for _, p := range strings.Split(params, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
		if !ok || !strings.EqualFold(k, "realm") {
			continue
		}
		v = strings.Trim(v, `"`)
		scheme, rest, ok := strings.Cut(v, "://")
		if !ok {
			return ""
		}
		host, _, _ := strings.Cut(rest, "/")
		if _, _, err := net.SplitHostPort(host); err == nil {
			return host
		}
		port := 443
		if scheme == "http" {
			port = 80
		}
		return net.JoinHostPort(host, strconv.Itoa(port))
	}
	return ""
}

func (a *Agent) sendBuildStatus(st *tunnelv1.ImageBuildStatus) {
	a.sendReliable(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_ImageBuildStatus{ImageBuildStatus: st}})
}

// 绑 leaderCtx 重试：失主/停机立即中止防阻塞 Wait，未送达交控制面按失联处理。
func (a *Agent) sendReliable(msg *tunnelv1.AgentMessage) {
	lctx := a.leaderContext()
	for attempt := range 10 {
		if lctx.Err() != nil {
			return
		}
		a.mu.Lock()
		s := a.sender
		a.mu.Unlock()
		if s == nil {
			return
		}
		ctx, cancel := context.WithTimeout(lctx, 10*time.Second)
		err := s.Send(ctx, msg)
		cancel()
		if err == nil {
			return
		}
		if attempt == 9 {
			a.logger.Warn("build message not delivered", "error", err)
			return
		}
		timer := time.NewTimer(a.retryDelay())
		select {
		case <-lctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (a *Agent) retryDelay() time.Duration {
	if a.buildRetryDelay > 0 {
		return a.buildRetryDelay
	}
	return 3 * time.Second
}
