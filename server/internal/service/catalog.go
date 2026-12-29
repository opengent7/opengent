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
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type CatalogService struct {
	store              Store
	audit              *audit.Recorder
	clock              clock.Clock
	onRuntimePublished func(ctx context.Context, rv sqlc.RuntimeVersion)
	onRuntimeDefault   func(ctx context.Context, rv sqlc.RuntimeVersion)
	artifactObjects    ArtifactObjects
	enqueueArtifacts   func(context.Context) error
	runtimeInspector   func(ctx context.Context, imageRef string) (domain.RuntimeManifest, error)
	autoVerifier       func(ctx context.Context, runtimeID string, revision int64, actorID string, system bool) (string, error)
	upstreamSyncer     *AgentVersionSyncer
	instanceSync       CapabilitySyncer
}

func (s *CatalogService) SetRuntimePublishedHook(fn func(ctx context.Context, rv sqlc.RuntimeVersion)) {
	s.onRuntimePublished = fn
}

func (s *CatalogService) SetRuntimeDefaultHook(fn func(ctx context.Context, rv sqlc.RuntimeVersion)) {
	s.onRuntimeDefault = fn
}

func (s *CatalogService) SetRuntimeInspector(fn func(ctx context.Context, imageRef string) (domain.RuntimeManifest, error)) {
	s.runtimeInspector = fn
}

func (s *CatalogService) SetRuntimeAutoVerifier(fn func(ctx context.Context, runtimeID string, revision int64, actorID string, system bool) (string, error)) {
	s.autoVerifier = fn
}

func (s *CatalogService) SetInstanceSyncer(syncer CapabilitySyncer) {
	s.instanceSync = syncer
}

func NewCatalogService(s Store, rec *audit.Recorder, c clock.Clock) *CatalogService {
	return &CatalogService{store: s, audit: rec, clock: c}
}

var ErrNoDefaultRuntime = errs.New(errs.CodeInvalidState, "no default runtime version is configured")

func (s *CatalogService) ListAgents(ctx context.Context) ([]AgentView, error) {
	rows, err := s.store.Queries().ListAgentDefinitions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list agents: %w", err)
	}
	return newAgentViews(rows), nil
}

func (s *CatalogService) GetAgent(ctx context.Context, ref string) (AgentView, error) {
	a, err := agentByRef(ctx, s.store.Queries(), ref)
	if err != nil {
		return AgentView{}, err
	}
	return newAgentView(a), nil
}

type AgentUpdate struct {
	DisplayName      *string
	EnabledByDefault *bool
	VersionPolicy    *domain.AgentVersionPolicyUpdate
}

func updatedAgentVersionPolicy(raw []byte, update domain.AgentVersionPolicyUpdate) (domain.AgentVersionPolicy, error) {
	prev, invalid := agentPolicyForDisplay(raw)
	if update.Range != nil {
		if err := domain.ValidateVersionRange(*update.Range); err != nil {
			return prev, err
		}
	}
	if len(invalid) > 0 {
		supplied := map[string]bool{
			"range":          update.Range != nil,
			"auto_discover":  update.AutoDiscover != nil,
			"auto_publish":   update.AutoPublish != nil,
			"cooldown_hours": update.CooldownHours != nil,
		}
		for _, key := range invalid {
			if !supplied[key] {
				return prev, fmt.Errorf("version_policy.%s requires explicit repair", key)
			}
		}
	}
	next := update.Apply(prev)
	return next, next.Validate()
}

