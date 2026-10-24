package docker

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// 自定义镜像构建（CI3，plan-custom-images.md 4.3 / 4.4）：每次构建一个一次性的 rootless BuildKit 容器。容器接入本次构建
// 独立的网络（与实例相同：只能经本节点的出站代理访问外网，代理按固定地址识别构建、套用租户的出站规则），不挂载 Docker
// 套接字与主机路径，不注入任何凭据；构建上下文与基础镜像的 OCI layout 在启动前复制进容器，产物在退出后复制出来。

// LabelBuild 标记构建容器（值为构建 ID）；构建容器不带 LabelInstance，不出现在实例对账与用量中。
const LabelBuild = "opengent.build_id"

// buildHome 是 rootless BuildKit 镜像中 user（uid 1000）的家目录。
const (
	buildHome = "/home/user"
	buildUID  = 1000
	// buildHostNumber 是构建容器在构建网络中的固定主机号（代理为 14），使出站策略能在容器启动前写好。
	buildHostNumber = 2
)

// ErrBuildFailed 表示构建命令以非零状态退出（规范中的命令失败、包不存在、出站被拦截等）。
var ErrBuildFailed = errors.New("build failed")

// ErrBuildOutputTooLarge 表示产物超过上限。
var ErrBuildOutputTooLarge = errors.New("build output is too large")

// BuildSpec 是一次构建在本节点上的参数。
type BuildSpec struct {
	BuildID, TenantID string
	// Image 是 rootless BuildKit 镜像（digest 固定）。
	Image          string
	SandboxRuntime string
	CPUMillis      int64
	MemoryBytes    int64
	// ContextDir 是渲染好的构建上下文（Dockerfile、files/、环境变量脚本）；BaseDir 是基础镜像的 OCI layout，BaseDigest 是
	// 其中的 manifest digest（Dockerfile 的 FROM base 绑定到它）。
	ContextDir, BaseDir, BaseDigest string
	Platform                        string
	// OutputDir 接收产物的 OCI layout；MaxOutputBytes 是解包后的大小上限。
	OutputDir      string
	MaxOutputBytes int64
	// BeforeStart 在容器创建后、启动前调用（出站代理模式下 addr 是容器的固定地址，用于写入出站策略）。
	BeforeStart func(ctx context.Context, addr netip.Addr) error
}

func buildCmd(spec BuildSpec) []string {
	return []string{
		"build", "--frontend", "dockerfile.v0",
		"--local", "context=" + buildHome + "/context", "--local", "dockerfile=" + buildHome + "/context",
		"--oci-layout", "base=" + buildHome + "/base",
		"--opt", "context:base=oci-layout://base@" + spec.BaseDigest,
		"--opt", "platform=" + spec.Platform,
		"--output", "type=oci,dest=" + buildOutputDir + "/image.tar",
		"--progress", "plain",
	}
}

