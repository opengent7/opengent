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

// 重新下发 tunnel 方式的出站规则（D-084，确认事项 106）。tunnel 方式的规则在沙箱创建时确定，恢复时不重新下发：M7-1 修复前
// 创建的 E2B 沙箱仍按域名放行平台地址，`8.8.8.8` 因此对实例放开。租户管理员可以对沙箱目标发起一次重新下发，把已有沙箱的规则
// 换成当前的（只按 IP 放行平台地址）；平台设置 egress_reapply_on_startup 打开时控制面启动后自动对全部 tunnel 目标做一次。
// 驱动没有原地更新的接口（sandbox.TunnelEgressReapplier）时报告 unsupported，这些实例需要重建。

// 每个实例的结果。
const (
	// EgressReapplyApplied 表示已将当前出站规则下发到实例。
	EgressReapplyApplied = "applied"
	// EgressReapplyNotRunning 表示沙箱尚未运行，需要运行后再次下发。
	EgressReapplyNotRunning = "not_running"
	// EgressReapplyUnsupported 表示驱动不支持原地更新，实例需要重建。
	EgressReapplyUnsupported = "unsupported"
	// EgressReapplyFailed 表示下发失败，具体原因保存在结果的 Message 中。
	EgressReapplyFailed = "failed"
)

// egressReapplyConcurrency / egressReapplyTimeout 是同时处理的实例数与单个实例的上限（每个实例几次平台调用）。
const (
	egressReapplyConcurrency = 4
	egressReapplyTimeout     = 90 * time.Second
)

// EgressReapplyResult 是一个实例的重新下发结果。
type EgressReapplyResult struct {
	InstanceID string
	Name       string
	State      string
	// Status 是 applied / not_running（沙箱没有在运行，下次运行时再做一次）/ unsupported（需要重建）/ failed。
	Status string
	// Message 是失败原因（不含凭据）。
	Message string
}

// EgressReapplyView 是一次重新下发的结果。
type EgressReapplyView struct {
	TargetID  string
	Driver    string
	Supported bool
	Results   []EgressReapplyResult
}

// counts 汇总各结果的实例数（审计参数）。
func (v EgressReapplyView) counts() map[string]int {
	out := map[string]int{EgressReapplyApplied: 0, EgressReapplyNotRunning: 0, EgressReapplyUnsupported: 0, EgressReapplyFailed: 0}
	for _, r := range v.Results {
		out[r.Status]++
	}
	return out
}

// ReapplySandboxEgress 对沙箱目标上的已有沙箱重新下发 tunnel 方式的出站规则（租户管理员），返回逐个实例的结果并写审计
// reapplyTargetSandboxEgress。目标不存在或不可见为 404，不是沙箱目标为 INVALID_STATE；出站方式为 platform 的目标由出站
// 同步任务调和，返回 INVALID_STATE（details.reason=egress_mode_platform）。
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

// reapply 逐个实例重新下发（不在事务中：每个实例是几次平台调用）。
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

// decryptedTarget 解密目标的 API Key 并组装驱动使用的目标。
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

// ReapplyEgressOnStartup 在平台设置 egress_reapply_on_startup 打开时，对所有 tunnel 方式沙箱目标上的已有沙箱重新下发一次
// 出站规则（控制面启动后调用；多副本各做一次也无妨：下发是幂等的整体替换）。驱动不支持的目标跳过；每个目标写一条系统审计。
// 单个目标的失败只记录日志。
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
	view := s.reapply(ctx, cfg, insts)
	return s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		e := reapplyAudit(view, "startup")
		e.TenantID, e.ActorType, e.ActorID = tenantID, audit.ActorSystem, "system"
		return s.audit.Record(ctx, q, e)
	})
}
