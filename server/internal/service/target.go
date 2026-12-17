package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

const NodeTokenPrefix = "ogn_"

type InstallInfo struct {
	Development          bool
	PublicURL            string
	EnrollAddr           string
	HubAddr              string
	ServerName           string
	CAFingerprint        string
	RegistrationTTL      time.Duration
	OperatorChart        string
	OperatorChartVersion string
	CredentialAddr       string
	Relay                PlatformAddrs
}

type TargetService struct {
	store               Store
	audit               *audit.Recorder
	clock               clock.Clock
	install             InstallInfo
	queue               *lifecycle.Queue
	box                 *secret.Box
	k8sCheck            K8sChecker
	sandboxDrivers      map[string]SandboxDriver
	notifier            *notify.Notifier
	logger              *slog.Logger
	customImages        bool
	sshDial             SSHDialer
	lookupHost          func(ctx context.Context, host string) ([]netip.Addr, error)
	egress              EgressTranslator
	sessionWindow       time.Duration
	blockLoopback       bool
	blockPrivateTargets bool
	allowedPrivateCIDRs []netip.Prefix
	allowedPrivateHosts []string
	probeMu             sync.Mutex
	probeBudget         TargetProbeBudget
}

// SetBlockLoopback 在生产模式下禁止 SSH 安装、K8s 与自建沙箱目标连接控制面本机回环地址。
func (s *TargetService) SetBlockLoopback(block bool) {
	s.blockLoopback = block
}

// SetPrivateTargetGuard 配置控制面目标探测与接入（K8s / SSH 安装）的私网拦截及白名单。
func (s *TargetService) SetPrivateTargetGuard(block bool, cidrs []netip.Prefix, hosts []string) {
	s.blockPrivateTargets = block
	s.allowedPrivateCIDRs = cidrs
	s.allowedPrivateHosts = hosts
}

func (s *TargetService) SetProbeBudget(b TargetProbeBudget) {
	s.probeMu.Lock()
	s.probeBudget = b
	s.probeMu.Unlock()
}

func (s *TargetService) SetProbeLimiter(l ProbeLimiter) {
	s.probeMu.Lock()
	if l == nil {
		s.probeBudget = defaultTargetProbeBudget(s.clock)
	} else {
		s.probeBudget = newMemoryTargetProbeBudget(l, targetProbeMaxConcurrent)
	}
	s.probeMu.Unlock()
}

// acquireProbeSlot 对租户级的预检与凭据探测统一施加频率与并发预算（生产环境经 PGTargetProbeBudget 多副本共享）。
func (s *TargetService) acquireProbeSlot(ctx context.Context, tenantID string) (func(), error) {
	s.probeMu.Lock()
	if s.probeBudget == nil {
		s.probeBudget = defaultTargetProbeBudget(s.clock)
	}
	budget := s.probeBudget
	s.probeMu.Unlock()
	return budget.Acquire(ctx, tenantID)
}

func (s *TargetService) runSandboxProbe(ctx context.Context, tenantID string, cfg sqlc.TargetSandboxConfig, apiKey string) (provider.SandboxCheck, error) {
	release, err := s.acquireProbeSlot(ctx, tenantID)
	if err != nil {
		return provider.SandboxCheck{}, err
	}
	defer release()
	return s.checkSandbox(ctx, cfg, apiKey), nil
}

func (s *TargetService) runK8sProbe(ctx context.Context, tenantID string, parsed *k8s.Parsed) (k8s.CheckResult, error) {
	release, err := s.acquireProbeSlot(ctx, tenantID)
	if err != nil {
		return k8s.CheckResult{}, err
	}
	defer release()
	return s.checkK8s(ctx, parsed), nil
}

// recordProbeAudit 使用脱离客户端取消的有界上下文落盘探测审计，防止探测发出后客户端断连导致漏审。
func (s *TargetService) recordProbeAudit(ctx context.Context, entry audit.Entry) error {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.manage(auditCtx, func(q *sqlc.Queries, _ tenantScope) error {
		return s.audit.Record(auditCtx, q, entry)
	})
}

// sanitizeAuditURL 剥离可能携带凭据的用户信息、查询参数与片段，仅保留 scheme://host/path 记入审计。
func sanitizeAuditURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func NewTargetService(s Store, rec *audit.Recorder, c clock.Clock, install InstallInfo, queue *lifecycle.Queue) *TargetService {
	if install.RegistrationTTL <= 0 {
		install.RegistrationTTL = 24 * time.Hour
	}
	return &TargetService{
		store: s, audit: rec, clock: c, install: install, queue: queue,
		probeBudget: defaultTargetProbeBudget(c),
	}
}

func (s *TargetService) view(ctx context.Context, q *sqlc.Queries, t sqlc.ExecutionTarget) (*TargetView, error) {
	v, err := newTargetView(t)
	if err != nil {
		return nil, err
	}
	v.Pool = t.TenantID == ids.PoolTenant
	nodes, err := q.ListTargetNodes(ctx, sqlc.ListTargetNodesParams{TenantID: t.TenantID, TargetID: t.ID})
	if err != nil {
		return nil, err
	}
	s.fillNodes(v, nodes)
	if sc, ok := tenant.FromContext(ctx); v.Pool && (!ok || sc.TenantID != ids.PoolTenant) {
		// 资源池对使用方租户隐藏节点主机名、地址、容量与标签，仅暴露池标记、名称与状态。
		v.Nodes = []NodeInfo{}
		v.Labels = map[string]string{}
		return v, nil
	}
	if t.AccessMode == AccessModeAPI {
		c, err := q.GetTargetK8sCredential(ctx, sqlc.GetTargetK8sCredentialParams{TenantID: t.TenantID, TargetID: t.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		v.Status = domain.APITargetStatus(v.Status, err == nil && c.Healthy)
	}
	if t.Type == "sandbox" {
		if err := s.fillSandbox(ctx, q, v); err != nil {
			return nil, err
		}
	}
	if t.Visibility == "projects" {
		if v.ProjectIDs, err = q.ListTargetAssignments(ctx, sqlc.ListTargetAssignmentsParams{TenantID: t.TenantID, TargetID: t.ID}); err != nil {
			return nil, err
		}
	}
	return v, nil
}

func (s *TargetService) fillNodes(v *TargetView, nodes []sqlc.TargetNode) {
	now := s.clock.Now()
	views := make([]domain.NodeView, 0, len(nodes))
	v.Nodes = make([]NodeInfo, 0, len(nodes))
	for _, n := range nodes {
		st := domain.NodeStatus(timePtr(n.LastHeartbeatAt), now)
		v.Nodes = append(v.Nodes, newNodeInfo(n, st))
		views = append(views, domain.NodeView{Status: st, Cordoned: n.Cordoned})
	}
	v.Status = domain.TargetStatus(views)
}

func (s *TargetService) List(ctx context.Context, projectID string) ([]*TargetView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	sc.ReadOnly = true
	var out []*TargetView
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		var targets []sqlc.ExecutionTarget
		switch {
		case projectID != "":
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
			targets, err = q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
				TenantID: sc.TenantID, ProjectIds: []string{projectID},
			})
		case authz.CanTenant(p, authz.TargetListAll) == nil:
			if targets, err = q.ListTargets(ctx, sc.TenantID); err != nil {
				return err
			}
			var pool []sqlc.ExecutionTarget
			pool, err = q.ListGrantedPoolTargets(ctx, sc.TenantID)
			targets = append(targets, pool...)
		default:
			var hidden bool
			if hidden, err = targetsHiddenFrom(ctx, q, sc.TenantID, p.UserID); err != nil || hidden {
				return err
			}
			targets, err = q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
				TenantID: sc.TenantID, UserID: text(p.UserID),
			})
		}
		if err != nil {
			return err
		}
		own, err := ownProjectFilter(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		views, err := s.viewsBatch(ctx, q, tx, targets)
		if err != nil {
			return err
		}
		for _, v := range views {
			own(v)
		}
		out = views
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list targets in %s: %w", sc.TenantID, err)
	}
	return out, nil
}

