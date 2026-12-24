package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type RegisterRuntimeFromImageInput struct {
	Image            string
	Manifest         *domain.RuntimeManifest
	VersionOverride  string
	AgentConstraints map[string]string
	AutoVerify       *bool
}

type BootstrapRuntimeInput struct {
	Image        string
	ManifestFile string
}

type RegisterRuntimeResult struct {
	Runtime        RuntimeVersionView
	Created        bool
	VerificationID string
}

func (s *CatalogService) GetRuntimeRegistrationSettings(ctx context.Context) (domain.RuntimeRegistrationSettings, error) {
	var out domain.RuntimeRegistrationSettings
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		raw, err := q.GetRuntimeRegistrationSettings(ctx)
		if err != nil {
			return err
		}
		out, err = domain.ParseRuntimeRegistrationSettings(raw)
		return err
	})
	return out, err
}

func (s *CatalogService) UpdateRuntimeRegistrationSettings(ctx context.Context, in domain.RuntimeRegistrationSettingsUpdate) (domain.RuntimeRegistrationSettings, error) {
	if err := requireHumanSession(ctx); err != nil {
		return domain.RuntimeRegistrationSettings{}, err
	}
	var out domain.RuntimeRegistrationSettings
	err := s.manage(ctx, func(q *sqlc.Queries) error {
		raw, err := q.LockRuntimeRegistrationSettings(ctx)
		if err != nil {
			return err
		}
		prev, err := domain.ParseRuntimeRegistrationSettings(raw)
		if err != nil {
			return err
		}
		next := in.Apply(prev)
		if err := next.Validate(); err != nil {
			return invalidArgument("auto_promote", err)
		}
		saved, err := q.UpdateRuntimeRegistrationSettings(ctx, next.JSON())
		if err != nil {
			return err
		}
		out, err = domain.ParseRuntimeRegistrationSettings(saved)
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateRuntimeRegistrationSettings", ResourceType: "platform_settings", ResourceID: "default",
			Params: map[string]any{
				"auto_verify_on_register": out.AutoVerifyOnRegister,
				"auto_promote":            out.AutoPromote,
				"previous": map[string]any{
					"auto_verify_on_register": prev.AutoVerifyOnRegister,
					"auto_promote":            prev.AutoPromote,
				},
			},
		})
	})
	return out, err
}

func (s *CatalogService) RegisterRuntimeFromImage(ctx context.Context, in RegisterRuntimeFromImageInput) (RegisterRuntimeResult, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return RegisterRuntimeResult{}, errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformManageCatalog); err != nil {
		return RegisterRuntimeResult{}, err
	}

	imageRef := strings.TrimSpace(in.Image)
	if err := domain.ValidateImageRef(imageRef); err != nil {
		return RegisterRuntimeResult{}, invalidArgument("image", err)
	}
	verOverride := strings.TrimSpace(in.VersionOverride)
	if verOverride != "" {
		if strings.EqualFold(verOverride, "latest") {
			return RegisterRuntimeResult{}, invalidArgument("version", errors.New("version cannot be latest"))
		}
		if err := domain.ValidateVersion(verOverride); err != nil {
			return RegisterRuntimeResult{}, invalidArgument("version", err)
		}
	}

	if in.Manifest == nil {
		if err := validateRuntimeAgentConstraints(ctx, s.store.Queries(), in.AgentConstraints); err != nil {
			return RegisterRuntimeResult{}, err
		}
		existing, err := runtimeRegistrationCandidate(ctx, s.store.Queries(), imageRef, verOverride)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return RegisterRuntimeResult{}, fmt.Errorf("lookup runtime by image: %w", err)
		}
		if err == nil && (!runtimeMissingBackfillMetadata(existing) || s.runtimeInspector == nil) {
			if err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
				return s.audit.Record(ctx, q, audit.Entry{
					Action: "registerRuntimeFromImage", ResourceType: "runtime_version", ResourceID: existing.ID,
					Params: map[string]any{"version": existing.Version, "image": existing.ImageRef, "created": false},
				})
			}); err != nil {
				return RegisterRuntimeResult{}, err
			}
			view, err := s.runtimeView(ctx, existing, nil)
			return RegisterRuntimeResult{Runtime: view}, err
		}
	}

	var (
		manifest domain.RuntimeManifest
		source   string
		err      error
	)
	if in.Manifest != nil {
		manifest = *in.Manifest
		source = domain.RuntimeManifestSourceManifest
	} else {
		if s.runtimeInspector == nil {
			return RegisterRuntimeResult{}, errs.New(errs.CodeUnavailable, "runtime image inspection is not configured")
		}
		manifest, err = s.runtimeInspector(ctx, imageRef)
		if err != nil {
			return RegisterRuntimeResult{}, mapInspectError(err)
		}
		source = domain.RuntimeManifestSourceImageLabels
	}

	return s.persistRegisteredRuntime(ctx, runtimeRegistration{
		imageRef: imageRef, manifest: manifest, displayVersion: verOverride, evidenceSource: source,
		agentConstraints: in.AgentConstraints, autoVerify: in.AutoVerify, actorID: id.UserID,
	})
}

