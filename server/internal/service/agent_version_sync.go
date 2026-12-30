package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	agentVersionSyncActor          = "agent-version-sync"
	agentVersionSyncBatchChunkSize = 500
)

type UpstreamVersionDiscoverer interface {
	DiscoverVersions(ctx context.Context, pkg, platformRange string, existing map[string]bool, needTimes bool) ([]agentartifact.DiscoveredNPMVersion, int, error)
}

type BinaryManifestDiscoverer interface {
	DiscoverManifestVersions(ctx context.Context, manifestKey, platformRange string, existing map[string]bool) ([]agentartifact.DiscoveredBinaryVersion, int, error)
}

type AgentUpstreamSyncResult struct {
	AgentKey       string
	NPMPackage     string
	UpstreamSource string
	Discovered     []string
	Published      []string
	SkippedCount   int
	CheckedAt      time.Time
}

type AgentVersionSyncer struct {
	store              Store
	audit              *audit.Recorder
	clock              clock.Clock
	discoverer         UpstreamVersionDiscoverer
	manifestDiscoverer BinaryManifestDiscoverer
	logger             *slog.Logger
}

func NewAgentVersionSyncer(s Store, rec *audit.Recorder, c clock.Clock, discoverer UpstreamVersionDiscoverer, logger *slog.Logger) *AgentVersionSyncer {
	if logger == nil {
		logger = slog.Default()
	}
	return &AgentVersionSyncer{
		store:      s,
		audit:      rec,
		clock:      c,
		discoverer: discoverer,
		logger:     logger,
	}
}

func (s *AgentVersionSyncer) SetManifestDiscoverer(d BinaryManifestDiscoverer) {
	s.manifestDiscoverer = d
}

func (s *CatalogService) SetUpstreamSyncer(syncer *AgentVersionSyncer) {
	s.upstreamSyncer = syncer
}

func (s *CatalogService) SyncAgentUpstreamVersions(ctx context.Context, ref string) (AgentUpstreamSyncResult, error) {
	if err := requireCatalogAdmin(ctx); err != nil {
		return AgentUpstreamSyncResult{}, err
	}
	if s.upstreamSyncer == nil {
		return AgentUpstreamSyncResult{}, errs.New(errs.CodeUnavailable, "upstream agent version sync is not configured")
	}
	return s.upstreamSyncer.SyncAgent(ctx, ref, true)
}

func (s *AgentVersionSyncer) SweepAgentVersions(ctx context.Context) error {
	if s == nil || (s.discoverer == nil && s.manifestDiscoverer == nil) {
		return nil
	}
	agents, err := s.store.Queries().ListAgentDefinitions(ctx)
	if err != nil {
		return fmt.Errorf("list agents for upstream sync: %w", err)
	}
	for _, a := range agents {
		policy, err := domain.ParseAgentVersionPolicy(a.VersionPolicy)
		if err != nil {
			s.logger.WarnContext(ctx, "skip agent upstream sync due to invalid version_policy", "agent", a.Key, "error", err)
			continue
		}
		if !policy.AutoDiscover {
			continue
		}
		if !agentSupportsUpstreamSync(a) {
			continue
		}
		res, err := s.syncAgentDefinition(ctx, a, policy, false)
		if err != nil {
			s.logger.WarnContext(ctx, "upstream agent version sync failed", "agent", a.Key, "error", err)
			continue
		}
		if len(res.Discovered) > 0 || len(res.Published) > 0 {
			s.logger.InfoContext(ctx, "upstream agent version sync finished",
				"agent", a.Key, "discovered", res.Discovered, "published", res.Published)
		}
	}
	return nil
}

func (s *AgentVersionSyncer) SyncAgent(ctx context.Context, ref string, manual bool) (AgentUpstreamSyncResult, error) {
	if s == nil || (s.discoverer == nil && s.manifestDiscoverer == nil) {
		return AgentUpstreamSyncResult{}, errs.New(errs.CodeUnavailable, "upstream agent version sync is not configured")
	}
	a, err := agentByRef(ctx, s.store.Queries(), ref)
	if err != nil {
		return AgentUpstreamSyncResult{}, err
	}
	policy, err := domain.ParseAgentVersionPolicy(a.VersionPolicy)
	if err != nil {
		return AgentUpstreamSyncResult{}, err
	}
	return s.syncAgentDefinition(ctx, a, policy, manual)
}

