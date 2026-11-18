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

func TestNewAuditLogViewConvertsColumns(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	row := sqlc.AuditLog{
		ID: "aud_1", ActorType: "user", ActorID: "usr_1", Ip: "10.0.0.1", Action: "createProject",
		ParamsDigest: []byte(`{"name":"p","count":2}`), Result: "success",
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v := newAuditLogView(row)
	assert.Empty(t, v.TenantID)
	assert.Equal(t, "10.0.0.1", v.IP)
	assert.Equal(t, map[string]any{"name": "p", "count": float64(2)}, v.Params)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	row.TenantID = pgtype.Text{String: "tnt_1", Valid: true}
	row.ParamsDigest = []byte(`{broken`)
	v = newAuditLogView(row)
	assert.Equal(t, "tnt_1", v.TenantID)
	assert.Equal(t, map[string]any{}, v.Params)
}

func TestNewNotificationViewConvertsColumns(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	row := sqlc.Notification{
		ID: "ntf_1", UserID: "usr_1", Type: "egress.request_created", Title: "t", Body: "b",
		Data: []byte(`{"request_id":"egq_1"}`), CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v, err := newNotificationView(row)
	require.NoError(t, err)
	assert.Empty(t, v.TenantID)
	assert.Nil(t, v.ReadAt)
	assert.Equal(t, map[string]any{"request_id": "egq_1"}, v.Data)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	read := created.Add(time.Minute)
	row.TenantID = pgtype.Text{String: "tnt_1", Valid: true}
	row.ReadAt = pgtype.Timestamptz{Time: read, Valid: true}
	v, err = newNotificationView(row)
	require.NoError(t, err)
	assert.Equal(t, "tnt_1", v.TenantID)
	if assert.NotNil(t, v.ReadAt) {
		assert.Equal(t, read.UTC(), *v.ReadAt)
		assert.Equal(t, time.UTC, v.ReadAt.Location())
	}

	row.Data = []byte(`{broken`)
	_, err = newNotificationView(row)
	assert.Error(t, err)
}

func TestNewLifecyclePolicyViewConvertsColumns(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	updated := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	idle := int64(30)
	st := domain.LifecycleSettings{IdleTimeoutMinutes: &idle}
	v := newLifecyclePolicyView(sqlc.LifecyclePolicy{
		ID: "lcp_1", TenantID: "tnt_1", Level: "project", ScopeID: "prj_1", Bounded: true, UpdatedBy: "usr_1",
		UpdatedAt: pgtype.Timestamptz{Time: updated, Valid: true},
	}, st)
	assert.Equal(t, "lcp_1", v.ID)
	assert.Equal(t, "project", v.Level)
	assert.True(t, v.Bounded)
	assert.Equal(t, updated.UTC(), v.UpdatedAt)
	assert.Equal(t, time.UTC, v.UpdatedAt.Location())
	assert.Equal(t, st, v.Settings)
}
