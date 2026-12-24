package capsync

import (
	"sort"
	"strings"
)

func AdapterMCP(report *Report, items []MCP, agent string) []MCP {
	candidates := For(items, agent)
	winners := make(map[string]MCP, len(candidates))
	for _, item := range candidates {
		if item.Delivery == MCPDeliveryT3 || item.Delivery == MCPDeliveryBlocked {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(item.Name))
		if key == "" {
			if report != nil {
				report.Warn("mcp entry for %s has an empty name; skipped", agent)
			}
			continue
		}
		current, exists := winners[key]
		if !exists || mcpWinnerBeats(item, current) {
			winners[key] = item
		}
	}
	keys := make([]string, 0, len(winners))
	for key := range winners {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]MCP, 0, len(keys))
	for _, key := range keys {
		out = append(out, winners[key])
	}
	return out
}

func mcpWinnerBeats(candidate, current MCP) bool {
	candidateProject := strings.TrimSpace(candidate.ProjectID) != ""
	currentProject := strings.TrimSpace(current.ProjectID) != ""
	if candidateProject != currentProject {
		return candidateProject
	}
	return strings.TrimSpace(candidate.ID) < strings.TrimSpace(current.ID)
}
