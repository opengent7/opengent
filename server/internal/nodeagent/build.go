package nodeagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/imagebuild"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 自定义镜像构建（CI3，plan-custom-images.md 4.3）：控制面下发 RunImageBuild，本节点依次执行
//   - prepare（受信，在本进程内）：按规范渲染构建上下文并核对 Dockerfile 摘要；按 digest 拉取基础镜像为 OCI layout（本地按
//     digest 缓存，只读平台内容，跨租户共享无风险）；
//   - build（不可信）：Builder 在一次性容器中运行 rootless BuildKit，不持有任何凭据，出站只经出站代理并套用租户规则；
//   - scan（受信，CI4）：结构检查与规范化（plan 2.3）在本进程内，冒烟与 Trivy 扫描在一次性无网络容器中；
//   - publish（受信，在本进程内）：校验产物以基础镜像的层开头、新增层不超过上限与存储配额，以单仓库推送令牌推送到 staging 标签。
// 重新扫描（rescan_image）只拉取已推送的产物并扫描。
// 推送令牌与基础镜像的拉取令牌只在本进程内存中，不进入任何容器、不写日志（日志另做掩码）。

// Builder 执行不可信的 build 步骤（*docker.Provider 满足）。
type Builder interface {
	RunBuild(ctx context.Context, spec docker.BuildSpec, log io.Writer) error
	CleanupBuild(ctx context.Context, buildID string) error
	ListBuilds(ctx context.Context) ([]string, error)
}

// BuildOptions 是构建机的配置。
type BuildOptions struct {
	Builder Builder
	// WorkDir 存放构建上下文、产物与基础镜像缓存（Node Agent 的状态目录下）。
	WorkDir string
	// BuildKitImage 是 rootless BuildKit 镜像（digest 固定）。
	BuildKitImage string
	// EgressSettle 是写入出站策略后等待代理加载的时间（代理每 5 秒检查一次策略文件），默认 6 秒。
	EgressSettle time.Duration
	// Transport 用于访问镜像仓库（测试注入）；为空时使用默认传输。
	Transport http.RoundTripper
	// Scanner 运行冒烟与 Trivy 扫描（CI4）；为空时构建以 PUBLISH_FAILED 结束。
	Scanner Scanner
	// TrivyImage 是扫描使用的 Trivy 镜像（digest 固定），为空时使用 DefaultTrivyImage。
	TrivyImage string
}

// DefaultBuildKitImage 是构建使用的 rootless BuildKit 镜像（与 K8s 构建机相同，见 imagebuild.DefaultBuildKitImage）。
const DefaultBuildKitImage = imagebuild.DefaultBuildKitImage

// 取消原因（context.Cause）。
var (
	errBuildCancelled = errors.New("build cancelled")
	errBuildTimeout   = errors.New("build timed out")
)

type buildRunner struct {
	opts BuildOptions

	mu      sync.Mutex
	running map[string]context.CancelCauseFunc
	bases   map[string]*sync.Mutex
	dbs     scanDBs
	logger  *slog.Logger
}

type buildEgressEntry struct {
	tenantID string
	rules    *tunnelv1.EgressRules
	addr     netip.Addr
}

// SetBuilder 让本节点执行自定义镜像构建（构建机）。
func (a *Agent) SetBuilder(opts BuildOptions) {
	if opts.BuildKitImage == "" {
		opts.BuildKitImage = DefaultBuildKitImage
	}
	if opts.EgressSettle == 0 {
		opts.EgressSettle = 6 * time.Second
	}
	if opts.TrivyImage == "" {
		opts.TrivyImage = DefaultTrivyImage
	}
	a.builds = &buildRunner{opts: opts, running: map[string]context.CancelCauseFunc{}, bases: map[string]*sync.Mutex{}, logger: a.logger}
}

