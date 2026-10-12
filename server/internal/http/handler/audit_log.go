package handler

import (
	"context"
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// AuditLogService 是审计查询接口依赖的用例。
type AuditLogService interface {
	List(ctx context.Context, f service.AuditLogFilter, pageSize int, pageToken string) (*service.AuditLogPage, error)
	ListPlatform(ctx context.Context, f service.AuditLogFilter, pageSize int, pageToken string) (*service.AuditLogPage, error)
}

// ListAuditLogs 返回当前租户的审计日志。
func (a *API) ListAuditLogs(ctx context.Context, req gen.ListAuditLogsRequestObject) (gen.ListAuditLogsResponseObject, error) {
	p := req.Params
	f := service.AuditLogFilter{
		Since: deref(p.Since), Until: deref(p.Until), ActorID: deref(p.ActorId), Action: deref(p.Action),
		ResourceType: deref(p.ResourceType), ResourceID: deref(p.ResourceId), Result: string(deref(p.Result)),
	}
	page, err := a.AuditLogs.List(ctx, f, deref(p.PageSize), deref(p.PageToken))
	if err != nil {
		return nil, err
	}
	return gen.ListAuditLogs200JSONResponse(auditLogListDTO(page)), nil
}

// ListPlatformAuditLogs 跨租户返回审计日志（超级管理员）。
func (a *API) ListPlatformAuditLogs(ctx context.Context, req gen.ListPlatformAuditLogsRequestObject) (gen.ListPlatformAuditLogsResponseObject, error) {
	p := req.Params
	f := service.AuditLogFilter{
		TenantID: deref(p.TenantId),
		Since:    deref(p.Since), Until: deref(p.Until), ActorID: deref(p.ActorId), Action: deref(p.Action),
		ResourceType: deref(p.ResourceType), ResourceID: deref(p.ResourceId), Result: string(deref(p.Result)),
	}
	page, err := a.AuditLogs.ListPlatform(ctx, f, deref(p.PageSize), deref(p.PageToken))
	if err != nil {
		return nil, err
	}
	return gen.ListPlatformAuditLogs200JSONResponse(auditLogListDTO(page)), nil
}

func auditLogListDTO(page *service.AuditLogPage) gen.AuditLogList {
	out := gen.AuditLogList{Items: make([]gen.AuditLog, 0, len(page.Items))}
	for _, l := range page.Items {
		out.Items = append(out.Items, auditLogDTO(l))
	}
	if page.NextPageToken != "" {
		out.NextPageToken = &page.NextPageToken
	}
	return out
}

func auditLogDTO(l sqlc.AuditLog) gen.AuditLog {
	params := map[string]any{}
	_ = json.Unmarshal(l.ParamsDigest, &params) // 写入时由 json.Marshal 生成；损坏时返回空对象
	d := gen.AuditLog{
		Id: l.ID, ActorType: gen.AuditLogActorType(l.ActorType), ActorId: l.ActorID, ActorRole: l.ActorRole,
		Ip: l.Ip, UserAgent: l.UserAgent, Action: l.Action, ResourceType: l.ResourceType, ResourceId: l.ResourceID,
		Params: params, Result: gen.AuditLogResult(l.Result), CreatedAt: l.CreatedAt.Time.UTC(),
	}
	if l.TenantID.Valid {
		d.TenantId = &l.TenantID.String
	}
	return d
}
