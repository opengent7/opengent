package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var viewTestZone = time.FixedZone("CST", 8*3600)

func TestNewAPITokenViewConvertsNullableColumns(t *testing.T) {
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, viewTestZone)
	row := sqlc.ApiToken{
		ID: "tok_1", UserID: "usr_1", Name: "ci", TokenHash: "hash", Prefix: "ogt_abcd", Last4: "wxyz", Scopes: []string{"read"},
		ExpiresAt: pgtype.Timestamptz{Time: created.Add(24 * time.Hour), Valid: true},
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v := newAPITokenView(row)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Equal(t, time.UTC, v.ExpiresAt.Location())
	assert.Nil(t, v.LastUsedAt)
	assert.Equal(t, []string{"read"}, v.Scopes)

	row.LastUsedAt = pgtype.Timestamptz{Time: created.Add(time.Minute), Valid: true}
	v = newAPITokenView(row)
	if assert.NotNil(t, v.LastUsedAt) {
		assert.Equal(t, created.Add(time.Minute).UTC(), *v.LastUsedAt)
		assert.Equal(t, time.UTC, v.LastUsedAt.Location())
	}
}

func TestNewSAViewConvertsNullableColumns(t *testing.T) {
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, viewTestZone)
	row := sqlc.ListServiceAccountsRow{
		ID: "sa_1", TenantID: "tnt_1", Name: "bot", Role: "project_member", Scopes: []string{"read"}, Status: "active",
		ProjectIds: []string{"prj_1"}, KeyCount: 2,
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true}, UpdatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v := newSAView(row)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.UpdatedAt.Location())
	assert.Empty(t, v.CreatedBy)
	assert.Nil(t, v.LastUsedAt)
	assert.Equal(t, []string{"prj_1"}, v.ProjectIDs)
	assert.Equal(t, int64(2), v.KeyCount)

	row.CreatedBy = pgtype.Text{String: "usr_1", Valid: true}
	row.LastUsedAt = pgtype.Timestamptz{Time: created, Valid: true}
	v = newSAView(row)
	assert.Equal(t, "usr_1", v.CreatedBy)
	if assert.NotNil(t, v.LastUsedAt) {
		assert.Equal(t, time.UTC, v.LastUsedAt.Location())
	}
}

func TestNewMeUserConvertsNullableColumns(t *testing.T) {
	row := sqlc.User{ID: "usr_1", Email: "a@example.com", Name: "A", PasswordHash: pgtype.Text{String: "hash", Valid: true}}
	v := newMeUser(row)
	assert.Empty(t, v.Locale)
	assert.Empty(t, v.Timezone)
	assert.Empty(t, v.LastTenantID)
	assert.Nil(t, v.PreferencesUpdatedAt)
	if assert.NotNil(t, v.Preferences) { // 未设置偏好时为空偏好
		assert.Empty(t, v.Preferences.Theme)
	}

	at := time.Date(2026, 11, 18, 10, 0, 0, 0, viewTestZone)
	row.Locale = pgtype.Text{String: "en-US", Valid: true}
	row.Timezone = pgtype.Text{String: "Asia/Shanghai", Valid: true}
	row.LastTenantID = pgtype.Text{String: "tnt_1", Valid: true}
	row.Preferences = []byte(`{"theme":"dark","color_theme":"blue"}`)
	row.PreferencesUpdatedAt = pgtype.Timestamptz{Time: at, Valid: true}
	v = newMeUser(row)
	assert.Equal(t, "en-US", v.Locale)
	assert.Equal(t, "Asia/Shanghai", v.Timezone)
	assert.Equal(t, "tnt_1", v.LastTenantID)
	if assert.NotNil(t, v.Preferences) {
		assert.Equal(t, "dark", v.Preferences.Theme)
		assert.Equal(t, "blue", v.Preferences.ColorTheme)
	}
	if assert.NotNil(t, v.PreferencesUpdatedAt) {
		assert.Equal(t, at.UTC(), *v.PreferencesUpdatedAt)
		assert.Equal(t, time.UTC, v.PreferencesUpdatedAt.Location())
	}

	row.Preferences = []byte(`not json`)
	assert.Nil(t, newMeUser(row).Preferences)
}
