package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func customImageViewTS(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

var customImageViewTime = time.Date(2026, 11, 18, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))

func TestNewCustomImageViewConvertsNullableColumns(t *testing.T) {
	row := sqlc.CustomImage{ID: "cim_1", Key: "k", CreatedAt: customImageViewTS(customImageViewTime), UpdatedAt: customImageViewTS(customImageViewTime)}
	v := newCustomImageView(row, 3, 1)
	assert.Empty(t, v.ProjectID)
	assert.Empty(t, v.CreatedBy)
	assert.Nil(t, v.PublishedRevision)
	assert.Equal(t, int32(3), v.LatestRevision)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Equal(t, customImageViewTime.UTC(), v.UpdatedAt)

	row.ProjectID = pgtype.Text{String: "prj_1", Valid: true}
	row.CreatedBy = pgtype.Text{String: "usr_1", Valid: true}
	row.PublishedRevision = pgtype.Int4{Int32: 2, Valid: true}
	v = newCustomImageView(row, 0, 0)
	assert.Equal(t, "prj_1", v.ProjectID)
	assert.Equal(t, "usr_1", v.CreatedBy)
	if assert.NotNil(t, v.PublishedRevision) {
		assert.Equal(t, int32(2), *v.PublishedRevision)
	}

	p := newProjectImageView(row)
	assert.Equal(t, "prj_1", p.ProjectID)
	assert.Equal(t, int32(2), p.PublishedRevision)
}

func TestNewCustomImageRevisionView(t *testing.T) {
	row := sqlc.CustomImageRevision{CustomImageID: "cim_1", Revision: 1, CreatedAt: customImageViewTS(customImageViewTime)}
	v := newCustomImageRevisionView(row, domain.CustomImageSpec{Version: 1})
	assert.Empty(t, v.ReviewedBy)
	assert.Nil(t, v.ReviewedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	row.ReviewedBy = pgtype.Text{String: "usr_2", Valid: true}
	row.ReviewedAt = customImageViewTS(customImageViewTime)
	v = newCustomImageRevisionView(row, domain.CustomImageSpec{})
	assert.Equal(t, "usr_2", v.ReviewedBy)
	if assert.NotNil(t, v.ReviewedAt) {
		assert.Equal(t, time.UTC, v.ReviewedAt.Location())
	}
}

func TestImageBuildViewParsesJSONColumns(t *testing.T) {
	row := sqlc.CustomImageBuild{
		ID: "cib_1", ScanSummary: []byte(`{"total":2}`), StrippedFiles: []byte(`["/etc/a"]`),
		ScanWaiver:      []byte(`{"by":"usr_1","reason":"ok","at":"2026-11-18T02:00:00Z"}`),
		BuilderTargetID: pgtype.Text{String: "tgt_1", Valid: true}, CreatedAt: customImageViewTS(customImageViewTime),
	}
	v, err := imageBuildView(row)
	assert.NoError(t, err)
	assert.Equal(t, map[string]any{"total": float64(2)}, v.Summary)
	assert.Equal(t, []string{"/etc/a"}, v.Stripped)
	if assert.NotNil(t, v.Waiver) {
		assert.Equal(t, "usr_1", v.Waiver.By)
	}
	assert.Empty(t, v.ProjectID)
	assert.Empty(t, v.VerificationID)
	assert.Empty(t, v.SourceBuildID)
	assert.Nil(t, v.StartedAt)
	assert.Nil(t, v.ScannedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	row.ScanSummary = []byte(`not json`)
	_, err = imageBuildView(row)
	assert.Error(t, err)

	row.ScannedAt = customImageViewTS(customImageViewTime)
	row.VerificationID = pgtype.Text{String: "rvf_1", Valid: true}
	b := newCustomImageBuildView(row)
	assert.Equal(t, "rvf_1", b.VerificationID)
	if assert.NotNil(t, b.ScannedAt) {
		assert.Equal(t, time.UTC, b.ScannedAt.Location())
	}
	assert.Empty(t, b.Summary)
}
