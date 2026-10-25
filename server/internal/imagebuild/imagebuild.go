// Package imagebuild 是自定义镜像构建中与执行位置无关的受信逻辑（plan-custom-images.md 4.3、2.3、6.1）：构建上下文渲染、
// 基础镜像拉取、产物解包、结构检查与规范化、冒烟脚本、Trivy 命令与报告解析、漏洞库下载、存储配额计算，以及构建日志的
// 分块与掩码。
//
// Docker 构建机的 Node Agent 在进程内调用这些函数；K8s 构建机（CI7a）在构建 Pod 的受信容器中运行
// opengent-operator build-step prepare|check|publish（镜像与 Operator 相同，见 step.go），令牌只挂载进这些容器。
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

// DefaultBuildKitImage 是构建使用的 rootless BuildKit 镜像（与 nodeagent.DefaultBuildKitImage 相同，测试核对两者一致）。
const DefaultBuildKitImage = "moby/buildkit:v0.25.1-rootless@sha256:0c0ce4929976ace509f7a53878303504b2de8857829aea4932af9f7325a30f51"

// Failure 是受信步骤判定的构建结果（失败或拒绝），Phase 为 failed / rejected，Code 为 custom_image_builds.error_code。
type Failure struct {
	Phase, Code, Message string
}

// Error 返回构建失败的错误码与原因，供步骤结果上报使用。
func (f *Failure) Error() string { return f.Code + ": " + f.Message }

// Fail 返回一个构建失败。
func Fail(phase, code, format string, args ...any) error {
	return &Failure{Phase: phase, Code: code, Message: fmt.Sprintf(format, args...)}
}

// RenderContext 用与控制面相同的渲染函数把规范写成构建上下文（Dockerfile、files/、环境变量脚本），并核对 Dockerfile 的
// SHA-256 与修订一致。
func RenderContext(spec []byte, dockerfileSHA256, dir string) error {
	s, err := domain.ParseCustomImageSpec(spec)
	if err != nil {
		return Fail(domain.BuildFailed, domain.BuildErrPrepareFailed, "invalid spec: %v", err)
	}
	// 疑似密钥只按总要检测的范围（文件内容）核对：环境变量值与构建命令的检测是租户策略（第 52 项），已由控制面执行。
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
	// 目录一律 0755：K8s 的 emptyDir 带 fsGroup 时根目录有 setgid 位，新建的子目录会继承它，而 COPY 保留目录权限，产物中
	// /etc 等目录的权限会因此与基础镜像不同（结构检查拒绝）。
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return os.Chmod(p, 0o755) //nolint:gosec // 复制进镜像的目录权限（plan 2.2：父目录 0755）
	})
}

// Registry 是访问镜像仓库的参数。
type Registry struct {
	// Token 是仓库 bearer 令牌（平台仓库的拉取或单仓库推送令牌）；为空时匿名访问。
	Token string
	// Proxy 是出站代理的 CONNECT 地址（host:port）：K8s 构建 Pod 只能经出站代理访问外部，受信步骤对每个连接发起
	// CONNECT（代理按 Pod 地址套用本次构建的规则）。为空时直连。
	Proxy string
	// Transport 用于测试注入；设置后忽略 Proxy。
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

// DialConnect 经 HTTP CONNECT 代理连到 addr（host:port）。出站代理只支持 CONNECT（不转发绝对形式的 HTTP 请求），因此
// http 与 https 仓库都走隧道。
func DialConnect(ctx context.Context, proxy, addr string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", proxy)
	if err != nil {
		return nil, fmt.Errorf("connect to the egress proxy: %w", err)
	}
	// DialContext 只管建连；CONNECT 握手期间的取消还需要中断阻塞读写。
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

// Read 先返回 CONNECT 响应后已缓冲的隧道数据。
func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// Base 是基础镜像（Runtime 镜像，指定架构）的 manifest digest 与层。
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

// BaseLayers 只读取基础镜像的 manifest（publish 不信任构建工作目录中的副本，向仓库重新读取）。
func BaseLayers(ctx context.Context, ref, platform string, reg Registry) (Base, error) {
	_, b, err := baseImage(ctx, ref, platform, reg)
	return b, err
}

// PullBase 按 digest 拉取基础镜像（指定架构）为 dir 中的 OCI layout。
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

// Layer 是产物的一层。
type Layer struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
	// Base 表示该层属于基础镜像（Runtime）。
	Base bool `json:"base"`
}

// Redact 把 s 中出现的令牌替换为 [redacted]（不足 8 个字符的值不替换，避免误伤普通文本）。
func Redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if len(sec) >= 8 {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return s
}

// ErrOutputTooLarge 表示产物超过大小上限。
var ErrOutputTooLarge = errors.New("build output is too large")

// ExtractOCILayout 把构建产物（OCI layout 的 tar，内容来自不可信的构建步骤）解包到 dir：只接受 oci-layout、index.json
// 与 blobs/sha256/<摘要> 下的普通文件，拒绝路径穿越、链接与设备文件，总大小不超过 limit（0 表示不限）。与
// docker.ExtractOCILayout 规则相同。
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