// CleanupOrphanBuilds 删除上次退出时遗留的构建容器、网络与工作目录（启动时调用；控制面会把这些构建按失联结束）。
func (a *Agent) CleanupOrphanBuilds(ctx context.Context) {
	if a.builds == nil {
		return
	}
	ids, err := a.builds.opts.Builder.ListBuilds(ctx)
	if err != nil {
		a.logger.WarnContext(ctx, "list leftover builds", "error", err)
	}
	for _, id := range ids {
		if err := a.builds.opts.Builder.CleanupBuild(ctx, id); err != nil {
			a.logger.WarnContext(ctx, "remove leftover build", "build_id", id, "error", err)
		}
	}
	_ = os.RemoveAll(filepath.Join(a.builds.opts.WorkDir, "builds"))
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

// startBuild 受理 RunImageBuild：同一构建重复下发时忽略；不是构建机时立即回报失败。
func (a *Agent) startBuild(sessionCtx context.Context, m *tunnelv1.RunImageBuild) {
	if a.builds == nil {
		a.sendBuildStatus(&tunnelv1.ImageBuildStatus{
			BuildId: m.GetBuildId(), TenantId: m.GetTenantId(), Phase: domain.BuildFailed,
			ErrorCode: domain.BuildErrPrepareFailed, Message: "this node is not configured as a build machine",
		})
		return
	}
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(sessionCtx))
	a.builds.mu.Lock()
	if _, ok := a.builds.running[m.GetBuildId()]; ok {
		a.builds.mu.Unlock()
		cancel(nil)
		return
	}
	a.builds.running[m.GetBuildId()] = cancel
	a.builds.mu.Unlock()
	a.wg.Add(1)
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

// buildFailure 是构建失败的结果。
type buildFailure struct {
	phase, code, message string
}

func (f *buildFailure) Error() string { return f.code + ": " + f.message }

func fail(phase, code, format string, args ...any) error {
	return &buildFailure{phase: phase, code: code, message: fmt.Sprintf(format, args...)}
}

func (a *Agent) runBuild(ctx context.Context, m *tunnelv1.RunImageBuild) {
	r := a.builds
	log := newBuildLog(a, m.GetBuildId(), m.GetTenantId(), m.GetLogLimitBytes(), []string{m.GetPushToken(), m.GetBaseAuth().GetToken(), m.GetRescanAuth().GetToken(), m.GetScan().GetDbAuth().GetToken()})
	dir := filepath.Join(r.opts.WorkDir, "builds", m.GetBuildId())
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		if err := r.opts.Builder.CleanupBuild(cctx, m.GetBuildId()); err != nil {
			a.logger.Warn("clean up build", "build_id", m.GetBuildId(), "error", err)
		}
		a.clearBuildEgress(cctx, m.GetBuildId())
		_ = os.RemoveAll(dir)
	}()
	st, err := a.executeBuild(ctx, m, dir, log)
	if err != nil {
		var f *buildFailure
		switch cause := context.Cause(ctx); {
		case errors.Is(cause, errBuildCancelled):
			st = &tunnelv1.ImageBuildStatus{Phase: domain.BuildCancelled}
			_, _ = fmt.Fprintf(log, "\n[opengent] build cancelled\n")
		case errors.Is(cause, errBuildTimeout):
			st = &tunnelv1.ImageBuildStatus{Phase: domain.BuildFailed, ErrorCode: domain.BuildErrTimeout, Message: "the build exceeded its time limit"}
			_, _ = fmt.Fprintf(log, "\n[opengent] build timed out\n")
		case errors.As(err, &f):
			st = &tunnelv1.ImageBuildStatus{Phase: f.phase, ErrorCode: f.code, Message: f.message}
			_, _ = fmt.Fprintf(log, "\n[opengent] %s: %s\n", f.code, f.message)
		default:
			st = &tunnelv1.ImageBuildStatus{Phase: domain.BuildFailed, ErrorCode: domain.BuildErrFailed, Message: "internal error on the build machine"}
			a.logger.Warn("image build failed", "build_id", m.GetBuildId(), "error", err)
		}
	}
	log.Close()
	st.BuildId, st.TenantId = m.GetBuildId(), m.GetTenantId()
	a.sendBuildStatus(st)
}

