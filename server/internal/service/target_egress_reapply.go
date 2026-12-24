package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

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
	InstanceID     string
	Name           string
	State          string
	Status         string
	Message        string
	reconciliation string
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
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.manage(auditCtx, func(q *sqlc.Queries, _ tenantScope) error {
		return s.recordReapply(auditCtx, q, cfg, insts, view, "manual")
	}); err != nil {
		return nil, err
	}
	return view, nil
}

func (s *TargetService) recordReapply(ctx context.Context, q *sqlc.Queries, cfg sqlc.TargetSandboxConfig, insts []sqlc.AgentInstance, v *EgressReapplyView, trigger string) error {
	reconciled := map[string]string{}
	applied := []string{}
	for i := range v.Results {
		r := &v.Results[i]
		if r.reconciliation != "" {
			reconciled[r.InstanceID] = r.reconciliation
		}
		if r.Status != EgressReapplyApplied {
			continue
		}
		expected := egressReplay{cfg, insts[i]}
		current, err := expected.load(ctx, q)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err != nil || !expected.matches(current) {
			r.Status, r.Message = EgressReapplyFailed, errEgressReplayChanged.Error()
			continue
		}
		applied = append(applied, r.InstanceID)
	}
	e := audit.Entry{
		Action: "reapplyTargetSandboxEgress", ResourceType: "target", ResourceID: v.TargetID,
		Params: map[string]any{
			"driver": v.Driver, "supported": v.Supported, "trigger": trigger, "counts": v.counts(), "applied_instance_ids": applied,
			"configuration_revision": cfg.ConfigurationRevision, "reconciliation": reconciled,
		},
	}
	if trigger == "startup" {
		e.TenantID, e.ActorType, e.ActorID = cfg.TenantID, audit.ActorSystem, "system"
	}
	return s.audit.Record(ctx, q, e)
}

func (s *TargetService) reapply(ctx context.Context, cfg sqlc.TargetSandboxConfig, insts []sqlc.AgentInstance) *EgressReapplyView {
	view := &EgressReapplyView{TargetID: cfg.TargetID, Driver: cfg.Driver, Results: make([]EgressReapplyResult, len(insts))}
	for i, inst := range insts {
		view.Results[i] = EgressReapplyResult{InstanceID: inst.ID, Name: inst.Name, State: inst.State, Status: EgressReapplyUnsupported}
	}
	driver, _ := s.sandboxDriver(cfg.Driver)
	ra, ok := driver.(sandbox.TunnelEgressReapplier)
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
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(egressReapplyConcurrency)
	for i, inst := range insts {
		g.Go(func() error {
			s.reapplyOne(gctx, ra, egressReplay{cfg, inst}, &view.Results[i])
			return nil
		})
	}
	_ = g.Wait()
	return view
}

var errEgressReplayChanged = errors.New("sandbox configuration or running instance changed during egress reapply")

type egressReplay struct {
	cfg  sqlc.TargetSandboxConfig
	inst sqlc.AgentInstance
}

func (r egressReplay) load(ctx context.Context, q *sqlc.Queries) (egressReplay, error) {
	cfg, err := q.GetTargetSandboxConfigForUpdate(ctx, sqlc.GetTargetSandboxConfigForUpdateParams{TenantID: r.cfg.TenantID, TargetID: r.cfg.TargetID})
	if err != nil {
		return egressReplay{}, err
	}
	inst, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: r.cfg.TenantID, ID: r.inst.ID})
	return egressReplay{cfg, inst}, err
}

func (r egressReplay) sameRun(next egressReplay) bool {
	a, b := r.inst, next.inst
	return r.cfg.TenantID == next.cfg.TenantID && r.cfg.TargetID == next.cfg.TargetID && r.cfg.Driver == next.cfg.Driver &&
		a.TenantID == r.cfg.TenantID && a.TargetID.Valid && a.TargetID.String == r.cfg.TargetID &&
		a.ID == b.ID && a.TenantID == b.TenantID && a.TargetID == b.TargetID && a.OwnerID == b.OwnerID && a.ProjectID == b.ProjectID &&
		a.State == string(domain.StateRunning) && a.State == b.State && a.DesiredState == "running" && a.DesiredState == b.DesiredState &&
		a.StateChangedAt == b.StateChangedAt && a.RuntimeRunOpID == b.RuntimeRunOpID && a.LastEnsureOpID == b.LastEnsureOpID && a.DataGeneration == b.DataGeneration
}

