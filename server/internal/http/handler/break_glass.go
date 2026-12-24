package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func breakGlassDTO(g service.BreakGlassGrantView) gen.BreakGlassGrant {
	return gen.BreakGlassGrant{
		Id: g.ID, Kind: gen.BreakGlassGrantKind(g.Kind), InstanceId: g.InstanceID, InstanceName: optStr(g.InstanceName),
		ProjectId: g.ProjectID, ProjectName: optStr(g.ProjectName), OwnerId: g.OwnerID,
		RequesterId: g.RequesterID, RequesterName: optStr(g.RequesterName), RequesterEmail: optStr(g.RequesterEmail),
		Reason: g.Reason, DurationMinutes: int(g.DurationMinutes), IncludeFilesystem: g.IncludeFilesystem,
		ApprovalMode: gen.BreakGlassGrantApprovalMode(g.ApprovalMode), Status: gen.BreakGlassGrantStatus(g.Status),
		ApprovalDeadline: g.ApprovalDeadline, ActivatedAt: g.ActivatedAt, ExpiresAt: g.ExpiresAt,
		DecidedAt: g.DecidedAt, DecidedBy: optStr(g.DecidedBy), RevokedAt: g.RevokedAt,
		RevokedBy: optStr(g.RevokedBy), CreatedAt: g.CreatedAt,
	}
}

func (a *API) CreateBreakGlassGrant(ctx context.Context, req gen.CreateBreakGlassGrantRequestObject) (gen.CreateBreakGlassGrantResponseObject, error) {
	g, err := requireBody(req.Body, func(b *gen.CreateBreakGlassGrantJSONRequestBody) (service.BreakGlassGrantView, error) {
		return a.BreakGlass.Create(ctx, req.Instance, domain.BreakGlassRequest{
			Reason: b.Reason, DurationMinutes: deref(b.DurationMinutes), IncludeFilesystem: deref(b.IncludeFilesystem),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateBreakGlassGrant201JSONResponse(breakGlassDTO(g)), nil
}

func (a *API) ListBreakGlassGrants(ctx context.Context, req gen.ListBreakGlassGrantsRequestObject) (gen.ListBreakGlassGrantsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.BreakGlass.List(ctx, service.BreakGlassFilter{
		InstanceID: deref(req.Params.InstanceId), Status: enumStr(req.Params.Status), Kind: enumStr(req.Params.Kind),
	}, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListBreakGlassGrants200JSONResponse{Items: mapSlice(page.Items, breakGlassDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) GetBreakGlassGrant(ctx context.Context, req gen.GetBreakGlassGrantRequestObject) (gen.GetBreakGlassGrantResponseObject, error) {
	g, err := a.BreakGlass.Get(ctx, req.Grant)
	if err != nil {
		return nil, err
	}
	return gen.GetBreakGlassGrant200JSONResponse(breakGlassDTO(g)), nil
}

func (a *API) ApproveBreakGlassGrant(ctx context.Context, req gen.ApproveBreakGlassGrantRequestObject) (gen.ApproveBreakGlassGrantResponseObject, error) {
	g, err := a.BreakGlass.Approve(ctx, req.Grant)
	if err != nil {
		return nil, err
	}
	return gen.ApproveBreakGlassGrant200JSONResponse(breakGlassDTO(g)), nil
}

func (a *API) DenyBreakGlassGrant(ctx context.Context, req gen.DenyBreakGlassGrantRequestObject) (gen.DenyBreakGlassGrantResponseObject, error) {
	g, err := a.BreakGlass.Deny(ctx, req.Grant)
	if err != nil {
		return nil, err
	}
	return gen.DenyBreakGlassGrant200JSONResponse(breakGlassDTO(g)), nil
}

func (a *API) RevokeBreakGlassGrant(ctx context.Context, req gen.RevokeBreakGlassGrantRequestObject) (gen.RevokeBreakGlassGrantResponseObject, error) {
	g, err := a.BreakGlass.Revoke(requestContext(ctx), req.Grant)
	if err != nil {
		return nil, err
	}
	return gen.RevokeBreakGlassGrant200JSONResponse(breakGlassDTO(g)), nil
}

func (a *API) ConnectBreakGlassGrant(ctx context.Context, req gen.ConnectBreakGlassGrantRequestObject) (gen.ConnectBreakGlassGrantResponseObject, error) {
	wake := req.Params.Wake == nil || *req.Params.Wake
	out, err := a.BreakGlass.Connect(attachClientVersion(ctx), req.Grant, wake)
	if err != nil {
		return nil, err
	}
	return gen.ConnectBreakGlassGrant200JSONResponse{
		EnvironmentUrl: out.EnvironmentURL, PairingUrl: out.PairingURL, PairingCredential: out.Credential, ExpiresAt: out.ExpiresAt,
	}, nil
}

func (a *API) CreateInstanceShare(ctx context.Context, req gen.CreateInstanceShareRequestObject) (gen.CreateInstanceShareResponseObject, error) {
	g, err := requireBody(req.Body, func(b *gen.CreateInstanceShareRequest) (service.BreakGlassGrantView, error) {
		return a.BreakGlass.CreateShare(ctx, req.Instance, domain.ShareRequest{
			GranteeID: b.GranteeId, Note: deref(b.Note), DurationMinutes: deref(b.DurationMinutes), IncludeFilesystem: deref(b.IncludeFilesystem),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateInstanceShare201JSONResponse(breakGlassDTO(g)), nil
}
