package runtimeagent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

// IDEStatus 是 POST /v1/ide 的响应（M6 C17）：code-server 在沙箱内回环上的端口，平台据此签发端口预览地址。
type IDEStatus struct {
	Running bool `json:"running"`
	Port    int  `json:"port"`
	// Started 表示本次请求启动了 code-server（false 表示已在运行）。
	Started bool `json:"started"`
}

// IDE 终端环境的取值（与租户安全策略 ide_terminal_env 相同）。
const (
	// IDETerminalProxyOnly 只向 IDE 终端注入代理环境变量。
	IDETerminalProxyOnly = "proxy_only"
	// IDETerminalInheritT3 允许 IDE 终端继承 T3 的进程环境。
	IDETerminalInheritT3 = "inherit_t3"
)

// IDEOptions 是 POST /v1/ide 的可选请求体：租户安全策略中的 IDE 设置（产品负责人 2026-10-24，待确认第 29 项）。零值为默认
// （终端只带代理变量、默认扩展市场）。旧版 Runtime Agent 忽略请求体，控制面据 StatusResponse.IDEOptions 判断是否支持。
type IDEOptions struct {
	TerminalEnv          string `json:"terminal_env,omitempty"`
	ExtensionMarketplace string `json:"extension_marketplace,omitempty"`
	ExtensionGalleryURL  string `json:"extension_gallery_url,omitempty"`
}

// Defaults 表示设置都是默认值。
func (o IDEOptions) Defaults() bool {
	return o.TerminalEnv != IDETerminalInheritT3 && (o.ExtensionMarketplace == "" || o.ExtensionMarketplace == oginit.IDEMarketplaceDefault)
}

// initOptions 转换为 og-init 的设置并校验。
func (o IDEOptions) initOptions() (oginit.IDEOptions, error) {
	if o.TerminalEnv != "" && o.TerminalEnv != IDETerminalProxyOnly && o.TerminalEnv != IDETerminalInheritT3 {
		return oginit.IDEOptions{}, errors.New("unknown terminal_env")
	}
	out := oginit.IDEOptions{InheritEnv: o.TerminalEnv == IDETerminalInheritT3, Marketplace: o.ExtensionMarketplace}
	if o.ExtensionMarketplace == oginit.IDEMarketplaceCustom {
		out.GalleryURL = o.ExtensionGalleryURL
	}
	return out, out.Validate()
}

// startIDE 经 og-init 以 agent 身份启动 code-server（只对平台组件开放）。T3 还没有配置时返回 409：代理设置来自启动配置。
// 默认只带代理变量（与安装 ACP Agent 时相同）与 Agent 制品目录，code-server 的终端与扩展下载经实例的出站规则访问外部；请求体的
// terminal_env=inherit_t3 时带上 T3 进程的全部环境（平台下发的模型配置与绑定的 env 密钥），扩展市场按 extension_marketplace。
func (a *Agent) startIDE(w http.ResponseWriter, r *http.Request) {
	var opts IDEOptions
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&opts); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
			return
		}
	}
	initOpts, err := opts.initOptions()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	a.applyMu.Lock()
	runEnv := a.runEnv
	a.applyMu.Unlock()
	if runEnv == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the runtime has not been configured yet"})
		return
	}
	env := a.acpInstallEnv(runEnv)
	// Agent 制品目录不是密钥，只带代理变量时也传入：终端里的 claude / codex 与 T3 使用同一个版本（待确认第 275 项）。
	for k, v := range runEnv {
		if strings.HasPrefix(k, oginit.AgentHomeEnvPrefix) {
			env[k] = v
		}
	}
	if initOpts.InheritEnv {
		env = maps.Clone(runEnv) // 已含代理设置（putConfig 中的 agentProxyEnv）
	}
	ctx, cancel := context.WithTimeout(r.Context(), 50*time.Second)
	defer cancel()
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpStartIDE, Env: env, IDE: &initOpts})
	if err != nil || resp == nil || resp.IDE == nil {
		a.cfg.Logger.Warn("start ide", "error", err)
		msg := "the IDE could not be started"
		if resp != nil && resp.Error != "" {
			msg += ": " + resp.Error
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": msg})
		return
	}
	a.idePort.Store(int32(resp.IDE.Port)) //nolint:gosec // 端口在 1–65535
	if resp.IDE.Started {
		a.cfg.Logger.Info("ide started", "port", resp.IDE.Port)
	}
	writeJSON(w, http.StatusOK, IDEStatus{Running: resp.IDE.Running, Port: resp.IDE.Port, Started: resp.IDE.Started})
}

// StartIDE 启动实例内的 code-server（已在运行时只刷新空闲计时），返回它的回环端口。opts 为默认值时不带请求体（与旧版
// Runtime Agent 的请求相同）。
func (c *Client) StartIDE(ctx context.Context, opts IDEOptions) (IDEStatus, error) {
	var out IDEStatus
	var body any
	if opts != (IDEOptions{}) {
		body = opts
	}
	err := c.do(ctx, http.MethodPost, "/v1/ide", body, &out, http.StatusOK)
	return out, err
}
