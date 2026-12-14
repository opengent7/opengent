package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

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

// UpstreamVersionDiscoverer 抽象 npm registry 上游版本查询，便于单元测试替身注入。
type UpstreamVersionDiscoverer interface {
	DiscoverVersions(ctx context.Context, pkg, platformRange string, existing map[string]bool, needTimes bool) ([]agentartifact.DiscoveredNPMVersion, int, error)
}

type AgentUpstreamSyncResult struct {
	AgentKey     string
	NPMPackage   string
	Discovered   []string
	Published    []string
	SkippedCount int
	CheckedAt    time.Time
}

// AgentVersionSyncer 负责按 Agent 策略周期发现与冷却期自动发布上游 npm 版本（D-146 §6 / §7）。
type AgentVersionSyncer struct {
	store      Store
	audit      *audit.Recorder
	clock      clock.Clock
	discoverer UpstreamVersionDiscoverer
	logger     *slog.Logger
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

func (s *CatalogService) SetUpstreamSyncer(syncer *AgentVersionSyncer) {
	s.upstreamSyncer = syncer
}

// SyncAgentUpstreamVersions 由超级管理员手动触发指定 Agent 的上游同步（D-146）。
func (s *CatalogService) SyncAgentUpstreamVersions(ctx context.Context, ref string) (AgentUpstreamSyncResult, error) {
	if err := requireCatalogAdmin(ctx); err != nil {
		return AgentUpstreamSyncResult{}, err
	}
	if s.upstreamSyncer == nil {
		return AgentUpstreamSyncResult{}, errs.New(errs.CodeUnavailable, "upstream agent version sync is not configured")
	}
	return s.upstreamSyncer.SyncAgent(ctx, ref, true)
}

// SweepAgentVersions 由 River 周期任务调用（默认每 6 小时），仅处理开启了 auto_discover 的 npm 来源 Agent。
func (s *AgentVersionSyncer) SweepAgentVersions(ctx context.Context) error {
	if s == nil || s.discoverer == nil {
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
		if agentNPMPackageOf(a) == "" {
			continue
		}
		res, err := s.syncAgentDefinition(ctx, a, policy, false)
		if err != nil {
			// 查询失败仅告警，不影响其他 Agent 或实例（D-146 §6）。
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

// SyncAgent 执行单个 Agent 的上游发现与满足冷却期的自动发布。
func (s *AgentVersionSyncer) SyncAgent(ctx context.Context, ref string, manual bool) (AgentUpstreamSyncResult, error) {
	if s == nil || s.discoverer == nil {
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

func (s *AgentVersionSyncer) syncAgentDefinition(ctx context.Context, a sqlc.AgentDefinition, policy domain.AgentVersionPolicy, manual bool) (AgentUpstreamSyncResult, error) {
	now := s.clock.Now().UTC()
	npmPkg := agentNPMPackageOf(a)
	if npmPkg == "" {
		return AgentUpstreamSyncResult{}, errs.New(errs.CodeInvalidState, "this agent does not use an npm package source; register versions manually")
	}

	existingRows, err := s.store.Queries().ListAgentVersions(ctx, a.ID)
	if err != nil {
		return AgentUpstreamSyncResult{}, fmt.Errorf("list existing versions of %s: %w", a.Key, err)
	}
	// 所有已存在的版本（含已下线 deprecated 与已拉黑 blocked）均作为墓碑，永不重复登记或重发（D-146 §5）。
	existing := make(map[string]bool, len(existingRows))
	for _, r := range existingRows {
		existing[r.Version] = true
	}

	needTimes := policy.AutoPublish != domain.AgentAutoPublishOff || manual
	discoveredItems, skipped, err := s.discoverer.DiscoverVersions(ctx, npmPkg, policy.Range, existing, needTimes)
	if err != nil {
		return AgentUpstreamSyncResult{}, errs.Wrap(errs.CodeUnavailable, "failed to query upstream npm registry", err)
	}

	res := AgentUpstreamSyncResult{
		AgentKey:     a.Key,
		NPMPackage:   npmPkg,
		Discovered:   []string{},
		Published:    []string{},
		SkippedCount: skipped,
		CheckedAt:    now,
	}

	err = s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		// 1. 插入新发现版本（status=discovered）
		for _, item := range discoveredItems {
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
			spec, err := ACPSpecOf(a)
			if err != nil {
				return err
			}
			normPkgs, err := domain.NormalizeAgentPackagesForSource(a.Kind, npmPkg, item.Version, pkgs)
			if err != nil {
				if spec != nil && a.Kind == domain.AgentKindACP {
					s.logger.WarnContext(ctx, "skip upstream version with invalid packages", "agent", a.Key, "version", item.Version, "error", err)
					res.SkippedCount++
					continue
				}
				res.SkippedCount++
				continue
			}
			rawPkgs, err := json.Marshal(normPkgs)
			if err != nil {
				return err
			}
			var upTS pgtype.Timestamptz
			if item.PublishedAt != nil {
				upTS = ts(*item.PublishedAt)
			}
			created, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
				ID:                  ids.New(ids.AgentVersion),
				AgentID:             a.ID,
				Version:             item.Version,
				CompatibleRuntime:   "",
				Packages:            rawPkgs,
				UpstreamPublishedAt: upTS,
			})
			if err != nil {
				if isUniqueViolation(err) {
					res.SkippedCount++
					continue
				}
				return err
			}
			res.Discovered = append(res.Discovered, created.Version)
			entry := audit.Entry{
				Action:       "createAgentVersion",
				ResourceType: "agent_version",
				ResourceID:   created.ID,
				Params: map[string]any{
					"agent":         a.Key,
					"version":       created.Version,
					"npm":           normPkgs.NPM,
					"auto_discover": true,
				},
			}
			if !manual {
				entry.ActorType, entry.ActorID = audit.ActorSystem, agentVersionSyncActor
			}
			if err := s.audit.Record(ctx, q, entry); err != nil {
				return err
			}
		}

		// 2. 评估冷却期自动发布（仅处理 discovered / verified，绝不重新发布 deprecated 或 blocked 墓碑）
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
					// 缺少固定制品摘要的版本不自动发布，防止绕过通道 C 校验。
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
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "syncAgentUpstreamVersions",
				ResourceType: "agent",
				ResourceID:   a.ID,
				Params: map[string]any{
					"agent":         a.Key,
					"npm_package":   npmPkg,
					"discovered":    res.Discovered,
					"published":     res.Published,
					"skipped_count": res.SkippedCount,
				},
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
