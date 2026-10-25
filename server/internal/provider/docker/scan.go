package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/imagebuild"
)

// 自定义镜像的冒烟与漏洞扫描（CI4，plan-custom-images.md 2.3 第 6 点、6.1）。两者都在构建机上运行、都没有网络：
//   - 冒烟：把规范化后的产物载入本机 Docker，以 agent 用户（10001）在一次性容器中运行固定检查。产物内容来自租户，
//     与构建容器一样使用沙箱运行时（gVisor / Kata），去掉全部能力并设置 no-new-privileges；
//   - 扫描：平台固定 digest 的 Trivy 容器（受信代码，解析不可信内容），漏洞库以只读卷挂载，产物 tar 复制进容器，
//     报告复制出来后由 Node Agent 解析。
// 容器、载入的镜像与漏洞库卷都带 OpenGent 标签或固定前缀，只清理自己创建的对象。

// LabelTrivyDB 标记漏洞库卷（值为库的种类 db / java-db）。
const LabelTrivyDB = "opengent.trivy_db"

// SmokeImagePrefix 是冒烟时载入的产物镜像的仓库名前缀（opengent-build-smoke/<构建 ID>:latest）。
const SmokeImagePrefix = "opengent-build-smoke/"

// smokeUser 是冒烟检查使用的用户（Runtime 镜像中的 agent）。
const smokeUser = "10001:10001"

// ErrSmokeFailed 表示冒烟检查以非零状态退出。
var ErrSmokeFailed = errors.New("smoke checks failed")

// SmokeImageRef 返回构建的冒烟镜像引用（Node Agent 写 tarball 时用它作为标签）。
func SmokeImageRef(buildID string) string {
	return SmokeImagePrefix + strings.ToLower(buildID) + ":latest"
}

func smokeContainer(buildID string) string { return containerName(buildID) + "-smoke" }
func scanContainer(buildID string) string  { return containerName(buildID) + "-scan" }

// SmokeSpec 是一次冒烟检查。
type SmokeSpec struct {
	BuildID, TenantID string
	// ImageTar 是 docker-archive 格式的产物（标签为 SmokeImageRef）。
	ImageTar       string
	SandboxRuntime string
	CPUMillis      int64
	MemoryBytes    int64
	// Script 由 /bin/sh -c 执行；非零退出表示失败。
	Script  string
	Timeout time.Duration
}

// RunSmoke 载入产物并运行冒烟检查，输出写入 log。容器与载入的镜像在返回前删除。
func (p *Provider) RunSmoke(ctx context.Context, spec SmokeSpec, log io.Writer) error {
	ref := SmokeImageRef(spec.BuildID)
	defer p.removeSmoke(context.WithoutCancel(ctx), spec.BuildID)
	f, err := os.Open(spec.ImageTar)
	if err != nil {
		return err
	}
	res, err := p.cli.ImageLoad(ctx, f, client.ImageLoadWithQuiet(true))
	_ = f.Close()
	if err != nil {
		return fmt.Errorf("load the image: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res, 1<<20))
	_ = res.Close()
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	pids := p.opts.PidsLimit
	name := smokeContainer(spec.BuildID)
	_, err = p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{
			Image: ref, Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{spec.Script}, User: smokeUser,
			Env: []string{"HOME=/tmp"}, WorkingDir: "/tmp", NetworkDisabled: true,
			Labels: map[string]string{LabelManaged: "true", LabelBuild: spec.BuildID, LabelTenant: spec.TenantID},
		},
		HostConfig: &container.HostConfig{
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
			NetworkMode:   "none", CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges"},
			Runtime: spec.SandboxRuntime,
			Resources: container.Resources{
				NanoCPUs: spec.CPUMillis * 1_000_000, Memory: spec.MemoryBytes, MemorySwap: spec.MemoryBytes, PidsLimit: &pids,
			},
		},
	})
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	exit, err := p.runToCompletion(ctx, name, timeout, log)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("%w: exit status %d", ErrSmokeFailed, exit)
	}
	return nil
}

