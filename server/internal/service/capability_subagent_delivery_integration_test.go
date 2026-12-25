//go:build integration

package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSubagentDeliveryMemberSelectionAndCleanup(t *testing.T) {
	db, f, instance := seedT3PolicyInstance(t)
	admin := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
	owner := tenantUserCtx(t.Context(), f.tenantA, f.memberA, authz.Member)
	svc := NewCapabilityService(db, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil)
	tenantPrompt, projectPrompt := "tenant reviewer", "project reviewer"
	tenant, err := svc.CreateSubagent(admin, SubagentInput{
		Scope: "tenant", Name: "reviewer", Prompt: &tenantPrompt, Agents: &[]string{codex.Agent},
	})
	require.NoError(t, err)
	project, err := svc.CreateSubagent(admin, SubagentInput{
		Scope: "project", ProjectID: f.projectA, Name: "reviewer", Prompt: &projectPrompt, Agents: &[]string{claudecode.Agent},
	})
	require.NoError(t, err)

	env := capsync.Env{Home: t.TempDir(), Report: &capsync.Report{}}
	codexPath := env.Path(filepath.Join(codex.SubagentsDir, "reviewer.toml"))
	claudePath := env.Path(filepath.Join(claudecode.SubagentsDir, "reviewer.md"))
	personal := env.Path(filepath.Join(claudecode.SubagentsDir, "personal.md"))
	require.NoError(t, os.MkdirAll(filepath.Dir(personal), 0o700))
	require.NoError(t, os.WriteFile(personal, []byte("personal"), 0o600))
	check := func(codexPrompt, claudePrompt string, enabled ...string) {
		t.Helper()
		list, err := svc.ListInstance(owner, instance)
		require.NoError(t, err)
		var effective []string
		for _, it := range list.Items {
			if it.Type == domain.CapabilitySubagent && it.Enabled {
				effective = append(effective, it.ID)
			}
		}
		require.ElementsMatch(t, enabled, effective)
		var inst sqlc.AgentInstance
		require.NoError(t, db.WithScope(owner, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
			var err error
			inst, err = q.GetInstance(owner, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: instance})
			return err
		}))
		payload, err := svc.InstancePayloadWithReadiness(owner, inst, true, domain.SecretDeliveryReadiness{})
		require.NoError(t, err)
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		var plan capsync.Plan
		require.NoError(t, json.Unmarshal(raw, &plan))
		var delivered []string
		for _, it := range plan.Subagents {
			delivered = append(delivered, it.ID)
		}
		require.ElementsMatch(t, enabled, delivered)
		require.NoError(t, codex.ApplyCapabilities(owner, env, plan))
		require.NoError(t, claudecode.ApplyCapabilities(owner, env, plan))
		require.Empty(t, env.Report.Failures)
		for path, prompt := range map[string]string{codexPath: codexPrompt, claudePath: claudePrompt} {
			if prompt == "" {
				require.NoFileExists(t, path)
				require.NoFileExists(t, filepath.Join(filepath.Dir(path), capsync.MarkerFile))
				continue
			}
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Contains(t, string(raw), prompt)
		}
		content, err := os.ReadFile(personal)
		require.NoError(t, err)
		require.Equal(t, "personal", string(content))
	}
	check(tenantPrompt, projectPrompt, tenant.ID, project.ID)
	_, err = svc.UpdateSubagent(admin, tenant.ID, SubagentInput{Agents: &[]string{}})
	require.NoError(t, err)
	check(tenantPrompt, projectPrompt, tenant.ID, project.ID)
	_, err = svc.UpdateSubagent(admin, project.ID, SubagentInput{Agents: &[]string{}})
	require.NoError(t, err)
	check(projectPrompt, projectPrompt, project.ID)
	available, err := svc.ListSubagents(admin, f.projectA)
	require.NoError(t, err)
	require.Len(t, available, 2)

	off := false
	toggle := InstanceToggle{Type: domain.CapabilitySubagent, ID: project.ID, Enabled: &off}
	_, err = svc.SetInstance(owner, instance, []InstanceToggle{toggle})
	require.NoError(t, err)
	check(tenantPrompt, tenantPrompt, tenant.ID)
	toggle.Enabled = nil
	_, err = svc.SetInstance(owner, instance, []InstanceToggle{toggle})
	require.NoError(t, err)
	check(projectPrompt, projectPrompt, project.ID)
	_, err = svc.SetAssignment(admin, AssignmentInput{
		ProjectID: f.projectA, Type: domain.CapabilitySubagent, ID: project.ID, Mode: domain.ModeOptional,
	})
	require.NoError(t, err)
	check(tenantPrompt, tenantPrompt, tenant.ID)
	on := true
	toggle.Enabled = &on
	_, err = svc.SetInstance(owner, instance, []InstanceToggle{toggle})
	require.NoError(t, err)
	check(projectPrompt, projectPrompt, project.ID)
	require.NoError(t, svc.DeleteSubagent(admin, project.ID))
	check(tenantPrompt, tenantPrompt, tenant.ID)
	_, err = svc.UpdateSubagent(admin, tenant.ID, SubagentInput{Agents: &[]string{codex.Agent}})
	require.NoError(t, err)
	check(tenantPrompt, "", tenant.ID)
	_, err = svc.SetAssignment(admin, AssignmentInput{
		ProjectID: f.projectA, Type: domain.CapabilitySubagent, ID: tenant.ID, Mode: domain.ModeDisabled,
	})
	require.NoError(t, err)
	check("", "")
}
