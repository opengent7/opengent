package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) RevokeInstanceSessions(ctx context.Context, req gen.RevokeInstanceSessionsRequestObject) (gen.RevokeInstanceSessionsResponseObject, error) {
	out, err := a.Instances.RevokeSessions(requestContext(ctx), req.Instance)
	if err != nil {
		return nil, err
	}
	resp := gen.RevokeInstanceSessions200JSONResponse{Status: gen.InstanceSessionRevocationStatus(out.Status)}
	if out.Status == service.SessionRevocationRevoked {
		resp.RevokedCount = ptr(out.RevokedCount)
	}
	return resp, nil
}

func (a *API) ListInstanceEvents(ctx context.Context, req gen.ListInstanceEventsRequestObject) (gen.ListInstanceEventsResponseObject, error) {
	var types []string
	if req.Params.Type != nil {
		types = strs(*req.Params.Type)
	}
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Instances.ListEvents(ctx, req.Instance, types, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListInstanceEvents200JSONResponse{
		Items: mapSlice(page.Items, func(e service.InstanceEventView) gen.InstanceEvent {
			return gen.InstanceEvent{Seq: e.Seq, Type: gen.InstanceEventType(e.Type), Data: e.Data, CreatedAt: e.CreatedAt}
		}),
		NextPageToken: optStr(page.NextPageToken),
	}, nil
}

func (a *API) ListOperations(ctx context.Context, req gen.ListOperationsRequestObject) (gen.ListOperationsResponseObject, error) {
	p := req.Params
	size, token := pageParams(p.PageSize, p.PageToken)
	page, err := a.Instances.ListTenantOperations(ctx, service.OperationFilter{
		Status: enumStr(p.Status), ProjectID: deref(p.ProjectId), ActorType: enumStr(p.ActorType),
	}, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListOperations200JSONResponse{Items: mapSlice(page.Items, operationDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) ListInstanceOperations(ctx context.Context, req gen.ListInstanceOperationsRequestObject) (gen.ListInstanceOperationsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Instances.ListOperations(ctx, req.Instance, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListInstanceOperations200JSONResponse{Items: mapSlice(page.Items, operationDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) GetInstanceLogs(ctx context.Context, req gen.GetInstanceLogsRequestObject) (gen.GetInstanceLogsResponseObject, error) {
	out, err := a.Instances.Logs(ctx, req.Instance, req.Params.Tail)
	if err != nil {
		return nil, err
	}
	return gen.GetInstanceLogs200JSONResponse{
		Lines: out.Lines, Truncated: out.Truncated, CollectedAt: out.CollectedAt, Redactions: out.Redactions,
	}, nil
}