func (s *CatalogService) BootstrapRuntime(ctx context.Context, in BootstrapRuntimeInput) (RegisterRuntimeResult, error) {
	imageRef := strings.TrimSpace(in.Image)
	if imageRef == "" {
		return RegisterRuntimeResult{}, nil
	}
	if err := domain.ValidateImageRef(imageRef); err != nil {
		return RegisterRuntimeResult{}, invalidArgument("image", err)
	}

	if existing, err := runtimeRegistrationCandidate(ctx, s.store.Queries(), imageRef, ""); err == nil {
		missingMeta := runtimeMissingBackfillMetadata(existing)
		if strings.TrimSpace(in.ManifestFile) == "" && (!missingMeta || s.runtimeInspector == nil) {
			view, verr := s.runtimeView(ctx, existing, nil)
			if verr != nil {
				return RegisterRuntimeResult{}, verr
			}
			return RegisterRuntimeResult{Runtime: view, Created: false}, nil
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return RegisterRuntimeResult{}, fmt.Errorf("bootstrap lookup runtime by image: %w", err)
	}

	var (
		manifest domain.RuntimeManifest
		err      error
	)
	evidenceSource := domain.RuntimeManifestSourceImageLabels
	if path := strings.TrimSpace(in.ManifestFile); path != "" {
		evidenceSource = domain.RuntimeManifestSourceManifest
		manifest, err = readManifestFile(path)
		if err != nil {
			return RegisterRuntimeResult{}, fmt.Errorf("read bootstrap manifest %s: %w", path, err)
		}
	} else {
		if s.runtimeInspector == nil {
			return RegisterRuntimeResult{}, errs.New(errs.CodeUnavailable, "runtime image inspection is not configured")
		}
		manifest, err = s.runtimeInspector(ctx, imageRef)
		if err != nil {
			return RegisterRuntimeResult{}, mapInspectError(err)
		}
	}

	return s.persistRegisteredRuntime(ctx, runtimeRegistration{
		imageRef: imageRef, manifest: manifest, actorID: "runtime-bootstrap", system: true, evidenceSource: evidenceSource,
	})
}

func runtimeRegistrationCandidate(ctx context.Context, q *sqlc.Queries, imageRef, alias string) (sqlc.RuntimeVersion, error) {
	rows, err := q.ListRuntimeRegistrationCandidates(ctx, sqlc.ListRuntimeRegistrationCandidatesParams{ImageRef: imageRef, Alias: alias})
	if err != nil {
		return sqlc.RuntimeVersion{}, err
	}
	if len(rows) == 0 {
		return sqlc.RuntimeVersion{}, pgx.ErrNoRows
	}
	if alias == "" && len(rows) > 1 {
		return sqlc.RuntimeVersion{}, errs.New(errs.CodeConflict, "multiple runtime versions reference this image; specify the version to update")
	}
	if alias != "" && rows[0].Version != alias {
		return sqlc.RuntimeVersion{}, errs.New(errs.CodeConflict, "runtime alias conflicts with existing registration")
	}
	return rows[0], nil
}

type runtimeRegistration struct {
	imageRef         string
	manifest         domain.RuntimeManifest
	displayVersion   string
	evidenceSource   string
	agentConstraints map[string]string
	autoVerify       *bool
	actorID          string
	system           bool
}

func (in runtimeRegistration) shouldVerify(ctx context.Context, q *sqlc.Queries) (bool, error) {
	if in.autoVerify != nil {
		return *in.autoVerify, nil
	}
	raw, err := q.GetRuntimeRegistrationSettings(ctx)
	if err != nil {
		return false, err
	}
	settings, err := domain.ParseRuntimeRegistrationSettings(raw)
	return settings.AutoVerifyOnRegister, err
}

func (s *CatalogService) persistRegisteredRuntime(ctx context.Context, in runtimeRegistration) (RegisterRuntimeResult, error) {
	source := in.evidenceSource
	if in.system {
		source = domain.RuntimeManifestSourceBootstrap
	}
	manifest, err := in.manifest.Normalize()
	if err != nil {
		return RegisterRuntimeResult{}, invalidArgument("manifest", err)
	}
	if in.agentConstraints == nil {
		in.agentConstraints = map[string]string{}
	}
	constraintsRaw, err := json.Marshal(in.agentConstraints)
	if err != nil {
		return RegisterRuntimeResult{}, err
	}
	clis := manifest.CLIs
	if clis == nil {
		clis = map[string]string{}
	}
	clisRaw, err := json.Marshal(clis)
	if err != nil {
		return RegisterRuntimeResult{}, err
	}

	var (
		row        sqlc.RuntimeVersion
		created    bool
		wantVerify bool
	)
	txErr := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		if _, err := q.LockPlatformDefaultRuntimeRevision(ctx); err != nil {
			return fmt.Errorf("lock default runtime revision for metadata registration: %w", err)
		}
		if err := q.LockRuntimeImageRef(ctx, in.imageRef); err != nil {
			return err
		}
		if err := validateRuntimeAgentConstraints(ctx, q, in.agentConstraints); err != nil {
			return err
		}
		if existing, err := runtimeRegistrationCandidate(ctx, q, in.imageRef, in.displayVersion); err == nil {
			if existing.ManifestVersion == "" && existing.Version != manifest.Version {
				return errs.New(errs.CodeConflict, "the original runtime version cannot be established for this digest")
			}
			updated, changed, uerr := applyRuntimeManifestEvidence(ctx, q, existing, manifest, in.evidenceSource, false)
			if uerr != nil {
				return uerr
			}
			if changed {
				row = updated
				wantVerify, err = in.shouldVerify(ctx, q)
				if err != nil {
					return err
				}
				entry := audit.Entry{
					Action:       "backfillRuntimeManifestMetadata",
					ResourceType: "runtime_version",
					ResourceID:   row.ID,
					Params: map[string]any{
						"version":           row.Version,
						"image":             row.ImageRef,
						"manifest_source":   in.evidenceSource,
						"metadata_revision": row.MetadataRevision,
					},
				}
				if in.system {
					entry.ActorType = audit.ActorSystem
					entry.ActorID = in.actorID
				}
				return s.audit.Record(ctx, q, entry)
			}
			row = existing
			if !in.system {
				return s.audit.Record(ctx, q, audit.Entry{
					Action:       "registerRuntimeFromImage",
					ResourceType: "runtime_version",
					ResourceID:   existing.ID,
					Params: map[string]any{
						"version": existing.Version,
						"image":   existing.ImageRef,
						"created": false,
					},
				})
			}
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		cliOrder := manifest.CLIOrder
		if cliOrder == nil {
			cliOrder = []string{}
		}
		var err error
		row, err = q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
			ID:                  ids.New(ids.RuntimeVersion),
			Version:             cmp.Or(in.displayVersion, manifest.Version),
			ImageRef:            in.imageRef,
			T3Version:           manifest.T3Version,
			RuntimeAgentVersion: manifest.RuntimeAgentVersion,
			MinClientVersion:    manifest.MinClientVersion,
			AgentConstraints:    constraintsRaw,
			Features:            append([]string{}, manifest.Features...),
			InstalledClis:       clisRaw,
			ManifestSource:      source,
			CliOrder:            cliOrder,
		})
		if err != nil {
			return conflictOr(err, "runtime version already exists with a different image digest")
		}
		var changed bool
		row, changed, err = applyRuntimeManifestEvidence(ctx, q, row, manifest, in.evidenceSource, true)
		if err != nil {
			return err
		}
		if !changed {
			return fmt.Errorf("new runtime %s did not accept manifest evidence", row.ID)
		}
		created = true

		wantVerify, err = in.shouldVerify(ctx, q)
		if err != nil {
			return err
		}

		entry := audit.Entry{
			Action:       "registerRuntimeFromImage",
			ResourceType: "runtime_version",
			ResourceID:   row.ID,
			Params: map[string]any{
				"version":          row.Version,
				"image":            row.ImageRef,
				"manifest_source":  source,
				"evidence_source":  in.evidenceSource,
				"manifest_version": manifest.Version,
				"features":         manifest.Features,
				"installed_clis":   clis,
			},
		}
		if in.system {
			entry.Action = "bootstrapRuntime"
			entry.ActorType = audit.ActorSystem
			entry.ActorID = in.actorID
		}
		return s.audit.Record(ctx, q, entry)
	})
	if txErr != nil {
		return RegisterRuntimeResult{}, fmt.Errorf("register runtime: %w", txErr)
	}

	var verificationID string
	if wantVerify && s.autoVerifier != nil {
		vid, err := s.autoVerifier(ctx, row.ID, row.MetadataRevision, in.actorID, in.system)
		if err != nil {
			slog.WarnContext(ctx, "auto-start runtime verification failed after registration", "runtime_version_id", row.ID, "error", err)
		} else {
			verificationID = vid
		}
	}

	view, err := s.runtimeView(ctx, row, nil)
	if err != nil {
		return RegisterRuntimeResult{}, err
	}
	return RegisterRuntimeResult{Runtime: view, Created: created, VerificationID: verificationID}, nil
}

