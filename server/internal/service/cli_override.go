package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type RuntimeCLIOverrideView struct {
	ID            string
	Driver        string
	Key           string
	Bin           string
	Version       string
	Packages      domain.AgentPackages
	Status        string
	BlockedReason string
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type CreateRuntimeCLIOverrideInput struct {
	Driver   string
	Version  string
	Packages domain.AgentPackages
}

func cliOverrideView(row sqlc.RuntimeCliOverride) (RuntimeCLIOverrideView, error) {
	var pkgs domain.AgentPackages
	if len(row.Packages) > 0 {
		if err := json.Unmarshal(row.Packages, &pkgs); err != nil {
			return RuntimeCLIOverrideView{}, fmt.Errorf("decode cli override packages %s: %w", row.ID, err)
		}
	}
	spec, _ := domain.LookupCLIOverrideSpec(row.Driver)
	out := RuntimeCLIOverrideView{
		ID:            row.ID,
		Driver:        row.Driver,
		Key:           spec.Key,
		Bin:           spec.Bin,
		Version:       row.Version,
		Packages:      pkgs,
		Status:        row.Status,
		BlockedReason: row.BlockedReason,
		CreatedAt:     row.CreatedAt.Time,
		UpdatedAt:     row.UpdatedAt.Time,
	}
	if row.CreatedBy.Valid {
		out.CreatedBy = row.CreatedBy.String
	}
	return out, nil
}

func (s *CatalogService) ListRuntimeCLIOverrides(ctx context.Context) ([]RuntimeCLIOverrideView, error) {
	var out []RuntimeCLIOverrideView
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		rows, err := q.ListRuntimeCLIOverrides(ctx)
		if err != nil {
			return fmt.Errorf("list runtime cli overrides: %w", err)
		}
		sortCLIOverridesBySemverDesc(rows)
		out = make([]RuntimeCLIOverrideView, 0, len(rows))
		for _, r := range rows {
			v, err := cliOverrideView(r)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

func (s *CatalogService) CreateRuntimeCLIOverride(ctx context.Context, in CreateRuntimeCLIOverrideInput) (RuntimeCLIOverrideView, error) {
	spec, pkgs, err := domain.NormalizeCLIOverride(in.Driver, in.Version, in.Packages)
	if err != nil {
		return RuntimeCLIOverrideView{}, invalidArgument("packages", err)
	}
	rawPkgs, err := json.Marshal(pkgs)
	if err != nil {
		return RuntimeCLIOverrideView{}, fmt.Errorf("encode cli override packages: %w", err)
	}
	version := strings.TrimSpace(in.Version)
	var out RuntimeCLIOverrideView
	err = s.manage(ctx, func(q *sqlc.Queries) error {
		var createdBy pgtype.Text
		if id, ok := auth.FromContext(ctx); ok && id.UserID != "" {
			createdBy = pgtype.Text{String: id.UserID, Valid: true}
		}
		row, err := q.CreateRuntimeCLIOverride(ctx, sqlc.CreateRuntimeCLIOverrideParams{
			ID:        ids.New(ids.CLIOverride),
			Driver:    spec.Driver,
			Version:   version,
			Packages:  rawPkgs,
			CreatedBy: createdBy,
		})
		if err != nil {
			if isUniqueViolation(err) {
				return errs.New(errs.CodeConflict, fmt.Sprintf("CLI override %s@%s already exists", spec.Driver, version))
			}
			return fmt.Errorf("create runtime cli override: %w", err)
		}
		out, err = cliOverrideView(row)
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createRuntimeCliOverride", ResourceType: "runtime_cli_override", ResourceID: row.ID,
			Params: map[string]any{
				"driver":  row.Driver,
				"key":     spec.Key,
				"version": row.Version,
				"npm":     pkgs.NPM,
				"binary":  len(pkgs.Binary) > 0,
			},
		})
	})
	return out, err
}

func (s *CatalogService) BlockRuntimeCLIOverride(ctx context.Context, id, reason string) (RuntimeCLIOverrideView, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 512 {
		return RuntimeCLIOverrideView{}, invalidArgument("reason", domain.ErrBlockReasonRequired)
	}
	var out RuntimeCLIOverrideView
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		if _, err := q.GetRuntimeCLIOverride(ctx, id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeNotFound, "runtime CLI override not found")
			}
			return fmt.Errorf("get runtime cli override: %w", err)
		}
		row, err := q.BlockRuntimeCLIOverride(ctx, sqlc.BlockRuntimeCLIOverrideParams{
			ID:            id,
			BlockedReason: reason,
		})
		if err != nil {
			return fmt.Errorf("block runtime cli override: %w", err)
		}
		out, err = cliOverrideView(row)
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "blockRuntimeCliOverride", ResourceType: "runtime_cli_override", ResourceID: row.ID,
			Params: map[string]any{"driver": row.Driver, "version": row.Version, "reason": reason},
		})
	})
	return out, err
}

