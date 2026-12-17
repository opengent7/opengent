package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type AgentPackageDelivery struct {
	store      Store
	audit      *audit.Recorder
	objects    ArtifactObjects
	targetType func(ctx context.Context, inst sqlc.AgentInstance) string
	logger     *slog.Logger
	presignTTL time.Duration
}

func NewAgentPackageDelivery(s Store, objects ArtifactObjects, targetType func(context.Context, sqlc.AgentInstance) string, logger *slog.Logger) *AgentPackageDelivery {
	return &AgentPackageDelivery{
		store:      s,
		audit:      audit.NewRecorder(clock.Real{}),
		objects:    objects,
		targetType: targetType,
		logger:     logger,
	}
}

func (d *AgentPackageDelivery) SetAudit(a *audit.Recorder) {
	if a != nil {
		d.audit = a
	}
}

func persistResolvedAgentVersions(
	ctx context.Context,
	q *sqlc.Queries,
	rec *audit.Recorder,
	inst sqlc.AgentInstance,
	source string,
	prevResolved, nextResolved map[string]string,
) error {
	if maps.Equal(prevResolved, nextResolved) {
		return nil
	}
	if _, err := q.SetInstanceResolvedAgentVersions(ctx, sqlc.SetInstanceResolvedAgentVersionsParams{
		TenantID:              inst.TenantID,
		ID:                    inst.ID,
		ResolvedAgentVersions: memberAgentVersionsJSON(nextResolved),
	}); err != nil {
		return err
	}
	if rec == nil {
		rec = audit.NewRecorder(clock.Real{})
	}
	return rec.Record(ctx, q, audit.Entry{
		TenantID:     inst.TenantID,
		ActorType:    audit.ActorSystem,
		ActorID:      "system",
		Action:       "syncInstanceResolvedAgentVersions",
		ResourceType: "instance",
		ResourceID:   inst.ID,
		Params: map[string]any{
			"source":            source,
			"resolved_versions": nextResolved,
			"previous":          prevResolved,
		},
	})
}

type resolvedPackage struct {
	agent     string
	version   string
	artifacts []sqlc.AgentArtifact
}

