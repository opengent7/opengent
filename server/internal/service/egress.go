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
	"sync"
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

type NodeSender interface {
	SendControl(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error
}

type EgressService struct {
	store             Store
	audit             *audit.Recorder
	clock             clock.Clock
	queue             *lifecycle.Queue
	nodes             NodeSender
	notifier          *notify.Notifier
	logger            *slog.Logger
	platform          []domain.EgressRule
	substitution      bool
	npmRegistry       string
	platformDriver    PlatformEgressDriver
	platformAddrs     func(entry string) (PlatformAddrs, error)
	platformSyncLocks sync.Map // instanceID -> *sync.Mutex（远端 20s API 调用期间本副本按实例轻量互斥，不占 DB 连接）
}

func (s *EgressService) SetAgentPackageRegistry(registry string) { s.npmRegistry = registry }

func (s *EgressService) SetCredentialSubstitution(enabled bool) { s.substitution = enabled }

func (s *EgressService) SetPlatformRules(rules []domain.EgressRule) { s.platform = rules }

func NewEgressService(s Store, rec *audit.Recorder, c clock.Clock, q *lifecycle.Queue, nodes NodeSender, n *notify.Notifier, logger *slog.Logger) *EgressService {
	return &EgressService{store: s, audit: rec, clock: c, queue: q, nodes: nodes, notifier: n, logger: logger}
}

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

func (s *EgressService) DeleteRule(ctx context.Context, ruleID string) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		r, err := q.GetEgressRule(ctx, sqlc.GetEgressRuleParams{TenantID: sc.TenantID, ID: ruleID})
		if err != nil {
			return notFoundOr(err, "egress_rule")
		}
		if err := s.authorizeRuleWrite(ctx, q, sc.TenantID, r.ProjectID.String, p, nil); err != nil {
			var e *errs.Error
			if r.ProjectID.Valid && errors.As(err, &e) && e.Code == errs.CodeNotFound {
				return errs.NotFound("egress_rule")
			}
			if !r.ProjectID.Valid {
				// 租户开启 hide_tenant_egress_rules 时返回 NOT_FOUND 而非 PERMISSION_DENIED，避免泄露租户规则存在。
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

func hideTenantEgressRules(ctx context.Context, q *sqlc.Queries, tenantID string) (bool, error) {
	pol, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil {
		return false, err
	}
	return pol.HideTenantEgressRules, nil
}

type EgressPresetView struct {
	Key     string
	Enabled bool
	Domains []string
}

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
	// 通道 C 通用应急 CLI 覆盖与 D-146 托管版本的下载域名并入 agent_packages 预设，确保 K8s 与沙箱默认拒绝出站时也能正常拉取。
	overrides, err := q.ListRuntimeCLIOverrides(ctx)
	if err != nil {
		return err
	}
	sortCLIOverridesBySemverDesc(overrides)
	seenDriver := map[string]bool{}
	for _, ov := range overrides {
		if seenDriver[ov.Driver] {
			continue
		}
		seenDriver[ov.Driver] = true
		if ov.Status != domain.CLIOverrideStatusPublished {
			continue
		}
		var pkgs domain.AgentPackages
		if json.Unmarshal(ov.Packages, &pkgs) != nil {
			continue
		}
		for _, d := range domain.AgentPackageDomains(pkgs, registry) {
			if !slices.Contains(v.Domains, d) {
				v.Domains = append(v.Domains, d)
			}
		}
	}
	// 当租户实际 CLI 来源为 managed 时，将已发布托管版本使用的 npm 源或 binary 域名并入预设。
	if settings, tenantPolicy, err := loadAgentPackagePolicies(ctx, q, tenantID); err == nil &&
		domain.EffectiveAgentCLISource(settings, tenantPolicy) == domain.AgentCLISourceManaged {
		if allVersions, err := q.ListAllAgentVersions(ctx); err == nil {
			for _, ver := range allVersions {
				if ver.Status != domain.AgentVersionPublished {
					continue
				}
				pkgs, err := PackagesOf(ver)
				if err != nil || pkgs.Empty() {
					continue
				}
				for _, d := range domain.AgentPackageDomains(pkgs, registry) {
					if !slices.Contains(v.Domains, d) {
						v.Domains = append(v.Domains, d)
					}
				}
			}
		}
	}
	return nil
}

func (s *EgressService) ListPresets(ctx context.Context) ([]EgressPresetView, error) {
	sc, _, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	var out []EgressPresetView
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		out, err = s.presetDomains(ctx, q, sc.TenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list egress presets: %w", err)
	}
	return out, nil
}

func (s *EgressService) SetPreset(ctx context.Context, key string, enabled bool) ([]EgressPresetView, error) {
	if !domain.EgressPresetKnown(key) {
		return nil, errs.NotFound("egress_preset")
	}
	sc, p, err := tenantAuth(ctx, authz.EgressManage)
	if err != nil {
		return nil, err
	}
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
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

func (s *EgressService) scheduleExpiry(ctx context.Context, tx pgx.Tx, r sqlc.EgressRule) error {
	if s.queue == nil || !r.ExpiresAt.Valid {
		return nil
	}
	return s.queue.ScheduleEgressExpiryNotice(ctx, tx, r.TenantID, r.ID, r.ExpiresAt.Time, s.clock.Now())
}

func (s *EgressService) changed(ctx context.Context, tx pgx.Tx) error {
	if s.queue == nil {
		return nil
	}
	return s.queue.EnqueueEgressSync(ctx, tx)
}

// Reclaiming 实例在归档快照上传期间需要访问对象存储，仍不计入运行配额与调度容量。
func egressInstanceStates() []string {
	return append(domain.RunningStates(), string(domain.StateReclaiming))
}

// 须与调度器的节点在线心跳上限一致。
const nodeHeartbeatGrace = 2 * time.Minute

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

// Gateway 不持久化出站策略，每次周期同步均全量重发以覆盖重连与切副本。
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
	all, err := s.nodePolicy(ctx, insts, now, true)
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
	msg, err := s.nodePolicy(ctx, insts, now, n.TenantID == ids.PoolTenant)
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

const egressSyncAdvisoryKey = "opengent.egress_sync"

func (s *EgressService) withEgressSyncLock(ctx context.Context, fn func(runner store.SessionTxRunner) error) error {
	if ls, ok := s.store.(advisoryLockStore); ok {
		return ls.WithAdvisoryLock(ctx, egressSyncAdvisoryKey, fn)
	}
	return fn(s.store)
}

// SyncNodeEgressNow 在下发 Ensure 前持 egress_sync advisory lock 同步推送目标节点策略并更新摘要，
// 既免去容器启动后等待后台周期同步，又防止无锁并发导致旧快照覆盖新策略（ABA）。
func (s *EgressService) SyncNodeEgressNow(ctx context.Context, nodeID string, now time.Time) error {
	if s.nodes == nil || nodeID == "" {
		return nil
	}
	return s.withEgressSyncLock(ctx, func(runner store.SessionTxRunner) error {
		var (
			targetNode sqlc.TargetNode
			found      bool
			insts      []sqlc.ListNodeEgressInstancesRow
		)
		if err := runner.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			n, err := q.GetNodeByID(ctx, nodeID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if !n.LastHeartbeatAt.Valid || !n.LastHeartbeatAt.Time.After(now.Add(-nodeHeartbeatGrace)) {
				return nil
			}
			targetNode, found = n, true
			insts, err = q.ListNodeEgressInstances(ctx, sqlc.ListNodeEgressInstancesParams{NodeID: text(nodeID), States: egressInstanceStates()})
			return err
		}); err != nil || !found {
			return err
		}
		msg, err := s.nodePolicyWith(ctx, runner, insts, now, targetNode.TenantID == ids.PoolTenant)
		if err != nil {
			return err
		}
		if msg.Version == targetNode.EgressPolicyHash {
			return nil
		}
		if err := s.nodes.SendControl(ctx, nodeID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: msg}}); err != nil {
			return fmt.Errorf("send egress policy: %w", err)
		}
		return runner.WithScope(ctx, store.Scope{TenantID: targetNode.TenantID}, func(q *sqlc.Queries) error {
			return q.SetNodeEgressPolicyHash(ctx, sqlc.SetNodeEgressPolicyHashParams{
				TenantID: targetNode.TenantID, ID: nodeID, EgressPolicyHash: msg.Version,
			})
		})
	})
}

