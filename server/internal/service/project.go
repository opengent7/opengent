package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ProjectService 提供项目读写，并做项目授权（需求文档 §3.2、§6.8.6）。
type ProjectService struct {
	store Store
	audit *audit.Recorder
	stops InstanceStopper
}

// NewProjectService 创建 ProjectService。
func NewProjectService(s Store, rec *audit.Recorder, stops InstanceStopper) *ProjectService {
	return &ProjectService{store: s, audit: rec, stops: stops}
}

// ProjectPage 是一页项目。
type ProjectPage struct {
	Items []ProjectListItem
	// Roles 是调用者在各项目中的角色（项目 ID → project_admin / project_member），不是成员的项目没有条目。
	Roles         map[string]string
	NextPageToken string
}

// ProjectListItem 是项目列表项及其当前成员、实例计数。
type ProjectListItem struct {
	Project       ProjectView
	MemberCount   int64
	InstanceCount int64
}

// List 返回当前租户中调用者可见的项目：租户管理员看到全部，其他成员只看到自己所属的项目。
func (s *ProjectService) List(ctx context.Context, pageSize int, pageToken string) (*ProjectPage, error) {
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
	listAll := authz.CanTenant(p, authz.ProjectListAll) == nil
	var rows []ProjectListItem
	roles := map[string]string{}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		mine, err := q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: sc.TenantID, UserID: p.UserID})
		if err != nil {
			return err
		}
		for _, r := range mine {
			roles[r.ProjectID] = r.Role
		}
		limit := int32(size + 1) //nolint:gosec // size <= pagination.MaxPageSize
		if listAll {
			listed, listErr := q.ListProjectsPage(ctx, sqlc.ListProjectsPageParams{
				TenantID: sc.TenantID, AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: limit,
			})
			err = listErr
			for _, r := range listed {
				rows = append(rows, ProjectListItem{Project: newProjectView(sqlc.Project{
					ID: r.ID, TenantID: r.TenantID, Name: r.Name, Slug: r.Slug, Description: r.Description,
					Status: r.Status, CreatedAt: r.CreatedAt,
				}), MemberCount: r.MemberCount, InstanceCount: r.InstanceCount})
			}
		} else {
			listed, listErr := q.ListProjectsForMemberPage(ctx, sqlc.ListProjectsForMemberPageParams{
				TenantID: sc.TenantID, UserID: p.UserID, AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: limit,
			})
			err = listErr
			for _, r := range listed {
				rows = append(rows, ProjectListItem{Project: newProjectView(sqlc.Project{
					ID: r.ID, TenantID: r.TenantID, Name: r.Name, Slug: r.Slug, Description: r.Description,
					Status: r.Status, CreatedAt: r.CreatedAt,
				}), MemberCount: r.MemberCount, InstanceCount: r.InstanceCount})
			}
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list projects in %s: %w", sc.TenantID, err)
	}
	page := &ProjectPage{Items: rows, Roles: roles}
	if len(rows) > size {
		page.Items = rows[:size]
		last := page.Items[size-1].Project
		page.NextPageToken = pagination.Encode(pagination.Cursor{
			CreatedAt: last.CreatedAt.Format(time.RFC3339Nano), ID: last.ID,
		})
	}
	return page, nil
}

// Stats 返回调用者可见项目的当前成员数与未清除实例数。
func (s *ProjectService) Stats(ctx context.Context, projectID string) (int64, int64, error) {
	var counts sqlc.GetProjectCountsRow
	err := s.withProject(ctx, projectID, authz.ProjectRead, func(q *sqlc.Queries, p sqlc.Project) error {
		var err error
		counts, err = q.GetProjectCounts(ctx, sqlc.GetProjectCountsParams{
			MemberTenantID: p.TenantID, MemberProjectID: p.ID, InstanceTenantID: p.TenantID, InstanceProjectID: p.ID,
		})
		return err
	})
	return counts.MemberCount, counts.InstanceCount, err
}

// Get 返回项目；看不到该项目时返回 NOT_FOUND。
func (s *ProjectService) Get(ctx context.Context, projectID string) (ProjectView, string, error) {
	var out ProjectView
	var role string
	err := s.withProject(ctx, projectID, authz.ProjectRead, func(q *sqlc.Queries, p sqlc.Project) error {
		out = newProjectView(p)
		var err error
		role, err = projectRole(ctx, q, p.TenantID, p.ID, currentUserID(ctx))
		return err
	})
	return out, role, err
}

