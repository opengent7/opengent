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
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/agentartifact"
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
	"github.com/opengent7/opengent/server/internal/tunnel"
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
	platformSyncLocks sync.Map
	sendTimeout       time.Duration
}

func (s *EgressService) effectiveSendTimeout() time.Duration {
	if s.sendTimeout > 0 {
		return s.sendTimeout
	}
	return egressSendTimeout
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
	registry := s.npmRegistry
	if registry == "" {
		registry = DefaultNPMRegistry
	}
	overrides, err := q.ListRuntimeCLIOverrides(ctx)
	if err != nil {
		return err
	}
	settings, tenantPolicy, err := loadAgentPackagePolicies(ctx, q, tenantID)
	if err != nil {
		return err
	}
	managed := domain.EffectiveAgentCLISource(settings, tenantPolicy) == domain.AgentCLISourceManaged
	hosts, err := deliveryPackageDomains(ctx, q, tenantID, registry, overrides, managed)
	if err != nil {
		return err
	}
	for _, host := range hosts {
		if !slices.Contains(v.Domains, host) {
			v.Domains = append(v.Domains, host)
		}
	}
	return nil
}

func (s *EgressService) ListPresets(ctx context.Context) ([]EgressPresetView, error) {
	sc, _, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	var (
		settings        []sqlc.EgressPresetSetting
		modelProviders  []sqlc.ListModelProviderEndpointsRow
		overrides       []sqlc.RuntimeCliOverride
		pkgSettings     domain.AgentPackageSettings
		tenantPolicy    domain.TenantAgentPackagePolicy
		agents          []sqlc.AgentDefinition
		tenantAgents    []sqlc.TenantAgent
		versions        []sqlc.AgentVersion
		tenantProviders []sqlc.TenantProvider
		runtimes        []sqlc.ListEgressPackageRuntimesRow
		targets         []sqlc.ListEgressPackageTargetsRow
	)
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: sc.TenantID, UserID: sc.UserID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var qerr error
			settings, qerr = q.ListEgressPresetSettings(ctx, sc.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			modelProviders, qerr = q.ListModelProviderEndpoints(ctx, sc.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			overrides, qerr = q.ListRuntimeCLIOverrides(ctx)
			if qerr != nil {
				return qerr
			}
			if overrides == nil {
				overrides = []sqlc.RuntimeCliOverride{}
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			raw, qerr := q.GetAgentPackageSettings(ctx)
			if qerr != nil {
				return qerr
			}
			pkgSettings, qerr = domain.ParseAgentPackageSettings(raw)
			return qerr
		},
		func(q *sqlc.Queries) error {
			raw, qerr := q.GetTenantAgentPackagePolicy(ctx, sc.TenantID)
			if qerr != nil {
				return qerr
			}
			tenantPolicy, qerr = domain.ParseTenantAgentPackagePolicy(raw)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			agents, qerr = q.ListAgentDefinitions(ctx)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			tenantAgents, qerr = q.ListTenantAgents(ctx, sc.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			versions, qerr = q.ListAllAgentVersions(ctx)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			tenantProviders, qerr = q.ListTenantProviders(ctx, sc.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			runtimes, qerr = q.ListEgressPackageRuntimes(ctx, sc.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			targets, qerr = q.ListEgressPackageTargets(ctx, sc.TenantID)
			return qerr
		},
	)
	if err != nil {
		return nil, fmt.Errorf("list egress presets: %w", err)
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
			for _, provider := range modelProviders {
				if !domain.ModelProviderReachedDirectly(provider.CredentialMode, s.substitution) {
					continue
				}
				if d := domain.ModelProviderDomain(provider.Type, provider.BaseUrl); d != "" && !slices.Contains(v.Domains, d) {
					v.Domains = append(v.Domains, d)
				}
			}
		}
		if preset.Key == domain.PresetAgentPackages {
			registry := s.npmRegistry
			if registry == "" {
				registry = DefaultNPMRegistry
			}
			managed := domain.EffectiveAgentCLISource(pkgSettings, tenantPolicy) == domain.AgentCLISourceManaged
			catalog := buildAgentDeliveryCatalog(agents, tenantAgents, versions, overrides)
			hosts, err := deliveryPackageDomainsFromData(registry, overrides, catalog, managed, tenantProviders, runtimes, targets)
			if err != nil {
				return nil, fmt.Errorf("list egress presets: %w", err)
			}
			for _, host := range hosts {
				if !slices.Contains(v.Domains, host) {
					v.Domains = append(v.Domains, host)
				}
			}
		}
		out = append(out, v)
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

func egressInstanceStates() []string {
	return append(domain.RunningStates(), string(domain.StateReclaiming))
}

const (
	nodeHeartbeatGrace          = 2 * time.Minute
	egressSyncConcurrency       = 32
	egressSendTimeout           = 10 * time.Second
	egressNodeInstanceBatchSize = 256
)

type egressPlatformSnapshot struct {
	overrides      []sqlc.RuntimeCliOverride
	pkgSettings    domain.AgentPackageSettings
	agents         []sqlc.AgentDefinition
	versions       []sqlc.AgentVersion
	overrideBlocks map[string]domain.AgentBuildBlocks
}

type egressTenantSnapshot struct {
	tenantRules    []domain.EgressRule
	projectRules   map[string][]domain.EgressRule
	loadedProjects map[string]struct{}
	projectErrs    map[string]error
	domains        []string
	err            error
}

type egressRuleCacheKey struct {
	tenantID              string
	projectID             string
	stripPrivateCIDRAllow bool
}

type egressSweepCache struct {
	svc *EgressService
	now time.Time

	platformLoaded bool
	platform       egressPlatformSnapshot
	platformErr    error

	tenants map[string]*egressTenantSnapshot

	rulesMu sync.RWMutex
	rules   map[egressRuleCacheKey]*tunnelv1.EgressRules
}

func newEgressSweepCache(svc *EgressService, now time.Time) *egressSweepCache {
	return &egressSweepCache{
		svc:     svc,
		now:     now,
		tenants: map[string]*egressTenantSnapshot{},
		rules:   map[egressRuleCacheKey]*tunnelv1.EgressRules{},
	}
}

func (c *egressSweepCache) preloadPlatform(ctx context.Context) {
	if c.platformLoaded {
		return
	}
	c.platformLoaded = true
	var (
		overrides   []sqlc.RuntimeCliOverride
		pkgSettings domain.AgentPackageSettings
		agents      []sqlc.AgentDefinition
		versions    []sqlc.AgentVersion
	)
	err := withScopeReadBatch(ctx, c.svc.store, store.Scope{Platform: true, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var qerr error
			overrides, qerr = q.ListRuntimeCLIOverrides(ctx)
			return qerr
		},
		func(q *sqlc.Queries) error {
			rawSettings, qerr := q.GetAgentPackageSettings(ctx)
			if qerr != nil {
				return qerr
			}
			pkgSettings, qerr = domain.ParseAgentPackageSettings(rawSettings)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			agents, qerr = q.ListAgentDefinitions(ctx)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			versions, qerr = q.ListAllAgentVersions(ctx)
			return qerr
		},
	)
	if err != nil {
		c.platformErr = err
		return
	}
	c.platform = egressPlatformSnapshot{
		overrides:      overrides,
		pkgSettings:    pkgSettings,
		agents:         agents,
		versions:       versions,
		overrideBlocks: applyOverrideBlocks(agents, versions, overrides),
	}
}

func (c *egressSweepCache) preloadTenants(ctx context.Context, tenantProjects map[string][]string) {
	if len(tenantProjects) == 0 {
		return
	}
	type tenantLoadPlan struct {
		tenantID string
		projects []string
		existing *egressTenantSnapshot
	}
	var plans []tenantLoadPlan
	needPlatform := false
	for tenantID, projects := range tenantProjects {
		existing := c.tenants[tenantID]
		if existing == nil {
			cloned := slices.Clone(projects)
			sort.Strings(cloned)
			plans = append(plans, tenantLoadPlan{tenantID: tenantID, projects: cloned})
			needPlatform = true
			continue
		}
		if existing.err != nil {
			continue
		}
		var missing []string
		for _, p := range projects {
			if p == "" {
				continue
			}
			if _, ok := existing.loadedProjects[p]; ok {
				continue
			}
			if _, failed := existing.projectErrs[p]; failed {
				continue
			}
			missing = append(missing, p)
		}
		if len(missing) == 0 {
			continue
		}
		sort.Strings(missing)
		missing = slices.Compact(missing)
		plans = append(plans, tenantLoadPlan{tenantID: tenantID, projects: missing, existing: existing})
	}
	if len(plans) == 0 {
		return
	}
	if needPlatform {
		c.preloadPlatform(ctx)
	}

	var (
		mu sync.Mutex
		g  errgroup.Group
	)
	g.SetLimit(egressSyncConcurrency)
	for _, plan := range plans {
		if ctx.Err() != nil {
			break
		}
		g.Go(func() error {
			if plan.existing == nil {
				snap := c.loadTenant(ctx, plan.tenantID, plan.projects)
				mu.Lock()
				c.tenants[plan.tenantID] = snap
				mu.Unlock()
				return nil
			}
			rows, err := c.loadTenantProjectRules(ctx, plan.tenantID, plan.projects)
			mu.Lock()
			if err != nil {
				if plan.existing.projectErrs == nil {
					plan.existing.projectErrs = map[string]error{}
				}
				for _, p := range plan.projects {
					plan.existing.projectErrs[p] = err
				}
				mu.Unlock()
				return nil
			}
			missingSet := make(map[string]struct{}, len(plan.projects))
			for _, p := range plan.projects {
				missingSet[p] = struct{}{}
				plan.existing.loadedProjects[p] = struct{}{}
			}
			for _, r := range rows {
				if !r.ProjectID.Valid {
					continue
				}
				pid := r.ProjectID.String
				if _, ok := missingSet[pid]; ok {
					plan.existing.projectRules[pid] = append(plan.existing.projectRules[pid], ruleFromRow(r))
				}
			}
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait()
}

func (c *egressSweepCache) loadTenantProjectRules(ctx context.Context, tenantID string, projects []string) ([]sqlc.EgressRule, error) {
	var rows []sqlc.EgressRule
	err := withScopeReadBatch(ctx, c.svc.store, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var qerr error
		rows, qerr = q.ListEgressRulesForProjects(ctx, sqlc.ListEgressRulesForProjectsParams{
			TenantID:   tenantID,
			ProjectIds: projects,
		})
		return qerr
	})
	return rows, err
}

func (c *egressSweepCache) loadTenant(ctx context.Context, tenantID string, projects []string) *egressTenantSnapshot {
	snap := &egressTenantSnapshot{
		projectRules:   map[string][]domain.EgressRule{},
		loadedProjects: make(map[string]struct{}, len(projects)),
	}
	var (
		rows     []sqlc.EgressRule
		settings []sqlc.EgressPresetSetting
	)
	err := withScopeReadBatch(ctx, c.svc.store, store.Scope{TenantID: tenantID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var qerr error
			rows, qerr = q.ListEgressRulesForProjects(ctx, sqlc.ListEgressRulesForProjectsParams{
				TenantID:   tenantID,
				ProjectIds: projects,
			})
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			settings, qerr = q.ListEgressPresetSettings(ctx, tenantID)
			return qerr
		},
	)
	if err != nil {
		snap.err = err
		return snap
	}
	domains, err := c.svc.enabledPresetDomainsWithCache(ctx, tenantID, settings, c)
	if err != nil {
		snap.err = err
		return snap
	}
	snap.domains = domains
	for _, p := range projects {
		if p != "" {
			snap.loadedProjects[p] = struct{}{}
		}
	}
	for _, r := range rows {
		rule := ruleFromRow(r)
		if !r.ProjectID.Valid {
			snap.tenantRules = append(snap.tenantRules, rule)
		} else {
			pid := r.ProjectID.String
			snap.projectRules[pid] = append(snap.projectRules[pid], rule)
		}
	}
	return snap
}

func (c *egressSweepCache) platformEgressRules(tenantID, projectID string) ([]egress.Rule, error) {
	snap, exists := c.tenants[tenantID]
	if !exists {
		return nil, fmt.Errorf("egress policy for %s: tenant snapshot not loaded", tenantID)
	}
	if snap.err != nil {
		return nil, fmt.Errorf("egress policy for %s: %w", tenantID, snap.err)
	}
	if err := snap.projectErrs[projectID]; err != nil {
		return nil, fmt.Errorf("egress policy for %s/%s: %w", tenantID, projectID, err)
	}
	if err := snap.projectErrs[projectID]; err != nil {
		return nil, fmt.Errorf("egress policy for %s/%s: %w", tenantID, projectID, err)
	}
	rules := make([]domain.EgressRule, 0, len(snap.tenantRules)+len(snap.projectRules[projectID]))
	rules = append(rules, snap.tenantRules...)
	rules = append(rules, snap.projectRules[projectID]...)
	return domain.BuildEgressPolicy(rules, snap.domains, c.now).Rules, nil
}

func (c *egressSweepCache) compiledRules(tenantID, projectID string, stripPrivateCIDRAllow bool) (*tunnelv1.EgressRules, error) {
	key := egressRuleCacheKey{
		tenantID:              tenantID,
		projectID:             projectID,
		stripPrivateCIDRAllow: stripPrivateCIDRAllow,
	}
	c.rulesMu.RLock()
	cached, ok := c.rules[key]
	c.rulesMu.RUnlock()
	if ok {
		return cached, nil
	}

	snap, exists := c.tenants[tenantID]
	if !exists {
		return nil, fmt.Errorf("egress policy for %s: tenant snapshot not loaded", tenantID)
	}
	if snap.err != nil {
		return nil, fmt.Errorf("egress policy for %s: %w", tenantID, snap.err)
	}
	if err := snap.projectErrs[projectID]; err != nil {
		return nil, fmt.Errorf("egress policy for %s/%s: %w", tenantID, projectID, err)
	}

	rules := make([]domain.EgressRule, 0, len(c.svc.platform)+len(snap.tenantRules)+len(snap.projectRules[projectID]))
	rules = append(rules, c.svc.platform...)
	for _, r := range snap.tenantRules {
		if stripPrivateCIDRAllow && r.Private() {
			continue
		}
		rules = append(rules, r)
	}
	for _, r := range snap.projectRules[projectID] {
		if stripPrivateCIDRAllow && r.Private() {
			continue
		}
		rules = append(rules, r)
	}
	policy := domain.BuildEgressPolicy(rules, snap.domains, c.now)
	deadline := c.now.Add(55 * time.Second)
	for i := range policy.Rules {
		rule := &policy.Rules[i]
		if rule.Action == egress.ActionAllow && (rule.ExpiresAt.IsZero() || rule.ExpiresAt.After(deadline)) {
			rule.ExpiresAt = deadline
		}
	}
	proto := policyProto(policy)

	c.rulesMu.Lock()
	if existing, found := c.rules[key]; found {
		c.rulesMu.Unlock()
		return existing, nil
	}
	c.rules[key] = proto
	c.rulesMu.Unlock()
	return proto, nil
}

func (c *egressSweepCache) buildNodePolicy(insts []sqlc.ListNodeEgressInstancesRow, stripPrivateCIDRAllow bool) (*tunnelv1.EgressPolicy, error) {
	msg := &tunnelv1.EgressPolicy{
		Instances: make([]*tunnelv1.EgressInstance, 0, len(insts)),
		Policies:  map[string]*tunnelv1.EgressRules{},
	}
	for _, in := range insts {
		key := in.TenantID + "/" + in.ProjectID
		msg.Instances = append(msg.Instances, &tunnelv1.EgressInstance{
			InstanceId: in.ID, TenantId: in.TenantID, ProjectId: in.ProjectID, Policy: key,
		})
		if _, ok := msg.Policies[key]; !ok {
			compiled, err := c.compiledRules(in.TenantID, in.ProjectID, stripPrivateCIDRAllow)
			if err != nil {
				return nil, err
			}
			msg.Policies[key] = compiled
		}
	}
	sort.Slice(msg.Instances, func(i, j int) bool { return msg.Instances[i].InstanceId < msg.Instances[j].InstanceId })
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

func (s *EgressService) enabledPresetDomainsWithCache(ctx context.Context, tenantID string, settings []sqlc.EgressPresetSetting, cache *egressSweepCache) ([]string, error) {
	enabled := make(map[string]bool, len(settings))
	for _, st := range settings {
		enabled[st.Preset] = st.Enabled
	}
	isPresetEnabled := func(key string) bool {
		if e, ok := enabled[key]; ok {
			return e
		}
		return true
	}

	needModelProviders := isPresetEnabled(domain.PresetModelProviders)
	needAgentPackages := isPresetEnabled(domain.PresetAgentPackages)

	var (
		modelProviders  []sqlc.ListModelProviderEndpointsRow
		tenantPolicy    domain.TenantAgentPackagePolicy
		tenantAgents    []sqlc.TenantAgent
		tenantProviders []sqlc.TenantProvider
		runtimes        []sqlc.ListEgressPackageRuntimesRow
		targets         []sqlc.ListEgressPackageTargetsRow
	)
	var steps []func(q *sqlc.Queries) error
	if needModelProviders {
		steps = append(steps, func(q *sqlc.Queries) error {
			var qerr error
			modelProviders, qerr = q.ListModelProviderEndpoints(ctx, tenantID)
			return qerr
		})
	}
	if needAgentPackages && cache.platformErr == nil {
		steps = append(steps,
			func(q *sqlc.Queries) error {
				rawTenantPolicy, qerr := q.GetTenantAgentPackagePolicy(ctx, tenantID)
				if qerr != nil {
					return qerr
				}
				tenantPolicy, qerr = domain.ParseTenantAgentPackagePolicy(rawTenantPolicy)
				return qerr
			},
			func(q *sqlc.Queries) error {
				var qerr error
				tenantAgents, qerr = q.ListTenantAgents(ctx, tenantID)
				return qerr
			},
			func(q *sqlc.Queries) error {
				var qerr error
				tenantProviders, qerr = q.ListTenantProviders(ctx, tenantID)
				return qerr
			},
			func(q *sqlc.Queries) error {
				var qerr error
				runtimes, qerr = q.ListEgressPackageRuntimes(ctx, tenantID)
				return qerr
			},
			func(q *sqlc.Queries) error {
				var qerr error
				targets, qerr = q.ListEgressPackageTargets(ctx, tenantID)
				return qerr
			},
		)
	}
	if len(steps) > 0 {
		if err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tenantID, ReadOnly: true}, steps...); err != nil {
			return nil, err
		}
	}

	var domains []string
	for _, preset := range domain.EgressPresets {
		if !isPresetEnabled(preset.Key) {
			continue
		}
		v := EgressPresetView{Key: preset.Key, Enabled: true, Domains: slices.Clone(preset.Domains)}
		if preset.Key == domain.PresetModelProviders {
			for _, provider := range modelProviders {
				if !domain.ModelProviderReachedDirectly(provider.CredentialMode, s.substitution) {
					continue
				}
				if d := domain.ModelProviderDomain(provider.Type, provider.BaseUrl); d != "" && !slices.Contains(v.Domains, d) {
					v.Domains = append(v.Domains, d)
				}
			}
		}
		if preset.Key == domain.PresetAgentPackages {
			if cache.platformErr != nil {
				return nil, cache.platformErr
			}
			registry := s.npmRegistry
			if registry == "" {
				registry = DefaultNPMRegistry
			}
			managed := domain.EffectiveAgentCLISource(cache.platform.pkgSettings, tenantPolicy) == domain.AgentCLISourceManaged
			hosts, err := deliveryPackageDomainsFromPlatformData(registry, cache.platform, managed, tenantAgents, tenantProviders, runtimes, targets)
			if err != nil {
				return nil, err
			}
			for _, host := range hosts {
				if !slices.Contains(v.Domains, host) {
					v.Domains = append(v.Domains, host)
				}
			}
		}
		domains = append(domains, v.Domains...)
	}
	return domains, nil
}

func (s *EgressService) SyncEgress(ctx context.Context, now time.Time) error {
	return s.syncEgress(ctx, now, nil)
}

func (s *EgressService) syncEgress(ctx context.Context, now time.Time, cache *egressSweepCache) error {
	if s.nodes == nil {
		return nil
	}
	var (
		errMu      sync.Mutex
		syncErrors []error
	)
	addErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		syncErrors = append(syncErrors, err)
		errMu.Unlock()
	}

	var (
		nodes        []sqlc.ListEgressNodesRow
		nodesErr     error
		tunnelRows   []sqlc.ListTunnelEgressInstancesRow
		tunnelErr    error
		batchNodes   []sqlc.ListEgressNodesRow
		batchTunnel  []sqlc.ListTunnelEgressInstancesRow
		nodesLoaded  bool
		tunnelLoaded bool
	)
	cutoff := ts(now.Add(-nodeHeartbeatGrace))
	states := egressInstanceStates()
	listErr := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true},
		func(q *sqlc.Queries) error {
			rows, err := q.ListEgressNodes(ctx, cutoff)
			if err != nil {
				return err
			}
			batchNodes = rows
			nodesLoaded = true
			return nil
		},
		func(q *sqlc.Queries) error {
			rows, err := q.ListTunnelEgressInstances(ctx, states)
			if err != nil {
				return err
			}
			batchTunnel = rows
			tunnelLoaded = true
			return nil
		},
	)
	switch {
	case listErr == nil:
		nodes = batchNodes
		tunnelRows = batchTunnel
	case nodesLoaded && !tunnelLoaded:
		tunnelErr = listErr
		if ctx.Err() != nil {
			nodesErr = ctx.Err()
		} else {
			var fetched []sqlc.ListEgressNodesRow
			nodesErr = s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
				var err error
				fetched, err = q.ListEgressNodes(ctx, cutoff)
				return err
			})
			if nodesErr == nil {
				nodes = fetched
			}
		}
	case !nodesLoaded && ctx.Err() == nil:
		var fallbackGroup errgroup.Group
		fallbackGroup.Go(func() error {
			var fetched []sqlc.ListEgressNodesRow
			nodesErr = s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
				var err error
				fetched, err = q.ListEgressNodes(ctx, cutoff)
				return err
			})
			if nodesErr == nil {
				nodes = fetched
			}
			return nil
		})
		fallbackGroup.Go(func() error {
			var fetched []sqlc.ListTunnelEgressInstancesRow
			tunnelErr = s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
				var err error
				fetched, err = q.ListTunnelEgressInstances(ctx, states)
				return err
			})
			if tunnelErr == nil {
				tunnelRows = fetched
			}
			return nil
		})
		_ = fallbackGroup.Wait()
	default:
		nodesErr = listErr
		tunnelErr = listErr
	}

	if nodesErr != nil {
		addErr(fmt.Errorf("list egress nodes: %w", nodesErr))
	}
	if tunnelErr != nil {
		addErr(fmt.Errorf("list tunnel egress instances: %w", tunnelErr))
	}

	nodeInsts := make([][]sqlc.ListNodeEgressInstancesRow, len(nodes))
	nodeInstErrs := make([]error, len(nodes))
	if nodesErr == nil && len(nodes) > 0 {
		var fetchGroup errgroup.Group
		fetchGroup.SetLimit(egressSyncConcurrency)
		for start := 0; start < len(nodes); start += egressNodeInstanceBatchSize {
			end := min(start+egressNodeInstanceBatchSize, len(nodes))
			if ctx.Err() != nil {
				for i := start; i < end; i++ {
					nodeInstErrs[i] = ctx.Err()
				}
				continue
			}
			chunkNodes := nodes[start:end]
			nodeIDs := make([]string, len(chunkNodes))
			indexByNodeID := make(map[string]int, len(chunkNodes))
			for j, n := range chunkNodes {
				nodeIDs[j] = n.ID
				indexByNodeID[n.ID] = start + j
			}
			fetchGroup.Go(func() error {
				var rows []sqlc.ListNodesEgressInstancesRow
				err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
					fetched, qerr := q.ListNodesEgressInstances(ctx, sqlc.ListNodesEgressInstancesParams{
						NodeIds: nodeIDs,
						States:  states,
					})
					if qerr != nil {
						return qerr
					}
					rows = fetched
					return nil
				})
				if err != nil {
					for i := start; i < end; i++ {
						nodeInstErrs[i] = err
					}
					return nil
				}
				for _, r := range rows {
					if idx, ok := indexByNodeID[r.NodeID]; ok {
						nodeInsts[idx] = append(nodeInsts[idx], sqlc.ListNodeEgressInstancesRow{
							ID:        r.ID,
							TenantID:  r.TenantID,
							ProjectID: r.ProjectID,
						})
					}
				}
				return nil
			})
		}
		_ = fetchGroup.Wait()
	}

	tenantProjects := map[string][]string{}
	tenantProjectSet := map[string]map[string]struct{}{}
	recordProject := func(tenantID, projectID string) {
		set := tenantProjectSet[tenantID]
		if set == nil {
			set = map[string]struct{}{}
			tenantProjectSet[tenantID] = set
		}
		if _, ok := set[projectID]; !ok {
			set[projectID] = struct{}{}
			tenantProjects[tenantID] = append(tenantProjects[tenantID], projectID)
		}
	}
	for i := range nodes {
		if nodeInstErrs[i] != nil {
			continue
		}
		for _, in := range nodeInsts[i] {
			recordProject(in.TenantID, in.ProjectID)
		}
	}
	if tunnelErr == nil {
		for _, r := range tunnelRows {
			recordProject(r.TenantID, r.ProjectID)
		}
	}

	if cache == nil {
		cache = newEgressSweepCache(s, now)
	}
	cache.preloadTenants(ctx, tenantProjects)

	var sendGroup errgroup.Group
	sendGroup.SetLimit(egressSyncConcurrency)

	if nodesErr == nil {
		for i, n := range nodes {
			if nodeInstErrs[i] != nil {
				s.logger.WarnContext(ctx, "egress policy sync failed", "node_id", n.ID, "error", nodeInstErrs[i])
				addErr(fmt.Errorf("sync egress policy for node %s: %w", n.ID, nodeInstErrs[i]))
				continue
			}
			if ctx.Err() != nil {
				addErr(fmt.Errorf("sync egress policy for node %s: %w", n.ID, ctx.Err()))
				continue
			}
			msg, err := cache.buildNodePolicy(nodeInsts[i], n.TenantID == ids.PoolTenant)
			if err != nil {
				s.logger.WarnContext(ctx, "egress policy sync failed", "node_id", n.ID, "error", err)
				addErr(fmt.Errorf("sync egress policy for node %s: %w", n.ID, err))
				continue
			}
			if msg.Version == n.EgressPolicyHash {
				continue
			}
			sendGroup.Go(func() error {
				tctx, cancel := context.WithTimeout(ctx, s.effectiveSendTimeout())
				defer cancel()
				if err := s.nodes.SendControl(tctx, n.ID, &tunnelv1.ControlMessage{
					Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: msg},
				}); err != nil {
					err = fmt.Errorf("send egress policy: %w", err)
					s.logger.WarnContext(ctx, "egress policy sync failed", "node_id", n.ID, "error", err)
					addErr(fmt.Errorf("sync egress policy for node %s: %w", n.ID, err))
					return nil
				}
				if err := s.store.WithScope(tctx, store.Scope{TenantID: n.TenantID}, func(q *sqlc.Queries) error {
					return q.SetNodeEgressPolicyHash(tctx, sqlc.SetNodeEgressPolicyHashParams{
						TenantID: n.TenantID, ID: n.ID, EgressPolicyHash: msg.Version,
					})
				}); err != nil {
					s.logger.WarnContext(ctx, "egress policy sync failed", "node_id", n.ID, "error", err)
					addErr(fmt.Errorf("sync egress policy for node %s: %w", n.ID, err))
				}
				return nil
			})
		}
	}

	if tunnelErr == nil && len(tunnelRows) > 0 {
		insts := make([]sqlc.ListNodeEgressInstancesRow, 0, len(tunnelRows))
		for _, r := range tunnelRows {
			insts = append(insts, sqlc.ListNodeEgressInstancesRow(r))
		}
		all, err := cache.buildNodePolicy(insts, true)
		if err != nil {
			addErr(err)
		} else {
			for _, in := range all.GetInstances() {
				if ctx.Err() != nil {
					addErr(fmt.Errorf("send egress policy to instance %s: %w", in.GetInstanceId(), ctx.Err()))
					continue
				}
				msg := &tunnelv1.EgressPolicy{
					Version:   all.GetVersion(),
					Instances: []*tunnelv1.EgressInstance{in},
					Policies:  map[string]*tunnelv1.EgressRules{in.GetPolicy(): all.GetPolicies()[in.GetPolicy()]},
				}
				sendGroup.Go(func() error {
					tctx, cancel := context.WithTimeout(ctx, s.effectiveSendTimeout())
					defer cancel()
					if err := s.nodes.SendControl(tctx, in.GetInstanceId(), &tunnelv1.ControlMessage{
						Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: msg},
					}); err != nil {
						s.logger.DebugContext(ctx, "egress policy not delivered to instance tunnel", "instance_id", in.GetInstanceId(), "error", err)
						if tunnel.IsOfflineBeforeSend(err) {
							return nil
						}
						addErr(fmt.Errorf("send egress policy to instance %s: %w", in.GetInstanceId(), err))
					}
					return nil
				})
			}
		}
	}

	_ = sendGroup.Wait()
	return errors.Join(syncErrors...)
}