func (a *Agent) executeBuild(ctx context.Context, m *tunnelv1.RunImageBuild, dir string, log *buildLog) (*tunnelv1.ImageBuildStatus, error) {
	r := a.builds
	if m.GetRescanImage() != "" {
		return a.executeRescan(ctx, m, dir, log)
	}
	// prepare
	_, _ = fmt.Fprintf(log, "[prepare] rendering the build context\n")
	ctxDir, outDir := filepath.Join(dir, "context"), filepath.Join(dir, "out")
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := renderBuildContext(m, ctxDir); err != nil {
		return nil, err
	}
	_, _ = fmt.Fprintf(log, "[prepare] pulling base image %s (%s)\n", m.GetBaseImage(), m.GetPlatform())
	base, err := r.ensureBase(ctx, m.GetBaseImage(), m.GetPlatform(), m.GetBaseAuth().GetToken())
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "pull base image: %v", err)
	}
	// build
	a.sendBuildStatus(&tunnelv1.ImageBuildStatus{BuildId: m.GetBuildId(), TenantId: m.GetTenantId(), Phase: domain.BuildBuilding})
	_, _ = fmt.Fprintf(log, "[build] starting the builder (runtime %s)\n", runtimeName(m.GetSandboxRuntime()))
	timeout := time.Duration(m.GetTimeoutSeconds()) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	bctx, cancel := context.WithTimeoutCause(ctx, timeout, errBuildTimeout)
	defer cancel()
	err = r.opts.Builder.RunBuild(bctx, docker.BuildSpec{
		BuildID: m.GetBuildId(), TenantID: m.GetTenantId(), Image: r.opts.BuildKitImage, SandboxRuntime: m.GetSandboxRuntime(),
		CPUMillis: m.GetLimits().GetCpuMillis(), MemoryBytes: m.GetLimits().GetMemoryBytes(),
		ContextDir: ctxDir, BaseDir: base.dir, BaseDigest: base.digest, Platform: m.GetPlatform(),
		OutputDir: outDir, MaxOutputBytes: m.GetLimits().GetDiskBytes(),
		BeforeStart: func(ctx context.Context, addr netip.Addr) error {
			return a.setBuildEgress(ctx, m.GetBuildId(), m.GetTenantId(), m.GetEgress(), addr)
		},
	}, log)
	switch {
	case err == nil:
	case errors.Is(context.Cause(bctx), errBuildTimeout) && ctx.Err() == nil:
		return nil, fail(domain.BuildFailed, domain.BuildErrTimeout, "the build step exceeded %s", timeout)
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, docker.ErrBuildFailed):
		return nil, fail(domain.BuildFailed, domain.BuildErrFailed, "a build command failed; see the build log")
	case errors.Is(err, docker.ErrBuildOutputTooLarge):
		return nil, fail(domain.BuildRejected, domain.BuildErrImageTooLarge, "the image is larger than the build disk limit")
	default:
		return nil, err
	}
	// scan（结构检查、规范化、冒烟与漏洞扫描）→ publish
	phase := func(p string) {
		a.sendBuildStatus(&tunnelv1.ImageBuildStatus{BuildId: m.GetBuildId(), TenantId: m.GetTenantId(), Phase: p})
	}
	phase(domain.BuildScanning)
	return r.publish(ctx, m, base, outDir, dir, log, phase)
}