func (s *CatalogService) DeleteRuntimeCLIOverride(ctx context.Context, id string) error {
	return s.manage(ctx, func(q *sqlc.Queries) error {
		row, err := q.GetRuntimeCLIOverride(ctx, id)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeNotFound, "runtime CLI override not found")
			}
			return fmt.Errorf("get runtime cli override: %w", err)
		}
		n, err := q.DeleteRuntimeCLIOverride(ctx, id)
		if err != nil {
			return fmt.Errorf("delete runtime cli override: %w", err)
		}
		if n == 0 {
			return errs.New(errs.CodeNotFound, "runtime CLI override not found")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteRuntimeCliOverride", ResourceType: "runtime_cli_override", ResourceID: row.ID,
			Params: map[string]any{"driver": row.Driver, "version": row.Version},
		})
	})
}

type CLIOverrideDelivery struct {
	store    Store
	audit    *audit.Recorder
	registry string
	logger   *slog.Logger
}

func NewCLIOverrideDelivery(s Store, registry string, logger *slog.Logger) *CLIOverrideDelivery {
	if registry == "" {
		registry = DefaultNPMRegistry
	}
	return &CLIOverrideDelivery{store: s, audit: audit.NewRecorder(clock.Real{}), registry: registry, logger: logger}
}

func (d *CLIOverrideDelivery) SetAudit(a *audit.Recorder) {
	if a != nil {
		d.audit = a
	}
}

func sortCLIOverridesBySemverDesc(rows []sqlc.RuntimeCliOverride) {
	slices.SortStableFunc(rows, func(a, b sqlc.RuntimeCliOverride) int {
		if a.Driver != b.Driver {
			return strings.Compare(a.Driver, b.Driver)
		}
		if c := domain.CompareAgentVersionStringsDesc(a.Version, b.Version); c != 0 {
			return c
		}
		if !a.CreatedAt.Time.Equal(b.CreatedAt.Time) {
			if b.CreatedAt.Time.After(a.CreatedAt.Time) {
				return 1
			}
			return -1
		}
		return strings.Compare(b.ID, a.ID)
	})
}

func blockedOverrideBuilds(rows []sqlc.RuntimeCliOverride) map[string]domain.AgentBuildBlocks {
	blocked := make(map[string]domain.AgentBuildBlocks)
	for _, row := range rows {
		if row.Status != domain.CLIOverrideStatusBlocked {
			continue
		}
		if blocked[row.Driver] == nil {
			blocked[row.Driver] = make(domain.AgentBuildBlocks)
		}
		blocked[row.Driver].Add(row.Version)
	}
	return blocked
}

func adapterACPPackageFromDomain(pkgs domain.AgentPackages, registry string) adapter.ACPPackage {
	if pkgs.NPM != "" {
		out := adapter.ACPPackage{NPM: pkgs.NPM, Integrity: pkgs.Integrity, Registry: registry}
		if len(pkgs.PlatformPackages) > 0 {
			out.PlatformPackages = make(map[string][]adapter.ACPPlatformNPM, len(pkgs.PlatformPackages))
			for platform, list := range pkgs.PlatformPackages {
				for _, pp := range list {
					out.PlatformPackages[platform] = append(out.PlatformPackages[platform], adapter.ACPPlatformNPM{
						NPM:       pp.NPM,
						Integrity: pp.Integrity,
					})
				}
			}
		}
		return out
	}
	out := adapter.ACPPackage{Binary: make(map[string]adapter.ACPBinaryArtifact, len(pkgs.Binary))}
	for platform, b := range pkgs.Binary {
		out.Binary[platform] = adapter.ACPBinaryArtifact{URL: b.URL, SHA256: b.SHA256, SHA512: b.SHA512, Command: b.Command}
	}
	return out
}

