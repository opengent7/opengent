package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// idempotencyWindow 是 Idempotency-Key 的有效期（AGENTS.md §3.3）。
const idempotencyWindow = 24 * time.Hour

// InstanceService 管理实例与生命周期操作（需求文档 §5.2、§6.4、§6.6；M1a 任务 B5）。
// 写操作在事务中改变实例状态、写入 operations 并放入队列，由 lifecycle 控制器异步执行。
type InstanceService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
	queue *lifecycle.Queue
	conn  ConnectOptions
	// snapshots 表示平台配置了对象存储与主密钥，可以执行 :snapshot 与 :rebuild。
	snapshots bool
	// sessionPolicy 计算实例响应中的 planned_restart_at（M7-5；与 SandboxSessionService 使用同一组参数）。
	sessionPolicy domain.SessionRestartPolicy
	// sandboxWakeKind 返回沙箱目标已核实的唤醒方式（6.13 W2，TargetService.SandboxWakeKind）：驱动未注册时为空串，唤醒耗时
	// 估计据此跳过；与 sandbox.wake 的展示规则（未注册时退回默认能力）分开。为空时沙箱目标不给估计。
	sandboxWakeKind func(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (string, error)
	// sandboxCaps 返回沙箱目标的能力（按驱动）：判断能否运行自定义镜像与实例响应的唤醒方式（sandbox.wake）。
	// 为空时沙箱目标都不能运行自定义镜像，实例响应不带 sandbox。
	sandboxCaps   SandboxCapabilities
	buildEnabled  bool
	enqueueBuild  func(context.Context) error
	agentPackages *AgentPackageDelivery
}

// SandboxCapabilities 返回沙箱目标的能力；目标不是 tenantID 的沙箱目标时 ok 为 false。
type SandboxCapabilities func(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (caps provider.Capabilities, ok bool, err error)

// SetSandboxWakeKind 设置沙箱目标已核实唤醒方式的读取。
func (s *InstanceService) SetSandboxWakeKind(fn func(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (string, error)) {
	s.sandboxWakeKind = fn
}

// SetSandboxCapabilities 设置沙箱目标能力的读取。
func (s *InstanceService) SetSandboxCapabilities(fn SandboxCapabilities) {
	s.sandboxCaps = fn
}

// targetRunsCustomImages 报告目标能否运行自定义镜像：节点型目标按类型（domain.TargetSupportsCustomImage），沙箱目标按驱动能力。
func (s *InstanceService) targetRunsCustomImages(ctx context.Context, q *sqlc.Queries, tenantID, targetID, targetType string) (bool, error) {
	if targetType != "sandbox" {
		return domain.TargetSupportsCustomImage(targetType), nil
	}
	if s.sandboxCaps == nil {
		return false, nil
	}
	caps, _, err := s.sandboxCaps(ctx, q, tenantID, targetID)
	return caps.CustomImage, err
}

func errCustomImageUnsupported(field string) error {
	return errs.New(errs.CodeInvalidArgument, "the target cannot run custom images").
		WithDetails(map[string]any{"field": field, "reason": "custom_image_unsupported"})
}

// SetSessionRestartPolicy 设置沙箱会话上限前计划内重启的参数（默认 domain.DefaultSessionRestartPolicy）。
func (s *InstanceService) SetSessionRestartPolicy(p domain.SessionRestartPolicy) { s.sessionPolicy = p }

// PairingIssuer 经实例内 Runtime Agent 签发一次性配对凭据。
type PairingIssuer interface {
	// IssuePairing 返回一次性配对凭据；凭据只能交给实例所有者，不能写日志。
	IssuePairing(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Pairing, error)
}

// ConnectOptions 是 :connect 与 Gateway 票据所需的配置。
type ConnectOptions struct {
	Pairing PairingIssuer
	// EnvDomain、EnvScheme 与 EnvPort 组成实例地址 {scheme}://{instanceId}.{env_domain}[:port]。
	EnvDomain string
	EnvScheme string
	EnvPort   int
	// PreviewDomain 是端口预览域名后缀；为空表示不提供端口预览（也就不能打开 IDE）。
	PreviewDomain string
	// IDE 启动实例内的 code-server；为 nil 时 :open-ide 不可用。
	IDE IDEStarter
	// Sessions 吊销运行中实例内的 T3 会话（`:revoke-sessions`）；为 nil 时只记下待吊销标记。
	Sessions SessionRevoker
	// Logs 读取运行中实例的系统日志（`GET /instances/{id}/logs`）；为 nil 时不可用。
	Logs RuntimeLogReader
	// SandboxRenew 检查并续期运行中的沙箱实例；返回 sandbox.ErrSandboxPaused 时 :connect 自动同步为休眠并唤醒。
	SandboxRenew func(ctx context.Context, inst provider.Instance) error
}

// NewInstanceService 创建 InstanceService。
func NewInstanceService(s Store, rec *audit.Recorder, c clock.Clock, q *lifecycle.Queue, conn ConnectOptions) *InstanceService {
	if conn.EnvScheme == "" {
		conn.EnvScheme = "https"
	}
	return &InstanceService{store: s, audit: rec, clock: c, queue: q, conn: conn, sessionPolicy: domain.DefaultSessionRestartPolicy()}
}

// InstanceOp 是实例与本次操作。
type InstanceOp struct {
	Instance  InstanceView
	Operation OperationView
}

// InstancePage 是一页实例。
type InstancePage struct {
	Items         []InstanceView
	NextPageToken string
}

// InstanceFilter 是实例列表的筛选条件；零值表示不筛选。
type InstanceFilter struct {
	// Scope 为 mine（默认）或 tenant。
	Scope     string
	ProjectID string
	States    []string
	// OwnerID 只在 Scope 为 tenant 时有效。
	OwnerID  string
	TargetID string
	// CustomImageID 只返回当前使用该自定义镜像、或有换到该镜像的待生效变更的实例；镜像须属于本租户。
	CustomImageID string
	// Query 按名称做不区分大小写的包含匹配。
	Query string
}

// InstanceStats 是租户实例按状态的计数（不含已清除）。
type InstanceStats struct {
	Total   int
	ByState map[string]int
}

// Stats 统计当前租户全部实例的状态分布，只限能查看全部实例的租户管理员。
func (s *InstanceService) Stats(ctx context.Context) (*InstanceStats, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.InstanceListAll); err != nil {
		return nil, err
	}
	out := &InstanceStats{ByState: map[string]int{}}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		rows, err := q.CountInstancesByState(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		for _, r := range rows {
			out.ByState[r.State] = int(r.Count)
			out.Total += int(r.Count)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("count instances in %s: %w", sc.TenantID, err)
	}
	return out, nil
}

// List 返回实例。Scope 为 mine 时只有自己的实例；为 tenant 时是调用者可管理的实例（租户管理员为全部，
// 项目管理员为所管理项目中的实例与自己的实例），再按筛选条件过滤。ProjectID 非空时调用者须能看到该项目。
func (s *InstanceService) List(ctx context.Context, f InstanceFilter, pageSize int, pageToken string) (*InstancePage, error) {
	scope, projectID := f.Scope, f.ProjectID
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	afterAt, afterID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(pageSize)
	arg := sqlc.ListInstancesPageParams{
		TenantID: sc.TenantID, AfterCreatedAt: afterAt, AfterID: afterID,
		PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
	}
	switch scope {
	case "", "mine":
		arg.OwnerID = text(p.UserID)
	case "tenant":
		if authz.CanTenant(p, authz.InstanceListAll) != nil { // 自己的实例与所管理项目中的实例
			arg.AdminUserID = text(p.UserID)
		}
	default:
		return nil, invalidArgument("scope", errors.New("scope must be mine or tenant"))
	}
	if projectID != "" {
		arg.ProjectID = text(projectID)
	}
	if scope == "tenant" && f.OwnerID != "" {
		arg.OwnerID = text(f.OwnerID)
	}
	for _, st := range f.States {
		if !slices.Contains(domain.AllInstanceStates, domain.InstanceState(st)) {
			return nil, invalidArgument("state", fmt.Errorf("unknown state %q", st))
		}
	}
	if len(f.States) > 0 {
		arg.States = f.States
	}
	arg.TargetID = optText(f.TargetID)
	arg.CustomImageID = optText(f.CustomImageID)
	arg.Q = optText(likeEscape(f.Query))
	var rows []sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
		}
		if f.CustomImageID != "" {
			// 其他租户或不存在的镜像返回 404（与 project_id 一致），而不是空列表。
			if _, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: sc.TenantID, ID: f.CustomImageID}); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("custom image")
				}
				return err
			}
		}
		rows, err = q.ListInstancesPage(ctx, arg)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list instances in %s: %w", sc.TenantID, err)
	}
	page := &InstancePage{}
	if len(rows) > size {
		rows = rows[:size]
		last := rows[size-1]
		page.NextPageToken = pagination.Encode(pagination.Cursor{
			CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID,
		})
	}
	page.Items = newInstanceViews(rows)
	return page, nil
}

