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
	"github.com/opengent7/opengent/server/internal/lifecycle"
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
	changes ...map[string]any,
) error {
	changed := !maps.Equal(prevResolved, nextResolved)
	if !changed && len(changes) == 0 {
		return nil
	}
	if changed {
		if _, err := q.SetInstanceResolvedAgentVersions(ctx, sqlc.SetInstanceResolvedAgentVersionsParams{
			TenantID:              inst.TenantID,
			ID:                    inst.ID,
			ResolvedAgentVersions: memberAgentVersionsJSON(nextResolved),
		}); err != nil {
			return err
		}
	}
	action := "syncInstanceResolvedAgentVersions"
	params := map[string]any{"source": source, "resolved_versions": nextResolved, "previous": prevResolved}
	params["requested_versions"] = domain.ParseMemberAgentVersions(inst.AgentVersions)
	if len(changes) > 0 {
		action = lifecycle.WarningAgentVersionChanged
		params["code"] = lifecycle.WarningAgentVersionChanged
		params["changes"] = changes
		for _, change := range changes {
			if err := lifecycle.EmitInstanceWarning(ctx, q, inst, change); err != nil {
				return err
			}
		}
	}
	if rec == nil {
		rec = audit.NewRecorder(clock.Real{})
	}
	return rec.Record(ctx, q, audit.Entry{
		TenantID:     inst.TenantID,
		ActorType:    audit.ActorSystem,
		ActorID:      "system",
		Action:       action,
		ResourceType: "instance",
		ResourceID:   inst.ID,
		Params:       params,
	})
}

func agentVersionChange(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, key, selected, recorded, next, reason string) (map[string]any, error) {
	previous := recorded
	if selected != "" && !domain.SameAgentBuildString(selected, next) {
		previous = selected
		if domain.SameAgentBuildString(recorded, next) {
			logs, err := q.ListAuditLogsPage(ctx, sqlc.ListAuditLogsPageParams{
				TenantID: optText(inst.TenantID), Action: optText(lifecycle.WarningAgentVersionChanged),
				ResourceType: optText("instance"), ResourceID: optText(inst.ID), PageLimit: 1,
			})
			if err != nil {
				return nil, err
			}
			if len(logs) > 0 {
				var prior struct {
					Requested map[string]string `json:"requested_versions"`
					Resolved  map[string]string `json:"resolved_versions"`
				}
				if err := json.Unmarshal(logs[0].ParamsDigest, &prior); err != nil {
					return nil, err
				}
				if prior.Requested[key] == selected && domain.SameAgentBuildString(prior.Resolved[key], next) {
					return nil, nil
				}
			}
		}
	}
	if previous == "" || domain.SameAgentBuildString(previous, next) {
		return nil, nil
	}
	if reason == "" {
		reason = domain.VersionWarningRecordedInvalidated
	}
	return map[string]any{"code": lifecycle.WarningAgentVersionChanged, "agent": key, "previous_version": previous, "version": next, "reason": reason}, nil
}

type resolvedPackage struct {
	agent     string
	version   string
	artifacts []sqlc.AgentArtifact
	platforms []string
}

