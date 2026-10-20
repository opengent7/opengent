package runtimeagent

import (
	"context"
	"fmt"
	"runtime"
	"slices"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// ACP Agent 在实例内的状态（M6 A2，D-074），见 SyncResult.ACPAgents 与 GET /v1/status 的 acp_agents。
const (
	// ACPReady：已安装并写入 T3 设置。
	ACPReady = "ready"
	// ACPInstallFailed：安装失败（下载、校验或超时），本次没有写入 T3 设置。
	ACPInstallFailed = "install_failed"
	// ACPSkipped：已安装，但缺少对应的模型供应商或适配器，没有写入 T3 设置。
	ACPSkipped = "skipped"
)

// ACPAgentStatus 是一个 ACP Agent 最近一次下发的结果。Error 只含简短原因。
type ACPAgentStatus struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	State   string `json:"state"`
	Cached  bool   `json:"cached,omitempty"`
	Error   string `json:"error,omitempty"`
}

// binaryPlatform 是本机在 binary 制品中的平台名。
func binaryPlatform() string {
	switch runtime.GOARCH {
	case "amd64":
		return "linux-x64"
	case "arm64":
		return "linux-arm64"
	}
	return "linux-" + runtime.GOARCH
}

// acpInstallEnv 是安装 ACP Agent 时的代理设置：与 T3 进程相同（管理员在环境变量中设置的代理优先，其次是实例主动隧道的
// 本地 CONNECT 入口）。节点型目标的实例经 DNS 指向出站代理，不需要代理变量。
func (a *Agent) acpInstallEnv(env map[string]string) map[string]string {
	out := map[string]string{}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		if v := env[k]; v != "" {
			out[k] = v
		}
	}
	if a.cfg.AgentProxy != "" {
		agentProxyEnv(out, a.cfg.AgentProxy)
		delete(out, "NODE_USE_ENV_PROXY")
	}
	return out
}

// installACPAgents 经 og-init 安装下发的 ACP Agent，返回安装成功的 Agent 与每个 Agent 的状态。安装失败不返回错误：
// 该 Agent 不写入 T3 设置，实例照常启动（plan-m6-p2.md 第八节第 3 条）。
func (a *Agent) installACPAgents(ctx context.Context, agents []adapter.ACPAgent, env map[string]string) ([]adapter.ACPAgent, []ACPAgentStatus) {
	if len(agents) == 0 {
		return nil, nil
	}
	statuses := make([]ACPAgentStatus, 0, len(agents))
	installs := make([]oginit.ACPInstall, 0, len(agents))
	pending := make([]adapter.ACPAgent, 0, len(agents))
	for _, ag := range agents {
		in, err := acpInstallOf(ag)
		if err != nil {
			statuses = append(statuses, ACPAgentStatus{Key: ag.Key, Version: ag.Version, State: ACPInstallFailed, Error: err.Error()})
			continue
		}
		installs = append(installs, in)
		pending = append(pending, ag)
	}
	if len(installs) == 0 {
		return nil, statuses
	}
	results := map[string]oginit.ACPInstallResult{}
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpInstallACP, ACP: installs, Env: a.acpInstallEnv(env)})
	switch {
	case err != nil:
		a.cfg.Logger.Warn("install acp agents", "error", err)
	case resp == nil || !resp.OK:
		err = fmt.Errorf("og-init refused the install request")
		if resp != nil && resp.Error != "" {
			err = fmt.Errorf("og-init: %s", resp.Error)
		}
	default:
		for _, r := range resp.ACP {
			results[r.Key] = r
		}
	}
	var installed []adapter.ACPAgent
	for _, ag := range pending {
		r, ok := results[ag.Key]
		switch {
		case ok && r.OK && r.Version == ag.Version:
			installed = append(installed, ag)
			statuses = append(statuses, ACPAgentStatus{Key: ag.Key, Version: ag.Version, State: ACPReady, Cached: r.Cached})
		case ok:
			statuses = append(statuses, ACPAgentStatus{Key: ag.Key, Version: ag.Version, State: ACPInstallFailed, Error: r.Error})
		default:
			msg := "no install result"
			if err != nil {
				msg = err.Error()
			}
			statuses = append(statuses, ACPAgentStatus{Key: ag.Key, Version: ag.Version, State: ACPInstallFailed, Error: msg})
		}
	}
	return installed, statuses
}

// acpInstallOf 把下发的制品转换为 og-init 的安装请求；binary 制品按本机平台选择。
func acpInstallOf(ag adapter.ACPAgent) (oginit.ACPInstall, error) {
	in := oginit.ACPInstall{Key: ag.Key, Version: ag.Version, Bin: ag.Wrapper}
	switch p := ag.Package; {
	case p.NPM != "":
		in.NPM, in.Integrity, in.Registry = p.NPM, p.Integrity, p.Registry
	case len(p.Binary) > 0:
		b, ok := p.Binary[binaryPlatform()]
		if !ok {
			return in, fmt.Errorf("no binary package for %s", binaryPlatform())
		}
		in.Binary = &oginit.ACPBinary{URL: b.URL, SHA256: b.SHA256, Command: b.Command}
	default:
		return in, fmt.Errorf("no package")
	}
	if err := oginit.ValidateACPInstalls([]oginit.ACPInstall{in}); err != nil {
		return in, err
	}
	return in, nil
}

// markACPConfigured 把已安装但没有写入 T3 设置的 Agent 标记为 skipped（原因见 Expand 的警告）。
func markACPConfigured(statuses []ACPAgentStatus, configured []string) []ACPAgentStatus {
	for i, s := range statuses {
		if s.State == ACPReady && !slices.Contains(configured, s.Key) {
			statuses[i].State, statuses[i].Error = ACPSkipped, "not configured: missing model provider or adapter"
		}
	}
	return statuses
}