func mapInspectError(err error) error {
	switch {
	case errors.Is(err, egress.ErrForbiddenDestination):
		return errs.Wrap(errs.CodeAddressNotAllowed, "registry address is not allowed", err)
	case errors.Is(err, domain.ErrInvalidImageRef),
		errors.Is(err, domain.ErrInvalidRuntimeManifest),
		errors.Is(err, domain.ErrUnsupportedRuntimeManifestSchema),
		errors.Is(err, domain.ErrRuntimeManifestTooLarge),
		errors.Is(err, domain.ErrUnknownRuntimeFeature),
		errors.Is(err, domain.ErrInvalidRuntimeCLIKey):
		return invalidArgument("image", err)
	default:
		return errs.Wrap(errs.CodeUnavailable, "failed to inspect runtime image metadata from registry", err)
	}
}

func readManifestFile(path string) (domain.RuntimeManifest, error) {
	f, err := os.Open(path) //nolint:gosec // 路径来自管理员部署配置
	if err != nil {
		return domain.RuntimeManifest{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return domain.RuntimeManifest{}, err
	}
	if !info.Mode().IsRegular() {
		return domain.RuntimeManifest{}, errors.New("manifest path is not a regular file")
	}
	if info.Size() > domain.MaxRuntimeManifestBytes {
		return domain.RuntimeManifest{}, domain.ErrRuntimeManifestTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(f, domain.MaxRuntimeManifestBytes+1))
	if err != nil {
		return domain.RuntimeManifest{}, err
	}
	m, err := domain.DecodeRuntimeManifestBase(raw)
	if err != nil {
		return domain.RuntimeManifest{}, err
	}
	fragDir := filepath.Join(filepath.Dir(path), "runtime.d", "cli")
	var frags []domain.RuntimeCLIFragment
	if entries, rerr := os.ReadDir(fragDir); rerr == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			ff, oerr := os.Open(filepath.Join(fragDir, e.Name())) //nolint:gosec // 同目录离线清单片段
			if oerr != nil {
				return domain.RuntimeManifest{}, oerr
			}
			finfo, serr := ff.Stat()
			if serr != nil {
				_ = ff.Close()
				return domain.RuntimeManifest{}, serr
			}
			if !finfo.Mode().IsRegular() {
				_ = ff.Close()
				continue
			}
			if finfo.Size() > domain.MaxRuntimeCLIFragmentBytes {
				_ = ff.Close()
				return domain.RuntimeManifest{}, domain.ErrRuntimeManifestTooLarge
			}
			fraw, rdErr := io.ReadAll(io.LimitReader(ff, domain.MaxRuntimeCLIFragmentBytes+1))
			_ = ff.Close()
			if rdErr != nil {
				return domain.RuntimeManifest{}, rdErr
			}
			frag, pErr := domain.ParseRuntimeCLIFragmentJSON(fraw)
			if pErr != nil {
				return domain.RuntimeManifest{}, pErr
			}
			frags = append(frags, frag)
		}
	} else if !errors.Is(rerr, os.ErrNotExist) {
		return domain.RuntimeManifest{}, rerr
	}
	return domain.MergeRuntimeCLIFragments(m, frags)
}

