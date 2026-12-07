package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type MeUser struct {
	ID                   string
	Email                string
	Name                 string
	IsSuperAdmin         bool
	MustChangePassword   bool
	Locale               string
	Timezone             string
	LastTenantID         string
	Preferences          *domain.Preferences
	PreferencesUpdatedAt *time.Time
}

func newMeUser(u sqlc.User) MeUser {
	v := MeUser{
		ID: u.ID, Email: u.Email, Name: u.Name, IsSuperAdmin: u.IsSuperAdmin, MustChangePassword: u.MustChangePassword,
		Locale: u.Locale.String, Timezone: u.Timezone.String, LastTenantID: u.LastTenantID.String,
		PreferencesUpdatedAt: utcTimePtr(u.PreferencesUpdatedAt),
	}
	if p, err := domain.ParsePreferences(u.Preferences); err == nil {
		v.Preferences = &p
	}
	return v
}
