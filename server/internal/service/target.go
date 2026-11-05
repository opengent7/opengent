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
	"time"

	"github.com/jackc/pgx/v5"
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
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

// NodeTokenPrefix 是节点注册令牌的前缀。
const NodeTokenPrefix = "ogn_"

// InstallInfo 是生成节点安装命令所需的平台信息；CAFingerprint 为空表示节点接入未启用。
type InstallInfo struct {
	Development     bool
	PublicURL       string
	EnrollAddr      string
	HubAddr         string
	ServerName      string
	CAFingerprint   string
	RegistrationTTL time.Duration
	// OperatorChart 非空时覆盖 Operator Chart 的地址（默认 {PublicURL}/install/opengent-operator.tgz），并以 OperatorChartVersion
	// 固定版本（与控制面同版本）。
	OperatorChart        string
	OperatorChartVersion string
	// CredentialAddr 是实例访问模型凭据代换端点的 host:port（D-057）；为空表示未启用。
	CredentialAddr string
	// Relay 是部署配置的公网中继地址（tunnel.relay_entry，D-080）；Enroll 为空表示部署没有中继。沙箱目标选择
	// platform_entry=relay 时代替上面三个地址。
	Relay PlatformAddrs
}

// TargetService 管理执行目标（机器）与节点（需求文档 §6.8.7、§8；M1a 任务 B2）。
type TargetService struct {
	store   Store
	audit   *audit.Recorder
	clock   clock.Clock
	install InstallInfo
	queue   *lifecycle.Queue
	// box 加密 K8s API 直连凭据（模式 B）；k8sCheck 为空时用 k8s.Check 访问集群。
	box      *secret.Box
	k8sCheck K8sChecker
	// sandboxDrivers 是已通过一致性测试的沙箱平台驱动（M2 U5）。
	sandboxDrivers map[string]SandboxDriver
	// notifier 在凭据失效 / 恢复时通知租户管理员（为空时只写审计）。
	notifier *notify.Notifier
	logger   *slog.Logger
	// customImages 表示平台开启了自定义镜像构建服务（SetCustomImagesEnabled）。
	customImages bool
	// sshDial 建立 SSH 连接（为空时直接连接；测试中替换），用于经 SSH 代为安装（M4 S4）。
	sshDial SSHDialer
	// lookupHost 解析平台地址的主机名（凭据校验的入口提示；为空时用系统解析器，测试中替换）。
	lookupHost func(ctx context.Context, host string) ([]netip.Addr, error)
	// egress 翻译沙箱目标的原生出站策略（M7-6；为空时不能选择 egress_mode=platform）。
	egress EgressTranslator
	// sessionWindow 是计划内重启的窗口（sandbox.session_restart_window）：目标的 session_cap 非 0 时必须长于它。
	sessionWindow time.Duration
}

// NewTargetService 创建 TargetService。
func NewTargetService(s Store, rec *audit.Recorder, c clock.Clock, install InstallInfo, queue *lifecycle.Queue) *TargetService {
	if install.RegistrationTTL <= 0 {
		install.RegistrationTTL = 24 * time.Hour
	}
	return &TargetService{store: s, audit: rec, clock: c, install: install, queue: queue}
}

// NodeInfo 是节点及其按心跳计算的状态。
type NodeInfo struct {
	sqlc.TargetNode
	Status string
}

// TargetView 是目标、可见范围、节点与汇总状态。
type TargetView struct {
	sqlc.ExecutionTarget
	ProjectIDs []string
	Nodes      []NodeInfo
	Status     string
	// OwnerName 是成员自助目标所有者的当前显示名；目标失去所有者时为空。
	OwnerName string
	// Sandbox 是沙箱平台目标的配置摘要（其他类型为 nil）。
	Sandbox *SandboxTargetView
	// Pool 表示平台资源池的机器（M6 R）。
	Pool bool
}

