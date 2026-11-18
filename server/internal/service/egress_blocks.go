package service

import (
	"context"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// EgressBlockRetention 是拦截记录的保留期（需求文档 §8.6.7）。
const EgressBlockRetention = 7 * 24 * time.Hour

// EgressBlockFilter 是拦截记录的筛选条件；零值表示不过滤。
type EgressBlockFilter struct {
	InstanceID   string
	Host         string
	Since, Until time.Time
}

// EgressBlockPage 是一页拦截记录（按最近一次出现倒序）。
type EgressBlockPage struct {
	Items         []EgressBlockView
	NextPageToken string
}

// ListBlocks 返回拦截记录：租户管理员看本租户全部；其他成员看自己的实例，项目管理员另看所管理项目中的实例。
func (s *EgressService) ListBlocks(ctx context.Context, f EgressBlockFilter, pageSize int, pageToken string) (*EgressBlockPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	before, size, err := auditCursor(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var rows []sqlc.EgressBlock
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		arg := sqlc.ListEgressBlocksParams{
			TenantID: sc.TenantID, InstanceID: optText(f.InstanceID), Host: optText(f.Host),
			Since: optTime(f.Since), Until: optTime(f.Until), VisibleProjects: []string{},
			BeforeSeenAt: before.at, BeforeID: before.id,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		}
		if authz.CanTenant(p, authz.InstanceListAll) != nil {
			arg.VisibleOwner = text(p.UserID)
			roles, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: sc.TenantID, UserID: p.UserID})
			if err != nil {
				return err
			}
			for _, r := range roles {
				if r.Role == authz.ProjectAdmin {
					arg.VisibleProjects = append(arg.VisibleProjects, r.ProjectID)
				}
			}
		}
		rows, err = q.ListEgressBlocks(ctx, arg)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list egress blocks: %w", err)
	}
	page := &EgressBlockPage{}
	if len(rows) > size {
		rows = rows[:size]
		last := rows[size-1]
		page.NextPageToken = nextToken(last.LastSeenAt, last.ID)
	}
	page.Items = newEgressBlockViews(rows)
	return page, nil
}

// PruneEgressBlocks 删除超过保留期的拦截记录（系统维护，平台作用域）。
func PruneEgressBlocks(ctx context.Context, s Store, now time.Time) (int64, error) {
	var n int64
	err := s.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		n, err = q.PruneEgressBlocks(ctx, ts(now.Add(-EgressBlockRetention)))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("prune egress blocks: %w", err)
	}
	return n, nil
}
