package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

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

func (a *API) UpdateMe(ctx context.Context, req gen.UpdateMeRequestObject) (gen.UpdateMeResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	me, err := requireBody(req.Body, func(b *gen.UpdateMeRequest) (*service.Me, error) {
		in := service.MeUpdate{Name: b.Name, Timezone: b.Timezone, Locale: strPtr(b.Locale)}
		if p := b.Preferences; p != nil {
			in.Preferences = &domain.Preferences{Theme: enumStr(p.Theme), ColorTheme: enumStr(p.ColorTheme)}
		}
		return a.Me.Update(ctx, id, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateMe200JSONResponse(meDTO(me)), nil
}

func meDTO(me *service.Me) gen.Me {
	u := me.User
	portPreviewsEnabled := me.PortPreviewsEnabled
	resp := gen.Me{
		User: gen.User{
			Id: u.ID, Email: u.Email, Name: u.Name,
			IsSuperAdmin: u.IsSuperAdmin, MustChangePassword: u.MustChangePassword,
			Locale: optStr(u.Locale), Timezone: optStr(u.Timezone), PreferencesUpdatedAt: u.PreferencesUpdatedAt,
		},
		LastTenantId:        optStr(u.LastTenantID),
		PortPreviewsEnabled: &portPreviewsEnabled,
		Tenants: mapSlice(me.Tenants, func(t service.TenantMembership) gen.TenantMembership {
			return gen.TenantMembership{
				Id: t.TenantID, Slug: t.TenantSlug, Name: t.TenantName,
				Role: gen.TenantMembershipRole(t.Role), Status: gen.TenantMembershipStatus(t.TenantStatus),
				ManagesProjects: &t.ManagesProjects,
			}
		}),
	}
	if prefs := u.Preferences; prefs != nil {
		resp.User.Preferences = &gen.UserPreferences{
			Theme: optEnum[gen.UserPreferencesTheme](prefs.Theme), ColorTheme: optEnum[gen.UserPreferencesColorTheme](prefs.ColorTheme),
		}
	}
	return resp
}

func (a *API) ChangeMyPassword(ctx context.Context, req gen.ChangeMyPasswordRequestObject) (gen.ChangeMyPasswordResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireBodyErr(req.Body, func(b *gen.ChangePasswordRequest) error {
		return a.Auth.ChangePassword(ctx, id, b.CurrentPassword, b.NewPassword)
	}); err != nil {
		return nil, err
	}
	return gen.ChangeMyPassword204Response{}, nil
}

func (a *API) ListMySessions(ctx context.Context, _ gen.ListMySessionsRequestObject) (gen.ListMySessionsResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	sessions, err := a.Auth.ListSessions(ctx, id)
	if err != nil {
		return nil, err
	}
	return gen.ListMySessions200JSONResponse{
		Items: mapSlice(sessions, func(s service.Session) gen.Session {
			return gen.Session{
				Id: s.ID, Device: s.Device, Ip: s.IP, UserAgent: s.UserAgent,
				CreatedAt: s.CreatedAt, LastUsedAt: s.LastUsedAt, ExpiresAt: s.ExpiresAt, Current: s.Current,
			}
		}),
	}, nil
}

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

func apiTokenDTO(t service.APITokenView) gen.ApiToken {
	return gen.ApiToken{
		Id: t.ID, Name: t.Name, Prefix: t.Prefix, Last4: t.Last4, Scopes: typed[gen.ApiTokenScopes](t.Scopes),
		ExpiresAt: t.ExpiresAt, CreatedAt: t.CreatedAt, LastUsedAt: t.LastUsedAt,
	}
}

func (a *API) ListMyAPITokens(ctx context.Context, _ gen.ListMyAPITokensRequestObject) (gen.ListMyAPITokensResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	tokens, err := a.Auth.ListAPITokens(ctx, id)
	if err != nil {
		return nil, err
	}
	return gen.ListMyAPITokens200JSONResponse{Items: mapSlice(tokens, apiTokenDTO)}, nil
}

func (a *API) CreateMyAPIToken(ctx context.Context, req gen.CreateMyAPITokenRequestObject) (gen.CreateMyAPITokenResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	rec, token, err := a.Auth.CreateAPIToken(ctx, id, service.CreateAPITokenInput{
		Name: req.Body.Name, Scopes: strs(req.Body.Scopes), ExpiresInDays: req.Body.ExpiresInDays,
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateMyAPIToken201JSONResponse(createdAPIToken(rec, token)), nil
}

func createdAPIToken(rec service.APITokenView, token string) gen.CreatedApiToken {
	return gen.CreatedApiToken{
		Id: rec.ID, Name: rec.Name, Prefix: rec.Prefix, Last4: rec.Last4, Scopes: typed[gen.CreatedApiTokenScopes](rec.Scopes),
		ExpiresAt: rec.ExpiresAt, CreatedAt: rec.CreatedAt, LastUsedAt: rec.LastUsedAt, Token: token,
	}
}

func (a *API) RevokeMyAPIToken(ctx context.Context, req gen.RevokeMyAPITokenRequestObject) (gen.RevokeMyAPITokenResponseObject, error) {
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.Auth.RevokeAPIToken(ctx, id, req.Token); err != nil {
		return nil, err
	}
	return gen.RevokeMyAPIToken204Response{}, nil
}