// instanceAccess 校验调用者对实例的访问，返回是否以管理员身份操作。
func instanceAccess(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, p authz.Principal) (bool, error) {
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
		TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: p.UserID,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	return authz.CanInstance(p, role, inst.OwnerID == p.UserID)
}

// Get 返回实例详情。
func (s *InstanceService) Get(ctx context.Context, instanceID string) (InstanceView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return InstanceView{}, err
	}
	var out sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		out = inst
		return nil
	})
	if err != nil {
		return InstanceView{}, fmt.Errorf("get instance %s: %w", instanceID, err)
	}
	return newInstanceView(out), nil
}

// CancelOperation 请求取消正在等待容量的创建、重试、启动或唤醒（D-115）；取消由控制器异步完成。调用者须能对实例执行生命周期
// 操作；看不到实例时 NOT_FOUND。已请求过取消时返回同一操作。
func (s *InstanceService) CancelOperation(ctx context.Context, operationID string) (OperationView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return OperationView{}, err
	}
	var out sqlc.Operation
	var cancelErr error
	// 混部滚动升级期间，旧版控制面副本的 send() 尚未先锁 agent_instances，可能与本事务在 operations 上产生短暂 40P01 死锁；有界退避重试（D-126）。
	for attempt := 0; attempt < 3; attempt++ {
		out = sqlc.Operation{}
		cancelErr = nil
		err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			initial, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: sc.TenantID, ID: operationID})
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("operation")
			}
			if err != nil {
				return err
			}
			// 固定锁序（先 agent_instances、后 operations），与控制器放置和终态事务一致，避免并发取消与调度死锁。
			inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: initial.InstanceID})
			if errors.Is(err, pgx.ErrNoRows) {
				if inst, err = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: initial.InstanceID}); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			if _, err := instanceAccess(ctx, q, inst, p); err != nil {
				var denied *errs.Error
				if errors.As(err, &denied) && denied.Code == errs.CodeNotFound {
					return errs.NotFound("operation")
				}
				return err
			}
			op, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: sc.TenantID, ID: operationID})
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("operation")
			}
			if err != nil {
				return err
			}
			repeated := op.CancelRequestedAt.Valid
			switch {
			case repeated:
				out = op
			case !lifecycle.Cancellable(op):
				cancelErr = errs.New(errs.CodeInvalidState, "the operation is not waiting for capacity").WithDetails(map[string]any{
					"status": op.Status, "type": op.Type,
				})
				return s.audit.Record(ctx, q, audit.Entry{
					Action: "cancelOperation", ResourceType: "operation", ResourceID: op.ID, Result: audit.ResultFailure,
					Params: map[string]any{"code": errs.CodeInvalidState, "instance_id": inst.ID, "type": op.Type, "status": op.Status},
				})
			default:
				if out, err = q.RequestOperationCancel(ctx, sqlc.RequestOperationCancelParams{TenantID: sc.TenantID, ID: op.ID}); err != nil {
					return err
				}
			}
			return s.audit.Record(ctx, q, audit.Entry{
				Action: "cancelOperation", ResourceType: "operation", ResourceID: op.ID,
				Params: map[string]any{"instance_id": inst.ID, "type": op.Type, "waiting_reason": op.WaitingReason, "repeated": repeated},
			})
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40P01" && attempt < 2 {
			select {
			case <-ctx.Done():
				return OperationView{}, fmt.Errorf("cancel operation %s: %w", operationID, ctx.Err())
			case <-time.After(time.Duration(attempt+1) * 15 * time.Millisecond):
			}
			continue
		}
		break
	}
	if err != nil {
		return OperationView{}, fmt.Errorf("cancel operation %s: %w", operationID, err)
	}
	if cancelErr != nil {
		return OperationView{}, cancelErr
	}
	return newOperationView(out), nil
}

// GetOperation 返回操作进度；调用者须能看到对应实例（含已清除的实例）。
func (s *InstanceService) GetOperation(ctx context.Context, operationID string) (OperationView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return OperationView{}, err
	}
	var out sqlc.Operation
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: sc.TenantID, ID: operationID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("operation")
		}
		if err != nil {
			return err
		}
		inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: op.InstanceID})
		if err != nil {
			return err
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			var denied *errs.Error
			if errors.As(err, &denied) && denied.Code == errs.CodeNotFound {
				return errs.NotFound("operation")
			}
			return err
		}
		out = op
		return nil
	})
	if err != nil {
		return OperationView{}, fmt.Errorf("get operation %s: %w", operationID, err)
	}
	return newOperationView(out), nil
}