// viewsBatch 批量加载目标列表关联数据（节点、K8s 凭据、项目分配、沙箱配置与模板计数），将 List 从 O(N) 次串行 SQL 降为 O(1)。
func (s *TargetService) viewsBatch(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, targets []sqlc.ExecutionTarget) ([]*TargetView, error) {
	if len(targets) == 0 {
		return []*TargetView{}, nil
	}
	tenantScope, hasScope := tenant.FromContext(ctx)
	type tenantGroup struct {
		allIDs     []string
		apiIDs     []string
		sandboxIDs []string
		assignIDs  []string
	}
	groupOrder := make([]string, 0, 2)
	groups := make(map[string]*tenantGroup, 2)
	for _, t := range targets {
		g, ok := groups[t.TenantID]
		if !ok {
			g = &tenantGroup{}
			groups[t.TenantID] = g
			groupOrder = append(groupOrder, t.TenantID)
		}
		g.allIDs = append(g.allIDs, t.ID)
		hidePool := t.TenantID == ids.PoolTenant && (!hasScope || tenantScope.TenantID != ids.PoolTenant)
		if hidePool {
			continue
		}
		if t.AccessMode == AccessModeAPI {
			g.apiIDs = append(g.apiIDs, t.ID)
		}
		if t.Type == "sandbox" {
			g.sandboxIDs = append(g.sandboxIDs, t.ID)
		}
		if t.Visibility == "projects" {
			g.assignIDs = append(g.assignIDs, t.ID)
		}
	}

	type targetKey struct {
		tenantID string
		targetID string
	}
	nodesByTarget := make(map[targetKey][]sqlc.TargetNode, len(targets))
	k8sByTarget := make(map[targetKey]sqlc.TargetK8sCredential)
	assignByTarget := make(map[targetKey][]string)
	sandboxCfgByTarget := make(map[targetKey]sqlc.TargetSandboxConfig)
	templatesByTarget := make(map[targetKey][]sqlc.SandboxTemplate)
	runningByTarget := make(map[targetKey]int64)
	otherByTarget := make(map[targetKey]int64)
	pendingByTarget := make(map[targetKey]int64)
	type entryChoice struct {
		editable   bool
		selectable bool
	}
	entryByTenant := make(map[string]entryChoice, 2)
	var (
		hasSandbox bool
		offering   domain.SandboxDriverSettings
	)
	for _, tid := range groupOrder {
		if len(groups[tid].sandboxIDs) > 0 {
			hasSandbox = true
			break
		}
	}

	steps := make([]func(*sqlc.Queries) error, 0, 12)
	if hasSandbox {
		steps = append(steps, func(bq *sqlc.Queries) (err error) {
			offering, err = sandboxDriverSettings(ctx, bq)
			return err
		})
	}
	for _, tid := range groupOrder {
		g := groups[tid]
		steps = append(steps, func(bq *sqlc.Queries) error {
			rows, err := bq.ListTargetNodesByTargets(ctx, sqlc.ListTargetNodesByTargetsParams{TenantID: tid, TargetIds: g.allIDs})
			if err != nil {
				return err
			}
			for _, n := range rows {
				k := targetKey{tenantID: tid, targetID: n.TargetID}
				nodesByTarget[k] = append(nodesByTarget[k], n)
			}
			return nil
		})
		if len(g.apiIDs) > 0 {
			steps = append(steps, func(bq *sqlc.Queries) error {
				rows, err := bq.ListTargetK8sCredentialsByTargets(ctx, sqlc.ListTargetK8sCredentialsByTargetsParams{TenantID: tid, TargetIds: g.apiIDs})
				if err != nil {
					return err
				}
				for _, c := range rows {
					k8sByTarget[targetKey{tenantID: tid, targetID: c.TargetID}] = c
				}
				return nil
			})
		}
		if len(g.assignIDs) > 0 {
			steps = append(steps, func(bq *sqlc.Queries) error {
				rows, err := bq.ListTargetAssignmentsByTargets(ctx, sqlc.ListTargetAssignmentsByTargetsParams{TenantID: tid, TargetIds: g.assignIDs})
				if err != nil {
					return err
				}
				for _, r := range rows {
					k := targetKey{tenantID: tid, targetID: r.TargetID}
					assignByTarget[k] = append(assignByTarget[k], r.ProjectID)
				}
				return nil
			})
		}
		if len(g.sandboxIDs) > 0 {
			steps = append(steps,
				func(bq *sqlc.Queries) error {
					rows, err := bq.ListTargetSandboxConfigsByTargets(ctx, sqlc.ListTargetSandboxConfigsByTargetsParams{TenantID: tid, TargetIds: g.sandboxIDs})
					if err != nil {
						return err
					}
					for _, c := range rows {
						sandboxCfgByTarget[targetKey{tenantID: tid, targetID: c.TargetID}] = c
					}
					return nil
				},
				func(bq *sqlc.Queries) error {
					rows, err := bq.CountTargetInstancesByTargets(ctx, sqlc.CountTargetInstancesByTargetsParams{
						TenantID: tid, TargetIds: g.sandboxIDs, States: domain.RunningStates(),
					})
					if err != nil {
						return err
					}
					for _, r := range rows {
						runningByTarget[targetKey{tenantID: tid, targetID: r.TargetID}] = r.Total
					}
					return nil
				},
				func(bq *sqlc.Queries) error {
					rows, err := bq.ListSandboxTemplatesByTargets(ctx, sqlc.ListSandboxTemplatesByTargetsParams{TenantID: tid, TargetIds: g.sandboxIDs})
					if err != nil {
						return err
					}
					for _, tpl := range rows {
						k := targetKey{tenantID: tid, targetID: tpl.TargetID}
						templatesByTarget[k] = append(templatesByTarget[k], tpl)
					}
					return nil
				},
				func(bq *sqlc.Queries) error {
					rows, err := bq.CountTargetInstancesOnOtherEntryByTargets(ctx, sqlc.CountTargetInstancesOnOtherEntryByTargetsParams{
						TenantID: tid, TargetIds: g.sandboxIDs,
					})
					if err != nil {
						return err
					}
					for _, r := range rows {
						otherByTarget[targetKey{tenantID: tid, targetID: r.TargetID}] = r.Total
					}
					return nil
				},
				func(bq *sqlc.Queries) error {
					rows, err := bq.CountTargetPlatformEgressPendingByTargets(ctx, sqlc.CountTargetPlatformEgressPendingByTargetsParams{
						TenantID: tid, TargetIds: g.sandboxIDs,
					})
					if err != nil {
						return err
					}
					for _, r := range rows {
						pendingByTarget[targetKey{tenantID: tid, targetID: r.TargetID}] = r.Total
					}
					return nil
				},
			)
		}
	}
	if err := store.Batch(ctx, tx, q, steps...); err != nil {
		return nil, err
	}
	for _, tid := range groupOrder {
		if len(groups[tid].sandboxIDs) == 0 {
			continue
		}
		editable, selectable, err := s.entryChoices(ctx, q, tid)
		if err != nil {
			return nil, err
		}
		entryByTenant[tid] = entryChoice{editable: editable, selectable: selectable}
	}

	out := make([]*TargetView, 0, len(targets))
	for _, t := range targets {
		v, err := newTargetView(t)
		if err != nil {
			return nil, err
		}
		v.Pool = t.TenantID == ids.PoolTenant
		k := targetKey{tenantID: t.TenantID, targetID: t.ID}
		s.fillNodes(v, nodesByTarget[k])
		if v.Pool && (!hasScope || tenantScope.TenantID != ids.PoolTenant) {
			v.Nodes = []NodeInfo{}
			v.Labels = map[string]string{}
			out = append(out, v)
			continue
		}
		if t.AccessMode == AccessModeAPI {
			c, ok := k8sByTarget[k]
			v.Status = domain.APITargetStatus(v.Status, ok && c.Healthy)
		}
		if t.Type == "sandbox" {
			if cfg, ok := sandboxCfgByTarget[k]; !ok {
				v.Status = domain.TargetNotReady
			} else {
				ec := entryByTenant[t.TenantID]
				s.applySandboxView(v, cfg, runningByTarget[k], templatesByTarget[k], otherByTarget[k], pendingByTarget[k], ec.editable, ec.selectable, offering)
			}
		}
		if t.Visibility == "projects" {
			v.ProjectIDs = assignByTarget[k]
			if v.ProjectIDs == nil {
				v.ProjectIDs = []string{}
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func targetsHiddenFrom(ctx context.Context, q *sqlc.Queries, tenantID, userID string) (bool, error) {
	pol, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil || !pol.TargetsRequireProjectMembership {
		return false, err
	}
	member, err := q.UserInAnyProject(ctx, sqlc.UserInAnyProjectParams{TenantID: tenantID, UserID: userID})
	return !member, err
}

// 非机器管理员仅可看到机器白名单中自己所属的项目，避免借机器详情泄露其他项目 ID。
func ownProjectFilter(ctx context.Context, q *sqlc.Queries, tenantID string, p authz.Principal) (func(*TargetView), error) {
	if authz.CanTenant(p, authz.TargetListAll) == nil {
		return func(*TargetView) {}, nil
	}
	roles, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: tenantID, UserID: p.UserID})
	if err != nil {
		return nil, err
	}
	mine := make(map[string]bool, len(roles))
	for _, r := range roles {
		mine[r.ProjectID] = true
	}
	return func(v *TargetView) {
		v.ProjectIDs = slices.DeleteFunc(v.ProjectIDs, func(id string) bool { return !mine[id] })
	}, nil
}

func projectVisible(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, p authz.Principal) error {
	if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID}); err != nil {
		return notFoundOr(err, "project")
	}
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: tenantID, ProjectID: projectID, UserID: p.UserID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return authz.CanProject(p, role, authz.ProjectRead)
}

