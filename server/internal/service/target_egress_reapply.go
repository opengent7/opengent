package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 旧版按域名放行平台地址的 E2B 沙箱会顺带放开 8.8.8.8；此逻辑按 IP 重下发（未实现驱动报 unsupported 须重建）。

const (
	EgressReapplyApplied     = "applied"
	EgressReapplyNotRunning  = "not_running"
	EgressReapplyUnsupported = "unsupported"
	EgressReapplyFailed      = "failed"
)

const (
	egressReapplyConcurrency = 4
	egressReapplyTimeout     = 90 * time.Second
)

type EgressReapplyResult struct {
	InstanceID string
	Name       string
	State      string
	Status     string
	Message    string
}

type EgressReapplyView struct {
	TargetID  string
	Driver    string
	Supported bool
	Results   []EgressReapplyResult
}

func (v EgressReapplyView) counts() map[string]int {
	out := map[string]int{EgressReapplyApplied: 0, EgressReapplyNotRunning: 0, EgressReapplyUnsupported: 0, EgressReapplyFailed: 0}
	for _, r := range v.Results {
		out[r.Status]++
	}
	return out
}

func (s *TargetService) ReapplySandboxEgress(ctx context.Context, targetID string) (*EgressReapplyView, error) {
	var (
		cfg   sqlc.TargetSandboxConfig
		insts []sqlc.AgentInstance
	)
	if err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		var err error
		if cfg, err = sandboxTarget(ctx, q, sc.tenantID, targetID, false); err != nil {
			return err
		}
		if cfg.EgressMode == domain.SandboxEgressModePlatform {
			return errs.New(errs.CodeInvalidState, "the target applies platform egress policies; they are reconciled automatically").
				WithDetails(map[string]any{"reason": "egress_mode_platform"})
		}
		insts, err = q.ListTargetSandboxInstances(ctx, sqlc.ListTargetSandboxInstancesParams{TenantID: sc.tenantID, TargetID: text(targetID)})
		return err
	}); err != nil {
		return nil, err
	}
	view := s.reapply(ctx, cfg, insts)
	if err := s.manage(ctx, func(q *sqlc.Queries, _ tenantScope) error {
		return s.audit.Record(ctx, q, reapplyAudit(view, "manual"))
	}); err != nil {
		return nil, err
	}
	return view, nil
}

func reapplyAudit(v *EgressReapplyView, trigger string) audit.Entry {
	applied := []string{}
	for _, r := range v.Results {
		if r.Status == EgressReapplyApplied {
			applied = append(applied, r.InstanceID)
		}
	}
	return audit.Entry{
		Action: "reapplyTargetSandboxEgress", ResourceType: "target", ResourceID: v.TargetID,
		Params: map[string]any{
			"driver": v.Driver, "supported": v.Supported, "trigger": trigger, "counts": v.counts(), "applied_instance_ids": applied,
		},
	}
}

