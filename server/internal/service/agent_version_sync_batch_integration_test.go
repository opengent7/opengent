//go:build integration

package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentVersionSyncBatchPG18Integration(t *testing.T) {
	ctx := t.Context()
	db := openRuntimeRegistrationTestStore(t)
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	pubPast := now.Add(-48 * time.Hour)
	pubOlder := now.Add(-72 * time.Hour)
	clk := clocktest.New(now)
	rec := audit.NewRecorder(clk)
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

	adminID := ids.New(ids.User)
	require.NoError(t, db.WithTx(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateUser(ctx, sqlc.CreateUserParams{
			ID: adminID, Email: "agent-sync-batch-admin@example.com", Name: "Batch Admin", IsSuperAdmin: true,
		})
		return err
	}))
	adminCtx := auth.WithIdentity(ctx, auth.Identity{UserID: adminID, IsSuperAdmin: true})

	claudeAgent, err := db.Queries().GetAgentDefinition(ctx, "claude-code")
	require.NoError(t, err)
	codexAgent, err := db.Queries().GetAgentDefinition(ctx, "codex")
	require.NoError(t, err)

	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	pkgJSON := func(pkg, ver string) string {
		raw, mErr := json.Marshal(domain.AgentPackages{NPM: pkg + "@" + ver, Integrity: integrity})
		require.NoError(t, mErr)
		return string(raw)
	}

	t.Run("create_batch_null_and_non_null_timestamps_and_on_conflict", func(t *testing.T) {
		preID := ids.New(ids.AgentVersion)
		prePkg := pkgJSON("@anthropic-ai/claude-code", "10.0.0")
		preRow, err := db.Queries().CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID:                  preID,
			AgentID:             claudeAgent.ID,
			Version:             "10.0.0",
			CompatibleRuntime:   "v1.0.0",
			Packages:            []byte(prePkg),
			UpstreamPublishedAt: pgtype.Timestamptz{Time: pubOlder, Valid: true},
		})
		require.NoError(t, err)

		id1 := ids.New(ids.AgentVersion)
		id2 := ids.New(ids.AgentVersion)
		id3 := ids.New(ids.AgentVersion)
		idDup := ids.New(ids.AgentVersion)
		created, err := db.Queries().CreateAgentVersionsBatchIfNotExists(ctx, sqlc.CreateAgentVersionsBatchIfNotExistsParams{
			Ids:      []string{id1, idDup, id2, id3},
			AgentID:  claudeAgent.ID,
			Versions: []string{"10.1.0", "10.0.0", "10.2.0", "10.3.0"},
			Packages: []string{
				pkgJSON("@anthropic-ai/claude-code", "10.1.0"),
				pkgJSON("@anthropic-ai/claude-code", "10.0.0"),
				pkgJSON("@anthropic-ai/claude-code", "10.2.0"),
				pkgJSON("@anthropic-ai/claude-code", "10.3.0"),
			},
			UpstreamPublishedAts: []pgtype.Timestamptz{
				{Time: pubPast, Valid: true},
				{Time: now, Valid: true},
				{Valid: false},
				{Time: pubOlder, Valid: true},
			},
		})
		require.NoError(t, err)
		require.Len(t, created, 3)

		byVersion := make(map[string]sqlc.AgentVersion, len(created))
		for _, row := range created {
			byVersion[row.Version] = row
		}
		require.Contains(t, byVersion, "10.1.0")
		require.Contains(t, byVersion, "10.2.0")
		require.Contains(t, byVersion, "10.3.0")

		row1 := byVersion["10.1.0"]
		assert.Equal(t, id1, row1.ID)
		assert.True(t, row1.UpstreamPublishedAt.Valid)
		assert.True(t, row1.UpstreamPublishedAt.Time.Equal(pubPast))

		row2 := byVersion["10.2.0"]
		assert.Equal(t, id2, row2.ID)
		assert.False(t, row2.UpstreamPublishedAt.Valid)

		row3 := byVersion["10.3.0"]
		assert.Equal(t, id3, row3.ID)
		assert.True(t, row3.UpstreamPublishedAt.Valid)
		assert.True(t, row3.UpstreamPublishedAt.Time.Equal(pubOlder))

		var gotPkg domain.AgentPackages
		require.NoError(t, json.Unmarshal(row2.Packages, &gotPkg))
		assert.Equal(t, "@anthropic-ai/claude-code@10.2.0", gotPkg.NPM)
		assert.Equal(t, integrity, gotPkg.Integrity)

		stillPre, err := db.Queries().GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: claudeAgent.ID, Version: "10.0.0"})
		require.NoError(t, err)
		assert.Equal(t, preRow.ID, stillPre.ID)
		assert.Equal(t, "v1.0.0", stillPre.CompatibleRuntime)
		assert.True(t, stillPre.UpstreamPublishedAt.Time.Equal(pubOlder))
	})

	t.Run("publish_batch_preserves_released_at_blocked_reason_and_agent_scope", func(t *testing.T) {
		vNullRelease, err := db.Queries().CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID:       ids.New(ids.AgentVersion),
			AgentID:  claudeAgent.ID,
			Version:  "11.1.0",
			Packages: []byte(pkgJSON("@anthropic-ai/claude-code", "11.1.0")),
		})
		require.NoError(t, err)

		vExistingRelease, err := db.Queries().CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID:       ids.New(ids.AgentVersion),
			AgentID:  claudeAgent.ID,
			Version:  "11.2.0",
			Packages: []byte(pkgJSON("@anthropic-ai/claude-code", "11.2.0")),
		})
		require.NoError(t, err)
		_, err = db.Queries().UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{
			ID:            vExistingRelease.ID,
			Status:        domain.AgentVersionVerified,
			Channel:       pgtype.Text{String: "beta", Valid: true},
			BlockedReason: "preserve-this-reason",
			ReleasedAt:    pgtype.Timestamptz{Time: pubOlder, Valid: true},
		})
		require.NoError(t, err)

		otherAgentVer, err := db.Queries().CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID:       ids.New(ids.AgentVersion),
			AgentID:  codexAgent.ID,
			Version:  "11.9.0",
			Packages: []byte(pkgJSON("@openai/codex", "11.9.0")),
		})
		require.NoError(t, err)

		updated, err := db.Queries().PublishAgentVersionsBatch(ctx, sqlc.PublishAgentVersionsBatchParams{
			Status:     domain.AgentVersionPublished,
			Channel:    pgtype.Text{String: "stable", Valid: true},
			ReleasedAt: pgtype.Timestamptz{Time: now, Valid: true},
			AgentID:    claudeAgent.ID,
			Ids:        []string{vNullRelease.ID, vExistingRelease.ID, otherAgentVer.ID},
		})
		require.NoError(t, err)
		require.Len(t, updated, 2)

		byID := map[string]sqlc.AgentVersion{}
		for _, row := range updated {
			byID[row.ID] = row
		}
		gotNull := byID[vNullRelease.ID]
		assert.Equal(t, domain.AgentVersionPublished, gotNull.Status)
		assert.Equal(t, "stable", gotNull.Channel.String)
		assert.True(t, gotNull.ReleasedAt.Valid)
		assert.True(t, gotNull.ReleasedAt.Time.Equal(now))
		assert.Equal(t, "", gotNull.BlockedReason)

		gotExisting := byID[vExistingRelease.ID]
		assert.Equal(t, domain.AgentVersionPublished, gotExisting.Status)
		assert.Equal(t, "stable", gotExisting.Channel.String)
		assert.Equal(t, "preserve-this-reason", gotExisting.BlockedReason)
		assert.True(t, gotExisting.ReleasedAt.Valid)
		assert.True(t, gotExisting.ReleasedAt.Time.Equal(pubOlder))

		gotOther, err := db.Queries().GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: codexAgent.ID, Version: "11.9.0"})
		require.NoError(t, err)
		assert.Equal(t, domain.AgentVersionDiscovered, gotOther.Status)
	})

	t.Run("transactional_rollback_leaves_zero_versions_and_zero_audits", func(t *testing.T) {
		rollbackErr := errors.New("force rollback")
		verID := ids.New(ids.AgentVersion)
		err := db.WithScopeTx(ctx, store.Scope{}, func(q *sqlc.Queries, tx pgx.Tx) error {
			created, err := q.CreateAgentVersionsBatchIfNotExists(ctx, sqlc.CreateAgentVersionsBatchIfNotExistsParams{
				Ids:                  []string{verID},
				AgentID:              claudeAgent.ID,
				Versions:             []string{"12.0.0"},
				Packages:             []string{pkgJSON("@anthropic-ai/claude-code", "12.0.0")},
				UpstreamPublishedAts: []pgtype.Timestamptz{{Time: pubPast, Valid: true}},
			})
			if err != nil {
				return err
			}
			if _, err := q.PublishAgentVersionsBatch(ctx, sqlc.PublishAgentVersionsBatchParams{
				Status:     domain.AgentVersionPublished,
				Channel:    pgtype.Text{String: "beta", Valid: true},
				ReleasedAt: pgtype.Timestamptz{Time: now, Valid: true},
				AgentID:    claudeAgent.ID,
				Ids:        []string{created[0].ID},
			}); err != nil {
				return err
			}
			if err := store.Batch(ctx, tx, q,
				func(bq *sqlc.Queries) error {
					return rec.Record(adminCtx, bq, audit.Entry{
						Action:       "createAgentVersion",
						ResourceType: "agent_version",
						ResourceID:   verID,
						Params:       map[string]any{"version": "12.0.0"},
					})
				},
				func(bq *sqlc.Queries) error {
					return rec.Record(adminCtx, bq, audit.Entry{
						Action:       "publishAgentVersion",
						ResourceType: "agent_version",
						ResourceID:   verID,
						Params:       map[string]any{"version": "12.0.0"},
					})
				},
			); err != nil {
				return err
			}
			return rollbackErr
		})
		require.ErrorIs(t, err, rollbackErr)

		_, err = db.Queries().GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: claudeAgent.ID, Version: "12.0.0"})
		assert.ErrorIs(t, err, pgx.ErrNoRows)

		var auditCount int64
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE resource_id = $1`, verID).Scan(&auditCount)
		}))
		assert.Zero(t, auditCount)
	})

	t.Run("end_to_end_sync_multi_chunk_520_versions_and_rls_audit_parity", func(t *testing.T) {
		policyRaw, err := json.Marshal(domain.AgentVersionPolicy{
			Range:         ">=20.0.0 <30.0.0",
			AutoDiscover:  true,
			AutoPublish:   domain.AgentAutoPublishBeta,
			CooldownHours: 24,
		})
		require.NoError(t, err)
		_, err = db.Queries().UpdateAgentDefinition(ctx, sqlc.UpdateAgentDefinitionParams{
			ID:            codexAgent.ID,
			VersionPolicy: policyRaw,
		})
		require.NoError(t, err)

		const totalUnique = 520
		items := make([]agentartifact.DiscoveredNPMVersion, 0, totalUnique+4)
		for i := range totalUnique {
			ver := fmt.Sprintf("20.%d.%d", i/100, i%100)
			var pAt *time.Time
			if i%5 != 0 {
				tCopy := pubPast
				pAt = &tCopy
			}
			items = append(items, agentartifact.DiscoveredNPMVersion{
				Version:     ver,
				NPM:         "@openai/codex@" + ver,
				Integrity:   integrity,
				PublishedAt: pAt,
			})
		}
		items = append(items, items[0], items[1])
		items = append(items, agentartifact.DiscoveredNPMVersion{
			Version:     "20.99.99",
			NPM:         "@openai/codex@20.99.99",
			Integrity:   "bad-integrity",
			PublishedAt: &pubPast,
		})

		disc := &agentSyncStaticNPMDiscoverer{items: items}
		syncer := NewAgentVersionSyncer(db, rec, clk, disc, discardLogger)
		res, err := syncer.SyncAgent(adminCtx, "codex", true)
		require.NoError(t, err)
		assert.Len(t, res.Discovered, totalUnique)
		assert.Equal(t, 3, res.SkippedCount)

		wantPublishedCount := 0
		for i := range totalUnique {
			if i%5 != 0 {
				wantPublishedCount++
			}
		}
		assert.Len(t, res.Published, wantPublishedCount)

		for i := range totalUnique {
			assert.Equal(t, items[i].Version, res.Discovered[i])
		}

		var createAudits, publishAudits, syncAudits int64
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				SELECT
					count(*) FILTER (WHERE action = 'createAgentVersion' AND params_digest->>'agent' = 'codex'),
					count(*) FILTER (WHERE action = 'publishAgentVersion' AND params_digest->>'agent' = 'codex'),
					count(*) FILTER (WHERE action = 'syncAgentUpstreamVersions' AND resource_id = $1)
				FROM audit_logs`, codexAgent.ID).Scan(&createAudits, &publishAudits, &syncAudits)
		}))
		assert.Equal(t, int64(totalUnique), createAudits)
		assert.Equal(t, int64(wantPublishedCount), publishAudits)
		assert.Equal(t, int64(1), syncAudits)
	})
}

