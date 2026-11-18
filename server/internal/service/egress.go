package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// NodeSender 向节点发送控制消息（*lifecycle.Controller 满足）。
type NodeSender interface {
	// SendControl 经已连接的节点隧道下发控制消息；节点不可达时返回错误。
	SendControl(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error
}

// EgressService 维护出站规则与内置预设，并把各节点的出站策略下发给 Node Agent（需求文档 §8.6.7；M1b N2 / N3）。
type EgressService struct {
	store    Store
	audit    *audit.Recorder
	clock    clock.Clock
	queue    *lifecycle.Queue
	nodes    NodeSender
	notifier *notify.Notifier
	logger   *slog.Logger
	// platform 是平台为所有实例隐式放行的规则（对象存储等，M2 S4）。
	platform []domain.EgressRule
	// substitution 表示平台配置了模型凭据代换端点（D-057）：代换方式的供应商不进入"模型供应商"预设。
	substitution bool
	// npmRegistry 是 ACP Agent npm 制品的来源（"Agent 制品"预设，M6 A2）；为空时为 DefaultNPMRegistry。
	npmRegistry string
	// platformDriver 与 platformAddrs 用于 egress=platform 的沙箱目标（M7-6，egress_platform.go）；为空时不同步。
	platformDriver PlatformEgressDriver
	platformAddrs  func(entry string) (PlatformAddrs, error)
}

// SetAgentPackageRegistry 设置 ACP Agent npm 制品的来源（应用组装时注入，与 ACPDelivery 一致）。
func (s *EgressService) SetAgentPackageRegistry(registry string) { s.npmRegistry = registry }

// SetCredentialSubstitution 记录平台是否配置了模型凭据代换端点（应用组装时注入）。
func (s *EgressService) SetCredentialSubstitution(enabled bool) { s.substitution = enabled }

// SetPlatformRules 设置平台为所有实例隐式放行的规则（应用组装时注入）。
func (s *EgressService) SetPlatformRules(rules []domain.EgressRule) { s.platform = rules }

// NewEgressService 创建 EgressService。nodes 为 nil 时只维护规则、不下发；notifier 为 nil 时不发通知。
func NewEgressService(s Store, rec *audit.Recorder, c clock.Clock, q *lifecycle.Queue, nodes NodeSender, n *notify.Notifier, logger *slog.Logger) *EgressService {
	return &EgressService{store: s, audit: rec, clock: c, queue: q, nodes: nodes, notifier: n, logger: logger}
}

// EgressRuleInput 是新增规则的参数；ProjectID 为空表示租户级规则。
type EgressRuleInput struct {
	ProjectID   string
	Rule        domain.EgressRule
	Description string
}

func ruleFromRow(r sqlc.EgressRule) domain.EgressRule {
	out := domain.EgressRule{Domain: r.Domain, CIDR: r.Cidr, Ports: r.Ports, Action: r.Action}
	if r.ExpiresAt.Valid {
		at := r.ExpiresAt.Time.UTC()
		out.ExpiresAt = &at
	}
	return out
}

func egressRuleErr(err error) error {
	if errors.Is(err, domain.ErrEgressMetadata) {
		return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": "cidr", "reason": "metadata"})
	}
	var fe *domain.EgressFieldError
	if errors.As(err, &fe) {
		return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": fe.Field, "max": fe.Max})
	}
	return invalidArgument("rule", err)
}

// tenantAllowRules 返回租户级的规则（判断项目规则是否已被租户白名单覆盖）。
func tenantAllowRules(ctx context.Context, q *sqlc.Queries, tenantID string) ([]domain.EgressRule, error) {
	rows, err := q.ListEgressRules(ctx, sqlc.ListEgressRulesParams{TenantID: tenantID})
	if err != nil {
		return nil, err
	}
	out := make([]domain.EgressRule, 0, len(rows))
	for _, r := range rows {
		out = append(out, ruleFromRow(r))
	}
	return out, nil
}

// CreateRule 新增出站规则：租户级只允许租户管理员；项目级由项目管理员或租户管理员添加，项目管理员添加的放行规则
// 必须已被租户白名单覆盖，否则返回 EGRESS_APPROVAL_REQUIRED（改为提交申请，N4）。
func (s *EgressService) CreateRule(ctx context.Context, in EgressRuleInput) (EgressRuleView, error) {
	rule, err := in.Rule.Normalize()
	if err != nil {
		return EgressRuleView{}, egressRuleErr(err)
	}
	if err := domain.ValidateEgressRuleDescription(in.Description); err != nil {
		return EgressRuleView{}, egressRuleErr(err)
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return EgressRuleView{}, err
	}
	var out sqlc.EgressRule
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := s.authorizeRuleWrite(ctx, q, sc.TenantID, in.ProjectID, p, &rule); err != nil {
			return err
		}
		out, err = insertEgressRule(ctx, q, sc.TenantID, in.ProjectID, rule, in.Description, "manual", p.UserID)
		if err != nil {
			return err
		}
		if err := s.scheduleExpiry(ctx, tx, out); err != nil {
			return err
		}
		if err := s.changed(ctx, tx); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createEgressRule", ResourceType: "egress_rule", ResourceID: out.ID, Params: ruleParams(in.ProjectID, rule),
		})
	})
	if err != nil {
		return EgressRuleView{}, fmt.Errorf("create egress rule: %w", err)
	}
	return newEgressRuleView(out), nil
}