func (d *AgentPackageDelivery) resolve(ctx context.Context, inst sqlc.AgentInstance, target agentRuntimeTarget, image map[string]string) ([]resolvedPackage, []runtimeagent.AgentPackageSkip, provider.AgentPackageOptions, error) {
	var opts provider.AgentPackageOptions
	if d == nil {
		return nil, nil, opts, nil
	}
	var (
		out   []resolvedPackage
		skips []runtimeagent.AgentPackageSkip
	)
	err := d.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		current, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		persisted := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if persisted {
			if image != nil && !sameImageObservation(inst, current) {
				return runtimeagent.ErrStaleCapabilities
			}
			inst = current
		} else if inst.TargetID.Valid || inst.NodeID.Valid {
			return pgx.ErrNoRows
		}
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
		prevResolved := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
		member := domain.ParseMemberAgentVersions(inst.AgentVersions)
		allowChoice := tenant.MemberVersionChoice || domain.IsEphemeral(inst.DataClass)
		nextResolved := maps.Clone(prevResolved)
		for _, key := range domain.AgentPackageAgents {
			delete(nextResolved, key)
		}
		rt, err := loadAgentDeliveryRuntime(ctx, q, inst, target)
		if err != nil {
			return err
		}
		rt.observeImage(image)
		drivers, err := agentDeliveryDrivers(ctx, q, inst)
		if err != nil {
			return err
		}
		applies := domain.MemberVersionNotApplied(domain.AgentCLISourcePackage, d.objects != nil, rt.features, d.targetType(ctx, inst)) == ""
		catalog, err := loadAgentDeliveryCatalog(ctx, q, inst.TenantID, nil)
		if err != nil {
			return err
		}
		var ready map[string][]sqlc.AgentArtifact
		if applies {
			ready, err = readyAgentArtifacts(ctx, q, catalog.agents, catalog.versions, rt.platforms)
			if err != nil {
				return err
			}
		}
		var changes []map[string]any
		for _, a := range catalog.agents {
			if a.Kind != domain.AgentKindBuiltin || !slices.Contains(domain.AgentPackageAgents, a.Key) {
				continue
			}
			spec, ok := domain.LookupCLIOverrideSpecByKey(a.Key)
			enabled := ok && drivers[spec.Driver] && applies
			var plan agentDeliveryPlan
			if enabled {
				plan, err = catalog.deliveryPlan(a, versionsForAgent(catalog.versions, a.ID), rt, ready, false)
				if err != nil {
					return err
				}
			}
			selected, recorded := agentVersionPreferences(member[a.Key], prevResolved[a.Key], allowChoice)
			res, reason := plan.resolve(selected, recorded, fallback)
			if reason != "" {
				in := plan.input
				constrained := in.PinnedVersionID != "" || selected != "" || recorded != "" || in.TenantRange != "" || in.PlatformRange != ""
				if enabled && domain.AgentPackageSkipWarns(reason, constrained) {
					skips = append(skips, runtimeagent.AgentPackageSkip{Key: a.Key, Version: res.Candidate.Version, Reason: reason})
				}
			} else {
				nextResolved[a.Key] = res.Candidate.Version
				out = append(out, resolvedPackage{agent: a.Key, version: res.Candidate.Version, artifacts: ready[res.Candidate.ID], platforms: rt.platforms})
			}
			if persisted {
				cause := plan.changeReason(selected, recorded, nextResolved[a.Key], reason)
				change, err := agentVersionChange(ctx, q, inst, a.Key, selected, recorded, nextResolved[a.Key], cause)
				if err != nil {
					return err
				}
				if change != nil {
					changes = append(changes, change)
				}
			}
		}
		if persisted {
			return persistResolvedAgentVersions(ctx, q, d.audit, inst, "agent_package", prevResolved, nextResolved, changes...)
		}
		return nil
	})
	if err != nil {
		return nil, nil, opts, fmt.Errorf("agent packages of %s: %w", inst.ID, err)
	}
	return out, skips, opts, nil
}

func (d *AgentPackageDelivery) EnsurePackages(ctx context.Context, inst sqlc.AgentInstance) ([]provider.AgentPackage, provider.AgentPackageOptions) {
	pkgs, _, opts, err := d.resolve(ctx, inst, agentRuntimeDesired, nil)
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
			if err != nil || u == nil || u.Host == "" {
				d.logger.WarnContext(ctx, "presign agent package", "instance_id", inst.ID, "agent", p.agent, "platform", a.Platform)
				continue
			}
			ap.Files = append(ap.Files, provider.AgentPackageFile{Platform: a.Platform, SHA256: a.Sha256, Size: a.SizeBytes, URL: u.String()})
		}
		if coversPlatforms(p.platforms, func(platform string) bool {
			return slices.ContainsFunc(ap.Files, func(file provider.AgentPackageFile) bool { return file.Platform == platform })
		}) {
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
	packages, skips, _ := d.ConfigPackagesForImage(ctx, inst, nil)
	return packages, skips
}

func (d *AgentPackageDelivery) ConfigPackagesForImage(ctx context.Context, inst sqlc.AgentInstance, image map[string]string) ([]runtimeagent.AgentPackage, []runtimeagent.AgentPackageSkip, error) {
	pkgs, skips, _, err := d.resolve(ctx, inst, agentRuntimeRunning, image)
	if errors.Is(err, runtimeagent.ErrStaleCapabilities) {
		return nil, nil, err
	}
	if err != nil {
		d.logger.WarnContext(ctx, "resolve agent packages", "instance_id", inst.ID, "error", err)
		return nil, nil, nil
	}
	out := make([]runtimeagent.AgentPackage, 0, len(pkgs))
	for _, p := range pkgs {
		out = append(out, runtimeagent.AgentPackage{Key: p.agent, Version: p.version})
	}
	return out, skips, nil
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
