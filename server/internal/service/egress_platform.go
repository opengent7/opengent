package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	// 收紧类变更超时后回退最小策略，仍失败则停止实例（fail-closed）。
	PlatformEgressTightenDeadline = 60 * time.Second
	PlatformEgressRetryInterval   = 10 * time.Second
	platformEgressCallTimeout     = 20 * time.Second
)

const (
	WarningEgressPolicyFallback   = "egress_policy_fallback"
	WarningEgressPolicyUnenforced = "egress_policy_unenforced"
)

type PlatformEgressDriver interface {
	EgressSpecOf(driver string) (provider.EgressSpec, bool)
	ApplyEgress(ctx context.Context, inst provider.Instance, policy provider.NativeEgress) error
}

func (s *EgressService) SetPlatformEgress(d PlatformEgressDriver, addrs func(entry string) (PlatformAddrs, error)) {
	s.platformDriver, s.platformAddrs = d, addrs
}

func (a PlatformAddrs) List() []string {
	var out []string
	for _, v := range []string{a.Enroll, a.Hub, a.Credential} {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// 不含平台隐式端点：平台地址由翻译单独放行，对象存储经实例隧道访问。
func (s *EgressService) instanceEgressRules(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, now time.Time) ([]egress.Rule, error) {
	projects := []string{}
	if projectID != "" {
		projects = append(projects, projectID)
	}
	rows, err := q.ListEgressRulesForProjects(ctx, sqlc.ListEgressRulesForProjectsParams{TenantID: tenantID, ProjectIds: projects})
	if err != nil {
		return nil, err
	}
	presets, err := s.presetDomains(ctx, q, tenantID)
	if err != nil {
		return nil, err
	}
	var domains []string
	for _, p := range presets {
		if p.Enabled {
			domains = append(domains, p.Domains...)
		}
	}
	var rules []domain.EgressRule
	for _, r := range rows {
		if !r.ProjectID.Valid || r.ProjectID.String == projectID {
			rules = append(rules, ruleFromRow(r))
		}
	}
	return domain.BuildEgressPolicy(rules, domains, now).Rules, nil
}

type PlatformEgressTranslation struct {
	Spec      provider.EgressSpec
	Supported bool
	Policy    provider.NativeEgress
	Losses    []domain.EgressLoss
	Err       error
}

func (s *EgressService) TranslateForTarget(ctx context.Context, q *sqlc.Queries, tenantID, projectID, driver, entry string) (PlatformEgressTranslation, error) {
	var out PlatformEgressTranslation
	if s.platformDriver == nil {
		return out, nil
	}
	spec, ok := s.platformDriver.EgressSpecOf(driver)
	if !ok {
		return out, nil
	}
	out.Spec, out.Supported = spec, true
	addrs, err := s.platformAddrList(entry)
	if err != nil {
		return out, err
	}
	rules, err := s.instanceEgressRules(ctx, q, tenantID, projectID, s.clock.Now())
	if err != nil {
		return out, err
	}
	out.Policy, out.Losses, out.Err = domain.TranslatePlatformEgress(rules, addrs, spec)
	return out, nil
}

func (s *EgressService) platformAddrList(entry string) ([]string, error) {
	if s.platformAddrs == nil {
		return nil, nil
	}
	a, err := s.platformAddrs(entry)
	if err != nil {
		return nil, err
	}
	return a.List(), nil
}

// 切回 tunnel 且曾下发过原生策略时返回最小策略，收回已放宽规则。
func (s *EgressService) PlatformEgressFor(ctx context.Context, inst provider.Instance, t sandbox.Target, spec provider.EgressSpec, addrs []string) (*provider.NativeEgress, error) {
	var out *provider.NativeEgress
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		if t.EgressMode != domain.SandboxEgressModePlatform {
			_, err := q.GetInstancePlatformEgress(ctx, sqlc.GetInstancePlatformEgressParams{TenantID: inst.TenantID, InstanceID: inst.ID})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			m := domain.MinimalPlatformEgress(addrs, spec)
			out = &m
			return nil
		}
		rules, err := s.instanceEgressRules(ctx, q, inst.TenantID, inst.ProjectID, s.clock.Now())
		if err != nil {
			return err
		}
		pol, _, err := domain.TranslatePlatformEgress(rules, addrs, spec)
		if err != nil {
			return err
		}
		out = &pol
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("platform egress policy for %s: %w", inst.ID, err)
	}
	return out, nil
}

func (s *EgressService) RecordPlatformEgress(ctx context.Context, inst provider.Instance, t sandbox.Target, pol provider.NativeEgress) error {
	if err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		return s.recordApplied(ctx, q, inst, t.EgressMode, pol)
	}); err != nil {
		return fmt.Errorf("record platform egress policy for %s: %w", inst.ID, err)
	}
	return nil
}

