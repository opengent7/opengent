package service

import (
	"context"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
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
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var (
		rows        []sqlc.Notification
		unreadCount int64
	)
	err = withScopeReadBatch(ctx, s.store, store.Scope{UserID: id.UserID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListNotificationsPage(ctx, sqlc.ListNotificationsPageParams{
				UserID: id.UserID, UnreadOnly: unreadOnly, BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
			})
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			unreadCount, err = q.CountUnreadNotifications(ctx, id.UserID)
			return err
		},
	)
	if err != nil {
		return nil, fmt.Errorf("list notifications for %s: %w", id.UserID, err)
	}
	p, err := buildPageErr(rows, size,
		func(r sqlc.Notification) (time.Time, string) { return r.CreatedAt.Time, r.ID },
		newNotificationView,
	)
	if err != nil {
		return nil, fmt.Errorf("list notifications for %s: %w", id.UserID, err)
	}
	return &NotificationPage{
		Items:         p.Items,
		NextPageToken: p.NextPageToken,
		UnreadCount:   unreadCount,
	}, nil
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