// ProjectUpdate 是项目的可修改字段；nil 表示不修改。
type ProjectUpdate struct {
	Name        *string
	Description *string
	// DefaultCustomImageID 是项目默认镜像（自定义镜像 CI5）：nil 不修改，指向空串表示清除。
	DefaultCustomImageID *string
	// MemberImageChoice 是成员能否在创建实例与 :upgrade 时选择镜像。
	MemberImageChoice *bool
	// StandardImageChoice 是成员能否在创建实例时显式选择平台标准镜像（第 77 项）。
	StandardImageChoice *bool
	// ModelKeyIssuers 是项目对"谁能签发模型 API Key"的覆盖（inherit / all_members / project_admins，D-084 第 151 项）。
	ModelKeyIssuers *string
}

// Update 修改项目（项目管理员或租户管理员）。
func (s *ProjectService) Update(ctx context.Context, projectID string, in ProjectUpdate) (ProjectView, error) {
	arg := sqlc.UpdateProjectParams{ID: projectID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return ProjectView{}, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.Description != nil {
		if err := domain.ValidateDescription(*in.Description); err != nil {
			return ProjectView{}, invalidArgument("description", err)
		}
		arg.Description, changed["description_changed"] = text(*in.Description), true
	}
	var out sqlc.Project
	err := s.withProject(ctx, projectID, authz.ProjectUpdate, func(q *sqlc.Queries, p sqlc.Project) error {
		arg.TenantID = p.TenantID
		var err error
		if out, err = q.UpdateProject(ctx, arg); err != nil {
			return err
		}
		if in.DefaultCustomImageID != nil || in.MemberImageChoice != nil || in.StandardImageChoice != nil {
			set := sqlc.SetProjectImageSettingsParams{TenantID: p.TenantID, ID: p.ID}
			if in.DefaultCustomImageID != nil {
				set.SetDefault = true
				if id := *in.DefaultCustomImageID; id != "" {
					if err := checkDefaultImage(ctx, q, p.TenantID, p.ID, id, "default_custom_image_id"); err != nil {
						return err
					}
					set.DefaultCustomImageID = text(id)
				}
				changed["default_custom_image_id"] = *in.DefaultCustomImageID
			}
			if in.MemberImageChoice != nil {
				set.MemberImageChoice = pgtype.Bool{Bool: *in.MemberImageChoice, Valid: true}
				changed["member_image_choice"] = *in.MemberImageChoice
			}
			if in.StandardImageChoice != nil {
				set.StandardImageChoice = pgtype.Bool{Bool: *in.StandardImageChoice, Valid: true}
				changed["standard_image_choice"] = *in.StandardImageChoice
			}
			if out, err = q.SetProjectImageSettings(ctx, set); err != nil {
				return err
			}
		}
		if in.ModelKeyIssuers != nil {
			if err := s.checkModelKeyIssuers(ctx, q, p, *in.ModelKeyIssuers); err != nil {
				return err
			}
			if out, err = q.SetProjectModelKeyIssuers(ctx, sqlc.SetProjectModelKeyIssuersParams{
				TenantID: p.TenantID, ID: p.ID, ModelKeyIssuers: *in.ModelKeyIssuers,
			}); err != nil {
				return err
			}
			changed["model_key_issuers"] = *in.ModelKeyIssuers
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateProject", ResourceType: "project", ResourceID: p.ID, Params: changed,
		})
	})
	return newProjectView(out), err
}