// 须在事务外执行：每个实例涉及多次外部平台调用。
func (s *TargetService) reapply(ctx context.Context, cfg sqlc.TargetSandboxConfig, insts []sqlc.AgentInstance) *EgressReapplyView {
	view := &EgressReapplyView{TargetID: cfg.TargetID, Driver: cfg.Driver, Results: make([]EgressReapplyResult, len(insts))}
	for i, inst := range insts {
		view.Results[i] = EgressReapplyResult{InstanceID: inst.ID, Name: inst.Name, State: inst.State, Status: EgressReapplyUnsupported}
	}
	ra, ok := s.sandboxDrivers[cfg.Driver].(sandbox.TunnelEgressReapplier)
	if !ok {
		for i := range view.Results {
			view.Results[i].Message = sandbox.ErrEgressReapplyUnsupported.Error()
		}
		return view
	}
	if checker, hasChecker := ra.(sandbox.TargetEgressReapplyChecker); hasChecker && !checker.SupportsTunnelEgressReapply(sandboxConfigTarget(cfg, "")) {
		for i := range view.Results {
			view.Results[i].Message = sandbox.ErrEgressReapplyUnsupported.Error()
		}
		return view
	}
	view.Supported = true
	t, err := s.decryptedTarget(cfg)
	if err != nil {
		for i := range view.Results {
			view.Results[i].Status, view.Results[i].Message = EgressReapplyFailed, err.Error()
		}
		return view
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(egressReapplyConcurrency)
	for i, inst := range insts {
		g.Go(func() error {
			view.Results[i].Status, view.Results[i].Message = s.reapplyOne(gctx, ra, t, inst)
			return nil
		})
	}
	_ = g.Wait()
	return view
}

func (s *TargetService) reapplyOne(ctx context.Context, ra sandbox.TunnelEgressReapplier, t sandbox.Target, inst sqlc.AgentInstance) (string, string) {
	addrs, err := s.install.PlatformEntry(inst.PlatformEntry.String)
	if err != nil {
		return EgressReapplyFailed, err.Error()
	}
	cctx, cancel := context.WithTimeout(ctx, egressReapplyTimeout)
	defer cancel()
	err = ra.ReapplyTunnelEgress(cctx, t, provider.Instance{
		ID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, TargetID: inst.TargetID.String,
	}, addrs.List())
	switch {
	case err == nil:
		return EgressReapplyApplied, ""
	case errors.Is(err, sandbox.ErrNoRunningSandbox):
		return EgressReapplyNotRunning, ""
	case errors.Is(err, sandbox.ErrEgressReapplyUnsupported):
		return EgressReapplyUnsupported, err.Error()
	}
	s.log().WarnContext(ctx, "reapply sandbox egress rules", "tenant_id", inst.TenantID, "instance_id", inst.ID, "error", err)
	return EgressReapplyFailed, truncate(err.Error(), 500)
}

func (s *TargetService) decryptedTarget(cfg sqlc.TargetSandboxConfig) (sandbox.Target, error) {
	if cfg.CredentialEnc == nil || s.box == nil {
		return sandbox.Target{}, errors.New("the sandbox target has no API key")
	}
	key, err := s.box.Open(cfg.CredentialEnc, sandboxCredentialPurpose(cfg.TenantID, cfg.TargetID))
	if err != nil {
		return sandbox.Target{}, fmt.Errorf("decrypt sandbox credential of %s: %w", cfg.TargetID, err)
	}
	return sandboxConfigTarget(cfg, string(key)), nil
}

func (s *TargetService) ReapplyEgressOnStartup(ctx context.Context) error {
	var (
		settings domain.SandboxInstanceSettings
		targets  []sqlc.ListTunnelEgressTargetsRow
	)
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		if settings, err = sandboxInstanceSettings(ctx, q); err != nil || !settings.EgressReapplyOnStartup {
			return err
		}
		targets, err = q.ListTunnelEgressTargets(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("list tunnel egress targets: %w", err)
	}
	for _, tr := range targets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, ok := s.sandboxDrivers[tr.Driver].(sandbox.TunnelEgressReapplier); !ok {
			continue
		}
		if err := s.reapplyAsSystem(ctx, tr.TenantID, tr.TargetID); err != nil {
			s.log().WarnContext(ctx, "reapply sandbox egress rules on startup", "tenant_id", tr.TenantID, "target_id", tr.TargetID, "error", err)
		}
	}
	return nil
}

func (s *TargetService) reapplyAsSystem(ctx context.Context, tenantID, targetID string) error {
	var (
		cfg   sqlc.TargetSandboxConfig
		insts []sqlc.AgentInstance
	)
	scope := store.Scope{TenantID: tenantID}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		if cfg, err = q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID}); err != nil {
			return err
		}
		insts, err = q.ListTargetSandboxInstances(ctx, sqlc.ListTargetSandboxInstancesParams{TenantID: tenantID, TargetID: text(targetID)})
		return err
	}); err != nil {
		return err
	}
	if len(insts) == 0 || cfg.EgressMode != domain.SandboxEgressModeTunnel {
		return nil
	}
	if checker, hasChecker := s.sandboxDrivers[cfg.Driver].(sandbox.TargetEgressReapplyChecker); hasChecker && !checker.SupportsTunnelEgressReapply(sandboxConfigTarget(cfg, "")) {
		return nil
	}
	view := s.reapply(ctx, cfg, insts)
	return s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		e := reapplyAudit(view, "startup")
		e.TenantID, e.ActorType, e.ActorID = tenantID, audit.ActorSystem, "system"
		return s.audit.Record(ctx, q, e)
	})
}
