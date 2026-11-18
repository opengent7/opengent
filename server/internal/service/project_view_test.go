package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNewProjectViewConvertsNullableColumns(t *testing.T) {
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	row := sqlc.Project{
		ID: "prj_1", TenantID: "tnt_1", Name: "Demo", Slug: "demo", Description: "d", Status: "active",
		MemberImageChoice: true, ModelKeyIssuers: "inherit",
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v := newProjectView(row)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Empty(t, v.DefaultCustomImageID)
	assert.True(t, v.MemberImageChoice)
	assert.False(t, v.StandardImageChoice)
	assert.Equal(t, "inherit", v.ModelKeyIssuers)

	row.DefaultCustomImageID = pgtype.Text{String: "cim_1", Valid: true}
	assert.Equal(t, "cim_1", newProjectView(row).DefaultCustomImageID)
}