// executeRescan 重新扫描已推送的产物：按 digest 拉取（单仓库拉取令牌），扫描后回报 built（digest 与层不变，不推送）。
func (a *Agent) executeRescan(ctx context.Context, m *tunnelv1.RunImageBuild, dir string, log *buildLog) (*tunnelv1.ImageBuildStatus, error) {
	r := a.builds
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	_, _ = fmt.Fprintf(log, "[prepare] rescanning %s\n", m.GetRescanImage())
	base, err := r.ensureBase(ctx, m.GetBaseImage(), m.GetPlatform(), m.GetBaseAuth().GetToken())
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "pull base image: %v", err)
	}
	ref, err := name.NewDigest(m.GetRescanImage())
	if err != nil {
		return nil, fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "the image must be pinned by digest")
	}
	img, err := remote.Image(ref, r.remoteOptions(ctx, m.GetRescanAuth().GetToken())...)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "pull the image: %v", redact(err.Error(), m.GetRescanAuth().GetToken()))
	}
	a.sendBuildStatus(&tunnelv1.ImageBuildStatus{BuildId: m.GetBuildId(), TenantId: m.GetTenantId(), Phase: domain.BuildScanning})
	st, first, err := builtStatus(img, base)
	if err != nil {
		return nil, err
	}
	if d, err := img.Digest(); err != nil || d.String() != ref.DigestStr() {
		return nil, fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "the pulled image does not match its digest")
	}
	tarPath := filepath.Join(dir, "image.tar")
	if err := tarball.WriteToFile(tarPath, smokeTag(m.GetBuildId()), img); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "write the image archive: %v", redact(err.Error(), m.GetRescanAuth().GetToken()))
	}
	diffs, err := diffIDs(img)
	if err != nil {
		return nil, err
	}
	if st.Scan, err = r.scanImage(ctx, m, tarPath, diffs[:min(first, len(diffs))], log); err != nil {
		return nil, err
	}
	st.ImageDigest = ref.DigestStr()
	return st, nil
}

func smokeTag(buildID string) name.Tag {
	t, _ := name.NewTag(docker.SmokeImageRef(buildID)) // 固定格式，构建 ID 已校验
	return t
}

// builtStatus 返回产物的层信息（基础层标记、新增层大小），并检查产物以基础镜像的层开头。
func builtStatus(img v1.Image, base baseImage) (*tunnelv1.ImageBuildStatus, int, error) {
	mf, err := img.Manifest()
	if err != nil {
		return nil, 0, fail(domain.BuildFailed, domain.BuildErrPublishFailed, "read the image manifest: %v", err)
	}
	built := make([]string, 0, len(mf.Layers))
	for _, l := range mf.Layers {
		built = append(built, l.Digest.String())
	}
	first, err := domain.CheckBaseLayers(base.layers, built)
	if err != nil {
		return nil, 0, fail(domain.BuildRejected, domain.BuildErrBaseModified, "the image does not start with the base image layers")
	}
	st := &tunnelv1.ImageBuildStatus{Phase: domain.BuildBuilt}
	for i, l := range mf.Layers {
		isBase := i < first
		if !isBase {
			st.AddedBytes += l.Size
		}
		st.Layers = append(st.Layers, &tunnelv1.ImageLayer{Digest: l.Digest.String(), Size: l.Size, Base: isBase})
	}
	return st, first, nil
}

func runtimeName(rt string) string {
	if rt == "" {
		return "runc"
	}
	return rt
}

// renderBuildContext 用与控制面相同的渲染函数写出构建上下文，并核对 Dockerfile 摘要（规范与修订一致）。
func renderBuildContext(m *tunnelv1.RunImageBuild, dir string) error {
	spec, err := domain.ParseCustomImageSpec(m.GetSpec())
	if err != nil {
		return fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "invalid spec: %v", err)
	}
	// 疑似密钥只按总要检测的范围（文件内容）核对：环境变量值与构建命令的检测是租户策略（第 52 项），已由控制面执行。
	rendered, _, err := domain.RenderCustomImageWith(spec, domain.SecretScanFilesOnly)
	if err != nil {
		return fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "render spec: %v", err)
	}
	sum := sha256.Sum256([]byte(rendered.Dockerfile))
	if hex.EncodeToString(sum[:]) != m.GetDockerfileSha256() {
		return fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "the rendered Dockerfile does not match the revision (node and control plane versions differ)")
	}
	files := append([]domain.ContextFile{{Path: "Dockerfile", Mode: "0644", Content: rendered.Dockerfile}}, rendered.Files...)
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // 复制进镜像的目录权限（plan 2.2：父目录 0755）
			return err
		}
		var mode uint32
		if _, err := fmt.Sscanf(f.Mode, "%o", &mode); err != nil {
			return fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "invalid mode of %s", f.Path)
		}
		if err := os.WriteFile(p, []byte(f.Content), os.FileMode(mode&0o777)); err != nil {
			return err
		}
		if err := os.Chmod(p, os.FileMode(mode&0o777)); err != nil { // 不受 umask 影响
			return err
		}
	}
	return nil
}