func ruleParams(projectID string, r domain.EgressRule) map[string]any {
	m := map[string]any{"project_id": projectID, "domain": r.Domain, "cidr": r.CIDR, "ports": r.Ports, "action": r.Action}
	if r.ExpiresAt != nil {
		m["expires_at"] = r.ExpiresAt.Format(time.RFC3339)
	}
	return m
}

func insertEgressRule(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, r domain.EgressRule, desc, source, userID string) (sqlc.EgressRule, error) {
	arg := sqlc.CreateEgressRuleParams{
		ID: ids.New(ids.EgressRule), TenantID: tenantID, Domain: r.Domain, Cidr: r.CIDR, Ports: r.Ports,
		Action: r.Action, Description: desc, Source: source, CreatedBy: userID,
	}
	if arg.Ports == nil {
		arg.Ports = []int32{}
	}
	if projectID != "" {
		arg.ProjectID = text(projectID)
	}
	if r.ExpiresAt != nil {
		arg.ExpiresAt = ts(*r.ExpiresAt)
	}
	return q.CreateEgressRule(ctx, arg)
}

// authorizeRuleWrite 校验写入权限（见 CreateRule）；项目不可见时 NOT_FOUND。
func (s *EgressService) authorizeRuleWrite(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, p authz.Principal, rule *domain.EgressRule) error {
	tenantAdmin := authz.CanTenant(p, authz.EgressManage) == nil
	if projectID == "" {
		return authz.CanTenant(p, authz.EgressManage)
	}
	if err := projectVisible(ctx, q, tenantID, projectID, p); err != nil {
		return err
	}
	if tenantAdmin {
		return nil
	}
	role, err := projectRole(ctx, q, tenantID, projectID, p.UserID)
	if err != nil {
		return err
	}
	if err := authz.CanProject(p, role, authz.ProjectUpdate); err != nil {
		return err
	}
	if rule == nil {
		return nil
	}
	allows, err := tenantAllowRules(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if !rule.CoveredBy(allows, s.clock.Now()) {
		return errs.New(errs.CodeEgressApprovalRequired, "this allow rule needs approval from a tenant admin").
			WithDetails(map[string]any{"private": rule.Private()})
	}
	return nil
}

// DeleteRule 删除出站规则（权限同新增）。
func (s *EgressService) DeleteRule(ctx context.Context, ruleID string) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		r, err := q.GetEgressRule(ctx, sqlc.GetEgressRuleParams{TenantID: sc.TenantID, ID: ruleID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("egress_rule")
		}
		if err != nil {
			return err
		}
		if err := s.authorizeRuleWrite(ctx, q, sc.TenantID, r.ProjectID.String, p, nil); err != nil {
			var e *errs.Error
			if r.ProjectID.Valid && errors.As(err, &e) && e.Code == errs.CodeNotFound {
				return errs.NotFound("egress_rule")
			}
			if !r.ProjectID.Valid {
				// 租户级规则：默认 PERMISSION_DENIED；租户开启 hide_tenant_egress_rules 时与不存在相同（第 197 项）。
				if hide, perr := hideTenantEgressRules(ctx, q, sc.TenantID); perr != nil {
					return perr
				} else if hide {
					return errs.NotFound("egress_rule")
				}
			}
			return err
		}
		if _, err := q.DeleteEgressRule(ctx, sqlc.DeleteEgressRuleParams{TenantID: sc.TenantID, ID: ruleID}); err != nil {
			return err
		}
		if err := s.changed(ctx, tx); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteEgressRule", ResourceType: "egress_rule", ResourceID: ruleID,
			Params: ruleParams(r.ProjectID.String, ruleFromRow(r)),
		})
	})
	if err != nil {
		return fmt.Errorf("delete egress rule %s: %w", ruleID, err)
	}
	return nil
}