func (s *TargetService) Get(ctx context.Context, targetID string) (*TargetView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	var out *TargetView
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		var t sqlc.ExecutionTarget
		if authz.CanTenant(p, authz.TargetListAll) == nil {
			t, err = q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.TenantID, ID: targetID})
			if errors.Is(err, pgx.ErrNoRows) {
				var pool []sqlc.ExecutionTarget
				if pool, err = q.ListGrantedPoolTargets(ctx, sc.TenantID); err == nil {
					err = pgx.ErrNoRows
					for _, pt := range pool {
						if pt.ID == targetID {
							t, err = pt, nil
						}
					}
				}
			}
		} else {
			var targets []sqlc.ExecutionTarget
			var hidden bool
			if hidden, err = targetsHiddenFrom(ctx, q, sc.TenantID, p.UserID); err == nil && !hidden {
				targets, err = q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
					TenantID: sc.TenantID, TargetID: text(targetID), UserID: text(p.UserID),
				})
			}
			if err == nil && len(targets) == 0 {
				err = pgx.ErrNoRows
			} else if err == nil {
				t = targets[0]
			}
		}
		if err != nil {
			return notFoundOr(err, "target")
		}
		if out, err = s.view(ctx, q, t); err != nil {
			return err
		}
		own, err := ownProjectFilter(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		own(out)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("get target %s: %w", targetID, err)
	}
	return out, nil
}

type TargetVisibilityInput struct {
	Mode       string
	ProjectIDs []string
}

type SandboxCheckFailedError struct {
	Field   string
	Message string
	Check   provider.SandboxCheck
}

func (e *SandboxCheckFailedError) FieldName() string {
	return cmp.Or(e.Field, "sandbox_credential")
}

func (e *SandboxCheckFailedError) Error() string {
	return cmp.Or(e.Message, "sandbox connection check failed")
}

func (e *SandboxCheckFailedError) Unwrap() error {
	check := e.Check
	if check.Error != "" {
		check.Error = "sandbox connection check failed"
	}
	return errs.New(errs.CodeInvalidArgument, "sandbox connection check failed").
		WithDetails(map[string]any{"field": e.FieldName(), "check": check})
}

