package imagebuild

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/opengent7/opengent/server/internal/domain"
)

// 须与 nodeagent.DefaultBuildKitImage 保持一致（由单测核对）。
const DefaultBuildKitImage = "moby/buildkit:v0.25.1-rootless@sha256:0c0ce4929976ace509f7a53878303504b2de8857829aea4932af9f7325a30f51"

type Failure struct {
	Phase, Code, Message string
}

func (f *Failure) Error() string { return f.Code + ": " + f.Message }

func Fail(phase, code, format string, args ...any) error {
	return &Failure{Phase: phase, Code: code, Message: fmt.Sprintf(format, args...)}
}

func RenderContext(spec []byte, dockerfileSHA256, dir string) error {
	s, err := domain.ParseCustomImageSpec(spec)
	if err != nil {
		return Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "invalid spec: %v", err)
	}
	// 兜底扫描文件；环境变量与命令的密钥检测已由控制面按租户策略执行。
	rendered, _, err := domain.RenderCustomImageWith(s, domain.SecretScanFilesOnly)
	if err != nil {
		return Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "render spec: %v", err)
	}
	sum := sha256.Sum256([]byte(rendered.Dockerfile))
	if hex.EncodeToString(sum[:]) != dockerfileSHA256 {
		return Fail(domain.BuildFailed, domain.BuildErrPrepareFailed,
			"the rendered Dockerfile does not match the revision (build machine and control plane versions differ)")
	}
	files := append([]domain.ContextFile{{Path: "Dockerfile", Mode: "0644", Content: rendered.Dockerfile}}, rendered.Files...)
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // 复制进镜像的目录权限（plan 2.2：父目录 0755）
			return err
		}
		var mode uint32
		if _, err := fmt.Sscanf(f.Mode, "%o", &mode); err != nil {
			return Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "invalid mode of %s", f.Path)
		}
		if err := os.WriteFile(p, []byte(f.Content), os.FileMode(mode&0o777)); err != nil {
			return err
		}
		if err := os.Chmod(p, os.FileMode(mode&0o777)); err != nil { // 不受 umask 影响
			return err
		}
	}
	// 目录统一 0755：K8s emptyDir 带 fsGroup 会使子目录继承 setgid 位，导致 COPY 产物目录权限偏离基础镜像而被拒。
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return os.Chmod(p, 0o755) //nolint:gosec // 复制进镜像的目录权限（plan 2.2：父目录 0755）
	})
}

type Registry struct {
	Token string
	// 出站代理 CONNECT 地址（K8s 构建 Pod 只能经代理访问外部）；为空直连。
	Proxy     string
	Transport http.RoundTripper
}

func (r Registry) options(ctx context.Context) []remote.Option {
	opts := []remote.Option{remote.WithContext(ctx)}
	if r.Token != "" {
		opts = append(opts, remote.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: r.Token})))
	}
	switch {
	case r.Transport != nil:
		opts = append(opts, remote.WithTransport(r.Transport))
	case r.Proxy != "":
		t := remote.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // go-containerregistry 的默认传输是 *http.Transport
		t.Proxy = nil
		proxy := r.Proxy
		t.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) { return DialConnect(ctx, proxy, addr) }
		opts = append(opts, remote.WithTransport(t))
	}
	return opts
}

// 出站代理仅支持 CONNECT（不转发绝对形式 HTTP），http/https 仓库均走隧道。
func DialConnect(ctx context.Context, proxy, addr string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", proxy)
	if err != nil {
		return nil, fmt.Errorf("connect to the egress proxy: %w", err)
	}
	// DialContext 只管建连；CONNECT 握手期间的取消须靠关连接中断阻塞读写。
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("egress proxy: %w", ctx.Err())
		}
		return nil, fmt.Errorf("egress proxy: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("the egress proxy refused %s: %s", addr, resp.Status)
	}
	if !stop() {
		_ = conn.Close()
		return nil, fmt.Errorf("egress proxy: %w", ctx.Err())
	}
	_ = conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

type Base struct {
	Digest string
	Layers []string
}

func baseImage(ctx context.Context, ref, platform string, reg Registry) (v1.Image, Base, error) {
	digestRef, err := name.NewDigest(ref)
	if err != nil {
		return nil, Base{}, fmt.Errorf("base image must be pinned by digest: %w", err)
	}
	plat, err := v1.ParsePlatform(platform)
	if err != nil {
		return nil, Base{}, err
	}
	img, err := remote.Image(digestRef, append(reg.options(ctx), remote.WithPlatform(*plat))...)
	if err != nil {
		return nil, Base{}, err
	}
	d, err := img.Digest()
	if err != nil {
		return nil, Base{}, err
	}
	mf, err := img.Manifest()
	if err != nil {
		return nil, Base{}, err
	}
	out := Base{Digest: d.String()}
	for _, l := range mf.Layers {
		out.Layers = append(out.Layers, l.Digest.String())
	}
	return img, out, nil
}

// publish 不信任构建工作目录副本，须向仓库重新读取基础镜像 manifest。
func BaseLayers(ctx context.Context, ref, platform string, reg Registry) (Base, error) {
	_, b, err := baseImage(ctx, ref, platform, reg)
	return b, err
}

func PullBase(ctx context.Context, ref, platform string, reg Registry, dir string) (Base, error) {
	img, b, err := baseImage(ctx, ref, platform, reg)
	if err != nil {
		return Base{}, err
	}
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		return Base{}, err
	}
	if err := lp.AppendImage(img); err != nil {
		return Base{}, err
	}
	return b, nil
}

type Layer struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
	Base   bool   `json:"base"`
}

func Redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if len(sec) >= 8 {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return s
}

var ErrOutputTooLarge = errors.New("build output is too large")

// 按白名单（oci-layout、index.json、blobs/sha256/* 普通文件）解包不可信构建产物。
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
		entry := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg || !layoutEntryAllowed(entry) {
			return fmt.Errorf("unexpected entry %q in image layout", h.Name)
		}
		total += h.Size
		if limit > 0 && total > limit {
			return ErrOutputTooLarge
		}
		f, err := os.OpenFile(filepath.Join(dir, filepath.FromSlash(entry)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // 名称已校验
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

func layoutEntryAllowed(entry string) bool {
	switch entry {
	case "oci-layout", "index.json":
		return true
	}
	parts := strings.Split(entry, "/")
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
