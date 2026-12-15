//go:build integration

package service

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeManifestDiscoverer struct {
	versions []agentartifact.DiscoveredBinaryVersion
	skipped  int
	err      error
}

func (f *fakeManifestDiscoverer) DiscoverManifestVersions(_ context.Context, manifestKey, _ string, existing map[string]bool) ([]agentartifact.DiscoveredBinaryVersion, int, error) {
	if f.err != nil {
		return nil, 0, f.err
	}
	if manifestKey != agentartifact.ManifestSourceAntigravity {
		return nil, 0, errs.New(errs.CodeInvalidArgument, "unexpected manifest key: "+manifestKey)
	}
	out := make([]agentartifact.DiscoveredBinaryVersion, 0, len(f.versions))
	skipped := f.skipped
	for _, v := range f.versions {
		if existing[v.Version] {
			skipped++
			continue
		}
		out = append(out, v)
	}
	return out, skipped, nil
}

type mutableClock struct{ now time.Time }

func (c *mutableClock) Now() time.Time { return c.now }

func TestAntigravityManifestUpstreamSyncAndBinaryOnlyIntegration(t *testing.T) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	clk := &mutableClock{now: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)}
	rec := audit.NewRecorder(clk)
	cat := NewCatalogService(db, rec, clk)

	x64SHA512 := strings.Repeat("a", 128)
	armSHA512 := strings.Repeat("b", 128)
	disc := &fakeManifestDiscoverer{
		versions: []agentartifact.DiscoveredBinaryVersion{{
			Version: "1.5.27",
			Binary: map[string]agentartifact.DiscoveredBinaryPackage{
				"linux-x64": {
					URL:     "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.27-100/linux-x64/cli_linux_x64.tar.gz",
					SHA512:  x64SHA512,
					Command: "antigravity",
				},
				"linux-arm64": {
					URL:     "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.27-100/linux-arm/cli_linux_arm64.tar.gz",
					SHA512:  armSHA512,
					Command: "antigravity",
				},
			},
		}},
	}
	syncer := NewAgentVersionSyncer(db, rec, clk, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	syncer.SetManifestDiscoverer(disc)
	cat.SetUpstreamSyncer(syncer)

	adminID := ids.New(ids.User)
	require.NoError(t, db.WithTx(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateUser(ctx, sqlc.CreateUserParams{
			ID: adminID, Email: "agy-sync-admin@example.com", Name: "Admin", IsSuperAdmin: true,
		})
		return err
	}))
	adminCtx := auth.WithIdentity(ctx, auth.Identity{UserID: adminID, IsSuperAdmin: true})

	// 1. Seeded antigravity definition reports no npm_package and UpstreamSyncSupported=true.
	agy, err := cat.GetAgent(adminCtx, "antigravity")
	require.NoError(t, err)
	assert.Empty(t, agy.NPMPackage)
	assert.True(t, agy.UpstreamSyncSupported)

	// 2. Binary-only enforcement rejects npm packages for antigravity.
	_, err = cat.CreateAgentVersion(adminCtx, "antigravity", CreateAgentVersionInput{
		Version: "1.5.26",
		Packages: domain.AgentPackages{
			NPM:       "agy@1.5.26",
			Integrity: "sha512-" + strings.Repeat("A", 86) + "==",
		},
	})
	var argErr *errs.Error
	require.ErrorAs(t, err, &argErr)
	assert.Equal(t, errs.CodeInvalidArgument, argErr.Code)

	// 3. Enable auto_discover + auto_publish=beta with 24h cooldown on antigravity.
	autoDiscover := true
	autoPublish := domain.AgentAutoPublishBeta
	cooldown := 24
	rng := ">=1.5.26 <2.0.0"
	updatedAgy, err := cat.UpdateAgent(adminCtx, "antigravity", AgentUpdate{
		VersionPolicy: &domain.AgentVersionPolicyUpdate{
			Range:         &rng,
			AutoDiscover:  &autoDiscover,
			AutoPublish:   &autoPublish,
			CooldownHours: &cooldown,
		},
	})
	require.NoError(t, err)
	assert.True(t, updatedAgy.VersionPolicy.AutoDiscover)
	assert.Equal(t, domain.AgentAutoPublishBeta, updatedAgy.VersionPolicy.AutoPublish)

	// 4. First sync discovers 1.5.27 as discovered (cooldown not elapsed yet).
	res, err := cat.SyncAgentUpstreamVersions(adminCtx, "antigravity")
	require.NoError(t, err)
	assert.Equal(t, "antigravity", res.AgentKey)
	assert.Empty(t, res.NPMPackage)
	assert.Equal(t, "manifest:antigravity", res.UpstreamSource)
	assert.Equal(t, []string{"1.5.27"}, res.Discovered)
	assert.Empty(t, res.Published)

	vers, err := cat.ListAgentVersions(adminCtx, "antigravity")
	require.NoError(t, err)
	require.Len(t, vers, 1)
	assert.Equal(t, domain.AgentVersionDiscovered, vers[0].Status)
	assert.Equal(t, x64SHA512, vers[0].Packages.Binary["linux-x64"].SHA512)
	assert.Equal(t, armSHA512, vers[0].Packages.Binary["linux-arm64"].SHA512)
	assert.Equal(t, "antigravity", vers[0].Packages.Binary["linux-x64"].Command)

	// 5. Advance clock past 24h cooldown and run periodic sweep -> auto-publishes to beta.
	clk.now = clk.now.Add(25 * time.Hour)
	require.NoError(t, syncer.SweepAgentVersions(ctx))

	vers, err = cat.ListAgentVersions(adminCtx, "antigravity")
	require.NoError(t, err)
	require.Len(t, vers, 1)
	assert.Equal(t, domain.AgentVersionPublished, vers[0].Status)
	assert.Equal(t, "beta", vers[0].Channel)

	// 6. Take 1.5.27 offline (deprecated tombstone) -> subsequent sync never re-discovers or republishes.
	_, err = cat.ChangeAgentVersion(adminCtx, "antigravity", "1.5.27", AgentVersionOp{Op: "deprecate"})
	require.NoError(t, err)
	res2, err := cat.SyncAgentUpstreamVersions(adminCtx, "antigravity")
	require.NoError(t, err)
	assert.Empty(t, res2.Discovered)
	assert.Empty(t, res2.Published)
	assert.Equal(t, 1, res2.SkippedCount)

	vers, err = cat.ListAgentVersions(adminCtx, "antigravity")
	require.NoError(t, err)
	require.Len(t, vers, 1)
	assert.Equal(t, domain.AgentVersionDeprecated, vers[0].Status)
}