type K8sCheckFailedError struct {
	Field   string
	Message string
	Check   k8s.CheckResult
}

func (e *K8sCheckFailedError) FieldName() string {
	return cmp.Or(e.Field, "k8s_credential")
}

func (e *K8sCheckFailedError) Error() string {
	return cmp.Or(e.Message, "kubernetes credential check failed")
}

func (e *K8sCheckFailedError) Unwrap() error {
	check := e.Check
	if check.Error != "" {
		check.Error = "kubernetes credential check failed"
	}
	return errs.New(errs.CodeInvalidArgument, "kubernetes credential check failed").
		WithDetails(map[string]any{"field": e.FieldName(), "check": check})
}

type CreateTargetInput struct {
	Name              string
	Type              string
	MinSandboxLevel   string
	Labels            map[string]string
	AccessMode        string
	Sandbox           *domain.SandboxTarget
	Visibility        *TargetVisibilityInput
	SandboxCredential *string
	K8sCredential     *K8sCredentialInput
}

func (s *TargetService) Create(ctx context.Context, in CreateTargetInput) (*TargetView, error) {
	if err := domain.ValidateTargetType(in.Type); err != nil {
		return nil, invalidArgument("type", err)
	}
	if in.MinSandboxLevel == "" {
		in.MinSandboxLevel = "standard"
	}
	if err := domain.ValidateSandboxLevel(in.MinSandboxLevel); err != nil {
		return nil, invalidArgument("min_sandbox_level", err)
	}
	if in.Type == "ssh" && in.MinSandboxLevel != "standard" {
		return nil, invalidArgument("min_sandbox_level", errors.New("ssh targets only provide the standard sandbox level"))
	}
	if in.AccessMode == "" {
		in.AccessMode = AccessModeAgent
	}
	if in.AccessMode != AccessModeAgent && (in.AccessMode != AccessModeAPI || in.Type != "kubernetes") {
		return nil, invalidArgument("access_mode", errors.New("access_mode must be agent, or api for kubernetes targets"))
	}
	isPool := false
	if sc, ok := tenant.FromContext(ctx); ok && sc.TenantID == ids.PoolTenant {
		isPool = true
		if err := domain.ValidatePoolTarget(in.Type, in.AccessMode); err != nil {
			return nil, invalidArgument("type", err)
		}
		in.MinSandboxLevel = domain.PoolSandboxLevel(in.MinSandboxLevel)
	}
	switch {
	case in.Type == "sandbox":
		if err := s.validateSandboxInput(in.Sandbox); err != nil {
			return nil, err
		}
	case in.Sandbox != nil:
		return nil, invalidArgument("sandbox", errors.New("sandbox configuration is only for sandbox targets"))
	}
	var visMode string
	var visProjects []string
	if in.Visibility != nil {
		if isPool {
			return nil, invalidArgument("visibility", errors.New("visibility is not supported for platform pool targets"))
		}
		visMode = in.Visibility.Mode
		visProjects = dedupe(in.Visibility.ProjectIDs)
		if err := domain.ValidateVisibility(visMode, visProjects); err != nil {
			return nil, invalidArgument("visibility", err)
		}
	}
	if in.SandboxCredential != nil {
		if in.Type != "sandbox" {
			return nil, invalidArgument("sandbox_credential", errors.New("sandbox_credential is only for sandbox targets"))
		}
		if s.box == nil || !s.box.Configured() {
			return nil, errs.New(errs.CodeUnavailable, "secret storage is not configured")
		}
		if strings.TrimSpace(*in.SandboxCredential) == "" || len(*in.SandboxCredential) > 4096 {
			return nil, invalidArgument("sandbox_credential.api_key", errors.New("api_key is required"))
		}
	}
	var parsedK8s *k8s.Parsed
	if in.K8sCredential != nil {
		if in.Type != "kubernetes" || in.AccessMode != AccessModeAPI {
			return nil, invalidArgument("k8s_credential", errors.New("k8s_credential is only for kubernetes API targets"))
		}
		if s.box == nil || !s.box.Configured() {
			return nil, errs.New(errs.CodeUnavailable, "secret storage is not configured")
		}
	}
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	labels, err := labelsJSON(in.Labels)
	if err != nil {
		return nil, err
	}

	// 若携带初始凭据，先鉴权并校验策略/重名，再在事务外完成网络探测，未通过直接失败、不留脏目标。
	var (
		rawSandboxCheck provider.SandboxCheck
		effSandboxCheck provider.SandboxCheck
		k8sCheck        k8s.CheckResult
	)
	if in.SandboxCredential != nil {
		var synthCfg sqlc.TargetSandboxConfig
		var tenantID string
		if err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
			exists, err := q.TargetNameExists(ctx, sqlc.TargetNameExistsParams{TenantID: sc.tenantID, Name: name})
			if err != nil {
				return err
			}
			if exists {
				return errs.New(errs.CodeConflict, "a target with this name already exists").WithDetails(map[string]any{"field": "name"})
			}
			if err := s.verifySandboxCreationPolicy(ctx, q, sc, *in.Sandbox); err != nil {
				return err
			}
			if visMode == "projects" {
				if err := verifyProjectsBelongToTenant(ctx, q, sc.tenantID, visProjects); err != nil {
					return err
				}
			}
			synthCfg, err = syntheticSandboxConfig(sc.tenantID, *in.Sandbox)
			if err != nil {
				return err
			}
			tenantID = sc.tenantID
			return nil
		}); err != nil {
			return nil, err
		}
		rawSandboxCheck, err = s.runSandboxProbe(ctx, tenantID, synthCfg, *in.SandboxCredential)
		if err != nil {
			return nil, err
		}
		effSandboxCheck = s.effectiveCheck(synthCfg, rawSandboxCheck)
		if !effSandboxCheck.OK() {
			if auditErr := s.recordProbeAudit(ctx, audit.Entry{
				Action: "createTarget", ResourceType: "target",
				Params: map[string]any{
					"name": name, "type": in.Type, "driver": in.Sandbox.Driver, "hosting": in.Sandbox.Hosting,
					"endpoint": sanitizeAuditURL(in.Sandbox.Endpoint), "check_ok": false, "created": false,
				},
			}); auditErr != nil {
				s.log().WarnContext(ctx, "record failed target probe audit", "type", in.Type, "error", auditErr)
			}
			return nil, &SandboxCheckFailedError{Check: effSandboxCheck}
		}
	} else if in.K8sCredential != nil {
		var tenantID string
		if err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
			exists, err := q.TargetNameExists(ctx, sqlc.TargetNameExistsParams{TenantID: sc.tenantID, Name: name})
			if err != nil {
				return err
			}
			if exists {
				return errs.New(errs.CodeConflict, "a target with this name already exists").WithDetails(map[string]any{"field": "name"})
			}
			if visMode == "projects" {
				if err := verifyProjectsBelongToTenant(ctx, q, sc.tenantID, visProjects); err != nil {
					return err
				}
			}
			tenantID = sc.tenantID
			return nil
		}); err != nil {
			return nil, err
		}
		parsedK8s, err = parseK8sCredentialInput(*in.K8sCredential, s.k8sParseOptions())
		if err != nil {
			return nil, err
		}
		k8sCheck, err = s.runK8sProbe(ctx, tenantID, parsedK8s)
		if err != nil {
			return nil, err
		}
		if !k8sCheck.OK() {
			if auditErr := s.recordProbeAudit(ctx, audit.Entry{
				Action: "createTarget", ResourceType: "target",
				Params: map[string]any{
					"name": name, "type": in.Type, "access_mode": in.AccessMode,
					"k8s_kind": in.K8sCredential.Kind, "k8s_api_server": sanitizeAuditURL(parsedK8s.APIServer),
					"check_ok": false, "created": false,
				},
			}); auditErr != nil {
				s.log().WarnContext(ctx, "record failed target probe audit", "type", in.Type, "error", auditErr)
			}
			return nil, &K8sCheckFailedError{Check: k8sCheck}
		}
	}

	var out *TargetView
	var prepareTemplate bool
	var createdTargetID string
	var pendingMails []pendingMail
	err = s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		if visMode == "projects" {
			if err := verifyProjectsBelongToTenant(ctx, q, sc.tenantID, visProjects); err != nil {
				return err
			}
		}
		t, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
			ID: ids.New(ids.Target), TenantID: sc.tenantID, Name: name, Type: in.Type,
			MinSandboxLevel: in.MinSandboxLevel, Labels: labels, CreatedBy: text(sc.userID), AccessMode: in.AccessMode,
		})
		if err != nil {
			return conflictOr(err, "a target with this name already exists", "name")
		}
		params := map[string]any{"name": name, "type": in.Type, "access_mode": in.AccessMode}
		if visMode == "projects" {
			if err := q.SetTargetVisibility(ctx, sqlc.SetTargetVisibilityParams{TenantID: sc.tenantID, ID: t.ID, Visibility: visMode}); err != nil {
				return err
			}
			for _, pid := range visProjects {
				if err := q.AddTargetAssignment(ctx, sqlc.AddTargetAssignmentParams{TargetID: t.ID, ProjectID: pid, TenantID: sc.tenantID}); err != nil {
					return err
				}
			}
			t.Visibility = visMode
			params["visibility"], params["project_ids"] = visMode, visProjects
		}
		if in.Sandbox != nil {
			if err := s.createSandboxConfig(ctx, q, sc, t.ID, *in.Sandbox); err != nil {
				return err
			}
			params["driver"], params["hosting"], params["endpoint"] = in.Sandbox.Driver, in.Sandbox.Hosting, sanitizeAuditURL(in.Sandbox.Endpoint)
			params["region"], params["data_processor"] = in.Sandbox.Region, in.Sandbox.DataProcessor
			params["platform_entry"] = cmp.Or(in.Sandbox.PlatformEntry, domain.PlatformEntryDirect)
			params["platform_entry_migration"] = cmp.Or(in.Sandbox.PlatformEntryMigration, domain.PlatformEntryKeepUntilRebuild)
			if in.SandboxCredential != nil {
				enc, err := s.box.Seal([]byte(*in.SandboxCredential), sandboxCredentialPurpose(sc.tenantID, t.ID))
				if err != nil {
					return err
				}
				rawJSON, _ := json.Marshal(rawSandboxCheck)
				if _, err := q.SetTargetSandboxCredential(ctx, sqlc.SetTargetSandboxCredentialParams{
					TenantID: sc.tenantID, TargetID: t.ID, CredentialEnc: enc, KeyLast4: secret.Last4(*in.SandboxCredential),
					CheckResult: rawJSON, CheckedAt: ts(effSandboxCheck.CheckedAt), Healthy: effSandboxCheck.OK(),
				}); err != nil {
					return err
				}
				params["credential_saved"], params["check_ok"] = true, effSandboxCheck.OK()
				prepareTemplate, createdTargetID = effSandboxCheck.OK(), t.ID
			}
		}
		if in.K8sCredential != nil {
			rawCred, err := json.Marshal(*in.K8sCredential)
			if err != nil {
				return err
			}
			defer clear(rawCred)
			enc, err := s.box.Seal(rawCred, k8sCredentialPurpose(sc.tenantID, t.ID))
			if err != nil {
				return err
			}
			checkJSON, _ := json.Marshal(k8sCheck)
			if _, err := q.UpsertTargetK8sCredential(ctx, sqlc.UpsertTargetK8sCredentialParams{
				TargetID: t.ID, TenantID: sc.tenantID, Kind: in.K8sCredential.Kind, ApiServer: parsedK8s.APIServer,
				TokenLast4: parsedK8s.TokenLast4, Insecure: parsedK8s.Insecure, CredentialEnc: enc,
				CheckResult: checkJSON, CheckedAt: ts(k8sCheck.CheckedAt), CreatedBy: text(sc.userID), Healthy: k8sCheck.OK(),
			}); err != nil {
				return err
			}
			params["k8s_credential_saved"] = true
			params["k8s_kind"], params["k8s_api_server"], params["check_ok"] = in.K8sCredential.Kind, sanitizeAuditURL(parsedK8s.APIServer), k8sCheck.OK()
			if k8sCheck.OK() {
				mails, err := s.recordK8sWarnings(ctx, q, sqlc.ListK8sAPITargetsRow{ID: t.ID, TenantID: sc.tenantID, Name: t.Name}, nil, k8sCheck)
				if err != nil {
					return err
				}
				pendingMails = append(pendingMails, mails...)
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createTarget", ResourceType: "target", ResourceID: t.ID, Params: params,
		}); err != nil {
			return err
		}
		out, err = s.view(ctx, q, t)
		return err
	})
	if err == nil {
		s.sendPendingMails(ctx, pendingMails)
		if prepareTemplate {
			s.prepareSandboxTemplate(ctx, createdTargetID)
		}
	}
	return out, err
}