// RunBuild 运行一次构建并把产物 OCI layout 解包到 spec.OutputDir；构建日志写入 log。ctx 取消时终止容器（容器与网络
// 由 CleanupBuild 删除）。
func (p *Provider) RunBuild(ctx context.Context, spec BuildSpec, log io.Writer) error {
	if spec.BuildID == "" || spec.TenantID == "" || spec.Image == "" || spec.BaseDigest == "" {
		return errors.New("build id, tenant id, builder image and base digest are required")
	}
	proxy, err := p.ensureNetwork(ctx, spec.BuildID, spec.TenantID)
	if err != nil {
		return err
	}
	if err := p.ensureImage(ctx, spec.Image, ""); err != nil {
		return err
	}
	name := containerName(spec.BuildID)
	if err := p.removeBuildContainer(ctx, name); err != nil {
		return fmt.Errorf("remove stale %s: %w", name, err)
	}
	netName := p.instanceNetwork(spec.BuildID, spec.TenantID)
	endpoint := &network.EndpointSettings{}
	var (
		addr netip.Addr
		dns  []netip.Addr
	)
	ispec := Spec{InstanceID: spec.BuildID, SandboxRuntime: spec.SandboxRuntime}
	if proxy.IsValid() {
		addr = hostAddr(netip.PrefixFrom(proxy, instanceSubnetBits).Masked(), buildHostNumber)
		endpoint.IPAMConfig = &network.EndpointIPAMConfig{IPv4Address: addr}
		dns = []netip.Addr{proxy}
		ispec.DNS = dns
		if err := p.writeResolvConf(ispec, proxy); err != nil {
			return err
		}
	}
	pids := p.opts.PidsLimit
	_, err = p.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{
			Image: spec.Image, Entrypoint: []string{"buildctl-daemonless.sh"}, Cmd: buildCmd(spec),
			Env:    []string{"BUILDKITD_FLAGS=--oci-worker-no-process-sandbox"},
			Labels: map[string]string{LabelManaged: "true", LabelBuild: spec.BuildID, LabelTenant: spec.TenantID},
		},
		HostConfig: &container.HostConfig{
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
			// rootless BuildKit 需要创建用户命名空间（newuidmap 是 setuid 程序，因此不能设置 no-new-privileges），
			// 默认 seccomp / AppArmor 配置禁止 unshare 与 mount；放宽只作用于这个一次性容器。多租户部署时容器运行在
			// gVisor / Kata 中，放宽的系统调用只到达沙箱内核。
			CapDrop:     []string{"ALL"},
			CapAdd:      []string{"SETUID", "SETGID"},
			SecurityOpt: []string{"seccomp=unconfined", "apparmor=unconfined"},
			Resources: container.Resources{
				NanoCPUs: spec.CPUMillis * 1_000_000, Memory: spec.MemoryBytes, MemorySwap: spec.MemoryBytes, PidsLimit: &pids,
			},
			Runtime: spec.SandboxRuntime, NetworkMode: container.NetworkMode(netName), DNS: dns,
			Mounts: buildMounts(p.resolvMounts(ispec)),
		},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{netName: endpoint}},
	})
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	pr, pw := io.Pipe()
	go func() { _ = pw.CloseWithError(writeBuildInput(pw, spec)) }()
	_, err = p.cli.CopyToContainer(ctx, name, client.CopyToContainerOptions{DestinationPath: buildHome, Content: pr, CopyUIDGID: true})
	_ = pr.Close()
	if err != nil {
		return fmt.Errorf("copy build input into %s: %w", name, err)
	}
	if spec.BeforeStart != nil {
		if err := spec.BeforeStart(ctx, addr); err != nil {
			return err
		}
	}
	if err := p.startContainer(ctx, name); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	logsDone := make(chan struct{})
	go func() {
		defer close(logsDone)
		rc, err := p.cli.ContainerLogs(context.WithoutCancel(ctx), name, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
		if err != nil {
			return
		}
		defer func() { _ = rc.Close() }()
		_, _ = stdcopy.StdCopy(log, log, rc)
	}()
	wait := p.cli.ContainerWait(context.WithoutCancel(ctx), name, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	var exit int64
	select {
	case <-ctx.Done():
		kctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
		_, _ = p.cli.ContainerKill(kctx, name, client.ContainerKillOptions{})
		cancel()
		<-logsDone
		return context.Cause(ctx)
	case err := <-wait.Error:
		return fmt.Errorf("wait %s: %w", name, err)
	case res := <-wait.Result:
		exit = res.StatusCode
	}
	<-logsDone
	if exit != 0 {
		return fmt.Errorf("%w: builder exited with status %d", ErrBuildFailed, exit)
	}
	res, err := p.cli.CopyFromContainer(ctx, name, client.CopyFromContainerOptions{SourcePath: buildOutputDir + "/image.tar"})
	if err != nil {
		return fmt.Errorf("copy build output from %s: %w", name, err)
	}
	defer func() { _ = res.Content.Close() }()
	outer := tar.NewReader(res.Content)
	for {
		h, err := outer.Next()
		if err != nil {
			return fmt.Errorf("read build output: %w", err)
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == "image.tar" {
			return ExtractOCILayout(outer, spec.OutputDir, spec.MaxOutputBytes)
		}
	}
}

const stopTimeout = 30 * time.Second

// buildOutputDir 是构建容器中 BuildKit 写出产物的目录。
const buildOutputDir = buildHome + "/out"

// buildMounts 返回构建容器的挂载：产物目录是匿名卷。gVisor（runsc）默认把容器根文件系统的写入放在沙箱内的覆盖层中
// （--overlay2=root:self），容器退出后 docker cp 读不到这些文件（CI7 测试机验收发现，构建以 BUILD_FAILED 结束）；
// 卷经 gofer 写到主机，runc 与 gVisor 下都能复制出来。卷随容器删除（removeBuildContainer）。
func buildMounts(resolv []mount.Mount) []mount.Mount {
	return append([]mount.Mount{{Type: mount.TypeVolume, Target: buildOutputDir}}, resolv...)
}

// removeBuildContainer 强制删除构建、冒烟或扫描容器及其匿名卷（产物卷、扫描卷，以及 BuildKit 镜像声明的 VOLUME
// /home/user/.local/share/buildkit——构建缓存，可达数 GB；不删除时每次构建都在主机上留下一个卷）。容器不存在时不报错。
func (p *Provider) removeBuildContainer(ctx context.Context, name string) error {
	if _, err := p.cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !errdefs.IsNotFound(err) {
		return err
	}
	return nil
}

// CleanupBuild 删除构建容器、冒烟与扫描容器、冒烟镜像、构建网络与 resolv.conf（幂等）。
func (p *Provider) CleanupBuild(ctx context.Context, buildID string) error {
	for _, name := range []string{containerName(buildID), smokeContainer(buildID), scanContainer(buildID)} {
		if err := p.removeBuildContainer(ctx, name); err != nil {
			return fmt.Errorf("remove build %s: %w", name, err)
		}
	}
	if _, err := p.cli.ImageRemove(ctx, SmokeImageRef(buildID), client.ImageRemoveOptions{Force: true, PruneChildren: true}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove smoke image of %s: %w", buildID, err)
	}
	if p.opts.Egress != nil && p.opts.Egress.PolicyDir != "" {
		if err := os.Remove(resolvPath(p.opts.Egress.PolicyDir, buildID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return p.removeInstanceNetwork(ctx, buildID)
}

// ListBuilds 返回本节点上的构建容器（Node Agent 启动时清理上次退出时遗留的构建）。
func (p *Provider) ListBuilds(ctx context.Context) ([]string, error) {
	res, err := p.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", LabelBuild)})
	if err != nil {
		return nil, fmt.Errorf("list build containers: %w", err)
	}
	var out []string
	for _, c := range res.Items {
		if id := c.Labels[LabelBuild]; id != "" && c.Labels[LabelManaged] == "true" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// writeBuildInput 写出复制进构建容器的 tar：context/、base/ 与空的 out/，属主为 BuildKit 的 user（uid 1000）。
func writeBuildInput(w io.Writer, spec BuildSpec) error {
	tw := tar.NewWriter(w)
	for _, d := range []struct{ src, dst string }{{spec.ContextDir, "context"}, {spec.BaseDir, "base"}} {
		if err := addTree(tw, d.src, d.dst); err != nil {
			return err
		}
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "out/", Mode: 0o755, Uid: buildUID, Gid: buildUID}); err != nil {
		return err
	}
	return tw.Close()
}

func addTree(tw *tar.Writer, root, prefix string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := path.Join(prefix, filepath.ToSlash(rel))
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: int64(info.Mode().Perm()), Uid: buildUID, Gid: buildUID})
		case info.Mode().IsRegular():
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: int64(info.Mode().Perm()), Size: info.Size(), Uid: buildUID, Gid: buildUID}); err != nil {
				return err
			}
			f, err := os.Open(p) //nolint:gosec // 构建工作目录中由 Node Agent 写出的文件
			if err != nil {
				return err
			}
			_, err = io.Copy(tw, f)
			_ = f.Close()
			return err
		default:
			return fmt.Errorf("unexpected file type in build input: %s", name)
		}
	})
}

