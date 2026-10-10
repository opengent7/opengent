package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ProjectService 提供项目读写，并做项目授权（需求文档 §3.2、§6.8.6）。
type ProjectService struct {
	store Store
	audit *audit.Recorder
}

// NewProjectService 创建 ProjectService。
func NewProjectService(s Store, rec *audit.Recorder) *ProjectService {
	return &ProjectService{store: s, audit: rec}
}

// ProjectPage 是一页项目。
type ProjectPage struct {
	Items         []sqlc.Project
	NextPageToken string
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
	var rows []sqlc.Project
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		limit := int32(size + 1) //nolint:gosec // size <= pagination.MaxPageSize
		if listAll {
			rows, err = q.ListProjectsPage(ctx, sqlc.ListProjectsPageParams{
				TenantID: sc.TenantID, AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: limit,
			})
		} else {
			rows, err = q.ListProjectsForMemberPage(ctx, sqlc.ListProjectsForMemberPageParams{
				TenantID: sc.TenantID, UserID: p.UserID, AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: limit,
			})
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list projects in %s: %w", sc.TenantID, err)
	}
	page := &ProjectPage{Items: rows}
	if len(rows) > size {
		page.Items = rows[:size]
		last := page.Items[size-1]
		page.NextPageToken = pagination.Encode(pagination.Cursor{
			CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID,
		})
	}
	return page, nil
}

// Get 返回项目；看不到该项目时返回 NOT_FOUND。
func (s *ProjectService) Get(ctx context.Context, projectID string) (sqlc.Project, error) {
	var out sqlc.Project
	err := s.withProject(ctx, projectID, authz.ProjectRead, func(_ *sqlc.Queries, p sqlc.Project) error {
		out = p
		return nil
	})
	return out, err
}

// ProjectUpdate 是项目的可修改字段；nil 表示不修改。
type ProjectUpdate struct {
	Name        *string
	Description *string
}

// Update 修改项目（项目管理员或租户管理员）。
func (s *ProjectService) Update(ctx context.Context, projectID string, in ProjectUpdate) (sqlc.Project, error) {
	arg := sqlc.UpdateProjectParams{ID: projectID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return sqlc.Project{}, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.Description != nil {
		if err := domain.ValidateDescription(*in.Description); err != nil {
			return sqlc.Project{}, invalidArgument("description", err)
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
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateProject", ResourceType: "project", ResourceID: p.ID, Params: changed,
		})
	})
	return out, err
}

// withProject 在租户作用域的事务中加载项目、做项目授权，再执行 fn。
// 授权失败时事务回滚；看不到的项目与不存在的项目一样返回 NOT_FOUND。
func (s *ProjectService) withProject(ctx context.Context, projectID string, action authz.ProjectAction,
	fn func(q *sqlc.Queries, p sqlc.Project) error,
) error {
	sc, principal, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: principal.UserID}, func(q *sqlc.Queries) error {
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
		return fn(q, p)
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