const egressSyncAdvisoryKey = "opengent.egress_sync"

func (s *EgressService) withEgressSyncLock(ctx context.Context, fn func(runner store.SessionTxRunner) error) error {
	if ls, ok := s.store.(advisoryLockStore); ok {
		return ls.WithAdvisoryLock(ctx, egressSyncAdvisoryKey, fn)
	}
	return fn(s.store)
}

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
			if !n.ConnectedAt.Valid || !n.LastHeartbeatAt.Valid || !n.LastHeartbeatAt.Time.After(now.Add(-nodeHeartbeatGrace)) {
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
				policy := domain.BuildEgressPolicy(rules, domains, now)
				deadline := now.Add(55 * time.Second)
				for i := range policy.Rules {
					rule := &policy.Rules[i]
					if rule.Action == egress.ActionAllow && (rule.ExpiresAt.IsZero() || rule.ExpiresAt.After(deadline)) {
						rule.ExpiresAt = deadline
					}
				}
				msg.Policies[tenantID+"/"+projectID] = policyProto(policy)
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

func (s *EgressService) BuildEgressRules(ctx context.Context, tenantID, projectID string, now time.Time) (*tunnelv1.EgressRules, error) {
	var out *tunnelv1.EgressRules
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		rules, err := s.instanceEgressRules(ctx, q, tenantID, projectID, now)
		if err != nil {
			return err
		}
		out = policyProto(egress.Policy{Rules: rules})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("build egress rules for %s: %w", tenantID, err)
	}
	return out, nil
}