func (s *CatalogService) UpdateAgent(ctx context.Context, ref string, in AgentUpdate) (AgentView, error) {
	var out sqlc.AgentDefinition
	arg := sqlc.UpdateAgentDefinitionParams{}
	changed := map[string]any{}
	if in.DisplayName != nil {
		name, err := domain.NormalizeName(*in.DisplayName)
		if err != nil {
			return AgentView{}, invalidArgument("display_name", err)
		}
		arg.DisplayName, changed["display_name"] = text(name), name
	}
	if in.EnabledByDefault != nil {
		arg.EnabledByDefault, changed["enabled_by_default"] = pgtype.Bool{Bool: *in.EnabledByDefault, Valid: true}, *in.EnabledByDefault
	}
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		a, err := q.GetAgentDefinitionForUpdate(ctx, ref)
		if err != nil {
			return notFoundOrWrap(err, "agent", fmt.Sprintf("get agent %q", ref))
		}
		if a.Kind == domain.AgentKindACP && in.EnabledByDefault != nil && *in.EnabledByDefault {
			return invalidArgument("enabled_by_default", domain.ErrACPEnabledByDefault)
		}
		if in.VersionPolicy != nil {
			next, err := updatedAgentVersionPolicy(a.VersionPolicy, *in.VersionPolicy)
			if err != nil {
				field := "version_policy"
				switch {
				case errors.Is(err, domain.ErrInvalidVersionRange):
					field = "version_policy.range"
				case errors.Is(err, domain.ErrInvalidAutoPublish):
					field = "version_policy.auto_publish"
				case errors.Is(err, domain.ErrInvalidCooldownHours):
					field = "version_policy.cooldown_hours"
				}
				return invalidArgument(field, err)
			}
			if next.AutoDiscover && !agentSupportsUpstreamSync(a) {
				return invalidArgument("version_policy.auto_discover", errors.New("auto_discover requires a supported upstream source (npm package or release manifest)"))
			}
			arg.VersionPolicy = next.JSON()
			changed["version_policy"] = next
		}
		arg.ID = a.ID
		if out, err = q.UpdateAgentDefinition(ctx, arg); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "updateAgent", ResourceType: "agent", ResourceID: a.ID, Params: changed})
	})
	if err != nil {
		return AgentView{}, err
	}
	return newAgentView(out), nil
}

func (s *CatalogService) ListAgentVersions(ctx context.Context, ref string) ([]AgentVersionView, error) {
	a, err := s.GetAgent(ctx, ref)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.Queries().ListAgentVersions(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("list versions of %s: %w", a.Key, err)
	}
	artifacts, err := s.store.Queries().ListAgentArtifactsByAgent(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("list artifacts of %s: %w", a.Key, err)
	}
	byVersion := map[string][]sqlc.AgentArtifact{}
	for _, it := range artifacts {
		byVersion[it.AgentVersionID] = append(byVersion[it.AgentVersionID], it)
	}
	out := make([]AgentVersionView, 0, len(rows))
	for _, r := range rows {
		v, err := newAgentVersionView(r, a.Key, byVersion[r.ID])
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	domain.SortBySemverDesc(out, func(v AgentVersionView) string { return v.Version }, func(v AgentVersionView) time.Time { return v.CreatedAt })
	return out, nil
}

type CreateAgentVersionInput struct {
	Version           string
	CompatibleRuntime string
	Packages          domain.AgentPackages
}

func (s *CatalogService) CreateAgentVersion(ctx context.Context, ref string, in CreateAgentVersionInput) (*AgentVersionView, error) {
	version := strings.TrimSpace(in.Version)
	if err := domain.ValidateAgentSemver(version); err != nil {
		return nil, invalidArgument("version", err)
	}
	if err := domain.ValidateCompatibleRuntimeRange(in.CompatibleRuntime); err != nil {
		return nil, invalidArgument("compatible_runtime", err)
	}
	var (
		created  sqlc.AgentVersion
		agentKey string
	)
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		a, err := agentByRef(ctx, q, ref)
		if err != nil {
			return err
		}
		npmPkg := agentNPMPackageOf(a)
		binaryOnly := a.Kind == domain.AgentKindBuiltin && npmPkg == ""
		pkgs, err := domain.NormalizeAgentPackagesForDefinition(a.Kind, npmPkg, binaryOnly, version, in.Packages)
		if err != nil {
			return invalidArgument("packages", err)
		}
		raw := []byte("[]")
		if !pkgs.Empty() {
			if raw, err = json.Marshal(pkgs); err != nil {
				return err
			}
		}
		v, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID: ids.New(ids.AgentVersion), AgentID: a.ID, Version: version,
			CompatibleRuntime: strings.TrimSpace(in.CompatibleRuntime), Packages: raw,
		})
		if err != nil {
			return conflictOr(err, "version already exists")
		}
		created, agentKey = v, a.Key
		params := map[string]any{"agent": a.Key, "version": version}
		if pkgs.NPM != "" {
			params["npm"] = pkgs.NPM
		}
		if len(pkgs.Binary) > 0 {
			platforms := make([]string, 0, len(pkgs.Binary))
			for p := range pkgs.Binary {
				platforms = append(platforms, p)
			}
			slices.Sort(platforms)
			params["binary_platforms"] = platforms
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createAgentVersion", ResourceType: "agent_version", ResourceID: v.ID, Params: params,
		})
	})
	if err != nil {
		return nil, err
	}
	return newAgentVersionView(created, agentKey, nil)
}