// ExtractOCILayout 把构建产物（OCI layout 的 tar，内容来自不可信的构建步骤）解包到 dir：只接受 oci-layout、index.json
// 与 blobs/<算法>/<摘要> 下的普通文件，拒绝路径穿越、链接与设备文件，总大小不超过 max（0 表示不限）。
func ExtractOCILayout(r io.Reader, dir string, limit int64) error {
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o700); err != nil {
		return err
	}
	tr := tar.NewReader(r)
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read image layout: %w", err)
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg || !layoutEntryAllowed(name) {
			return fmt.Errorf("unexpected entry %q in image layout", h.Name)
		}
		total += h.Size
		if limit > 0 && total > limit {
			return ErrBuildOutputTooLarge
		}
		f, err := os.OpenFile(filepath.Join(dir, filepath.FromSlash(name)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // 名称已校验
		if err != nil {
			return err
		}
		_, err = io.CopyN(f, tr, h.Size)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
}

func layoutEntryAllowed(name string) bool {
	switch name {
	case "oci-layout", "index.json":
		return true
	}
	parts := strings.Split(name, "/")
	if len(parts) != 3 || parts[0] != "blobs" || parts[1] != "sha256" || len(parts[2]) != 64 {
		return false
	}
	for _, c := range parts[2] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