// checkModelKeyIssuers 校验项目的签发人范围覆盖（D-084 第 151 项）：项目管理员只能收紧（project_admins）或回到租户策略
// （inherit）；在租户策略为 project_admins 时放宽为 all_members 需要租户管理员（PERMISSION_DENIED，details.reason=
// tenant_admin_required），租户策略开启 model_virtual_key_project_admins_loosen 时项目管理员也可以（第 157 项）。
func (s *ProjectService) checkModelKeyIssuers(ctx context.Context, q *sqlc.Queries, p sqlc.Project, v string) error {
	if !domain.ValidProjectModelKeyIssuers(v) {
		return invalidArgument("model_key_issuers", errors.New("model_key_issuers must be inherit, all_members or project_admins"))
	}
	if v != domain.ModelKeyIssuersAllMembers {
		return nil
	}
	_, principal, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if authz.CanTenant(principal, authz.ModelVirtualKeyManage) == nil {
		return nil
	}
	policy, err := loadSecurityPolicy(ctx, q, p.TenantID)
	if err != nil {
		return err
	}
	if !domain.CanLoosenModelKeyIssuers(policy.ModelKeySwitches, false) {
		return errs.New(errs.CodePermissionDenied, "only tenant admins can let every member issue model API keys here").
			WithDetails(map[string]any{"reason": "tenant_admin_required", "field": "model_key_issuers"})
	}
	return nil
}

// withProject 在租户作用域的事务中加载项目、做项目授权，再执行 fn。
// 授权失败时事务回滚；看不到的项目与不存在的项目一样返回 NOT_FOUND。
func (s *ProjectService) withProject(ctx context.Context, projectID string, action authz.ProjectAction,
	fn func(q *sqlc.Queries, p sqlc.Project) error,
) error {
	return s.withProjectTx(ctx, projectID, action, func(q *sqlc.Queries, _ pgx.Tx, p sqlc.Project) error { return fn(q, p) })
}

// withProjectTx 同 withProject，同时把事务交给 fn（停止实例时需要在同一事务中写入任务队列）。
func (s *ProjectService) withProjectTx(ctx context.Context, projectID string, action authz.ProjectAction,
	fn func(q *sqlc.Queries, tx pgx.Tx, p sqlc.Project) error,
) error {
	sc, principal, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: principal.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		p, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: projectID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("project")
		}
		if err != nil {
			return err
		}
		role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: sc.TenantID, ProjectID: p.ID, UserID: principal.UserID,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := authz.CanProject(principal, role, action); err != nil {
			return err
		}
		return fn(q, tx, p)
	})
	if err != nil {
		return fmt.Errorf("project %s: %w", projectID, err)
	}
	return nil
}

func cursorArgs(c *pagination.Cursor) (at pgtype.Timestamptz, id pgtype.Text, err error) {
	if c == nil {
		return at, id, nil
	}
	t, perr := time.Parse(time.RFC3339Nano, c.CreatedAt)
	if perr != nil {
		return at, id, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", perr)
	}
	return ts(t), text(c.ID), nil
}

// CreateProjectInput 是创建项目的参数。
type CreateProjectInput struct {
	Name        string
	Slug        string
	Description string
}

// Create 在当前租户中创建项目（租户管理员），项目数受套餐 max_projects 限制。
func (s *ProjectService) Create(ctx context.Context, in CreateProjectInput) (ProjectView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return ProjectView{}, err
	}
	if err := authz.CanTenant(p, authz.ProjectCreate); err != nil {
		return ProjectView{}, err
	}
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return ProjectView{}, invalidArgument("name", err)
	}
	if err := domain.ValidateProjectSlug(in.Slug); err != nil {
		return ProjectView{}, invalidArgument("slug", err)
	}
	if err := domain.ValidateDescription(in.Description); err != nil {
		return ProjectView{}, invalidArgument("description", err)
	}
	var out sqlc.Project
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if err := q.LockTenantProjects(ctx, sc.TenantID); err != nil {
			return err
		}
		v, err := loadView(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		plan, err := q.GetPlan(ctx, v.PlanID)
		if err != nil {
			return err
		}
		if plan.MaxProjects.Valid {
			n, err := q.CountProjects(ctx, sc.TenantID)
			if err != nil {
				return err
			}
			if n >= int64(plan.MaxProjects.Int32) {
				return errs.New(errs.CodeQuotaExceeded, "project limit reached").
					WithDetails(map[string]any{"limit": plan.MaxProjects.Int32, "resource": "projects"})
			}
		}
		out, err = q.CreateProject(ctx, sqlc.CreateProjectParams{
			ID: ids.New(ids.Project), TenantID: sc.TenantID, Name: name, Slug: in.Slug, Description: in.Description,
			CreatedBy: text(p.UserID),
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "slug is already taken").WithDetails(map[string]any{"field": "slug"})
		}
		if err != nil {
			return err
		}
		if p.UserID != "" {
			if _, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
				TenantID: sc.TenantID, ProjectID: out.ID, UserID: p.UserID, Role: authz.ProjectAdmin,
			}); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createProject", ResourceType: "project", ResourceID: out.ID,
			Params: map[string]any{"slug": in.Slug},
		})
	})
	if err != nil {
		return ProjectView{}, fmt.Errorf("create project %q: %w", in.Slug, err)
	}
	return newProjectView(out), nil
}