func verifyProjectsBelongToTenant(ctx context.Context, q *sqlc.Queries, tenantID string, projectIDs []string) error {
	n, err := q.CountProjectsByIDs(ctx, sqlc.CountProjectsByIDsParams{TenantID: tenantID, Ids: projectIDs})
	if err != nil {
		return err
	}
	if n != int64(len(projectIDs)) {
		return errs.NotFound("project")
	}
	return nil
}

type TargetUpdate struct {
	Name                    *string
	MinSandboxLevel         *string
	Labels                  map[string]string
	PlatformEntry           *string
	PlatformEntryMigration  *string
	EgressMode              *string
	AcknowledgeEgressLosses bool
	SandboxSettings         *domain.SandboxTargetSettingsPatch
	Sandbox                 *SandboxTargetUpdate
	Role                    *string
	BuildEnabled            *bool
}

func (s *TargetService) Update(ctx context.Context, targetID string, in TargetUpdate) (*TargetView, error) {
	arg := sqlc.UpdateTargetParams{ID: targetID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return nil, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.MinSandboxLevel != nil {
		if err := domain.ValidateSandboxLevel(*in.MinSandboxLevel); err != nil {
			return nil, invalidArgument("min_sandbox_level", err)
		}
		if sc, ok := tenant.FromContext(ctx); ok && sc.TenantID == ids.PoolTenant && domain.PoolSandboxLevel(*in.MinSandboxLevel) != *in.MinSandboxLevel {
			return nil, invalidArgument("min_sandbox_level", errors.New("platform pool targets require gvisor or kata"))
		}
		arg.MinSandboxLevel, changed["min_sandbox_level"] = text(*in.MinSandboxLevel), *in.MinSandboxLevel
	}
	if in.Labels != nil {
		labels, err := labelsJSON(in.Labels)
		if err != nil {
			return nil, err
		}
		arg.Labels, changed["labels"] = labels, in.Labels
	}
	if in.PlatformEntry != nil {
		if *in.PlatformEntry == "" || domain.ValidatePlatformEntry(*in.PlatformEntry) != nil {
			return nil, invalidArgument("platform_entry", domain.ErrInvalidPlatformEntry)
		}
		changed["platform_entry"] = *in.PlatformEntry
	}
	if in.PlatformEntryMigration != nil {
		if *in.PlatformEntryMigration == "" || domain.ValidatePlatformEntryMigration(*in.PlatformEntryMigration) != nil {
			return nil, invalidArgument("platform_entry_migration", domain.ErrInvalidPlatformEntryMigration)
		}
		changed["platform_entry_migration"] = *in.PlatformEntryMigration
	}
	if in.EgressMode != nil {
		if err := domain.ValidateSandboxEgressMode(*in.EgressMode); err != nil {
			return nil, invalidArgument("egress_mode", err)
		}
		if *in.EgressMode == domain.SandboxEgressModePlatform && !in.AcknowledgeEgressLosses {
			return nil, invalidArgument("acknowledge_egress_losses",
				errors.New("switching to egress_mode=platform requires acknowledging the translation losses and that blocked connections are no longer recorded"))
		}
		changed["egress_mode"] = *in.EgressMode
		if *in.EgressMode == domain.SandboxEgressModePlatform {
			changed["acknowledge_egress_losses"] = true
		}
	}
	var precheckedSandbox *precheckedSandboxUpdate
	if in.Sandbox != nil {
		var err error
		precheckedSandbox, err = s.precheckSandboxUpdate(ctx, targetID, *in.Sandbox)
		if err != nil {
			return nil, err
		}
	}
	var out *TargetView
	var prepareTemplate bool
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		arg.TenantID = sc.tenantID
		t, err := q.UpdateTarget(ctx, arg)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return conflictOr(err, "a target with this name already exists", "name")
		}
		if in.MinSandboxLevel != nil && t.Type == "ssh" && *in.MinSandboxLevel != "standard" {
			return invalidArgument("min_sandbox_level", errors.New("ssh targets only provide the standard sandbox level"))
		}
		if in.Sandbox != nil {
			prep, err := s.updateSandboxConfig(ctx, q, sc, t, *in.Sandbox, changed, precheckedSandbox)
			if err != nil {
				return err
			}
			prepareTemplate = prep
		}
		if in.PlatformEntry != nil {
			if err := s.setSandboxPlatformEntry(ctx, q, t, *in.PlatformEntry); err != nil {
				return err
			}
		}
		if in.PlatformEntryMigration != nil {
			if err := setSandboxPlatformEntryMigration(ctx, q, t, *in.PlatformEntryMigration); err != nil {
				return err
			}
		}
		if in.EgressMode != nil {
			if err := s.setSandboxEgressMode(ctx, q, t, *in.EgressMode, changed); err != nil {
				return err
			}
		}
		if in.SandboxSettings != nil && !in.SandboxSettings.Empty() {
			if err := s.setSandboxSettings(ctx, q, t, *in.SandboxSettings, changed); err != nil {
				return err
			}
		}
		if in.Role != nil || in.BuildEnabled != nil {
			if t, err = s.setBuildRole(ctx, q, t, in.Role, in.BuildEnabled, changed); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "updateTarget", ResourceType: "target", ResourceID: t.ID, Params: changed}); err != nil {
			return err
		}
		out, err = s.view(ctx, q, t)
		return err
	})
	if err == nil && prepareTemplate {
		s.prepareSandboxTemplate(ctx, targetID)
	}
	if err == nil && in.EgressMode != nil && s.queue != nil {
		if qerr := s.queue.EnqueueEgressSyncNow(ctx); qerr != nil {
			s.log().WarnContext(ctx, "enqueue egress sync after an egress mode change", "target_id", targetID, "error", qerr)
		}
	}
	return out, err
}

