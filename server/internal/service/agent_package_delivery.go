package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// Agent 制品的下发（PRD §9.5、§9.7，plan-execution-runtime.md 6.1）：平台开关为 package、实例的 Runtime 声明了
// agent-packages、目标支持制品（Docker 与 SSH 节点）时，按租户的固定版本或通道解析每个内置 Agent 的版本，检查兼容性与就绪的
// 制品。Ensure 时把制品（含预签名地址）交给节点挂载；配置时告诉 Runtime Agent 期望的制品。任何一步不满足都不阻止启动，
// 该 Agent 使用镜像中的 CLI（没有改用制品的原因随配置交给控制器发出实例警告）。

// AgentPackageDelivery 解析实例的 Agent 制品。
type AgentPackageDelivery struct {
	store   Store
	objects ArtifactObjects
	// targetType 返回实例所在目标的类型（docker、ssh、kubernetes、sandbox），读取失败时返回空串。
	targetType func(ctx context.Context, inst sqlc.AgentInstance) string
	logger     *slog.Logger
	// presignTTL 是制品下载地址的有效期；0 表示沿用对象存储的 presign_ttl（第 263 项）。
	presignTTL time.Duration
}

// NewAgentPackageDelivery 创建 AgentPackageDelivery。objects 为 nil（未配置对象存储）时从不下发制品。
func NewAgentPackageDelivery(s Store, objects ArtifactObjects, targetType func(context.Context, sqlc.AgentInstance) string, logger *slog.Logger) *AgentPackageDelivery {
	return &AgentPackageDelivery{store: s, objects: objects, targetType: targetType, logger: logger}
}

// resolvedPackage 是解析出的一个制品：版本与各平台就绪的文件。
type resolvedPackage struct {
	agent     string
	version   string
	artifacts []sqlc.AgentArtifact
}

