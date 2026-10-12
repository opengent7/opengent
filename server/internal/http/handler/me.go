package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// GetMe 返回当前用户与所属租户。
func (a *API) GetMe(ctx context.Context, _ gen.GetMeRequestObject) (gen.GetMeResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	me, err := a.Me.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return gen.GetMe200JSONResponse(meDTO(me)), nil
}

// UpdateMe 修改当前用户的个人资料与偏好。
func (a *API) UpdateMe(ctx context.Context, req gen.UpdateMeRequestObject) (gen.UpdateMeResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errInvalidBody
	}
	in := service.MeUpdate{Name: req.Body.Name, Timezone: req.Body.Timezone}
	if req.Body.Locale != nil {
		l := string(*req.Body.Locale)
		in.Locale = &l
	}
	if p := req.Body.Preferences; p != nil {
		in.Preferences = &domain.Preferences{Theme: string(deref(p.Theme)), ColorTheme: string(deref(p.ColorTheme))}
	}
	me, err := a.Me.Update(ctx, id, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateMe200JSONResponse(meDTO(me)), nil
}

func meDTO(me *service.Me) gen.Me {
	u := me.User
	resp := gen.Me{
		User: gen.User{
			Id: u.ID, Email: u.Email, Name: u.Name,
			IsSuperAdmin: u.IsSuperAdmin, MustChangePassword: u.MustChangePassword,
		},
		Tenants: make([]gen.TenantMembership, 0, len(me.Tenants)),
	}
	if u.Locale.Valid {
		resp.User.Locale = &u.Locale.String
	}
	if u.Timezone.Valid {
		resp.User.Timezone = &u.Timezone.String
	}
	if u.LastTenantID.Valid {
		resp.LastTenantId = &u.LastTenantID.String
	}
	if prefs, err := domain.ParsePreferences(u.Preferences); err == nil { // 无法解析时视为未设置
		dto := gen.UserPreferences{}
		if prefs.Theme != "" {
			th := gen.UserPreferencesTheme(prefs.Theme)
			dto.Theme = &th
		}
		if prefs.ColorTheme != "" {
			ct := gen.UserPreferencesColorTheme(prefs.ColorTheme)
			dto.ColorTheme = &ct
		}
		resp.User.Preferences = &dto
	}
	if u.PreferencesUpdatedAt.Valid {
		at := u.PreferencesUpdatedAt.Time.UTC()
		resp.User.PreferencesUpdatedAt = &at
	}
	for _, t := range me.Tenants {
		resp.Tenants = append(resp.Tenants, gen.TenantMembership{
			Id: t.TenantID, Slug: t.TenantSlug, Name: t.TenantName,
			Role: gen.TenantMembershipRole(t.Role), Status: gen.TenantMembershipStatus(t.TenantStatus),
		})
	}
	return resp
}

// ChangeMyPassword 修改当前用户密码。
func (a *API) ChangeMyPassword(ctx context.Context, req gen.ChangeMyPasswordRequestObject) (gen.ChangeMyPasswordResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errInvalidBody
	}
	if err := a.Auth.ChangePassword(ctx, id, req.Body.CurrentPassword, req.Body.NewPassword); err != nil {
		return nil, err
	}
	return gen.ChangeMyPassword204Response{}, nil
}

// ListMySessions 返回当前用户的登录设备。
func (a *API) ListMySessions(ctx context.Context, _ gen.ListMySessionsRequestObject) (gen.ListMySessionsResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	sessions, err := a.Auth.ListSessions(ctx, id)
	if err != nil {
		return nil, err
	}
	items := make([]gen.Session, 0, len(sessions))
	for _, s := range sessions {
		items = append(items, gen.Session{
			Id: s.ID, Device: s.Device, Ip: s.IP, UserAgent: s.UserAgent,
			CreatedAt: s.CreatedAt, LastUsedAt: s.LastUsedAt, ExpiresAt: s.ExpiresAt, Current: s.Current,
		})
	}
	return gen.ListMySessions200JSONResponse{Items: items}, nil
}

// RevokeMySession 注销当前用户的一个登录设备。
func (a *API) RevokeMySession(ctx context.Context, req gen.RevokeMySessionRequestObject) (gen.RevokeMySessionResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.Auth.RevokeSession(ctx, id, req.Session); err != nil {
		return nil, err
	}
	return gen.RevokeMySession204Response{}, nil
}
