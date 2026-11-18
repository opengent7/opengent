package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNewSnapshotViewConvertsNullableColumns(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	row := sqlc.Snapshot{
		ID: "snp_1", InstanceID: "ins_1", ProjectID: "prj_1", OwnerID: "usr_1", Type: "manual", Status: "creating",
		ObjectKey: "tnt_1/ins_1/snp_1", WrappedKey: []byte("wrapped"),
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v := newSnapshotView(row)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())
	assert.Empty(t, v.RuntimeVersionID)
	assert.Empty(t, v.OperationID)
	assert.Empty(t, v.CreatedBy)
	assert.Nil(t, v.CompletedAt)
	assert.Nil(t, v.ExpiresAt)

	done := created.Add(time.Minute)
	row.RuntimeVersionID = pgtype.Text{String: "rtv_1", Valid: true}
	row.OperationID = pgtype.Text{String: "op_1", Valid: true}
	row.CreatedBy = pgtype.Text{String: "usr_2", Valid: true}
	row.CompletedAt = pgtype.Timestamptz{Time: done, Valid: true}
	v = newSnapshotView(row)
	assert.Equal(t, "rtv_1", v.RuntimeVersionID)
	assert.Equal(t, "op_1", v.OperationID)
	assert.Equal(t, "usr_2", v.CreatedBy)
	if assert.NotNil(t, v.CompletedAt) {
		assert.Equal(t, done.UTC(), *v.CompletedAt)
		assert.Equal(t, time.UTC, v.CompletedAt.Location())
	}
}
