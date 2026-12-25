package runtimeagent

import (
	"context"
	"fmt"
	"slices"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

func (req ConfigRequest) sameCLIInstalls(other *ConfigRequest) bool {
	return req.PreserveCLIOverrides == other.PreserveCLIOverrides &&
		slices.EqualFunc(req.CLIOverrides, other.CLIOverrides, equalCLIOverride) &&
		slices.Equal(req.AgentPackages, other.AgentPackages)
}

func (a *Agent) staleCLIConfig(req ConfigRequest) bool {
	prev := a.applied
	if a.failedCLIInstall != nil {
		prev = a.failedCLIInstall
	}
	if prev == nil {
		return false
	}
	return req.ConfigSeq < prev.ConfigSeq || req.PolicyGeneration < prev.PolicyGeneration ||
		(req.ConfigSeq > 0 && req.ConfigSeq == prev.ConfigSeq && !req.sameCLIInstalls(prev))
}

func (a *Agent) syncCLIOverrides(ctx context.Context, overrides []adapter.CLIOverride, sync bool, env map[string]string) []ACPAgentStatus {
	return a.syncCLIOverridesWithReservation(ctx, overrides, sync, env, "")
}

func (a *Agent) syncCLIOverridesWithReservation(ctx context.Context, overrides []adapter.CLIOverride, sync bool, env map[string]string, reservationID string) []ACPAgentStatus {
	if len(overrides) == 0 && !sync {
		return nil
	}
	statuses := make([]ACPAgentStatus, 0, len(overrides))
	installs := make([]oginit.ACPInstall, 0, len(overrides))
	pending := make([]adapter.CLIOverride, 0, len(overrides))
	for _, ov := range overrides {
		in, err := cliOverrideInstallOf(ov)
		if err != nil {
			statuses = append(statuses, ACPAgentStatus{Key: ov.Key, Version: ov.Version, State: ACPInstallFailed, Error: err.Error()})
			continue
		}
		installs = append(installs, in)
		pending = append(pending, ov)
	}
	if len(installs) == 0 && !sync {
		return statuses
	}
	var results map[string]oginit.ACPInstallResult
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{
		Op:                     oginit.OpInstallCLI,
		CLI:                    installs,
		SyncCLI:                sync,
		Env:                    a.acpInstallEnv(env),
		ColdStartReservationID: reservationID,
	})
	switch {
	case err != nil:
		a.cfg.Logger.Warn("sync cli overrides", "error", err)
	case resp == nil || !resp.OK:
		err = fmt.Errorf("og-init refused the cli override install request")
		if resp != nil && resp.Error != "" {
			err = fmt.Errorf("og-init: %s", resp.Error)
		}
		a.cfg.Logger.Warn("sync cli overrides", "error", err)
	default:
		results = cliInstallResults(resp.CLI)
	}
	for _, ov := range pending {
		r, ok := results[ov.Key]
		switch {
		case ok && r.OK && r.Version == ov.Version:
			statuses = append(statuses, ACPAgentStatus{Key: ov.Key, Version: ov.Version, State: ACPReady, Cached: r.Cached})
		case ok && r.OK:
			statuses = append(statuses, ACPAgentStatus{Key: ov.Key, Version: ov.Version, State: ACPInstallFailed, Error: "unexpected installed CLI version"})
		case ok:
			statuses = append(statuses, ACPAgentStatus{Key: ov.Key, Version: ov.Version, State: ACPInstallFailed, Error: r.Error})
		default:
			msg := "no install result"
			if err != nil {
				msg = err.Error()
			}
			statuses = append(statuses, ACPAgentStatus{Key: ov.Key, Version: ov.Version, State: ACPInstallFailed, Error: msg})
		}
	}
	return statuses
}

func cliInstallResults(results []oginit.ACPInstallResult) map[string]oginit.ACPInstallResult {
	byKey := make(map[string]oginit.ACPInstallResult, len(results))
	for _, r := range results {
		if _, duplicate := byKey[r.Key]; duplicate {
			r = oginit.ACPInstallResult{Key: r.Key, Error: "duplicate CLI install result"}
		}
		byKey[r.Key] = r
	}
	return byKey
}

func cliOverrideInstallOf(ov adapter.CLIOverride) (oginit.ACPInstall, error) {
	in := oginit.ACPInstall{Key: ov.Key, Version: ov.Version, Bin: ov.Bin}
	switch p := ov.Package; {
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

func mergePreservedCLIOverrides(prev *[]ACPAgentStatus, next []ACPAgentStatus) []ACPAgentStatus {
	if prev == nil || len(*prev) == 0 {
		return next
	}
	if len(next) == 0 {
		out := make([]ACPAgentStatus, len(*prev))
		copy(out, *prev)
		return out
	}
	seen := make(map[string]struct{}, len(next))
	for _, st := range next {
		if st.Key != "" {
			seen[st.Key] = struct{}{}
		}
	}
	out := make([]ACPAgentStatus, 0, len(*prev)+len(next))
	for _, st := range *prev {
		if _, replaced := seen[st.Key]; !replaced {
			out = append(out, st)
		}
	}
	out = append(out, next...)
	return out
}
