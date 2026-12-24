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
	targets, err := s.discoverTargets(ctx)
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
			if err := s.targets.ProbeSandboxHealth(ctx, ref.tenantID, ref.targetID); err != nil && ctx.Err() == nil {
				s.log().WarnContext(ctx, "probe sandbox target health",
					"tenant_id", ref.tenantID, "target_id", ref.targetID, "error", err)
			}
			return nil
		})
	}
	_ = g.Wait()
	return nil
}

func (s *SandboxTargetHealthSweeper) discoverTargets(ctx context.Context) ([]sandboxHealthTarget, error) {
	var out []sandboxHealthTarget
	err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListPlatformTargetHealthRows(ctx)
		if err != nil {
			return fmt.Errorf("list platform target health rows: %w", err)
		}
		byTenant := map[string][]string{}
		for _, row := range rows {
			if row.Type != "sandbox" || !row.HasSandboxCfg || row.TenantID == "" || row.TenantID == ids.PoolTenant {
				continue
			}
			if row.SandboxKeyLast4 == "" {
				continue
			}
			byTenant[row.TenantID] = append(byTenant[row.TenantID], row.ID)
		}
		if len(byTenant) == 0 {
			return nil
		}
		tenantIDs := make([]string, 0, len(byTenant))
		for tenantID := range byTenant {
			tenantIDs = append(tenantIDs, tenantID)
		}
		slices.Sort(tenantIDs)
		active := make(map[string]struct{}, len(tenantIDs))
		for start := 0; start < len(tenantIDs); start += sandboxPublishTenantBatch {
			end := min(start+sandboxPublishTenantBatch, len(tenantIDs))
			tenants, err := q.ListTenants(ctx, sqlc.ListTenantsParams{
				Status:    text(domain.TenantActive),
				Ids:       tenantIDs[start:end],
				PageLimit: sandboxPublishTenantBatch,
			})
			if err != nil {
				return fmt.Errorf("list active tenants for sandbox health sweep: %w", err)
			}
			for _, tn := range tenants {
				if tn.Status == domain.TenantActive {
					active[tn.ID] = struct{}{}
				}
			}
		}
		for _, tenantID := range tenantIDs {
			if _, ok := active[tenantID]; !ok {
				continue
			}
			targetIDs := byTenant[tenantID]
			slices.Sort(targetIDs)
			targetIDs = slices.Compact(targetIDs)
			for _, targetID := range targetIDs {
				out = append(out, sandboxHealthTarget{tenantID: tenantID, targetID: targetID})
			}
		}
		return nil
	})
	return out, err
}

func (s *TargetService) ProbeSandboxHealth(ctx context.Context, tenantID, targetID string) error {
	if s == nil || s.store == nil || s.box == nil || !s.box.Configured() {
		return nil
	}
	var (
		offering domain.SandboxDriverSettings
		cfg      sqlc.TargetSandboxConfig
		key      []byte
		origEnc  []byte
		skip     bool
	)
	if err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		raw, err := q.GetSandboxDriverSettings(ctx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			offering = domain.StoredSandboxDriverSettings(raw)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("load sandbox driver settings: %w", err)
	}
	if err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		got, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{
			TenantID: tenantID,
			TargetID: targetID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			skip = true
			return nil
		}
		if err != nil {
			return err
		}
		if len(got.CredentialEnc) == 0 || !offering.Offered(got.Driver) {
			skip = true
			return nil
		}
		if _, ok := s.sandboxDriver(got.Driver); !ok {
			skip = true
			return nil
		}
		if err := s.validateStoredSandboxOptions(got); err != nil {
			return err
		}
		decrypted, err := s.box.Open(got.CredentialEnc, sandboxCredentialPurpose(tenantID, targetID))
		if err != nil {
			return fmt.Errorf("decrypt sandbox credential of %s: %w", targetID, err)
		}
		cfg = got
		key = decrypted
		origEnc = bytes.Clone(got.CredentialEnc)
		return nil
	}); err != nil {
		return err
	}
	if skip {
		return nil
	}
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
			skip = true
			return nil
		}
		return qerr
	})
	if err != nil {
		return err
	}
	if !skip && cfg.Healthy != res.OK() {
		s.log().InfoContext(ctx, "sandbox target health changed",
			"tenant_id", tenantID, "target_id", targetID, "driver", cfg.Driver,
			"previous_healthy", cfg.Healthy, "healthy", res.OK())
	}
	return nil
}