type discoveredUpstreamVersion struct {
	version     string
	packages    domain.AgentPackages
	publishedAt *time.Time
}

func (s *AgentVersionSyncer) syncAgentDefinition(ctx context.Context, a sqlc.AgentDefinition, policy domain.AgentVersionPolicy, manual bool) (AgentUpstreamSyncResult, error) {
	now := s.clock.Now().UTC()
	npmPkg := agentNPMPackageOf(a)
	manifestKey := ""
	if npmPkg == "" {
		manifestKey = agentUpstreamManifestOf(a)
	}
	if npmPkg == "" && manifestKey == "" {
		return AgentUpstreamSyncResult{}, errs.New(errs.CodeInvalidState, "this agent does not have a supported upstream source; register versions manually")
	}

	existingRows, err := s.store.Queries().ListAgentVersions(ctx, a.ID)
	if err != nil {
		return AgentUpstreamSyncResult{}, fmt.Errorf("list existing versions of %s: %w", a.Key, err)
	}
	existing := make(map[string]bool, len(existingRows))
	for _, r := range existingRows {
		existing[r.Version] = true
	}

	var (
		discoveredItems []discoveredUpstreamVersion
		skipped         int
		upstreamSource  string
	)
	if npmPkg != "" {
		if s.discoverer == nil {
			return AgentUpstreamSyncResult{}, errs.New(errs.CodeUnavailable, "upstream npm version sync is not configured")
		}
		upstreamSource = "npm:" + npmPkg
		needTimes := policy.AutoPublish != domain.AgentAutoPublishOff || manual
		npmItems, npmSkipped, err := s.discoverer.DiscoverVersions(ctx, npmPkg, policy.Range, existing, needTimes)
		if err != nil {
			return AgentUpstreamSyncResult{}, errs.Wrap(errs.CodeUnavailable, "failed to query upstream npm registry", err)
		}
		skipped = npmSkipped
		discoveredItems = make([]discoveredUpstreamVersion, 0, len(npmItems))
		for _, item := range npmItems {
			pkgs := domain.AgentPackages{
				NPM:       item.NPM,
				Integrity: item.Integrity,
			}
			if len(item.PlatformPackages) > 0 {
				pkgs.PlatformPackages = make(map[string][]domain.PlatformNPMPackage, len(item.PlatformPackages))
				for platform, list := range item.PlatformPackages {
					for _, pp := range list {
						pkgs.PlatformPackages[platform] = append(pkgs.PlatformPackages[platform], domain.PlatformNPMPackage{
							NPM:       pp.NPM,
							Integrity: pp.Integrity,
						})
					}
				}
			}
			discoveredItems = append(discoveredItems, discoveredUpstreamVersion{
				version:     item.Version,
				packages:    pkgs,
				publishedAt: item.PublishedAt,
			})
		}
	} else {
		if s.manifestDiscoverer == nil {
			return AgentUpstreamSyncResult{}, errs.New(errs.CodeUnavailable, "upstream binary manifest sync is not configured")
		}
		upstreamSource = "manifest:" + manifestKey
		binItems, binSkipped, err := s.manifestDiscoverer.DiscoverManifestVersions(ctx, manifestKey, policy.Range, existing)
		if err != nil {
			return AgentUpstreamSyncResult{}, errs.Wrap(errs.CodeUnavailable, "failed to query upstream release manifest", err)
		}
		skipped = binSkipped
		discoveredItems = make([]discoveredUpstreamVersion, 0, len(binItems))
		for _, item := range binItems {
			pkgs := domain.AgentPackages{
				Binary: make(map[string]domain.BinaryPackage, len(item.Binary)),
			}
			for platform, b := range item.Binary {
				pkgs.Binary[platform] = domain.BinaryPackage{
					URL:     b.URL,
					SHA256:  b.SHA256,
					SHA512:  b.SHA512,
					Command: b.Command,
				}
			}
			discoveredItems = append(discoveredItems, discoveredUpstreamVersion{
				version:     item.Version,
				packages:    pkgs,
				publishedAt: item.PublishedAt,
			})
		}
	}

	res := AgentUpstreamSyncResult{
		AgentKey:       a.Key,
		NPMPackage:     npmPkg,
		UpstreamSource: upstreamSource,
		Discovered:     []string{},
		Published:      []string{},
		SkippedCount:   skipped,
		CheckedAt:      now,
	}

	binaryOnly := a.Kind == domain.AgentKindBuiltin && npmPkg == ""
	var candidates []preparedUpstreamAgentVersion
	if len(discoveredItems) > 0 {
		spec, err := ACPSpecOf(a)
		if err != nil {
			return AgentUpstreamSyncResult{}, err
		}
		candidates = make([]preparedUpstreamAgentVersion, 0, len(discoveredItems))
		var seenVersions map[string]struct{}
		if len(discoveredItems) > 1 {
			seenVersions = make(map[string]struct{}, len(discoveredItems))
		}
		for _, item := range discoveredItems {
			normPkgs, err := domain.NormalizeAgentPackagesForDefinition(a.Kind, npmPkg, binaryOnly, item.version, item.packages)
			if err != nil {
				if spec != nil && a.Kind == domain.AgentKindACP {
					s.logger.WarnContext(ctx, "skip upstream version with invalid packages", "agent", a.Key, "version", item.version, "error", err)
				}
				res.SkippedCount++
				continue
			}
			if seenVersions != nil {
				if _, dup := seenVersions[item.version]; dup {
					res.SkippedCount++
					continue
				}
			}
			rawPkgs, err := json.Marshal(normPkgs)
			if err != nil {
				return AgentUpstreamSyncResult{}, err
			}
			if seenVersions != nil {
				seenVersions[item.version] = struct{}{}
			}
			var upTS pgtype.Timestamptz
			if item.publishedAt != nil {
				upTS = ts(*item.publishedAt)
			}
			candidates = append(candidates, preparedUpstreamAgentVersion{
				id:          ids.New(ids.AgentVersion),
				version:     item.version,
				normPkgs:    normPkgs,
				rawPkgs:     string(rawPkgs),
				publishedAt: upTS,
			})
		}
	}

	autoPublish := policy.AutoPublish == domain.AgentAutoPublishBeta || policy.AutoPublish == domain.AgentAutoPublishStable
	if len(candidates) == 0 && !autoPublish && !manual {
		return res, nil
	}

	err = s.store.WithScopeTx(ctx, store.Scope{}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var pendingAudits []audit.Entry

		if len(candidates) > 0 {
			chunkCap := min(len(candidates), agentVersionSyncBatchChunkSize)
			idsArg := make([]string, 0, chunkCap)
			versionsArg := make([]string, 0, chunkCap)
			packagesArg := make([]string, 0, chunkCap)
			publishedAtsArg := make([]pgtype.Timestamptz, 0, chunkCap)

			for start := 0; start < len(candidates); start += agentVersionSyncBatchChunkSize {
				end := min(start+agentVersionSyncBatchChunkSize, len(candidates))
				chunk := candidates[start:end]

				idsArg = idsArg[:0]
				versionsArg = versionsArg[:0]
				packagesArg = packagesArg[:0]
				publishedAtsArg = publishedAtsArg[:0]
				for _, c := range chunk {
					idsArg = append(idsArg, c.id)
					versionsArg = append(versionsArg, c.version)
					packagesArg = append(packagesArg, c.rawPkgs)
					publishedAtsArg = append(publishedAtsArg, c.publishedAt)
				}

				createdRows, err := q.CreateAgentVersionsBatchIfNotExists(ctx, sqlc.CreateAgentVersionsBatchIfNotExistsParams{
					Ids:                  idsArg,
					AgentID:              a.ID,
					Versions:             versionsArg,
					Packages:             packagesArg,
					UpstreamPublishedAts: publishedAtsArg,
				})
				if err != nil {
					return err
				}
				if len(createdRows) == 0 {
					res.SkippedCount += len(chunk)
					continue
				}

				if len(chunk) == 1 && len(createdRows) == 1 && createdRows[0].Version == chunk[0].version {
					created := createdRows[0]
					res.Discovered = append(res.Discovered, created.Version)
					pendingAudits = append(pendingAudits, buildCreateAgentVersionAudit(a.Key, manifestKey, created, chunk[0].normPkgs, manual))
					continue
				}

				createdByVersion := make(map[string]sqlc.AgentVersion, len(createdRows))
				for _, row := range createdRows {
					createdByVersion[row.Version] = row
				}
				for _, c := range chunk {
					created, ok := createdByVersion[c.version]
					if !ok {
						res.SkippedCount++
						continue
					}
					res.Discovered = append(res.Discovered, created.Version)
					pendingAudits = append(pendingAudits, buildCreateAgentVersionAudit(a.Key, manifestKey, created, c.normPkgs, manual))
				}
			}
		}

		if autoPublish {
			allRows, err := q.ListAgentVersions(ctx, a.ID)
			if err != nil {
				return err
			}
			cooldown := time.Duration(policy.CooldownHours) * time.Hour
			eligible := make([]sqlc.AgentVersion, 0, len(allRows))
			for _, v := range allRows {
				if v.Status != domain.AgentVersionDiscovered && v.Status != domain.AgentVersionVerified {
					continue
				}
				if !domain.UpstreamVersionEligibleForRange(v.Version, policy.Range) {
					continue
				}
				refTime := v.CreatedAt.Time.UTC()
				if v.UpstreamPublishedAt.Valid {
					refTime = v.UpstreamPublishedAt.Time.UTC()
				}
				if now.Sub(refTime) < cooldown {
					continue
				}
				pkgs, err := PackagesOf(v)
				if err != nil || pkgs.Empty() {
					continue
				}
				eligible = append(eligible, v)
			}

			if len(eligible) > 0 {
				publishIDs := make([]string, 0, min(len(eligible), agentVersionSyncBatchChunkSize))
				channelArg := text(policy.AutoPublish)
				releasedAtArg := ts(now)

				for start := 0; start < len(eligible); start += agentVersionSyncBatchChunkSize {
					end := min(start+agentVersionSyncBatchChunkSize, len(eligible))
					chunk := eligible[start:end]

					publishIDs = publishIDs[:0]
					for _, v := range chunk {
						publishIDs = append(publishIDs, v.ID)
					}

					updatedRows, err := q.PublishAgentVersionsBatch(ctx, sqlc.PublishAgentVersionsBatchParams{
						Status:     domain.AgentVersionPublished,
						Channel:    channelArg,
						ReleasedAt: releasedAtArg,
						AgentID:    a.ID,
						Ids:        publishIDs,
					})
					if err != nil {
						return err
					}

					if len(chunk) == 1 && len(updatedRows) == 1 && updatedRows[0].ID == chunk[0].ID {
						updated := updatedRows[0]
						res.Published = append(res.Published, updated.Version)
						pendingAudits = append(pendingAudits, buildPublishAgentVersionAudit(
							a.Key, chunk[0].Status, updated, policy.AutoPublish, policy.CooldownHours, manual,
						))
						continue
					}

					updatedByID := make(map[string]sqlc.AgentVersion, len(updatedRows))
					for _, row := range updatedRows {
						updatedByID[row.ID] = row
					}
					for _, v := range chunk {
						updated, ok := updatedByID[v.ID]
						if !ok {
							return pgx.ErrNoRows
						}
						res.Published = append(res.Published, updated.Version)
						pendingAudits = append(pendingAudits, buildPublishAgentVersionAudit(
							a.Key, v.Status, updated, policy.AutoPublish, policy.CooldownHours, manual,
						))
					}
				}
			}
		}

		if manual {
			params := map[string]any{
				"agent":           a.Key,
				"upstream_source": upstreamSource,
				"discovered":      res.Discovered,
				"published":       res.Published,
				"skipped_count":   res.SkippedCount,
			}
			if npmPkg != "" {
				params["npm_package"] = npmPkg
			}
			if manifestKey != "" {
				params["manifest"] = manifestKey
			}
			pendingAudits = append(pendingAudits, audit.Entry{
				Action:       "syncAgentUpstreamVersions",
				ResourceType: "agent",
				ResourceID:   a.ID,
				Params:       params,
			})
		}

		return s.recordAuditBatch(ctx, tx, q, pendingAudits)
	})
	if err != nil {
		return AgentUpstreamSyncResult{}, err
	}
	return res, nil
}