func (r egressReplay) matches(next egressReplay) bool {
	return r.sameRun(next) && next.cfg.EgressMode == r.cfg.EgressMode &&
		next.cfg.ConfigurationRevision == r.cfg.ConfigurationRevision && next.inst.PlatformEntry == r.inst.PlatformEntry
}

func (s *TargetService) currentReplay(ctx context.Context, r egressReplay) (egressReplay, error) {
	var current egressReplay
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: r.cfg.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		current, err = r.load(ctx, q)
		return err
	})
	return current, err
}

func (s *TargetService) dispatchReplay(ctx context.Context, ra sandbox.TunnelEgressReapplier, r egressReplay) (bool, error) {
	check := func(ctx context.Context) error {
		current, err := s.currentReplay(ctx, r)
		if err != nil {
			return err
		}
		if !r.matches(current) {
			return errEgressReplayChanged
		}
		return ctx.Err()
	}
	addrs, err := s.install.PlatformEntry(r.inst.PlatformEntry.String)
	if err != nil {
		return false, err
	}
	if checker, ok := ra.(sandbox.TargetEgressReapplyChecker); ok && !checker.SupportsTunnelEgressReapply(sandboxConfigTarget(r.cfg, "")) {
		return false, sandbox.ErrEgressReapplyUnsupported
	}
	if err := check(ctx); err != nil {
		return false, err
	}
	t, err := s.decryptedTarget(r.cfg)
	if err != nil {
		return false, err
	}
	inst := provider.Instance{ID: r.inst.ID, TenantID: r.inst.TenantID, ProjectID: r.inst.ProjectID, TargetID: r.cfg.TargetID, DataClass: r.inst.DataClass}
	if t.EgressMode == domain.SandboxEgressModePlatform {
		pins, ok := ra.(sandbox.PlatformPinRefresher)
		if !ok {
			return false, sandbox.ErrEgressReapplyUnsupported
		}
		return true, pins.RefreshPlatformPins(ctx, t, inst, addrs.List(), check)
	}
	if checked, ok := ra.(sandbox.CheckedTunnelEgressReapplier); ok {
		return true, checked.ReapplyTunnelEgressChecked(ctx, t, inst, addrs.List(), check)
	}
	return true, ra.ReapplyTunnelEgress(ctx, t, inst, addrs.List())
}

func (s *TargetService) reapplyOne(ctx context.Context, ra sandbox.TunnelEgressReapplier, r egressReplay, result *EgressReapplyResult) {
	if r.inst.State != string(domain.StateRunning) || r.inst.DesiredState != "running" {
		result.Status = EgressReapplyNotRunning
		return
	}
	result.Status, result.Message = EgressReapplyFailed, "sandbox egress reapply failed"
	if r.cfg.EgressMode != domain.SandboxEgressModeTunnel {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, egressReapplyTimeout)
	dispatched, err := s.dispatchReplay(callCtx, ra, r)
	cancel()
	switch {
	case errors.Is(err, sandbox.ErrNoRunningSandbox):
		result.Status, result.Message = EgressReapplyNotRunning, ""
		return
	case errors.Is(err, sandbox.ErrEgressReapplyUnsupported):
		result.Status, result.Message = EgressReapplyUnsupported, sandbox.ErrEgressReapplyUnsupported.Error()
		return
	}
	if !dispatched {
		if errors.Is(err, errEgressReplayChanged) {
			result.Message = err.Error()
		}
		return
	}
	repairCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), egressReapplyTimeout)
	defer stop()
	current, readErr := s.currentReplay(repairCtx, r)
	if readErr != nil {
		if !errors.Is(readErr, pgx.ErrNoRows) {
			result.reconciliation = s.forceReplaySync(repairCtx, r)
		}
		return
	}
	if r.matches(current) {
		if err == nil {
			result.Status, result.Message = EgressReapplyApplied, ""
		}
		return
	}
	result.Message = errEgressReplayChanged.Error()
	if !r.sameRun(current) {
		return
	}
	result.reconciliation = s.reconcileReplay(repairCtx, ra, r, current)
}

