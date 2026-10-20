package handler

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.UTC()
	return &v
}

func textPtr(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	return &t.String
}

func breakGlassDTO(g sqlc.BreakGlassGrant) gen.BreakGlassGrant {
	return gen.BreakGlassGrant{
		Id: g.ID, Kind: gen.BreakGlassGrantKind(g.Kind), InstanceId: g.InstanceID, ProjectId: g.ProjectID, OwnerId: g.OwnerID, RequesterId: g.RequesterID,
		Reason: g.Reason, DurationMinutes: int(g.DurationMinutes), IncludeFilesystem: g.IncludeFilesystem,
		ApprovalMode: gen.BreakGlassGrantApprovalMode(g.ApprovalMode), Status: gen.BreakGlassGrantStatus(g.Status),
		ApprovalDeadline: timePtr(g.ApprovalDeadline), ActivatedAt: timePtr(g.ActivatedAt), ExpiresAt: timePtr(g.ExpiresAt),
		DecidedAt: timePtr(g.DecidedAt), DecidedBy: textPtr(g.DecidedBy), RevokedAt: timePtr(g.RevokedAt),
		RevokedBy: textPtr(g.RevokedBy), CreatedAt: g.CreatedAt.Time.UTC(),
	}
}

// CreateBreakGlassGrant 申请受控访问。
func (a *API) CreateBreakGlassGrant(ctx context.Context, req gen.CreateBreakGlassGrantRequestObject) (gen.CreateBreakGlassGrantResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	g, err := a.BreakGlass.Create(ctx, req.Instance, domain.BreakGlassRequest{
		Reason: req.Body.Reason, DurationMinutes: deref(req.Body.DurationMinutes), IncludeFilesystem: deref(req.Body.IncludeFilesystem),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateBreakGlassGrant201JSONResponse(breakGlassDTO(g)), nil
}

// ListBreakGlassGrants 返回调用者能看到的受控访问授权。
func (a *API) ListBreakGlassGrants(ctx context.Context, req gen.ListBreakGlassGrantsRequestObject) (gen.ListBreakGlassGrantsResponseObject, error) {
	page, err := a.BreakGlass.List(ctx, service.BreakGlassFilter{
		InstanceID: deref(req.Params.InstanceId), Status: string(deref(req.Params.Status)), Kind: string(deref(req.Params.Kind)),
	}, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	items := make([]gen.BreakGlassGrant, 0, len(page.Items))
	for _, g := range page.Items {
		items = append(items, breakGlassDTO(g))
	}
	out := gen.ListBreakGlassGrants200JSONResponse{Items: items}
	if page.NextPageToken != "" {
		out.NextPageToken = &page.NextPageToken
	}
	return out, nil
}

// GetBreakGlassGrant 返回一个受控访问授权。
func (a *API) GetBreakGlassGrant(ctx context.Context, req gen.GetBreakGlassGrantRequestObject) (gen.GetBreakGlassGrantResponseObject, error) {
	g, err := a.BreakGlass.Get(ctx, req.Grant)
	if err != nil {
		return nil, err
	}
	return gen.GetBreakGlassGrant200JSONResponse(breakGlassDTO(g)), nil
}

// ApproveBreakGlassGrant 批准受控访问。
func (a *API) ApproveBreakGlassGrant(ctx context.Context, req gen.ApproveBreakGlassGrantRequestObject) (gen.ApproveBreakGlassGrantResponseObject, error) {
	g, err := a.BreakGlass.Approve(ctx, req.Grant)
	if err != nil {
		return nil, err
	}
	return gen.ApproveBreakGlassGrant200JSONResponse(breakGlassDTO(g)), nil
}

// DenyBreakGlassGrant 拒绝受控访问。
func (a *API) DenyBreakGlassGrant(ctx context.Context, req gen.DenyBreakGlassGrantRequestObject) (gen.DenyBreakGlassGrantResponseObject, error) {
	g, err := a.BreakGlass.Deny(ctx, req.Grant)
	if err != nil {
		return nil, err
	}
	return gen.DenyBreakGlassGrant200JSONResponse(breakGlassDTO(g)), nil
}

// RevokeBreakGlassGrant 吊销受控访问。
func (a *API) RevokeBreakGlassGrant(ctx context.Context, req gen.RevokeBreakGlassGrantRequestObject) (gen.RevokeBreakGlassGrantResponseObject, error) {
	g, err := a.BreakGlass.Revoke(ctx, req.Grant)
	if err != nil {
		return nil, err
	}
	return gen.RevokeBreakGlassGrant200JSONResponse(breakGlassDTO(g)), nil
}

// ConnectBreakGlassGrant 以受控访问连接实例（只读配对凭据）。
func (a *API) ConnectBreakGlassGrant(ctx context.Context, req gen.ConnectBreakGlassGrantRequestObject) (gen.ConnectBreakGlassGrantResponseObject, error) {
	out, err := a.BreakGlass.Connect(ctx, req.Grant)
	if err != nil {
		return nil, err
	}
	return gen.ConnectBreakGlassGrant200JSONResponse{
		EnvironmentUrl: out.EnvironmentURL, PairingUrl: out.PairingURL, PairingCredential: out.Credential, ExpiresAt: out.ExpiresAt,
	}, nil
}

// CreateInstanceShare 由实例所有者只读分享实例（M6 S1）。
func (a *API) CreateInstanceShare(ctx context.Context, req gen.CreateInstanceShareRequestObject) (gen.CreateInstanceShareResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	g, err := a.BreakGlass.CreateShare(ctx, req.Instance, domain.ShareRequest{
		GranteeID: b.GranteeId, Note: deref(b.Note), DurationMinutes: deref(b.DurationMinutes), IncludeFilesystem: deref(b.IncludeFilesystem),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateInstanceShare201JSONResponse(breakGlassDTO(g)), nil
}
