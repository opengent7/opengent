package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ModelRouteGroupService 管理模型网关路由组（M6 L 阶段 1，plan-model-gateway-plugins.md §5.2、§8）：可编辑的草稿（策略、
// 有序成员、项目范围）与写时复制的发布——校验草稿后在同一事务内插入不可变版本并切换发布指针，并发发布按预期版本返回 409。
type ModelRouteGroupService struct {
	store          Store
	audit          *audit.Recorder
	clock          clock.Clock
	instanceSync   CapabilitySyncer
	healthClient   ModelRouteHealthClient
	prepareTimeout time.Duration
	failedPlugins  []string
}

// NewModelRouteGroupService 创建 ModelRouteGroupService。
func NewModelRouteGroupService(s Store, rec *audit.Recorder, c clock.Clock) *ModelRouteGroupService {
	return &ModelRouteGroupService{store: s, audit: rec, clock: c}
}

// withActiveContinuations 为发布版本填入仍有效的 continuation 绑定数（第 189 项，只有计数：不含响应 ID、成员或实例）。
func withActiveContinuations(ctx context.Context, q *sqlc.Queries, tenantID, groupID string, now time.Time, revs []*RouteRevision) error {
	if len(revs) == 0 {
		return nil
	}
	revisionIDs := make([]string, len(revs))
	for i, r := range revs {
		revisionIDs[i] = r.ID
	}
	rows, err := q.CountActiveModelContinuationsByRevision(ctx, sqlc.CountActiveModelContinuationsByRevisionParams{
		TenantID: tenantID, RouteGroupID: groupID, RevisionIds: revisionIDs, Now: pgtype.Timestamptz{Time: now.UTC(), Valid: true},
	})
	if err != nil {
		return fmt.Errorf("count continuations of %s: %w", groupID, err)
	}
	counts := make(map[string]int64, len(rows))
	for _, r := range rows {
		counts[r.RevisionID] = r.Active
	}
	for _, r := range revs {
		n := counts[r.ID]
		r.ActiveContinuations = &n
	}
	return nil
}

// RouteGroupInput 是新建或修改路由组的参数；修改时 nil 表示不修改。Members 不为 nil 时整体替换草稿成员（顺序即优先级）。
// ExpectedVersion 不为 nil 时要求等于当前 draft_version，否则 CONFLICT。Publish 为 true 时在同一事务内校验并立即发布（D-124）。
type RouteGroupInput struct {
	Name, ModelSlug, Description, Strategy, Status *string
	AffinityMode, SinkMode, ManualMemberRef        *string
	FirstTokenTimeoutSec, PatienceSec              *int32
	Members                                        *[]domain.RouteMember
	AllowedProjectIDs                              *[]string
	// ContentRoutingSet 为 true 时用 ContentRouting（nil 表示清除）替换草稿的内容路由策略。
	ContentRoutingSet bool
	ContentRouting    *domain.ContentRoutingPolicy
	ExpectedVersion   *int64
	Publish           bool
}

func (s *ModelRouteGroupService) manage(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayAction(ctx, s.store, authz.RouteGroupManage, fn); err != nil {
		return fmt.Errorf("model route group: %w", err)
	}
	return nil
}

// change 是会改变实例可用模型的写操作（修改、删除与发布）：同 manage，并推送到运行中的实例（withGatewayChange）。
func (s *ModelRouteGroupService) change(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayChange(ctx, s.store, s.instanceSync, authz.RouteGroupManage, fn); err != nil {
		if isLockNotAvailable(err) {
			return fmt.Errorf("model route group: %w", errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err))
		}
		return fmt.Errorf("model route group: %w", err)
	}
	return nil
}

// changeConditional 在同一事务内执行 fn，仅当 fn 返回 needsSync=true 时推送实例模型列表同步（避免纯策略/权重/手动切换抖动所有沙箱）。
func (s *ModelRouteGroupService) changeConditional(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) (bool, error)) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return fmt.Errorf("model route group: %w", err)
	}
	if err := authz.CanTenant(p, authz.RouteGroupManage); err != nil {
		return fmt.Errorf("model route group: %w", err)
	}
	if err := s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		needsSync, err := fn(q, sc.TenantID, p.UserID)
		if err != nil {
			return err
		}
		if !needsSync || s.instanceSync == nil {
			return nil
		}
		return s.instanceSync.EnqueueCapabilitySync(ctx, tx, sc.TenantID, "")
	}); err != nil {
		if isLockNotAvailable(err) {
			return fmt.Errorf("model route group: %w", errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err))
		}
		return fmt.Errorf("model route group: %w", err)
	}
	return nil
}

// SetInstanceSyncer 设置运行中实例的模型列表推送（应用组装时注入；为 nil 时只在实例启动时生效）。
func (s *ModelRouteGroupService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }

// routeGroupLockKey 与 sqlc 查询 LockModelRouteGroup 使用同一锁键，串行化同一路由组的修改、删除、发布与冷却重置。
func routeGroupLockKey(tenantID, id string) string {
	return "opengent.model_route_group:" + tenantID + ":" + id
}

func isLockNotAvailable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}

func (s *ModelRouteGroupService) lockTimeoutMS(ctx context.Context) int32 {
	d := s.resetPrepareTimeout()
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem < d {
			d = rem
		}
	}
	ms := max(d.Milliseconds(), 1)
	if ms > 50 {
		ms -= 10
	}
	if ms > 300_000 {
		ms = 300_000
	}
	return int32(ms) //nolint:gosec // bounded to [1, 300000]
}