// resolve 返回实例应改用的制品与没有改用的 Agent（及原因）。不在制品模式、Runtime 不支持或目标不支持时两者都为空。
func (d *AgentPackageDelivery) resolve(ctx context.Context, inst sqlc.AgentInstance) ([]resolvedPackage, []runtimeagent.AgentPackageSkip, provider.AgentPackageOptions, error) {
	var opts provider.AgentPackageOptions
	if d == nil || d.objects == nil {
		return nil, nil, opts, nil
	}
	var (
		out   []resolvedPackage
		skips []runtimeagent.AgentPackageSkip
	)
	err := d.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		settings, tenant, err := loadAgentPackagePolicies(ctx, q, inst.TenantID)
		if err != nil {
			return err
		}
		// Agent CLI 来源：平台允许时取租户的覆盖（第 243 项）。
		if domain.EffectiveAgentCLISource(settings, tenant) != domain.AgentCLISourcePackage {
			return nil
		}
		opts = provider.AgentPackageOptions{
			Wait: settings.StartWait, WaitSeconds: int32(settings.StartWaitSeconds), //nolint:gosec // 校验范围 10–1800
			StrictImage: settings.FailOnNoncompliantImage,
		}
		fallback := domain.EffectiveCompatibleFallback(settings, tenant)
		member := map[string]string{}
		if tenant.MemberVersionChoice {
			member = domain.ParseMemberAgentVersions(inst.AgentVersions)
		}
		rv, err := q.GetRuntimeVersionByID(ctx, inst.RuntimeVersionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !slices.Contains(rv.Features, domain.RuntimeFeatureAgentPackages) {
			d.logger.DebugContext(ctx, "runtime does not support agent packages", "instance_id", inst.ID, "runtime_version", rv.Version)
			return nil
		}
		if typ := d.targetType(ctx, inst); !domain.TargetSupportsAgentPackages(typ) {
			d.logger.InfoContext(ctx, "target does not support agent packages; using the CLIs in the image", "instance_id", inst.ID, "target_type", typ)
			return nil
		}
		constraints := map[string]string{}
		if len(rv.AgentConstraints) > 0 {
			if err := json.Unmarshal(rv.AgentConstraints, &constraints); err != nil {
				return fmt.Errorf("decode agent constraints of %s: %w", rv.Version, err)
			}
		}
		agents, err := q.ListAgentDefinitions(ctx)
		if err != nil {
			return err
		}
		rows, err := q.ListTenantAgents(ctx, inst.TenantID)
		if err != nil {
			return err
		}
		byAgent := map[string]sqlc.TenantAgent{}
		for _, r := range rows {
			byAgent[r.AgentID] = r
		}
		versions, err := q.ListAllAgentVersions(ctx)
		if err != nil {
			return err
		}
		byID := map[string]sqlc.AgentVersion{}
		for _, v := range versions {
			byID[v.ID] = v
		}
		type pick struct {
			agent  sqlc.AgentDefinition
			ref    domain.AgentVersionRef
			pinned bool
		}
		compatible := func(agentKey string) func(domain.AgentVersionRef) bool {
			return func(v domain.AgentVersionRef) bool {
				return domain.AgentVersionCompatible(v.Version, byID[v.ID].CompatibleRuntime, rv.Version, constraints[agentKey])
			}
		}
		var picks []pick
		var ids []string
		for _, a := range agents {
			if a.Kind != domain.AgentKindBuiltin || !slices.Contains(domain.AgentPackageAgents, a.Key) {
				continue
			}
			row, configured := byAgent[a.ID]
			pinned, channel := "", "stable"
			if configured {
				if row.PinnedVersionID.Valid {
					pinned = row.PinnedVersionID.String
				}
				if row.Channel != "" {
					channel = row.Channel
				}
			}
			refs := agentVersionRefs(versions, a.ID)
			// 成员选择（租户允许时，第 249 项）→ 租户固定版本 → 通道。
			ref := domain.ResolveBuiltinAgentVersion(refs, member[a.Key], pinned, channel)
			if ref.ID != "" && fallback && !compatible(a.Key)(ref) {
				// 不兼容时回退到通道中兼容的最新发布版本（第 250 项）；没有时保持原版本，按不兼容告警。
				if alt := domain.CompatibleChannelVersion(refs, channel, compatible(a.Key)); alt.ID != "" {
					d.logger.InfoContext(ctx, "agent version incompatible with the runtime; using the newest compatible version in the channel",
						"instance_id", inst.ID, "agent", a.Key, "version", ref.Version, "fallback", alt.Version)
					ref = alt
				}
			}
			picks = append(picks, pick{agent: a, ref: ref, pinned: pinned != "" || member[a.Key] != ""})
			if ref.ID != "" {
				ids = append(ids, ref.ID)
			}
		}
		ready := map[string][]sqlc.AgentArtifact{}
		if len(ids) > 0 {
			arts, err := q.ListReadyAgentArtifacts(ctx, ids)
			if err != nil {
				return err
			}
			for _, it := range arts {
				ready[it.AgentVersionID] = append(ready[it.AgentVersionID], it)
			}
		}
		for _, p := range picks {
			var platforms []string
			for _, it := range ready[p.ref.ID] {
				platforms = append(platforms, it.Platform)
			}
			ok, reason := domain.PlanAgentPackage(domain.AgentPackagePlanInput{
				Version: p.ref, CompatibleRuntime: byID[p.ref.ID].CompatibleRuntime, RuntimeVersion: rv.Version,
				AgentConstraint: constraints[p.agent.Key], ReadyPlatforms: platforms,
			})
			if !ok {
				if !domain.AgentPackageSkipWarns(reason, p.pinned) {
					// 没有发布版本：静默使用镜像 CLI（第 271 项），只记调试日志。
					d.logger.DebugContext(ctx, "no published agent version; using the CLI in the image", "instance_id", inst.ID, "agent", p.agent.Key)
					continue
				}
				skips = append(skips, runtimeagent.AgentPackageSkip{Key: p.agent.Key, Version: p.ref.Version, Reason: reason})
				continue
			}
			out = append(out, resolvedPackage{agent: p.agent.Key, version: p.ref.Version, artifacts: ready[p.ref.ID]})
		}
		return nil
	})
	if err != nil {
		return nil, nil, opts, fmt.Errorf("agent packages of %s: %w", inst.ID, err)
	}
	return out, skips, opts, nil
}