func (s *TargetService) view(ctx context.Context, q *sqlc.Queries, t sqlc.ExecutionTarget) (*TargetView, error) {
	v := &TargetView{ExecutionTarget: t, ProjectIDs: []string{}, Pool: t.TenantID == ids.PoolTenant}
	if t.OwnerID.Valid {
		owner, err := q.GetUser(ctx, t.OwnerID.String)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			v.OwnerName = owner.Name
		}
	}
	nodes, err := q.ListTargetNodes(ctx, sqlc.ListTargetNodesParams{TenantID: t.TenantID, TargetID: t.ID})
	if err != nil {
		return nil, err
	}
	s.fillNodes(v, nodes)
	if sc, ok := tenant.FromContext(ctx); v.Pool && (!ok || sc.TenantID != ids.PoolTenant) {
		// 使用资源池的租户只看到资源池标记、名称与状态，看不到节点（主机名、地址与容量）与标签（§6.8.7）。
		v.Nodes = []NodeInfo{}
		v.Labels = []byte("{}")
		v.CreatedBy = pgtype.Text{}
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
		v.Nodes = append(v.Nodes, NodeInfo{TargetNode: n, Status: st})
		views = append(views, domain.NodeView{Status: st, Cordoned: n.Cordoned})
	}
	v.Status = domain.TargetStatus(views)
}

// List 返回调用者可见的机器：租户管理员看到全部；其他成员只看到所属项目可用的机器。
// projectID 非空时只返回该项目可用的机器（调用者须能看到该项目）。
func (s *TargetService) List(ctx context.Context, projectID string) ([]*TargetView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	var out []*TargetView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		var targets []sqlc.ExecutionTarget
		switch {
		case projectID != "":
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
			targets, err = q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
				TenantID: sc.TenantID, ProjectIds: []string{projectID}, OwnerID: text(p.UserID),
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
				TenantID: sc.TenantID, UserID: text(p.UserID), OwnerID: text(p.UserID),
			})
		}
		if err != nil {
			return err
		}
		own, err := ownProjectFilter(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		out = make([]*TargetView, 0, len(targets))
		for _, t := range targets {
			v, err := s.view(ctx, q, t)
			if err != nil {
				return err
			}
			own(v)
			out = append(out, v)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list targets in %s: %w", sc.TenantID, err)
	}
	return out, nil
}

// targetsHiddenFrom 判定租户安全策略 targets_require_project_membership 开启时（第 198 项）userID 是否不属于任何项目，
// 这时机器与节点对他不可见（列表为空、详情 NOT_FOUND）。只用于不能查看全部机器的调用者。
func targetsHiddenFrom(ctx context.Context, q *sqlc.Queries, tenantID, userID string) (bool, error) {
	pol, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil || !pol.TargetsRequireProjectMembership {
		return false, err
	}
	member, err := q.UserInAnyProject(ctx, sqlc.UserInAnyProjectParams{TenantID: tenantID, UserID: userID})
	return !member, err
}

// ownProjectFilter 返回机器视图的项目过滤（第 334 项）：能管理机器（查看全部机器）的调用者看到全部指定项目；其他调用者只看到其中自己
// 所属的项目，不会从机器详情得知其他项目的 ID。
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

// projectVisible 校验调用者能看到项目，否则返回 NOT_FOUND。
func projectVisible(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, p authz.Principal) error {
	if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID}); errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("project")
	} else if err != nil {
		return err
	}
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: tenantID, ProjectID: projectID, UserID: p.UserID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return authz.CanProject(p, role, authz.ProjectRead)
}

// Get 返回机器详情。普通成员只能看到所属项目可用的机器，否则 NOT_FOUND。
func (s *TargetService) Get(ctx context.Context, targetID string) (*TargetView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	var out *TargetView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		var t sqlc.ExecutionTarget
		if authz.CanTenant(p, authz.TargetListAll) == nil {
			t, err = q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.TenantID, ID: targetID})
			if errors.Is(err, pgx.ErrNoRows) {
				// 分配给本租户的资源池机器（只读）。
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
					TenantID: sc.TenantID, TargetID: text(targetID), UserID: text(p.UserID), OwnerID: text(p.UserID),
				})
			}
			if err == nil && len(targets) == 0 {
				err = pgx.ErrNoRows
			} else if err == nil {
				t = targets[0]
			}
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return err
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