// CreateInstanceInput 是创建实例的参数。
type CreateInstanceInput struct {
	Name           string
	ProjectID      string
	InstanceClass  string
	TargetID       string
	IdempotencyKey string
	// SecretIDs 是绑定到实例的密钥（G4）。
	SecretIDs []string
	// OwnerID 是实例的归属成员：服务账号调用时必填（M5 A2），用户调用时只能为空或本人。
	OwnerID string
	// CustomImageID 是成员显式选择的自定义镜像（CI5）；为空时按项目默认 → 租户默认 → 平台标准镜像解析。
	CustomImageID string
	// UseStandardImage 显式选择平台标准镜像、不使用默认镜像（第 77 项），不能与 CustomImageID 同时设置。
	UseStandardImage bool
	// AgentVersions 是成员为实例选择的内置 Agent 版本（第 249 项，租户允许成员选择时）。
	AgentVersions map[string]string
	// customImage 让实例直接使用指定的构建产物（镜像验证，CI4），跳过解析。
	customImage *instanceCustomImage
}

// instanceCustomImage 是实例使用的自定义镜像构建（产物按 digest 固定，Runtime 版本与构建一致）。
type instanceCustomImage struct {
	ImageRef, CustomImageID, BuildID string
}

// Create 在项目中为调用者创建实例并开始异步创建（202）。
func (s *InstanceService) Create(ctx context.Context, in CreateInstanceInput) (*InstanceOp, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	if err := validIdempotencyKey(in.IdempotencyKey); err != nil {
		return nil, err
	}
	if in.UseStandardImage && in.CustomImageID != "" {
		return nil, invalidArgument("use_standard_image", errors.New("cannot be combined with custom_image_id"))
	}
	ownerID := p.UserID
	switch {
	case ids.IsServiceAccount(p.UserID):
		if in.OwnerID == "" {
			return nil, invalidArgument("owner_id", errors.New("owner_id is required when a service account creates an instance"))
		}
		ownerID = in.OwnerID
	case in.OwnerID != "" && in.OwnerID != p.UserID:
		return nil, errs.New(errs.CodePermissionDenied, "instances can only be created for yourself").
			WithDetails(map[string]any{"field": "owner_id"})
	}
	fingerprint := idempotencyFingerprint(struct {
		Name, ProjectID, InstanceClass, TargetID, OwnerID string
		SecretIDs                                         []string
		CustomImageID                                     string            `json:",omitempty"`
		UseStandardImage                                  bool              `json:",omitempty"`
		AgentVersions                                     map[string]string `json:",omitempty"`
	}{name, in.ProjectID, in.InstanceClass, in.TargetID, ownerID, in.SecretIDs, in.CustomImageID, in.UseStandardImage, in.AgentVersions})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		return s.createInTx(ctx, q, tx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, p, in, ownerID, "", lifecycle.Actor{UserID: p.UserID}, name, fingerprint, &out)
	})
	if err != nil {
		return nil, fmt.Errorf("create instance: %w", instanceErr(err))
	}
	return out, nil
}

// checkInstanceOwner 校验服务账号指定的归属成员：有效的人类成员，并且自己就能在该项目中创建实例。
func checkInstanceOwner(ctx context.Context, q *sqlc.Queries, project sqlc.Project, ownerID string) error {
	notMember := invalidArgument("owner_id", errors.New("owner_id must be an active member who can create instances in this project"))
	if ids.IsServiceAccount(ownerID) {
		return notMember
	}
	m, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: project.TenantID, UserID: ownerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return notMember
	}
	if err != nil {
		return err
	}
	u, err := q.GetUser(ctx, ownerID)
	if err != nil {
		return err
	}
	if m.Status != "active" || u.Status != "active" {
		return notMember
	}
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: project.TenantID, ProjectID: project.ID, UserID: ownerID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if authz.CanProject(authz.Principal{UserID: ownerID, TenantRole: m.Role}, role, authz.ProjectCreateInstance) != nil {
		return notMember
	}
	return nil
}

// ActionOptions 是生命周期操作的可选参数。
type ActionOptions struct {
	// Force 用于删除：跳过宽限期立即清除（仅管理员）。
	Force          bool
	IdempotencyKey string
}

// auditActions 是各操作的审计动作名（即 operationId）。
var auditActions = map[domain.InstanceAction]string{
	domain.ActionStart: "startInstance", domain.ActionStop: "stopInstance", domain.ActionDelete: "deleteInstance",
	domain.ActionForceDelete: "deleteInstance", domain.ActionUndelete: "undeleteInstance", domain.ActionRetry: "retryInstance",
	domain.ActionHibernate: "hibernateInstance", domain.ActionWake: "wakeInstance", domain.ActionRestart: "restartInstance",
}

// Act 执行生命周期操作：start、stop、hibernate、wake、restart、delete（opts.Force 时为立即删除）、undelete、retry。
func (s *InstanceService) Act(ctx context.Context, instanceID string, action domain.InstanceAction, opts ActionOptions) (*InstanceOp, error) {
	if action == domain.ActionDelete && opts.Force {
		action = domain.ActionForceDelete
	}
	if _, ok := auditActions[action]; !ok {
		return nil, fmt.Errorf("unsupported instance action %q", action)
	}
	if err := validIdempotencyKey(opts.IdempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	actor := lifecycle.Actor{UserID: p.UserID}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
	}{instanceID, action})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, opts.IdempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, auditActions[action], out)
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		admin, err := instanceAccess(ctx, q, inst, p)
		if err != nil {
			return err
		}
		if err := domain.CheckAction(domain.InstanceState(inst.State), action, admin); err != nil {
			return stateErr(err, inst.State)
		}
		var op sqlc.Operation
		switch action {
		case domain.ActionStart, domain.ActionRetry, domain.ActionWake:
			opType, to := lifecycle.OpStart, domain.StateStarting
			switch action {
			case domain.ActionRetry:
				opType, to = lifecycle.OpRetry, domain.StatePending
			case domain.ActionWake:
				opType, to = lifecycle.OpWake, domain.StateWaking
			}
			if op, inst, err = s.beginRunning(ctx, q, tx, inst, opType, to, actor, opts.IdempotencyKey); err != nil {
				return err
			}
		case domain.ActionHibernate, domain.ActionRestart:
			opType, to := lifecycle.OpHibernate, domain.StateHibernating
			if action == domain.ActionRestart {
				opType, to = lifecycle.OpRestart, domain.StateRestarting
			}
			rebuilt := false
			if action == domain.ActionRestart {
				// 沙箱上的升级要求下一次启动时重建（第 145 项）：重启同样改为受保护的重建。
				if op, inst, rebuilt, err = s.restartAsRebuild(ctx, q, tx, inst, actor, opts.IdempotencyKey); err != nil {
					return err
				}
			}
			if !rebuilt {
				if op, inst, err = lifecycle.Begin(ctx, q, tx, s.queue, inst, opType, to, actor, opts.IdempotencyKey); err != nil {
					return err
				}
			}
		case domain.ActionStop:
			if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{TenantID: inst.TenantID, ID: inst.ID, DesiredState: "stopped"}); err != nil {
				return err
			}
			if op, inst, err = lifecycle.BeginStop(ctx, q, tx, s.queue, inst, actor, opts.IdempotencyKey); err != nil {
				return err
			}
		case domain.ActionDelete, domain.ActionForceDelete:
			if op, inst, err = s.delete(ctx, q, tx, inst, action == domain.ActionForceDelete, actor, opts.IdempotencyKey); err != nil {
				return err
			}
		case domain.ActionUndelete:
			if err := q.SetInstanceDeleteAfter(ctx, sqlc.SetInstanceDeleteAfterParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
				return err
			}
			if op, inst, err = lifecycle.Complete(ctx, q, inst, lifecycle.OpUndelete, domain.StateStopped, actor, opts.IdempotencyKey); err != nil {
				return err
			}
			inst.DeleteAfter = pgtype.Timestamptz{}
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: auditActions[action], ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"operation_id": op.ID, "force": action == domain.ActionForceDelete},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("%s instance %s: %w", action, instanceID, instanceErr(err))
	}
	return out, nil
}

