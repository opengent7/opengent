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

const LabelTrivyDB = "opengent.trivy_db"

const SmokeImagePrefix = "opengent-build-smoke/"

const smokeUser = "10001:10001"

var ErrSmokeFailed = errors.New("smoke checks failed")

func SmokeImageRef(buildID string) string {
	return SmokeImagePrefix + strings.ToLower(buildID) + ":latest"
}

func smokeContainer(buildID string) string { return containerName(buildID) + "-smoke" }
func scanContainer(buildID string) string  { return containerName(buildID) + "-scan" }

type SmokeSpec struct {
	BuildID, TenantID string
	ImageTar          string
	SandboxRuntime    string
	CPUMillis         int64
	MemoryBytes       int64
	Script            string
	Timeout           time.Duration
}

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
		// external: Docker SDK ContainerWait Result channel is unbuffered and must still be drained on cancel to avoid leaking its goroutine.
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

type ScanSpec struct {
	BuildID, TenantID      string
	Image                  string
	ImageTar               string
	DBVolume, JavaDBVolume string
	SandboxRuntime         string
	CPUMillis, MemoryBytes int64
	Timeout                time.Duration
}

const maxScanReport = 256 << 20

const trivyCacheDir = "/tmp/trivy"

func TrivyArgs(timeout time.Duration, javaDB bool) []string {
	return imagebuild.TrivyArgs("/scan/image.tar", "/scan/report.json", trivyCacheDir, timeout, javaDB)
}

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

// external: gVisor cannot docker cp from container rootfs after exit, so /scan uses an anonymous volume.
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

type ScanDBSpec struct {
	Kind, Volume, Dir string
	HelperImage       string
}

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