func (p *Provider) removeSmoke(ctx context.Context, buildID string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_ = p.removeBuildContainer(ctx, smokeContainer(buildID))
	_, _ = p.cli.ImageRemove(ctx, SmokeImageRef(buildID), client.ImageRemoveOptions{Force: true, PruneChildren: true})
}

// runToCompletion 启动容器、把输出写入 log 并等待退出（超时或 ctx 取消时终止容器）。
func (p *Provider) runToCompletion(ctx context.Context, name string, timeout time.Duration, log io.Writer) (int64, error) {
	if err := p.startContainer(ctx, name); err != nil {
		return 0, fmt.Errorf("start %s: %w", name, err)
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	exit, err := p.waitContainer(wctx, name, log)
	if err != nil && wctx.Err() != nil {
		if ctx.Err() != nil {
			return 0, context.Cause(ctx)
		}
		return 0, fmt.Errorf("%s did not finish within %s", name, timeout)
	}
	return exit, err
}

// waitContainer 让等待请求与日志流共享取消信号；终止容器失败也不能阻塞调用者退出。
func (p *Provider) waitContainer(ctx context.Context, name string, log io.Writer) (int64, error) {
	ioctx, cancel := context.WithCancel(ctx)
	logsDone := make(chan struct{})
	go func() {
		defer close(logsDone)
		if log == nil {
			return
		}
		rc, err := p.cli.ContainerLogs(ioctx, name, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
		if err != nil {
			return
		}
		defer func() { _ = rc.Close() }()
		_, _ = stdcopy.StdCopy(log, log, rc)
	}()
	defer func() {
		cancel()
		<-logsDone
	}()
	wait := p.cli.ContainerWait(ioctx, name, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	var exit int64
	select {
	case <-ctx.Done():
		cancel()
		// Docker 客户端的 Result 是无缓冲通道，取消与响应同时到达时也要接收，避免发送方泄漏。
		select {
		case <-wait.Result:
		case <-wait.Error:
		}
	case err := <-wait.Error:
		if ctx.Err() == nil {
			return 0, fmt.Errorf("wait %s: %w", name, err)
		}
	case res := <-wait.Result:
		exit = res.StatusCode
		select {
		case <-logsDone:
		case <-ctx.Done():
		}
	}
	if ctx.Err() != nil {
		kctx, kcancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
		_, _ = p.cli.ContainerKill(kctx, name, client.ContainerKillOptions{})
		kcancel()
		return 0, context.Cause(ctx)
	}
	return exit, nil
}

// ScanSpec 是一次 Trivy 扫描。
type ScanSpec struct {
	BuildID, TenantID string
	// Image 是 Trivy 镜像（digest 固定）。
	Image string
	// ImageTar 是 docker-archive 格式的产物。
	ImageTar string
	// DBVolume / JavaDBVolume 是漏洞库卷（EnsureScanDB 返回）；JavaDBVolume 为空时跳过 Java 归档。
	DBVolume, JavaDBVolume string
	SandboxRuntime         string
	CPUMillis, MemoryBytes int64
	Timeout                time.Duration
}

// maxScanReport 是读取的报告大小上限。
const maxScanReport = 256 << 20

// trivyCacheDir 是容器内的缓存目录：db 与 java-db 由只读卷挂载，其余（分析缓存）写在容器内。
const trivyCacheDir = "/tmp/trivy"

// TrivyArgs 返回扫描命令（离线；与 K8s 构建机相同，见 imagebuild.TrivyArgs）。
func TrivyArgs(timeout time.Duration, javaDB bool) []string {
	return imagebuild.TrivyArgs("/scan/image.tar", "/scan/report.json", trivyCacheDir, timeout, javaDB)
}

// RunScan 在一次性容器中运行 Trivy，返回 JSON 报告。
func (p *Provider) RunScan(ctx context.Context, spec ScanSpec, _ io.Writer) ([]byte, error) {
	if spec.Image == "" || spec.DBVolume == "" {
		return nil, errors.New("scanner image and vulnerability database are required")
	}
	if err := p.ensureImage(ctx, spec.Image, ""); err != nil {
		return nil, err
	}
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Minute
	}
	name := scanContainer(spec.BuildID)
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_ = p.removeBuildContainer(cctx, name)
	}()
	_ = p.removeBuildContainer(ctx, name)
	mounts := scanMounts(spec.DBVolume, spec.JavaDBVolume)
	pids := p.opts.PidsLimit
	_, err := p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{
			Image: spec.Image, Cmd: TrivyArgs(timeout, spec.JavaDBVolume != ""), NetworkDisabled: true,
			Labels: map[string]string{LabelManaged: "true", LabelBuild: spec.BuildID, LabelTenant: spec.TenantID},
		},
		HostConfig: &container.HostConfig{
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
			NetworkMode:   "none", CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges"},
			Runtime: spec.SandboxRuntime, Mounts: mounts,
			Resources: container.Resources{
				NanoCPUs: spec.CPUMillis * 1_000_000, Memory: spec.MemoryBytes, MemorySwap: spec.MemoryBytes, PidsLimit: &pids,
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", name, err)
	}
	pr, pw := io.Pipe()
	go func() { _ = pw.CloseWithError(writeScanInput(pw, spec.ImageTar)) }()
	_, err = p.cli.CopyToContainer(ctx, name, client.CopyToContainerOptions{DestinationPath: "/", Content: pr})
	_ = pr.Close()
	if err != nil {
		return nil, fmt.Errorf("copy the image into %s: %w", name, err)
	}
	var out bytes.Buffer
	exit, err := p.runToCompletion(ctx, name, timeout+time.Minute, &limitedWriter{w: &out, n: 64 << 10})
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, fmt.Errorf("trivy exited with status %d: %s", exit, lastLine(out.String()))
	}
	res, err := p.cli.CopyFromContainer(ctx, name, client.CopyFromContainerOptions{SourcePath: "/scan/report.json"})
	if err != nil {
		return nil, fmt.Errorf("copy the report from %s: %w", name, err)
	}
	defer func() { _ = res.Content.Close() }()
	tr := tar.NewReader(res.Content)
	for {
		h, err := tr.Next()
		if err != nil {
			return nil, fmt.Errorf("read the report: %w", err)
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == "report.json" {
			if h.Size > maxScanReport {
				return nil, errors.New("the scan report is too large")
			}
			return io.ReadAll(io.LimitReader(tr, maxScanReport))
		}
	}
}

// scanMounts 返回扫描容器的挂载：/scan（产物与报告）是匿名卷，原因与构建容器的产物卷相同（见 buildMounts）——
// gVisor 中写入容器根文件系统的报告在容器退出后 docker cp 读不到；漏洞库卷只读。
func scanMounts(dbVolume, javaDBVolume string) []mount.Mount {
	mounts := []mount.Mount{
		{Type: mount.TypeVolume, Target: "/scan"},
		{Type: mount.TypeVolume, Source: dbVolume, Target: trivyCacheDir + "/db", ReadOnly: true},
	}
	if javaDBVolume != "" {
		mounts = append(mounts, mount.Mount{Type: mount.TypeVolume, Source: javaDBVolume, Target: trivyCacheDir + "/java-db", ReadOnly: true})
	}
	return mounts
}

func writeScanInput(w io.Writer, imageTar string) error {
	f, err := os.Open(imageTar) //nolint:gosec // 构建工作目录中由 Node Agent 写出的文件
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "scan/", Mode: 0o755}); err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "scan/image.tar", Mode: 0o644, Size: st.Size()}); err != nil {
		return err
	}
	if _, err := io.Copy(tw, f); err != nil {
		return err
	}
	return tw.Close()
}