// CreateTargetInput 是接入机器的参数。
type CreateTargetInput struct {
	Name            string
	Type            string
	MinSandboxLevel string
	Labels          map[string]string
	// AccessMode 为 agent（默认）或 api（K8s API 直连，只适用于 kubernetes）。
	AccessMode string
	// Sandbox 是沙箱平台目标的配置（type=sandbox 时必填）。
	Sandbox *domain.SandboxTarget
}

// Create 新建执行目标（租户管理员），默认租户共享。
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
		// SSH 主机只有 L1 隔离（§8.5.3），不能声明更高的沙箱等级。
		return nil, invalidArgument("min_sandbox_level", errors.New("ssh targets only provide the standard sandbox level"))
	}
	if in.AccessMode == "" {
		in.AccessMode = AccessModeAgent
	}
	if in.AccessMode != AccessModeAgent && (in.AccessMode != AccessModeAPI || in.Type != "kubernetes") {
		return nil, invalidArgument("access_mode", errors.New("access_mode must be agent, or api for kubernetes targets"))
	}
	if sc, ok := tenant.FromContext(ctx); ok && sc.TenantID == ids.PoolTenant {
		// 平台资源池（M6 R）：只接入 Agent 模式的 Docker 与 K8s，最低沙箱等级至少 gVisor。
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
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	labels, err := labelsJSON(in.Labels)
	if err != nil {
		return nil, err
	}
	// 成员自助路径只允许创建自己的 SSH 目标，并由服务端固定 owner 可见范围。
	if sc, p, scopeErr := scopeAndPrincipal(ctx); scopeErr == nil && authz.CanTenant(p, authz.TargetManage) != nil {
		if err := authz.CanTenant(p, authz.TargetSelfServe); err != nil {
			return nil, err
		}
		// 服务账号不能拥有机器：它的实例归属成员，自己的机器不会被使用，管理员又只读、无法清理。
		if in.Type != "ssh" || in.AccessMode != AccessModeAgent || in.Sandbox != nil || ids.IsServiceAccount(p.UserID) {
			return nil, errs.New(errs.CodePermissionDenied, "members may self-serve SSH targets only").WithDetails(map[string]any{"reason": "member_ssh_target_owner_only"})
		}
		var out *TargetView
		err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if err := memberSSHTargetsEnabled(ctx, q, sc.TenantID); err != nil {
				return err
			}
			t, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
				ID: ids.New(ids.Target), TenantID: sc.TenantID, Name: name, Type: in.Type,
				MinSandboxLevel: "standard", Labels: labels, CreatedBy: text(p.UserID), AccessMode: AccessModeAgent,
				Visibility: "owner", OwnerID: text(p.UserID),
			})
			if isUniqueViolation(err) {
				return errs.New(errs.CodeConflict, "a target with this name already exists").WithDetails(map[string]any{"field": "name"})
			}
			if err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "createTarget", ResourceType: "target", ResourceID: t.ID,
				Params: map[string]any{"name": name, "type": in.Type, "access_mode": in.AccessMode, "visibility": "owner", "owner_id": p.UserID, "self_served": true},
			}); err != nil {
				return err
			}
			out, err = s.view(ctx, q, t)
			return err
		})
		return out, err
	} else if scopeErr != nil {
		return nil, scopeErr
	}
	var out *TargetView
	err = s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
			ID: ids.New(ids.Target), TenantID: sc.tenantID, Name: name, Type: in.Type,
			MinSandboxLevel: in.MinSandboxLevel, Labels: labels, CreatedBy: text(sc.userID), AccessMode: in.AccessMode,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a target with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		params := map[string]any{"name": name, "type": in.Type, "access_mode": in.AccessMode}
		if in.Sandbox != nil {
			if err := s.createSandboxConfig(ctx, q, sc, t.ID, *in.Sandbox); err != nil {
				return err
			}
			params["driver"], params["hosting"], params["endpoint"] = in.Sandbox.Driver, in.Sandbox.Hosting, in.Sandbox.Endpoint
			params["region"], params["data_processor"] = in.Sandbox.Region, in.Sandbox.DataProcessor
			params["platform_entry"] = cmp.Or(in.Sandbox.PlatformEntry, domain.PlatformEntryDirect)
			params["platform_entry_migration"] = cmp.Or(in.Sandbox.PlatformEntryMigration, domain.PlatformEntryKeepUntilRebuild)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createTarget", ResourceType: "target", ResourceID: t.ID, Params: params,
		}); err != nil {
			return err
		}
		out, err = s.view(ctx, q, t)
		return err
	})
	return out, err
}