func ACPSpecOf(a sqlc.AgentDefinition) (*domain.ACPSpec, error) {
	if a.Kind != domain.AgentKindACP || len(a.Acp) == 0 {
		return nil, nil
	}
	var spec domain.ACPSpec
	if err := json.Unmarshal(a.Acp, &spec); err != nil {
		return nil, fmt.Errorf("decode acp spec of %s: %w", a.Key, err)
	}
	return &spec, nil
}

func PackagesOf(v sqlc.AgentVersion) (domain.AgentPackages, error) {
	var out domain.AgentPackages
	if len(v.Packages) == 0 || v.Packages[0] != '{' {
		return out, nil
	}
	if err := json.Unmarshal(v.Packages, &out); err != nil {
		return out, fmt.Errorf("decode packages of %s: %w", v.ID, err)
	}
	return out, nil
}

type AgentVersionOp struct {
	Op      string
	Channel string
	Reason  string
}

func (s *CatalogService) ChangeAgentVersion(ctx context.Context, ref, version string, in AgentVersionOp) (*AgentVersionView, error) {
	if in.Op == "publish" {
		if err := domain.ValidateChannel(in.Channel); err != nil {
			return nil, invalidArgument("channel", err)
		}
	}
	reason := strings.TrimSpace(in.Reason)
	if in.Op == "block" && reason == "" {
		return nil, invalidArgument("reason", domain.ErrBlockReasonRequired)
	}
	var (
		updated   sqlc.AgentVersion
		agentKey  string
		artifacts []sqlc.AgentArtifact
	)
	autoFetched := false
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		a, err := agentByRef(ctx, q, ref)
		if err != nil {
			return err
		}
		v, err := q.GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: a.ID, Version: version})
		if err != nil {
			return notFoundOr(err, "agent version")
		}
		next, err := domain.NextAgentVersionStatus(v.Status, in.Op)
		if err != nil {
			return errs.Wrap(errs.CodeInvalidState, "version is "+v.Status, err).WithDetails(map[string]any{"status": v.Status})
		}
		arg := sqlc.UpdateAgentVersionStatusParams{ID: v.ID, Status: next, Channel: v.Channel, BlockedReason: v.BlockedReason}
		switch in.Op {
		case "publish":
			arg.Channel, arg.ReleasedAt = text(in.Channel), ts(s.clock.Now())
		case "block":
			arg.BlockedReason = reason
		}
		updated, err = q.UpdateAgentVersionStatus(ctx, arg)
		if err != nil {
			return err
		}
		params := map[string]any{"agent": a.Key, "version": version, "from": v.Status, "to": next, "channel": in.Channel, "reason": reason}
		if in.Op == "publish" {
			if autoFetched, err = s.autoFetchOnPublish(ctx, q, a, updated); err != nil {
				return err
			}
			params["auto_fetch_artifacts"] = autoFetched
		}
		if artifacts, err = q.ListAgentArtifacts(ctx, v.ID); err != nil {
			return err
		}
		agentKey = a.Key
		return s.audit.Record(ctx, q, audit.Entry{
			Action: in.Op + "AgentVersion", ResourceType: "agent_version", ResourceID: v.ID, Params: params,
		})
	})
	if err == nil && autoFetched && s.enqueueArtifacts != nil {
		if err := s.enqueueArtifacts(ctx); err != nil {
			slog.WarnContext(ctx, "enqueue agent artifact fetch", "error", err)
		}
	}
	if err != nil {
		return nil, err
	}
	return newAgentVersionView(updated, agentKey, artifacts)
}