// loadRouteGroupForUpdate 在事务内读取并保留已有的 PostgreSQL lock_timeout（若原值更短则遵循原值），
// 按固定锁序先取 advisory lock 再取 FOR UPDATE 行锁，取锁完成后精确恢复原有 lock_timeout，锁等待超时（55P03）映射为 503 UNAVAILABLE（D-125）。
func (s *ModelRouteGroupService) loadRouteGroupForUpdate(ctx context.Context, q *sqlc.Queries, tenantID, id string) (sqlc.ModelRouteGroup, error) {
	var g sqlc.ModelRouteGroup
	prevSetting, err := q.GetLocalLockTimeout(ctx)
	if err != nil {
		return g, err
	}
	prevMS := store.ParsePGLockTimeoutMS(prevSetting)
	wantMS := int64(s.lockTimeoutMS(ctx))
	changed := false
	if prevMS == 0 || wantMS < prevMS {
		if err := q.SetLocalLockTimeout(ctx, fmt.Sprintf("%dms", wantMS)); err != nil {
			return g, err
		}
		changed = true
	}
	if err := q.LockModelRouteGroup(ctx, sqlc.LockModelRouteGroupParams{TenantID: tenantID, ID: id}); err != nil {
		if isLockNotAvailable(err) {
			return g, errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err)
		}
		return g, err
	}
	g, err = q.GetModelRouteGroupForUpdate(ctx, sqlc.GetModelRouteGroupForUpdateParams{TenantID: tenantID, ID: id})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return g, errs.NotFound("model route group")
		}
		if isLockNotAvailable(err) {
			return g, errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err)
		}
		return g, err
	}
	if changed {
		if err := q.SetLocalLockTimeout(ctx, prevSetting); err != nil {
			return g, err
		}
	}
	return g, nil
}

func loadRouteGroup(ctx context.Context, q *sqlc.Queries, tenantID, id string, forUpdate bool) (sqlc.ModelRouteGroup, error) {
	var g sqlc.ModelRouteGroup
	var err error
	if forUpdate {
		if err = q.LockModelRouteGroup(ctx, sqlc.LockModelRouteGroupParams{TenantID: tenantID, ID: id}); err != nil {
			if isLockNotAvailable(err) {
				return g, errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err)
			}
			return g, err
		}
		g, err = q.GetModelRouteGroupForUpdate(ctx, sqlc.GetModelRouteGroupForUpdateParams{TenantID: tenantID, ID: id})
	} else {
		g, err = q.GetModelRouteGroup(ctx, sqlc.GetModelRouteGroupParams{TenantID: tenantID, ID: id})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return g, errs.NotFound("model route group")
	}
	if isLockNotAvailable(err) {
		return g, errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err)
	}
	return g, err
}

func routeGroupView(ctx context.Context, q *sqlc.Queries, g sqlc.ModelRouteGroup) (*RouteGroup, error) {
	rows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: g.TenantID, RouteGroupID: g.ID})
	if err != nil {
		return nil, fmt.Errorf("load members of %s: %w", g.ID, err)
	}
	members := make([]domain.RouteMember, 0, len(rows))
	for _, r := range rows {
		enabled := r.Enabled
		members = append(members, domain.RouteMember{
			ID: r.ID, ProviderID: r.ProviderID, BackendModel: r.BackendModel, BackendRouteRef: r.BackendRouteRef, Protocol: r.Protocol,
			Priority: r.Priority, Weight: r.Weight, Enabled: &enabled, ReasoningEffort: r.ReasoningEffort,
		})
	}
	return newRouteGroup(g, members), nil
}

func revisionView(r sqlc.ModelRouteRevision) (*RouteRevision, error) {
	var strategy domain.RouteStrategySnapshot
	if err := json.Unmarshal(r.StrategySnapshot, &strategy); err != nil {
		return nil, fmt.Errorf("decode strategy of %s: %w", r.ID, err)
	}
	var members []domain.RouteMember
	if err := json.Unmarshal(r.MembersSnapshot, &members); err != nil {
		return nil, fmt.Errorf("decode members of %s: %w", r.ID, err)
	}
	return newRouteRevision(r, strategy, members), nil
}

// lookupCatalog 查找成员引用的连接与目录条目；不存在的连接视为无效参数（不区分其他租户的连接）。
func lookupCatalog(ctx context.Context, q *sqlc.Queries, tenantID string, m domain.RouteMember) (sqlc.ModelGatewayProvider, *sqlc.ModelCatalogEntry, error) {
	p, err := q.GetModelGatewayProvider(ctx, sqlc.GetModelGatewayProviderParams{TenantID: tenantID, ID: m.ProviderID})
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil, nil
	}
	if err != nil {
		return p, nil, err
	}
	e, err := q.FindModelCatalogEntry(ctx, sqlc.FindModelCatalogEntryParams{
		TenantID: tenantID, ProviderID: m.ProviderID, BackendModel: m.BackendModel, BackendRouteRef: m.BackendRouteRef,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil, nil
	}
	if err != nil {
		return p, nil, err
	}
	return p, &e, nil
}