type preparedUpstreamAgentVersion struct {
	id          string
	version     string
	normPkgs    domain.AgentPackages
	rawPkgs     string
	publishedAt pgtype.Timestamptz
}

func buildCreateAgentVersionAudit(agentKey, manifestKey string, created sqlc.AgentVersion, normPkgs domain.AgentPackages, manual bool) audit.Entry {
	auditParams := map[string]any{
		"agent":         agentKey,
		"version":       created.Version,
		"auto_discover": true,
	}
	if normPkgs.NPM != "" {
		auditParams["npm"] = normPkgs.NPM
	}
	if len(normPkgs.Binary) > 0 {
		platforms := make([]string, 0, len(normPkgs.Binary))
		for p := range normPkgs.Binary {
			platforms = append(platforms, p)
		}
		slices.Sort(platforms)
		auditParams["binary_platforms"] = platforms
		if manifestKey != "" {
			auditParams["manifest"] = manifestKey
		}
	}
	entry := audit.Entry{
		Action:       "createAgentVersion",
		ResourceType: "agent_version",
		ResourceID:   created.ID,
		Params:       auditParams,
	}
	if !manual {
		entry.ActorType, entry.ActorID = audit.ActorSystem, agentVersionSyncActor
	}
	return entry
}

func buildPublishAgentVersionAudit(agentKey, prevStatus string, updated sqlc.AgentVersion, channel string, cooldownHours int, manual bool) audit.Entry {
	entry := audit.Entry{
		Action:       "publishAgentVersion",
		ResourceType: "agent_version",
		ResourceID:   updated.ID,
		Params: map[string]any{
			"agent":          agentKey,
			"version":        updated.Version,
			"from":           prevStatus,
			"to":             updated.Status,
			"channel":        channel,
			"auto_publish":   true,
			"cooldown_hours": cooldownHours,
		},
	}
	if !manual {
		entry.ActorType, entry.ActorID = audit.ActorSystem, agentVersionSyncActor
	}
	return entry
}