func BenchmarkAgentVersionSyncPG18(b *testing.B) {
	ctx := b.Context()
	url := sharedPGPool.FreshMigratedDB(b)
	db, err := store.Open(ctx, url, 10, "opengent_app")
	if err != nil {
		b.Fatalf("open store: %v", err)
	}
	b.Cleanup(db.Close)

	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	pubPast := now.Add(-48 * time.Hour)
	clk := clocktest.New(now)
	rec := audit.NewRecorder(clk)
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

	adminID := ids.New(ids.User)
	if err := db.WithTx(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateUser(ctx, sqlc.CreateUserParams{
			ID: adminID, Email: "bench-pg18-admin@example.com", Name: "Bench Admin", IsSuperAdmin: true,
		})
		return err
	}); err != nil {
		b.Fatalf("create admin: %v", err)
	}
	adminCtx := auth.WithIdentity(ctx, auth.Identity{UserID: adminID, IsSuperAdmin: true})

	claudeAgent, err := db.Queries().GetAgentDefinition(ctx, "claude-code")
	if err != nil {
		b.Fatalf("get claude-code: %v", err)
	}
	policyRaw, err := json.Marshal(domain.AgentVersionPolicy{
		Range:         ">=1.0.0 <99.0.0",
		AutoDiscover:  true,
		AutoPublish:   domain.AgentAutoPublishBeta,
		CooldownHours: 24,
	})
	if err != nil {
		b.Fatalf("marshal policy: %v", err)
	}
	claudeAgent, err = db.Queries().UpdateAgentDefinition(ctx, sqlc.UpdateAgentDefinitionParams{
		ID:            claudeAgent.ID,
		VersionPolicy: policyRaw,
	})
	if err != nil {
		b.Fatalf("update policy: %v", err)
	}

	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	makeClaudeItems := func(n int) []agentartifact.DiscoveredNPMVersion {
		out := make([]agentartifact.DiscoveredNPMVersion, n)
		for i := range n {
			ver := fmt.Sprintf("1.%d.%d", i/100+1, i%100)
			out[i] = agentartifact.DiscoveredNPMVersion{
				Version:     ver,
				NPM:         "@anthropic-ai/claude-code@" + ver,
				Integrity:   integrity,
				PublishedAt: &pubPast,
			}
		}
		return out
	}

	resetTables := func() {
		if _, err := db.Pool().Exec(ctx, `DELETE FROM agent_versions WHERE agent_id = $1`, claudeAgent.ID); err != nil {
			b.Fatalf("delete agent_versions: %v", err)
		}
	}

	runLegacy := func(items []agentartifact.DiscoveredNPMVersion) error {
		return db.WithTx(ctx, func(q *sqlc.Queries) error {
			discovered := make([]string, 0, len(items))
			for _, item := range items {
				normPkgs, err := domain.NormalizeAgentPackagesForDefinition(claudeAgent.Kind, "@anthropic-ai/claude-code", false, item.Version, domain.AgentPackages{
					NPM:       item.NPM,
					Integrity: item.Integrity,
				})
				if err != nil {
					continue
				}
				rawPkgs, err := json.Marshal(normPkgs)
				if err != nil {
					return err
				}
				created, err := q.CreateAgentVersionIfNotExists(ctx, sqlc.CreateAgentVersionIfNotExistsParams{
					ID:                  ids.New(ids.AgentVersion),
					AgentID:             claudeAgent.ID,
					Version:             item.Version,
					CompatibleRuntime:   "",
					Packages:            rawPkgs,
					UpstreamPublishedAt: pgtype.Timestamptz{Time: *item.PublishedAt, Valid: true},
				})
				if err != nil {
					return err
				}
				discovered = append(discovered, created.Version)
				if err := rec.Record(adminCtx, q, audit.Entry{
					Action:       "createAgentVersion",
					ResourceType: "agent_version",
					ResourceID:   created.ID,
					Params: map[string]any{
						"agent":         claudeAgent.Key,
						"version":       created.Version,
						"auto_discover": true,
						"npm":           normPkgs.NPM,
					},
				}); err != nil {
					return err
				}
			}
			allRows, err := q.ListAgentVersions(ctx, claudeAgent.ID)
			if err != nil {
				return err
			}
			published := make([]string, 0, len(allRows))
			for _, v := range allRows {
				updated, err := q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{
					ID:            v.ID,
					Status:        domain.AgentVersionPublished,
					Channel:       pgtype.Text{String: domain.AgentAutoPublishBeta, Valid: true},
					BlockedReason: v.BlockedReason,
					ReleasedAt:    pgtype.Timestamptz{Time: now, Valid: true},
				})
				if err != nil {
					return err
				}
				published = append(published, updated.Version)
				if err := rec.Record(adminCtx, q, audit.Entry{
					Action:       "publishAgentVersion",
					ResourceType: "agent_version",
					ResourceID:   updated.ID,
					Params: map[string]any{
						"agent":          claudeAgent.Key,
						"version":        updated.Version,
						"from":           v.Status,
						"to":             updated.Status,
						"channel":        domain.AgentAutoPublishBeta,
						"auto_publish":   true,
						"cooldown_hours": 24,
					},
				}); err != nil {
					return err
				}
			}
			return rec.Record(adminCtx, q, audit.Entry{
				Action:       "syncAgentUpstreamVersions",
				ResourceType: "agent",
				ResourceID:   claudeAgent.ID,
				Params: map[string]any{
					"agent":           claudeAgent.Key,
					"upstream_source": "npm:@anthropic-ai/claude-code",
					"discovered":      discovered,
					"published":       published,
					"skipped_count":   0,
					"npm_package":     "@anthropic-ai/claude-code",
				},
			})
		})
	}

	for _, n := range []int{20, 100} {
		items := makeClaudeItems(n)

		b.Run(fmt.Sprintf("legacy_n%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				b.StopTimer()
				resetTables()
				b.StartTimer()
				if err := runLegacy(items); err != nil {
					b.Fatalf("legacy sync: %v", err)
				}
			}
		})

		b.Run(fmt.Sprintf("batched_n%d", n), func(b *testing.B) {
			disc := &agentSyncStaticNPMDiscoverer{items: items}
			syncer := NewAgentVersionSyncer(db, rec, clk, disc, discardLogger)
			b.ReportAllocs()
			for range b.N {
				b.StopTimer()
				resetTables()
				b.StartTimer()
				res, err := syncer.SyncAgent(adminCtx, claudeAgent.Key, true)
				if err != nil {
					b.Fatalf("batched sync: %v", err)
				}
				if len(res.Discovered) != n || len(res.Published) != n {
					b.Fatalf("unexpected counts: discovered=%d published=%d want=%d", len(res.Discovered), len(res.Published), n)
				}
			}
		})
	}
}