type baseImage struct {
	dir, digest string
	layers      []string
}

func (r *buildRunner) remoteOptions(ctx context.Context, token string) []remote.Option {
	opts := []remote.Option{remote.WithContext(ctx)}
	if token != "" {
		opts = append(opts, remote.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: token})))
	}
	if r.opts.Transport != nil {
		opts = append(opts, remote.WithTransport(r.opts.Transport))
	}
	return opts
}

// ensureBase 按 digest 拉取基础镜像（指定架构）为 OCI layout，本地缓存（同一 digest 串行拉取一次）。
func (r *buildRunner) ensureBase(ctx context.Context, ref, platform, token string) (baseImage, error) {
	digestRef, err := name.NewDigest(ref)
	if err != nil {
		return baseImage{}, fmt.Errorf("base image must be pinned by digest: %w", err)
	}
	plat, err := v1.ParsePlatform(platform)
	if err != nil {
		return baseImage{}, err
	}
	opts := append(r.remoteOptions(ctx, token), remote.WithPlatform(*plat))
	img, err := remote.Image(digestRef, opts...)
	if err != nil {
		return baseImage{}, err
	}
	d, err := img.Digest()
	if err != nil {
		return baseImage{}, err
	}
	mf, err := img.Manifest()
	if err != nil {
		return baseImage{}, err
	}
	out := baseImage{dir: filepath.Join(r.opts.WorkDir, "base", d.Hex), digest: d.String()}
	for _, l := range mf.Layers {
		out.layers = append(out.layers, l.Digest.String())
	}
	r.mu.Lock()
	lock := r.bases[d.Hex]
	if lock == nil {
		lock = &sync.Mutex{}
		r.bases[d.Hex] = lock
	}
	r.mu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	if _, err := os.Stat(filepath.Join(out.dir, "index.json")); err == nil {
		return out, nil
	}
	if err := os.MkdirAll(filepath.Dir(out.dir), 0o700); err != nil {
		return baseImage{}, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(out.dir), ".pull-")
	if err != nil {
		return baseImage{}, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	lp, err := layout.Write(tmp, empty.Index)
	if err != nil {
		return baseImage{}, err
	}
	if err := lp.AppendImage(img); err != nil {
		return baseImage{}, err
	}
	if err := os.Rename(tmp, out.dir); err != nil {
		return baseImage{}, err
	}
	return out, nil
}

// publish 检查与规范化产物、冒烟、扫描，检查新增层上限与存储配额后推送到 staging 标签，返回 built 结果（含扫描结果）。
func (r *buildRunner) publish(ctx context.Context, m *tunnelv1.RunImageBuild, base baseImage, outDir, workDir string, log io.Writer,
	phase func(string),
) (*tunnelv1.ImageBuildStatus, error) {
	idx, err := layout.ImageIndexFromPath(outDir)
	if err != nil {
		return nil, fail(domain.BuildFailed, domain.BuildErrPublishFailed, "read the build output: %v", err)
	}
	im, err := idx.IndexManifest()
	if err != nil || len(im.Manifests) != 1 {
		return nil, fail(domain.BuildFailed, domain.BuildErrPublishFailed, "the build output must contain exactly one image")
	}
	img, err := idx.Image(im.Manifests[0].Digest)
	if err != nil {
		return nil, fail(domain.BuildFailed, domain.BuildErrPublishFailed, "read the built image: %v", err)
	}
	_, first, err := builtStatus(img, base)
	if err != nil {
		return nil, err
	}
	// 结构检查与规范化（plan 2.3）。
	_, _ = fmt.Fprintf(log, "[check] checking the image configuration, platform components and accounts\n")
	cr, err := r.checkImage(ctx, base, img, first, workDir, log)
	var rej *imageRejected
	switch {
	case errors.As(err, &rej):
		return nil, fail(domain.BuildRejected, rej.V.Code, "%s", strings.TrimSpace(rej.V.Path+" "+rej.V.Message))
	case err != nil:
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fail(domain.BuildFailed, domain.BuildErrPublishFailed, "check the image: %v", err)
	}
	img = cr.img
	st, _, err := builtStatus(img, base)
	if err != nil {
		return nil, err
	}
	st.StrippedFiles = cr.stripped
	if limit := m.GetMaxAddedBytes(); limit > 0 && st.AddedBytes > limit {
		return nil, fail(domain.BuildRejected, domain.BuildErrImageTooLarge, "the added layers (%d bytes) exceed the limit of %d bytes", st.AddedBytes, limit)
	}
	if r.opts.Scanner == nil {
		return nil, fail(domain.BuildFailed, domain.BuildErrPublishFailed, "this build machine has no scanner configured")
	}
	tarPath := filepath.Join(workDir, "image.tar")
	if err := tarball.WriteToFile(tarPath, smokeTag(m.GetBuildId()), img); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fail(domain.BuildFailed, domain.BuildErrPublishFailed, "write the image archive: %v", err)
	}
	// 冒烟（plan 2.3 第 6 点）。
	spec, _ := domain.ParseCustomImageSpec(m.GetSpec()) // prepare 已校验
	envNames := make([]string, 0, len(spec.Env))
	for k := range spec.Env {
		envNames = append(envNames, k)
	}
	_, _ = fmt.Fprintf(log, "[smoke] running the smoke checks without network\n")
	err = r.opts.Scanner.RunSmoke(ctx, docker.SmokeSpec{
		BuildID: m.GetBuildId(), TenantID: m.GetTenantId(), ImageTar: tarPath, SandboxRuntime: m.GetSandboxRuntime(),
		CPUMillis: 1000, MemoryBytes: 1 << 30, Script: smokeScript(envNames), Timeout: smokeTimeout,
	}, log)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, docker.ErrSmokeFailed):
		return nil, fail(domain.BuildRejected, domain.BuildErrSmokeFailed, "the smoke checks failed; see the build log")
	default:
		r.logWarn("run smoke checks", m.GetBuildId(), err)
		return nil, fail(domain.BuildFailed, domain.BuildErrSmokeFailed, "the smoke checks could not run")
	}
	// 漏洞扫描（扫描失败不在这里结束构建：结果上报后由控制面按扫描失败阻断，可重新扫描）。
	diffs, err := diffIDs(img)
	if err != nil {
		return nil, err
	}
	if st.Scan, err = r.scanImage(ctx, m, tarPath, diffs[:min(first, len(diffs))], log); err != nil {
		return nil, err
	}
	// publish：存储配额（新增层中租户尚未存放的部分，按 digest 去重）与推送。
	phase(domain.BuildPublishing)
	if m.GetStorageLimited() {
		layers := make([]imagebuild.Layer, 0, len(st.Layers))
		for _, l := range st.Layers {
			layers = append(layers, imagebuild.Layer{Digest: l.GetDigest(), Size: l.GetSize(), Base: l.GetBase()})
		}
		newBytes := imagebuild.StorageNewBytes(layers, m.GetStoredLayers())
		if newBytes > m.GetStorageRemainingBytes() {
			return nil, fail(domain.BuildRejected, domain.BuildErrQuotaExceeded,
				"pushing %d new bytes would exceed the image storage quota (%d bytes left)", newBytes, max(m.GetStorageRemainingBytes(), 0))
		}
	}
	tag, err := name.NewTag(m.GetPushRepository() + ":" + m.GetPushTag())
	if err != nil {
		return nil, fail(domain.BuildFailed, domain.BuildErrPublishFailed, "invalid push target")
	}
	_, _ = fmt.Fprintf(log, "[publish] pushing %s (%d new layers, %d bytes)\n", tag.String(), len(st.Layers)-first, st.AddedBytes)
	if err := remote.Write(tag, img, r.remoteOptions(ctx, m.GetPushToken())...); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fail(domain.BuildFailed, domain.BuildErrPublishFailed, "push the image: %v", redact(err.Error(), m.GetPushToken()))
	}
	d, err := img.Digest()
	if err != nil {
		return nil, err
	}
	st.ImageDigest = d.String()
	_, _ = fmt.Fprintf(log, "[publish] pushed %s@%s\n", m.GetPushRepository(), st.ImageDigest)
	return st, nil
}

func redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if len(sec) >= 8 {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return s
}

// setBuildEgress 登记构建容器的出站规则（固定地址）并重新生成策略文件，等待代理加载后再启动构建。
func (a *Agent) setBuildEgress(ctx context.Context, buildID, tenantID string, rules *tunnelv1.EgressRules, addr netip.Addr) error {
	if a.egress == nil || !addr.IsValid() {
		return nil
	}
	if rules == nil {
		rules = &tunnelv1.EgressRules{}
	}
	a.egressMu.Lock()
	if a.buildEgress == nil {
		a.buildEgress = map[string]buildEgressEntry{}
	}
	a.buildEgress[buildID] = buildEgressEntry{tenantID: tenantID, rules: rules, addr: addr}
	a.egressMu.Unlock()
	if err := a.renderEgress(ctx, nil, false); err != nil {
		return fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "write the egress policy: %v", err)
	}
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(a.builds.opts.EgressSettle):
	}
	return nil
}

func (a *Agent) clearBuildEgress(ctx context.Context, buildID string) {
	a.egressMu.Lock()
	_, ok := a.buildEgress[buildID]
	delete(a.buildEgress, buildID)
	a.egressMu.Unlock()
	if ok && a.egress != nil {
		if err := a.renderEgress(ctx, nil, true); err != nil {
			a.logger.Warn("write egress policy", "error", err)
		}
	}
}