func (s *CatalogService) runtimeView(ctx context.Context, rv sqlc.RuntimeVersion, err error) (RuntimeVersionView, error) {
	if err != nil {
		return RuntimeVersionView{}, err
	}
	v, err := s.store.Queries().GetLatestRuntimeVerification(ctx, rv.ID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && v.MetadataRevision != rv.MetadataRevision) {
		return newRuntimeVersionView(rv, nil)
	}
	if err != nil {
		return RuntimeVersionView{}, fmt.Errorf("get latest verification of runtime %s: %w", rv.ID, err)
	}
	return newRuntimeVersionView(rv, &v)
}

func (s *CatalogService) ListRuntimes(ctx context.Context) ([]RuntimeVersionView, error) {
	rows, err := s.store.Queries().ListRuntimeVersions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list runtimes: %w", err)
	}
	if len(rows) == 0 {
		return []RuntimeVersionView{}, nil
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	vers, err := s.store.Queries().ListLatestRuntimeVerificationsByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list latest runtime verifications: %w", err)
	}
	byRuntime := make(map[string]sqlc.RuntimeVerification, len(vers))
	for _, v := range vers {
		byRuntime[v.RuntimeVersionID] = v
	}
	out := make([]RuntimeVersionView, 0, len(rows))
	for _, row := range rows {
		var latest *sqlc.RuntimeVerification
		if v, ok := byRuntime[row.ID]; ok && v.MetadataRevision == row.MetadataRevision {
			latest = &v
		}
		v, err := newRuntimeVersionView(row, latest)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func validateRuntimeAgentConstraints(ctx context.Context, q *sqlc.Queries, constraints map[string]string) error {
	for key, expr := range constraints {
		if err := domain.ValidateCompatibleRuntimeRange(expr); err != nil {
			return invalidArgument("agent_constraints", fmt.Errorf("agent %q: %w", key, err))
		}
		a, err := q.GetAgentDefinition(ctx, key)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && a.Key != key) {
			return invalidArgument("agent_constraints", fmt.Errorf("unknown agent key %q", key))
		}
		if err != nil {
			return fmt.Errorf("get constrained agent %q: %w", key, err)
		}
	}
	return nil
}

type CreateRuntimeInput struct {
	Version                 string
	Image                   string
	T3Version               string
	RuntimeAgentVersion     string
	MinClientVersion        string
	SettingsDefaultsDigest  string
	T3V2Migrations          []int
	ControlledAccessV2      bool
	ControlledAccessV2Known bool
	AgentConstraints        map[string]string
	Features                []string
}