type auditReplayWriter struct {
	q *sqlc.Queries
}

func (w auditReplayWriter) InsertAuditLog(ctx context.Context, arg sqlc.InsertAuditLogParams) error {
	return w.q.InsertAuditLog(ctx, arg)
}

func (s *AgentVersionSyncer) recordAuditBatch(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, entries []audit.Entry) error {
	if len(entries) == 0 {
		return nil
	}
	if tx == nil || len(entries) == 1 {
		for _, entry := range entries {
			if err := s.audit.Record(ctx, q, entry); err != nil {
				return err
			}
		}
		return nil
	}
	for start := 0; start < len(entries); start += agentVersionSyncBatchChunkSize {
		end := min(start+agentVersionSyncBatchChunkSize, len(entries))
		chunk := entries[start:end]
		if len(chunk) == 1 {
			if err := s.audit.Record(ctx, q, chunk[0]); err != nil {
				return err
			}
			continue
		}
		steps := make([]func(bq *sqlc.Queries) error, len(chunk))
		for i, entry := range chunk {
			captured := false
			steps[i] = func(bq *sqlc.Queries) error {
				if !captured {
					captured = true
					return s.audit.Record(ctx, bq, entry)
				}
				// external: store.Batch invokes each step twice (capture then replay) and replay ignores SQL args, so avoid re-marshaling params and regenerating ULIDs while preserving error wrapping and audit.Tracker marking.
				return s.audit.Record(ctx, auditReplayWriter{q: bq}, audit.Entry{
					ID:        "replay",
					TenantID:  "replay",
					ActorType: audit.ActorSystem,
					ActorID:   "replay",
					Action:    entry.Action,
					Result:    entry.Result,
				})
			}
		}
		if err := store.Batch(ctx, tx, q, steps...); err != nil {
			return err
		}
	}
	return nil
}

