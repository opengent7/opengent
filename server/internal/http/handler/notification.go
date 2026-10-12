package handler

import (
	"context"
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/http/gen"
)

// ListMyNotifications 返回当前用户的站内通知。
func (a *API) ListMyNotifications(ctx context.Context, req gen.ListMyNotificationsRequestObject) (gen.ListMyNotificationsResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	page, err := a.Notifications.List(ctx, id, deref(req.Params.UnreadOnly), deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListMyNotifications200JSONResponse{Items: make([]gen.Notification, 0, len(page.Items)), UnreadCount: page.UnreadCount}
	for _, n := range page.Items {
		item := gen.Notification{Id: n.ID, Type: n.Type, Title: n.Title, Body: n.Body, CreatedAt: n.CreatedAt.Time, Data: map[string]any{}}
		if err := json.Unmarshal(n.Data, &item.Data); err != nil {
			return nil, err
		}
		if n.TenantID.Valid {
			item.TenantId = &n.TenantID.String
		}
		if n.ReadAt.Valid {
			item.ReadAt = &n.ReadAt.Time
		}
		resp.Items = append(resp.Items, item)
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// MarkNotificationRead 标记为已读。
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

// MarkAllNotificationsRead 全部标记为已读。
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
