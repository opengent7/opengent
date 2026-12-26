package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	defaultSandboxHealthInterval    = 5 * time.Minute
	defaultSandboxHealthConcurrency = 4
)

type SandboxTargetHealthSweeper struct {
	store       Store
	targets     *TargetService
	Interval    time.Duration
	Concurrency int
	logger      *slog.Logger
}

func NewSandboxTargetHealthSweeper(s Store, targets *TargetService, logger *slog.Logger) *SandboxTargetHealthSweeper {
	return &SandboxTargetHealthSweeper{
		store:       s,
		targets:     targets,
		Interval:    defaultSandboxHealthInterval,
		Concurrency: defaultSandboxHealthConcurrency,
		logger:      logger,
	}
}

func (s *SandboxTargetHealthSweeper) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

func (s *SandboxTargetHealthSweeper) Run(ctx context.Context) {
	if s == nil || s.store == nil || s.targets == nil {
		return
	}
	interval := s.Interval
	if interval <= 0 {
		interval = defaultSandboxHealthInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	locker, hasLocker := s.store.(tryAdvisoryLocker)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var err error
		if hasLocker {
			_, err = locker.TryWithAdvisoryLock(ctx, "opengent.bg.sandbox_target_health", func() error {
				return s.SweepOnce(ctx)
			})
		} else {
			err = s.SweepOnce(ctx)
		}
		if err != nil && ctx.Err() == nil {
			s.log().WarnContext(ctx, "sandbox target health sweep failed", "error", err)
		}
	}
}

type sandboxHealthTarget struct {
	tenantID string
	targetID string
}

func (s *SandboxTargetHealthSweeper) SweepOnce(ctx context.Context) error {
	if s == nil || s.store == nil || s.targets == nil {
		return nil
	}
	targets, driverSettings, err := s.discoverTargets(ctx)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}
	limit := s.Concurrency
	if limit <= 0 {
		limit = defaultSandboxHealthConcurrency
	}
	var g errgroup.Group
	g.SetLimit(limit)
	for _, ref := range targets {
		if ctx.Err() != nil {
			break
		}
		g.Go(func() error {
			if err := s.targets.probeSandboxHealthWithSettings(ctx, ref.tenantID, ref.targetID, driverSettings); err != nil && ctx.Err() == nil {
				s.log().WarnContext(ctx, "probe sandbox target health",
					"tenant_id", ref.tenantID, "target_id", ref.targetID, "error", err)
			}
			return nil
		})
	}
	_ = g.Wait()
	return nil
}

func groupSandboxTargetHealthRows(
	rows []sqlc.ListPlatformTargetHealthRowsRow,
	keep func(sqlc.ListPlatformTargetHealthRowsRow) bool,
) ([]string, map[string][]string) {
	byTenant := make(map[string][]string)
	for _, row := range rows {
		if row.Type != "sandbox" || !row.HasSandboxCfg || row.TenantID == "" || row.TenantID == ids.PoolTenant {
			continue
		}
		if !keep(row) {
			continue
		}
		byTenant[row.TenantID] = append(byTenant[row.TenantID], row.ID)
	}
	if len(byTenant) == 0 {
		return nil, byTenant
	}
	tenantIDs := make([]string, 0, len(byTenant))
	for tenantID := range byTenant {
		tenantIDs = append(tenantIDs, tenantID)
	}
	slices.Sort(tenantIDs)
	return tenantIDs, byTenant
}

func finalizeActiveTenantSandboxTargets(
	tenantIDs []string,
	byTenant map[string][]string,
	activeSet map[string]struct{},
) ([]string, map[string][]string) {
	activeTenants := make([]string, 0, len(activeSet))
	for _, tenantID := range tenantIDs {
		if _, ok := activeSet[tenantID]; !ok {
			continue
		}
		targetIDs := byTenant[tenantID]
		slices.Sort(targetIDs)
		byTenant[tenantID] = slices.Compact(targetIDs)
		activeTenants = append(activeTenants, tenantID)
	}
	return activeTenants, byTenant
}