// ListRules 返回出站规则：projectID 为空时只有租户管理员可以查看（租户级与全部项目级）；否则为该项目适用的规则
// （租户级 + 该项目），项目成员可以查看。
func (s *EgressService) ListRules(ctx context.Context, projectID string) ([]EgressRuleView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var out []sqlc.EgressRule
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		arg := sqlc.ListEgressRulesParams{TenantID: sc.TenantID}
		if projectID == "" {
			if err := authz.CanTenant(p, authz.EgressManage); err != nil {
				return err
			}
			arg.IncludeProjects = true
		} else {
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
			arg.ProjectID = text(projectID)
		}
		if out, err = q.ListEgressRules(ctx, arg); err != nil || projectID == "" || authz.CanTenant(p, authz.EgressManage) == nil {
			return err
		}
		hide, err := hideTenantEgressRules(ctx, q, sc.TenantID)
		if err != nil || !hide {
			return err
		}
		out = slices.DeleteFunc(out, func(r sqlc.EgressRule) bool { return !r.ProjectID.Valid })
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list egress rules: %w", err)
	}
	return newEgressRuleViews(out), nil
}

// hideTenantEgressRules 读取租户安全策略 hide_tenant_egress_rules（第 197 项）。
func hideTenantEgressRules(ctx context.Context, q *sqlc.Queries, tenantID string) (bool, error) {
	pol, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil {
		return false, err
	}
	return pol.HideTenantEgressRules, nil
}

// EgressPresetView 是一个内置预设与其当前状态。
type EgressPresetView struct {
	Key     string
	Enabled bool
	Domains []string
}