func (s *TargetService) setBuildRole(ctx context.Context, q *sqlc.Queries, t sqlc.ExecutionTarget, role *string, buildEnabled *bool,
	changed map[string]any,
) (sqlc.ExecutionTarget, error) {
	_, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return t, err
	}
	if !p.SuperAdmin {
		return t, errs.New(errs.CodePermissionDenied, "only a super administrator can change the build machine settings")
	}
	if t.Type != "docker" && t.Type != "kubernetes" {
		return t, invalidArgument("role", errors.New("only docker and kubernetes targets can run image builds"))
	}
	arg := sqlc.SetTargetBuildRoleParams{TenantID: t.TenantID, ID: t.ID}
	if role != nil {
		switch *role {
		case "instances":
		case "builder":
			if t.TenantID != ids.PoolTenant {
				return t, invalidArgument("role", errors.New("build machines must be registered in the platform pool"))
			}
			n, err := q.CountLiveInstancesOnTarget(ctx, text(t.ID))
			if err != nil {
				return t, err
			}
			if n > 0 {
				return t, errs.New(errs.CodeInvalidState, "the target still has instances").WithDetails(map[string]any{"instances": n})
			}
		default:
			return t, invalidArgument("role", errors.New("must be instances or builder"))
		}
		arg.Role, changed["role"] = text(*role), *role
	}
	if buildEnabled != nil {
		arg.BuildEnabled, changed["build_enabled"] = pgtype.Bool{Bool: *buildEnabled, Valid: true}, *buildEnabled
	}
	return q.SetTargetBuildRole(ctx, arg)
}

