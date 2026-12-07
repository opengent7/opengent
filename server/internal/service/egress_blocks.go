package service

import (
	"context"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const EgressBlockRetention = 7 * 24 * time.Hour

type EgressBlockFilter struct {
	InstanceID   string
	Host         string
	Since, Until time.Time
}

type EgressBlockPage = Page[EgressBlockView]

func (s *EgressService) ListBlocks(ctx context.Context, f EgressBlockFilter, pageSize int, pageToken string) (*EgressBlockPage, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var rows []sqlc.EgressBlock
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		arg := sqlc.ListEgressBlocksParams{
			TenantID: sc.TenantID, InstanceID: optText(f.InstanceID), Host: optText(f.Host),
			Since: optTime(f.Since), Until: optTime(f.Until), VisibleProjects: []string{},
			BeforeSeenAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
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
	rows, next := paginate(rows, size, func(r sqlc.EgressBlock) (time.Time, string) { return r.LastSeenAt.Time, r.ID })
	return &EgressBlockPage{Items: newEgressBlockViews(rows), NextPageToken: next}, nil
}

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