func (d *AgentPackageDelivery) resolve(ctx context.Context, inst sqlc.AgentInstance) ([]resolvedPackage, []runtimeagent.AgentPackageSkip, provider.AgentPackageOptions, error) {
	var opts provider.AgentPackageOptions
	if d == nil || d.objects == nil {
		return nil, nil, opts, nil
	}
	var (
		out   []resolvedPackage
		skips []runtimeagent.AgentPackageSkip
	)
	err := d.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		settings, tenant, err := loadAgentPackagePolicies(ctx, q, inst.TenantID)
		if err != nil {
			return err
		}
		if domain.EffectiveAgentCLISource(settings, tenant) != domain.AgentCLISourcePackage {
			return nil
		}
		opts = provider.AgentPackageOptions{
			Wait: settings.StartWait, WaitSeconds: int32(settings.StartWaitSeconds), //nolint:gosec // 校验范围 10–1800
			StrictImage: settings.FailOnNoncompliantImage,
		}
		fallback := domain.EffectiveCompatibleFallback(settings, tenant)
		persistedInst, getErr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		hasPersisted := getErr == nil
		if getErr != nil && !errors.Is(getErr, pgx.ErrNoRows) {
			return getErr
		}
		rawMemberBytes := inst.AgentVersions
		prevResolved := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
		dataClass := inst.DataClass
		if hasPersisted {
			rawMemberBytes = persistedInst.AgentVersions
			prevResolved = domain.ParseMemberAgentVersions(persistedInst.ResolvedAgentVersions)
			dataClass = persistedInst.DataClass
		}
		rawMember := domain.ParseMemberAgentVersions(rawMemberBytes)
		allowInstanceChoice := tenant.MemberVersionChoice || domain.IsEphemeral(dataClass)
		member := map[string]string{}
		if allowInstanceChoice {
			member = rawMember
		}
		nextResolved := maps.Clone(prevResolved)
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
			policy, err := domain.ParseAgentVersionPolicy(a.VersionPolicy)
			if err != nil {
				policy = domain.DefaultAgentVersionPolicy()
			}
			row, configured := byAgent[a.ID]
			pinned, channel, versionRange, upgradePolicy := "", "stable", "", domain.TenantAgentUpgradeKeep
			if configured {
				if row.PinnedVersionID.Valid {
					pinned = row.PinnedVersionID.String
				}
				if row.Channel != "" {
					channel = row.Channel
				}
				versionRange = row.VersionRange
				upgradePolicy = domain.NormalizeTenantAgentUpgradePolicy(row.UpgradePolicy)
			}
			recordedVer := prevResolved[a.Key]
			if !allowInstanceChoice && recordedVer != "" && recordedVer == rawMember[a.Key] {
				// 成员版本自选已关闭时，不得借由保留版本继续延续先前成员手动指定的版本。
				recordedVer = ""
			}
			agentVers := versionsForAgent(versions, a.ID)
			candidates := buildAgentCandidates(agentVers, "")
			resolveInput := domain.AgentVersionResolveInput{
				Candidates:      candidates,
				PlatformRange:   policy.Range,
				TenantRange:     versionRange,
				PinnedVersionID: pinned,
				Channel:         channel,
				UpgradePolicy:   upgradePolicy,
				RecordedVersion: recordedVer,
				MemberVersion:   member[a.Key],
			}
			res := domain.ResolveAgentVersion(resolveInput)
			var ref domain.AgentVersionRef
			if res.Source == domain.VersionSourceVersion && res.Candidate.ID != "" {
				ref = domain.AgentVersionRef{
					ID: res.Candidate.ID, Version: res.Candidate.Version,
					Status: res.Candidate.Status, Channel: res.Candidate.Channel,
				}
			}
			if ref.ID != "" && fallback && !compatible(a.Key)(ref) {
				// 不兼容时在相同的平台/租户范围与通道约束内回退到兼容的最新发布版本；无可用回退时保留原版本以触发不兼容告警。
				fallbackInput := resolveInput
				fallbackInput.RuntimeVersion = rv.Version
				fallbackInput.RuntimeConstraint = constraints[a.Key]
				fallbackInput.MemberVersion = ""
				fallbackInput.RecordedVersion = ""
				if alt := domain.ResolveAgentVersion(fallbackInput); alt.Source == domain.VersionSourceVersion && alt.Candidate.ID != "" {
					d.logger.InfoContext(ctx, "agent version incompatible with the runtime; using the newest compatible version in range",
						"instance_id", inst.ID, "agent", a.Key, "version", ref.Version, "fallback", alt.Candidate.Version)
					ref = domain.AgentVersionRef{
						ID: alt.Candidate.ID, Version: alt.Candidate.Version,
						Status: alt.Candidate.Status, Channel: alt.Candidate.Channel,
					}
				}
			}
			if ref.Version != "" {
				nextResolved[a.Key] = ref.Version
			}
			picks = append(picks, pick{agent: a, ref: ref, pinned: pinned != "" || member[a.Key] != "" || versionRange != "" || policy.Range != ""})
			if ref.ID != "" {
				ids = append(ids, ref.ID)
			}
		}
		if hasPersisted {
			if err := persistResolvedAgentVersions(ctx, q, d.audit, inst, "agent_package", prevResolved, nextResolved); err != nil {
				return err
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

// 出错时仅记日志并返回空，回退镜像 CLI 而不阻塞启动。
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

func (d *AgentPackageDelivery) presign(ctx context.Context, key string) (*url.URL, error) {
	if d.presignTTL > 0 {
		return d.objects.PresignGetFor(ctx, objectstore.PlatformScope(), key, d.presignTTL)
	}
	return d.objects.PresignGet(ctx, objectstore.PlatformScope(), key)
}

func (d *AgentPackageDelivery) SetPresignTTL(ttl time.Duration) { d.presignTTL = ttl }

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

type AgentPackageSettingsView struct {
	domain.AgentPackageSettings
	Effective         bool
	IneffectiveReason string
}

func (s *CatalogService) settingsView(in domain.AgentPackageSettings) AgentPackageSettingsView {
	ok, reason := in.Effective(s.artifactObjects != nil)
	return AgentPackageSettingsView{AgentPackageSettings: in, Effective: ok, IneffectiveReason: reason}
}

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

func (s *CatalogService) UpdateAgentPackageSettings(ctx context.Context, in domain.AgentPackageSettingsUpdate) (AgentPackageSettingsView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return AgentPackageSettingsView{}, err
	}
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

func agentPackageSettingsField(err error) string {
	switch {
	case errors.Is(err, domain.ErrInvalidAgentPackageStartWait):
		return "start_wait"
	case errors.Is(err, domain.ErrInvalidAgentPackageStartWaitSeconds):
		return "start_wait_seconds"
	}
	return "cli_source"
}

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
			ID: ids.New(ids.AgentArtifact), AgentVersionID: v.ID, Platform: p, RequestedBy: optText(actorUserID(ctx)),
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