func (s *TargetService) SetVisibility(ctx context.Context, targetID, mode string, projectIDs []string) (*TargetView, error) {
	projectIDs = dedupe(projectIDs)
	if err := domain.ValidateVisibility(mode, projectIDs); err != nil {
		return nil, invalidArgument("mode", err)
	}
	var out *TargetView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if err != nil {
			return notFoundOr(err, "target")
		}
		if mode == "projects" {
			n, err := q.CountProjectsByIDs(ctx, sqlc.CountProjectsByIDsParams{TenantID: sc.tenantID, Ids: projectIDs})
			if err != nil {
				return err
			}
			if n != int64(len(projectIDs)) {
				return errs.NotFound("project")
			}
		}
		if err := q.SetTargetVisibility(ctx, sqlc.SetTargetVisibilityParams{TenantID: sc.tenantID, ID: t.ID, Visibility: mode}); err != nil {
			return err
		}
		if err := q.DeleteTargetAssignments(ctx, sqlc.DeleteTargetAssignmentsParams{TenantID: sc.tenantID, TargetID: t.ID}); err != nil {
			return err
		}
		if mode == "projects" {
			for _, pid := range projectIDs {
				if err := q.AddTargetAssignment(ctx, sqlc.AddTargetAssignmentParams{TargetID: t.ID, ProjectID: pid, TenantID: sc.tenantID}); err != nil {
					return err
				}
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "setTargetVisibility", ResourceType: "target", ResourceID: t.ID,
			Params: map[string]any{"mode": mode, "project_ids": projectIDs},
		}); err != nil {
			return err
		}
		t.Visibility = mode
		out, err = s.view(ctx, q, t)
		return err
	})
	return out, err
}

func (s *TargetService) Delete(ctx context.Context, targetID string) error {
	return s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		if _, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: sc.tenantID, ID: targetID}); err != nil {
			return notFoundOr(err, "target")
		}
		n, err := q.CountTargetNodes(ctx, sqlc.CountTargetNodesParams{TenantID: sc.tenantID, TargetID: targetID})
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.Wrap(errs.CodeInvalidState, domain.ErrTargetHasNodes.Error(), domain.ErrTargetHasNodes)
		}
		var liveInstances int64
		if sc.tenantID == ids.PoolTenant {
			liveInstances, err = q.CountLiveInstancesOnTarget(ctx, text(targetID))
		} else {
			liveInstances, err = q.CountTargetLiveInstances(ctx, sqlc.CountTargetLiveInstancesParams{TenantID: sc.tenantID, TargetID: text(targetID)})
		}
		if err != nil {
			return err
		}
		if liveInstances > 0 {
			return errs.New(errs.CodeInvalidState, "target still has active instances").
				WithDetails(map[string]any{"reason": "target_has_instances", "instances": liveInstances})
		}
		evalTrials, err := q.CountTenantTargetEvalTrials(ctx, sqlc.CountTenantTargetEvalTrialsParams{TenantID: sc.tenantID, TargetID: targetID})
		if err != nil {
			return err
		}
		if evalTrials > 0 {
			return errs.New(errs.CodeInvalidState, "target is referenced by evaluation trials").
				WithDetails(map[string]any{"reason": "eval_trials_reference", "trials": evalTrials})
		}
		rows, err := q.DeleteTarget(ctx, sqlc.DeleteTargetParams{TenantID: sc.tenantID, ID: targetID})
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23503" {
				if strings.Contains(pgErr.ConstraintName, "eval_trials") || pgErr.TableName == "eval_trials" {
					return errs.New(errs.CodeInvalidState, "target is referenced by evaluation trials").
						WithDetails(map[string]any{"reason": "eval_trials_reference"})
				}
				if strings.Contains(pgErr.ConstraintName, "agent_instances") || pgErr.TableName == "agent_instances" {
					return errs.New(errs.CodeInvalidState, "target still has active instances").
						WithDetails(map[string]any{"reason": "target_has_instances"})
				}
			}
			return err
		}
		if rows == 0 {
			return errs.NotFound("target")
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "deleteTarget", ResourceType: "target", ResourceID: targetID})
	})
}

type RegistrationToken struct {
	Token          string
	ExpiresAt      time.Time
	InstallCommand string
}

func (s *TargetService) CreateRegistrationToken(ctx context.Context, targetID string) (*RegistrationToken, error) {
	if s.install.CAFingerprint == "" {
		return nil, errs.New(errs.CodeUnavailable, "node enrollment is not configured on this platform")
	}
	var out *RegistrationToken
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if err != nil {
			return notFoundOr(err, "target")
		}
		if t.Type == "sandbox" {
			return errs.New(errs.CodeInvalidState, "sandbox platforms have no nodes to register").WithDetails(map[string]any{"type": t.Type})
		}
		if t.AccessMode == AccessModeAPI {
			return errs.New(errs.CodeInvalidState, "the target is connected through the Kubernetes API and does not register nodes").
				WithDetails(map[string]any{"access_mode": t.AccessMode})
		}
		out, err = s.issueRegistrationToken(ctx, q, sc, t)
		return err
	})
	return out, err
}

func (s *TargetService) issueRegistrationToken(ctx context.Context, q *sqlc.Queries, sc tenantScope, t sqlc.ExecutionTarget) (*RegistrationToken, error) {
	token, hash, err := auth.NewOpaqueToken(NodeTokenPrefix)
	if err != nil {
		return nil, err
	}
	exp := s.clock.Now().Add(s.install.RegistrationTTL)
	rec, err := q.CreateRegistrationToken(ctx, sqlc.CreateRegistrationTokenParams{
		ID: ids.New(ids.RegistrationToken), TenantID: sc.tenantID, TargetID: t.ID, TokenHash: hash,
		ExpiresAt: ts(exp), CreatedBy: text(sc.userID),
	})
	if err != nil {
		return nil, err
	}
	out := &RegistrationToken{Token: token, ExpiresAt: exp, InstallCommand: s.installCommand(t.Type, token)}
	return out, s.audit.Record(ctx, q, audit.Entry{
		Action: "createRegistrationToken", ResourceType: "target", ResourceID: t.ID,
		Params: map[string]any{"token_id": rec.ID, "expires_at": exp},
	})
}

