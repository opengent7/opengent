package oginit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const (
	IDEPort              = 13337
	IDEIdleTimeout       = 30 * time.Minute
	IDEDataDir           = ".opengent/code-server"
	AgentHomeEnvPrefix   = "OPENGENT_AGENT_HOME_"
	ideStartTimeout      = 30 * time.Second
	ideIdleCheckInterval = time.Minute
)

type IDEStatus struct {
	Running bool `json:"running"`
	Port    int  `json:"port"`
	Started bool `json:"started"`
}

type IDE interface {
	Start(ctx context.Context, env map[string]string, opts IDEOptions) (IDEStatus, error)
}

const (
	IDEMarketplaceDefault  = "default"
	IDEMarketplaceDisabled = "disabled"
	IDEMarketplaceCustom   = "custom"
)

type IDEOptions struct {
	// 继承除 T3CODE_* 外的全部 T3 环境变量（含模型配置与 env 密钥）。
	InheritEnv  bool   `json:"inherit_env,omitempty"`
	Marketplace string `json:"marketplace,omitempty"`
	GalleryURL  string `json:"gallery_url,omitempty"`
}

func (o IDEOptions) Validate() error {
	switch o.Marketplace {
	case "", IDEMarketplaceDefault, IDEMarketplaceDisabled:
		if o.GalleryURL != "" {
			return errors.New("a gallery URL is only used with the custom marketplace")
		}
	case IDEMarketplaceCustom:
		u, err := url.Parse(o.GalleryURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			len(o.GalleryURL) > 2048 || strings.ContainsAny(o.GalleryURL, " \t\r\n{}") {
			return errors.New("the custom extension gallery must be an https URL")
		}
	default:
		return fmt.Errorf("unknown extension marketplace %q", o.Marketplace)
	}
	return nil
}

// disabled 传空地址 JSON 禁用在线市场（保留本地 VSIX），default 留空用内置 Open VSX。
func (o IDEOptions) extensionsGallery() string {
	var g map[string]string
	switch o.Marketplace {
	case IDEMarketplaceDisabled:
		g = map[string]string{"serviceUrl": "", "itemUrl": "", "resourceUrlTemplate": ""}
	case IDEMarketplaceCustom:
		base := strings.TrimRight(o.GalleryURL, "/")
		g = map[string]string{
			"serviceUrl": base + "/vscode/gallery", "itemUrl": base + "/vscode/item",
			"resourceUrlTemplate": base + "/vscode/unpkg/{publisher}/{name}/{version}/{path}",
		}
	default:
		return ""
	}
	raw, _ := json.Marshal(g)
	return string(raw)
}

type procRunner interface {
	Run(spec ProcSpec, grace time.Duration)
	Stop(grace time.Duration)
	State() (bool, int)
}

// 仅监听 127.0.0.1；--auth none 依赖回环隔离与 Gateway 仅对所有者放行预览 ALPN。
type CodeServer struct {
	Proc        procRunner
	Agent       *AgentExec
	Bin         string
	Workspace   string
	Port        int
	IdleTimeout time.Duration
	Clock       clock.Clock
	Conns       func(port int) (int, error)
	Ready       func(ctx context.Context, addr string) bool
	CheckEvery  time.Duration
	Logger      *slog.Logger

	mu         sync.Mutex
	specKey    string
	active     bool
	lastActive time.Time
	watching   bool
}

func (c *CodeServer) port() int {
	if c.Port == 0 {
		return IDEPort
	}
	return c.Port
}

func (c *CodeServer) idleTimeout() time.Duration {
	if c.IdleTimeout == 0 {
		return IDEIdleTimeout
	}
	return c.IdleTimeout
}

func (c *CodeServer) addr() string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(c.port())) }

func (c *CodeServer) ready(ctx context.Context) bool {
	if c.Ready != nil {
		return c.Ready(ctx, c.addr())
	}
	d := net.Dialer{Timeout: time.Second}
	conn, err := d.DialContext(ctx, "tcp", c.addr())
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// EXTENSIONS_GALLERY 必须追加在最后（exec 同名取最后一个），防被继承环境变量覆盖。
func (c *CodeServer) Spec(env map[string]string, opts IDEOptions) ProcSpec {
	data := path.Join(c.Agent.Home, IDEDataDir)
	e := append(c.Agent.baseEnv(), "SHELL=/bin/bash")
	for _, k := range slices.Sorted(maps.Keys(env)) {
		switch {
		case deniedEnv[k]:
		case opts.InheritEnv && !strings.HasPrefix(k, "T3CODE_"), !opts.InheritEnv && strings.HasPrefix(k, AgentHomeEnvPrefix):
			e = append(e, k+"="+env[k])
		}
	}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		if v := env[k]; v != "" {
			e = append(e, k+"="+v, strings.ToLower(k)+"="+v)
		}
	}
	if g := opts.extensionsGallery(); g != "" {
		e = append(e, "EXTENSIONS_GALLERY="+g)
	}
	return ProcSpec{
		Path: c.Bin,
		Args: []string{
			"--bind-addr", c.addr(), "--auth", "none",
			"--disable-telemetry", "--disable-update-check", "--disable-proxy", "--disable-getting-started-override",
			"--config", path.Join(data, "config.yaml"),
			"--user-data-dir", path.Join(data, "data"), "--extensions-dir", path.Join(data, "extensions"),
			c.Workspace,
		},
		Env: e, UID: c.Agent.UID, GID: c.Agent.GID, Dir: c.Workspace,
	}
}