// buildPolicyKey 是构建在策略文件中的策略名。
func buildPolicyKey(buildID string) string { return "build:" + buildID }

// mergeBuildEgress 返回实例策略加上进行中构建的策略（构建以构建 ID 作为客户端 ID）与构建的固定地址。
func mergeBuildEgress(p *tunnelv1.EgressPolicy, builds map[string]buildEgressEntry) (*tunnelv1.EgressPolicy, map[string]netip.Addr) {
	out := &tunnelv1.EgressPolicy{Policies: map[string]*tunnelv1.EgressRules{}}
	if p != nil {
		out.Version = p.GetVersion()
		out.Instances = append(out.Instances, p.GetInstances()...)
		for k, v := range p.GetPolicies() {
			out.Policies[k] = v
		}
	}
	static := map[string]netip.Addr{}
	ids := make([]string, 0, len(builds))
	for id := range builds {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		b := builds[id]
		out.Instances = append(out.Instances, &tunnelv1.EgressInstance{InstanceId: id, TenantId: b.tenantID, Policy: buildPolicyKey(id)})
		out.Policies[buildPolicyKey(id)] = b.rules
		static[id] = b.addr
	}
	if len(ids) > 0 {
		out.Version += "+builds:" + strings.Join(ids, ",")
	}
	return out, static
}

// ---------- 日志 ----------

// buildLogFlushInterval 是日志分块的发送间隔。
const buildLogFlushInterval = time.Second