// beginRunning 开始让实例重新占用计算资源的操作（启动、重试、唤醒）：项目必须未归档，并检查运行相关的配额。
func (s *InstanceService) beginRunning(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, opType string,
	to domain.InstanceState, actor lifecycle.Actor, idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
	if err != nil {
		return sqlc.Operation{}, inst, err
	}
	if err := projectActive(project); err != nil {
		return sqlc.Operation{}, inst, err
	}
	if err := nodeNotDraining(ctx, q, inst); err != nil {
		return sqlc.Operation{}, inst, err
	}
	if err := poolTargetGranted(ctx, q, inst); err != nil {
		return sqlc.Operation{}, inst, err
	}
	class := domain.InstanceClass{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes}
	if err := s.checkQuota(ctx, q, project, inst.OwnerID, class, false); err != nil {
		return sqlc.Operation{}, inst, err
	}
	if opType == lifecycle.OpStart || opType == lifecycle.OpWake {
		// 沙箱目标改了平台入口且要求下一次唤醒时重建（确认事项 54），或租户要求沙箱上的升级在下一次启动时重建（第 145 项）：
		// 改为受保护的重建。
		if op, cur, ok, err := s.beginAutoRebuild(ctx, q, tx, inst, project, actor, idempotencyKey, true); err != nil || ok {
			return op, cur, err
		}
	}
	if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{TenantID: inst.TenantID, ID: inst.ID, DesiredState: "running"}); err != nil {
		return sqlc.Operation{}, inst, err
	}
	return lifecycle.Begin(ctx, q, tx, s.queue, inst, opType, to, actor, idempotencyKey)
}

// KeepAwake 设置"保持唤醒"（需求文档 §5.3.1 条件 6）：在接下来 d 时间内不因空闲而休眠，d 为 0 时取消。
// 运行中的实例同步完成；休眠的实例同时唤醒，返回唤醒操作。
func (s *InstanceService) KeepAwake(ctx context.Context, instanceID string, d time.Duration, idempotencyKey string) (*InstanceOp, error) {
	if d < 0 || d > domain.MaxKeepAwake {
		return nil, invalidArgument("hours", fmt.Errorf("hours must be between 0 and %d", int(domain.MaxKeepAwake.Hours())))
	}
	// 生效策略的上限（不超过 49 小时）在事务中按实例计算。
	if err := validIdempotencyKey(idempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	actor := lifecycle.Actor{UserID: p.UserID}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Duration   time.Duration
	}{instanceID, d})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, idempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, "keepInstanceAwake", out)
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		admin, err := instanceAccess(ctx, q, inst, p)
		if err != nil {
			return err
		}
		if err := domain.CheckAction(domain.InstanceState(inst.State), domain.ActionKeepAwake, admin); err != nil {
			return stateErr(err, inst.State)
		}
		policy, err := instanceLifecycle(ctx, q, inst)
		if err != nil {
			return err
		}
		if d > time.Duration(policy.KeepAwakeMaxHours)*time.Hour {
			return errs.New(errs.CodeInvalidArgument, fmt.Sprintf("hours must not exceed %d (lifecycle policy)", policy.KeepAwakeMaxHours)).
				WithDetails(map[string]any{"field": "hours", "max": policy.KeepAwakeMaxHours})
		}
		var until pgtype.Timestamptz
		if d > 0 {
			until = ts(s.clock.Now().Add(d))
		}
		var op sqlc.Operation
		if d > 0 && inst.State == string(domain.StateHibernated) {
			if op, inst, err = s.beginRunning(ctx, q, tx, inst, lifecycle.OpWake, domain.StateWaking, actor, idempotencyKey); err != nil {
				return err
			}
		} else if op, err = lifecycle.Note(ctx, q, inst, lifecycle.OpKeepAwake, actor, idempotencyKey); err != nil {
			return err
		}
		if inst, err = q.SetInstanceKeepAwake(ctx, sqlc.SetInstanceKeepAwakeParams{TenantID: inst.TenantID, ID: inst.ID, KeepAwakeUntil: until}); err != nil {
			return err
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		params := map[string]any{"operation_id": op.ID, "hours": int(d.Hours())}
		return s.audit.Record(ctx, q, audit.Entry{Action: "keepInstanceAwake", ResourceType: "instance", ResourceID: inst.ID, Params: params})
	})
	if err != nil {
		return nil, fmt.Errorf("keep instance %s awake: %w", instanceID, instanceErr(err))
	}
	return out, nil
}