func (d *CLIOverrideDelivery) ApplyInstanceOverridesForConfig(ctx context.Context, inst sqlc.AgentInstance, cfg *runtimeagent.ConfigRequest) error {
	var result cliDeliveryResult
	if inst.TenantID == "" {
		return d.resolveCLIOverrides(ctx, d.store.Queries(), inst, cfg, &result)
	}
	err := d.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		current, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if err != nil {
			return err
		}
		if cfg.ImageCLIVersions != nil && !sameImageObservation(inst, current) {
			return runtimeagent.ErrStaleCapabilities
		}
		return d.resolveCLIOverrides(ctx, q, current, cfg, &result)
	})
	if err != nil {
		return fmt.Errorf("resolve CLI overrides for %s: %w", inst.ID, err)
	}
	result.apply(cfg)
	return nil
}

type cliDeliveryResult struct {
	overrides   []adapter.CLIOverride
	unavailable map[string]bool
	unverified  []runtimeagent.AgentPackageSkip
}

func (r cliDeliveryResult) apply(cfg *runtimeagent.ConfigRequest) {
	cfg.CLIOverrides = r.overrides
	cfg.AgentPackageSkips = append(cfg.AgentPackageSkips, r.unverified...)
	cfg.PreserveCLIOverrides = false
	if len(r.unavailable) == 0 {
		return
	}
	if !cfg.DriverPolicyEnforced && (r.unavailable[domain.ProviderDriverClaudeAgent] || r.unavailable[domain.ProviderDriverCodex]) {
		cfg.DriverPolicyEnforced = true
		cfg.DriverPolicies = []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
			{Driver: domain.ProviderDriverCodex, Protocol: adapter.GatewayResponses},
		}
	}
	cfg.DriverPolicies = slices.DeleteFunc(slices.Clone(cfg.DriverPolicies), func(dp adapter.DriverPolicy) bool { return r.unavailable[dp.Driver] })
	cfg.PersonalLoginDrivers = slices.DeleteFunc(slices.Clone(cfg.PersonalLoginDrivers), func(driver string) bool { return r.unavailable[driver] })
}

