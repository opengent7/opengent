package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// ListTenantMembers 返回租户成员目录。
func (a *API) ListTenantMembers(ctx context.Context, req gen.ListTenantMembersRequestObject) (gen.ListTenantMembersResponseObject, error) {
	userIDs := deref(req.Params.UserId)
	if len(userIDs) > 200 {
		return nil, errs.New(errs.CodeInvalidArgument, "at most 200 user_id values are allowed").WithDetails(map[string]any{"field": "user_id"})
	}
	page, err := a.Members.List(ctx, deref(req.Params.Q), userIDs, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListTenantMembers200JSONResponse{Items: make([]gen.TenantMember, 0, len(page.Items))}
	for _, m := range page.Items {
		resp.Items = append(resp.Items, tenantMemberDTO(m))
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// InviteTenantMember 邀请成员。
func (a *API) InviteTenantMember(ctx context.Context, req gen.InviteTenantMemberRequestObject) (gen.InviteTenantMemberResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	res, err := a.Members.Invite(ctx, service.InviteInput{
		Email: req.Body.Email, Role: string(req.Body.Role), ProjectIDs: deref(req.Body.ProjectIds),
	})
	if err != nil {
		return nil, err
	}
	if res.Joined {
		return gen.InviteTenantMember201JSONResponse{Status: gen.Joined, UserId: &res.UserID, EmailSent: res.EmailSent}, nil
	}
	inv := invitationDTO(*res.Invitation)
	return gen.InviteTenantMember201JSONResponse{
		Status: gen.Invited, Invitation: &inv, EmailSent: res.EmailSent,
	}, nil
}

// UpdateTenantMember 修改成员角色或状态。
func (a *API) UpdateTenantMember(ctx context.Context, req gen.UpdateTenantMemberRequestObject) (gen.UpdateTenantMemberResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	in := service.MemberUpdate{}
	if req.Body.Role != nil {
		r := string(*req.Body.Role)
		in.Role = &r
	}
	if req.Body.Status != nil {
		st := string(*req.Body.Status)
		in.Status = &st
	}
	m, err := a.Members.Update(ctx, req.User, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenantMember200JSONResponse(tenantMemberDTO(*m)), nil
}

// DisableTenantMember 停用成员。
func (a *API) DisableTenantMember(ctx context.Context, req gen.DisableTenantMemberRequestObject) (gen.DisableTenantMemberResponseObject, error) {
	disabled := "disabled"
	if _, err := a.Members.Update(service.WithDisableAction(ctx), req.User, service.MemberUpdate{Status: &disabled}); err != nil {
		return nil, err
	}
	return gen.DisableTenantMember204Response{}, nil
}

// ListInvitations 返回待接受的邀请。
func (a *API) ListInvitations(ctx context.Context, _ gen.ListInvitationsRequestObject) (gen.ListInvitationsResponseObject, error) {
	invs, err := a.Members.ListInvitations(ctx)
	if err != nil {
		return nil, err
	}
	resp := gen.ListInvitations200JSONResponse{Items: make([]gen.Invitation, 0, len(invs))}
	for _, inv := range invs {
		resp.Items = append(resp.Items, invitationDTO(inv))
	}
	return resp, nil
}

// RevokeInvitation 吊销邀请。
func (a *API) RevokeInvitation(ctx context.Context, req gen.RevokeInvitationRequestObject) (gen.RevokeInvitationResponseObject, error) {
	if err := a.Members.RevokeInvitation(ctx, req.Invitation); err != nil {
		return nil, err
	}
	return gen.RevokeInvitation204Response{}, nil
}

// PreviewInvitation 凭令牌查看邀请。
func (a *API) PreviewInvitation(ctx context.Context, req gen.PreviewInvitationRequestObject) (gen.PreviewInvitationResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	p, err := a.Members.Preview(ctx, req.Body.Token)
	if err != nil {
		return nil, err
	}
	return gen.PreviewInvitation200JSONResponse{
		TenantName: p.TenantName, TenantSlug: p.TenantSlug, Email: p.Email,
		Role: gen.InvitationPreviewRole(p.Role), ExpiresAt: p.ExpiresAt,
	}, nil
}

// AcceptInvitation 接受邀请。
func (a *API) AcceptInvitation(ctx context.Context, req gen.AcceptInvitationRequestObject) (gen.AcceptInvitationResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	res, err := a.Members.Accept(ctx, service.AcceptInput{Token: req.Body.Token, Name: req.Body.Name, Password: req.Body.Password})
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