func discoverActiveTenantSandboxTargets(
	ctx context.Context,
	q *sqlc.Queries,
	purpose string,
	keep func(sqlc.ListPlatformTargetHealthRowsRow) bool,
) ([]string, map[string][]string, error) {
	rows, err := q.ListPlatformTargetHealthRows(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list platform target health rows: %w", err)
	}
	tenantIDs, byTenant := groupSandboxTargetHealthRows(rows, keep)
	if len(tenantIDs) == 0 {
		return nil, byTenant, nil
	}
	activeSet := make(map[string]struct{}, len(tenantIDs))
	for start := 0; start < len(tenantIDs); start += sandboxPublishTenantBatch {
		end := min(start+sandboxPublishTenantBatch, len(tenantIDs))
		tenants, err := q.ListTenants(ctx, sqlc.ListTenantsParams{
			Status:    text(domain.TenantActive),
			Ids:       tenantIDs[start:end],
			PageLimit: sandboxPublishTenantBatch,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("list active tenants for %s: %w", purpose, err)
		}
		for _, tn := range tenants {
			if tn.Status == domain.TenantActive && !tn.System {
				activeSet[tn.ID] = struct{}{}
			}
		}
	}
	activeTenants, byTenant := finalizeActiveTenantSandboxTargets(tenantIDs, byTenant, activeSet)
	return activeTenants, byTenant, nil
}

func (s *SandboxTargetHealthSweeper) discoverTargets(ctx context.Context) ([]sandboxHealthTarget, *domain.SandboxDriverSettings, error) {
	var (
		rows             []sqlc.ListPlatformTargetHealthRowsRow
		rowsLoaded       bool
		driverSettings   domain.SandboxDriverSettings
		driverSettingsOK bool
		settingsErr      error
	)
	err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true},
		func(q *sqlc.Queries) error {
			got, qerr := q.ListPlatformTargetHealthRows(ctx)
			if qerr != nil {
				rowsLoaded = false
				return qerr
			}
			rows = got
			rowsLoaded = true
			driverSettingsOK = false
			settingsErr = nil
			return nil
		},
		func(q *sqlc.Queries) error {
			raw, qerr := q.GetSandboxDriverSettings(ctx)
			if errors.Is(qerr, pgx.ErrNoRows) {
				driverSettings = domain.SandboxDriverSettings{}
				driverSettingsOK = true
				settingsErr = nil
				return nil
			}
			if qerr != nil {
				driverSettingsOK = false
				settingsErr = qerr
				return qerr
			}
			driverSettings = domain.StoredSandboxDriverSettings(raw)
			driverSettingsOK = true
			settingsErr = nil
			return nil
		},
	)
	var preloadedSettings *domain.SandboxDriverSettings
	if err != nil {
		if ctx.Err() == nil && rowsLoaded && !driverSettingsOK && settingsErr != nil && errors.Is(err, settingsErr) {
			s.log().WarnContext(ctx, "load sandbox driver settings during health sweep; falling back to per-target lookup", "error", settingsErr)
		} else {
			return nil, nil, fmt.Errorf("list platform target health rows: %w", err)
		}
	} else if driverSettingsOK {
		loaded := driverSettings
		preloadedSettings = &loaded
	}

	tenantIDs, byTenant := groupSandboxTargetHealthRows(rows, func(row sqlc.ListPlatformTargetHealthRowsRow) bool {
		if row.SandboxKeyLast4 == "" {
			return false
		}
		if preloadedSettings != nil {
			if !preloadedSettings.Offered(row.SandboxDriver) {
				return false
			}
			if _, ok := s.targets.sandboxDriver(row.SandboxDriver); !ok {
				return false
			}
		}
		return true
	})
	if len(tenantIDs) == 0 {
		return nil, preloadedSettings, nil
	}

	chunkCount := (len(tenantIDs) + sandboxPublishTenantBatch - 1) / sandboxPublishTenantBatch
	tenantChunks := make([][]sqlc.Tenant, chunkCount)
	steps := make([]func(q *sqlc.Queries) error, 0, chunkCount)
	for i := range chunkCount {
		start := i * sandboxPublishTenantBatch
		end := min(start+sandboxPublishTenantBatch, len(tenantIDs))
		chunkIDs := tenantIDs[start:end]
		chunkIdx := i
		steps = append(steps, func(q *sqlc.Queries) error {
			tenants, qerr := q.ListTenants(ctx, sqlc.ListTenantsParams{
				Status:    text(domain.TenantActive),
				Ids:       chunkIDs,
				PageLimit: sandboxPublishTenantBatch,
			})
			if qerr != nil {
				return qerr
			}
			tenantChunks[chunkIdx] = tenants
			return nil
		})
	}
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, steps...); err != nil {
		return nil, nil, fmt.Errorf("list active tenants for sandbox health sweep: %w", err)
	}
	activeSet := make(map[string]struct{}, len(tenantIDs))
	for _, tenants := range tenantChunks {
		for _, tn := range tenants {
			if tn.Status == domain.TenantActive && !tn.System {
				activeSet[tn.ID] = struct{}{}
			}
		}
	}
	activeTenants, byTenant := finalizeActiveTenantSandboxTargets(tenantIDs, byTenant, activeSet)
	out := make([]sandboxHealthTarget, 0, len(activeTenants))
	for _, tenantID := range activeTenants {
		for _, targetID := range byTenant[tenantID] {
			out = append(out, sandboxHealthTarget{tenantID: tenantID, targetID: targetID})
		}
	}
	return out, preloadedSettings, nil
}