// TargetUpdate 是机器的可修改字段；nil 表示不修改。
type TargetUpdate struct {
	Name            *string
	MinSandboxLevel *string
	Labels          map[string]string
	// PlatformEntry 是沙箱目标的平台入口（direct / relay，D-080）；只用于沙箱平台目标，只影响之后新建的沙箱。
	PlatformEntry *string
	// PlatformEntryMigration 是修改入口后已有实例的处理（keep_until_rebuild / rebuild_on_next_wake，确认事项 54）；只用于沙箱平台目标。
	PlatformEntryMigration *string
	// EgressMode 是沙箱目标的出站方式（tunnel / platform，M7-6）；改为 platform 需要 AcknowledgeEgressLosses。
	EgressMode              *string
	AcknowledgeEgressLosses bool
	// SandboxSettings 是沙箱目标创建后可以修改的设置（D-083）；只用于沙箱平台目标，省略的项不变。
	SandboxSettings *domain.SandboxTargetSettingsPatch
	// Role 与 BuildEnabled 是自定义镜像构建机的设置（CI3 / CI7a），只有超级管理员可以修改：role = builder 只用于平台资源池
	// 租户中的 Docker 机器与 K8s / K3s 集群；build_enabled 让租户的这类机器兼作本租户的构建机（部署允许时生效）。
	Role         *string
	BuildEnabled *bool
}

// Update 修改机器（租户管理员；构建机设置只限超级管理员）。
func (s *TargetService) Update(ctx context.Context, targetID string, in TargetUpdate) (*TargetView, error) {
	if sc, p, err := scopeAndPrincipal(ctx); err != nil {
		return nil, err
	} else if authz.CanTenant(p, authz.TargetManage) != nil {
		if err := authz.CanTenant(p, authz.TargetSelfServe); err != nil {
			return nil, err
		}
		if in.MinSandboxLevel != nil || in.PlatformEntry != nil || in.PlatformEntryMigration != nil || in.EgressMode != nil || in.SandboxSettings != nil || in.Role != nil || in.BuildEnabled != nil {
			return nil, errs.New(errs.CodePermissionDenied, "members may only rename or relabel their SSH targets").WithDetails(map[string]any{"reason": "member_ssh_target_owner_only"})
		}
		return s.updateMemberTarget(ctx, sc.TenantID, p.UserID, targetID, in)
	}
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
	var out *TargetView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		arg.TenantID = sc.tenantID
		current, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return err
		}
		if current.OwnerID.Valid {
			return errs.New(errs.CodePermissionDenied, "member-owned targets are read-only to administrators")
		}
		t, err := q.UpdateTarget(ctx, arg)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a target with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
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
	if err == nil && in.EgressMode != nil && s.queue != nil {
		// 运行中实例的原生策略立即下发或收回（失败时由每 30 秒的周期同步补上）。
		if qerr := s.queue.EnqueueEgressSyncNow(ctx); qerr != nil {
			s.log().WarnContext(ctx, "enqueue egress sync after an egress mode change", "target_id", targetID, "error", qerr)
		}
	}
	return out, err
}

func (s *TargetService) updateMemberTarget(ctx context.Context, tenantID, userID, targetID string, in TargetUpdate) (*TargetView, error) {
	arg := sqlc.UpdateTargetParams{TenantID: tenantID, ID: targetID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return nil, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.Labels != nil {
		labels, err := labelsJSON(in.Labels)
		if err != nil {
			return nil, err
		}
		arg.Labels, changed["labels"] = labels, in.Labels
	}
	var out *TargetView
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: tenantID, ID: targetID})
		if err := memberOwnedTarget(t, err, userID); err != nil {
			return err
		}
		if !arg.Name.Valid && arg.Labels == nil {
			out, err = s.view(ctx, q, t)
			return err
		}
		t, err = q.UpdateTarget(ctx, arg)
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a target with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "updateTarget", ResourceType: "target", ResourceID: t.ID, Params: changed}); err != nil {
			return err
		}
		out, err = s.view(ctx, q, t)
		return err
	})
	return out, err
}

