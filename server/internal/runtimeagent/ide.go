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

type IDEStatus struct {
	Running bool `json:"running"`
	Port    int  `json:"port"`
	Started bool `json:"started"`
}

const (
	IDETerminalProxyOnly = "proxy_only"
	IDETerminalInheritT3 = "inherit_t3"
)

type IDEOptions struct {
	TerminalEnv          string `json:"terminal_env,omitempty"`
	ExtensionMarketplace string `json:"extension_marketplace,omitempty"`
	ExtensionGalleryURL  string `json:"extension_gallery_url,omitempty"`
}

func (o IDEOptions) Defaults() bool {
	return o.TerminalEnv != IDETerminalInheritT3 && (o.ExtensionMarketplace == "" || o.ExtensionMarketplace == oginit.IDEMarketplaceDefault)
}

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
	// Agent 制品目录不是密钥，仅代理模式也传入以保持终端 CLI 与 T3 版本一致。
	for k, v := range runEnv {
		if strings.HasPrefix(k, oginit.AgentHomeEnvPrefix) {
			env[k] = v
		}
	}
	if initOpts.InheritEnv {
		env = maps.Clone(runEnv)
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

// opts 为默认值时不带请求体，以兼容旧版 Runtime Agent。
func (c *Client) StartIDE(ctx context.Context, opts IDEOptions) (IDEStatus, error) {
	var out IDEStatus
	var body any
	if opts != (IDEOptions{}) {
		body = opts
	}
	err := c.do(ctx, http.MethodPost, "/v1/ide", body, &out, http.StatusOK)
	return out, err
}