func agentNPMPackageOf(a sqlc.AgentDefinition) string {
	if a.Kind == domain.AgentKindACP {
		if spec, err := ACPSpecOf(a); err == nil && spec != nil && strings.TrimSpace(spec.NPMPackage) != "" {
			return strings.TrimSpace(spec.NPMPackage)
		}
	}
	if src, err := domain.ParseAgentSource(a.Source); err == nil && strings.TrimSpace(src.NPM) != "" {
		return strings.TrimSpace(src.NPM)
	}
	if spec, ok := domain.LookupCLIOverrideSpecByKey(a.Key); ok && spec.NPMPackage != "" {
		return spec.NPMPackage
	}
	return ""
}

func agentUpstreamManifestOf(a sqlc.AgentDefinition) string {
	if src, err := domain.ParseAgentSource(a.Source); err == nil && strings.TrimSpace(src.Manifest) != "" {
		return strings.TrimSpace(src.Manifest)
	}
	if spec, ok := domain.LookupCLIOverrideSpecByKey(a.Key); ok && spec.Manifest != "" {
		return spec.Manifest
	}
	return ""
}

func agentSupportsUpstreamSync(a sqlc.AgentDefinition) bool {
	return agentNPMPackageOf(a) != "" || agentUpstreamManifestOf(a) != ""
}
