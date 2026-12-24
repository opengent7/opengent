package service

import (
	"slices"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func selectCLIOverrides(rows []sqlc.RuntimeCliOverride, rt agentDeliveryRuntime, catalog *agentDeliveryCatalog) []sqlc.RuntimeCliOverride {
	blocked := blockedOverrideBuilds(rows)
	sorted := slices.Clone(rows)
	sortCLIOverridesBySemverDesc(sorted)
	seen := map[string]bool{}
	var selected []sqlc.RuntimeCliOverride
	for _, row := range sorted {
		if seen[row.Driver] {
			continue
		}
		spec, ok := domain.LookupCLIOverrideSpec(row.Driver)
		if !ok {
			continue
		}
		constraint := rt.constraints[spec.Key]
		if catalog != nil {
			for _, agent := range catalog.agents {
				if agent.Key == spec.Key {
					constraint = rt.agentConstraint(agent)
					break
				}
			}
		}
		if !domain.CLIOverrideSatisfiesRuntimeConstraint(row.Version, constraint) {
			continue
		}
		seen[row.Driver] = true
		if row.Status != domain.CLIOverrideStatusPublished || blocked[row.Driver].Contains(row.Version) {
			continue
		}
		v := sqlc.AgentVersion{ID: row.ID, Version: row.Version, Packages: row.Packages}
		if catalog != nil {
			if !catalog.allowsOverride(spec.Key, row.Version, rt.version) || !managedAgentReady(spec.Key, v, rt.platforms) {
				continue
			}
		} else if pkgs, err := PackagesOf(v); err != nil || pkgs.Empty() {
			continue
		}
		selected = append(selected, row)
	}
	return selected
}

type catalogOverride struct {
	version         string
	pendingPlatform bool
}

func catalogOverrides(rows []sqlc.RuntimeCliOverride, rt runtimeVersionContext, catalog agentDeliveryCatalog) map[string]catalogOverride {
	counts := map[string]int{}
	out := map[string]catalogOverride{}
	for _, platform := range agentartifact.Platforms {
		target := agentDeliveryRuntime{runtimeVersionContext: rt, platforms: []string{platform}}
		for _, row := range selectCLIOverrides(rows, target, &catalog) {
			spec, _ := domain.LookupCLIOverrideSpec(row.Driver)
			counts[spec.Key]++
			if counts[spec.Key] == len(agentartifact.Platforms) {
				out[spec.Key] = catalogOverride{version: row.Version}
			} else {
				out[spec.Key] = catalogOverride{pendingPlatform: true}
			}
		}
	}
	return out
}

func applyOverrideBlocks(agents []sqlc.AgentDefinition, versions []sqlc.AgentVersion, overrides []sqlc.RuntimeCliOverride) map[string]domain.AgentBuildBlocks {
	blocked := blockedOverrideBuilds(overrides)
	if len(blocked) == 0 {
		return nil
	}
	byAgent := map[string]domain.AgentBuildBlocks{}
	for _, a := range agents {
		if spec, ok := domain.LookupCLIOverrideSpecByKey(a.Key); ok && a.Kind == domain.AgentKindBuiltin {
			byAgent[a.ID] = blocked[spec.Driver]
		}
	}
	for i, v := range versions {
		if byAgent[v.AgentID].Contains(v.Version) {
			versions[i].Status = domain.AgentVersionBlocked
		}
	}
	return byAgent
}
