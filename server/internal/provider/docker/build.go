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
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// 构建容器不带 LabelInstance，避免混入实例对账与用量统计。
const LabelBuild = "opengent.build_id"

const (
	buildHome = "/home/user"
	buildUID  = 1000
	// 构建网络中的固定主机号（代理为 .14），使出站策略可在启动前写入。
	buildHostNumber = 2
)

var ErrBuildFailed = errors.New("build failed")

var ErrBuildOutputTooLarge = errors.New("build output is too large")

type BuildSpec struct {
	BuildID, TenantID               string
	Image                           string
	SandboxRuntime                  string
	CPUMillis                       int64
	MemoryBytes                     int64
	ContextDir, BaseDir, BaseDigest string
	Platform                        string
	OutputDir                       string
	MaxOutputBytes                  int64
	BeforeStart                     func(ctx context.Context, addr netip.Addr) error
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

// 容器与网络由调用方通过 CleanupBuild 清理。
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
			// rootless BuildKit 需 userns/mount（newuidmap 为 setuid，不能设 no-new-privileges），须放宽 seccomp/AppArmor；多租户下受 gVisor 沙箱内核隔离。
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
	exit, err := p.waitContainer(ctx, name, log)
	if err != nil {
		return err
	}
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

const buildOutputDir = buildHome + "/out"

// 产物目录须用匿名卷：gVisor（--overlay2=root:self）退出后 docker cp 读不到 rootfs 覆盖层，卷经 gofer 落盘。
func buildMounts(resolv []mount.Mount) []mount.Mount {
	return append([]mount.Mount{{Type: mount.TypeVolume, Target: buildOutputDir}}, resolv...)
}

// 必须同时删除匿名卷，避免 BuildKit 缓存卷每次构建泄漏数 GB。
func (p *Provider) removeBuildContainer(ctx context.Context, name string) error {
	if _, err := p.cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !errdefs.IsNotFound(err) {
		return err
	}
	return nil
}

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