// ChangeStatus 归档（op = "archive"）或恢复（op = "unarchive"）项目（租户管理员）。
// 归档时在同一事务中请求停止项目实例；归档项目不能新建实例。
func (s *ProjectService) ChangeStatus(ctx context.Context, projectID, op string) (ProjectView, error) {
	var out sqlc.Project
	err := s.withProjectTx(ctx, projectID, authz.ProjectArchive, func(q *sqlc.Queries, tx pgx.Tx, p sqlc.Project) error {
		next, err := domain.NextProjectStatus(p.Status, op)
		if err != nil {
			return errs.Wrap(errs.CodeInvalidState, "project is "+p.Status, err).WithDetails(map[string]any{"status": p.Status})
		}
		if out, err = q.UpdateProjectStatus(ctx, sqlc.UpdateProjectStatusParams{TenantID: p.TenantID, ID: p.ID, Status: next}); err != nil {
			return err
		}
		// 归档后不能新建实例，已有实例转 Stopped（需求文档 §6.8.5）。
		stopped, keys := 0, 0
		if next == domain.ProjectArchived {
			if stopped, err = s.stops.RequestStop(ctx, q, tx, lifecycle.StopFilter{TenantID: p.TenantID, ProjectID: p.ID},
				lifecycle.Actor{UserID: currentUserID(ctx)}); err != nil {
				return err
			}
			// 项目的模型网关虚拟 Key 全部吊销（恢复项目不会恢复它们）。
			if keys, err = RevokeModelVirtualKeysFor(ctx, q, p.TenantID, p.ID, "", domain.VirtualKeyRevokedProjectArchive, currentUserID(ctx)); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: op + "Project", ResourceType: "project", ResourceID: p.ID,
			Params: map[string]any{"from": p.Status, "to": next, "instances_stopping": stopped, "model_keys_revoked": keys},
		})
	})
	return newProjectView(out), err
}

// Delete 删除项目（租户管理员）。项目内仍有实例（已清除的除外）时拒绝删除（需求文档 §6.8.5）。
func (s *ProjectService) Delete(ctx context.Context, projectID string) error {
	return s.withProject(ctx, projectID, authz.ProjectDelete, func(q *sqlc.Queries, p sqlc.Project) error {
		n, err := q.CountProjectInstances(ctx, sqlc.CountProjectInstancesParams{TenantID: p.TenantID, ProjectID: p.ID})
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.New(errs.CodeInvalidState, "delete all instances in the project first").WithDetails(map[string]any{"instances": n})
		}
		if _, err := q.DeleteProject(ctx, sqlc.DeleteProjectParams{TenantID: p.TenantID, ID: p.ID}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteProject", ResourceType: "project", ResourceID: p.ID, Params: map[string]any{"slug": p.Slug},
		})
	})
}

// ProjectMember 是项目成员。
type ProjectMember struct {
	UserID  string
	Email   string
	Name    string
	Role    string
	AddedAt time.Time
}

// ProjectMemberPage 是一页项目成员。
type ProjectMemberPage struct {
	Items         []ProjectMember
	NextPageToken string
}

