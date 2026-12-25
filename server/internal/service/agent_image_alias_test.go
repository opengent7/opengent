package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentImageAliasPlan(t *testing.T) {
	const full, short, high = "8.1.0+aaa", "8.1+aaa", "9.0.0"
	agent := sqlc.AgentDefinition{ID: "agent", Key: "codex", Kind: domain.AgentKindBuiltin}
	for _, tc := range []struct {
		name, version, image string
		ready                bool
	}{
		{"short_image", full, short, true},
		{"short_row", short, full, true},
		{"exact", full, full, true},
		{"other_build", full, "8.1+bbb", false},
		{"plain", full, "8.1", false},
		{"missing", full, "", false},
		{"invalid", full, "invalid", false},
	} {
		for _, pin := range []string{"", "chosen"} {
			t.Run(tc.name+"/pin_"+pin, func(t *testing.T) {
				versions := []sqlc.AgentVersion{
					{ID: "chosen", AgentID: agent.ID, Version: tc.version, Status: domain.AgentVersionPublished, Packages: []byte("{}")},
					{ID: "high", AgentID: agent.ID, Version: high, Status: domain.AgentVersionPublished, Packages: []byte(`{"npm":"@openai/codex@9.0.0","integrity":"sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="}`)},
				}
				rt := runtimeVersionContext{version: "rt-1.0.0", installedCLIs: map[string]string{"codex": tc.image}}
				row := sqlc.TenantAgent{PinnedVersionID: optText(pin)}
				plan, err := newAgentDeliveryPlan(agent, row, versions, rt, []string{"linux-arm64"}, nil, true)
				require.NoError(t, err)
				assert.True(t, plan.eligible["chosen"])
				assert.Equal(t, tc.ready, plan.ready["chosen"])
				assert.Equal(t, pin == "", plan.ready["high"])
				invalid := "artifact"
				if tc.ready {
					invalid = ""
				}
				assert.Equal(t, invalid, plan.selectedInvalidReason(tc.version, versions))
				for _, prefs := range [][2]string{{tc.version, high}, {"", tc.version}, {"", ""}} {
					got, reason := plan.resolve(prefs[0], prefs[1], true)
					switch {
					case tc.ready && (pin != "" || prefs[0] != "" || prefs[1] != ""):
						assert.Empty(t, reason)
						assert.Equal(t, domain.VersionSourceImage, got.Source)
						assert.Equal(t, tc.image, got.Candidate.Version)
						assert.Empty(t, got.Candidate.ID)
					case pin != "":
						assert.Equal(t, domain.VersionSourceNone, got.Source)
						assert.Equal(t, domain.AgentPackageNotFetched, reason)
					default:
						assert.Empty(t, reason)
						assert.Equal(t, domain.VersionSourceVersion, got.Source)
						assert.Equal(t, high, got.Candidate.Version)
					}
				}
				view, err := tenantAgentView(agent, row, true, versions, nil, rt, "")
				require.NoError(t, err)
				if pin != "" {
					assert.Equal(t, tc.version, view.PinnedVersion)
					if tc.ready {
						assert.Equal(t, domain.VersionSourceImage, view.EffectiveSource)
						assert.Equal(t, tc.image, view.EffectiveVersion)
					} else {
						assert.Equal(t, domain.VersionSourceVersion, view.EffectiveSource)
						assert.Equal(t, tc.version, view.EffectiveVersion)
					}
				}
				external, err := newAgentDeliveryPlan(agent, row, versions, rt, []string{"linux-arm64"}, nil, false)
				require.NoError(t, err)
				assert.False(t, external.ready["chosen"])
			})
		}
	}
}