func (s *EgressService) recordApplied(ctx context.Context, q *sqlc.Queries, inst provider.Instance, mode string, pol provider.NativeEgress) error {
	if err := q.ClearInstanceEgressWarning(ctx, sqlc.ClearInstanceEgressWarningParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
		return err
	}
	if mode != domain.SandboxEgressModePlatform && pol.Minimal {
		return q.DeleteInstancePlatformEgress(ctx, sqlc.DeleteInstancePlatformEgressParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	}
	raw, err := json.Marshal(pol)
	if err != nil {
		return err
	}
	return q.RecordInstancePlatformEgressApplied(ctx, sqlc.RecordInstancePlatformEgressAppliedParams{
		InstanceID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, TargetID: inst.TargetID,
		AppliedPolicy: raw, AppliedDigest: pol.Digest(), AppliedAt: ts(s.clock.Now()),
	})
}

func (s *EgressService) SyncEgressRetry(ctx context.Context, now time.Time) (time.Duration, error) {
	err := s.SyncEgress(ctx, now)
	retry, perr := s.syncPlatformEgress(ctx, now)
	if retry {
		return PlatformEgressRetryInterval, errors.Join(err, perr)
	}
	return 0, errors.Join(err, perr)
}

func (s *EgressService) syncPlatformEgress(ctx context.Context, now time.Time) (bool, error) {
	if s.platformDriver == nil {
		return false, nil
	}
	var rows []sqlc.ListPlatformEgressInstancesRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListPlatformEgressInstances(ctx)
		return err
	}); err != nil {
		return false, fmt.Errorf("list platform egress instances: %w", err)
	}
	retry := false
	for _, r := range rows {
		again, err := s.syncPlatformInstance(ctx, r, now)
		if err != nil {
			s.logger.WarnContext(ctx, "platform egress sync failed", "tenant_id", r.TenantID, "instance_id", r.ID, "error", err)
		}
		retry = retry || again
	}
	return retry, nil
}

