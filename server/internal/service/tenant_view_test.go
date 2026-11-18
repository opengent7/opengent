package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNewTenantViewConvertsNullableColumns(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	plan := sqlc.Plan{ID: "pln_1", DefaultQuotas: []byte(`{"instances":5}`)}
	row := sqlc.Tenant{
		ID: "tnt_1", Slug: "acme", Name: "Acme", Status: "active", PlanID: "pln_1", DefaultLocale: "zh-CN", DefaultTimezone: "Asia/Shanghai",
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v, err := newTenantView(row, plan)
	require.NoError(t, err)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Nil(t, v.DeleteAfter)
	assert.Empty(t, v.DefaultCustomImageID)
	if assert.NotNil(t, v.Quotas.Instances) {
		assert.Equal(t, int64(5), *v.Quotas.Instances)
	}

	deleteAfter := created.Add(30 * 24 * time.Hour)
	row.DeleteAfter = pgtype.Timestamptz{Time: deleteAfter, Valid: true}
	row.DefaultCustomImageID = pgtype.Text{String: "cim_1", Valid: true}
	v, err = newTenantView(row, plan)
	require.NoError(t, err)
	assert.Equal(t, "cim_1", v.DefaultCustomImageID)
	if assert.NotNil(t, v.DeleteAfter) {
		assert.Equal(t, deleteAfter.UTC(), *v.DeleteAfter)
		assert.Equal(t, time.UTC, v.DeleteAfter.Location())
	}

	_, err = newTenantView(row, sqlc.Plan{ID: "pln_bad", DefaultQuotas: []byte(`{`)})
	assert.Error(t, err)
}

func TestNewPlanViewParsesQuotas(t *testing.T) {
	row := sqlc.Plan{
		ID: "pln_1", Key: "pro", Name: "Pro", IsDefault: true, AllowSaasSandbox: true, SelfService: true,
		DefaultQuotas: []byte(`{"instances":10}`), ImageQuotas: []byte(`{"custom_images":3}`),
	}
	v, err := newPlanView(row)
	require.NoError(t, err)
	assert.Nil(t, v.MaxProjects)
	assert.True(t, v.IsDefault)
	assert.True(t, v.AllowSaaSSandbox)
	assert.True(t, v.SelfService)
	assert.False(t, v.AllowRelay)
	if assert.NotNil(t, v.DefaultQuotas.Instances) {
		assert.Equal(t, int64(10), *v.DefaultQuotas.Instances)
	}
	if assert.NotNil(t, v.DefaultQuotas.CustomImages) {
		assert.Equal(t, int64(3), *v.DefaultQuotas.CustomImages)
	}

	row.MaxProjects = pgtype.Int4{Int32: 4, Valid: true}
	v, err = newPlanView(row)
	require.NoError(t, err)
	if assert.NotNil(t, v.MaxProjects) {
		assert.Equal(t, int32(4), *v.MaxProjects)
	}

	row.DefaultQuotas = []byte(`{`)
	_, err = newPlanView(row)
	assert.Error(t, err)
}

func TestNewSignupRequestViewConvertsNullableColumns(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	row := sqlc.SignupRequest{
		ID: "sgn_1", Email: "a@example.com", Name: "A", PasswordHash: "hash", TokenHash: "token", TenantName: "Acme", TenantSlug: "acme",
		Status: "pending_approval", CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v := newSignupRequestView(row)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Nil(t, v.VerifiedAt)
	assert.Nil(t, v.DecidedAt)
	assert.Empty(t, v.DecidedBy)
	assert.Empty(t, v.TenantID)

	decided := created.Add(time.Hour)
	row.VerifiedAt = pgtype.Timestamptz{Time: created.Add(time.Minute), Valid: true}
	row.DecidedAt = pgtype.Timestamptz{Time: decided, Valid: true}
	row.DecidedBy = pgtype.Text{String: "usr_1", Valid: true}
	row.TenantID = pgtype.Text{String: "tnt_1", Valid: true}
	v = newSignupRequestView(row)
	assert.Equal(t, "usr_1", v.DecidedBy)
	assert.Equal(t, "tnt_1", v.TenantID)
	if assert.NotNil(t, v.DecidedAt) {
		assert.Equal(t, decided.UTC(), *v.DecidedAt)
		assert.Equal(t, time.UTC, v.DecidedAt.Location())
	}
	assert.NotNil(t, v.VerifiedAt)
}
