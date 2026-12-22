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

func activeOverrideVersionByKey(rows []sqlc.RuntimeCliOverride) map[string]string {
	sorted := slices.Clone(rows)
	sortCLIOverridesBySemverDesc(sorted)
	seen := map[string]bool{}
	out := map[string]string{}
	for _, r := range sorted {
		if seen[r.Driver] {
			continue
		}
		seen[r.Driver] = true
		if r.Status != domain.CLIOverrideStatusPublished {
			continue
		}
		if spec, ok := domain.LookupCLIOverrideSpec(r.Driver); ok {
			out[spec.Key] = r.Version
		}
	}
	return out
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

func (d *CLIOverrideDelivery) InstanceOverridesForConfig(ctx context.Context, inst sqlc.AgentInstance, cfg runtimeagent.ConfigRequest) ([]adapter.CLIOverride, error) {
	rows, err := d.store.Queries().ListRuntimeCLIOverrides(ctx)
	if err != nil {
		return nil, fmt.Errorf("list cli overrides for %s: %w", inst.ID, err)
	}
	var rtCtx runtimeVersionContext
	if rtID := effectiveInstanceRuntimeVersionID(inst); rtID != "" {
		rv, rvErr := d.store.Queries().GetRuntimeVersionByID(ctx, rtID)
		if rvErr != nil && !errors.Is(rvErr, pgx.ErrNoRows) {
			return nil, fmt.Errorf("load runtime %s for cli overrides of %s: %w", rtID, inst.ID, rvErr)
		}
		if rvErr == nil {
			rtCtx = runtimeVersionContextFromRow(rv)
		}
	}
	sortCLIOverridesBySemverDesc(rows)
	var allowedDrivers map[string]bool
	if cfg.DriverPolicyEnforced {
		allowedDrivers = make(map[string]bool, len(cfg.DriverPolicies)+len(cfg.PersonalLoginDrivers))
		for _, dp := range cfg.DriverPolicies {
			allowedDrivers[dp.Driver] = true
		}
		for _, drv := range cfg.PersonalLoginDrivers {
			allowedDrivers[drv] = true
		}
	}
	seenDriver := map[string]bool{}
	overriddenDriver := map[string]bool{}
	var out []adapter.CLIOverride
	for _, r := range rows {
		if seenDriver[r.Driver] {
			continue
		}
		spec, ok := domain.LookupCLIOverrideSpec(r.Driver)
		if !ok {
			continue
		}
		if constraint := rtCtx.constraints[spec.Key]; constraint != "" && !domain.CLIOverrideSatisfiesRuntimeConstraint(r.Version, constraint) {
			continue
		}
		seenDriver[r.Driver] = true
		if r.Status != domain.CLIOverrideStatusPublished {
			continue
		}
		if allowedDrivers != nil && !allowedDrivers[r.Driver] {
			continue
		}
		var pkgs domain.AgentPackages
		if err := json.Unmarshal(r.Packages, &pkgs); err != nil {
			if d.logger != nil {
				d.logger.WarnContext(ctx, "skip invalid cli override packages", "override_id", r.ID, "driver", r.Driver, "error", err)
			}
			continue
		}
		overriddenDriver[spec.Driver] = true
		out = append(out, adapter.CLIOverride{
			Driver:  spec.Driver,
			Key:     spec.Key,
			Version: r.Version,
			Bin:     spec.Bin,
			Package: adapterACPPackageFromDomain(pkgs, d.registry),
		})
	}
	if inst.TenantID == "" {
		return out, nil
	}
	managed, err := d.managedOverridesForConfig(ctx, inst, allowedDrivers, overriddenDriver)
	if err != nil {
		return nil, err
	}
	return append(out, managed...), nil
}

func (d *CLIOverrideDelivery) managedOverridesForConfig(
	ctx context.Context,
	inst sqlc.AgentInstance,
	allowedDrivers map[string]bool,
	overriddenDriver map[string]bool,
) ([]adapter.CLIOverride, error) {
	var out []adapter.CLIOverride
	err := d.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		settings, tenantPolicy, err := loadAgentPackagePolicies(ctx, q, inst.TenantID)
		if err != nil {
			return err
		}
		if domain.EffectiveAgentCLISource(settings, tenantPolicy) != domain.AgentCLISourceManaged {
			return nil
		}
		var rtCtx runtimeVersionContext
		if rtID := effectiveInstanceRuntimeVersionID(inst); rtID != "" {
			rv, err := q.GetRuntimeVersionByID(ctx, rtID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				rtCtx = runtimeVersionContextFromRow(rv)
			}
		}
		agents, err := q.ListAgentDefinitions(ctx)
		if err != nil {
			return err
		}
		taRows, err := q.ListTenantAgents(ctx, inst.TenantID)
		if err != nil {
			return err
		}
		byAgent := make(map[string]sqlc.TenantAgent, len(taRows))
		for _, r := range taRows {
			byAgent[r.AgentID] = r
		}
		allVersions, err := q.ListAllAgentVersions(ctx)
		if err != nil {
			return err
		}
		verByID := make(map[string]sqlc.AgentVersion, len(allVersions))
		for _, v := range allVersions {
			verByID[v.ID] = v
		}

		persistedInst, getErr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		hasPersisted := getErr == nil
		if getErr != nil && !errors.Is(getErr, pgx.ErrNoRows) {
			return getErr
		}
		prevResolved := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
		rawMemberBytes := inst.AgentVersions
		dataClass := inst.DataClass
		if hasPersisted {
			prevResolved = domain.ParseMemberAgentVersions(persistedInst.ResolvedAgentVersions)
			rawMemberBytes = persistedInst.AgentVersions
			dataClass = persistedInst.DataClass
		}
		nextResolved := maps.Clone(prevResolved)
		rawMember := domain.ParseMemberAgentVersions(rawMemberBytes)
		allowInstanceChoice := tenantPolicy.MemberVersionChoice || domain.IsEphemeral(dataClass)
		member := map[string]string{}
		if allowInstanceChoice {
			member = rawMember
		}

		for _, a := range agents {
			if a.Kind != domain.AgentKindBuiltin {
				continue
			}
			spec, ok := domain.LookupCLIOverrideSpecByKey(a.Key)
			if !ok {
				continue
			}
			if allowedDrivers != nil && !allowedDrivers[spec.Driver] {
				continue
			}
			if overriddenDriver[spec.Driver] {
				continue
			}
			policy, err := domain.ParseAgentVersionPolicy(a.VersionPolicy)
			if err != nil {
				policy = domain.DefaultAgentVersionPolicy()
			}
			row, configured := byAgent[a.ID]
			channel, versionRange, pinnedID, upgradePolicy := "stable", "", "", domain.TenantAgentUpgradeKeep
			if configured {
				if row.Channel != "" {
					channel = row.Channel
				}
				versionRange = row.VersionRange
				if row.PinnedVersionID.Valid {
					pinnedID = row.PinnedVersionID.String
				}
				upgradePolicy = domain.NormalizeTenantAgentUpgradePolicy(row.UpgradePolicy)
			}
			agentVers := versionsForAgent(allVersions, a.ID)
			imageVer := rtCtx.installedCLIs[a.Key]
			recordedVer := prevResolved[a.Key]
			if !allowInstanceChoice && recordedVer != "" && recordedVer == rawMember[a.Key] {
				recordedVer = ""
			}

			res := domain.ResolveAgentVersion(domain.AgentVersionResolveInput{
				Candidates:        buildAgentCandidates(agentVers, imageVer),
				PlatformRange:     policy.Range,
				TenantRange:       versionRange,
				PinnedVersionID:   pinnedID,
				Channel:           channel,
				RuntimeVersion:    rtCtx.version,
				RuntimeConstraint: rtCtx.constraints[a.Key],
				UpgradePolicy:     upgradePolicy,
				RecordedVersion:   recordedVer,
				MemberVersion:     member[a.Key],
			})
			if res.RecordedInvalid && hasPersisted {
				if err := lifecycle.EmitInstanceWarning(ctx, q, persistedInst, map[string]any{
					"code":             lifecycle.WarningAgentVersionChanged,
					"agent":            a.Key,
					"previous_version": recordedVer,
					"version":          res.Candidate.Version,
					"reason":           res.Warning,
				}); err != nil {
					return err
				}
			}
			if res.Source == domain.VersionSourceFallbackImage || res.Source == domain.VersionSourceNone {
				if hasPersisted {
					if err := lifecycle.EmitInstanceWarning(ctx, q, persistedInst, map[string]any{
						"code":   lifecycle.WarningAgentPackageUnavailable,
						"agent":  a.Key,
						"reason": res.Warning,
					}); err != nil {
						return err
					}
				}
				continue
			}
			if res.Candidate.Version != "" {
				nextResolved[a.Key] = res.Candidate.Version
			}
			if res.Source != domain.VersionSourceVersion {
				continue
			}
			verRow, ok := verByID[res.Candidate.ID]
			if !ok {
				continue
			}
			pkgs, err := PackagesOf(verRow)
			if err != nil || pkgs.Empty() {
				if hasPersisted {
					if err := lifecycle.EmitInstanceWarning(ctx, q, persistedInst, map[string]any{
						"code":    lifecycle.WarningAgentPackageUnavailable,
						"agent":   a.Key,
						"version": verRow.Version,
						"reason":  domain.AgentPackageNotFetched,
					}); err != nil {
						return err
					}
				}
				continue
			}
			out = append(out, adapter.CLIOverride{
				Driver:  spec.Driver,
				Key:     spec.Key,
				Version: verRow.Version,
				Bin:     spec.Bin,
				Package: adapterACPPackageFromDomain(pkgs, d.registry),
			})
		}

		if hasPersisted {
			if err := persistResolvedAgentVersions(ctx, q, d.audit, inst, "cli_override", prevResolved, nextResolved); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("managed cli overrides for %s: %w", inst.ID, err)
	}
	return out, nil
}