// SetPinned 钉住或取消钉住实例（需求文档 §5.3.4，豁免长期未用回收）。项目管理员、租户管理员可以操作；
// 生命周期策略允许时（member_pin_allowed）所有者也可以操作。
func (s *InstanceService) SetPinned(ctx context.Context, instanceID string, pinned bool) (InstanceView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return InstanceView{}, err
	}
	action, auditAction := domain.ActionPin, "pinInstance"
	if !pinned {
		action, auditAction = domain.ActionUnpin, "unpinInstance"
	}
	var out sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		admin, err := instanceAccess(ctx, q, inst, p)
		if err != nil {
			return err
		}
		if err := domain.CheckAction(domain.InstanceState(inst.State), action, admin); err != nil {
			return stateErr(err, inst.State)
		}
		if !admin {
			policy, err := instanceLifecycle(ctx, q, inst)
			if err != nil {
				return err
			}
			if !policy.MemberPinAllowed {
				return errs.New(errs.CodePermissionDenied, "the lifecycle policy does not allow members to pin instances").
					WithDetails(map[string]any{"action": string(action)})
			}
		}
		if out, err = q.SetInstancePinned(ctx, sqlc.SetInstancePinnedParams{TenantID: inst.TenantID, ID: inst.ID, Pinned: pinned}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: auditAction, ResourceType: "instance", ResourceID: inst.ID})
	})
	if err != nil {
		return InstanceView{}, fmt.Errorf("%s instance %s: %w", action, instanceID, instanceErr(err))
	}
	return newInstanceView(out), nil
}

// Rename 修改实例名称（需求文档 §11.4.2）。所有者与管理员可以修改；名称在同一项目内同一所有者的实例中唯一，
// 重名返回 CONFLICT；删除中与已清除的实例返回 INVALID_STATE。
func (s *InstanceService) Rename(ctx context.Context, instanceID, name string) (InstanceView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return InstanceView{}, err
	}
	name, err = domain.NormalizeName(name)
	if err != nil {
		return InstanceView{}, invalidArgument("name", err)
	}
	var out sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		switch domain.InstanceState(inst.State) {
		case domain.StateDeleting, domain.StateReclaiming, domain.StateArchived, domain.StatePurged:
			return stateErr(domain.ErrInvalidState, inst.State)
		}
		if inst.Name == name {
			out = inst
			return nil
		}
		out, err = q.RenameInstance(ctx, sqlc.RenameInstanceParams{TenantID: inst.TenantID, ID: inst.ID, Name: name})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an instance with this name already exists").
				WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"name": name},
		})
	})
	if err != nil {
		return InstanceView{}, fmt.Errorf("rename instance %s: %w", instanceID, instanceErr(err))
	}
	return newInstanceView(out), nil
}

// delete 释放计算资源并进入删除宽限期（需求文档 §5.3.5）；force 时宽限期为零，释放后立即清除。
// 已在宽限期中的实例被立即删除时直接开始清除。
func (s *InstanceService) delete(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, force bool,
	actor lifecycle.Actor, key string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	if force && inst.State == string(domain.StateDeletePending) {
		return lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpPurge, domain.StateDeleting, actor, key)
	}
	// 归档的实例没有计算资源与卷：直接清除，回收快照由回收检查删除（需求文档 §5.3.4，M4 R4）。
	if inst.State == string(domain.StateArchived) {
		return lifecycle.Complete(ctx, q, inst, lifecycle.OpPurge, domain.StatePurged, actor, key)
	}
	deleteAfter := s.clock.Now().UTC()
	if !force {
		policy, err := instanceLifecycle(ctx, q, inst)
		if err != nil {
			return sqlc.Operation{}, inst, err
		}
		deleteAfter = deleteAfter.Add(time.Duration(policy.DeletionGraceHours) * time.Hour)
	}
	if err := q.SetInstanceDeleteAfter(ctx, sqlc.SetInstanceDeleteAfterParams{TenantID: inst.TenantID, ID: inst.ID, DeleteAfter: ts(deleteAfter)}); err != nil {
		return sqlc.Operation{}, inst, err
	}
	if err := q.MarkInstanceSessionRevokePending(ctx, sqlc.MarkInstanceSessionRevokePendingParams{
		TenantID: inst.TenantID, ID: inst.ID,
	}); err != nil {
		return sqlc.Operation{}, inst, err
	}
	inst.SessionRevokeVersion++
	op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpDelete, domain.StateDeletePending, actor, key)
	if err != nil {
		return op, inst, err
	}
	inst.DeleteAfter = ts(deleteAfter)
	return op, inst, s.queue.SchedulePurge(ctx, tx, inst.TenantID, inst.ID, deleteAfter)
}

// replay 处理 Idempotency-Key：同一用户 24 小时内用相同的键重复请求时返回第一次的结果。
func (s *InstanceService) replay(ctx context.Context, q *sqlc.Queries, tenantID, userID, key, fingerprint string) (*InstanceOp, error) {
	if key == "" {
		return nil, nil
	}
	if err := q.LockInstanceIdempotencyKey(ctx, sqlc.LockInstanceIdempotencyKeyParams{
		TenantID: tenantID, UserID: userID, IdempotencyKey: key,
	}); err != nil {
		return nil, err
	}
	op, err := q.GetOperationByIdempotencyKey(ctx, sqlc.GetOperationByIdempotencyKeyParams{
		TenantID: tenantID, RequestedBy: text(userID), IdempotencyKey: text(key),
		Since: ts(s.clock.Now().Add(-idempotencyWindow)),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if op.IdempotencyFingerprint != fingerprint {
		return nil, errs.New(errs.CodeConflict, "Idempotency-Key was already used for a different request").
			WithDetails(map[string]any{"field": "Idempotency-Key"})
	}
	inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: op.InstanceID})
	if err != nil {
		return nil, err
	}
	return &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}, nil
}

func (s *InstanceService) bindIdempotency(ctx context.Context, q *sqlc.Queries, op sqlc.Operation, fingerprint string) error {
	if !op.IdempotencyKey.Valid {
		return nil
	}
	return q.SetOperationIdempotencyFingerprint(ctx, sqlc.SetOperationIdempotencyFingerprintParams{
		Fingerprint: fingerprint, TenantID: op.TenantID, ID: op.ID,
	})
}