// replaceMembers 校验成员引用后整体替换草稿成员：连接必须属于本租户，(后端模型, 后端路由) 必须在该连接的模型目录中
// 且支持所选协议；保留传入且原本属于该路由组的成员 ID，并返回 clientID → persistedID 映射供 manual_member_ref 与规则重映射（D-124）。
func replaceMembers(ctx context.Context, q *sqlc.Queries, tenantID, groupID string, members []domain.RouteMember) ([]domain.RouteMember, map[string]string, error) {
	existingRows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: tenantID, RouteGroupID: groupID})
	if err != nil {
		return nil, nil, err
	}
	existingIDs := make(map[string]bool, len(existingRows))
	for _, r := range existingRows {
		existingIDs[r.ID] = true
	}
	for i, m := range members {
		p, e, err := lookupCatalog(ctx, q, tenantID, m)
		if err != nil {
			return nil, nil, err
		}
		field := fmt.Sprintf("members[%d]", i)
		if p.ID == "" {
			return nil, nil, invalidArgument(field+".provider_id", fmt.Errorf("provider %s does not exist", m.ProviderID))
		}
		if e == nil {
			return nil, nil, invalidArgument(field+".backend_model", fmt.Errorf("model %s is not in the catalog of %s", m.BackendModel, m.ProviderID))
		}
		if !slices.Contains(e.Protocols, m.Protocol) {
			return nil, nil, invalidArgument(field+".protocol", fmt.Errorf("the catalog entry does not support protocol %s", m.Protocol))
		}
	}
	if err := q.DeleteModelRouteMembers(ctx, sqlc.DeleteModelRouteMembersParams{TenantID: tenantID, RouteGroupID: groupID}); err != nil {
		return nil, nil, err
	}
	out := make([]domain.RouteMember, len(members))
	idMap := make(map[string]string, len(members))
	usedIDs := make(map[string]bool, len(members))
	for i, m := range members {
		origID := m.ID
		id := origID
		if id == "" || !existingIDs[id] || usedIDs[id] {
			id = ids.New(ids.ModelRouteMember)
		}
		usedIDs[id] = true
		if origID != "" {
			if _, seen := idMap[origID]; !seen {
				idMap[origID] = id
			}
		}
		enabled := m.IsEnabled()
		if err := q.CreateModelRouteMember(ctx, sqlc.CreateModelRouteMemberParams{
			ID: id, TenantID: tenantID, RouteGroupID: groupID, ProviderID: m.ProviderID,
			BackendModel: m.BackendModel, BackendRouteRef: m.BackendRouteRef, Protocol: m.Protocol, Priority: m.Priority, Weight: m.Weight,
			Enabled: enabled, ReasoningEffort: m.ReasoningEffort,
		}); err != nil {
			return nil, nil, err
		}
		m.ID = id
		m.Enabled = &enabled
		out[i] = m
	}
	return out, idMap, nil
}

type normalizedGroup struct {
	name, slug, description, strategy       string
	affinityMode, sinkMode, manualMemberRef string
	firstTokenTimeoutSec, patienceSec       int32
	members                                 []domain.RouteMember
	contentRouting                          *domain.ContentRoutingPolicy
}

func normalizeRouteGroup(in RouteGroupInput) (normalizedGroup, error) {
	var out normalizedGroup
	var err error
	if in.Name != nil {
		if out.name, err = domain.NormalizeName(*in.Name); err != nil {
			return out, invalidArgument("name", err)
		}
	}
	if in.ModelSlug != nil {
		if out.slug, err = domain.NormalizeModelSlug(*in.ModelSlug); err != nil {
			return out, gatewayFieldErr(err)
		}
	}
	if in.Description != nil {
		if err := domain.ValidateDescription(*in.Description); err != nil {
			return out, invalidArgument("description", err)
		}
		out.description = *in.Description
	}
	if in.Strategy != nil {
		if err := domain.ValidateRouteStrategy(*in.Strategy); err != nil {
			return out, gatewayFieldErr(err)
		}
		out.strategy = *in.Strategy
	}
	if in.AffinityMode != nil {
		if err := domain.ValidateRouteAffinity(*in.AffinityMode); err != nil {
			return out, gatewayFieldErr(err)
		}
		out.affinityMode = *in.AffinityMode
	}
	if in.SinkMode != nil {
		if err := domain.ValidateRouteSink(*in.SinkMode); err != nil {
			return out, gatewayFieldErr(err)
		}
		out.sinkMode = *in.SinkMode
	}
	if in.FirstTokenTimeoutSec != nil {
		if err := domain.ValidateFirstTokenTimeout(*in.FirstTokenTimeoutSec); err != nil {
			return out, gatewayFieldErr(err)
		}
		out.firstTokenTimeoutSec = *in.FirstTokenTimeoutSec
	}
	if in.PatienceSec != nil {
		if err := domain.ValidatePatience(*in.PatienceSec); err != nil {
			return out, gatewayFieldErr(err)
		}
		out.patienceSec = *in.PatienceSec
	}
	if in.ManualMemberRef != nil {
		ref := strings.TrimSpace(*in.ManualMemberRef)
		if len(ref) > 64 || strings.IndexFunc(ref, unicode.IsControl) >= 0 {
			return out, invalidArgument("manual_member_ref", errors.New("must be at most 64 characters without control characters"))
		}
		out.manualMemberRef = ref
	}
	if in.Members != nil {
		if out.members, err = domain.NormalizeRouteMembers(*in.Members); err != nil {
			return out, gatewayFieldErr(err)
		}
	}
	if in.ContentRoutingSet {
		memberCount := -1
		if in.Members != nil {
			memberCount = len(out.members)
		}
		if out.contentRouting, err = domain.NormalizeContentRouting(in.ContentRouting, memberCount); err != nil {
			return out, gatewayFieldErr(err)
		}
	}
	return out, nil
}

func routeGroupConflict(err error) error {
	if isUniqueViolation(err) {
		return errs.New(errs.CodeConflict, "a route group with this name or model slug already exists").
			WithDetails(map[string]any{"field": "name"})
	}
	return err
}