// presetDomains 返回全部预设的启用状态与展开后的域名，调用方按 Enabled 决定是否放行。
// 模型供应商预设按租户已配置的供应商生成。
func (s *EgressService) presetDomains(ctx context.Context, q *sqlc.Queries, tenantID string) ([]EgressPresetView, error) {
	settings, err := q.ListEgressPresetSettings(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	enabled := map[string]bool{}
	for _, st := range settings {
		enabled[st.Preset] = st.Enabled
	}
	out := make([]EgressPresetView, 0, len(domain.EgressPresets))
	for _, preset := range domain.EgressPresets {
		v := EgressPresetView{Key: preset.Key, Enabled: true, Domains: slices.Clone(preset.Domains)}
		if e, ok := enabled[preset.Key]; ok {
			v.Enabled = e
		}
		if preset.Key == domain.PresetModelProviders {
			providers, err := q.ListModelProviderEndpoints(ctx, tenantID)
			if err != nil {
				return nil, err
			}
			for _, provider := range providers {
				// 代换方式的供应商只经 Gateway 访问，实例不需要直接访问它的地址（D-057）。
				if !domain.ModelProviderReachedDirectly(provider.CredentialMode, s.substitution) {
					continue
				}
				if d := domain.ModelProviderDomain(provider.Type, provider.BaseUrl); d != "" && !slices.Contains(v.Domains, d) {
					v.Domains = append(v.Domains, d)
				}
			}
		}
		if preset.Key == domain.PresetAgentPackages {
			if err := s.agentPackageDomains(ctx, q, tenantID, &v); err != nil {
				return nil, err
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// agentPackageDomains 把本租户已启用、有生效版本的 ACP Agent 的制品来源加入预设（npm 源或二进制下载地址的主机）。
func (s *EgressService) agentPackageDomains(ctx context.Context, q *sqlc.Queries, tenantID string, v *EgressPresetView) error {
	agents, err := tenantACPAgents(ctx, q, tenantID)
	if err != nil {
		return err
	}
	registry := s.npmRegistry
	if registry == "" {
		registry = DefaultNPMRegistry
	}
	for _, a := range agents {
		if !a.enabled || a.version == "" {
			continue
		}
		for _, d := range domain.AgentPackageDomains(a.packages, registry) {
			if !slices.Contains(v.Domains, d) {
				v.Domains = append(v.Domains, d)
			}
		}
	}
	return nil
}

// ListPresets 返回内置预设及其状态（租户成员可以查看）。
func (s *EgressService) ListPresets(ctx context.Context) ([]EgressPresetView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	var out []EgressPresetView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		out, err = s.presetDomains(ctx, q, sc.TenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list egress presets: %w", err)
	}
	return out, nil
}

// SetPreset 启用或停用内置预设（租户管理员）。
func (s *EgressService) SetPreset(ctx context.Context, key string, enabled bool) ([]EgressPresetView, error) {
	if !domain.EgressPresetKnown(key) {
		return nil, errs.NotFound("egress_preset")
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.EgressManage); err != nil {
		return nil, err
	}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.SetEgressPresetSetting(ctx, sqlc.SetEgressPresetSettingParams{
			TenantID: sc.TenantID, Preset: key, Enabled: enabled, UpdatedBy: p.UserID,
		}); err != nil {
			return err
		}
		if err := s.changed(ctx, tx); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setEgressPreset", ResourceType: "egress_preset", ResourceID: key, Params: map[string]any{"enabled": enabled},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("set egress preset %s: %w", key, err)
	}
	return s.ListPresets(ctx)
}

// scheduleExpiry 为临时规则安排到期前 1 天的提醒。
func (s *EgressService) scheduleExpiry(ctx context.Context, tx pgx.Tx, r sqlc.EgressRule) error {
	if s.queue == nil || !r.ExpiresAt.Valid {
		return nil
	}
	return s.queue.ScheduleEgressExpiryNotice(ctx, tx, r.TenantID, r.ID, r.ExpiresAt.Time, s.clock.Now())
}

// changed 在事务中安排一次出站策略下发（规则变更 60 秒内生效；没有队列时由周期任务补发）。
func (s *EgressService) changed(ctx context.Context, tx pgx.Tx) error {
	if s.queue == nil {
		return nil
	}
	return s.queue.EnqueueEgressSync(ctx, tx)
}

// egressInstanceStates 是需要出站策略的实例状态（占用或即将占用计算资源）。
func egressInstanceStates() []string { return domain.RunningStates() }

// nodeHeartbeatGrace 是节点视为在线的心跳间隔上限（与调度一致）。
const nodeHeartbeatGrace = 2 * time.Minute

// SyncEgress 为每个在线节点生成其上实例的出站策略，与上次下发的版本不同时发送（系统任务，平台作用域读取节点与实例，
// 各租户的规则在租户作用域内读取）。单个节点失败只记录日志。
func (s *EgressService) SyncEgress(ctx context.Context, now time.Time) error {
	if s.nodes == nil {
		return nil
	}
	var nodes []sqlc.ListEgressNodesRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		nodes, err = q.ListEgressNodes(ctx, ts(now.Add(-nodeHeartbeatGrace)))
		return err
	}); err != nil {
		return fmt.Errorf("list egress nodes: %w", err)
	}
	for _, n := range nodes {
		if err := s.syncNode(ctx, n, now); err != nil {
			s.logger.WarnContext(ctx, "egress policy sync failed", "node_id", n.ID, "error", err)
		}
	}
	return s.syncTunnelInstances(ctx, now)
}

// syncTunnelInstances 为经实例主动隧道出站的实例下发策略（D-061）：每个实例一份只含本实例的策略，经 SendControl
// 发到持有其隧道会话的 Gateway（Hub 截下后交给出站执行）。每次同步都发送：Gateway 不持久化策略，重连或换副本后
// 由下一次同步补上；不在线的实例跳过。
func (s *EgressService) syncTunnelInstances(ctx context.Context, now time.Time) error {
	var rows []sqlc.ListTunnelEgressInstancesRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListTunnelEgressInstances(ctx, egressInstanceStates())
		return err
	}); err != nil {
		return fmt.Errorf("list tunnel egress instances: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	insts := make([]sqlc.ListNodeEgressInstancesRow, 0, len(rows))
	for _, r := range rows {
		insts = append(insts, sqlc.ListNodeEgressInstancesRow(r))
	}
	all, err := s.nodePolicy(ctx, insts, now)
	if err != nil {
		return err
	}
	for _, in := range all.GetInstances() {
		msg := &tunnelv1.EgressPolicy{
			Version: all.GetVersion(), Instances: []*tunnelv1.EgressInstance{in},
			Policies: map[string]*tunnelv1.EgressRules{in.GetPolicy(): all.GetPolicies()[in.GetPolicy()]},
		}
		if err := s.nodes.SendControl(ctx, in.GetInstanceId(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: msg}}); err != nil {
			s.logger.DebugContext(ctx, "egress policy not delivered to instance tunnel", "instance_id", in.GetInstanceId(), "error", err)
		}
	}
	return nil
}

func (s *EgressService) syncNode(ctx context.Context, n sqlc.ListEgressNodesRow, now time.Time) error {
	var insts []sqlc.ListNodeEgressInstancesRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		insts, err = q.ListNodeEgressInstances(ctx, sqlc.ListNodeEgressInstancesParams{NodeID: text(n.ID), States: egressInstanceStates()})
		return err
	}); err != nil {
		return err
	}
	msg, err := s.nodePolicy(ctx, insts, now)
	if err != nil {
		return err
	}
	if msg.Version == n.EgressPolicyHash {
		return nil
	}
	if err := s.nodes.SendControl(ctx, n.ID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: msg}}); err != nil {
		return fmt.Errorf("send egress policy: %w", err)
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: n.TenantID}, func(q *sqlc.Queries) error {
		return q.SetNodeEgressPolicyHash(ctx, sqlc.SetNodeEgressPolicyHashParams{TenantID: n.TenantID, ID: n.ID, EgressPolicyHash: msg.Version})
	})
}