func (c *CodeServer) Start(ctx context.Context, env map[string]string, opts IDEOptions) (IDEStatus, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Bin == "" {
		return IDEStatus{}, errors.New("code-server is not included in this runtime")
	}
	if _, err := os.Stat(c.Bin); err != nil {
		return IDEStatus{}, errors.New("code-server is not included in this runtime")
	}
	now := c.Clock.Now()
	spec := c.Spec(env, opts)
	// 默认模式仍比较 Agent 制品目录（确保 CLI 升级触发重启），InheritEnv 比较完整环境。
	key := fmt.Sprintf("%+v", opts)
	if opts.InheritEnv {
		key += "\x01" + strings.Join(spec.Env, "\x00")
	} else {
		for _, kv := range spec.Env {
			if strings.HasPrefix(kv, AgentHomeEnvPrefix) {
				key += "\x01" + kv
			}
		}
	}
	if c.active {
		running, _ := c.Proc.State()
		if running && key == c.specKey && c.ready(ctx) {
			c.lastActive = now
			return IDEStatus{Running: true, Port: c.port()}, nil
		}
		if running && key != c.specKey {
			c.Logger.Info("code-server settings changed; restarting")
		}
		c.Proc.Stop(5 * time.Second)
		c.active = false
	}
	if c.ready(ctx) {
		return IDEStatus{}, fmt.Errorf("port %d is already in use by another process", c.port())
	}
	c.Proc.Run(spec, 5*time.Second)
	c.specKey = key
	wait, cancel := context.WithTimeout(ctx, ideStartTimeout)
	defer cancel()
	for !c.ready(wait) {
		select {
		case <-wait.Done():
			c.Proc.Stop(5 * time.Second)
			return IDEStatus{}, errors.New("code-server did not start listening in time")
		case <-time.After(200 * time.Millisecond):
		}
	}
	c.active, c.lastActive = true, c.Clock.Now()
	if !c.watching {
		c.watching = true
		go c.watch()
	}
	c.Logger.Info("code-server started", "port", c.port())
	return IDEStatus{Running: true, Port: c.port(), Started: true}, nil
}

func (c *CodeServer) watch() {
	every := c.CheckEvery
	if every == 0 {
		every = ideIdleCheckInterval
	}
	for {
		time.Sleep(every)
		if c.CheckIdle() {
			return
		}
	}
}

func (c *CodeServer) CheckIdle() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.active {
		c.watching = false
		return true
	}
	now := c.Clock.Now()
	conns := c.Conns
	if conns == nil {
		conns = establishedConns
	}
	n, err := conns(c.port())
	switch {
	case err != nil:
		// 读不到连接表时不能判断空闲：保持运行，不当作没有连接。
		c.Logger.Warn("read code-server connections", "error", err)
		c.lastActive = now
	case n > 0:
		c.lastActive = now
	}
	if now.Sub(c.lastActive) < c.idleTimeout() {
		return false
	}
	c.Proc.Stop(10 * time.Second)
	c.active, c.watching = false, false
	c.Logger.Info("code-server stopped after being idle", "idle_for", now.Sub(c.lastActive).Round(time.Second).String())
	return true
}

func establishedConns(port int) (int, error) {
	total, read := 0, 0
	var firstErr error
	for _, p := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		f, err := os.Open(p) //nolint:gosec // 固定路径
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		n, err := countEstablished(f, port)
		_ = f.Close()
		if err != nil {
			return 0, err
		}
		total += n
		read++
	}
	if read == 0 {
		return 0, firstErr
	}
	return total, nil
}

const tcpEstablished = "01"

func countEstablished(r io.Reader, port int) (int, error) {
	sc := bufio.NewScanner(r)
	n, first := 0, true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[3] != tcpEstablished {
			continue
		}
		_, hexPort, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		if p, err := strconv.ParseUint(hexPort, 16, 16); err == nil && int(p) == port {
			n++
		}
	}
	return n, sc.Err()
}