// List 返回租户的路由组（含草稿成员）。
func (s *ModelRouteGroupService) List(ctx context.Context, pageSize int, pageToken string) (*Page[*RouteGroup], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	out := &Page[*RouteGroup]{}
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		rows, err := q.ListModelRouteGroups(ctx, sqlc.ListModelRouteGroupsParams{
			TenantID: tenantID, AfterCreatedAt: at, AfterID: after, PageLimit: int32(size + 1), //nolint:gosec // bounded
		})
		if err != nil {
			return err
		}
		rows, out.NextPageToken = paginate(rows, size, func(r sqlc.ModelRouteGroup) (time.Time, string) { return r.CreatedAt.Time, r.ID })
		out.Items = make([]*RouteGroup, 0, len(rows))
		for _, r := range rows {
			v, err := routeGroupView(ctx, q, r)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, v)
		}
		return nil
	})
	return out, err
}

// Get 返回路由组。
func (s *ModelRouteGroupService) Get(ctx context.Context, id string) (*RouteGroup, error) {
	var out *RouteGroup
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		g, err := loadRouteGroup(ctx, q, tenantID, id, false)
		if err != nil {
			return err
		}
		out, err = routeGroupView(ctx, q, g)
		return err
	})
	return out, err
}

// Create 新建路由组草稿（租户管理员）；Publish 为 true 时在同一事务内校验并立即发布（D-124）。
func (s *ModelRouteGroupService) Create(ctx context.Context, in RouteGroupInput) (*RouteGroup, error) {
	if in.Name == nil || in.ModelSlug == nil {
		return nil, invalidArgument("name", errors.New("name and model_slug are required"))
	}
	if in.Strategy == nil {
		order := domain.RouteStrategyOrder
		in.Strategy = &order
	}
	if in.AffinityMode == nil {
		aff := domain.RouteAffinitySession
		in.AffinityMode = &aff
	}
	if in.SinkMode == nil {
		sink := domain.RouteSinkSink
		in.SinkMode = &sink
	}
	if in.Members == nil {
		in.Members = &[]domain.RouteMember{}
	}
	n, err := normalizeRouteGroup(in)
	if err != nil {
		return nil, err
	}
	var out *RouteGroup
	err = s.changeConditional(ctx, func(q *sqlc.Queries, tenantID, userID string) (bool, error) {
		allowed := []string{}
		if in.AllowedProjectIDs != nil {
			if allowed, err = checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs); err != nil {
				return false, err
			}
		}
		if err := validateDecisionModelDraft(ctx, q, tenantID, n.contentRouting); err != nil {
			return false, err
		}
		g, err := q.CreateModelRouteGroup(ctx, sqlc.CreateModelRouteGroupParams{
			ID: ids.New(ids.ModelRouteGroup), TenantID: tenantID, Name: n.name, ModelSlug: n.slug, Description: n.description,
			Strategy: n.strategy, AffinityMode: n.affinityMode, SinkMode: n.sinkMode,
			FirstTokenTimeoutSec: n.firstTokenTimeoutSec, PatienceSec: n.patienceSec, ManualMemberRef: n.manualMemberRef,
			AllowedProjectIds: allowed, CreatedBy: text(userID),
			ContentRouting: domain.MarshalContentRouting(n.contentRouting),
		})
		if err != nil {
			return false, routeGroupConflict(err)
		}
		savedMembers, idMap, err := replaceMembers(ctx, q, tenantID, g.ID, n.members)
		if err != nil {
			return false, err
		}
		resolvedManual, resolvedCR, err := domain.ResolveAndValidateMemberRefs(savedMembers, n.manualMemberRef, n.contentRouting, idMap)
		if err != nil {
			return false, gatewayFieldErr(err)
		}
		if resolvedManual != n.manualMemberRef || resolvedCR != n.contentRouting {
			g, err = q.UpdateModelRouteGroupDraft(ctx, sqlc.UpdateModelRouteGroupDraftParams{
				TenantID:        tenantID,
				ID:              g.ID,
				ManualMemberRef: text(resolvedManual),
				ContentRouting:  domain.MarshalContentRouting(resolvedCR),
			})
			if err != nil {
				return false, err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelRouteGroup", ResourceType: "model_route_group", ResourceID: g.ID,
			Params: map[string]any{
				"name": n.name, "model_slug": n.slug, "strategy": n.strategy, "affinity_mode": n.affinityMode,
				"sink_mode": n.sinkMode, "first_token_timeout_sec": n.firstTokenTimeoutSec, "patience_sec": n.patienceSec,
				"members": membersParam(savedMembers), "allowed_project_ids": allowed, "publish": in.Publish,
			},
		}); err != nil {
			return false, err
		}
		if in.Publish {
			pubGroup, _, err := s.publishTx(ctx, q, tenantID, userID, g, g.DraftVersion)
			if err != nil {
				return false, err
			}
			out = pubGroup
			return true, nil
		}
		out, err = routeGroupView(ctx, q, g)
		return false, err
	})
	return out, err
}

// membersParam 是审计参数中的成员摘要（只有引用，不含凭据）。
func membersParam(members []domain.RouteMember) []string {
	out := make([]string, 0, len(members))
	for _, m := range members {
		out = append(out, m.ProviderID+"/"+m.BackendModel+"/"+m.Protocol)
	}
	return out
}