// 调和状态机：摘要未变清除待更新；已暂停沙箱留待恢复时 Ensure 下发；放宽失败等下轮重试。
// 收紧失败 60s 内每 10s 重试，超时回退最小策略（告警+审计+通知），最小策略也失败则停止实例。
func (s *EgressService) syncPlatformInstance(ctx context.Context, r sqlc.ListPlatformEgressInstancesRow, now time.Time) (bool, error) {
	inst := provider.Instance{ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID, TargetID: r.TargetID}
	var (
		driver    string
		state     *sqlc.InstancePlatformEgress
		rules     []egress.Rule
		applied   provider.NativeEgress
		haveState bool
	)
	err := s.store.WithScope(ctx, store.Scope{TenantID: r.TenantID}, func(q *sqlc.Queries) error {
		cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: r.TenantID, TargetID: r.TargetID})
		if err != nil {
			return err
		}
		driver = cfg.Driver
		st, err := q.GetInstancePlatformEgress(ctx, sqlc.GetInstancePlatformEgressParams{TenantID: r.TenantID, InstanceID: r.ID})
		switch {
		case err == nil:
			state, haveState = &st, true
			_ = json.Unmarshal(st.AppliedPolicy, &applied)
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if r.EgressMode == domain.SandboxEgressModePlatform {
			rules, err = s.instanceEgressRules(ctx, q, r.TenantID, r.ProjectID, now)
		}
		return err
	})
	if err != nil {
		return false, err
	}
	spec, ok := s.platformDriver.EgressSpecOf(driver)
	if !ok {
		return false, fmt.Errorf("sandbox driver %s cannot apply a platform egress policy", driver)
	}
	addrs, err := s.platformAddrList(r.PlatformEntry)
	if err != nil {
		return false, err
	}
	desired := domain.MinimalPlatformEgress(addrs, spec)
	var translateErr error
	if r.EgressMode == domain.SandboxEgressModePlatform {
		pol, _, terr := domain.TranslatePlatformEgress(rules, addrs, spec)
		if terr == nil {
			desired = pol
		} else {
			// 整个策略不能下发（例如超过平台上限）：按收紧处理，下发最小策略。
			translateErr = terr
		}
	}
	digest := desired.Digest()
	if haveState && state.AppliedDigest == digest {
		if state.PendingDigest != "" || (r.EgressMode != domain.SandboxEgressModePlatform && desired.Minimal) {
			return false, s.withTenant(ctx, r.TenantID, func(q *sqlc.Queries) error {
				return s.recordApplied(ctx, q, inst, r.EgressMode, desired)
			})
		}
		return false, nil
	}
	if !haveState {
		// 没有记录的实例是以 tunnel 方式创建的沙箱：当前只放行平台地址。
		applied = domain.MinimalPlatformEgress(addrs, spec)
	}
	tightening := translateErr != nil || desired.Tightens(applied)
	applyErr := s.applyPlatformEgress(ctx, inst, desired)
	switch {
	case applyErr == nil:
		if translateErr != nil {
			s.logger.WarnContext(ctx, "platform egress policy cannot be applied; only platform addresses are allowed",
				"instance_id", inst.ID, "error", translateErr)
		}
		return false, s.withTenant(ctx, r.TenantID, func(q *sqlc.Queries) error {
			return s.recordApplied(ctx, q, inst, r.EgressMode, desired)
		})
	case errors.Is(applyErr, sandbox.ErrNoRunningSandbox):
		return false, nil
	}
	since := now
	if haveState && state.PendingDigest == digest && state.PendingSince.Valid {
		since = state.PendingSince.Time
	}
	if err := s.withTenant(ctx, r.TenantID, func(q *sqlc.Queries) error {
		return q.RecordInstancePlatformEgressFailure(ctx, sqlc.RecordInstancePlatformEgressFailureParams{
			InstanceID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, TargetID: inst.TargetID,
			PendingDigest: digest, FailedAt: ts(now), LastError: truncate(applyErr.Error(), 1000),
		})
	}); err != nil {
		return false, err
	}
	if !tightening {
		s.logger.WarnContext(ctx, "platform egress policy update failed; retrying", "instance_id", inst.ID, "error", applyErr)
		return false, nil
	}
	if now.Sub(since) < PlatformEgressTightenDeadline {
		s.logger.WarnContext(ctx, "tightening the platform egress policy failed; retrying", "instance_id", inst.ID,
			"pending_since", since, "error", applyErr)
		return true, nil
	}
	if desired.Minimal {
		return false, s.stopUnenforced(ctx, inst, applyErr, now)
	}
	minimal := domain.MinimalPlatformEgress(addrs, spec)
	if err := s.applyPlatformEgress(ctx, inst, minimal); err != nil {
		if errors.Is(err, sandbox.ErrNoRunningSandbox) {
			return false, nil
		}
		return false, s.stopUnenforced(ctx, inst, err, now)
	}
	return false, s.fallBack(ctx, inst, r.EgressMode, minimal, applyErr, now)
}

func (s *EgressService) withTenant(ctx context.Context, tenantID string, fn func(q *sqlc.Queries) error) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, fn)
}

func (s *EgressService) applyPlatformEgress(ctx context.Context, inst provider.Instance, pol provider.NativeEgress) error {
	cctx, cancel := context.WithTimeout(ctx, platformEgressCallTimeout)
	defer cancel()
	return s.platformDriver.ApplyEgress(cctx, inst, pol)
}

