package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// MeUser 是当前用户的个人资料。不包含密码哈希与登录失败计数等内部字段。Locale、Timezone、LastTenantID 为空表示未设置；
// Preferences 为 nil 表示偏好无法解析（与响应中省略该字段一致）；PreferencesUpdatedAt 为 UTC。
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