func (s *CatalogService) CreateRuntime(ctx context.Context, in CreateRuntimeInput) (RuntimeVersionView, error) {
	if strings.EqualFold(in.Version, "latest") {
		return RuntimeVersionView{}, invalidArgument("version", errors.New("version cannot be latest"))
	}
	var out sqlc.RuntimeVersion
	features, err := domain.NormalizeRuntimeFeatures(in.Features)
	if err != nil {
		return RuntimeVersionView{}, invalidArgument("features", err)
	}
	if err := domain.ValidateVersion(in.Version); err != nil {
		return RuntimeVersionView{}, invalidArgument("version", err)
	}
	if err := domain.ValidateImageRef(in.Image); err != nil {
		return RuntimeVersionView{}, invalidArgument("image", err)
	}
	if err := domain.ValidateVersion(in.T3Version); err != nil {
		return RuntimeVersionView{}, invalidArgument("t3_version", err)
	}
	for field, v := range map[string]string{"runtime_agent_version": in.RuntimeAgentVersion, "min_client_version": in.MinClientVersion} {
		if v != "" {
			if err := domain.ValidateVersion(v); err != nil {
				return RuntimeVersionView{}, invalidArgument(field, err)
			}
		}
	}
	settingsDigest, err := domain.ValidateRuntimeSettingsDefaultsDigest(in.SettingsDefaultsDigest)
	if err != nil {
		return RuntimeVersionView{}, invalidArgument("settings_defaults_digest", err)
	}
	migrations, err := domain.NormalizeT3V2Migrations(in.T3V2Migrations)
	if err != nil {
		return RuntimeVersionView{}, invalidArgument("t3_v2_migrations", err)
	}
	if in.AgentConstraints == nil {
		in.AgentConstraints = map[string]string{}
	}
	constraints, err := json.Marshal(in.AgentConstraints)
	if err != nil {
		return RuntimeVersionView{}, err
	}
	err = s.manage(ctx, func(q *sqlc.Queries) error {
		if _, err := q.LockPlatformDefaultRuntimeRevision(ctx); err != nil {
			return err
		}
		if err := q.LockRuntimeImageRef(ctx, in.Image); err != nil {
			return err
		}
		if err := validateRuntimeAgentConstraints(ctx, q, in.AgentConstraints); err != nil {
			return err
		}
		out, err = q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
			ID: ids.New(ids.RuntimeVersion), Version: in.Version, ImageRef: in.Image, T3Version: in.T3Version,
			RuntimeAgentVersion: in.RuntimeAgentVersion, MinClientVersion: in.MinClientVersion, AgentConstraints: constraints,
			Features: features, InstalledClis: []byte("{}"), ManifestSource: domain.RuntimeManifestSourceManual, CliOrder: []string{},
		})
		if err != nil {
			return conflictOr(err, "runtime version already exists")
		}
		manifest := domain.RuntimeManifest{
			Schema: domain.RuntimeManifestSchema, Version: in.Version, T3Version: in.T3Version,
			RuntimeAgentVersion: in.RuntimeAgentVersion, MinClientVersion: in.MinClientVersion, Features: in.Features,
			SettingsDefaultsDigest: settingsDigest, T3V2Migrations: migrations, T3V2MigrationsKnown: in.T3V2Migrations != nil,
			ControlledAccessV2: in.ControlledAccessV2, ControlledAccessV2Known: in.ControlledAccessV2Known,
		}
		if out, _, err = applyRuntimeManifestEvidence(ctx, q, out, manifest, domain.RuntimeManifestSourceManual, true); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createRuntime", ResourceType: "runtime_version", ResourceID: out.ID,
			Params: map[string]any{"version": in.Version, "image": in.Image},
		})
	})
	return s.runtimeView(ctx, out, err)
}

func (s *CatalogService) ChangeRuntime(ctx context.Context, ref, op, reason string, force ...bool) (RuntimeVersionView, error) {
	var out sqlc.RuntimeVersion
	reason = strings.TrimSpace(reason)
	if op == "block" && reason == "" {
		return RuntimeVersionView{}, invalidArgument("reason", domain.ErrBlockReasonRequired)
	}
	action := map[string]string{"publish": "publishRuntime", "set-default": "setDefaultRuntime", "deprecate": "deprecateRuntime", "block": "blockRuntime"}[op]
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		if _, err := q.LockPlatformDefaultRuntimeRevision(ctx); err != nil {
			return err
		}
		rv, err := q.GetRuntimeVersion(ctx, ref)
		if err != nil {
			return notFoundOr(err, "runtime version")
		}
		invalid := func(err error) error {
			return errs.Wrap(errs.CodeInvalidState, err.Error(), err).WithDetails(map[string]any{"status": rv.Status})
		}
		if op == "set-default" {
			if out, err = setDefaultRuntimeCoordinated(ctx, q, rv, RuntimeVerificationOverride{Force: len(force) > 0 && force[0], Reason: reason}, promotionOpSetDefault, nil); err != nil {
				return err
			}
		} else {
			next, err := domain.NextRuntimeStatus(rv.Status, op, rv.IsDefault)
			if err != nil {
				return invalid(err)
			}
			blocked := rv.BlockedReason
			if op == "block" {
				blocked = reason
			}
			if out, err = q.UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{
				ID: rv.ID, Status: next, BlockedReason: blocked,
			}); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "runtime_version", ResourceID: rv.ID,
			Params: map[string]any{"version": rv.Version, "from": rv.Status, "to": out.Status, "reason": reason, "force": len(force) > 0 && force[0]},
		})
	})
	if err == nil && op == "publish" && s.onRuntimePublished != nil {
		s.onRuntimePublished(ctx, out)
	}
	if err == nil && op == "set-default" && s.onRuntimeDefault != nil {
		s.onRuntimeDefault(ctx, out)
	}
	return s.runtimeView(ctx, out, err)
}

