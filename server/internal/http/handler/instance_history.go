package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// RevokeInstanceSessions 吊销实例内的全部 T3 会话。
func (a *API) RevokeInstanceSessions(ctx context.Context, req gen.RevokeInstanceSessionsRequestObject) (gen.RevokeInstanceSessionsResponseObject, error) {
	out, err := a.Instances.RevokeSessions(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	resp := gen.RevokeInstanceSessions200JSONResponse{Status: gen.InstanceSessionRevocationStatus(out.Status)}
	if out.Status == service.SessionRevocationRevoked {
		n := out.RevokedCount
		resp.RevokedCount = &n
	}
	return resp, nil
}

// ListInstanceEvents 返回实例保留期内的事件。
func (a *API) ListInstanceEvents(ctx context.Context, req gen.ListInstanceEventsRequestObject) (gen.ListInstanceEventsResponseObject, error) {
	var types []string
	if req.Params.Type != nil {
		for _, t := range *req.Params.Type {
			types = append(types, string(t))
		}
	}
	page, err := a.Instances.ListEvents(ctx, req.Instance, types, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListInstanceEvents200JSONResponse{Items: make([]gen.InstanceEvent, 0, len(page.Items))}
	for _, e := range page.Items {
		resp.Items = append(resp.Items, gen.InstanceEvent{
			Seq: e.Seq, Type: gen.InstanceEventType(e.Type), Data: e.Data, CreatedAt: e.CreatedAt,
		})
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// ListOperations 返回当前租户内的操作记录列表。
func (a *API) ListOperations(ctx context.Context, req gen.ListOperationsRequestObject) (gen.ListOperationsResponseObject, error) {
	var f service.OperationFilter
	if req.Params.Status != nil {
		f.Status = string(*req.Params.Status)
	}
	if req.Params.ProjectId != nil {
		f.ProjectID = *req.Params.ProjectId
	}
	if req.Params.ActorType != nil {
		f.ActorType = string(*req.Params.ActorType)
	}
	page, err := a.Instances.ListTenantOperations(ctx, f, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListOperations200JSONResponse{Items: make([]gen.Operation, 0, len(page.Items))}
	for _, o := range page.Items {
		resp.Items = append(resp.Items, operationDTO(o))
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// ListInstanceOperations 返回实例的操作记录。
func (a *API) ListInstanceOperations(ctx context.Context, req gen.ListInstanceOperationsRequestObject) (gen.ListInstanceOperationsResponseObject, error) {
	page, err := a.Instances.ListOperations(ctx, req.Instance, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListInstanceOperations200JSONResponse{Items: make([]gen.Operation, 0, len(page.Items))}
	for _, o := range page.Items {
		resp.Items = append(resp.Items, operationDTO(o))
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// GetInstanceLogs 返回运行中实例的 Runtime 系统日志。
func (a *API) GetInstanceLogs(ctx context.Context, req gen.GetInstanceLogsRequestObject) (gen.GetInstanceLogsResponseObject, error) {
	out, err := a.Instances.Logs(ctx, req.Instance, req.Params.Tail)
	if err != nil {
		return nil, err
	}
	return gen.GetInstanceLogs200JSONResponse{
		Lines: out.Lines, Truncated: out.Truncated, CollectedAt: out.CollectedAt, Redactions: out.Redactions,
	}, nil
}