func isEmptyJSONObject(raw []byte) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "{}" || s == "null"
}

func runtimeMissingBackfillMetadata(rv sqlc.RuntimeVersion) bool {
	installedKnown := rv.InstalledClisKnown || !isEmptyJSONObject(rv.InstalledClis)
	controlledKnown := rv.ControlledAccessV2Known || rv.ControlledAccessV2
	migrationsKnown := runtimeJSONEvidenceKnown(rv.T3V2Migrations)
	var sources map[string]string
	if len(rv.MetadataSources) > 0 && json.Unmarshal(rv.MetadataSources, &sources) != nil {
		return true
	}
	featuresKnown := len(rv.Features) > 0 || sources["features"] != ""
	orderKnown := len(rv.CliOrder) > 0 || sources["cli_order"] != "" || (rv.InstalledClisKnown && isEmptyJSONObject(rv.InstalledClis))
	return !featuresKnown || !orderKnown || rv.ManifestVersion == "" || rv.T3Version == "" || rv.RuntimeAgentVersion == "" || rv.MinClientVersion == "" || !installedKnown ||
		rv.SettingsDefaultsDigest == "" ||
		!migrationsKnown ||
		!controlledKnown
}

func runtimeJSONEvidenceKnown(raw []byte) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

func applyRuntimeManifestEvidence(
	ctx context.Context,
	q *sqlc.Queries,
	rv sqlc.RuntimeVersion,
	manifest domain.RuntimeManifest,
	source string,
	initial bool,
) (sqlc.RuntimeVersion, bool, error) {
	norm, err := manifest.Normalize()
	if err != nil {
		return rv, false, err
	}
	sources := map[string]string{}
	if len(rv.MetadataSources) > 0 && string(bytes.TrimSpace(rv.MetadataSources)) != "{}" {
		if err := json.Unmarshal(rv.MetadataSources, &sources); err != nil {
			return rv, false, fmt.Errorf("decode runtime metadata sources for %s: %w", rv.ID, err)
		}
	}
	if sources == nil {
		return rv, false, errors.New("invalid runtime metadata sources")
	}
	if initial || (rv.MetadataRevision == 0 && rv.ManifestVersion == "") {
		for name, present := range map[string]bool{
			"t3_version": rv.T3Version != "", "runtime_agent_version": rv.RuntimeAgentVersion != "", "min_client_version": rv.MinClientVersion != "",
			"features": len(rv.Features) > 0, "installed_clis": !isEmptyJSONObject(rv.InstalledClis), "cli_order": len(rv.CliOrder) > 0,
		} {
			if present && sources[name] == "" {
				sources[name] = rv.ManifestSource
				if initial {
					sources[name] = source
				}
			}
		}
	}
	final := rv
	changed := initial
	newEvidence := map[string]struct{}{}
	conflict := func(field string) error {
		return errs.New(errs.CodeConflict, fmt.Sprintf("runtime %s metadata conflicts with existing %s", rv.ImageRef, field))
	}

	if rv.ManifestVersion != "" && rv.ManifestVersion != norm.Version {
		return rv, false, conflict("manifest_version")
	}
	if rv.ManifestVersion == "" && source != domain.RuntimeManifestSourceManual {
		final.ManifestVersion = norm.Version
		changed = true
		newEvidence["manifest_version"] = struct{}{}
	}
	if rv.T3Version != "" && rv.T3Version != norm.T3Version {
		return rv, false, conflict("t3_version")
	}
	if rv.T3Version == "" {
		final.T3Version = norm.T3Version
		changed = true
		newEvidence["t3_version"] = struct{}{}
	}
	if norm.RuntimeAgentVersionKnown || norm.RuntimeAgentVersion != "" {
		if rv.RuntimeAgentVersion != "" && rv.RuntimeAgentVersion != norm.RuntimeAgentVersion {
			return rv, false, conflict("runtime_agent_version")
		}
		if rv.RuntimeAgentVersion == "" && norm.RuntimeAgentVersion != "" {
			final.RuntimeAgentVersion = norm.RuntimeAgentVersion
			changed = true
			newEvidence["runtime_agent_version"] = struct{}{}
		}
	}
	if norm.MinClientVersionKnown || norm.MinClientVersion != "" {
		if rv.MinClientVersion != "" && rv.MinClientVersion != norm.MinClientVersion {
			return rv, false, conflict("min_client_version")
		}
		if rv.MinClientVersion == "" && norm.MinClientVersion != "" {
			final.MinClientVersion = norm.MinClientVersion
			changed = true
			newEvidence["min_client_version"] = struct{}{}
		}
	}
	if norm.SettingsDefaultsDigestKnown || norm.SettingsDefaultsDigest != "" {
		if rv.SettingsDefaultsDigest != "" && rv.SettingsDefaultsDigest != norm.SettingsDefaultsDigest {
			return rv, false, conflict("settings_defaults_digest")
		}
		if rv.SettingsDefaultsDigest == "" && norm.SettingsDefaultsDigest != "" {
			final.SettingsDefaultsDigest = norm.SettingsDefaultsDigest
			changed = true
			newEvidence["settings_defaults_digest"] = struct{}{}
		}
	}
	if norm.FeaturesKnown {
		known := len(rv.Features) > 0 || sources["features"] != ""
		stored := slices.Clone(rv.Features)
		slices.Sort(stored)
		if known && !slices.Equal(stored, norm.Features) {
			return rv, false, conflict("features")
		}
		if !known {
			final.Features = slices.Clone(norm.Features)
			changed = true
			newEvidence["features"] = struct{}{}
		}
	}

	currentCLIsKnown := rv.InstalledClisKnown || !isEmptyJSONObject(rv.InstalledClis)
	if norm.CLIsKnown {
		clis := norm.CLIs
		if clis == nil {
			clis = map[string]string{}
		}
		var stored map[string]string
		if currentCLIsKnown && (json.Unmarshal(rv.InstalledClis, &stored) != nil || stored == nil || !maps.Equal(stored, clis)) {
			return rv, false, conflict("installed_clis")
		}
		if !rv.InstalledClisKnown {
			final.InstalledClisKnown = true
			changed = true
			newEvidence["installed_clis"] = struct{}{}
		}
		if !currentCLIsKnown {
			clisRaw, marshalErr := json.Marshal(clis)
			if marshalErr != nil {
				return rv, false, marshalErr
			}
			final.InstalledClis = clisRaw
			changed = true
			newEvidence["installed_clis"] = struct{}{}
		}
	}
	if norm.CLIOrderKnown {
		order := norm.CLIOrder
		if order == nil {
			order = []string{}
		}
		known := len(rv.CliOrder) > 0 || sources["cli_order"] != ""
		if known && !slices.Equal(rv.CliOrder, order) {
			return rv, false, conflict("cli_order")
		}
		if !known {
			final.CliOrder = slices.Clone(order)
			changed = true
			newEvidence["cli_order"] = struct{}{}
		}
	}

	orderKnown := norm.CLIOrderKnown || len(rv.CliOrder) > 0 || sources["cli_order"] != ""
	if orderKnown && (currentCLIsKnown || norm.CLIsKnown) {
		var installed map[string]string
		if json.Unmarshal(final.InstalledClis, &installed) != nil || installed == nil || !domain.RuntimeCLIOrderMatches(final.CliOrder, installed) {
			return rv, false, conflict("cli_order")
		}
	}

	currentMigrationsKnown := runtimeJSONEvidenceKnown(rv.T3V2Migrations)
	if norm.T3V2MigrationsKnown {
		migrations := norm.T3V2Migrations
		if migrations == nil {
			migrations = []int{}
		}
		var stored []int
		if currentMigrationsKnown && (json.Unmarshal(rv.T3V2Migrations, &stored) != nil || !slices.Equal(stored, migrations)) {
			return rv, false, conflict("t3_v2_migrations")
		}
		if !currentMigrationsKnown {
			migrationsRaw, marshalErr := json.Marshal(migrations)
			if marshalErr != nil {
				return rv, false, marshalErr
			}
			final.T3V2Migrations = migrationsRaw
			changed = true
			newEvidence["t3_v2_migrations"] = struct{}{}
		}
	}

	currentControlledKnown := rv.ControlledAccessV2Known || rv.ControlledAccessV2
	if norm.ControlledAccessV2Known {
		if currentControlledKnown && rv.ControlledAccessV2 != norm.ControlledAccessV2 {
			return rv, false, conflict("controlled_access_v2")
		}
		if !rv.ControlledAccessV2Known {
			final.ControlledAccessV2Known = true
			changed = true
			newEvidence["controlled_access_v2"] = struct{}{}
		}
		if !currentControlledKnown {
			final.ControlledAccessV2 = norm.ControlledAccessV2
			changed = true
			newEvidence["controlled_access_v2"] = struct{}{}
		}
	}
	if !changed {
		return rv, false, nil
	}

	for field := range newEvidence {
		sources[field] = source
	}
	sourcesRaw, err := json.Marshal(sources)
	if err != nil {
		return rv, false, err
	}
	final.MetadataSources = sourcesRaw

	if err := runtimeMetadataMutationAllowed(ctx, q, rv.ID); err != nil {
		return rv, false, err
	}
	var migrationsRaw []byte
	if runtimeJSONEvidenceKnown(final.T3V2Migrations) {
		migrationsRaw = final.T3V2Migrations
	}
	updated, err := q.ApplyRuntimeMetadataEvidence(ctx, sqlc.ApplyRuntimeMetadataEvidenceParams{
		ManifestVersion:         final.ManifestVersion,
		MetadataSources:         final.MetadataSources,
		ControlledAccessV2Known: final.ControlledAccessV2Known,
		ControlledAccessV2:      final.ControlledAccessV2,
		InstalledClisKnown:      final.InstalledClisKnown,
		InstalledClis:           final.InstalledClis,
		CliOrder:                final.CliOrder,
		SettingsDefaultsDigest:  final.SettingsDefaultsDigest,
		T3V2Migrations:          migrationsRaw,
		Features:                final.Features,
		MinClientVersion:        final.MinClientVersion,
		T3Version:               final.T3Version,
		RuntimeAgentVersion:     final.RuntimeAgentVersion,
		ID:                      rv.ID,
		ImageRef:                rv.ImageRef,
		MetadataRevision:        rv.MetadataRevision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return rv, false, errs.New(errs.CodeConflict, "runtime metadata changed concurrently")
	}
	if err != nil {
		return rv, false, fmt.Errorf("apply runtime metadata evidence for %s: %w", rv.ID, err)
	}
	return updated, true, nil
}

func runtimeMetadataMutationAllowed(ctx context.Context, q *sqlc.Queries, runtimeID string) error {
	if rollout, err := q.GetOpenRuntimeRollout(ctx); err == nil {
		if rollout.RuntimeVersionID == runtimeID {
			return errs.New(errs.CodeConflict, "runtime metadata cannot change while its rollout is active or paused")
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("check open runtime rollout: %w", err)
	}
	rollbacks, err := q.ListRollingBackRuntimeRollouts(ctx)
	if err != nil {
		return fmt.Errorf("check runtime rollbacks: %w", err)
	}
	for _, rollout := range rollbacks {
		if rollout.RuntimeVersionID == runtimeID {
			return errs.New(errs.CodeConflict, "runtime metadata cannot change while its rollout is rolling back")
		}
	}
	return nil
}