func (s *EgressService) fallBack(ctx context.Context, inst provider.Instance, mode string, minimal provider.NativeEgress, cause error, now time.Time) error {
	s.logger.WarnContext(ctx, "platform egress policy fell back to platform addresses only", "instance_id", inst.ID, "error", cause)
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if err != nil {
			return err
		}
		raw, err := json.Marshal(minimal)
		if err != nil {
			return err
		}
		if err := q.RecordInstancePlatformEgressApplied(ctx, sqlc.RecordInstancePlatformEgressAppliedParams{
			InstanceID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, TargetID: inst.TargetID,
			AppliedPolicy: raw, AppliedDigest: minimal.Digest(), AppliedAt: ts(now),
		}); err != nil {
			return err
		}
		if err := s.warnEgress(ctx, q, cur, WarningEgressPolicyFallback, domain.EgressWarningReasonTightenTimeout, now); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "fallbackPlatformEgress",
			ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"target_id": inst.TargetID, "egress_mode": mode, "reason": "tighten_timeout"},
		}); err != nil {
			return err
		}
		return s.notifyEgress(ctx, q, cur, "egress_policy_fallback", false, now)
	})
}

func (s *EgressService) stopUnenforced(ctx context.Context, inst provider.Instance, cause error, now time.Time) error {
	s.logger.ErrorContext(ctx, "platform egress policy cannot be enforced; stopping the instance", "instance_id", inst.ID, "error", cause)
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.State != string(domain.StateRunning) {
			return nil
		}
		op, _, err := lifecycle.BeginStop(ctx, q, tx, s.queue, cur, lifecycle.Actor{System: true}, "")
		if errors.Is(err, domain.ErrOperationInProgress) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.warnEgress(ctx, q, cur, WarningEgressPolicyUnenforced, domain.EgressWarningReasonMinimalFailed, now); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "stopInstance",
			ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"reason": WarningEgressPolicyUnenforced, "operation_id": op.ID, "target_id": inst.TargetID},
		}); err != nil {
			return err
		}
		return s.notifyEgress(ctx, q, cur, "egress_policy_unenforced", true, now)
	})
}

func (s *EgressService) warnEgress(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, code, reason string, now time.Time) error {
	if err := q.SetInstanceEgressWarning(ctx, sqlc.SetInstanceEgressWarningParams{
		TenantID: inst.TenantID, ID: inst.ID, EgressWarning: domain.MarshalEgressWarning(domain.InstanceEgressWarning{
			Code: code, Reason: reason, TargetID: inst.TargetID.String, OccurredAt: now,
		}),
	}); err != nil {
		return err
	}
	return lifecycle.EmitInstanceWarning(ctx, q, inst, map[string]any{"code": code, "reason": reason, "target_id": inst.TargetID.String})
}

func (s *EgressService) notifyEgress(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, key string, owner bool, now time.Time) error {
	if s.notifier == nil {
		return nil
	}
	type recipient struct{ id, locale string }
	var to []recipient
	admins, err := q.ListTenantAdminContacts(ctx, inst.TenantID)
	if err != nil {
		return err
	}
	for _, a := range admins {
		to = append(to, recipient{id: a.ID, locale: a.Locale.String})
	}
	if owner && !slices.ContainsFunc(to, func(r recipient) bool { return r.id == inst.OwnerID }) {
		u, err := q.GetUser(ctx, inst.OwnerID)
		if err != nil {
			return err
		}
		to = append(to, recipient{id: u.ID, locale: u.Locale.String})
	}
	ref, err := json.Marshal(map[string]string{"instance_id": inst.ID, "target_id": inst.TargetID.String})
	if err != nil {
		return err
	}
	for _, r := range to {
		title, body, err := s.notifier.Render(key, i18n.Resolve(r.locale), map[string]any{"Instance": inst.Name})
		if err != nil {
			return err
		}
		if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
			ID: ids.New(ids.Notification), UserID: r.id, TenantID: text(inst.TenantID), Type: "instance." + key,
			Title: title, Body: body, Data: ref, CreatedAt: ts(now),
		}); err != nil {
			return err
		}
	}
	return nil
}
