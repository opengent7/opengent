package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ModelRouteGroupService 管理模型网关路由组（M6 L 阶段 1，plan-model-gateway-plugins.md §5.2、§8）：可编辑的草稿（策略、
// 有序成员、项目范围）与写时复制的发布——校验草稿后在同一事务内插入不可变版本并切换发布指针，并发发布按预期版本返回 409。
type ModelRouteGroupService struct {
	store        Store
	audit        *audit.Recorder
	clock        clock.Clock
	instanceSync CapabilitySyncer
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
// ExpectedVersion 不为 nil 时要求等于当前 draft_version，否则 CONFLICT。
type RouteGroupInput struct {
	Name, ModelSlug, Description, Strategy, Status *string
	Members                                        *[]domain.RouteMember
	AllowedProjectIDs                              *[]string
	// ContentRoutingSet 为 true 时用 ContentRouting（nil 表示清除）替换草稿的内容路由策略。
	ContentRoutingSet bool
	ContentRouting    *domain.ContentRoutingPolicy
	ExpectedVersion   *int64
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
		return fmt.Errorf("model route group: %w", err)
	}
	return nil
}

// SetInstanceSyncer 设置运行中实例的模型列表推送（应用组装时注入；为 nil 时只在实例启动时生效）。
func (s *ModelRouteGroupService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }

func loadRouteGroup(ctx context.Context, q *sqlc.Queries, tenantID, id string, forUpdate bool) (sqlc.ModelRouteGroup, error) {
	var g sqlc.ModelRouteGroup
	var err error
	if forUpdate {
		g, err = q.GetModelRouteGroupForUpdate(ctx, sqlc.GetModelRouteGroupForUpdateParams{TenantID: tenantID, ID: id})
	} else {
		g, err = q.GetModelRouteGroup(ctx, sqlc.GetModelRouteGroupParams{TenantID: tenantID, ID: id})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return g, errs.NotFound("model route group")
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
		members = append(members, domain.RouteMember{
			ProviderID: r.ProviderID, BackendModel: r.BackendModel, BackendRouteRef: r.BackendRouteRef, Protocol: r.Protocol,
			Priority: r.Priority, Weight: r.Weight,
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
	return newRouteRevision(r, strategy.Strategy, members, strategy.ContentRouting), nil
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
// 且支持所选协议；启用状态与项目范围在发布时校验。
func replaceMembers(ctx context.Context, q *sqlc.Queries, tenantID, groupID string, members []domain.RouteMember) error {
	for i, m := range members {
		p, e, err := lookupCatalog(ctx, q, tenantID, m)
		if err != nil {
			return err
		}
		field := fmt.Sprintf("members[%d]", i)
		if p.ID == "" {
			return invalidArgument(field+".provider_id", fmt.Errorf("provider %s does not exist", m.ProviderID))
		}
		if e == nil {
			return invalidArgument(field+".backend_model", fmt.Errorf("model %s is not in the catalog of %s", m.BackendModel, m.ProviderID))
		}
		if !slices.Contains(e.Protocols, m.Protocol) {
			return invalidArgument(field+".protocol", fmt.Errorf("the catalog entry does not support protocol %s", m.Protocol))
		}
	}
	if err := q.DeleteModelRouteMembers(ctx, sqlc.DeleteModelRouteMembersParams{TenantID: tenantID, RouteGroupID: groupID}); err != nil {
		return err
	}
	for _, m := range members {
		if err := q.CreateModelRouteMember(ctx, sqlc.CreateModelRouteMemberParams{
			ID: ids.New(ids.ModelRouteMember), TenantID: tenantID, RouteGroupID: groupID, ProviderID: m.ProviderID,
			BackendModel: m.BackendModel, BackendRouteRef: m.BackendRouteRef, Protocol: m.Protocol, Priority: m.Priority, Weight: m.Weight,
		}); err != nil {
			return err
		}
	}
	return nil
}

type normalizedGroup struct {
	name, slug, description, strategy string
	members                           []domain.RouteMember
	contentRouting                    *domain.ContentRoutingPolicy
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

// Create 新建路由组草稿（租户管理员）。
func (s *ModelRouteGroupService) Create(ctx context.Context, in RouteGroupInput) (*RouteGroup, error) {
	if in.Name == nil || in.ModelSlug == nil {
		return nil, invalidArgument("name", errors.New("name and model_slug are required"))
	}
	if in.Strategy == nil {
		order := domain.RouteStrategyOrder
		in.Strategy = &order
	}
	if in.Members == nil {
		in.Members = &[]domain.RouteMember{}
	}
	n, err := normalizeRouteGroup(in)
	if err != nil {
		return nil, err
	}
	var out *RouteGroup
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		allowed := []string{}
		if in.AllowedProjectIDs != nil {
			if allowed, err = checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs); err != nil {
				return err
			}
		}
		if err := validateDecisionModelDraft(ctx, q, tenantID, n.contentRouting); err != nil {
			return err
		}
		g, err := q.CreateModelRouteGroup(ctx, sqlc.CreateModelRouteGroupParams{
			ID: ids.New(ids.ModelRouteGroup), TenantID: tenantID, Name: n.name, ModelSlug: n.slug, Description: n.description,
			Strategy: n.strategy, AllowedProjectIds: allowed, CreatedBy: text(userID),
			ContentRouting: domain.MarshalContentRouting(n.contentRouting),
		})
		if err != nil {
			return routeGroupConflict(err)
		}
		if err := replaceMembers(ctx, q, tenantID, g.ID, n.members); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelRouteGroup", ResourceType: "model_route_group", ResourceID: g.ID,
			Params: map[string]any{
				"name": n.name, "model_slug": n.slug, "strategy": n.strategy, "members": membersParam(n.members),
				"allowed_project_ids": allowed,
			},
		}); err != nil {
			return err
		}
		out, err = routeGroupView(ctx, q, g)
		return err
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

// Update 修改路由组草稿、项目范围或状态（停用 / 启用）。草稿修改不影响当前发布版本，需再次发布才生效。
func (s *ModelRouteGroupService) Update(ctx context.Context, id string, in RouteGroupInput) (*RouteGroup, error) {
	n, err := normalizeRouteGroup(in)
	if err != nil {
		return nil, err
	}
	var out *RouteGroup
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := loadRouteGroup(ctx, q, tenantID, id, true)
		if err != nil {
			return err
		}
		if in.ExpectedVersion != nil && *in.ExpectedVersion != cur.DraftVersion {
			return versionConflict(cur.DraftVersion)
		}
		arg := sqlc.UpdateModelRouteGroupDraftParams{TenantID: tenantID, ID: id}
		changed := map[string]any{}
		if in.Name != nil {
			arg.Name, changed["name"] = text(n.name), n.name
		}
		if in.ModelSlug != nil {
			arg.ModelSlug, changed["model_slug"] = text(n.slug), n.slug
		}
		if in.Description != nil {
			arg.Description, changed["description_changed"] = text(n.description), true
		}
		if in.Strategy != nil {
			arg.Strategy, changed["strategy"] = text(n.strategy), n.strategy
		}
		if in.Status != nil {
			status, err := domain.RouteGroupStatusChange(*in.Status, cur.PublishedRevisionID.Valid)
			if err != nil {
				return gatewayFieldErr(err)
			}
			arg.Status, changed["status"] = text(status), status
		}
		if in.AllowedProjectIDs != nil {
			allowed, err := checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs)
			if err != nil {
				return err
			}
			arg.AllowedProjectIds, changed["allowed_project_ids"] = allowed, allowed
		}
		if in.ContentRoutingSet {
			if err := validateDecisionModelDraft(ctx, q, tenantID, n.contentRouting); err != nil {
				return err
			}
			arg.ContentRouting = domain.MarshalContentRouting(n.contentRouting)
			changed["content_routing_changed"] = true
		}
		g, err := q.UpdateModelRouteGroupDraft(ctx, arg)
		if err != nil {
			return routeGroupConflict(err)
		}
		if in.Members != nil {
			if err := replaceMembers(ctx, q, tenantID, id, n.members); err != nil {
				return err
			}
			changed["members"] = membersParam(n.members)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelRouteGroup", ResourceType: "model_route_group", ResourceID: id, Params: changed,
		}); err != nil {
			return err
		}
		out, err = routeGroupView(ctx, q, g)
		return err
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
		cur, err := loadRouteGroup(ctx, q, tenantID, id, true)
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
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		cur, err := loadRouteGroup(ctx, q, tenantID, id, true)
		if err != nil {
			return err
		}
		if expectedVersion != cur.DraftVersion {
			return versionConflict(cur.DraftVersion)
		}
		draft, err := routeGroupView(ctx, q, cur)
		if err != nil {
			return err
		}
		cands := make([]domain.PublishCandidate, 0, len(draft.Members))
		snapshot := make([]domain.RouteMember, 0, len(draft.Members))
		for _, m := range draft.Members {
			p, e, err := lookupCatalog(ctx, q, tenantID, m)
			if err != nil {
				return err
			}
			c := domain.PublishCandidate{Member: m, ProviderFound: p.ID != "", ProviderStatus: p.Status, ProviderAllowed: p.AllowedProjectIds}
			if e != nil {
				c.EntryFound, c.EntryEnabled, c.EntryProtocols = true, e.Enabled, e.Protocols
			}
			cands = append(cands, c)
			m.PluginKey = p.PluginKey
			snapshot = append(snapshot, m)
		}
		if err := domain.ValidatePublish(cur.Status, cur.Strategy, cur.AllowedProjectIds, cands); err != nil {
			details := map[string]any{"status": cur.Status}
			var problem domain.PublishProblem
			if errors.As(err, &problem) {
				details["member_index"] = problem.Index
			}
			return errs.Wrap(errs.CodeInvalidState, err.Error(), err).WithDetails(details)
		}
		var normalizedCR *domain.ContentRoutingPolicy
		if draft.ContentRouting.Active() {
			if normalizedCR, err = domain.NormalizeContentRouting(draft.ContentRouting, len(draft.Members)); err != nil {
				return gatewayFieldErr(err)
			}
			if err := validateDecisionModelPublish(ctx, q, tenantID, normalizedCR); err != nil {
				return err
			}
		}
		strategy, err := json.Marshal(domain.RouteStrategySnapshot{Strategy: cur.Strategy, ContentRouting: normalizedCR})
		if err != nil {
			return err
		}
		members, err := json.Marshal(snapshot)
		if err != nil {
			return err
		}
		no, err := q.NextModelRouteRevisionNo(ctx, sqlc.NextModelRouteRevisionNoParams{TenantID: tenantID, RouteGroupID: id})
		if err != nil {
			return err
		}
		now := pgtype.Timestamptz{Time: s.clock.Now().UTC(), Valid: true}
		r, err := q.CreateModelRouteRevision(ctx, sqlc.CreateModelRouteRevisionParams{
			ID: ids.New(ids.ModelRouteRevision), TenantID: tenantID, RouteGroupID: id, RevisionNo: no,
			StrategySnapshot: strategy, MembersSnapshot: members, PublishedBy: text(userID), PublishedAt: now,
		})
		if err != nil {
			return err
		}
		g, err := q.PublishModelRouteGroup(ctx, sqlc.PublishModelRouteGroupParams{
			TenantID: tenantID, ID: id, ExpectedVersion: expectedVersion, RevisionID: text(r.ID), PublishedAt: now,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return versionConflict(cur.DraftVersion)
		}
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "publishModelRouteGroup", ResourceType: "model_route_group", ResourceID: id,
			Params: map[string]any{
				"revision_id": r.ID, "revision_no": r.RevisionNo, "strategy": cur.Strategy, "members": membersParam(snapshot),
			},
		}); err != nil {
			return err
		}
		if rev, err = revisionView(r); err != nil {
			return err
		}
		out, err = routeGroupView(ctx, q, g)
		return err
	})
	return out, rev, err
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
