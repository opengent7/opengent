package nodeagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

// 按 SHA-256 缓存只读 Agent 制品；下载走宿主机网络（不经实例出站），超时转后台并回退镜像 CLI。
type PackageCache struct {
	Dir          string
	HTTP         *http.Client
	Logger       *slog.Logger
	Wait         time.Duration
	FetchTimeout time.Duration
	// 仅 HTTP 为 nil 时生效，防对象存储丢包长期阻塞 TCP。
	ConnectTimeout time.Duration
	HeaderTimeout  time.Duration
	// 为真时复用前按 <sha>.tree 重检目录摘要（防损坏/误改，不防宿主机 root）。
	Reverify bool

	mu       sync.Mutex
	inflight map[string]*packageFetch

	clientOnce sync.Once
	httpClient *http.Client
}

type packageFetch struct {
	done chan struct{}
	err  error
}

const (
	usedSuffix = ".used"
	treeSuffix = ".tree"
	tmpPrefix  = ".tmp-"
)

const (
	defaultPackageWait           = 3 * time.Minute
	defaultPackageTimeout        = 30 * time.Minute
	defaultPackageConnectTimeout = 10 * time.Second
	defaultPackageHeaderTimeout  = 30 * time.Second
)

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

type PrepareOptions struct {
	Wait        string
	WaitSeconds int32
}

const (
	PackageWaitBounded = "bounded"
	PackageWaitAlways  = "always"
	PackageWaitNever   = "never"
)

func (c *PackageCache) waitTimer(o PrepareOptions) *time.Timer {
	switch o.Wait {
	case PackageWaitAlways:
		return nil
	case PackageWaitNever:
		return time.NewTimer(0)
	}
	wait := time.Duration(o.WaitSeconds) * time.Second
	if wait <= 0 {
		wait = c.Wait
	}
	if wait <= 0 {
		wait = defaultPackageWait
	}
	return time.NewTimer(wait)
}

// 异常制品跳过并记日志（严禁输出预签名 URL）。
func (c *PackageCache) Prepare(ctx context.Context, pkgs []*tunnelv1.AgentPackage, opts PrepareOptions) []docker.AgentPackageMount {
	if c == nil || len(pkgs) == 0 {
		return nil
	}
	deadline := c.waitTimer(opts)
	var deadlineC <-chan time.Time
	if deadline != nil {
		defer deadline.Stop()
		deadlineC = deadline.C
	}
	expired := false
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
		if !expired {
			select {
			case <-w.fetch.done:
			case <-deadlineC:
				expired = true
			case <-ctx.Done():
				return out
			}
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

func (c *PackageCache) start(m docker.AgentPackageMount, file *tunnelv1.AgentPackageFile) *packageFetch {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := c.inflight[m.SHA256]; ok {
		return f
	}
	f := &packageFetch{done: make(chan struct{})}
	cached := false
	if st, err := os.Stat(filepath.Join(c.Dir, m.SHA256)); err == nil && st.IsDir() {
		if !c.Reverify {
			close(f.done)
			return f
		}
		cached = true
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
		if cached && c.reverify(m) {
			c.mu.Lock()
			delete(c.inflight, m.SHA256)
			c.mu.Unlock()
			close(f.done)
			return
		}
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
	tree, err := treeDigest(unpacked)
	if err != nil {
		return fmt.Errorf("digest unpacked package: %w", err)
	}
	if err := os.Rename(unpacked, filepath.Join(c.Dir, m.SHA256)); err != nil && !os.IsExist(err) {
		if st, serr := os.Stat(filepath.Join(c.Dir, m.SHA256)); serr == nil && st.IsDir() {
			return nil // 另一个进程已完成
		}
		return err
	}
	if err := os.WriteFile(filepath.Join(c.Dir, m.SHA256+treeSuffix), []byte(tree+"\n"), 0o600); err != nil {
		c.Logger.WarnContext(ctx, "record agent package digest", "agent", m.Agent, "version", m.Version, "error", err)
	}
	return nil
}

func (c *PackageCache) reverify(m docker.AgentPackageMount) bool {
	dir := filepath.Join(c.Dir, m.SHA256)
	want, err := os.ReadFile(filepath.Join(c.Dir, m.SHA256+treeSuffix)) //nolint:gosec // 缓存目录内
	if err == nil {
		got, derr := treeDigest(dir)
		if derr == nil && got == strings.TrimSpace(string(want)) {
			return true
		}
		err = derr
	}
	c.Logger.Warn("agent package in the node cache failed re-verification; downloading it again",
		"agent", m.Agent, "version", m.Version, "sha256", m.SHA256, "error", err)
	stale := filepath.Join(c.Dir, fmt.Sprintf("%s%s-stale-%d", tmpPrefix, m.SHA256[:12], time.Now().UnixNano()))
	if rerr := os.Rename(dir, stale); rerr != nil {
		_ = os.RemoveAll(dir)
	}
	_ = os.Remove(filepath.Join(c.Dir, m.SHA256+treeSuffix))
	return false
}

func treeDigest(root string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		switch {
		case mode.IsDir():
			_, _ = fmt.Fprintf(h, "d %q %o\n", filepath.ToSlash(rel), mode.Perm())
		case mode&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(h, "l %q %q\n", filepath.ToSlash(rel), target)
		case mode.IsRegular():
			f, err := os.Open(p) //nolint:gosec // 缓存目录内
			if err != nil {
				return err
			}
			fh := sha256.New()
			n, err := io.Copy(fh, f)
			_ = f.Close()
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(h, "f %q %o %d %x\n", filepath.ToSlash(rel), mode.Perm(), n, fh.Sum(nil))
		default:
			return fmt.Errorf("unexpected file type at %s", rel)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// 返回错误不得含预签名 URL（等同凭据）。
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

func (c *PackageCache) touch(sha string) {
	p := filepath.Join(c.Dir, sha+usedSuffix)
	now := time.Now()
	if err := os.Chtimes(p, now, now); err != nil {
		if f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600); err == nil { //nolint:gosec // 缓存目录内
			_ = f.Close()
		}
	}
}

// inUse 为 nil 表示枚举失败，此时 fail-closed 不删任何制品。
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
				_ = os.Remove(filepath.Join(c.Dir, name+treeSuffix))
				removed = append(removed, name)
			}
		}
	}
	return removed
}