// setBuildRole 设置构建机角色（超级管理员）。构建机是 Docker 机器或 K8s / K3s 集群（CI7a）；role = builder 只用于平台资源池
// 租户（服务全部租户的构建，不运行实例），仍有实例的机器不能改为构建机。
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

// SetVisibility 设置可见范围（租户管理员）。收回项目的使用权后，该项目在这台机器上已有的实例继续运行，
// 只是不能再新建（需求文档 §6.8.7），因此这里只改分配，不触碰实例。
func (s *TargetService) SetVisibility(ctx context.Context, targetID, mode string, projectIDs []string) (*TargetView, error) {
	projectIDs = dedupe(projectIDs)
	if err := domain.ValidateVisibility(mode, projectIDs); err != nil {
		return nil, invalidArgument("mode", err)
	}
	var out *TargetView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return err
		}
		if t.OwnerID.Valid {
			return errs.New(errs.CodePermissionDenied, "member-owned targets cannot change visibility")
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

// Delete 删除机器（租户管理员）；仍有节点时拒绝，先移除节点。
func (s *TargetService) Delete(ctx context.Context, targetID string) error {
	if sc, p, err := scopeAndPrincipal(ctx); err != nil {
		return err
	} else if authz.CanTenant(p, authz.TargetManage) != nil {
		if err := authz.CanTenant(p, authz.TargetSelfServe); err != nil {
			return err
		}
		return s.deleteMemberTarget(ctx, sc.TenantID, p.UserID, targetID)
	}
	return s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: sc.tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		} else if err != nil {
			return err
		}
		if t.OwnerID.Valid {
			return errs.New(errs.CodePermissionDenied, "member-owned targets are read-only to administrators")
		}
		n, err := q.CountTargetNodes(ctx, sqlc.CountTargetNodesParams{TenantID: sc.tenantID, TargetID: targetID})
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.Wrap(errs.CodeInvalidState, domain.ErrTargetHasNodes.Error(), domain.ErrTargetHasNodes)
		}
		rows, err := q.DeleteTarget(ctx, sqlc.DeleteTargetParams{TenantID: sc.tenantID, ID: targetID})
		if err != nil {
			return err
		}
		if rows == 0 {
			return errs.NotFound("target")
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "deleteTarget", ResourceType: "target", ResourceID: targetID})
	})
}

func (s *TargetService) deleteMemberTarget(ctx context.Context, tenantID, userID, targetID string) error {
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		t, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: tenantID, ID: targetID})
		if err := memberOwnedTarget(t, err, userID); err != nil {
			return err
		}
		n, err := q.CountTargetNodes(ctx, sqlc.CountTargetNodesParams{TenantID: tenantID, TargetID: targetID})
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.Wrap(errs.CodeInvalidState, domain.ErrTargetHasNodes.Error(), domain.ErrTargetHasNodes)
		}
		if _, err := q.DeleteTarget(ctx, sqlc.DeleteTargetParams{TenantID: tenantID, ID: targetID}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "deleteTarget", ResourceType: "target", ResourceID: targetID})
	})
}

// RegistrationToken 是新建的注册令牌与安装命令。Token 只在此返回一次。
type RegistrationToken struct {
	Token          string
	ExpiresAt      time.Time
	InstallCommand string
}