func (s *TargetService) installCommand(targetType, token string) string {
	i := s.install
	// Quote even deployment configuration: this command is pasted into a shell.
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\"'\"'") + "'" }
	protocols, dev := "=https", ""
	u, _ := url.Parse(i.PublicURL)
	if i.Development && u != nil && u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1") {
		protocols, dev = "=https,http", " --development"
	}
	if targetType == "kubernetes" {
		// 令牌经 --set-file 从临时文件读取，避免暴露于进程参数。
		// 先 curl 落盘再安装：helm 直接装 URL 会扫描本机全部仓库，任一缺索引即失败。
		fetch, chart := "", `"$og_tmp/opengent-operator.tgz"`
		if i.OperatorChart == "" {
			fetch = fmt.Sprintf(`curl -fsSL --proto %s --proto-redir '=https' %s -o "$og_tmp/opengent-operator.tgz"; `,
				quote(protocols), quote(strings.TrimRight(i.PublicURL, "/")+"/install/opengent-operator.tgz"))
		} else {
			chart = quote(i.OperatorChart)
			if i.OperatorChartVersion != "" {
				chart += " --version " + quote(i.OperatorChartVersion)
			}
		}
		return fmt.Sprintf(`(set +x; set -euo pipefail; umask 077; og_tmp=$(mktemp -d); trap 'rm -rf "$og_tmp"' EXIT; printf '%%s' %s > "$og_tmp/token"; %shelm upgrade --install opengent-operator %s --namespace opengent-system --create-namespace --set-string platform.enrollAddr=%s --set-string platform.hubAddr=%s --set-string platform.serverName=%s --set-string platform.caFingerprint=%s --set-file registration.token="$og_tmp/token")`,
			quote(token), fetch, chart, quote(i.EnrollAddr), quote(i.HubAddr), quote(i.ServerName), quote(i.CAFingerprint))
	}
	// printf is a shell builtin; the one-time token never becomes a subprocess argument.
	return fmt.Sprintf(`(set +x; set -euo pipefail; umask 077; og_token_file=$(mktemp); trap 'rm -f "$og_token_file"' EXIT; printf '%%s' %s > "$og_token_file"; curl -fsSL --proto %s --proto-redir '=https' %s | sudo bash -s -- --url %s --mode %s --enroll %s --hub %s --server-name %s --ca-fingerprint %s --token-file "$og_token_file"%s)`,
		quote(token), quote(protocols), quote(strings.TrimRight(i.PublicURL, "/")+"/install/node.sh"), quote(i.PublicURL), quote(targetType), quote(i.EnrollAddr), quote(i.HubAddr), quote(i.ServerName), quote(i.CAFingerprint), dev)
}

func (s *TargetService) ListNodes(ctx context.Context, targetID string) ([]NodeInfo, error) {
	v, err := s.Get(ctx, targetID)
	if err != nil {
		return nil, err
	}
	return v.Nodes, nil
}

func (s *TargetService) SetNodeScheduling(ctx context.Context, targetID, nodeID, op string) (*NodeInfo, error) {
	var cordoned, draining bool
	switch op {
	case "cordon":
		cordoned = true
	case "uncordon":
	case "drain":
		cordoned, draining = true, true
	default:
		return nil, invalidArgument("op", errors.New("unknown node operation"))
	}
	var out *NodeInfo
	err := s.manageTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, sc tenantScope) error {
		n, err := q.SetNodeScheduling(ctx, sqlc.SetNodeSchedulingParams{
			TenantID: sc.tenantID, TargetID: targetID, ID: nodeID, Cordoned: cordoned, Draining: draining,
		})
		if err != nil {
			return notFoundOr(err, "node")
		}
		drained := 0
		if op == "drain" {
			instances, err := q.ListInstancesToDrain(ctx, sqlc.ListInstancesToDrainParams{TenantID: sc.tenantID, NodeID: text(nodeID)})
			if err != nil {
				return err
			}
			for _, inst := range instances {
				if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
					TenantID: inst.TenantID, ID: inst.ID, DesiredState: string(domain.StateHibernated),
				}); err != nil {
					return err
				}
				if inst.State != string(domain.StateRunning) {
					continue
				}
				if _, _, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpHibernate, domain.StateHibernating, lifecycle.Actor{System: true}, ""); err != nil {
					if errors.Is(err, domain.ErrOperationInProgress) {
						continue
					}
					return err
				}
				drained++
			}
		}
		node := newNodeInfo(n, domain.NodeStatus(timePtr(n.LastHeartbeatAt), s.clock.Now()))
		out = &node
		return s.audit.Record(ctx, q, audit.Entry{
			Action: op + "Node", ResourceType: "node", ResourceID: nodeID, Params: map[string]any{"target_id": targetID, "instances_started": drained},
		})
	})
	return out, err
}

func (s *TargetService) DeleteNode(ctx context.Context, targetID, nodeID string) error {
	return s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		if _, err := q.GetTargetNode(ctx, sqlc.GetTargetNodeParams{TenantID: sc.tenantID, TargetID: targetID, ID: nodeID}); err != nil {
			return notFoundOr(err, "node")
		}
		n, err := q.DeleteTargetNode(ctx, sqlc.DeleteTargetNodeParams{TenantID: sc.tenantID, TargetID: targetID, ID: nodeID})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.New(errs.CodeInvalidState, "delete or purge instances on this node first").WithDetails(map[string]any{"instances": true})
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "deleteTargetNode", ResourceType: "node", ResourceID: nodeID, Params: map[string]any{"target_id": targetID}})
	})
}

type tenantScope struct {
	tenantID string
	userID   string
}

func (s *TargetService) manage(ctx context.Context, fn func(q *sqlc.Queries, sc tenantScope) error) error {
	return s.manageTx(ctx, func(q *sqlc.Queries, _ pgx.Tx, sc tenantScope) error { return fn(q, sc) })
}

func (s *TargetService) manageTx(ctx context.Context, fn func(q *sqlc.Queries, tx pgx.Tx, sc tenantScope) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.TargetManage); err != nil {
		return err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	if sc.TenantID == ids.PoolTenant {
		// 资源池节点承载多租户实例，排空/移除须切平台作用域（仅超管可进资源池租户）。
		scope.Platform = true
	}
	if err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		return fn(q, tx, tenantScope{tenantID: sc.TenantID, userID: p.UserID})
	}); err != nil {
		return fmt.Errorf("target: %w", err)
	}
	return nil
}

func labelsJSON(labels map[string]string) ([]byte, error) {
	if labels == nil {
		labels = map[string]string{}
	}
	if len(labels) > 50 {
		return nil, invalidArgument("labels", errors.New("at most 50 labels"))
	}
	for k, v := range labels {
		if k == "" || len(k) > 63 || len(v) > 255 || strings.ContainsAny(k, " \t\n") {
			return nil, invalidArgument("labels", fmt.Errorf("invalid label %q", k))
		}
	}
	return json.Marshal(labels)
}