// buildLog 把构建输出按行切成 ≤ 64 KiB 的分块，掩码后经隧道上报；超过上限时截断。并发安全。
type buildLog struct {
	a                 *Agent
	buildID, tenantID string
	limit             int64
	secrets           []string

	mu        sync.Mutex
	buf       []byte
	seq       int32
	sent      int64
	truncated bool
	closed    bool
	stop      chan struct{}
	done      chan struct{}
}

func newBuildLog(a *Agent, buildID, tenantID string, limit int64, secrets []string) *buildLog {
	if limit <= 0 {
		limit = 10 << 20
	}
	l := &buildLog{a: a, buildID: buildID, tenantID: tenantID, limit: limit, stop: make(chan struct{}), done: make(chan struct{})}
	for _, s := range secrets {
		if len(s) >= 8 {
			l.secrets = append(l.secrets, s)
		}
	}
	go func() {
		defer close(l.done)
		t := time.NewTicker(buildLogFlushInterval)
		defer t.Stop()
		for {
			select {
			case <-l.stop:
				return
			case <-t.C:
				l.flush(false)
			}
		}
	}()
	return l
}

// Write 缓冲输出；缓冲超过一个分块时立即发送完整的行。
func (l *buildLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	if !l.closed && !l.truncated {
		l.buf = append(l.buf, p...)
	}
	full := len(l.buf) >= domain.MaxBuildLogChunk
	l.mu.Unlock()
	if full {
		l.flush(false)
	}
	return len(p), nil
}

// Close 发送剩余的输出并停止。
func (l *buildLog) Close() {
	close(l.stop)
	<-l.done
	l.flush(true)
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
}

// flush 发送缓冲中的完整行（final 时全部发送）。
func (l *buildLog) flush(final bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.buf) > 0 && !l.truncated {
		n := len(l.buf)
		if n > domain.MaxBuildLogChunk-1024 {
			n = domain.MaxBuildLogChunk - 1024 // 留出掩码替换的余量
		}
		if !final || n < len(l.buf) {
			if i := bytes.LastIndexByte(l.buf[:n], '\n'); i >= 0 {
				n = i + 1
			} else if n < domain.MaxBuildLogChunk-1024 && !final {
				return // 等待行结束
			}
		}
		for k := n; k > 0 && k < len(l.buf); k-- {
			if utf8.RuneStart(l.buf[k]) {
				n = k
				break
			}
		}
		chunk := []byte(redact(string(l.buf[:n]), l.secrets...))
		l.buf = l.buf[n:]
		trunc := false
		if l.sent+int64(len(chunk)) > l.limit {
			chunk = chunk[:max(l.limit-l.sent, 0)]
			for len(chunk) > 0 && !utf8.Valid(chunk) {
				chunk = chunk[:len(chunk)-1]
			}
			trunc, l.truncated, l.buf = true, true, nil
		}
		l.sent += int64(len(chunk))
		l.a.sendReliable(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_ImageBuildLog{ImageBuildLog: &tunnelv1.ImageBuildLog{
			BuildId: l.buildID, TenantId: l.tenantID, Seq: l.seq, Data: chunk, Truncated: trunc,
		}}})
		l.seq++
	}
}

func (a *Agent) sendBuildStatus(st *tunnelv1.ImageBuildStatus) {
	a.sendReliable(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_ImageBuildStatus{ImageBuildStatus: st}})
}

// sendReliable 发送构建消息，隧道短暂中断时重试（最多约 30 秒）；仍未送达的结果由控制面按构建机失联处理。
func (a *Agent) sendReliable(msg *tunnelv1.AgentMessage) {
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return
	}
	for attempt := range 10 {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := s.Send(ctx, msg)
		cancel()
		if err == nil {
			return
		}
		if attempt == 9 {
			a.logger.Warn("build message not delivered", "error", err)
			return
		}
		time.Sleep(3 * time.Second)
	}
}