// Update 修改路由组草稿、项目范围或状态（停用 / 启用）；Publish 为 true 时在同一事务内校验并立即发布（D-124）。
// 仅当实例可见模型面变化（名称、模型 slug、状态、项目范围、首次发布或已启用成员协议集变化）时才触发实例能力同步。
func (s *ModelRouteGroupService) Update(ctx context.Context, id string, in RouteGroupInput) (*RouteGroup, error) {
	n, err := normalizeRouteGroup(in)
	if err != nil {
		return nil, err
	}
	var out *RouteGroup
	err = s.changeConditional(ctx, func(q *sqlc.Queries, tenantID, userID string) (bool, error) {
		cur, err := s.loadRouteGroupForUpdate(ctx, q, tenantID, id)
		if err != nil {
			return false, err
		}
		if in.ExpectedVersion != nil && *in.ExpectedVersion != cur.DraftVersion {
			return false, versionConflict(cur.DraftVersion)
		}
		var prevSurface []string
		if cur.PublishedRevisionID.Valid {
			if prevRev, rerr := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{
				TenantID: tenantID, RouteGroupID: id, ID: cur.PublishedRevisionID.String,
			}); rerr == nil {
				prevSurface = snapshotSurfaceSignature(prevRev.MembersSnapshot)
			}
		}
		arg := sqlc.UpdateModelRouteGroupDraftParams{TenantID: tenantID, ID: id}
		changed := map[string]any{}
		surfaceChanged := false
		draftContentChanged := false
		newStatus := cur.Status
		if in.Name != nil {
			if n.name != cur.Name {
				surfaceChanged = true
			}
			arg.Name, changed["name"] = text(n.name), n.name
		}
		if in.ModelSlug != nil {
			if n.slug != cur.ModelSlug {
				surfaceChanged = true
			}
			arg.ModelSlug, changed["model_slug"] = text(n.slug), n.slug
		}
		if in.Description != nil {
			arg.Description, changed["description_changed"] = text(n.description), true
		}
		if in.Strategy != nil {
			if n.strategy != cur.Strategy {
				draftContentChanged = true
			}
			arg.Strategy, changed["strategy"] = text(n.strategy), n.strategy
		}
		if in.AffinityMode != nil {
			if n.affinityMode != cur.AffinityMode {
				draftContentChanged = true
			}
			arg.AffinityMode, changed["affinity_mode"] = text(n.affinityMode), n.affinityMode
		}
		if in.SinkMode != nil {
			if n.sinkMode != cur.SinkMode {
				draftContentChanged = true
			}
			arg.SinkMode, changed["sink_mode"] = text(n.sinkMode), n.sinkMode
		}
		if in.FirstTokenTimeoutSec != nil {
			if n.firstTokenTimeoutSec != cur.FirstTokenTimeoutSec {
				draftContentChanged = true
			}
			arg.FirstTokenTimeoutSec = pgtype.Int4{Int32: n.firstTokenTimeoutSec, Valid: true}
			changed["first_token_timeout_sec"] = n.firstTokenTimeoutSec
		}
		if in.PatienceSec != nil {
			if n.patienceSec != cur.PatienceSec {
				draftContentChanged = true
			}
			arg.PatienceSec = pgtype.Int4{Int32: n.patienceSec, Valid: true}
			changed["patience_sec"] = n.patienceSec
		}
		if in.ManualMemberRef != nil {
			if n.manualMemberRef != cur.ManualMemberRef {
				draftContentChanged = true
			}
			arg.ManualMemberRef, changed["manual_member_ref"] = text(n.manualMemberRef), n.manualMemberRef
		}
		if in.Status != nil {
			status, err := domain.RouteGroupStatusChange(*in.Status, cur.PublishedRevisionID.Valid)
			if err != nil {
				return false, gatewayFieldErr(err)
			}
			if status != cur.Status {
				surfaceChanged = true
			}
			newStatus = status
			arg.Status, changed["status"] = text(status), status
		}
		if in.AllowedProjectIDs != nil {
			allowed, err := checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs)
			if err != nil {
				return false, err
			}
			if !slices.Equal(allowed, cur.AllowedProjectIds) {
				surfaceChanged = true
			}
			arg.AllowedProjectIds, changed["allowed_project_ids"] = allowed, allowed
		}
		if in.ContentRoutingSet {
			if err := validateDecisionModelDraft(ctx, q, tenantID, n.contentRouting); err != nil {
				return false, err
			}
			curCR, _ := domain.ParseContentRouting(cur.ContentRouting)
			nextCRBytes := domain.MarshalContentRouting(n.contentRouting)
			curCRBytes := domain.MarshalContentRouting(curCR)
			if string(nextCRBytes) != string(curCRBytes) {
				draftContentChanged = true
				arg.ContentRouting = nextCRBytes
				changed["content_routing_changed"] = true
			}
		}

		// 若同时修改了成员，先比对是否与当前草稿成员一致（避免仅改名/改项目范围时误标为有未发布改动），再落库并获取 ID 映射。
		var effectiveMembers []domain.RouteMember
		var idMap map[string]string
		if in.Members != nil {
			existingRows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: tenantID, RouteGroupID: id})
			if err != nil {
				return false, err
			}
			existingMembers := rowsToRouteMembers(existingRows)
			if !sameDraftMembers(existingMembers, n.members) {
				draftContentChanged = true
				savedMembers, mapped, err := replaceMembers(ctx, q, tenantID, id, n.members)
				if err != nil {
					return false, err
				}
				effectiveMembers, idMap = savedMembers, mapped
				changed["members"] = membersParam(savedMembers)
			} else {
				effectiveMembers = existingMembers
				idMap = make(map[string]string, len(existingMembers))
				for i, em := range existingMembers {
					if n.members[i].ID != "" {
						idMap[n.members[i].ID] = em.ID
					}
				}
			}
		} else if in.ManualMemberRef != nil || in.ContentRoutingSet {
			rows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: tenantID, RouteGroupID: id})
			if err != nil {
				return false, err
			}
			effectiveMembers = rowsToRouteMembers(rows)
		}

		if in.Members != nil || in.ManualMemberRef != nil || in.ContentRoutingSet {
			manualToCheck := cur.ManualMemberRef
			if in.ManualMemberRef != nil {
				manualToCheck = n.manualMemberRef
			}
			var crToCheck *domain.ContentRoutingPolicy
			if in.ContentRoutingSet {
				crToCheck = n.contentRouting
			} else if len(cur.ContentRouting) > 0 {
				crToCheck, _ = domain.ParseContentRouting(cur.ContentRouting)
			}
			// 若本次删掉了旧 manual_member_ref 指向的成员且未显式传入新的 manual_member_ref，清空失效引用而非报错。
			if in.ManualMemberRef == nil && manualToCheck != "" {
				mapped := manualToCheck
				if m, ok := idMap[manualToCheck]; ok {
					mapped = m
				}
				found := false
				for _, m := range effectiveMembers {
					if m.ID == mapped {
						found = true
						break
					}
				}
				if !found {
					manualToCheck = ""
					arg.ManualMemberRef = text("")
				}
			}
			resolvedManual, resolvedCR, err := domain.ResolveAndValidateMemberRefs(effectiveMembers, manualToCheck, crToCheck, idMap)
			if err != nil {
				return false, gatewayFieldErr(err)
			}
			if resolvedManual != cur.ManualMemberRef {
				draftContentChanged = true
			}
			if in.ManualMemberRef != nil || resolvedManual != cur.ManualMemberRef {
				arg.ManualMemberRef = text(resolvedManual)
			}
			resolvedCRBytes := domain.MarshalContentRouting(resolvedCR)
			var curCR *domain.ContentRoutingPolicy
			if len(cur.ContentRouting) > 0 {
				curCR, _ = domain.ParseContentRouting(cur.ContentRouting)
			}
			if string(resolvedCRBytes) != string(domain.MarshalContentRouting(curCR)) {
				draftContentChanged = true
			}
			if in.ContentRoutingSet || resolvedCR != crToCheck {
				arg.ContentRouting = resolvedCRBytes
			}
		}

		arg.KeepPublishedClean = !draftContentChanged
		g, err := q.UpdateModelRouteGroupDraft(ctx, arg)
		if err != nil {
			return false, routeGroupConflict(err)
		}
		if in.Publish {
			changed["publish"] = true
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelRouteGroup", ResourceType: "model_route_group", ResourceID: id, Params: changed,
		}); err != nil {
			return false, err
		}
		if in.Publish {
			pubGroup, pubRev, err := s.publishTx(ctx, q, tenantID, userID, g, g.DraftVersion)
			if err != nil {
				return false, err
			}
			out = pubGroup
			newSurface := memberSurfaceSignature(pubRev.Members)
			needsSync := surfaceChanged || cur.Status != domain.RouteGroupPublished || !slices.Equal(prevSurface, newSurface)
			return needsSync, nil
		}
		out, err = routeGroupView(ctx, q, g)
		// 无论是由 published 变 disabled，还是由 disabled 重新启用回 published，只要可见面变化就必须同步实例模型列表。
		return surfaceChanged && (cur.Status == domain.RouteGroupPublished || newStatus == domain.RouteGroupPublished), err
	})
	return out, err
}

