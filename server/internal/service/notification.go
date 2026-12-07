package service

import (
	"context"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type NotificationService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
}

func NewNotificationService(s Store, rec *audit.Recorder, c clock.Clock) *NotificationService {
	return &NotificationService{store: s, audit: rec, clock: c}
}

type NotificationPage struct {
	Items         []NotificationView
	NextPageToken string
	UnreadCount   int64
}

func (s *NotificationService) List(ctx context.Context, id auth.Identity, unreadOnly bool, pageSize int, pageToken string) (*NotificationPage, error) {
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	beforeAt, beforeID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(pageSize)
	page := &NotificationPage{}
	err = s.store.WithScope(ctx, store.Scope{UserID: id.UserID}, func(q *sqlc.Queries) error {
		rows, err := q.ListNotificationsPage(ctx, sqlc.ListNotificationsPageParams{
			UserID: id.UserID, UnreadOnly: unreadOnly, BeforeCreatedAt: beforeAt, BeforeID: beforeID,
			PageLimit: int32(size + 1), //nolint:gosec // size <= MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			last := rows[size-1]
			page.NextPageToken = pagination.Encode(pagination.Cursor{
				CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID,
			})
		}
		page.Items = make([]NotificationView, 0, len(rows))
		for _, r := range rows {
			v, err := newNotificationView(r)
			if err != nil {
				return err
			}
			page.Items = append(page.Items, v)
		}
		page.UnreadCount, err = q.CountUnreadNotifications(ctx, id.UserID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list notifications for %s: %w", id.UserID, err)
	}
	return page, nil
}

func (s *NotificationService) MarkRead(ctx context.Context, id auth.Identity, notificationID string) error {
	return s.store.WithScope(ctx, store.Scope{UserID: id.UserID}, func(q *sqlc.Queries) error {
		n, err := q.MarkNotificationRead(ctx, sqlc.MarkNotificationReadParams{UserID: id.UserID, ID: notificationID, Now: ts(s.clock.Now())})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("notification")
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "markNotificationRead", ResourceType: "notification", ResourceID: notificationID})
	})
}

func (s *NotificationService) MarkAllRead(ctx context.Context, id auth.Identity) error {
	return s.store.WithScope(ctx, store.Scope{UserID: id.UserID}, func(q *sqlc.Queries) error {
		n, err := q.MarkAllNotificationsRead(ctx, sqlc.MarkAllNotificationsReadParams{UserID: id.UserID, Now: ts(s.clock.Now())})
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "markAllNotificationsRead", ResourceType: "notification", Params: map[string]any{"count": n},
		})
	})
}
