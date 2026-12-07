package service

import (
	"encoding/json"
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type AuditLogView struct {
	ID           string
	TenantID     string
	ActorType    string
	ActorID      string
	ActorRole    string
	IP           string
	UserAgent    string
	Action       string
	ResourceType string
	ResourceID   string
	Params       map[string]any
	Result       string
	CreatedAt    time.Time
}

func newAuditLogView(l sqlc.AuditLog) AuditLogView {
	params := map[string]any{}
	_ = json.Unmarshal(l.ParamsDigest, &params)
	return AuditLogView{
		ID: l.ID, TenantID: l.TenantID.String, ActorType: l.ActorType, ActorID: l.ActorID, ActorRole: l.ActorRole,
		IP: l.Ip, UserAgent: l.UserAgent, Action: l.Action, ResourceType: l.ResourceType, ResourceID: l.ResourceID,
		Params: params, Result: l.Result, CreatedAt: l.CreatedAt.Time.UTC(),
	}
}
