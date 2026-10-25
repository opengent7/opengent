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

// IDE 联动（M6 C17，plan-m6-p2.md 第九节）：Runtime 镜像自带固定版本的 code-server（Runtime 能力 ide:code-server），
// 所有者打开 IDE 时 og-init 以 agent 身份在回环端口按需启动，外部经 Gateway 的端口预览（只限所有者）访问。
const (
	// IDEPort 是 code-server 在沙箱内回环上的固定端口（在端口预览范围内，不与 T3 / Runtime Agent 的端口冲突）。
	IDEPort = 13337
	// IDEIdleTimeout 是没有任何连接多久后 code-server 自动退出。
	IDEIdleTimeout = 30 * time.Minute
	// IDEDataDir 是 code-server 的用户数据、扩展与配置目录（相对家目录，在持久卷上）。
	IDEDataDir = ".opengent/code-server"
	// AgentHomeEnvPrefix 是 Agent 制品目录变量（OPENGENT_AGENT_HOME_<KEY>，包装脚本据此执行制品中的 CLI）的前缀。
	AgentHomeEnvPrefix = "OPENGENT_AGENT_HOME_"
	// ideStartTimeout 是等待 code-server 在端口上接受连接的时间。
	ideStartTimeout = 30 * time.Second
	// ideIdleCheckInterval 是检查连接的间隔。
	ideIdleCheckInterval = time.Minute
)

// IDEStatus 是 start_ide 的结果。
type IDEStatus struct {
	Running bool `json:"running"`
	Port    int  `json:"port"`
	// Started 表示本次调用启动了 code-server（false 表示已在运行，调用是幂等的）。
	Started bool `json:"started"`
}

// IDE 管理实例内的 code-server。
type IDE interface {
	// Start 启动 code-server（已在运行时只刷新空闲计时，设置或环境变化时重启）；默认 env 中只有代理变量会被使用。
	Start(ctx context.Context, env map[string]string, opts IDEOptions) (IDEStatus, error)
}

// IDE 扩展市场的取值（与租户安全策略 ide_extension_marketplace 相同）。
const (
	// IDEMarketplaceDefault 使用 code-server 内置的 Open VSX 扩展市场。
	IDEMarketplaceDefault = "default"
	// IDEMarketplaceDisabled 禁用在线扩展市场，仍允许本地 VSIX 安装。
	IDEMarketplaceDisabled = "disabled"
	// IDEMarketplaceCustom 使用租户策略指定的兼容扩展市场。
	IDEMarketplaceCustom = "custom"
)

// IDEOptions 是 start_ide 的设置（租户安全策略，产品负责人 2026-10-24，待确认第 29 项）。零值为默认：终端只带代理变量，
// 扩展市场为 code-server 默认的 Open VSX。
type IDEOptions struct {
	// InheritEnv 让 code-server 与它的终端继承 Env 中的全部变量（T3 的环境：平台下发的模型配置与绑定的 env 密钥），
	// T3CODE_ 开头的 T3 自身设置除外。
	InheritEnv bool `json:"inherit_env,omitempty"`
	// Marketplace 是扩展市场：空或 default、disabled、custom。
	Marketplace string `json:"marketplace,omitempty"`
	// GalleryURL 是 custom 市场（Open VSX 兼容）的根地址，必须为 https。
	GalleryURL string `json:"gallery_url,omitempty"`
}

// Validate 校验设置（控制面已按租户策略校验，这里再检查一次，og-init 不信任调用方）。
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

// extensionsGallery 返回 code-server 的 EXTENSIONS_GALLERY（JSON）；default 时为空（使用 code-server 内置的 Open VSX）。
// disabled 时各地址为空，VS Code 的扩展市场服务因此不可用（扩展视图不能搜索与安装，本地 VSIX 仍可安装）。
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
	raw, _ := json.Marshal(g) // 只含字符串，不会失败
	return string(raw)
}

