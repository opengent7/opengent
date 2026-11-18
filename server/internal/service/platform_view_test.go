package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var platformViewZone = time.FixedZone("CST", 8*3600)

func tsAt(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func TestNewPlatformUserParsesMemberships(t *testing.T) {
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, platformViewZone)
	row := sqlc.ListPlatformUsersRow{
		ID: "usr_1", Email: "a@example.com", Name: "A", Status: "active", CreatedAt: tsAt(created),
		Tenants: []byte(`[{"id":"tnt_1","slug":"acme","role":"tenant_admin"}]`),
	}
	u, err := newPlatformUser(row)
	require.NoError(t, err)
	assert.Equal(t, created.UTC(), u.CreatedAt)
	assert.Equal(t, time.UTC, u.CreatedAt.Location())
	assert.Nil(t, u.LastLoginAt)
	assert.Equal(t, []PlatformUserTenant{{ID: "tnt_1", Slug: "acme", Role: "tenant_admin"}}, u.Memberships)

	row.LastLoginAt = tsAt(created.Add(time.Hour))
	u, err = newPlatformUser(row)
	require.NoError(t, err)
	if assert.NotNil(t, u.LastLoginAt) {
		assert.Equal(t, time.UTC, u.LastLoginAt.Location())
	}

	row.Tenants = []byte(`{`)
	_, err = newPlatformUser(row)
	assert.Error(t, err)
}

func TestNewPlatformImageBuildViewConvertsNullableColumns(t *testing.T) {
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, platformViewZone)
	row := sqlc.ListPlatformImageBuildsRow{ID: "cib_1", TenantID: "tnt_1", CreatedAt: tsAt(created), UpdatedAt: tsAt(created)}
	v := newPlatformImageBuildView(row)
	assert.Empty(t, v.ProjectID)
	assert.Empty(t, v.BuilderTargetID)
	assert.Empty(t, v.BuilderNodeID)
	assert.Nil(t, v.StartedAt)
	assert.Nil(t, v.FinishedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	row.ProjectID = pgtype.Text{String: "prj_1", Valid: true}
	row.BuilderTargetID = pgtype.Text{String: "tgt_1", Valid: true}
	row.BuilderNodeID = pgtype.Text{String: "nod_1", Valid: true}
	row.StartedAt = tsAt(created.Add(time.Minute))
	v = newPlatformImageBuildView(row)
	assert.Equal(t, "prj_1", v.ProjectID)
	assert.Equal(t, "tgt_1", v.BuilderTargetID)
	assert.Equal(t, "nod_1", v.BuilderNodeID)
	if assert.NotNil(t, v.StartedAt) {
		assert.Equal(t, created.Add(time.Minute).UTC(), *v.StartedAt)
		assert.Equal(t, time.UTC, v.StartedAt.Location())
	}
}

func TestNewRelayCertRenewalViewConvertsNullableColumns(t *testing.T) {
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, platformViewZone)
	row := sqlc.RelayCertRenewal{ID: "rcr_1", RelayName: "r1", Status: "pending", LastRequestedAt: tsAt(created), CreatedAt: tsAt(created), UpdatedAt: tsAt(created)}
	v := newRelayCertRenewalView(row)
	assert.Empty(t, v.DecidedBy)
	assert.Nil(t, v.DecidedAt)
	assert.Nil(t, v.CurrentNotAfter)
	assert.Nil(t, v.IssuedNotAfter)
	assert.Equal(t, time.UTC, v.LastRequestedAt.Location())

	row.DecidedBy = pgtype.Text{String: "usr_1", Valid: true}
	row.DecidedAt = tsAt(created.Add(time.Hour))
	v = newRelayCertRenewalView(row)
	assert.Equal(t, "usr_1", v.DecidedBy)
	if assert.NotNil(t, v.DecidedAt) {
		assert.Equal(t, time.UTC, v.DecidedAt.Location())
	}
}

func TestNewDesktopReleaseViewParsesFiles(t *testing.T) {
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, platformViewZone)
	row := sqlc.DesktopRelease{
		ID: "dsk_1", Version: "1.2.3", Files: []byte(`[{"name":"a.dmg","size":10,"sha512":"x"}]`),
		CreatedAt: tsAt(created), UpdatedAt: tsAt(created),
	}
	v, err := newDesktopReleaseView(row)
	require.NoError(t, err)
	assert.Equal(t, []domain.DesktopReleaseFile{{Name: "a.dmg", Size: 10, SHA512: "x"}}, v.Files)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	row.Files = []byte(`{`)
	_, err = newDesktopReleaseView(row)
	assert.Error(t, err)
}

func TestNewPoolGrantKeepsOnlyTheGrantedSide(t *testing.T) {
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, platformViewZone)
	row := sqlc.ListPoolGrantsRow{
		ID: "pgr_1", TargetID: "tgt_1", TargetName: "pool", TenantID: pgtype.Text{String: "tnt_1", Valid: true},
		TenantName: "Acme", PlanName: "", CreatedAt: tsAt(created),
	}
	g := newPoolGrant(row)
	assert.Equal(t, "tnt_1", g.TenantID)
	assert.Equal(t, "Acme", g.TenantName)
	assert.Empty(t, g.PlanID)
	assert.Equal(t, time.UTC, g.CreatedAt.Location())

	row.TenantID, row.TenantName = pgtype.Text{}, "ignored"
	row.PlanID, row.PlanName = pgtype.Text{String: "pln_1", Valid: true}, "Pro"
	g = newPoolGrant(row)
	assert.Empty(t, g.TenantID)
	assert.Empty(t, g.TenantName)
	assert.Equal(t, "pln_1", g.PlanID)
	assert.Equal(t, "Pro", g.PlanName)
}