// nodePolicy 生成节点的出站策略：每个"租户 / 项目"一份规则（租户级 + 项目级 + 启用的预设）。版本是内容摘要。
func (s *EgressService) nodePolicy(ctx context.Context, insts []sqlc.ListNodeEgressInstancesRow, now time.Time) (*tunnelv1.EgressPolicy, error) {
	msg := &tunnelv1.EgressPolicy{Policies: map[string]*tunnelv1.EgressRules{}}
	byTenant := map[string][]string{}
	for _, in := range insts {
		key := in.TenantID + "/" + in.ProjectID
		msg.Instances = append(msg.Instances, &tunnelv1.EgressInstance{
			InstanceId: in.ID, TenantId: in.TenantID, ProjectId: in.ProjectID, Policy: key,
		})
		if !slices.Contains(byTenant[in.TenantID], in.ProjectID) {
			byTenant[in.TenantID] = append(byTenant[in.TenantID], in.ProjectID)
		}
	}
	sort.Slice(msg.Instances, func(i, j int) bool { return msg.Instances[i].InstanceId < msg.Instances[j].InstanceId })
	for tenantID, projects := range byTenant {
		err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			rows, err := q.ListEgressRulesForProjects(ctx, sqlc.ListEgressRulesForProjectsParams{TenantID: tenantID, ProjectIds: projects})
			if err != nil {
				return err
			}
			presets, err := s.presetDomains(ctx, q, tenantID)
			if err != nil {
				return err
			}
			var domains []string
			for _, p := range presets {
				if p.Enabled {
					domains = append(domains, p.Domains...)
				}
			}
			for _, projectID := range projects {
				rules := slices.Clone(s.platform)
				for _, r := range rows {
					if !r.ProjectID.Valid || r.ProjectID.String == projectID {
						rules = append(rules, ruleFromRow(r))
					}
				}
				msg.Policies[tenantID+"/"+projectID] = policyProto(domain.BuildEgressPolicy(rules, domains, now))
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("egress policy for %s: %w", tenantID, err)
		}
	}
	raw, err := json.Marshal(struct {
		I any `json:"i"`
		P any `json:"p"`
	}{I: msg.Instances, P: sortedPolicies(msg.Policies)})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	msg.Version = hex.EncodeToString(sum[:16])
	return msg, nil
}

func sortedPolicies(m map[string]*tunnelv1.EgressRules) [][2]any {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([][2]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, [2]any{k, m[k]})
	}
	return out
}

func policyProto(p egress.Policy) *tunnelv1.EgressRules {
	out := &tunnelv1.EgressRules{}
	for _, r := range p.Rules {
		pr := &tunnelv1.EgressRule{Domain: r.Domain, Action: r.Action}
		if r.CIDR.IsValid() {
			pr.Cidr = r.CIDR.String()
		}
		for _, port := range r.Ports {
			pr.Ports = append(pr.Ports, uint32(port))
		}
		if !r.ExpiresAt.IsZero() {
			pr.ExpiresAtUnix = r.ExpiresAt.Unix()
		}
		pr.Platform = r.Platform
		out.Rules = append(out.Rules, pr)
	}
	return out
}

// BuildEgressRules 返回自定义镜像构建容器的出站规则（CI3，plan 4.4）：租户级规则、项目自用镜像再加该项目的规则、
// 租户启用的预设。不含平台为实例隐式放行的端点（注册服务、凭据代换、对象存储）：平台内部服务对构建一律不可达。
func (s *EgressService) BuildEgressRules(ctx context.Context, tenantID, projectID string, now time.Time) (*tunnelv1.EgressRules, error) {
	var out *tunnelv1.EgressRules
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		projects := []string{}
		if projectID != "" {
			projects = append(projects, projectID)
		}
		rows, err := q.ListEgressRulesForProjects(ctx, sqlc.ListEgressRulesForProjectsParams{TenantID: tenantID, ProjectIds: projects})
		if err != nil {
			return err
		}
		presets, err := s.presetDomains(ctx, q, tenantID)
		if err != nil {
			return err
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
		out = policyProto(domain.BuildEgressPolicy(rules, domains, now))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("build egress rules for %s: %w", tenantID, err)
	}
	return out, nil
}
