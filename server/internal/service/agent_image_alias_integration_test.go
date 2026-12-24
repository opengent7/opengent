//go:build integration

package service

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentImageAliasDeliveryIntegration(t *testing.T) {
	const full, short, high = "8.1.0+aaa", "8.1+aaa", "9.0.0"
	for _, tc := range []struct {
		name, version, image string
		pin, ready           bool
	}{
		{"member", full, short, false, true},
		{"keep_long", full, short, false, true},
		{"keep_short", short, full, false, true},
		{"pin", short, full, true, true},
		{"different_member", full, "8.1+bbb", false, false},
		{"different_pin", short, "8.1.0+bbb", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, f, id := seedT3PolicyInstance(t)
			q := db.Queries()
			agentID, _ := seedManagedBuild(t, q, high, managedBuildCase{alias: tc.version, status: domain.AgentVersionPublished})
			row, err := q.GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: agentID, Version: tc.version})
			require.NoError(t, err)
			_, err = q.UpdateAgentPackageSettings(ctx, []byte(`{"cli_source":"managed"}`))
			require.NoError(t, err)
			_, err = q.UpdatePlatformProviderPolicy(ctx, []byte(`{"allow_personal_provider_login":true,"allowed_personal_login_drivers":["codex"]}`))
			require.NoError(t, err)
			var inst sqlc.AgentInstance
			require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
				var err error
				inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id})
				if err != nil {
					return err
				}
				_, err = tx.Exec(ctx, `UPDATE runtime_versions SET is_default=true, installed_clis=$2, features=ARRAY['agent-packages','managed_policy'] WHERE id=$1`, inst.RuntimeVersionID, memberAgentVersionsJSON(map[string]string{"codex": tc.image}))
				return err
			}))
			require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
				_, err := q.UpsertTenantProvider(ctx, sqlc.UpsertTenantProviderParams{TenantID: f.tenantA, Driver: domain.ProviderDriverCodex, Enabled: true, ConfigOverrides: []byte("{}"), UpdatedBy: text(f.adminA)})
				if err != nil {
					return err
				}
				config := sqlc.UpsertTenantAgentParams{TenantID: f.tenantA, AgentID: agentID, Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeFollowLatest}
				if tc.name == "keep_long" || tc.name == "keep_short" {
					config.UpgradePolicy = domain.TenantAgentUpgradeKeep
				}
				if tc.pin {
					config.PinnedVersionID = optText(row.ID)
				}
				if _, err = q.UpsertTenantAgent(ctx, config); err != nil {
					return err
				}
				if err = q.SetTenantAgentPackagePolicy(ctx, sqlc.SetTenantAgentPackagePolicyParams{ID: f.tenantA, AgentPackagePolicy: []byte(`{"member_version_choice":true}`)}); err != nil {
					return err
				}
				return q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{ID: f.tenantA, SecurityPolicy: []byte(`{"allow_personal_provider_login":true,"personal_login_drivers":["codex"]}`)})
			}))
			logger := slog.New(slog.DiscardHandler)
			queue, err := lifecycle.NewInsertOnlyQueue(db.Pool(), logger)
			require.NoError(t, err)
			svc := NewInstanceService(db, audit.NewRecorder(clock.Real{}), clock.Real{}, queue, ConnectOptions{})
			svc.SetAgentPackageDelivery(NewAgentPackageDelivery(db, aliasArtifactObjects{}, func(context.Context, sqlc.AgentInstance) string { return "docker" }, logger))
			caller := t3HumanCtx(f.memberA, false, f.tenantA, "member")
			_, err = svc.SetAgentVersions(caller, id, map[string]string{"codex": tc.version}, nil)
			require.NoError(t, err)
			check := func(resolved string) {
				t.Helper()
				choice, err := svc.AgentVersionChoice(caller, id)
				require.NoError(t, err)
				i := slices.IndexFunc(choice.Agents, func(a AgentVersionChoiceAgent) bool { return a.Key == "codex" })
				require.NotEqual(t, -1, i)
				a := choice.Agents[i]
				assert.Equal(t, tc.version, a.Selected)
				assert.Equal(t, resolved, a.Resolved)
				j := slices.IndexFunc(a.Versions, func(v AgentVersionChoiceOption) bool { return v.Version == tc.version })
				require.NotEqual(t, -1, j)
				assert.Equal(t, tc.ready, a.Versions[j].Ready)
				if tc.ready {
					assert.Empty(t, a.SelectedInvalidReason)
				} else {
					assert.Equal(t, "artifact", a.SelectedInvalidReason)
				}
				if !tc.pin {
					assert.Equal(t, high, a.Latest)
				} else if tc.ready {
					assert.Equal(t, tc.image, a.Default)
				}
			}
			check(tc.version)
			cfg := runtimeagent.ConfigRequest{PersonalLoginDrivers: []string{domain.ProviderDriverCodex}}
			require.NoError(t, NewCLIOverrideDelivery(db, "", logger).ApplyInstanceOverridesForConfig(ctx, inst, &cfg))
			assert.Equal(t, tc.ready || !tc.pin, slices.Contains(cfg.PersonalLoginDrivers, domain.ProviderDriverCodex))
			switch {
			case tc.ready:
				assert.Empty(t, cfg.CLIOverrides)
				check(tc.image)
				if tc.pin {
					return
				}
				apply := func() {
					t.Helper()
					for range 2 {
						cfg := runtimeagent.ConfigRequest{PersonalLoginDrivers: []string{domain.ProviderDriverCodex}}
						require.NoError(t, NewCLIOverrideDelivery(db, "", logger).ApplyInstanceOverridesForConfig(ctx, inst, &cfg))
					}
				}
				choice := func() AgentVersionChoiceAgent {
					t.Helper()
					view, err := svc.AgentVersionChoice(caller, id)
					require.NoError(t, err)
					for _, agent := range view.Agents {
						if agent.Key == "codex" {
							return agent
						}
					}
					t.Fatal("missing codex")
					return AgentVersionChoiceAgent{}
				}
				apply()
				assert.Equal(t, high, choice().Default)
				require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
					logs, err := q.ListAuditLogsPage(ctx, sqlc.ListAuditLogsPageParams{TenantID: optText(f.tenantA), Action: optText(lifecycle.WarningAgentVersionChanged), ResourceType: optText("instance"), ResourceID: optText(id), PageLimit: 1})
					assert.Len(t, logs, 0)
					return err
				}))
				toggle := func(enabled bool) {
					t.Helper()
					policy := []byte(`{"member_version_choice":false}`)
					if enabled {
						policy = []byte(`{"member_version_choice":true}`)
					}
					require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
						return q.SetTenantAgentPackagePolicy(ctx, sqlc.SetTenantAgentPackagePolicyParams{ID: f.tenantA, AgentPackagePolicy: policy})
					}))
					apply()
				}
				toggle(false)
				require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
					current, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id})
					if err != nil {
						return err
					}
					assert.Equal(t, high, domain.ParseMemberAgentVersions(current.ResolvedAgentVersions)["codex"])
					assert.Equal(t, tc.version, domain.ParseMemberAgentVersions(current.AgentVersions)["codex"])
					return nil
				}))
				toggle(true)
				check(tc.image)
				_, err = svc.SetAgentVersions(caller, id, map[string]string{}, map[string]string{"codex": tc.version})
				require.NoError(t, err)
				assert.Empty(t, choice().Resolved)
				apply()
				assert.Equal(t, high, choice().Resolved)
			case tc.pin:
				assert.Empty(t, cfg.CLIOverrides)
				check("")
			default:
				require.Len(t, cfg.CLIOverrides, 1)
				assert.Equal(t, high, cfg.CLIOverrides[0].Version)
				check(high)
			}
		})
	}
}
