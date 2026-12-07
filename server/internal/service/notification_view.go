package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type NotificationView struct {
	ID        string
	TenantID  string
	Type      string
	Title     string
	Body      string
	Data      map[string]any
	ReadAt    *time.Time
	CreatedAt time.Time
}

func newNotificationView(n sqlc.Notification) (NotificationView, error) {
	v := NotificationView{
		ID: n.ID, TenantID: n.TenantID.String, Type: n.Type, Title: n.Title, Body: n.Body, Data: map[string]any{},
		ReadAt: utcTimePtr(n.ReadAt), CreatedAt: n.CreatedAt.Time.UTC(),
	}
	if err := json.Unmarshal(n.Data, &v.Data); err != nil {
		return NotificationView{}, fmt.Errorf("decode notification %s data: %w", n.ID, err)
	}
	return v, nil
}
