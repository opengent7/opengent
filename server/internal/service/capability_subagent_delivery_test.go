package service

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSubagentDeliveryPerAgent(t *testing.T) {
	inst := sqlc.AgentInstance{TenantID: "tenant", ProjectID: "project", ID: "instance"}
	tenant := sqlc.Subagent{ID: "a", Name: "reviewer", Scope: "tenant", Status: domain.CapabilityActive}
	project := sqlc.Subagent{ID: "z", Name: "reviewer", Scope: "project", ProjectID: inst.ProjectID, Status: domain.CapabilityActive}
	forAgents := func(row sqlc.Subagent, agents ...string) sqlc.Subagent {
		row.ApplicableAgents = agents
		return row
	}
	other := project
	other.ID, other.ProjectID = "other", "sibling"
	disabled := project
	disabled.Status = domain.CapabilityDisabled
	invalid := project
	invalid.Name = "bad/name"
	sameScope := project
	sameScope.ID, sameScope.Name = "b", " Reviewer "
	all := []string{"claude-code", "codex", "opencode", "antigravity", "qwen-code", "cursor"}
	for _, tc := range []struct {
		name string
		rows []sqlc.Subagent
		off  []string
		want map[string][]string
	}{
		{
			"disjoint",
			[]sqlc.Subagent{forAgents(tenant, "codex"), forAgents(project, "claude-code")},
			nil,
			map[string][]string{"a": {"codex"}, "z": {"claude-code"}},
		},
		{
			"partial",
			[]sqlc.Subagent{forAgents(tenant, "codex", "cursor"), forAgents(project, "cursor", "claude-code")},
			nil,
			map[string][]string{"a": {"codex"}, "z": {"cursor", "claude-code"}},
		},
		{
			"wildcard narrowed to one",
			[]sqlc.Subagent{tenant, forAgents(project, "claude-code", "cursor", "opencode", "qwen-code", "antigravity")},
			nil,
			map[string][]string{"a": {"codex"}, "z": {"claude-code", "cursor", "opencode", "qwen-code", "antigravity"}},
		},
		{"both wildcard", []sqlc.Subagent{tenant, project}, nil, map[string][]string{"z": all}},
		{"member opted out of project", []sqlc.Subagent{tenant, project}, []string{"z"}, map[string][]string{"a": all}},
		{"both off", []sqlc.Subagent{tenant, project}, []string{"a", "z"}, map[string][]string{}},
		{"inactive or other project", []sqlc.Subagent{tenant, disabled, other}, nil, map[string][]string{"a": all}},
		{
			"same scope normalized tie",
			[]sqlc.Subagent{tenant, project, forAgents(sameScope, "codex")},
			nil,
			map[string][]string{"b": {"codex"}, "z": {"claude-code", "cursor", "opencode", "qwen-code", "antigravity"}},
		},
		{"invalid file name", []sqlc.Subagent{invalid}, nil, map[string][]string{}},
		{"unsupported file target", []sqlc.Subagent{forAgents(project, "pi", "unknown")}, nil, map[string][]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var overrides []sqlc.InstanceCapability
			for _, id := range tc.off {
				overrides = append(overrides, sqlc.InstanceCapability{CapabilityType: domain.CapabilitySubagent, CapabilityID: id})
			}
			q := sqlc.New(mockQueryDB{
				queryRow: func(query string, _ ...any) pgx.Row {
					require.Contains(t, query, "GetTenantSecurityPolicy")
					return t3BytesRow{b: []byte("{}")}
				},
				query: func(query string, _ ...any) (pgx.Rows, error) {
					switch {
					case strings.Contains(query, "ListSubagents"):
						return &t3StructRows[sqlc.Subagent]{rows: tc.rows}, nil
					case strings.Contains(query, "ListInstanceCapabilityOverrides"):
						return &t3StructRows[sqlc.InstanceCapability]{rows: overrides}, nil
					default:
						return emptyRows{}, nil
					}
				},
			})
			render := func() []capsync.Subagent {
				t.Helper()
				list, err := instanceCapabilities(t.Context(), q, inst)
				require.NoError(t, err)
				for _, item := range list {
					require.NotEqual(t, other.ID, item.ID)
					if item.Enabled {
						require.Equal(t, "reviewer", item.Name)
					}
					require.Equal(t, len(tc.want[item.ID]) > 0, item.Enabled, item.ID)
				}
				d := delivery{inst: inst, q: q}
				var out runtimeagent.Capabilities
				require.NoError(t, d.populate(t.Context(), &out))
				got := map[string][]string{}
				for _, item := range out.Subagents {
					require.Equal(t, "reviewer", item.Name)
					require.NotContains(t, got, item.ID)
					got[item.ID] = nil
				}
				for _, agent := range domain.SupportedAgents {
					selected := capsync.For(out.Subagents, agent)
					require.LessOrEqual(t, len(selected), 1, agent)
					for _, item := range selected {
						got[item.ID] = append(got[item.ID], agent)
					}
				}
				require.Len(t, got, len(tc.want))
				for id, agents := range tc.want {
					require.ElementsMatch(t, agents, got[id], id)
				}
				return out.Subagents
			}
			first := render()
			slices.Reverse(tc.rows)
			require.Equal(t, first, render())
		})
	}
}
