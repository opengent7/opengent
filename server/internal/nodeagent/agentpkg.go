package nodeagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// PackageCache 是 Agent 制品的节点缓存（PRD §9.7，plan-execution-runtime.md 6.1，待确认第 246、248、251 项）：
// 按 SHA-256 在 Dir 下各占一个目录，只由 Node Agent 写入，只读挂载进实例。下载经宿主机网络访问对象存储（不经实例出站），
// 校验 SHA-256 后安全解压并核对清单，最后原子改名；同一个 SHA-256 并发时只下载一次。Prepare 最多等待 Wait，超时的下载
// 在后台继续（下次启动生效），本次不挂载，实例使用镜像中的 CLI。
type PackageCache struct {
	Dir    string
	HTTP   *http.Client
	Logger *slog.Logger
	// Wait 是一次 Ensure 等待下载的上限（默认 3 分钟）；FetchTimeout 是单个制品下载与解压的上限（默认 30 分钟）。
	Wait         time.Duration
	FetchTimeout time.Duration
	// ConnectTimeout 是建立连接（TCP 与 TLS 握手）的上限（默认 10 秒），HeaderTimeout 是等待响应头的上限（默认 30 秒）：对象
	// 存储丢包时尽快失败、本次使用镜像中的 CLI，而不是等 TCP 连接超时（待确认第 272 项）。只在 HTTP 为 nil 时使用。
	ConnectTimeout time.Duration
	HeaderTimeout  time.Duration

	mu       sync.Mutex
	inflight map[string]*packageFetch

	clientOnce sync.Once
	httpClient *http.Client
}

type packageFetch struct {
	done chan struct{}
	err  error
}

// 缓存目录中的辅助文件：<sha>.used 记录最近一次使用时间（回收依据）；.tmp-* 是进行中的下载与解压。
const (
	usedSuffix = ".used"
	tmpPrefix  = ".tmp-"
)

// 默认的等待与超时。
const (
	defaultPackageWait           = 3 * time.Minute
	defaultPackageTimeout        = 30 * time.Minute
	defaultPackageConnectTimeout = 10 * time.Second
	defaultPackageHeaderTimeout  = 30 * time.Second
)

// nodePlatform 是本机在制品中的平台名。
func nodePlatform() string {
	switch runtime.GOARCH {
	case "amd64":
		return "linux-x64"
	case "arm64":
		return "linux-arm64"
	}
	return "linux-" + runtime.GOARCH
}

func (c *PackageCache) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	c.clientOnce.Do(func() { c.httpClient = &http.Client{Transport: c.transport()} })
	return c.httpClient
}

// transport 是下载制品的 Transport：连接、TLS 握手与响应头各有上限；响应体不限时（大小与总时长由 FetchTimeout 约束）。
func (c *PackageCache) transport() *http.Transport {
	connect, header := c.ConnectTimeout, c.HeaderTimeout
	if connect <= 0 {
		connect = defaultPackageConnectTimeout
	}
	if header <= 0 {
		header = defaultPackageHeaderTimeout
	}
	dialer := &net.Dialer{Timeout: connect, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment, DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: connect, ResponseHeaderTimeout: header,
		MaxIdleConns: 4, IdleConnTimeout: 90 * time.Second,
	}
}

