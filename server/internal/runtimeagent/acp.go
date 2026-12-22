package runtimeagent

import (
	"context"
	"fmt"
	"runtime"
	"slices"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

const (
	ACPReady         = "ready"
	ACPInstallFailed = "install_failed"
	ACPSkipped       = "skipped"
)

type ACPAgentStatus struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	State   string `json:"state"`
	Cached  bool   `json:"cached,omitempty"`
	Error   string `json:"error,omitempty"`
}

func binaryPlatform() string {
	switch runtime.GOARCH {
	case "amd64":
		return "linux-x64"
	case "arm64":
		return "linux-arm64"
	}
	return "linux-" + runtime.GOARCH
}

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

func (a *Agent) installACPAgents(ctx context.Context, agents []adapter.ACPAgent, env map[string]string) ([]adapter.ACPAgent, []ACPAgentStatus) {
	return a.installACPAgentsWithReservation(ctx, agents, env, "")
}

func (a *Agent) installACPAgentsWithReservation(ctx context.Context, agents []adapter.ACPAgent, env map[string]string, reservationID string) ([]adapter.ACPAgent, []ACPAgentStatus) {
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
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{
		Op:                     oginit.OpInstallACP,
		ACP:                    installs,
		Env:                    a.acpInstallEnv(env),
		ColdStartReservationID: reservationID,
	})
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

func acpInstallOf(ag adapter.ACPAgent) (oginit.ACPInstall, error) {
	in := oginit.ACPInstall{Key: ag.Key, Version: ag.Version, Bin: ag.Wrapper}
	switch p := ag.Package; {
	case p.NPM != "":
		in.NPM, in.Integrity, in.Registry = p.NPM, p.Integrity, p.Registry
		for _, pp := range p.PlatformPackages[binaryPlatform()] {
			in.PlatformPackages = append(in.PlatformPackages, oginit.ACPPlatformNPM{NPM: pp.NPM, Integrity: pp.Integrity})
		}
	case len(p.Binary) > 0:
		b, ok := p.Binary[binaryPlatform()]
		if !ok {
			return in, fmt.Errorf("no binary package for %s", binaryPlatform())
		}
		in.Binary = &oginit.ACPBinary{URL: b.URL, SHA256: b.SHA256, SHA512: b.SHA512, Command: b.Command}
	default:
		return in, fmt.Errorf("no package")
	}
	if err := oginit.ValidateACPInstalls([]oginit.ACPInstall{in}); err != nil {
		return in, err
	}
	return in, nil
}

func markACPConfigured(statuses []ACPAgentStatus, configured []string) []ACPAgentStatus {
	for i, s := range statuses {
		if s.State == ACPReady && !slices.Contains(configured, s.Key) {
			statuses[i].State, statuses[i].Error = ACPSkipped, "not configured: missing model provider or adapter"
		}
	}
	return statuses
}