func idempotencyFingerprint(v any) string {
	raw, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// auditReplay 记录按 Idempotency-Key 重放的请求：没有新的变更，但请求本身仍是一次成功的写操作调用。
func (s *InstanceService) auditReplay(ctx context.Context, q *sqlc.Queries, action string, out *InstanceOp) error {
	return s.audit.Record(ctx, q, audit.Entry{
		Action: action, ResourceType: "instance", ResourceID: out.Instance.ID,
		Params: map[string]any{"operation_id": out.Operation.ID, "idempotent_replay": true},
	})
}

// checkQuota 校验租户、项目、成员三级配额（需求文档 §6.6）。同一租户内的检查与写入在事务级锁下串行进行。
func (s *InstanceService) checkQuota(ctx context.Context, q *sqlc.Queries, project sqlc.Project, ownerID string,
	class domain.InstanceClass, creating bool,
) error {
	if err := q.LockTenantInstances(ctx, project.TenantID); err != nil {
		return err
	}
	limits, err := loadLimits(ctx, q, project, ownerID)
	if err != nil {
		return err
	}
	u, err := instanceUsage(ctx, q, project.TenantID, project.ID, ownerID)
	if err != nil {
		return err
	}
	err = domain.CheckInstanceQuota(limits.tenant, limits.project, limits.member, u, class, creating)
	var qe *domain.QuotaExceededError
	if errors.As(err, &qe) {
		return errs.New(errs.CodeQuotaExceeded, qe.Error()).
			WithDetails(map[string]any{"scope": qe.Scope, "quota": qe.Quota, "limit": qe.Limit})
	}
	return err
}

func projectActive(p sqlc.Project) error {
	if p.Status != domain.ProjectActive {
		return errs.New(errs.CodeInvalidState, "the project is archived").WithDetails(map[string]any{"project_status": p.Status})
	}
	return nil
}

// nodeNotDraining 拒绝在排空中的节点上重新运行实例：已放置实例只能回到原节点，放行会让排空永远无法完成。
// 节点已被移除时交给生命周期控制器按 NODE_REMOVED 处理。
func nodeNotDraining(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	if !inst.NodeID.Valid {
		return nil
	}
	draining, err := q.IsNodeDraining(ctx, sqlc.IsNodeDrainingParams{TenantID: inst.TenantID, ID: inst.NodeID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check node %s: %w", inst.NodeID.String, err)
	}
	if draining {
		return errs.New(errs.CodeInvalidState, "the node holding this instance is draining").
			WithDetails(map[string]any{"state": inst.State, "node_id": inst.NodeID.String, "node_status": "draining"})
	}
	return nil
}

// poolTargetGranted 拒绝在已撤销分配的平台资源池机器上再次启动、唤醒或重试实例（M6 R：需经重建迁移到可用目标）。
func poolTargetGranted(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	if !inst.TargetID.Valid {
		return nil
	}
	revoked, err := q.InstancePoolGrantRevoked(ctx, sqlc.InstancePoolGrantRevokedParams{
		TenantID: inst.TenantID, InstanceID: inst.ID,
	})
	if err != nil {
		return fmt.Errorf("check pool grant of %s: %w", inst.ID, err)
	}
	if revoked {
		return errs.New(errs.CodeInvalidState, "the platform pool target holding this instance is no longer granted to this tenant; rebuild the instance to move it").
			WithDetails(map[string]any{"state": inst.State, "target_id": inst.TargetID.String, "reason": lifecycle.ReasonPoolGrantRevoked})
	}
	return nil
}

func validIdempotencyKey(key string) error {
	if len(key) > 128 {
		return invalidArgument("Idempotency-Key", errors.New("at most 128 characters"))
	}
	return nil
}

// stateErr 把状态矩阵的判定结果映射为错误码（需求文档 §5.2.1）。
func stateErr(err error, state string) error {
	details := map[string]any{"state": state}
	switch {
	case errors.Is(err, domain.ErrOperationInProgress):
		return errs.New(errs.CodeOperationPending, "another operation is in progress").WithDetails(details)
	case errors.Is(err, domain.ErrAdminOnly):
		return errs.New(errs.CodePermissionDenied, "only administrators may do this in the current state").WithDetails(details)
	}
	return errs.New(errs.CodeInvalidState, "the operation is not allowed in the current state").WithDetails(details)
}

// instanceErr 映射 lifecycle 返回的领域错误。
func instanceErr(err error) error {
	switch {
	case errors.Is(err, domain.ErrOperationInProgress):
		return errs.Wrap(errs.CodeOperationPending, "another operation is in progress", err)
	case errors.Is(err, domain.ErrInvalidState):
		return errs.Wrap(errs.CodeInvalidState, "the operation is not allowed in the current state", err)
	}
	return err
}

// InstanceTimes 是实例响应中按生效策略预计的时间，以及沙箱目标对成员可见的提示。
type InstanceTimes struct {
	// Hibernate 是运行中实例预计自动休眠的时间（hibernate_at，需求文档 §11.4.2）。
	Hibernate *time.Time
	// Reclaim 是休眠或停止、未钉住的实例预计长期未用回收的时间（reclaim_at，§5.3.4）。
	Reclaim *time.Time
	// SessionDeadline 是运行中实例在沙箱平台上当前会话的硬上限（session_deadline，M7-5）；PlannedRestart 是从何时起在
	// 空闲时计划内重启（planned_restart_at）；ForcedRestart 是最迟强制重启的时间（forced_restart_at，上限减去强制余量）。
	// 没有会话上限时都为 nil。
	SessionDeadline *time.Time
	PlannedRestart  *time.Time
	ForcedRestart   *time.Time
	// SandboxWake 是沙箱目标上实例的唤醒方式（sandbox.wake：domain.SandboxWakeWarm / SandboxWakeCold）；不在沙箱目标上
	// 时为空。只依据目标能力计算，成员无权查看目标时也给出。
	SandboxWake string
	// SandboxUpgradeApply 是沙箱目标上实例 :upgrade 的生效方式（sandbox.upgrade_apply：domain.SandboxUpgradeOnRebuild /
	// SandboxUpgradeAutoRebuild），即租户策略 sandbox_upgrade_apply，与 sandboxUpgradeRebuildDue 读取的是同一取值；与
	// SandboxWake 同时给出，没有待生效变更时也给出，客户端在 :upgrade 之前据此提示何时生效。
	SandboxUpgradeApply string
	// SandboxUpgrade 是沙箱目标上"Runtime 版本或镜像待重建后生效"的提示（sandbox.upgrade_pending，第 145 项）；没有时为 nil。
	SandboxUpgrade *SandboxUpgradeView
	// WakeEstimateSeconds 是休眠或唤醒中实例的预计唤醒耗时（wake_estimate_seconds，客户端融合方案 6.13 W2）：同一目标、
	// 同一唤醒方式最近 5 次合格唤醒的中位数，样本少于 3 条时为 nil。
	WakeEstimateSeconds *int
}

// wakeEstimateMinSamples 是给出唤醒耗时估计所需的最少样本数（6.13 W2）。
const wakeEstimateMinSamples = 3

// wakeEstimate 返回非负样本（微秒）的中位数，向上取整到秒；有效样本不足时返回 nil。
func wakeEstimate(samplesUs []int64) *int {
	valid := make([]int64, 0, len(samplesUs))
	for _, v := range samplesUs {
		if v >= 0 {
			valid = append(valid, v)
		}
	}
	if len(valid) < wakeEstimateMinSamples {
		return nil
	}
	slices.Sort(valid)
	n := len(valid)
	const us = 1_000_000
	var sec int
	if n%2 == 1 {
		sec = int((valid[n/2] + us - 1) / us)
	} else {
		// 中位数为两项之和的一半：直接对和除以 2 秒向上取整，避免先整除丢掉半个单位。
		sec = int((valid[n/2-1] + valid[n/2] + 2*us - 1) / (2 * us))
	}
	sec = max(0, sec)
	return &sec
}

// wakeGroupKey 是唤醒耗时样本的分组：目标与唤醒方式。
type wakeGroupKey struct{ targetID, kind string }

// LifecycleTimes 返回实例按生效策略预计的休眠与回收时间、沙箱会话上限与计划内重启时间，以及沙箱目标上的唤醒方式。休眠与
// 回收只对运行中、休眠或停止的实例计算；同一请求内缓存规格与目标能力的查找。
func (s *InstanceService) LifecycleTimes(ctx context.Context, views []InstanceView) (map[string]InstanceTimes, error) {
	insts := make([]sqlc.AgentInstance, 0, len(views))
	for _, v := range views {
		insts = append(insts, v.row)
	}
	out := map[string]InstanceTimes{}
	for _, inst := range insts {
		if d, p, f := SessionTimes(inst, s.sessionPolicy); d != nil {
			out[inst.ID] = InstanceTimes{SessionDeadline: d, PlannedRestart: p, ForcedRestart: f}
		}
	}
	relevant := func(inst sqlc.AgentInstance) bool {
		switch domain.InstanceState(inst.State) {
		case domain.StateRunning:
			return true
		case domain.StateHibernated, domain.StateStopped:
			return !inst.Pinned
		}
		return false
	}
	placed := func(inst sqlc.AgentInstance) bool {
		return s.sandboxCaps != nil && inst.TargetID.Valid && domain.InstanceState(inst.State) != domain.StatePurged
	}
	// estimable：休眠或唤醒中、已放置在目标上的实例给出唤醒耗时估计。
	estimable := func(inst sqlc.AgentInstance) bool {
		st := domain.InstanceState(inst.State)
		return inst.TargetID.Valid && (st == domain.StateHibernated || st == domain.StateWaking)
	}
	need := false
	for _, inst := range insts {
		need = need || relevant(inst) || placed(inst) || estimable(inst)
	}
	if !need {
		return out, nil
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		classIDs := map[string]string{}
		// wakes 缓存目标的唤醒方式（空串表示不是本租户的沙箱目标）。
		wakes := map[string]string{}
		upgradeApply := "" // 租户策略 sandbox_upgrade_apply，需要时读取一次
		for _, inst := range insts {
			if placed(inst) {
				wake, ok := wakes[inst.TargetID.String]
				if !ok {
					caps, sandboxTarget, err := s.sandboxCaps(ctx, q, inst.TenantID, inst.TargetID.String)
					if err != nil {
						return err
					}
					if sandboxTarget {
						wake = domain.SandboxWake(caps)
					}
					wakes[inst.TargetID.String] = wake
				}
				if wake != "" {
					if upgradeApply == "" {
						apply, err := tenantSandboxUpgradeApply(ctx, q, inst.TenantID)
						if err != nil {
							return err
						}
						upgradeApply = apply
					}
					t := out[inst.ID]
					t.SandboxWake, t.SandboxUpgradeApply = wake, upgradeApply
					if sandboxImageOf(inst).UpgradePending() {
						t.SandboxUpgrade = &SandboxUpgradeView{Apply: upgradeApply, SandboxRuntimeVersionID: inst.SandboxRuntimeVersionID.String}
					}
					out[inst.ID] = t
				}
			}
			if !relevant(inst) {
				continue
			}
			classID, ok := classIDs[inst.InstanceClass]
			if !ok {
				c, err := q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{TenantID: inst.TenantID, Key: inst.InstanceClass})
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				classID, classIDs[inst.InstanceClass] = c.ID, c.ID
			}
			policy, err := effectiveLifecycle(ctx, q, inst.TenantID, PolicyRef{
				ProjectID: inst.ProjectID, InstanceID: inst.ID, TargetID: inst.TargetID.String, ClassID: classID,
			})
			if err != nil {
				return err
			}
			t := out[inst.ID]
			t.Hibernate, t.Reclaim = HibernateAt(inst, policy), ReclaimAt(inst, policy)
			out[inst.ID] = t
		}
		return s.wakeEstimates(ctx, q, sc.TenantID, insts, wakes, estimable, out)
	})
	if err != nil {
		return nil, fmt.Errorf("lifecycle times: %w", err)
	}
	return out, nil
}

