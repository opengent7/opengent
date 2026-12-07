package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListMyNotifications(ctx context.Context, req gen.ListMyNotificationsRequestObject) (gen.ListMyNotificationsResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Notifications.List(ctx, id, deref(req.Params.UnreadOnly), size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListMyNotifications200JSONResponse{
		Items: mapSlice(page.Items, func(n service.NotificationView) gen.Notification {
			return gen.Notification{
				Id: n.ID, TenantId: optStr(n.TenantID), Type: n.Type, Title: n.Title, Body: n.Body,
				Data: n.Data, ReadAt: n.ReadAt, CreatedAt: n.CreatedAt,
			}
		}),
		UnreadCount: page.UnreadCount, NextPageToken: optStr(page.NextPageToken),
	}, nil
}

func (a *API) MarkNotificationRead(ctx context.Context, req gen.MarkNotificationReadRequestObject) (gen.MarkNotificationReadResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.Notifications.MarkRead(ctx, id, req.Notification); err != nil {
		return nil, err
	}
	return gen.MarkNotificationRead204Response{}, nil
}

func (a *API) MarkAllNotificationsRead(ctx context.Context, _ gen.MarkAllNotificationsReadRequestObject) (gen.MarkAllNotificationsReadResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.Notifications.MarkAllRead(ctx, id); err != nil {
		return nil, err
	}
	return gen.MarkAllNotificationsRead204Response{}, nil
}