// CreateRegistrationToken 为机器生成一次性注册令牌（默认 24 小时有效）与安装命令（租户管理员）。
func (s *TargetService) CreateRegistrationToken(ctx context.Context, targetID string) (*RegistrationToken, error) {
	var out *RegistrationToken
	if sc, p, err := scopeAndPrincipal(ctx); err == nil && authz.CanTenant(p, authz.TargetManage) != nil {
		if err := authz.CanTenant(p, authz.TargetSelfServe); err != nil {
			return nil, err
		}
		var out *RegistrationToken
		err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.TenantID, ID: targetID})
			if err := memberOwnedTarget(t, err, p.UserID); err != nil {
				return err
			}
			if err := memberSSHTargetsEnabled(ctx, q, sc.TenantID); err != nil {
				return err
			}
			if s.install.CAFingerprint == "" {
				return errs.New(errs.CodeUnavailable, "node enrollment is not configured on this platform")
			}
			out, err = s.issueRegistrationToken(ctx, q, tenantScope{tenantID: sc.TenantID, userID: p.UserID}, t)
			return err
		})
		return out, err
	} else if err != nil {
		return nil, err
	}
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return err
		}
		if t.OwnerID.Valid {
			return errs.New(errs.CodePermissionDenied, "member-owned targets are read-only to administrators")
		}
		if t.Type == "sandbox" {
			return errs.New(errs.CodeInvalidState, "sandbox platforms have no nodes to register").WithDetails(map[string]any{"type": t.Type})
		}
		if t.AccessMode == AccessModeAPI {
			// 同一个集群只能选择一种接入方式（需求文档 §8.3.1）。
			return errs.New(errs.CodeInvalidState, "the target is connected through the Kubernetes API and does not register nodes").
				WithDetails(map[string]any{"access_mode": t.AccessMode})
		}
		if s.install.CAFingerprint == "" {
			return errs.New(errs.CodeUnavailable, "node enrollment is not configured on this platform")
		}
		out, err = s.issueRegistrationToken(ctx, q, sc, t)
		return err
	})
	return out, err
}

// issueRegistrationToken 在调用方的事务中签发一次性注册令牌并写审计。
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

// installCommand 生成节点安装命令（需求文档 §8.4.1）。安装脚本随 Node Agent 发布（M1a 任务 B3）。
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
		// 模式 A（需求文档 §8.3.1）：在能访问目标集群的终端执行 Helm。令牌经 --set-file 从临时文件读取，不出现在进程参数中。
		// 默认先用 curl 下载 Gateway 随镜像提供的同版本 Chart 再从本地文件安装：helm 直接安装 URL 时会先遍历本机配置的
		// Chart 仓库，任一仓库缺少索引缓存就会失败。配置了其他 Chart 地址时由 helm 获取，并固定为与控制面相同的版本。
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
	// printf is a shell builtin; the one-time token never becomes a subprocess argument. og_sudo lets root run the
	// command on hosts without sudo.
	return fmt.Sprintf(`(set +x; set -euo pipefail; umask 077; og_sudo() { if [ "$(id -u)" -eq 0 ]; then "$@"; else sudo "$@"; fi; }; og_token_file=$(mktemp); trap 'rm -f "$og_token_file"' EXIT; printf '%%s' %s > "$og_token_file"; curl -fsSL --proto %s --proto-redir '=https' %s | og_sudo bash -s -- --url %s --mode %s --enroll %s --hub %s --server-name %s --ca-fingerprint %s --token-file "$og_token_file"%s)`,
		quote(token), quote(protocols), quote(strings.TrimRight(i.PublicURL, "/")+"/install/node.sh"), quote(i.PublicURL), quote(targetType), quote(i.EnrollAddr), quote(i.HubAddr), quote(i.ServerName), quote(i.CAFingerprint), dev)
}

// ListNodes 返回机器的节点。
func (s *TargetService) ListNodes(ctx context.Context, targetID string) ([]NodeInfo, error) {
	v, err := s.Get(ctx, targetID)
	if err != nil {
		return nil, err
	}
	return v.Nodes, nil
}

