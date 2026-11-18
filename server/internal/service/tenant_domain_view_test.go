package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNewTenantDomainViewConvertsNullableColumns(t *testing.T) {
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	row := sqlc.TenantDomain{
		ID: "tdm_1", TenantID: "tnt_1", Domain: "example.com", VerificationToken: "tok", Status: "pending", CreatedBy: "usr_1",
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true}, UpdatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v := newTenantDomainView(row)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Equal(t, time.UTC, v.UpdatedAt.Location())
	assert.Nil(t, v.VerifiedAt)
	assert.Equal(t, "_opengent-verification.example.com", v.TXTRecordName)
	assert.Equal(t, "opengent-verification=tok", v.TXTRecordValue)

	verified := created.Add(time.Hour)
	row.Status, row.RequireSso, row.AutoJoin = "verified", true, true
	row.VerifiedAt = pgtype.Timestamptz{Time: verified, Valid: true}
	v = newTenantDomainView(row)
	assert.True(t, v.RequireSSO)
	assert.True(t, v.AutoJoin)
	if assert.NotNil(t, v.VerifiedAt) {
		assert.Equal(t, verified.UTC(), *v.VerifiedAt)
		assert.Equal(t, time.UTC, v.VerifiedAt.Location())
	}
}