type limitedWriter struct {
	w io.Writer
	n int
}

// Write 只保留剩余额度内的输出，超出部分丢弃以限制扫描诊断的内存占用。
func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// ScanDBSpec 描述一份本机缓存的漏洞库：Dir 中的文件复制进名为 Volume 的卷（同名卷已存在时直接使用）。
type ScanDBSpec struct {
	// Kind 是 db 或 java-db；Volume 按库的内容命名（库更新后换新卷）。
	Kind, Volume, Dir string
	// HelperImage 用于把文件复制进卷（不启动），使用 Trivy 镜像即可。
	HelperImage string
}

// EnsureScanDB 准备只读挂载用的漏洞库卷，并删除同种类的旧卷（仍被扫描容器使用的旧卷删除失败时留到下次）。
func (p *Provider) EnsureScanDB(ctx context.Context, spec ScanDBSpec) error {
	if _, err := p.cli.VolumeInspect(ctx, spec.Volume, client.VolumeInspectOptions{}); err == nil {
		p.removeOldScanDBs(ctx, spec.Kind, spec.Volume)
		return nil
	} else if !errdefs.IsNotFound(err) {
		return fmt.Errorf("inspect volume %s: %w", spec.Volume, err)
	}
	if err := p.ensureImage(ctx, spec.HelperImage, ""); err != nil {
		return err
	}
	if _, err := p.cli.VolumeCreate(ctx, client.VolumeCreateOptions{
		Name: spec.Volume, Labels: map[string]string{LabelManaged: "true", LabelTrivyDB: spec.Kind},
	}); err != nil {
		return fmt.Errorf("create volume %s: %w", spec.Volume, err)
	}
	ok := false
	defer func() {
		if !ok {
			_, _ = p.cli.VolumeRemove(context.WithoutCancel(ctx), spec.Volume, client.VolumeRemoveOptions{Force: true})
		}
	}()
	helper := "og-trivy-" + spec.Kind + "-fill"
	_, _ = p.cli.ContainerRemove(ctx, helper, client.ContainerRemoveOptions{Force: true})
	if _, err := p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: helper,
		Config: &container.Config{
			Image: spec.HelperImage, Cmd: []string{"--version"}, NetworkDisabled: true,
			Labels: map[string]string{LabelManaged: "true", LabelTrivyDB: spec.Kind},
		},
		HostConfig: &container.HostConfig{
			NetworkMode: "none", Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: spec.Volume, Target: "/db"}},
		},
	}); err != nil {
		return fmt.Errorf("create %s: %w", helper, err)
	}
	defer func() {
		_, _ = p.cli.ContainerRemove(context.WithoutCancel(ctx), helper, client.ContainerRemoveOptions{Force: true})
	}()
	pr, pw := io.Pipe()
	go func() { _ = pw.CloseWithError(writeDirTar(pw, spec.Dir)) }()
	_, err := p.cli.CopyToContainer(ctx, helper, client.CopyToContainerOptions{DestinationPath: "/db", Content: pr})
	_ = pr.Close()
	if err != nil {
		return fmt.Errorf("copy the vulnerability database into %s: %w", spec.Volume, err)
	}
	ok = true
	p.removeOldScanDBs(ctx, spec.Kind, spec.Volume)
	return nil
}

func (p *Provider) removeOldScanDBs(ctx context.Context, kind, keep string) {
	res, err := p.cli.VolumeList(ctx, client.VolumeListOptions{Filters: client.Filters{}.Add("label", LabelTrivyDB+"="+kind)})
	if err != nil {
		return
	}
	for _, v := range res.Items {
		if v.Name != keep && v.Labels[LabelManaged] == "true" {
			_, _ = p.cli.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{})
		}
	}
}

// writeDirTar 写出目录中的普通文件（不递归，漏洞库目录只有库文件与 metadata.json）。
func writeDirTar(w io.Writer, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: e.Name(), Mode: 0o644, Size: info.Size()}); err != nil {
			return err
		}
		f, err := os.Open(filepath.Join(dir, e.Name())) //nolint:gosec // Node Agent 下载的漏洞库
		if err != nil {
			return err
		}
		_, err = io.Copy(tw, f)
		_ = f.Close()
		if err != nil {
			return err
		}
	}
	return tw.Close()
}