// EnsurePackages 返回下发给节点的制品（含预签名地址）与准备方式。出错时记日志并返回空：实例使用镜像中的 CLI，不阻止启动。
func (d *AgentPackageDelivery) EnsurePackages(ctx context.Context, inst sqlc.AgentInstance) ([]provider.AgentPackage, provider.AgentPackageOptions) {
	pkgs, _, opts, err := d.resolve(ctx, inst)
	if err != nil {
		d.logger.WarnContext(ctx, "resolve agent packages", "instance_id", inst.ID, "error", err)
		return nil, provider.AgentPackageOptions{}
	}
	out := make([]provider.AgentPackage, 0, len(pkgs))
	for _, p := range pkgs {
		ap := provider.AgentPackage{Agent: p.agent, Version: p.version}
		for _, a := range p.artifacts {
			key, err := agentartifact.ObjectKey(a.Sha256)
			if err != nil {
				continue
			}
			u, err := d.presign(ctx, key)
			if err != nil {
				d.logger.WarnContext(ctx, "presign agent package", "instance_id", inst.ID, "agent", p.agent, "platform", a.Platform, "error", err)
				continue
			}
			ap.Files = append(ap.Files, provider.AgentPackageFile{Platform: a.Platform, SHA256: a.Sha256, Size: a.SizeBytes, URL: u.String()})
		}
		if len(ap.Files) > 0 {
			out = append(out, ap)
		}
	}
	if len(out) == 0 {
		return nil, provider.AgentPackageOptions{}
	}
	return out, opts
}

// presign 签发制品的下载地址：部署配置 agents.artifact_presign_ttl 为正时使用它（第 263 项），否则沿用 objectstore.presign_ttl。
func (d *AgentPackageDelivery) presign(ctx context.Context, key string) (*url.URL, error) {
	if d.presignTTL > 0 {
		return d.objects.PresignGetFor(ctx, objectstore.PlatformScope(), key, d.presignTTL)
	}
	return d.objects.PresignGet(ctx, objectstore.PlatformScope(), key)
}

// SetPresignTTL 设置制品下载地址的有效期（部署配置 agents.artifact_presign_ttl；0 表示沿用 objectstore.presign_ttl）。
func (d *AgentPackageDelivery) SetPresignTTL(ttl time.Duration) { d.presignTTL = ttl }

// ConfigPackages 返回配置中期望的制品与没有改用制品的 Agent（控制器据此发出实例警告）。出错时记日志并返回空。
func (d *AgentPackageDelivery) ConfigPackages(ctx context.Context, inst sqlc.AgentInstance) ([]runtimeagent.AgentPackage, []runtimeagent.AgentPackageSkip) {
	pkgs, skips, _, err := d.resolve(ctx, inst)
	if err != nil {
		d.logger.WarnContext(ctx, "resolve agent packages", "instance_id", inst.ID, "error", err)
		return nil, nil
	}
	out := make([]runtimeagent.AgentPackage, 0, len(pkgs))
	for _, p := range pkgs {
		out = append(out, runtimeagent.AgentPackage{Key: p.agent, Version: p.version})
	}
	return out, skips
}

// ---------- 平台设置 ----------

// AgentPackageSettingsView 是平台设置与它是否实际生效（待确认第 276 项：开关为 package 而部署没有对象存储时不起作用）。
type AgentPackageSettingsView struct {
	domain.AgentPackageSettings
	Effective bool
	// IneffectiveReason 是不生效的原因（domain.AgentPackagesIneffective*），生效时为空。
	IneffectiveReason string
}

func (s *CatalogService) settingsView(in domain.AgentPackageSettings) AgentPackageSettingsView {
	ok, reason := in.Effective(s.artifactObjects != nil)
	return AgentPackageSettingsView{AgentPackageSettings: in, Effective: ok, IneffectiveReason: reason}
}

// GetAgentPackageSettings 返回 Agent 制品的平台设置（超级管理员）。
func (s *CatalogService) GetAgentPackageSettings(ctx context.Context) (AgentPackageSettingsView, error) {
	if err := requireCatalogAdmin(ctx); err != nil {
		return AgentPackageSettingsView{}, err
	}
	raw, err := s.store.Queries().GetAgentPackageSettings(ctx)
	if err != nil {
		return AgentPackageSettingsView{}, fmt.Errorf("get agent package settings: %w", err)
	}
	settings, err := domain.ParseAgentPackageSettings(raw)
	if err != nil {
		return AgentPackageSettingsView{}, err
	}
	return s.settingsView(settings), nil
}

