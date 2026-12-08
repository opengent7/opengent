package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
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

// CLIOverrideDelivery 在实例配置下发时解析通道 C 通用应急 CLI 覆盖包（全执行目标通用；D-131 Phase 3）。
type CLIOverrideDelivery struct {
	store    Store
	registry string
	logger   *slog.Logger
}

func NewCLIOverrideDelivery(s Store, registry string, logger *slog.Logger) *CLIOverrideDelivery {
	if registry == "" {
		registry = DefaultNPMRegistry
	}
	return &CLIOverrideDelivery{store: s, registry: registry, logger: logger}
}

func (d *CLIOverrideDelivery) InstanceOverridesForConfig(ctx context.Context, inst sqlc.AgentInstance, cfg runtimeagent.ConfigRequest) ([]adapter.CLIOverride, error) {
	rows, err := d.store.Queries().ListRuntimeCLIOverrides(ctx)
	if err != nil {
		return nil, fmt.Errorf("list cli overrides for %s: %w", inst.ID, err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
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
	var out []adapter.CLIOverride
	for _, r := range rows {
		// ListRuntimeCLIOverrides 按 driver ASC, created_at DESC, id DESC 排序：每个 driver 以最新一条为准；
		// 若最新记录已被拉黑，则不再静默回退到更早的旧覆盖版本，而是回退至 Runtime 镜像预装 CLI（D-131 Y4）。
		if seenDriver[r.Driver] {
			continue
		}
		seenDriver[r.Driver] = true
		if r.Status != domain.CLIOverrideStatusPublished {
			continue
		}
		if allowedDrivers != nil && !allowedDrivers[r.Driver] {
			continue
		}
		spec, ok := domain.LookupCLIOverrideSpec(r.Driver)
		if !ok {
			continue
		}
		var pkgs domain.AgentPackages
		if err := json.Unmarshal(r.Packages, &pkgs); err != nil {
			if d.logger != nil {
				d.logger.WarnContext(ctx, "skip invalid cli override packages", "override_id", r.ID, "driver", r.Driver, "error", err)
			}
			continue
		}
		ov := adapter.CLIOverride{
			Driver:  spec.Driver,
			Key:     spec.Key,
			Version: r.Version,
			Bin:     spec.Bin,
		}
		if pkgs.NPM != "" {
			ov.Package = adapter.ACPPackage{NPM: pkgs.NPM, Integrity: pkgs.Integrity, Registry: d.registry}
		} else {
			ov.Package.Binary = make(map[string]adapter.ACPBinaryArtifact, len(pkgs.Binary))
			for platform, b := range pkgs.Binary {
				ov.Package.Binary[platform] = adapter.ACPBinaryArtifact{URL: b.URL, SHA256: b.SHA256, Command: b.Command}
			}
		}
		out = append(out, ov)
	}
	return out, nil
}