// ListMembers 返回一页项目成员；query 按邮箱或姓名搜索，userIDs 非空时只返回这些成员。
func (s *ProjectService) ListMembers(ctx context.Context, projectID, query string, userIDs []string, pageSize int, pageToken string) (*ProjectMemberPage, error) {
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	afterAt, afterID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	if userIDs == nil {
		userIDs = []string{}
	}
	size := pagination.PageSize(pageSize)
	page := &ProjectMemberPage{}
	err = s.withProject(ctx, projectID, authz.ProjectRead, func(q *sqlc.Queries, p sqlc.Project) error {
		rows, err := q.ListProjectMembers(ctx, sqlc.ListProjectMembersParams{
			TenantID: p.TenantID, ProjectID: p.ID, UserIds: userIDs, Q: optText(likeEscape(query)),
			AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: int32(size + 1), //nolint:gosec // size <= MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			last := rows[size-1]
			page.NextPageToken = pagination.Encode(pagination.Cursor{
				CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.UserID,
			})
		}
		page.Items = make([]ProjectMember, 0, len(rows))
		for _, r := range rows {
			page.Items = append(page.Items, ProjectMember{UserID: r.UserID, Email: r.Email, Name: r.Name, Role: r.Role, AddedAt: r.CreatedAt.Time})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

// AddMember 把本租户的有效成员加入项目（项目管理员或租户管理员）。
func (s *ProjectService) AddMember(ctx context.Context, projectID, userID, role string) (*ProjectMember, error) {
	if err := domain.ValidateProjectRole(role); err != nil {
		return nil, invalidArgument("role", err)
	}
	var out *ProjectMember
	err := s.withProject(ctx, projectID, authz.ProjectManageMembers, func(q *sqlc.Queries, p sqlc.Project) error {
		m, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: p.TenantID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && m.Status != "active") {
			return errs.NotFound("user")
		}
		if err != nil {
			return err
		}
		pm, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			ProjectID: p.ID, TenantID: p.TenantID, UserID: userID, Role: role, AddedBy: text(currentUserID(ctx)),
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "user is already a project member")
		}
		if err != nil {
			return err
		}
		out = &ProjectMember{UserID: userID, Email: m.Email, Name: m.Name, Role: pm.Role, AddedAt: pm.CreatedAt.Time}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "addProjectMember", ResourceType: "project", ResourceID: p.ID,
			Params: map[string]any{"user_id": userID, "role": role},
		})
	})
	return out, err
}

// UpdateMemberRole 修改项目成员的项目内角色。
func (s *ProjectService) UpdateMemberRole(ctx context.Context, projectID, userID, role string) error {
	if err := domain.ValidateProjectRole(role); err != nil {
		return invalidArgument("role", err)
	}
	return s.withProject(ctx, projectID, authz.ProjectManageMembers, func(q *sqlc.Queries, p sqlc.Project) error {
		n, err := q.UpdateProjectMemberRole(ctx, sqlc.UpdateProjectMemberRoleParams{
			TenantID: p.TenantID, ProjectID: p.ID, UserID: userID, Role: role,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("project member")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateProjectMember", ResourceType: "project", ResourceID: p.ID,
			Params: map[string]any{"user_id": userID, "role": role},
		})
	})
}

// RemoveMember 把成员移出项目。
// 在同一事务中请求停止该成员在项目内的实例（需求文档 §5.3.5）。
func (s *ProjectService) RemoveMember(ctx context.Context, projectID, userID string) error {
	return s.withProjectTx(ctx, projectID, authz.ProjectManageMembers, func(q *sqlc.Queries, tx pgx.Tx, p sqlc.Project) error {
		n, err := q.RemoveProjectMember(ctx, sqlc.RemoveProjectMemberParams{TenantID: p.TenantID, ProjectID: p.ID, UserID: userID})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("project member")
		}
		// 被移出项目的成员在该项目中的实例转 Stopped，由租户管理员决定后续处理（需求文档 §5.3.5）。
		stopped, err := s.stops.RequestStop(ctx, q, tx, lifecycle.StopFilter{TenantID: p.TenantID, ProjectID: p.ID, OwnerID: userID},
			lifecycle.Actor{UserID: currentUserID(ctx)})
		if err != nil {
			return err
		}
		// 该成员在该项目中的模型网关虚拟 Key 一并吊销（plan-model-gateway-plugins.md §5.3）。
		keys, err := RevokeModelVirtualKeysFor(ctx, q, p.TenantID, p.ID, userID, domain.VirtualKeyRevokedProjectRemoval, currentUserID(ctx))
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "removeProjectMember", ResourceType: "project", ResourceID: p.ID,
			Params: map[string]any{"user_id": userID, "instances_stopping": stopped, "model_keys_revoked": keys},
		})
	})
}

func currentUserID(ctx context.Context) string {
	id, _ := auth.FromContext(ctx)
	return id.UserID
}
