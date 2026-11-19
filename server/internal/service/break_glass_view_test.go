package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNewBreakGlassGrantViewConvertsNullableColumns(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	row := sqlc.BreakGlassGrant{
		ID: "bkg_1", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_1", RequesterID: "usr_2",
		Reason: "incident", DurationMinutes: 30, ApprovalMode: "owner_approval", Status: "pending", Kind: "break_glass",
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v := newBreakGlassGrantView(row)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Nil(t, v.ApprovalDeadline)
	assert.Nil(t, v.ActivatedAt)
	assert.Nil(t, v.ExpiresAt)
	assert.Nil(t, v.DecidedAt)
	assert.Nil(t, v.RevokedAt)
	assert.Empty(t, v.DecidedBy)
	assert.Empty(t, v.RevokedBy)

	expires := created.Add(30 * time.Minute)
	row.ActivatedAt = pgtype.Timestamptz{Time: created, Valid: true}
	row.ExpiresAt = pgtype.Timestamptz{Time: expires, Valid: true}
	row.DecidedAt = pgtype.Timestamptz{Time: created, Valid: true}
	row.DecidedBy = pgtype.Text{String: "usr_1", Valid: true}
	row.RevokedAt = pgtype.Timestamptz{Time: expires, Valid: true}
	row.RevokedBy = pgtype.Text{String: "usr_3", Valid: true}
	v = newBreakGlassGrantView(row)
	assert.Equal(t, "usr_1", v.DecidedBy)
	assert.Equal(t, "usr_3", v.RevokedBy)
	if assert.NotNil(t, v.ExpiresAt) {
		assert.Equal(t, expires.UTC(), *v.ExpiresAt)
		assert.Equal(t, time.UTC, v.ExpiresAt.Location())
	}
	assert.NotNil(t, v.ActivatedAt)
	assert.NotNil(t, v.DecidedAt)
	assert.NotNil(t, v.RevokedAt)
}