func versionConflict(current int64) error {
	return errs.New(errs.CodeConflict, "the route group was modified; reload and try again").
		WithDetails(map[string]any{"field": "expected_version", "draft_version": current})
}

// Delete 删除路由组及其版本；已发布的路由组要先停用。
func (s *ModelRouteGroupService) Delete(ctx context.Context, id string) error {
	return s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := s.loadRouteGroupForUpdate(ctx, q, tenantID, id)
		if err != nil {
			return err
		}
		if err := domain.CanDeleteRouteGroup(cur.Status); err != nil {
			return errs.Wrap(errs.CodeInvalidState, err.Error(), err).WithDetails(map[string]any{"status": cur.Status})
		}
		if _, err := q.DeleteModelRouteGroup(ctx, sqlc.DeleteModelRouteGroupParams{TenantID: tenantID, ID: id}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelRouteGroup", ResourceType: "model_route_group", ResourceID: id,
			Params: map[string]any{"name": cur.Name, "model_slug": cur.ModelSlug},
		})
	})
}

// Publish 发布草稿（§5.2 写时复制）：锁定路由组并校验预期版本，校验成员引用的连接与目录条目当前可用，在同一事务内插入完整的
// 策略 / 成员快照（不含凭据）并切换发布指针。已发布的版本不可修改，新请求读取新指针，已绑定旧版本的请求不受影响。
func (s *ModelRouteGroupService) Publish(ctx context.Context, id string, expectedVersion int64) (*RouteGroup, *RouteRevision, error) {
	var out *RouteGroup
	var rev *RouteRevision
	err := s.changeConditional(ctx, func(q *sqlc.Queries, tenantID, userID string) (bool, error) {
		cur, err := s.loadRouteGroupForUpdate(ctx, q, tenantID, id)
		if err != nil {
			return false, err
		}
		var prevSurface []string
		if cur.PublishedRevisionID.Valid {
			if prevRev, rerr := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{
				TenantID: tenantID, RouteGroupID: id, ID: cur.PublishedRevisionID.String,
			}); rerr == nil {
				prevSurface = snapshotSurfaceSignature(prevRev.MembersSnapshot)
			}
		}
		out, rev, err = s.publishTx(ctx, q, tenantID, userID, cur, expectedVersion)
		if err != nil {
			return false, err
		}
		newSurface := memberSurfaceSignature(rev.Members)
		return cur.Status != domain.RouteGroupPublished || !slices.Equal(prevSurface, newSurface), nil
	})
	return out, rev, err
}