// Prepare 准备 Ensure 中的制品，返回限时内就绪的挂载。不支持本机平台、地址或摘要不合法、下载或校验失败的制品跳过
// （记日志，不写地址）。
func (c *PackageCache) Prepare(ctx context.Context, pkgs []*tunnelv1.AgentPackage) []docker.AgentPackageMount {
	if c == nil || len(pkgs) == 0 {
		return nil
	}
	wait := c.Wait
	if wait <= 0 {
		wait = defaultPackageWait
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	platform := nodePlatform()
	type pending struct {
		mount docker.AgentPackageMount
		fetch *packageFetch
	}
	var waits []pending
	for _, p := range pkgs {
		var file *tunnelv1.AgentPackageFile
		for _, f := range p.GetFiles() {
			if f.GetPlatform() == platform {
				file = f
			}
		}
		if file == nil {
			c.Logger.WarnContext(ctx, "no agent package for this platform; the instance uses the CLI in the image", "agent", p.GetAgent(), "version", p.GetVersion(), "platform", platform)
			continue
		}
		m := docker.AgentPackageMount{Agent: p.GetAgent(), Version: p.GetVersion(), SHA256: file.GetSha256()}
		if !agentartifact.ValidSHA256(m.SHA256) {
			c.Logger.WarnContext(ctx, "invalid agent package digest", "agent", m.Agent, "version", m.Version)
			continue
		}
		waits = append(waits, pending{mount: m, fetch: c.start(m, file)})
	}
	var out []docker.AgentPackageMount
	for _, w := range waits {
		select {
		case <-w.fetch.done:
		case <-deadline.C:
			// 已到上限：剩下的都不再等待（下载在后台继续）。
			deadline.Reset(0)
		case <-ctx.Done():
			return out
		}
		select {
		case <-w.fetch.done:
			if w.fetch.err != nil {
				c.Logger.WarnContext(ctx, "agent package unavailable; the instance uses the CLI in the image", "agent", w.mount.Agent, "version", w.mount.Version, "error", w.fetch.err)
				continue
			}
			c.touch(w.mount.SHA256)
			out = append(out, w.mount)
		default:
			c.Logger.InfoContext(ctx, "agent package still downloading; it is used from the next start", "agent", w.mount.Agent, "version", w.mount.Version)
		}
	}
	return out
}

// start 返回制品的准备过程：已缓存时立即完成；否则启动（或加入进行中的）后台下载。
func (c *PackageCache) start(m docker.AgentPackageMount, file *tunnelv1.AgentPackageFile) *packageFetch {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := c.inflight[m.SHA256]; ok {
		return f
	}
	f := &packageFetch{done: make(chan struct{})}
	if st, err := os.Stat(filepath.Join(c.Dir, m.SHA256)); err == nil && st.IsDir() {
		close(f.done)
		return f
	}
	if c.inflight == nil {
		c.inflight = map[string]*packageFetch{}
	}
	c.inflight[m.SHA256] = f
	go func() {
		timeout := c.FetchTimeout
		if timeout <= 0 {
			timeout = defaultPackageTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		f.err = c.fetch(ctx, m, file)
		c.mu.Lock()
		delete(c.inflight, m.SHA256)
		c.mu.Unlock()
		close(f.done)
		if f.err == nil {
			c.Logger.Info("agent package cached", "agent", m.Agent, "version", m.Version, "sha256", m.SHA256)
		}
	}()
	return f
}

// fetch 下载、校验并解压一个制品到 Dir/<sha256>。
func (c *PackageCache) fetch(ctx context.Context, m docker.AgentPackageMount, file *tunnelv1.AgentPackageFile) error {
	u, err := url.Parse(file.GetUrl())
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("invalid package url")
	}
	if err := os.MkdirAll(c.Dir, 0o755); err != nil { //nolint:gosec // 制品目录只读挂载进实例，需要可读
		return err
	}
	tmp, err := os.MkdirTemp(c.Dir, tmpPrefix+m.SHA256[:12]+"-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	archive := filepath.Join(tmp, "package.tar.gz")
	if err := c.download(ctx, u.String(), archive, m.SHA256, file.GetSizeBytes()); err != nil {
		return err
	}
	unpacked := filepath.Join(tmp, "dir")
	if err := os.Mkdir(unpacked, 0o755); err != nil { //nolint:gosec // 见上
		return err
	}
	r, err := os.Open(archive) //nolint:gosec // 临时目录内
	if err != nil {
		return err
	}
	manifest, err := agentartifact.Extract(r, unpacked)
	_ = r.Close()
	if err != nil {
		return fmt.Errorf("unpack: %w", err)
	}
	if err := manifest.Expect(m.Agent, m.Version, nodePlatform()); err != nil {
		return err
	}
	if err := os.Rename(unpacked, filepath.Join(c.Dir, m.SHA256)); err != nil && !os.IsExist(err) {
		if st, serr := os.Stat(filepath.Join(c.Dir, m.SHA256)); serr == nil && st.IsDir() {
			return nil // 另一个进程已完成
		}
		return err
	}
	return nil
}

// download 下载到 dst 并校验大小与 SHA-256。错误中不含地址（预签名地址相当于凭据）。
func (c *PackageCache) download(ctx context.Context, rawURL, dst, want string, size int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return errors.New("invalid package url")
	}
	resp, err := c.client().Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("download: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // 临时目录内
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, agentartifact.MaxArchiveBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("download: %w", err)
	}
	if n > agentartifact.MaxArchiveBytes || (size > 0 && n != size) {
		return fmt.Errorf("download: unexpected size %d", n)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return errors.New("download: sha256 mismatch")
	}
	return nil
}

// touch 记录制品的最近使用时间。
func (c *PackageCache) touch(sha string) {
	p := filepath.Join(c.Dir, sha+usedSuffix)
	now := time.Now()
	if err := os.Chtimes(p, now, now); err != nil {
		if f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600); err == nil { //nolint:gosec // 缓存目录内
			_ = f.Close()
		}
	}
}

// Sweep 删除没有被任何容器引用、且超过 maxIdle 未使用的制品（待确认第 251 项），以及遗留的临时目录。inUse 是容器
// 标签中记录的制品；为 nil 表示读取失败，此时不删除任何制品。
func (c *PackageCache) Sweep(inUse map[string]bool, maxIdle time.Duration, now time.Time) []string {
	if c == nil || inUse == nil {
		return nil
	}
	entries, err := os.ReadDir(c.Dir)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var removed []string
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, tmpPrefix):
			sha := strings.SplitN(strings.TrimPrefix(name, tmpPrefix), "-", 2)[0]
			busy := false
			for k := range c.inflight {
				busy = busy || strings.HasPrefix(k, sha)
			}
			if info, err := e.Info(); err == nil && !busy && now.Sub(info.ModTime()) > defaultPackageTimeout {
				_ = os.RemoveAll(filepath.Join(c.Dir, name))
			}
		case e.IsDir() && agentartifact.ValidSHA256(name):
			if inUse[name] || c.inflight[name] != nil {
				continue
			}
			last := time.Time{}
			if info, err := os.Stat(filepath.Join(c.Dir, name+usedSuffix)); err == nil {
				last = info.ModTime()
			} else if info, err := e.Info(); err == nil {
				last = info.ModTime()
			}
			if now.Sub(last) <= maxIdle {
				continue
			}
			if err := os.RemoveAll(filepath.Join(c.Dir, name)); err == nil {
				_ = os.Remove(filepath.Join(c.Dir, name+usedSuffix))
				removed = append(removed, name)
			}
		}
	}
	return removed
}