func deliveryPackageDomains(ctx context.Context, q *sqlc.Queries, tenantID, registry string, rows []sqlc.RuntimeCliOverride, managed bool) ([]string, error) {
	catalog, err := loadAgentDeliveryCatalog(ctx, q, tenantID, rows)
	if err != nil {
		return nil, err
	}
	return deliveryPackageDomainsWithCatalog(ctx, q, tenantID, registry, rows, catalog, managed)
}

func deliveryPackageDomainsFromPlatformData(registry string, platform egressPlatformSnapshot, managed bool, tenantAgents []sqlc.TenantAgent, providers []sqlc.TenantProvider, runtimes []sqlc.ListEgressPackageRuntimesRow, targets []sqlc.ListEgressPackageTargetsRow) ([]string, error) {
	byAgent := make(map[string]sqlc.TenantAgent, len(tenantAgents))
	for _, row := range tenantAgents {
		byAgent[row.AgentID] = row
	}
	catalog := agentDeliveryCatalog{
		agents:          platform.agents,
		versions:        platform.versions,
		versionsByAgent: groupVersionsByAgent(platform.versions),
		byAgent:         byAgent,
		overrideBlocks:  platform.overrideBlocks,
	}
	return deliveryPackageDomainsFromData(registry, platform.overrides, catalog, managed, providers, runtimes, targets)
}