func (s *ModelRouteGroupService) publishTx(ctx context.Context, q *sqlc.Queries, tenantID, userID string, cur sqlc.ModelRouteGroup, expectedVersion int64) (*RouteGroup, *RouteRevision, error) {
	if expectedVersion != cur.DraftVersion {
		return nil, nil, versionConflict(cur.DraftVersion)
	}
	draft, err := routeGroupView(ctx, q, cur)
	if err != nil {
		return nil, nil, err
	}
	cands := make([]domain.PublishCandidate, 0, len(draft.Members))
	pluginByProvider := make(map[string]string, len(draft.Members))
	for _, m := range draft.Members {
		p, e, err := lookupCatalog(ctx, q, tenantID, m)
		if err != nil {
			return nil, nil, err
		}
		c := domain.PublishCandidate{
			Member: m, ProviderFound: p.ID != "", ProviderStatus: p.Status, ProviderAllowed: p.AllowedProjectIds,
			ProviderPluginKey: p.PluginKey,
		}
		if p.ID != "" {
			hasURL := providerHasProtocolURL(p, m.Protocol)
			c.ProviderHasURL = &hasURL
			pluginByProvider[p.ID] = p.PluginKey
		}
		if e != nil {
			c.EntryFound, c.EntryEnabled, c.EntryProtocols = true, e.Enabled, e.Protocols
		}
		cands = append(cands, c)
	}
	if err := domain.ValidatePublishWithManual(cur.Status, cur.Strategy, cur.ManualMemberRef, cur.AllowedProjectIds, cands); err != nil {
		details := map[string]any{"status": cur.Status}
		var problem domain.PublishProblem
		if errors.As(err, &problem) {
			details["member_index"] = problem.Index
		}
		return nil, nil, errs.Wrap(errs.CodeInvalidState, err.Error(), err).WithDetails(details)
	}
	var normalizedCR *domain.ContentRoutingPolicy
	if draft.ContentRouting.Active() && cur.Strategy != domain.RouteStrategyManual {
		if normalizedCR, err = domain.NormalizeContentRouting(draft.ContentRouting, len(draft.Members)); err != nil {
			return nil, nil, gatewayFieldErr(err)
		}
		if err := validateDecisionModelPublish(ctx, q, tenantID, normalizedCR); err != nil {
			return nil, nil, err
		}
	}
	stratSnap, snapMembers := domain.CompilePublishSnapshot(
		cur.Strategy, cur.AffinityMode, cur.SinkMode,
		cur.FirstTokenTimeoutSec, cur.PatienceSec, cur.ManualMemberRef,
		draft.Members, pluginByProvider, normalizedCR,
	)
	strategy, err := json.Marshal(stratSnap)
	if err != nil {
		return nil, nil, err
	}
	members, err := json.Marshal(snapMembers)
	if err != nil {
		return nil, nil, err
	}
	no, err := q.NextModelRouteRevisionNo(ctx, sqlc.NextModelRouteRevisionNoParams{TenantID: tenantID, RouteGroupID: cur.ID})
	if err != nil {
		return nil, nil, err
	}
	now := pgtype.Timestamptz{Time: s.clock.Now().UTC(), Valid: true}
	r, err := q.CreateModelRouteRevision(ctx, sqlc.CreateModelRouteRevisionParams{
		ID: ids.New(ids.ModelRouteRevision), TenantID: tenantID, RouteGroupID: cur.ID, RevisionNo: no,
		StrategySnapshot: strategy, MembersSnapshot: members, PublishedBy: text(userID), PublishedAt: now,
	})
	if err != nil {
		return nil, nil, err
	}
	g, err := q.PublishModelRouteGroup(ctx, sqlc.PublishModelRouteGroupParams{
		TenantID: tenantID, ID: cur.ID, ExpectedVersion: expectedVersion, RevisionID: text(r.ID), PublishedAt: now,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, versionConflict(cur.DraftVersion)
	}
	if err != nil {
		return nil, nil, err
	}
	if err := s.audit.Record(ctx, q, audit.Entry{
		Action: "publishModelRouteGroup", ResourceType: "model_route_group", ResourceID: cur.ID,
		Params: map[string]any{
			"revision_id": r.ID, "revision_no": r.RevisionNo, "strategy": cur.Strategy,
			"affinity_mode": cur.AffinityMode, "sink_mode": cur.SinkMode,
			"members": membersParam(snapMembers),
		},
	}); err != nil {
		return nil, nil, err
	}
	rev, err := revisionView(r)
	if err != nil {
		return nil, nil, err
	}
	out, err := routeGroupView(ctx, q, g)
	return out, rev, err
}

func providerHasProtocolURL(p sqlc.ModelGatewayProvider, proto string) bool {
	if p.ProviderKind == domain.GatewayKindExternal {
		return strings.TrimSpace(p.InferenceBaseUrl) != ""
	}
	_, ok := domain.ResolveNativeProviderURL(
		p.UpstreamProvider, p.UpstreamBaseUrl, p.ChatBaseUrl, p.ResponsesBaseUrl, p.AnthropicBaseUrl, proto,
	)
	return ok
}

func snapshotSurfaceSignature(raw []byte) []string {
	var members []domain.RouteMember
	if json.Unmarshal(raw, &members) != nil {
		return nil
	}
	return memberSurfaceSignature(members)
}

// memberSurfaceSignature 捕捉影响实例可用模型可见性的成员集合（连接、模型与协议），
// 保证替换成员供应商（即便协议不变）时也会推送最新的实例模型列表。
func memberSurfaceSignature(members []domain.RouteMember) []string {
	out := make([]string, 0, len(members))
	for _, m := range members {
		if !m.IsEnabled() {
			continue
		}
		key := m.ProviderID + "|" + m.BackendModel + "|" + m.Protocol
		if !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

func rowsToRouteMembers(rows []sqlc.ModelRouteMember) []domain.RouteMember {
	out := make([]domain.RouteMember, len(rows))
	for i, r := range rows {
		en := r.Enabled
		out[i] = domain.RouteMember{
			ID: r.ID, ProviderID: r.ProviderID, BackendModel: r.BackendModel, BackendRouteRef: r.BackendRouteRef,
			Protocol: r.Protocol, Priority: r.Priority, Weight: r.Weight, Enabled: &en, ReasoningEffort: r.ReasoningEffort,
		}
	}
	return out
}

func sameDraftMembers(a, b []domain.RouteMember) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ProviderID != b[i].ProviderID ||
			a[i].BackendModel != b[i].BackendModel ||
			a[i].BackendRouteRef != b[i].BackendRouteRef ||
			a[i].Protocol != b[i].Protocol ||
			a[i].Priority != b[i].Priority ||
			a[i].Weight != b[i].Weight ||
			a[i].IsEnabled() != b[i].IsEnabled() ||
			a[i].ReasoningEffort != b[i].ReasoningEffort {
			return false
		}
	}
	return true
}

// ListRevisions 返回路由组的发布版本（从新到旧）。
func (s *ModelRouteGroupService) ListRevisions(ctx context.Context, id string, pageSize int, pageToken string) (*Page[*RouteRevision], error) {
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, invalidArgument("page_token", err)
	}
	var before pgtype.Int4
	if cur != nil {
		n, err := strconv.ParseInt(cur.CreatedAt, 10, 32)
		if err != nil || n <= 0 {
			return nil, invalidArgument("page_token", errors.New("invalid page token"))
		}
		before = pgtype.Int4{Int32: int32(n), Valid: true}
	}
	size := pagination.PageSize(pageSize)
	out := &Page[*RouteRevision]{}
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		if _, err := loadRouteGroup(ctx, q, tenantID, id, false); err != nil {
			return err
		}
		rows, err := q.ListModelRouteRevisions(ctx, sqlc.ListModelRouteRevisionsParams{
			TenantID: tenantID, RouteGroupID: id, BeforeRevisionNo: before, PageLimit: int32(size + 1), //nolint:gosec // bounded
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			last := rows[size-1]
			out.NextPageToken = pagination.Encode(pagination.Cursor{CreatedAt: strconv.Itoa(int(last.RevisionNo)), ID: last.ID})
		}
		out.Items = make([]*RouteRevision, 0, len(rows))
		for _, r := range rows {
			v, err := revisionView(r)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, v)
		}
		return withActiveContinuations(ctx, q, tenantID, id, s.clock.Now(), out.Items)
	})
	return out, err
}

