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

// egress=platform（M7-6，plan-m7-sandbox-drivers.md 第五节）的同步与失败收紧。
const (
	// PlatformEgressTightenDeadline 是收紧类变更的生效期限：首次下发失败后按 PlatformEgressRetryInterval 重试，到期仍失败则
	// 下发只放行平台地址的最小策略，最小策略也失败则停止实例。
	PlatformEgressTightenDeadline = 60 * time.Second
	// PlatformEgressRetryInterval 是收紧失败后的重试间隔（出站同步任务延后这么久再次执行）。
	PlatformEgressRetryInterval = 10 * time.Second
	// platformEgressCallTimeout 是一次平台策略更新的上限。
	platformEgressCallTimeout = 20 * time.Second
)

// 实例警告代码（instance.warning；M7-6）。
const (
	// WarningEgressPolicyFallback 表示收紧后的策略 60 秒内没能下发到沙箱平台，已改为只放行平台地址（实例暂时只能经平台访问）。
	WarningEgressPolicyFallback = "egress_policy_fallback"
	// WarningEgressPolicyUnenforced 表示最小策略也没能下发，出站规则无法保证，实例已被停止。
	WarningEgressPolicyUnenforced = "egress_policy_unenforced"
)

// PlatformEgressDriver 是同步原生出站策略需要的沙箱平台能力（*sandbox.Router 满足）。
type PlatformEgressDriver interface {
	// EgressSpecOf 返回驱动能表达的出站规则；不支持原生出站策略时返回 false。
	EgressSpecOf(driver string) (provider.EgressSpec, bool)
	// ApplyEgress 替换运行中实例的原生出站策略，失败时保留错误供收紧调和处理。
	ApplyEgress(ctx context.Context, inst provider.Instance, policy provider.NativeEgress) error
}

// SetPlatformEgress 设置原生出站策略的下发通道与平台地址（应用组装时注入；为空时不同步 platform 目标）。
func (s *EgressService) SetPlatformEgress(d PlatformEgressDriver, addrs func(entry string) (PlatformAddrs, error)) {
	s.platformDriver, s.platformAddrs = d, addrs
}

// List 返回非空的平台地址（顺序与 sandbox.PlatformAddrs 一致）。
func (a PlatformAddrs) List() []string {
	var out []string
	for _, v := range []string{a.Enroll, a.Hub, a.Credential} {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// instanceEgressRules 返回实例所在项目适用的出站规则（租户级 + 项目级 + 启用的预设，去掉过期规则；不含平台为实例隐式放行
// 的端点：平台地址由翻译单独放行，对象存储经实例隧道访问）。projectID 为空时只有租户级规则与预设。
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

// PlatformEgressTranslation 是一次翻译的结果（机器详情与选择出站方式时展示）。
type PlatformEgressTranslation struct {
	Spec      provider.EgressSpec
	Supported bool
	Policy    provider.NativeEgress
	Losses    []domain.EgressLoss
	// Err 是整个策略不能下发的原因（domain.ErrEgressPolicyTooLarge、domain.ErrEgressRedLineUnenforceable），为 nil 表示可以下发。
	Err error
}

// TranslateForTarget 用租户级规则与预设（projectID 非空时加上该项目的规则）翻译目标驱动的原生策略（在调用方的租户作用域
// 事务中执行）。驱动不支持原生策略时 Supported 为 false。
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

// PlatformEgressFor 计算实例本次启动的原生出站策略（sandbox.Router.Egress）：目标为 platform 时为翻译结果（失败时不启动）；
// 目标为 tunnel 而实例此前下发过原生策略时为只放行平台地址的最小策略（收回放宽的规则）；其余为 nil。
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

// RecordPlatformEgress 记录随 Ensure 成功下发的策略（sandbox.Router.EgressApplied）：目标为 tunnel 而下发的是最小策略时删除
// 记录（之后不再同步）。
func (s *EgressService) RecordPlatformEgress(ctx context.Context, inst provider.Instance, t sandbox.Target, pol provider.NativeEgress) error {
	if err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		return s.recordApplied(ctx, q, inst, t.EgressMode, pol)
	}); err != nil {
		return fmt.Errorf("record platform egress policy for %s: %w", inst.ID, err)
	}
	return nil
}

func (s *EgressService) recordApplied(ctx context.Context, q *sqlc.Queries, inst provider.Instance, mode string, pol provider.NativeEgress) error {
	// 策略重新下发成功：清除保存在实例上的出站策略警告（第 117 项）。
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

// SyncEgressRetry 实现 lifecycle.EgressRetrySyncer：同 SyncEgress，另外在有收紧类变更下发失败、需要在 60 秒期限内重试时
// 返回重试间隔（出站同步任务延后这么久再次执行）。
func (s *EgressService) SyncEgressRetry(ctx context.Context, now time.Time) (time.Duration, error) {
	err := s.SyncEgress(ctx, now)
	retry, perr := s.syncPlatformEgress(ctx, now)
	if retry {
		return PlatformEgressRetryInterval, errors.Join(err, perr)
	}
	return 0, errors.Join(err, perr)
}

// syncPlatformEgress 为原生出站策略的实例计算策略，与上次成功下发的不同时下发（M7-6，plan 5.5；幂等调和）。单个实例的失败
// 只记录日志与状态。返回是否有收紧类变更需要在期限内重试。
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

// syncPlatformInstance 调和一个实例。状态机：
//   - 目标策略与上次成功下发的摘要相同：清除未完成的更新（目标为 tunnel 且已是最小策略时删除记录）。
//   - 下发成功：记录。实例没有运行中的沙箱（已暂停）：不处理，恢复时由 Ensure 下发。
//   - 下发失败且是放宽：只记录与告警，下一个周期重试。
//   - 下发失败且是收紧：记录第一次失败的时间，60 秒内每 10 秒重试；到期后下发最小策略（成功即实例警告
//     egress_policy_fallback、审计、通知租户管理员，之后照常重试目标策略）；最小策略也失败则停止实例（实例警告
//     egress_policy_unenforced、审计、通知租户管理员与所有者）。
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
		// 目标本身就是最小策略（目标改回 tunnel 或翻译失败）：没有更窄的回退。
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

// fallBack 记录已下发的最小策略，并发出实例警告、写审计、通知租户管理员（目标策略之后照常重试，下发成功即恢复）。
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

// stopUnenforced 停止出站规则无法保证的实例：系统发起的停止操作、实例警告、审计，并通知租户管理员与所有者。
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
			// 另一个变更类操作正在进行（例如停止或重启）：下一次同步再判断。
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

// warnEgress 发出出站策略的实例警告，并保存在实例的 egress_warning 上（第 117 项，与 image_warning 相同）：离线的客户端与
// 不能读审计的角色也能看到原因，策略重新下发成功时清除（recordApplied）。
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

// notifyEgress 通知租户管理员（owner 为 true 时另外通知实例所有者）。通知只含实例名与 ID。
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