// wakeEstimates 为可估计的实例填入唤醒耗时估计：一次查询这组目标的样本，按目标与唤醒方式分组取中位数。沙箱目标的唤醒
// 方式取 sandboxWakeKind 已核实的结果（驱动未注册时不给估计），其余目标（节点型：休眠即停止）为 cold。
func (s *InstanceService) wakeEstimates(ctx context.Context, q *sqlc.Queries, tenantID string, insts []sqlc.AgentInstance,
	wakes map[string]string, estimable func(sqlc.AgentInstance) bool, out map[string]InstanceTimes,
) error {
	targets := []string{}
	seen := map[string]bool{}
	for _, inst := range insts {
		if estimable(inst) && !seen[inst.TargetID.String] {
			seen[inst.TargetID.String] = true
			targets = append(targets, inst.TargetID.String)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	rows, err := q.ListWakeSamples(ctx, sqlc.ListWakeSamplesParams{TenantID: tenantID, TargetIds: targets})
	if err != nil {
		return err
	}
	verified := map[string]string{}
	samples := map[wakeGroupKey][]int64{}
	for _, r := range rows {
		k := wakeGroupKey{r.TargetID, r.WakeKind}
		samples[k] = append(samples[k], r.DurationUs)
	}
	for _, inst := range insts {
		if !estimable(inst) {
			continue
		}
		kind := domain.SandboxWakeCold // 已放置在节点上的节点型目标：休眠即停止
		// 沙箱目标没有节点（!inst.NodeID.Valid）：与写入样本时相同，只认已核实的唤醒方式；sandboxCaps 未注入时同样不会误按冷启动估计。
		if wakes[inst.TargetID.String] != "" || !inst.NodeID.Valid {
			k, ok := verified[inst.TargetID.String]
			if !ok {
				if s.sandboxWakeKind != nil {
					var err error
					if k, err = s.sandboxWakeKind(ctx, q, tenantID, inst.TargetID.String); err != nil {
						return err
					}
				}
				verified[inst.TargetID.String] = k
			}
			if k == "" {
				continue
			}
			kind = k
		}
		if est := wakeEstimate(samples[wakeGroupKey{inst.TargetID.String, kind}]); est != nil {
			t := out[inst.ID]
			t.WakeEstimateSeconds = est
			out[inst.ID] = t
		}
	}
	return nil
}

// createInTx is shared by member creation and platform verification. The caller owns the transaction,
// so a verification and its explicit-runtime instance cannot become detached after a crash.
func (s *InstanceService) createInTx(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, sc store.Scope, p authz.Principal,
	in CreateInstanceInput, ownerID, runtimeID string, actor lifecycle.Actor, name string, fingerprint string, out **InstanceOp,
) error {
	var err error
	if *out, err = s.replay(ctx, q, sc.TenantID, p.UserID, in.IdempotencyKey, fingerprint); *out != nil || err != nil {
		if err != nil {
			return err
		}
		return s.auditReplay(ctx, q, "createInstance", *out)
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: in.ProjectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("project")
	}
	if err != nil {
		return err
	}
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: sc.TenantID, ProjectID: project.ID, UserID: p.UserID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err := authz.CanProject(p, role, authz.ProjectCreateInstance); err != nil {
		return err
	}
	if ids.IsServiceAccount(p.UserID) || actor.System {
		if err := checkInstanceOwner(ctx, q, project, ownerID); err != nil {
			return err
		}
	}
	if err := projectActive(project); err != nil {
		return err
	}
	cls, err := resolveInstanceClass(ctx, q, sc.TenantID, project.ID, in.InstanceClass)
	if err != nil {
		return err
	}
	class := classResources(cls)
	var targetID pgtype.Text
	targetType := ""
	if in.TargetID != "" {
		targets, err := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
			TenantID: sc.TenantID, ProjectIds: []string{project.ID}, TargetID: text(in.TargetID),
		})
		if err != nil {
			return err
		}
		if len(targets) == 0 {
			return errs.NotFound("target")
		}
		if !domain.TargetTypeAllowed(cls.AllowedTargetTypes, targets[0].Type) {
			return invalidArgument("target_id", domain.ErrTargetTypeNotAllowed)
		}
		targetID, targetType = text(in.TargetID), targets[0].Type
	}
	var rv sqlc.RuntimeVersion
	if runtimeID == "" {
		rv, err = q.GetDefaultRuntimeVersion(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoDefaultRuntime
		}
	} else {
		rv, err = q.GetRuntimeVersion(ctx, runtimeID)
		if err == nil && rv.Status == domain.RuntimeBlocked {
			return errs.New(errs.CodeInvalidState, "runtime version is blocked")
		}
	}
	if err != nil {
		return err
	}
	// 自定义镜像（CI5）：成员选择 → 项目默认 → 租户默认 → 标准镜像；构建决定实例的 Runtime 版本。平台验证指定了
	// Runtime 版本（runtimeID）与构建，不参与解析。
	var resolved createImageResult
	if in.customImage == nil && runtimeID == "" {
		var checkTarget func() error
		if targetType != "" {
			checkTarget = func() error {
				ok, err := s.targetRunsCustomImages(ctx, q, sc.TenantID, in.TargetID, targetType)
				if err != nil {
					return err
				}
				if !ok {
					return errCustomImageUnsupported("target_id")
				}
				return nil
			}
		}
		if resolved, err = resolveCreateImage(ctx, q, p, role, project, in.CustomImageID, in.UseStandardImage, in.TargetID, targetType, rv, checkTarget); err != nil {
			return err
		}
	}
	if err := s.checkQuota(ctx, q, project, ownerID, class, true); err != nil {
		return err
	}
	// 实例的沙箱等级取规格与租户最低等级中较强者（规格在租户提高最低等级前保存时可能更弱）。
	minLevel, err := tenantMinSandboxLevel(ctx, q, sc.TenantID)
	if err != nil {
		return err
	}
	create := sqlc.CreateInstanceParams{
		ID: ids.New(ids.Instance), TenantID: sc.TenantID, ProjectID: project.ID, OwnerID: ownerID, Name: name,
		TargetID: targetID, InstanceClass: class.Key, CpuMillis: class.CPUMillis, MemoryBytes: class.MemoryBytes,
		DiskBytes: class.DiskBytes, RuntimeVersionID: rv.ID, Image: rv.ImageRef, SandboxLevel: domain.StrongerSandbox(cls.SandboxLevel, minLevel),
	}
	if ci := in.customImage; ci != nil {
		create.Image, create.CustomImageID, create.CustomImageBuildID = ci.ImageRef, text(ci.CustomImageID), text(ci.BuildID)
	} else if ci := resolved.image; ci != nil {
		create.Image, create.CustomImageID, create.CustomImageBuildID = ci.ImageRef, text(ci.CustomImageID), text(ci.BuildID)
		create.RuntimeVersionID = resolved.runtimeID
	}
	inst, err := q.CreateInstance(ctx, create)
	if isUniqueViolation(err) {
		return errs.New(errs.CodeConflict, "an instance with this name already exists").WithDetails(map[string]any{"field": "name"})
	}
	if err != nil {
		return err
	}
	if len(in.SecretIDs) > 0 {
		if err := bindInstanceSecrets(ctx, q, inst, in.SecretIDs, !ids.IsServiceAccount(p.UserID)); err != nil {
			return err
		}
	}
	agentVersions, err := checkMemberAgentVersions(ctx, q, sc.TenantID, in.AgentVersions)
	if err != nil {
		return err
	}
	if len(agentVersions) > 0 {
		if inst, err = q.SetInstanceAgentVersions(ctx, sqlc.SetInstanceAgentVersionsParams{
			TenantID: inst.TenantID, ID: inst.ID, AgentVersions: memberAgentVersionsJSON(agentVersions),
		}); err != nil {
			return err
		}
	}
	op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpCreate, domain.StatePending,
		actor, in.IdempotencyKey)
	if err != nil {
		return err
	}
	if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
		return err
	}
	*out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
	entry := audit.Entry{
		TenantID: sc.TenantID, Action: "createInstance", ResourceType: "instance", ResourceID: inst.ID,
		Params: map[string]any{
			"name": name, "project_id": project.ID, "instance_class": class.Key, "target_id": in.TargetID,
			"runtime_version_id": inst.RuntimeVersionID, "operation_id": op.ID, "secret_ids": in.SecretIDs, "owner_id": ownerID,
		},
	}
	if inst.CustomImageID.Valid {
		entry.Params["custom_image_id"], entry.Params["custom_image_build_id"] = inst.CustomImageID.String, inst.CustomImageBuildID.String
	}
	if len(agentVersions) > 0 {
		entry.Params["agent_versions"] = agentVersions
	}
	if resolved.selection.Source != "" {
		entry.Params["image_source"] = resolved.selection.Source
		if len(resolved.selection.Skipped) > 0 {
			entry.Params["skipped_default_images"] = skippedParams(resolved.selection.Skipped)
		}
	}
	if actor.System {
		entry.ActorType, entry.ActorID = audit.ActorSystem, "runtime-verification"
	}
	return s.audit.Record(ctx, q, entry)
}
