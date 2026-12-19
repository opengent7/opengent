package service

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const agentVersionSyncActor = "agent-version-sync"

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
	err = s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		for _, item := range discoveredItems {
			spec, err := ACPSpecOf(a)
			if err != nil {
				return err
			}
			normPkgs, err := domain.NormalizeAgentPackagesForDefinition(a.Kind, npmPkg, binaryOnly, item.version, item.packages)
			if err != nil {
				if spec != nil && a.Kind == domain.AgentKindACP {
					s.logger.WarnContext(ctx, "skip upstream version with invalid packages", "agent", a.Key, "version", item.version, "error", err)
				}
				res.SkippedCount++
				continue
			}
			rawPkgs, err := json.Marshal(normPkgs)
			if err != nil {
				return err
			}
			var upTS pgtype.Timestamptz
			if item.publishedAt != nil {
				upTS = ts(*item.publishedAt)
			}
			created, err := q.CreateAgentVersionIfNotExists(ctx, sqlc.CreateAgentVersionIfNotExistsParams{
				ID:                  ids.New(ids.AgentVersion),
				AgentID:             a.ID,
				Version:             item.version,
				CompatibleRuntime:   "",
				Packages:            rawPkgs,
				UpstreamPublishedAt: upTS,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				res.SkippedCount++
				continue
			}
			if err != nil {
				return err
			}
			res.Discovered = append(res.Discovered, created.Version)
			auditParams := map[string]any{
				"agent":         a.Key,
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
			if err := s.audit.Record(ctx, q, entry); err != nil {
				return err
			}
		}

		if policy.AutoPublish == domain.AgentAutoPublishBeta || policy.AutoPublish == domain.AgentAutoPublishStable {
			allRows, err := q.ListAgentVersions(ctx, a.ID)
			if err != nil {
				return err
			}
			cooldown := time.Duration(policy.CooldownHours) * time.Hour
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
				updated, err := q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{
					ID:            v.ID,
					Status:        domain.AgentVersionPublished,
					Channel:       text(policy.AutoPublish),
					BlockedReason: v.BlockedReason,
					ReleasedAt:    ts(now),
				})
				if err != nil {
					return err
				}
				res.Published = append(res.Published, updated.Version)
				entry := audit.Entry{
					Action:       "publishAgentVersion",
					ResourceType: "agent_version",
					ResourceID:   updated.ID,
					Params: map[string]any{
						"agent":          a.Key,
						"version":        updated.Version,
						"from":           v.Status,
						"to":             updated.Status,
						"channel":        policy.AutoPublish,
						"auto_publish":   true,
						"cooldown_hours": policy.CooldownHours,
					},
				}
				if !manual {
					entry.ActorType, entry.ActorID = audit.ActorSystem, agentVersionSyncActor
				}
				if err := s.audit.Record(ctx, q, entry); err != nil {
					return err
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
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "syncAgentUpstreamVersions",
				ResourceType: "agent",
				ResourceID:   a.ID,
				Params:       params,
			})
		}
		return nil
	})
	if err != nil {
		return AgentUpstreamSyncResult{}, err
	}
	return res, nil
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
