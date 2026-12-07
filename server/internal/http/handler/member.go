package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListTenantMembers(ctx context.Context, req gen.ListTenantMembersRequestObject) (gen.ListTenantMembersResponseObject, error) {
	userIDs := deref(req.Params.UserId)
	if len(userIDs) > 200 {
		return nil, errs.New(errs.CodeInvalidArgument, "at most 200 user_id values are allowed").WithDetails(map[string]any{"field": "user_id"})
	}
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Members.List(ctx, deref(req.Params.Q), userIDs, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListTenantMembers200JSONResponse{Items: mapSlice(page.Items, tenantMemberDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) InviteTenantMember(ctx context.Context, req gen.InviteTenantMemberRequestObject) (gen.InviteTenantMemberResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.InviteMemberRequest) (*service.InviteResult, error) {
		return a.Members.Invite(ctx, service.InviteInput{Email: b.Email, Role: string(b.Role), ProjectIDs: deref(b.ProjectIds)})
	})
	if err != nil {
		return nil, err
	}
	if res.Joined {
		return gen.InviteTenantMember201JSONResponse{Status: gen.Joined, UserId: &res.UserID, EmailSent: res.EmailSent}, nil
	}
	return gen.InviteTenantMember201JSONResponse{Status: gen.Invited, Invitation: ptr(invitationDTO(*res.Invitation)), EmailSent: res.EmailSent}, nil
}

func (a *API) UpdateTenantMember(ctx context.Context, req gen.UpdateTenantMemberRequestObject) (gen.UpdateTenantMemberResponseObject, error) {
	m, err := requireBody(req.Body, func(b *gen.UpdateMemberRequest) (*service.TenantMember, error) {
		return a.Members.Update(ctx, req.User, service.MemberUpdate{Role: strPtr(b.Role), Status: strPtr(b.Status)})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenantMember200JSONResponse(tenantMemberDTO(*m)), nil
}

func (a *API) DisableTenantMember(ctx context.Context, req gen.DisableTenantMemberRequestObject) (gen.DisableTenantMemberResponseObject, error) {
	if _, err := a.Members.Update(service.WithDisableAction(ctx), req.User, service.MemberUpdate{Status: ptr("disabled")}); err != nil {
		return nil, err
	}
	return gen.DisableTenantMember204Response{}, nil
}

func (a *API) ListInvitations(ctx context.Context, _ gen.ListInvitationsRequestObject) (gen.ListInvitationsResponseObject, error) {
	invs, err := a.Members.ListInvitations(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListInvitations200JSONResponse{Items: mapSlice(invs, invitationDTO)}, nil
}

func (a *API) RevokeInvitation(ctx context.Context, req gen.RevokeInvitationRequestObject) (gen.RevokeInvitationResponseObject, error) {
	if err := a.Members.RevokeInvitation(ctx, req.Invitation); err != nil {
		return nil, err
	}
	return gen.RevokeInvitation204Response{}, nil
}

func (a *API) PreviewInvitation(ctx context.Context, req gen.PreviewInvitationRequestObject) (gen.PreviewInvitationResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.PreviewInvitationJSONRequestBody) (*service.InvitationPreview, error) {
		return a.Members.Preview(ctx, b.Token)
	})
	if err != nil {
		return nil, err
	}
	return gen.PreviewInvitation200JSONResponse{
		TenantName: p.TenantName, TenantSlug: p.TenantSlug, Email: p.Email,
		Role: gen.InvitationPreviewRole(p.Role), ExpiresAt: p.ExpiresAt,
	}, nil
}

func (a *API) AcceptInvitation(ctx context.Context, req gen.AcceptInvitationRequestObject) (gen.AcceptInvitationResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.AcceptInvitationRequest) (*service.AcceptResult, error) {
		return a.Members.Accept(ctx, service.AcceptInput{Token: b.Token, Name: b.Name, Password: b.Password})
	})
	if err != nil {
		return nil, err
	}
	return gen.AcceptInvitation201JSONResponse{
		UserId: res.UserID, TenantId: res.TenantID, TenantSlug: res.TenantSlug, AccountCreated: res.AccountCreated,
	}, nil
}

func tenantMemberDTO(m service.TenantMember) gen.TenantMember {
	return gen.TenantMember{
		UserId: m.UserID, Email: m.Email, Name: m.Name, Role: gen.TenantMemberRole(m.Role),
		Status: gen.TenantMemberStatus(m.Status), JoinedAt: m.JoinedAt, LastLoginAt: m.LastLoginAt,
	}
}

func invitationDTO(inv service.InvitationView) gen.Invitation {
	return gen.Invitation{
		Id: inv.ID, Email: inv.Email, Role: gen.InvitationRole(inv.Role), ProjectIds: inv.ProjectIDs,
		ExpiresAt: inv.ExpiresAt, CreatedAt: inv.CreatedAt,
	}
}