func (d *CLIOverrideDelivery) resolveCLIOverrides(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, cfg *runtimeagent.ConfigRequest, result *cliDeliveryResult) error {
	rows, err := q.ListRuntimeCLIOverrides(ctx)
	if err != nil {
		return err
	}
	rt, err := loadAgentDeliveryRuntime(ctx, q, inst, agentRuntimeRunning)
	if err != nil {
		return err
	}
	rt.observeImage(cfg.ImageCLIVersions)
	var catalog agentDeliveryCatalog
	var tenant domain.TenantAgentPackagePolicy
	var source string
	result.unavailable = map[string]bool{}
	if inst.TenantID != "" {
		var settings domain.AgentPackageSettings
		settings, tenant, err = loadAgentPackagePolicies(ctx, q, inst.TenantID)
		if err != nil {
			return err
		}
		source = domain.EffectiveAgentCLISource(settings, tenant)
		catalog, err = loadAgentDeliveryCatalog(ctx, q, inst.TenantID, rows)
		if err != nil {
			return err
		}
		drivers, err := agentDeliveryDrivers(ctx, q, inst)
		if err != nil {
			return err
		}
		for _, def := range domain.ProviderCatalog() {
			if _, ok := domain.LookupCLIOverrideSpec(def.Driver); ok && (!drivers[def.Driver] || len(rt.platforms) == 0) {
				result.unavailable[def.Driver] = true
			}
		}
	}
	var allowed map[string]bool
	if cfg.DriverPolicyEnforced || inst.TenantID != "" {
		allowed = make(map[string]bool, len(cfg.DriverPolicies)+len(cfg.PersonalLoginDrivers))
		if cfg.DriverPolicyEnforced {
			for _, dp := range cfg.DriverPolicies {
				allowed[dp.Driver] = true
			}
		} else {
			allowed[domain.ProviderDriverClaudeAgent] = true
			allowed[domain.ProviderDriverCodex] = true
		}
		for _, driver := range cfg.PersonalLoginDrivers {
			allowed[driver] = true
		}
	}
	var filter *agentDeliveryCatalog
	if inst.TenantID != "" {
		filter = &catalog
	}
	overridden := map[string]bool{}
	for _, row := range selectCLIOverrides(rows, rt, filter) {
		if result.unavailable[row.Driver] || (allowed != nil && !allowed[row.Driver]) {
			continue
		}
		spec, _ := domain.LookupCLIOverrideSpec(row.Driver)
		v := sqlc.AgentVersion{ID: row.ID, Version: row.Version, Packages: row.Packages}
		pkgs, err := PackagesOf(v)
		if err != nil || pkgs.Empty() {
			continue
		}
		overridden[spec.Driver] = true
		result.overrides = append(result.overrides, adapter.CLIOverride{
			Driver: spec.Driver, Key: spec.Key, Version: row.Version, Bin: spec.Bin, Package: adapterACPPackageFromDomain(pkgs, d.registry),
		})
	}
	if inst.TenantID == "" {
		result.apply(cfg)
		return nil
	}
	if source != domain.AgentCLISourceManaged {
		replacements := map[string]string{}
		for _, pkg := range cfg.AgentPackages {
			replacements[pkg.Key] = pkg.Version
		}
		for _, override := range result.overrides {
			replacements[override.Key] = override.Version
		}
		return result.checkCLIInventory(catalog, rt, source, replacements)
	}
	prev := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
	next := maps.Clone(prev)
	member := domain.ParseMemberAgentVersions(inst.AgentVersions)
	allowChoice := tenant.MemberVersionChoice || domain.IsEphemeral(inst.DataClass)
	var changes []map[string]any
	for _, a := range catalog.agents {
		spec, ok := domain.LookupCLIOverrideSpecByKey(a.Key)
		if a.Kind != domain.AgentKindBuiltin || !ok || overridden[spec.Driver] || (!result.unavailable[spec.Driver] && allowed != nil && !allowed[spec.Driver]) {
			continue
		}
		agentVersions := versionsForAgent(catalog.versions, a.ID)
		var plan agentDeliveryPlan
		if !result.unavailable[spec.Driver] {
			plan, err = catalog.deliveryPlan(a, agentVersions, rt, nil, true)
			if err != nil {
				return err
			}
		}
		selected, recorded := agentVersionPreferences(member[a.Key], prev[a.Key], allowChoice)
		res, reason := plan.resolve(selected, recorded, true)
		if res.Source == domain.VersionSourceNone {
			delete(next, a.Key)
			result.unavailable[spec.Driver] = true
		} else {
			next[a.Key] = res.Candidate.Version
		}
		if res.Source == domain.VersionSourceVersion {
			for _, v := range agentVersions {
				if v.ID != res.Candidate.ID {
					continue
				}
				pkgs, err := PackagesOf(v)
				if err != nil {
					return err
				}
				result.overrides = append(result.overrides, adapter.CLIOverride{
					Driver: spec.Driver, Key: spec.Key, Version: v.Version, Bin: spec.Bin, Package: adapterACPPackageFromDomain(pkgs, d.registry),
				})
				break
			}
		}
		cause := plan.changeReason(selected, recorded, next[a.Key], reason)
		change, err := agentVersionChange(ctx, q, inst, a.Key, selected, recorded, next[a.Key], cause)
		if err != nil {
			return err
		}
		if change != nil {
			changes = append(changes, change)
		} else if plan.input.Candidates != nil && reason != "" && selected == "" && recorded == "" {
			if err := lifecycle.EmitInstanceWarning(ctx, q, inst, map[string]any{
				"code": lifecycle.WarningAgentPackageUnavailable, "agent": a.Key, "reason": reason,
			}); err != nil {
				return err
			}
		}
	}
	return persistResolvedAgentVersions(ctx, q, d.audit, inst, "cli_override", prev, next, changes...)
}