// GetRevision 返回路由组的一个发布版本。
func (s *ModelRouteGroupService) GetRevision(ctx context.Context, id, revisionID string) (*RouteRevision, error) {
	var out *RouteRevision
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		r, err := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{TenantID: tenantID, RouteGroupID: id, ID: revisionID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("model route revision")
		}
		if err != nil {
			return err
		}
		if out, err = revisionView(r); err != nil {
			return err
		}
		return withActiveContinuations(ctx, q, tenantID, id, s.clock.Now(), []*RouteRevision{out})
	})
	return out, err
}

// validateDecisionModelDraft 校验草稿中的决策模型引用（D-122 §3④：必须为本租户自有原生连接，排除外部后端）。
func validateDecisionModelDraft(ctx context.Context, q *sqlc.Queries, tenantID string, cr *domain.ContentRoutingPolicy) error {
	if cr == nil || cr.DecisionModel == nil {
		return nil
	}
	d := cr.DecisionModel
	p, e, err := lookupCatalog(ctx, q, tenantID, domain.RouteMember{
		ProviderID: d.ProviderID, BackendModel: d.BackendModel, Protocol: d.Protocol,
	})
	if err != nil {
		return err
	}
	if p.ID == "" {
		return invalidArgument("content_routing.decision_model.provider_id", fmt.Errorf("provider %s does not exist", d.ProviderID))
	}
	if p.ProviderKind != domain.GatewayKindNative || p.PluginKey != domain.GatewayPluginOpenGent {
		return invalidArgument("content_routing.decision_model.provider_id", errors.New("decision model must use a native provider connection, not an external backend"))
	}
	if e == nil {
		return invalidArgument("content_routing.decision_model.backend_model", fmt.Errorf("model %s is not in the catalog of %s", d.BackendModel, d.ProviderID))
	}
	if !slices.Contains(e.Protocols, d.Protocol) {
		return invalidArgument("content_routing.decision_model.protocol", fmt.Errorf("the catalog entry does not support protocol %s", d.Protocol))
	}
	return nil
}

// validateDecisionModelPublish 发布时校验决策模型连接与目录条目当前启用（且非外部后端）。
func validateDecisionModelPublish(ctx context.Context, q *sqlc.Queries, tenantID string, cr *domain.ContentRoutingPolicy) error {
	if cr == nil || cr.DecisionModel == nil {
		return nil
	}
	d := cr.DecisionModel
	p, e, err := lookupCatalog(ctx, q, tenantID, domain.RouteMember{
		ProviderID: d.ProviderID, BackendModel: d.BackendModel, Protocol: d.Protocol,
	})
	if err != nil {
		return err
	}
	if p.ID == "" || p.Status != domain.GatewayStatusActive || p.ProviderKind != domain.GatewayKindNative || p.PluginKey != domain.GatewayPluginOpenGent {
		return errs.New(errs.CodeInvalidState, "decision model provider must be an active native connection")
	}
	if e == nil || !e.Enabled || !slices.Contains(e.Protocols, d.Protocol) {
		return errs.New(errs.CodeInvalidState, "decision model catalog entry must be enabled and support the configured protocol")
	}
	return nil
}
