package runtimeagent

import (
	"context"
	"net/http"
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

// startIDE 经 og-init 以 agent 身份启动 code-server（只对平台组件开放）。T3 还没有配置时返回 409：代理设置来自启动配置。
// 代理变量与安装 ACP Agent 时相同，code-server 的终端与扩展下载经实例的出站规则访问外部。
func (a *Agent) startIDE(w http.ResponseWriter, r *http.Request) {
	a.applyMu.Lock()
	runEnv := a.runEnv
	a.applyMu.Unlock()
	if runEnv == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the runtime has not been configured yet"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 50*time.Second)
	defer cancel()
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpStartIDE, Env: a.acpInstallEnv(runEnv)})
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

// StartIDE 启动实例内的 code-server（已在运行时只刷新空闲计时），返回它的回环端口。
func (c *Client) StartIDE(ctx context.Context) (IDEStatus, error) {
	var out IDEStatus
	err := c.do(ctx, http.MethodPost, "/v1/ide", nil, &out, http.StatusOK)
	return out, err
}