// SetNodeScheduling 执行 cordon / uncordon / drain（租户管理员）。封锁后不再调度新实例；排空同时封锁，
// 并在实例生命周期就绪后（B5）把运行中实例休眠（不迁移，需求文档 §8.7）。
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
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return err
		}
		if t.OwnerID.Valid {
			return errs.New(errs.CodePermissionDenied, "member-owned targets cannot be cordoned or drained")
		}
		n, err := q.SetNodeScheduling(ctx, sqlc.SetNodeSchedulingParams{
			TenantID: sc.tenantID, TargetID: targetID, ID: nodeID, Cordoned: cordoned, Draining: draining,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("node")
		}
		if err != nil {
			return err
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
		out = &NodeInfo{TargetNode: n, Status: domain.NodeStatus(timePtr(n.LastHeartbeatAt), s.clock.Now())}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: op + "Node", ResourceType: "node", ResourceID: nodeID, Params: map[string]any{"target_id": targetID, "instances_started": drained},
		})
	})
	return out, err
}

// DeleteNode 移除节点（租户管理员）。移除后该节点的证书不能再连上隧道（Hub 在连接时查不到节点即拒绝）。
func (s *TargetService) DeleteNode(ctx context.Context, targetID, nodeID string) error {
	if sc, p, err := scopeAndPrincipal(ctx); err != nil {
		return err
	} else if authz.CanTenant(p, authz.TargetManage) != nil {
		if err := authz.CanTenant(p, authz.TargetSelfServe); err != nil {
			return err
		}
		return s.deleteMemberNode(ctx, sc.TenantID, p.UserID, targetID, nodeID)
	}
	return s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return err
		}
		if t.OwnerID.Valid {
			return errs.New(errs.CodePermissionDenied, "member-owned targets are read-only to administrators")
		}
		if _, err := q.GetTargetNode(ctx, sqlc.GetTargetNodeParams{TenantID: sc.tenantID, TargetID: targetID, ID: nodeID}); errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("node")
		} else if err != nil {
			return err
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

func (s *TargetService) deleteMemberNode(ctx context.Context, tenantID, userID, targetID, nodeID string) error {
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: tenantID, ID: targetID})
		if err := memberOwnedTarget(t, err, userID); err != nil {
			return err
		}
		if _, err := q.GetTargetNode(ctx, sqlc.GetTargetNodeParams{TenantID: tenantID, TargetID: targetID, ID: nodeID}); errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("node")
		} else if err != nil {
			return err
		}
		n, err := q.DeleteTargetNode(ctx, sqlc.DeleteTargetNodeParams{TenantID: tenantID, TargetID: targetID, ID: nodeID})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.New(errs.CodeInvalidState, "delete or purge instances on this node first").WithDetails(map[string]any{"instances": true})
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "deleteTargetNode", ResourceType: "node", ResourceID: nodeID, Params: map[string]any{"target_id": targetID}})
	})
}

// memberSSHTargetsEnabled 在租户关闭 allow_member_ssh_targets 时拒绝成员新接入、签发令牌与 SSH 安装（冻结语义，D-091）。
func memberSSHTargetsEnabled(ctx context.Context, q *sqlc.Queries, tenantID string) error {
	policy, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if !policy.MemberSSHTargetsAllowed() {
		return errs.New(errs.CodePermissionDenied, "member SSH targets are disabled").WithDetails(map[string]any{"reason": "member_ssh_targets_disabled"})
	}
	return nil
}

// memberOwnedTarget 校验成员自助路径读到的目标（err 是读取目标的错误）。不存在、管理员的与其他成员的机器一律得到同一个 403，
// 与引入自助路径前成员得到的响应一致，不泄露目标是否存在（authz 矩阵测试）。
func memberOwnedTarget(t sqlc.ExecutionTarget, err error, userID string) error {
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && isOwnedSSHTarget(t, userID) {
		return nil
	}
	return errs.New(errs.CodePermissionDenied, "members may only manage their own SSH targets").
		WithDetails(map[string]any{"reason": "member_ssh_target_owner_only"})
}

func isOwnedSSHTarget(t sqlc.ExecutionTarget, userID string) bool {
	return t.OwnerID.Valid && t.OwnerID.String == userID && t.Type == "ssh" && t.Visibility == "owner" && t.AccessMode == AccessModeAgent
}

type tenantScope struct {
	tenantID string
	userID   string
}

// manage 校验 TargetManage 后在租户作用域的事务中执行 fn。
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
		// 平台资源池的节点上是各使用者租户的实例：排空、移除节点要看到全部实例（只有超级管理员能进入资源池租户）。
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