// procRunner 是 Proc 的可替换部分（测试用假的子进程）。
type procRunner interface {
	Run(spec ProcSpec, grace time.Duration)
	Stop(grace time.Duration)
	State() (bool, int)
}

// CodeServer 以 agent 身份运行 code-server，只监听 127.0.0.1:Port，没有连接超过 IdleTimeout 后停止。
//
// `--auth none` 的前提：只监听回环（沙箱内其他用户都是平台进程），外部访问一律经 Runtime Agent 转发端口的预览 ALPN，
// 而 Gateway 只对实例所有者（og_pv Cookie 或平台令牌）放行预览，受控访问与只读分享的持有人不能访问。
type CodeServer struct {
	Proc  procRunner
	Agent *AgentExec
	// Bin 是 code-server 可执行文件；不存在时 Start 报错（Runtime 未包含 code-server）。
	Bin       string
	Workspace string
	Port      int
	// IdleTimeout 为 0 时使用 IDEIdleTimeout。
	IdleTimeout time.Duration
	Clock       clock.Clock
	// Conns 返回本机 Port 上已建立的连接数；默认读取 /proc/net/tcp 与 /proc/net/tcp6。
	Conns func(port int) (int, error)
	// Ready 判断端口是否已在接受连接；默认尝试连接 127.0.0.1:Port。
	Ready func(ctx context.Context, addr string) bool
	// CheckEvery 是空闲检查的间隔，为 0 时为 1 分钟。
	CheckEvery time.Duration
	Logger     *slog.Logger

	mu sync.Mutex
	// active 表示 code-server 由本对象启动且尚未因空闲停止；lastActive 是最近一次有连接（或启动、调用 Start）的时间。
	// specKey 是运行中进程的设置（继承环境时含环境），变化时重启。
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

// Spec 返回以 agent 身份运行 code-server 的进程规格：工作目录与打开的文件夹是工作区，用户数据与扩展在家目录的持久卷上，
// 关闭遥测、更新检查与内置的端口代理（实例内端口统一经平台的端口预览访问）。
//
// 默认只带代理变量与 Agent 制品目录（AgentHomeEnvPrefix，不是密钥；终端里的 claude / codex 与 T3 使用同一个版本，待确认
// 第 275 项）；opts.InheritEnv 时带上 env 的全部变量（按名字排序，T3CODE_ 开头的 T3 自身设置除外）。扩展市场的设置最后
// 追加，继承的同名变量不能覆盖它（exec 取同名变量的最后一个）。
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

// Start 启动 code-server 并等待端口就绪；已在运行时只刷新空闲计时（幂等）。设置（终端环境、扩展市场）或继承的环境变化时
// 重启正在运行的 code-server，使新的租户策略生效（打开着的终端会断开）。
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
	// 设置变化时重启；继承 T3 环境时环境变化（例如重新绑定密钥后实例重启）也重启。只带代理变量时不比较代理变量（与之前
	// 一样），但比较 Agent 制品目录：版本变化后终端与 T3 使用同一个 CLI。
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
		// 设置变化，或进程退出后正在按退避重启、已不响应：重新启动。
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

// watch 定期检查空闲，code-server 因空闲停止后退出（下一次 Start 重新开始）。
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

// CheckIdle 记录当前是否有连接；没有连接超过空闲时间时停止 code-server。返回 true 表示已不在运行（监视可以结束）。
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

// establishedConns 统计本网络命名空间内本地端口为 port、状态为 ESTABLISHED 的 TCP 连接（IPv4 与 IPv6）。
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

// tcpEstablished 是 /proc/net/tcp 中 ESTABLISHED 的状态码。
const tcpEstablished = "01"

// countEstablished 解析 /proc/net/tcp 格式：`sl local_address rem_address st …`，地址为 `十六进制 IP:十六进制端口`。
func countEstablished(r io.Reader, port int) (int, error) {
	sc := bufio.NewScanner(r)
	n, first := 0, true
	for sc.Scan() {
		if first { // 表头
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
