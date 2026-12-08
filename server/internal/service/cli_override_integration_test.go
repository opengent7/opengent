//go:build integration

package service

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRuntimeCLIOverridesIntegration(t *testing.T) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	rec := audit.NewRecorder(clock.Real{})
	cat := NewCatalogService(db, rec, clock.Real{})
	delivery := NewCLIOverrideDelivery(db, "https://registry.npmjs.org/", slog.New(slog.NewTextHandler(io.Discard, nil)))

	adminID := ids.New(ids.User)
	memberID := ids.New(ids.User)
	require.NoError(t, db.WithTx(ctx, func(q *sqlc.Queries) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{
			ID: adminID, Email: "cli-override-admin@example.com", Name: "Admin", IsSuperAdmin: true,
		}); err != nil {
			return err
		}
		_, err := q.CreateUser(ctx, sqlc.CreateUserParams{
			ID: memberID, Email: "cli-override-member@example.com", Name: "Member", IsSuperAdmin: false,
		})
		return err
	}))
	adminCtx := auth.WithIdentity(ctx, auth.Identity{UserID: adminID, IsSuperAdmin: true})
	memberCtx := auth.WithIdentity(ctx, auth.Identity{UserID: memberID, IsSuperAdmin: false})

	integrity := "sha512-" + strings.Repeat("B", 86) + "=="
	sha := strings.Repeat("b", 64)

	// Non-admin rejected.
	_, err := cat.CreateRuntimeCLIOverride(memberCtx, CreateRuntimeCLIOverrideInput{
		Driver:   domain.ProviderDriverOpenCode,
		Version:  "2.4.7",
		Packages: domain.AgentPackages{NPM: "@opencode/cli@2.4.7", Integrity: integrity},
	})
	var permErr *errs.Error
	require.ErrorAs(t, err, &permErr)
	assert.Equal(t, errs.CodePermissionDenied, permErr.Code)

	// Create two overrides for opencode + one binary override for antigravity.
	oc1, err := cat.CreateRuntimeCLIOverride(adminCtx, CreateRuntimeCLIOverrideInput{
		Driver:   domain.ProviderDriverOpenCode,
		Version:  "2.4.7",
		Packages: domain.AgentPackages{NPM: "@opencode/cli@2.4.7", Integrity: integrity},
	})
	require.NoError(t, err)
	assert.Equal(t, domain.CLIOverrideStatusPublished, oc1.Status)
	assert.Equal(t, "opencode", oc1.Key)
	assert.Equal(t, "opencode", oc1.Bin)
	assert.Equal(t, adminID, oc1.CreatedBy)

	// Duplicate (driver, version) returns CONFLICT.
	_, err = cat.CreateRuntimeCLIOverride(adminCtx, CreateRuntimeCLIOverrideInput{
		Driver:   domain.ProviderDriverOpenCode,
		Version:  "2.4.7",
		Packages: domain.AgentPackages{NPM: "@opencode/cli@2.4.7", Integrity: integrity},
	})
	var conflictErr *errs.Error
	require.ErrorAs(t, err, &conflictErr)
	assert.Equal(t, errs.CodeConflict, conflictErr.Code)

	oc2, err := cat.CreateRuntimeCLIOverride(adminCtx, CreateRuntimeCLIOverrideInput{
		Driver:   domain.ProviderDriverOpenCode,
		Version:  "2.4.8",
		Packages: domain.AgentPackages{NPM: "@opencode/cli@2.4.8", Integrity: integrity},
	})
	require.NoError(t, err)

	agy, err := cat.CreateRuntimeCLIOverride(adminCtx, CreateRuntimeCLIOverrideInput{
		Driver:  domain.ProviderDriverAntigravity,
		Version: "1.5.27",
		Packages: domain.AgentPackages{Binary: map[string]domain.BinaryPackage{
			"linux-x64": {URL: "https://storage.googleapis.com/antigravity-public/agy.tar.gz", SHA256: sha, Command: "bin/agy"},
		}},
	})
	require.NoError(t, err)
	assert.Equal(t, "antigravity", agy.Key)
	assert.Equal(t, "agy", agy.Bin)

	// Delivery picks latest published override per driver and filters by DriverPolicies when enforced.
	inst := sqlc.AgentInstance{ID: "ins_cli_override_test"}
	ovs, err := delivery.InstanceOverridesForConfig(ctx, inst, runtimeagent.ConfigRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverOpenCode}},
	})
	require.NoError(t, err)
	require.Len(t, ovs, 1)
	assert.Equal(t, "opencode", ovs[0].Key)
	assert.Equal(t, "2.4.8", ovs[0].Version)
	assert.Equal(t, "https://registry.npmjs.org/", ovs[0].Package.Registry)

	// Blocking latest oc2 falls back cleanly to image CLI (does NOT resurrect older oc1, Y4).
	blocked, err := cat.BlockRuntimeCLIOverride(adminCtx, oc2.ID, "regression in 2.4.8")
	require.NoError(t, err)
	assert.Equal(t, domain.CLIOverrideStatusBlocked, blocked.Status)
	assert.Equal(t, "regression in 2.4.8", blocked.BlockedReason)

	ovs, err = delivery.InstanceOverridesForConfig(ctx, inst, runtimeagent.ConfigRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverOpenCode}},
	})
	require.NoError(t, err)
	assert.Empty(t, ovs)

	// Deleting blocked oc2 exposes still-published oc1; deleting oc1 leaves zero overrides for opencode.
	require.NoError(t, cat.DeleteRuntimeCLIOverride(adminCtx, oc2.ID))
	ovs, err = delivery.InstanceOverridesForConfig(ctx, inst, runtimeagent.ConfigRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverOpenCode}},
	})
	require.NoError(t, err)
	require.Len(t, ovs, 1)
	assert.Equal(t, "2.4.7", ovs[0].Version)

	require.NoError(t, cat.DeleteRuntimeCLIOverride(adminCtx, oc1.ID))
	ovs, err = delivery.InstanceOverridesForConfig(ctx, inst, runtimeagent.ConfigRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverOpenCode}},
	})
	require.NoError(t, err)
	assert.Empty(t, ovs)

	// Unenforced driver policy delivers all published drivers (antigravity remains published).
	ovs, err = delivery.InstanceOverridesForConfig(ctx, inst, runtimeagent.ConfigRequest{})
	require.NoError(t, err)
	require.Len(t, ovs, 1)
	assert.Equal(t, "antigravity", ovs[0].Key)

	// Egress preset agent_packages automatically includes active CLI override download hosts (Y1).
	egressSvc := &EgressService{store: db, npmRegistry: "https://registry.npmjs.org/"}
	var presetView EgressPresetView
	require.NoError(t, db.WithTx(ctx, func(q *sqlc.Queries) error {
		return egressSvc.agentPackageDomains(ctx, q, "tnt_unused", &presetView)
	}))
	assert.Contains(t, presetView.Domains, "storage.googleapis.com")

	list, err := cat.ListRuntimeCLIOverrides(adminCtx)
	require.NoError(t, err)
	assert.Len(t, list, 1) // agy (published)
}
