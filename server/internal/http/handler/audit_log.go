package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListAuditLogs(ctx context.Context, req gen.ListAuditLogsRequestObject) (gen.ListAuditLogsResponseObject, error) {
	p := req.Params
	f := service.AuditLogFilter{
		Since: deref(p.Since), Until: deref(p.Until), ActorID: deref(p.ActorId), Action: deref(p.Action),
		ResourceType: deref(p.ResourceType), ResourceID: deref(p.ResourceId), Result: enumStr(p.Result),
	}
	size, token := pageParams(p.PageSize, p.PageToken)
	page, err := a.AuditLogs.List(ctx, f, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListAuditLogs200JSONResponse(auditLogListDTO(page)), nil
}

func (a *API) ListPlatformAuditLogs(ctx context.Context, req gen.ListPlatformAuditLogsRequestObject) (gen.ListPlatformAuditLogsResponseObject, error) {
	p := req.Params
	f := service.AuditLogFilter{
		TenantID: deref(p.TenantId),
		Since:    deref(p.Since), Until: deref(p.Until), ActorID: deref(p.ActorId), Action: deref(p.Action),
		ResourceType: deref(p.ResourceType), ResourceID: deref(p.ResourceId), Result: enumStr(p.Result),
	}
	size, token := pageParams(p.PageSize, p.PageToken)
	page, err := a.AuditLogs.ListPlatform(ctx, f, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListPlatformAuditLogs200JSONResponse(auditLogListDTO(page)), nil
}

func auditLogListDTO(page *service.AuditLogPage) gen.AuditLogList {
	return gen.AuditLogList{Items: mapSlice(page.Items, auditLogDTO), NextPageToken: optStr(page.NextPageToken)}
}

func auditLogDTO(l service.AuditLogView) gen.AuditLog {
	return gen.AuditLog{
		Id: l.ID, TenantId: optStr(l.TenantID), ActorType: gen.AuditLogActorType(l.ActorType), ActorId: l.ActorID,
		ActorRole: l.ActorRole, Ip: l.IP, UserAgent: l.UserAgent, Action: l.Action, ResourceType: l.ResourceType,
		ResourceId: l.ResourceID, Params: l.Params, Result: gen.AuditLogResult(l.Result), CreatedAt: l.CreatedAt,
	}
}