func (s *TargetService) reconcileReplay(ctx context.Context, ra sandbox.TunnelEgressReapplier, previous, r egressReplay) string {
	for range 2 {
		var err error
		var outcome string
		switch r.cfg.EgressMode {
		case domain.SandboxEgressModeTunnel:
			_, err = s.dispatchReplay(ctx, ra, r)
			if errors.Is(err, sandbox.ErrNoRunningSandbox) || errors.Is(err, sandbox.ErrEgressReapplyUnsupported) {
				return "failed"
			}
			outcome = "tunnel"
		case domain.SandboxEgressModePlatform:
			outcome = s.forceReplaySync(ctx, r)
			if _, ok := ra.(sandbox.PlatformPinRefresher); ok && previous.inst.PlatformEntry != r.inst.PlatformEntry {
				_, err = s.dispatchReplay(ctx, ra, r)
			}
			if outcome != "synced" {
				return outcome
			}
		default:
			return "failed"
		}
		current, readErr := s.currentReplay(ctx, r)
		if readErr != nil || !r.sameRun(current) {
			return "failed"
		}
		if r.matches(current) {
			if err == nil {
				return outcome
			}
			if r.cfg.EgressMode == domain.SandboxEgressModePlatform {
				return "failed"
			}
			break
		}
		previous, r = r, current
	}
	return s.forceReplaySync(ctx, r)
}

func (s *TargetService) forceReplaySync(ctx context.Context, r egressReplay) string {
	syncer, ok := s.egress.(lifecycle.PlatformInstanceEgressSyncer)
	if !ok {
		return "failed"
	}
	driver, _ := s.sandboxDriver(r.cfg.Driver)
	if _, ok := sandbox.AsEgressApplier(driver); !ok {
		return "failed"
	}
	now := s.clock.Now()
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: r.cfg.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		current, err := r.load(ctx, q)
		if err != nil {
			return err
		}
		if !r.sameRun(current) {
			return errEgressReplayChanged
		}
		r = current
		return q.InvalidateInstancePlatformEgressOnLeaseLoss(ctx, sqlc.InvalidateInstancePlatformEgressOnLeaseLossParams{
			TenantID: r.cfg.TenantID, TargetID: r.cfg.TargetID, InstanceID: r.inst.ID, Now: ts(now),
			PendingDigest: "stale-tunnel-reapply", LastError: errEgressReplayChanged.Error(),
		})
	})
	if err != nil {
		return "failed"
	}
	retry, err := syncer.SyncPlatformEgressInstance(ctx, r.cfg.TenantID, r.inst.ID, now, true)
	if err == nil && retry == 0 {
		var applied bool
		err = s.store.WithScope(ctx, store.Scope{TenantID: r.cfg.TenantID}, func(q *sqlc.Queries) error {
			state, err := q.GetInstancePlatformEgress(ctx, sqlc.GetInstancePlatformEgressParams{TenantID: r.cfg.TenantID, InstanceID: r.inst.ID})
			if errors.Is(err, pgx.ErrNoRows) && r.cfg.EgressMode == domain.SandboxEgressModeTunnel {
				applied = true
				return nil
			}
			applied = state.TargetID == r.cfg.TargetID && state.PendingDigest == "" && state.AppliedDigest != ""
			return err
		})
		if err == nil && applied {
			return "synced"
		}
	}
	if s.queue != nil {
		if err := s.queue.EnqueuePlatformEgressSyncNow(ctx); err != nil {
			s.log().WarnContext(ctx, "schedule sandbox egress reconciliation", "instance_id", r.inst.ID, "error", err)
		}
	}
	return "pending"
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
		driver, _ := s.sandboxDriver(tr.Driver)
		if _, ok := driver.(sandbox.TunnelEgressReapplier); !ok {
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
	driver, _ := s.sandboxDriver(cfg.Driver)
	if checker, hasChecker := driver.(sandbox.TargetEgressReapplyChecker); hasChecker && !checker.SupportsTunnelEgressReapply(sandboxConfigTarget(cfg, "")) {
		return nil
	}
	view := s.reapply(ctx, cfg, insts)
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.store.WithScope(auditCtx, scope, func(q *sqlc.Queries) error {
		return s.recordReapply(auditCtx, q, cfg, insts, view, "startup")
	})
}
