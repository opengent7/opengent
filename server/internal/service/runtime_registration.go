package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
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

	if existing, err := s.store.Queries().GetRuntimeVersionByImageRef(ctx, imageRef); err == nil {
		missingMeta := runtimeMissingBackfillMetadata(existing)
		canBackfill := false
		if missingMeta {
			if in.Manifest != nil {
				canBackfill = runtimeCanBackfillFromManifest(existing, *in.Manifest)
			} else if s.runtimeInspector != nil {
				canBackfill = true
			}
		}
		if !canBackfill {
			if err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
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
			}); err != nil {
				return RegisterRuntimeResult{}, err
			}
			view, verr := s.runtimeView(ctx, existing, nil)
			if verr != nil {
				return RegisterRuntimeResult{}, verr
			}
			return RegisterRuntimeResult{Runtime: view, Created: false}, nil
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return RegisterRuntimeResult{}, fmt.Errorf("lookup runtime by image: %w", err)
	}

	var (
		manifest domain.RuntimeManifest
		source   string
		err      error
	)
	if in.Manifest != nil {
		manifest, err = in.Manifest.Normalize()
		if err != nil {
			return RegisterRuntimeResult{}, invalidArgument("manifest", err)
		}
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

	if verOverride != "" {
		manifest.Version = verOverride
	}

	return s.persistRegisteredRuntime(ctx, imageRef, manifest, source, in.AgentConstraints, in.AutoVerify, id.UserID, false)
}