// SyncTunnelInstanceEgressNow 在向实例主动隧道下发 PUT /v1/config 前持 egress_sync advisory lock 即时注入本实例出站策略，
// 既免去包下载等待后台周期同步，又与后台 egress_sync 串行防止旧快照覆盖刚撤销的出站规则（ABA）。
func (s *EgressService) SyncTunnelInstanceEgressNow(ctx context.Context, tenantID, projectID, instanceID string, now time.Time) error {
	if s.nodes == nil || instanceID == "" || tenantID == "" || projectID == "" {
		return nil
	}
	return s.withEgressSyncLock(ctx, func(runner store.SessionTxRunner) error {
		var (
			inst  sqlc.AgentInstance
			found bool
		)
		if err := runner.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			got, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instanceID})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if !slices.Contains(egressInstanceStates(), got.State) {
				return nil
			}
			inst, found = got, true
			return nil
		}); err != nil || !found {
			return err
		}
		all, err := s.nodePolicyWith(ctx, runner, []sqlc.ListNodeEgressInstancesRow{{
			ID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID,
		}}, now, true)
		if err != nil {
			return err
		}
		for _, in := range all.GetInstances() {
			msg := &tunnelv1.EgressPolicy{
				Version:   all.GetVersion(),
				Instances: []*tunnelv1.EgressInstance{in},
				Policies:  map[string]*tunnelv1.EgressRules{in.GetPolicy(): all.GetPolicies()[in.GetPolicy()]},
			}
			return s.nodes.SendControl(ctx, in.GetInstanceId(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: msg}})
		}
		return nil
	})
}

func (s *EgressService) nodePolicy(ctx context.Context, insts []sqlc.ListNodeEgressInstancesRow, now time.Time, stripPrivateCIDRAllow bool) (*tunnelv1.EgressPolicy, error) {
	return s.nodePolicyWith(ctx, s.store, insts, now, stripPrivateCIDRAllow)
}

func (s *EgressService) nodePolicyWith(ctx context.Context, runner store.SessionTxRunner, insts []sqlc.ListNodeEgressInstancesRow, now time.Time, stripPrivateCIDRAllow bool) (*tunnelv1.EgressPolicy, error) {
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
		err := runner.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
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
						rule := ruleFromRow(r)
						if stripPrivateCIDRAllow && rule.Private() {
							continue
						}
						rules = append(rules, rule)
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

// 刻意不含平台隐式放行端点（注册/凭据代换/对象存储），隔离构建容器与平台内部服务。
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