func (r *cliDeliveryResult) checkCLIInventory(catalog agentDeliveryCatalog, rt agentDeliveryRuntime, source string, replacements map[string]string) error {
	for _, a := range catalog.agents {
		spec, ok := domain.LookupCLIOverrideSpecByKey(a.Key)
		if !ok || a.Kind != domain.AgentKindBuiltin || r.unavailable[spec.Driver] {
			continue
		}
		if version, installed := replacements[a.Key]; installed {
			if !catalog.allowsOverride(a.Key, version, rt.version) || !domain.CLIOverrideSatisfiesRuntimeConstraint(version, rt.agentConstraint(a)) {
				r.unavailable[spec.Driver] = true
			}
			continue
		}
		image := rt.installedCLIs[a.Key]
		if source == domain.AgentCLISourceImage {
			blocked := domain.BlockedAgentBuilds(buildAgentCandidates(versionsForAgent(catalog.versions, a.ID), ""))
			overrides := catalog.overrideBlocks[a.ID]
			if image == "" {
				if rt.inventoryKnown {
					r.unavailable[spec.Driver] = true
				} else if len(overrides) > 0 || len(blocked) > 0 {
					r.unavailable[spec.Driver] = true
					r.unverified = append(r.unverified, runtimeagent.AgentPackageSkip{Key: a.Key, Reason: lifecycle.WarningImageCLIUnverified})
				}
				continue
			}
			if overrides.Contains(image) || blocked.Contains(image) {
				r.unavailable[spec.Driver] = true
			}
			continue
		}
		plan, err := catalog.deliveryPlan(a, versionsForAgent(catalog.versions, a.ID), rt, nil, true)
		if err != nil {
			return err
		}
		plan.input.MemberVersion = image
		res := domain.ResolveAgentVersion(plan.input)
		if res.Source != domain.VersionSourceImage {
			r.unavailable[spec.Driver] = true
		}
	}
	return nil
}

func filterObservedCLIs(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rt agentDeliveryRuntime, cfg *runtimeagent.ConfigRequest, status *runtimeagent.StatusResponse, packages *AgentPackageDelivery) error {
	return filterObservedCLIsWithPreloaded(ctx, q, inst, rt, cfg, status, packages, nil)
}

func filterObservedCLIsWithPreloaded(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rt agentDeliveryRuntime, cfg *runtimeagent.ConfigRequest, status *runtimeagent.StatusResponse, packages *AgentPackageDelivery, preloaded *preloadedAgentCatalogRows) error {
	settings, tenant, err := loadAgentPackagePolicies(ctx, q, inst.TenantID)
	if err != nil {
		return err
	}
	source := domain.EffectiveAgentCLISource(settings, tenant)
	rows, err := q.ListRuntimeCLIOverrides(ctx)
	if err != nil {
		return err
	}
	catalog, err := loadAgentDeliveryCatalogWithPreloaded(ctx, q, inst.TenantID, rows, preloaded)
	if err != nil {
		return err
	}
	result := cliDeliveryResult{unavailable: map[string]bool{}}
	if status != nil {
		rt.observeImage(status.Manifest.ImageCLIInventory())
	}
	if rt.blocked {
		for _, def := range domain.ProviderCatalog() {
			if _, ok := domain.LookupCLIOverrideSpec(def.Driver); ok {
				result.unavailable[def.Driver] = true
			}
		}
		result.apply(cfg)
		return nil
	}
	replacements := map[string]string{}
	for _, row := range selectCLIOverrides(rows, rt, &catalog) {
		spec, _ := domain.LookupCLIOverrideSpec(row.Driver)
		replacements[spec.Key] = row.Version
	}
	if status == nil {
		if err := projectPlannedCLIs(ctx, q, inst, rt, catalog, settings, tenant, packages, replacements); err != nil {
			return err
		}
		if cfg.InstalledCLIs != nil {
			for key := range replacements {
				cfg.InstalledCLIs[key] = true
			}
		}
	} else {
		replacements, err = result.observedVersions(status, source, replacements, blockedOverrideBuilds(rows), catalog, rt)
		if err != nil {
			return err
		}
	}
	if err := result.checkCLIInventory(catalog, rt, source, replacements); err != nil {
		return err
	}
	result.apply(cfg)
	return nil
}