// UpdateAgentPackageSettings 修改 Agent 制品的平台设置（超级管理员，写审计）：cli_source 与 auto_fetch_on_publish 整体替换，
// 其余开关为 nil 时保持当前值。变更在实例下次启动、唤醒或重启时生效。部署没有配置对象存储时不能改为 package
// （OBJECT_STORAGE_NOT_CONFIGURED，第 276 项）。
func (s *CatalogService) UpdateAgentPackageSettings(ctx context.Context, in domain.AgentPackageSettingsUpdate) (AgentPackageSettingsView, error) {
	if err := requireCatalogAdmin(ctx); err != nil {
		return AgentPackageSettingsView{}, err
	}
	var out domain.AgentPackageSettings
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		prevRaw, err := q.LockAgentPackageSettings(ctx)
		if err != nil {
			return err
		}
		prev, err := domain.ParseAgentPackageSettings(prevRaw)
		if err != nil {
			return err
		}
		next := in.Apply(prev)
		if err := next.Validate(); err != nil {
			return invalidArgument(agentPackageSettingsField(err), err)
		}
		if err := next.CheckChange(prev, s.artifactObjects != nil); err != nil {
			return errs.Wrap(errs.CodeObjectStorageNotConfigured, "object storage is not configured; agent packages need it", err).
				WithDetails(map[string]any{"field": "cli_source"})
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		saved, err := q.UpdateAgentPackageSettings(ctx, raw)
		if err != nil {
			return err
		}
		if out, err = domain.ParseAgentPackageSettings(saved); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateAgentPackageSettings", ResourceType: "platform_settings", ResourceID: "agent_packages",
			Params: map[string]any{
				"cli_source": out.CLISource, "auto_fetch_on_publish": out.AutoFetchOnPublish,
				"allow_tenant_override": out.AllowTenantOverride, "start_wait": out.StartWait, "start_wait_seconds": out.StartWaitSeconds,
				"compatible_fallback": out.CompatibleFallback, "gc_unreferenced_objects": out.GCUnreferencedObjects,
				"fetch_verified_only": out.FetchVerifiedOnly, "fail_on_noncompliant_image": out.FailOnNoncompliantImage,
				"previous": map[string]any{
					"cli_source": prev.CLISource, "auto_fetch_on_publish": prev.AutoFetchOnPublish,
					"allow_tenant_override": prev.AllowTenantOverride, "start_wait": prev.StartWait, "start_wait_seconds": prev.StartWaitSeconds,
					"compatible_fallback": prev.CompatibleFallback, "gc_unreferenced_objects": prev.GCUnreferencedObjects,
					"fetch_verified_only": prev.FetchVerifiedOnly, "fail_on_noncompliant_image": prev.FailOnNoncompliantImage,
				},
			},
		})
	})
	if err != nil {
		return AgentPackageSettingsView{}, err
	}
	return s.settingsView(out), nil
}

// agentPackageSettingsField 返回校验错误对应的字段名。
func agentPackageSettingsField(err error) string {
	switch {
	case errors.Is(err, domain.ErrInvalidAgentPackageStartWait):
		return "start_wait"
	case errors.Is(err, domain.ErrInvalidAgentPackageStartWaitSeconds):
		return "start_wait_seconds"
	}
	return "cli_source"
}

// autoFetchOnPublish 在发布版本的事务中按平台开关请求拉取还没有就绪制品的平台（待确认第 252 项）。返回是否请求了拉取。
func (s *CatalogService) autoFetchOnPublish(ctx context.Context, q *sqlc.Queries, a sqlc.AgentDefinition, v sqlc.AgentVersion) (bool, error) {
	if s.artifactObjects == nil {
		return false, nil
	}
	raw, err := q.GetAgentPackageSettings(ctx)
	if err != nil {
		return false, err
	}
	settings, err := domain.ParseAgentPackageSettings(raw)
	if err != nil || !settings.AutoFetchOnPublish {
		return false, err
	}
	src, err := domain.ParseAgentSource(a.Source)
	if err != nil {
		return false, err
	}
	if domain.CheckArtifactTarget(a.Kind, v.Status, src, true) != nil {
		return false, nil
	}
	requested := false
	for _, p := range agentartifact.Platforms {
		_, err := q.RequestAgentArtifactFetch(ctx, sqlc.RequestAgentArtifactFetchParams{
			ID: ids.New(ids.AgentArtifact), AgentVersionID: v.ID, Platform: p, RequestedBy: pgText(actorUserID(ctx)),
		})
		switch {
		case err == nil:
			requested = true
		case !errors.Is(err, pgx.ErrNoRows):
			return false, err
		}
	}
	return requested, nil
}