func (s *TargetService) ProbeSandboxHealth(ctx context.Context, tenantID, targetID string) error {
	return s.probeSandboxHealthWithSettings(ctx, tenantID, targetID, nil)
}

func (s *TargetService) probeSandboxHealthWithSettings(
	ctx context.Context,
	tenantID, targetID string,
	preloaded *domain.SandboxDriverSettings,
) error {
	if s == nil || s.store == nil || s.box == nil || !s.box.Configured() {
		return nil
	}
	var (
		offering domain.SandboxDriverSettings
		cfg      sqlc.TargetSandboxConfig
		missing  bool
	)
	if preloaded != nil {
		offering = *preloaded
	} else {
		if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			raw, qerr := q.GetSandboxDriverSettings(ctx)
			if errors.Is(qerr, pgx.ErrNoRows) {
				offering = domain.SandboxDriverSettings{}
				return nil
			}
			if qerr != nil {
				return qerr
			}
			offering = domain.StoredSandboxDriverSettings(raw)
			return nil
		}); err != nil {
			return fmt.Errorf("load sandbox driver settings: %w", err)
		}
	}
	if err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		got, qerr := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{
			TenantID: tenantID,
			TargetID: targetID,
		})
		if errors.Is(qerr, pgx.ErrNoRows) {
			missing = true
			return nil
		}
		missing = false
		if qerr != nil {
			return qerr
		}
		cfg = got
		return nil
	}); err != nil {
		return err
	}
	if missing || len(cfg.CredentialEnc) == 0 || !offering.Offered(cfg.Driver) {
		return nil
	}
	if _, ok := s.sandboxDriver(cfg.Driver); !ok {
		return nil
	}
	if err := s.validateStoredSandboxOptions(cfg); err != nil {
		return err
	}
	key, err := s.box.Open(cfg.CredentialEnc, sandboxCredentialPurpose(tenantID, targetID))
	if err != nil {
		return fmt.Errorf("decrypt sandbox credential of %s: %w", targetID, err)
	}
	origEnc := bytes.Clone(cfg.CredentialEnc)
	defer clear(key)

	raw, err := s.runSandboxProbe(ctx, tenantID, cfg, string(key))
	clear(key)
	if err != nil {
		return err
	}
	res := s.effectiveCheck(cfg, raw)
	checkBytes, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	var casSkipped bool
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		_, qerr := q.SetTargetSandboxCheckIfCredentialMatches(ctx, sqlc.SetTargetSandboxCheckIfCredentialMatchesParams{
			TenantID:              tenantID,
			TargetID:              targetID,
			CheckResult:           checkBytes,
			CheckedAt:             ts(res.CheckedAt),
			Healthy:               res.OK(),
			CredentialEnc:         origEnc,
			Driver:                cfg.Driver,
			Hosting:               cfg.Hosting,
			Endpoint:              cfg.Endpoint,
			SandboxUrl:            cfg.SandboxUrl,
			PlatformEntry:         cfg.PlatformEntry,
			Options:               cfg.Options,
			Settings:              cfg.Settings,
			ConfigurationRevision: cfg.ConfigurationRevision,
		})
		if errors.Is(qerr, pgx.ErrNoRows) {
			casSkipped = true
			return nil
		}
		return qerr
	})
	if err != nil {
		return err
	}
	if !casSkipped && cfg.Healthy != res.OK() {
		s.log().InfoContext(ctx, "sandbox target health changed",
			"tenant_id", tenantID, "target_id", targetID, "driver", cfg.Driver,
			"previous_healthy", cfg.Healthy, "healthy", res.OK())
	}
	return nil
}