func (s *CatalogService) manage(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformManageCatalog); err != nil {
		return err
	}
	if err := s.store.WithTx(ctx, fn); err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	return nil
}

func agentByRef(ctx context.Context, q *sqlc.Queries, ref string) (sqlc.AgentDefinition, error) {
	a, err := q.GetAgentDefinition(ctx, ref)
	if err != nil {
		return a, notFoundOrWrap(err, "agent", fmt.Sprintf("get agent %q", ref))
	}
	return a, nil
}

func setDefaultRuntime(ctx context.Context, q *sqlc.Queries, rv sqlc.RuntimeVersion, override RuntimeVerificationOverride) (sqlc.RuntimeVersion, error) {
	if rv.Status != domain.RuntimePublished {
		return rv, errs.Wrap(errs.CodeInvalidState, domain.ErrInvalidVersionOperation.Error(), domain.ErrInvalidVersionOperation).WithDetails(map[string]any{"status": rv.Status})
	}
	if err := requireRuntimeVerification(ctx, q, rv.ID, override); err != nil {
		return rv, err
	}
	if err := q.ClearDefaultRuntimeVersion(ctx); err != nil {
		return rv, fmt.Errorf("clear default runtime: %w", err)
	}
	out, err := q.SetDefaultRuntimeVersion(ctx, rv.ID)
	if err != nil {
		return out, fmt.Errorf("set default runtime %s: %w", rv.ID, err)
	}
	return out, nil
}

type RuntimeVerificationOverride struct {
	Force  bool
	Reason string
}

func requireRuntimeVerification(ctx context.Context, q *sqlc.Queries, runtimeID string, in RuntimeVerificationOverride) error {
	if in.Force {
		if strings.TrimSpace(in.Reason) == "" || utf8.RuneCountInString(in.Reason) > 500 {
			return invalidArgument("reason", errors.New("force requires a non-empty reason of at most 500 characters"))
		}
		return nil
	}
	latest, err := q.GetLatestRuntimeVerification(ctx, runtimeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.New(errs.CodeInvalidState, "the runtime version's latest verification must pass before release")
	}
	if err != nil {
		return fmt.Errorf("get latest verification of runtime %s: %w", runtimeID, err)
	}
	var required []string
	if rawSettings, serr := q.GetRuntimeRegistrationSettings(ctx); serr == nil {
		if parsed, perr := domain.ParseRuntimeRegistrationSettings(rawSettings); perr == nil {
			required = parsed.EffectivePromotionRequires()
		}
	}
	var parsedReport struct {
		Coverage *domain.RuntimeVerificationCoverage `json:"coverage"`
	}
	_ = json.Unmarshal(latest.Report, &parsedReport)
	if ok, reason := domain.EvaluateRuntimePromotionGates(parsedReport.Coverage, latest.Status, required); !ok {
		return errs.New(errs.CodeInvalidState, "the runtime version's latest verification does not satisfy required promotion gates: "+reason)
	}
	return nil
}
