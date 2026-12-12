package service

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type MeService struct {
	store               Store
	audit               *audit.Recorder
	portPreviewsEnabled bool
}

func NewMeService(s Store, rec *audit.Recorder) *MeService { return &MeService{store: s, audit: rec} }

func (s *MeService) SetPortPreviewsEnabled(enabled bool) *MeService {
	s.portPreviewsEnabled = enabled
	return s
}

type TenantMembership struct {
	TenantID        string
	TenantSlug      string
	TenantName      string
	TenantStatus    string
	Role            string
	ManagesProjects bool
}

type Me struct {
	User                MeUser
	Tenants             []TenantMembership
	PortPreviewsEnabled bool
}

func (s *MeService) Get(ctx context.Context, id auth.Identity) (*Me, error) {
	me := Me{PortPreviewsEnabled: s.portPreviewsEnabled}
	err := s.store.WithScope(ctx, store.Scope{UserID: id.UserID}, func(q *sqlc.Queries) error {
		u, err := q.GetUser(ctx, id.UserID)
		if err != nil {
			return err
		}
		me.User = newMeUser(u)
		rows, err := q.ListMembershipsForUser(ctx, id.UserID)
		if err != nil {
			return err
		}
		me.Tenants = make([]TenantMembership, 0, len(rows))
		for _, r := range rows {
			if r.Status != "active" {
				continue
			}
			me.Tenants = append(me.Tenants, TenantMembership{
				TenantID: r.TenantID, TenantSlug: r.TenantSlug, TenantName: r.TenantName,
				TenantStatus: r.TenantStatus, Role: r.Role,
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load me %s: %w", id.UserID, err)
	}
	// project_members 的 RLS 只按租户放行，因此逐个租户在其作用域内查询；成员所属租户通常很少。
	for i := range me.Tenants {
		m := &me.Tenants[i]
		err := s.store.WithScope(ctx, store.Scope{TenantID: m.TenantID, UserID: id.UserID}, func(q *sqlc.Queries) error {
			manages, err := q.UserManagesProjects(ctx, sqlc.UserManagesProjectsParams{TenantID: m.TenantID, UserID: id.UserID})
			m.ManagesProjects = manages
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("load managed projects of %s in %s: %w", id.UserID, m.TenantID, err)
		}
	}
	return &me, nil
}

type MeUpdate struct {
	Name        *string
	Locale      *string
	Timezone    *string
	Preferences *domain.Preferences
}

func (s *MeService) Update(ctx context.Context, id auth.Identity, in MeUpdate) (*Me, error) {
	arg := sqlc.UpdateUserProfileParams{ID: id.UserID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return nil, invalidArgument("name", err)
		}
		arg.SetName, arg.Name, changed["name"] = true, name, name
	}
	if in.Locale != nil {
		if *in.Locale != "" {
			if err := domain.ValidateLocale(*in.Locale); err != nil {
				return nil, invalidArgument("locale", err)
			}
			arg.Locale = text(*in.Locale)
		}
		arg.SetLocale, changed["locale"] = true, *in.Locale
	}
	if in.Timezone != nil {
		if *in.Timezone != "" {
			if err := domain.ValidateTimezone(*in.Timezone); err != nil {
				return nil, invalidArgument("timezone", err)
			}
			arg.Timezone = text(*in.Timezone)
		}
		arg.SetTimezone, changed["timezone"] = true, *in.Timezone
	}
	if in.Preferences != nil {
		if err := in.Preferences.Validate(); err != nil {
			return nil, invalidArgument("preferences", err)
		}
	}
	err := s.store.WithScope(ctx, store.Scope{UserID: id.UserID}, func(q *sqlc.Queries) error {
		if in.Preferences != nil {
			u, err := q.GetUser(ctx, id.UserID)
			if err != nil {
				return err
			}
			cur, err := domain.ParsePreferences(u.Preferences)
			if err != nil {
				return err
			}
			merged := cur.Overlay(*in.Preferences)
			arg.SetPreferences, arg.Preferences = true, merged.JSON()
			changed["preferences"] = map[string]any{"theme": merged.Theme, "color_theme": merged.ColorTheme}
		}
		if _, err := q.UpdateUserProfile(ctx, arg); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "updateMe", ResourceType: "user", ResourceID: id.UserID, Params: changed})
	})
	if err != nil {
		return nil, fmt.Errorf("update me %s: %w", id.UserID, err)
	}
	return s.Get(ctx, id)
}