func (s *CatalogService) BootstrapRuntime(ctx context.Context, in BootstrapRuntimeInput) (RegisterRuntimeResult, error) {
	imageRef := strings.TrimSpace(in.Image)
	if imageRef == "" {
		return RegisterRuntimeResult{}, nil
	}
	if err := domain.ValidateImageRef(imageRef); err != nil {
		return RegisterRuntimeResult{}, invalidArgument("image", err)
	}

	if existing, err := s.store.Queries().GetRuntimeVersionByImageRef(ctx, imageRef); err == nil {
		missingMeta := runtimeMissingBackfillMetadata(existing)
		if !missingMeta || strings.TrimSpace(in.ManifestFile) == "" {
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
	if path := strings.TrimSpace(in.ManifestFile); path != "" {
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

	return s.persistRegisteredRuntime(ctx, imageRef, manifest, domain.RuntimeManifestSourceBootstrap, nil, nil, "runtime-bootstrap", true)
}

func (s *CatalogService) persistRegisteredRuntime(
	ctx context.Context,
	imageRef string,
	manifest domain.RuntimeManifest,
	source string,
	agentConstraints map[string]string,
	autoVerifyOverride *bool,
	actorID string,
	system bool,
) (RegisterRuntimeResult, error) {
	if agentConstraints == nil {
		agentConstraints = map[string]string{}
	}
	constraintsRaw, err := json.Marshal(agentConstraints)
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
		if err := q.LockRuntimeImageRef(ctx, imageRef); err != nil {
			return err
		}
		if existing, err := q.GetRuntimeVersionByImageRef(ctx, imageRef); err == nil {
			needCLIs := isEmptyJSONObject(existing.InstalledClis) && len(clis) > 0
			needOrder := len(existing.CliOrder) == 0 && len(manifest.CLIOrder) > 0
			needDigest := existing.SettingsDefaultsDigest == "" && manifest.SettingsDefaultsDigest != ""
			needMigs := isEmptyJSONArrayOrNull(existing.T3V2Migrations) && len(manifest.T3V2Migrations) > 0
			needCA2 := !existing.ControlledAccessV2 && manifest.ControlledAccessV2
			if needCLIs || needOrder || needDigest || needMigs || needCA2 {
				updated := existing
				if needCLIs || needOrder {
					cliOrder := manifest.CLIOrder
					if cliOrder == nil {
						cliOrder = []string{}
					}
					var berr error
					updated, berr = q.BackfillRuntimeVersionManifestMetadata(ctx, sqlc.BackfillRuntimeVersionManifestMetadataParams{
						ID:            existing.ID,
						InstalledClis: clisRaw,
						CliOrder:      cliOrder,
					})
					if berr != nil {
						return berr
					}
				}
				if needDigest || needMigs || needCA2 {
					digestArg := ""
					if needDigest {
						digestArg = manifest.SettingsDefaultsDigest
					}
					var migsArg []int
					if needMigs {
						migsArg = manifest.T3V2Migrations
					}
					var merr error
					updated, merr = persistRuntimeT3Metadata(ctx, q, updated, digestArg, migsArg, needCA2)
					if merr != nil {
						return merr
					}
				}
				row, created = updated, false
				entry := audit.Entry{
					Action:       "backfillRuntimeManifestMetadata",
					ResourceType: "runtime_version",
					ResourceID:   row.ID,
					Params: map[string]any{
						"version":                             row.Version,
						"image":                               row.ImageRef,
						"manifest_source":                     source,
						"backfilled_clis":                     needCLIs,
						"backfilled_cli_order":                needOrder,
						"backfilled_settings_defaults_digest": needDigest,
						"backfilled_t3_v2_migrations":         needMigs,
						"backfilled_controlled_access_v2":     needCA2,
					},
				}
				if system {
					entry.ActorType = audit.ActorSystem
					entry.ActorID = actorID
				}
				return s.audit.Record(ctx, q, entry)
			}
			row, created = existing, false
			if !system {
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

		for key := range agentConstraints {
			if _, err := q.GetAgentDefinition(ctx, key); errors.Is(err, pgx.ErrNoRows) {
				return invalidArgument("agent_constraints", fmt.Errorf("unknown agent %q", key))
			} else if err != nil {
				return fmt.Errorf("get constrained agent %q: %w", key, err)
			}
		}

		cliOrder := manifest.CLIOrder
		if cliOrder == nil {
			cliOrder = []string{}
		}
		var err error
		row, err = q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{
			ID:                  ids.New(ids.RuntimeVersion),
			Version:             manifest.Version,
			ImageRef:            imageRef,
			T3Version:           manifest.T3Version,
			RuntimeAgentVersion: manifest.RuntimeAgentVersion,
			MinClientVersion:    manifest.MinClientVersion,
			AgentConstraints:    constraintsRaw,
			Features:            manifest.Features,
			InstalledClis:       clisRaw,
			ManifestSource:      source,
			CliOrder:            cliOrder,
		})
		if err != nil {
			return conflictOr(err, "runtime version already exists with a different image digest")
		}
		if row, err = persistRuntimeT3Metadata(ctx, q, row, manifest.SettingsDefaultsDigest, manifest.T3V2Migrations, manifest.ControlledAccessV2); err != nil {
			return err
		}
		created = true

		if autoVerifyOverride != nil {
			wantVerify = *autoVerifyOverride
		} else {
			rawSettings, err := q.GetRuntimeRegistrationSettings(ctx)
			if err != nil {
				return err
			}
			regSettings, err := domain.ParseRuntimeRegistrationSettings(rawSettings)
			if err != nil {
				return err
			}
			wantVerify = regSettings.AutoVerifyOnRegister
		}

		entry := audit.Entry{
			Action:       "registerRuntimeFromImage",
			ResourceType: "runtime_version",
			ResourceID:   row.ID,
			Params: map[string]any{
				"version":         row.Version,
				"image":           row.ImageRef,
				"manifest_source": source,
				"features":        manifest.Features,
				"installed_clis":  clis,
			},
		}
		if system {
			entry.Action = "bootstrapRuntime"
			entry.ActorType = audit.ActorSystem
			entry.ActorID = actorID
		}
		return s.audit.Record(ctx, q, entry)
	})
	if txErr != nil {
		return RegisterRuntimeResult{}, fmt.Errorf("register runtime: %w", txErr)
	}

	var verificationID string
	if created && wantVerify && s.autoVerifier != nil {
		vid, err := s.autoVerifier(ctx, row.ID, actorID, system)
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
	m, err := domain.ParseRuntimeManifestJSON(raw)
	if err != nil {
		return domain.RuntimeManifest{}, err
	}
	fragDir := filepath.Join(filepath.Dir(path), "runtime.d", "cli")
	if entries, rerr := os.ReadDir(fragDir); rerr == nil {
		var frags []domain.RuntimeCLIFragment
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
		if m, err = domain.MergeRuntimeCLIFragments(m, frags); err != nil {
			return domain.RuntimeManifest{}, err
		}
	}
	return m, nil
}

func isEmptyJSONObject(raw []byte) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "{}" || s == "null"
}

func isEmptyJSONArrayOrNull(raw []byte) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "[]" || s == "null"
}

func runtimeMissingBackfillMetadata(rv sqlc.RuntimeVersion) bool {
	return isEmptyJSONObject(rv.InstalledClis) ||
		len(rv.CliOrder) == 0 ||
		rv.SettingsDefaultsDigest == "" ||
		isEmptyJSONArrayOrNull(rv.T3V2Migrations) ||
		!rv.ControlledAccessV2
}

func runtimeCanBackfillFromManifest(rv sqlc.RuntimeVersion, m domain.RuntimeManifest) bool {
	return (isEmptyJSONObject(rv.InstalledClis) && len(m.CLIs) > 0) ||
		(len(rv.CliOrder) == 0 && len(m.CLIOrder) > 0) ||
		(rv.SettingsDefaultsDigest == "" && strings.TrimSpace(m.SettingsDefaultsDigest) != "") ||
		(isEmptyJSONArrayOrNull(rv.T3V2Migrations) && len(m.T3V2Migrations) > 0) ||
		(!rv.ControlledAccessV2 && m.ControlledAccessV2)
}