func (r cliDeliveryResult) observedVersions(status *runtimeagent.StatusResponse, source string, active map[string]string, blocked map[string]domain.AgentBuildBlocks, catalog agentDeliveryCatalog, rt agentDeliveryRuntime) (map[string]string, error) {
	installed := runtimeagent.InstalledCLIs(nil, true, status.CLIOverrides, status.AgentPackages)
	versions := map[string]string{}
	for key := range active {
		if spec, ok := domain.LookupCLIOverrideSpecByKey(key); ok && !slices.ContainsFunc(status.CLIOverrides, func(st runtimeagent.ACPAgentStatus) bool {
			return st.Key == key
		}) {
			r.unavailable[spec.Driver] = true
		}
	}
	for _, pkg := range status.AgentPackages {
		_, duplicate := versions[pkg.Key]
		versions[pkg.Key] = pkg.Version
		if spec, ok := domain.LookupCLIOverrideSpecByKey(pkg.Key); ok && (duplicate || source != domain.AgentCLISourcePackage) {
			r.unavailable[spec.Driver] = true
		}
	}
	for _, override := range status.CLIOverrides {
		key := override.Key
		versions[key] = override.Version
		spec, ok := domain.LookupCLIOverrideSpecByKey(key)
		if !ok {
			continue
		}
		if blocked[spec.Driver].Contains(override.Version) || (active[key] == "" && source != domain.AgentCLISourceManaged) {
			r.unavailable[spec.Driver] = true
		}
	}
	for key, version := range versions {
		spec, ok := domain.LookupCLIOverrideSpecByKey(key)
		if !ok {
			continue
		}
		if !installed[key] {
			r.unavailable[spec.Driver] = true
			continue
		}
		if emergency := active[key]; emergency != "" {
			if domain.ValidateVersion(version) != nil || !domain.SameAgentBuildString(emergency, version) {
				r.unavailable[spec.Driver] = true
			}
			continue
		}
		if !domain.IsAgentSemver(version) {
			r.unavailable[spec.Driver] = true
			continue
		}
		allowed, err := catalog.allowsObservedVersion(key, version, rt, source == domain.AgentCLISourceManaged)
		if err != nil {
			return nil, err
		}
		if !allowed {
			r.unavailable[spec.Driver] = true
		}
	}
	if rt.inventoryKnown {
		for _, def := range domain.ProviderCatalog() {
			if _, ok := domain.LookupCLIOverrideSpec(def.Driver); ok && versions[def.AgentKey] == "" && rt.installedCLIs[def.AgentKey] == "" {
				r.unavailable[def.Driver] = true
			}
		}
	}
	return versions, nil
}

func (c agentDeliveryCatalog) allowsObservedVersion(key, version string, rt agentDeliveryRuntime, managed bool) (bool, error) {
	for _, a := range c.agents {
		if a.Key != key || a.Kind != domain.AgentKindBuiltin {
			continue
		}
		versions := versionsForAgent(c.versions, a.ID)
		plan, err := c.deliveryPlan(a, versions, rt, nil, managed)
		if err != nil {
			return false, err
		}
		for _, v := range versions {
			if v.Version == version && plan.eligible[v.ID] {
				return !managed || managedAgentReady(key, v, rt.platforms), nil
			}
		}
	}
	return false, nil
}

func projectPlannedCLIs(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rt agentDeliveryRuntime, catalog agentDeliveryCatalog, settings domain.AgentPackageSettings, tenant domain.TenantAgentPackagePolicy, packages *AgentPackageDelivery, replacements map[string]string) error {
	source := domain.EffectiveAgentCLISource(settings, tenant)
	if source == domain.AgentCLISourceImage {
		return nil
	}
	managed := source == domain.AgentCLISourceManaged
	var ready map[string][]sqlc.AgentArtifact
	if !managed {
		if packages == nil || domain.MemberVersionNotApplied(source, packages.objects != nil, rt.features, packages.targetType(ctx, inst)) != "" {
			return nil
		}
		var err error
		ready, err = readyAgentArtifacts(ctx, q, catalog.agents, catalog.versions, rt.platforms)
		if err != nil {
			return err
		}
	}
	prev := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
	member := domain.ParseMemberAgentVersions(inst.AgentVersions)
	allowChoice := tenant.MemberVersionChoice || domain.IsEphemeral(inst.DataClass)
	for _, a := range catalog.agents {
		if a.Kind != domain.AgentKindBuiltin || replacements[a.Key] != "" || (!managed && !slices.Contains(domain.AgentPackageAgents, a.Key)) {
			continue
		}
		plan, err := catalog.deliveryPlan(a, versionsForAgent(catalog.versions, a.ID), rt, ready, managed)
		if err != nil {
			return err
		}
		selected, recorded := agentVersionPreferences(member[a.Key], prev[a.Key], allowChoice)
		res, _ := plan.resolve(selected, recorded, managed || domain.EffectiveCompatibleFallback(settings, tenant))
		if res.Source == domain.VersionSourceVersion {
			replacements[a.Key] = res.Candidate.Version
		}
	}
	return nil
}

func agentVersionPreferences(selected, recorded string, allowChoice bool) (string, string) {
	if allowChoice {
		return selected, recorded
	}
	if domain.SameAgentBuildString(selected, recorded) {
		recorded = ""
	}
	return "", recorded
}
