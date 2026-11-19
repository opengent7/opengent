package service

import (
	"encoding/json"
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// AuditLogView 是 AuditLogService 返回给 HTTP 层的一条审计日志。时间为 UTC；TenantID 为空表示平台级记录。
// Params 是写入时记录的参数摘要；无法解析时为空对象。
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
	_ = json.Unmarshal(l.ParamsDigest, &params) // 写入时由 json.Marshal 生成；损坏时返回空对象
	return AuditLogView{
		ID: l.ID, TenantID: l.TenantID.String, ActorType: l.ActorType, ActorID: l.ActorID, ActorRole: l.ActorRole,
		IP: l.Ip, UserAgent: l.UserAgent, Action: l.Action, ResourceType: l.ResourceType, ResourceID: l.ResourceID,
		Params: params, Result: l.Result, CreatedAt: l.CreatedAt.Time.UTC(),
	}
}