func buildAgentDeliveryCatalog(agents []sqlc.AgentDefinition, tenantAgents []sqlc.TenantAgent, versions []sqlc.AgentVersion, overrides []sqlc.RuntimeCliOverride) agentDeliveryCatalog {
	byAgent := make(map[string]sqlc.TenantAgent, len(tenantAgents))
	for _, row := range tenantAgents {
		byAgent[row.AgentID] = row
	}
	overrideBlocks := applyOverrideBlocks(agents, versions, overrides)
	return agentDeliveryCatalog{
		agents:         agents,
		versions:       versions,
		byAgent:        byAgent,
		overrideBlocks: overrideBlocks,
	}
}

func deliveryPackageDomainsWithCatalog(ctx context.Context, q *sqlc.Queries, tenantID, registry string, rows []sqlc.RuntimeCliOverride, catalog agentDeliveryCatalog, managed bool) ([]string, error) {
	providers, err := q.ListTenantProviders(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	runtimes, err := q.ListEgressPackageRuntimes(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	targets, err := q.ListEgressPackageTargets(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return deliveryPackageDomainsFromData(registry, rows, catalog, managed, providers, runtimes, targets)
}

func deliveryPackageDomainsFromData(registry string, rows []sqlc.RuntimeCliOverride, catalog agentDeliveryCatalog, managed bool, providers []sqlc.TenantProvider, runtimes []sqlc.ListEgressPackageRuntimesRow, targets []sqlc.ListEgressPackageTargetsRow) ([]string, error) {
	if catalog.versionsByAgent == nil {
		catalog.versionsByAgent = groupVersionsByAgent(catalog.versions)
	}
	if len(runtimes) == 0 {
		runtimes = []sqlc.ListEgressPackageRuntimesRow{{}}
	}
	platforms := egressPackagePlatforms(targets)
	hasACP := hasACPAgent(catalog.agents)
	var (
		acpKeys  []string
		domains  []string
		recorded map[string]string
	)
	for _, row := range runtimes {
		rt, err := deliveryRuntimeFromMetadata(sqlc.RuntimeVersion{Version: row.Version, AgentConstraints: row.AgentConstraints}, nil)
		if err != nil {
			return nil, err
		}
		var versions []json.RawMessage
		if len(row.Recorded) > 0 {
			if err := json.Unmarshal(row.Recorded, &versions); err != nil {
				return nil, err
			}
		}
		if hasACP {
			if len(versions) > 1 && len(acpKeys) == 0 {
				acpKeys = collectACPAgentKeys(catalog.agents)
			}
			domains, recorded, err = appendRuntimeACPDomains(domains, catalog, providers, acpKeys, rt.runtimeVersionContext, versions, platforms, registry, recorded)
			if err != nil {
				return nil, err
			}
		}
		for _, platform := range platforms {
			rt.platforms = []string{platform}
			for _, selected := range selectCLIOverrides(rows, rt, &catalog) {
				v := sqlc.AgentVersion{Packages: selected.Packages}
				domains, err = appendPackageDomains(domains, v, platform, registry)
				if err != nil {
					return nil, err
				}
			}
			if managed {
				domains, err = catalog.appendManagedDomains(domains, rt, platform, registry)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	return domains, nil
}

func hasACPAgent(agents []sqlc.AgentDefinition) bool {
	for _, a := range agents {
		if a.Kind == domain.AgentKindACP {
			return true
		}
	}
	return false
}

func collectACPAgentKeys(agents []sqlc.AgentDefinition) []string {
	var keys []string
	for _, a := range agents {
		if a.Kind != domain.AgentKindACP {
			continue
		}
		if !slices.Contains(keys, a.Key) {
			keys = append(keys, a.Key)
		}
	}
	return keys
}

func appendRuntimeACPDomains(
	domains []string,
	catalog agentDeliveryCatalog,
	providers []sqlc.TenantProvider,
	acpKeys []string,
	rtCtx runtimeVersionContext,
	versions []json.RawMessage,
	platforms []string,
	registry string,
	recorded map[string]string,
) ([]string, map[string]string, error) {
	resolveOne := func(rec map[string]string) error {
		agents, err := catalog.resolveACPAgents(providers, rtCtx, rec)
		if err != nil {
			return err
		}
		for _, a := range agents {
			if a.enabled && a.version != "" {
				domains = addPackageHosts(domains, a.packages, platforms, registry)
			}
		}
		return nil
	}
	switch len(versions) {
	case 0:
		recorded = clearRecordedAgentVersions(recorded)
		if err := resolveOne(recorded); err != nil {
			return nil, recorded, err
		}
	case 1:
		recorded = parseRecordedAgentVersionsInto(recorded, versions[0])
		if err := resolveOne(recorded); err != nil {
			return nil, recorded, err
		}
		if hasAnyACPKey(recorded, catalog.agents) {
			recorded = clearRecordedAgentVersions(recorded)
			if err := resolveOne(recorded); err != nil {
				return nil, recorded, err
			}
		}
	default:
		seen := make(map[string]struct{})
		var keyBuf []byte
		for i := 0; i <= len(versions); i++ {
			if i < len(versions) {
				recorded = parseRecordedAgentVersionsInto(recorded, versions[i])
			} else {
				recorded = clearRecordedAgentVersions(recorded)
			}
			keyBuf = appendACPVersionProjectionKey(keyBuf[:0], acpKeys, recorded)
			if _, dup := seen[string(keyBuf)]; dup {
				continue
			}
			seen[string(keyBuf)] = struct{}{}
			if err := resolveOne(recorded); err != nil {
				return nil, recorded, err
			}
		}
	}
	return domains, recorded, nil
}

func clearRecordedAgentVersions(dst map[string]string) map[string]string {
	if dst == nil {
		return map[string]string{}
	}
	clear(dst)
	return dst
}

func parseRecordedAgentVersionsInto(dst map[string]string, raw []byte) map[string]string {
	dst = clearRecordedAgentVersions(dst)
	if len(raw) == 0 {
		return dst
	}
	if err := json.Unmarshal(raw, &dst); err != nil {
		return clearRecordedAgentVersions(dst)
	}
	if dst == nil {
		return map[string]string{}
	}
	return dst
}

func hasAnyACPKey(recorded map[string]string, agents []sqlc.AgentDefinition) bool {
	for _, a := range agents {
		if a.Kind != domain.AgentKindACP {
			continue
		}
		if _, ok := recorded[a.Key]; ok {
			return true
		}
	}
	return false
}

func appendACPVersionProjectionKey(dst []byte, acpKeys []string, recorded map[string]string) []byte {
	for _, k := range acpKeys {
		v, ok := recorded[k]
		if !ok {
			dst = append(dst, '0')
			continue
		}
		dst = append(dst, '1')
		dst = strconv.AppendInt(dst, int64(len(v)), 10)
		dst = append(dst, ':')
		dst = append(dst, v...)
	}
	return dst
}

func (c agentDeliveryCatalog) appendManagedDomains(domains []string, rt agentDeliveryRuntime, platform, registry string) ([]string, error) {
	for _, a := range c.agents {
		if a.Kind != domain.AgentKindBuiltin {
			continue
		}
		versions := c.agentVersions(a.ID)
		plan, err := c.deliveryPlan(a, versions, rt, nil, true)
		if err != nil {
			return nil, err
		}
		for _, v := range versions {
			if !plan.ready[v.ID] {
				continue
			}
			domains, err = appendPackageDomains(domains, v, platform, registry)
			if err != nil {
				return nil, err
			}
		}
	}
	return domains, nil
}

func appendPackageDomains(domains []string, v sqlc.AgentVersion, platform, registry string) ([]string, error) {
	pkgs, err := PackagesOf(v)
	if err != nil {
		return nil, err
	}
	return addPackageHosts(domains, pkgs, []string{platform}, registry), nil
}

func addPackageHosts(domains []string, pkgs domain.AgentPackages, platforms []string, registry string) []string {
	binaries := pkgs.Binary
	if len(binaries) > 0 {
		pkgs.Binary = make(map[string]domain.BinaryPackage, len(platforms))
		for _, platform := range platforms {
			if binary, ok := binaries[platform]; ok {
				pkgs.Binary[platform] = binary
			}
		}
	} else {
		pkgs.Binary = nil
	}
	for _, host := range domain.AgentPackageDomains(pkgs, registry) {
		if !slices.Contains(domains, host) {
			domains = append(domains, host)
		}
	}
	return domains
}

func egressPackagePlatforms(targets []sqlc.ListEgressPackageTargetsRow) []string {
	if len(targets) == 0 {
		return agentartifact.Platforms
	}
	var platforms []string
	for _, target := range targets {
		arches := lifecycle.CandidateArches(target.Arch, target.Cluster)
		if target.TargetType == "sandbox" {
			arches = []string{domain.SandboxImageArch}
		}
		if len(arches) == 0 {
			return agentartifact.Platforms
		}
		for _, platform := range packagePlatformsForArches(arches) {
			if !slices.Contains(platforms, platform) {
				platforms = append(platforms, platform)
			}
		}
	}
	return platforms
}
