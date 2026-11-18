package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNewEgressRuleViewConvertsNullableColumns(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	row := sqlc.EgressRule{
		ID: "egr_1", TenantID: "tnt_1", Domain: "example.com", Action: "allow", Source: "manual", CreatedBy: "usr_1",
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v := newEgressRuleView(row)
	assert.Empty(t, v.ProjectID)
	assert.Nil(t, v.ExpiresAt)
	assert.NotNil(t, v.Ports)
	assert.Empty(t, v.Ports)
	assert.False(t, v.Private)
	assert.Equal(t, created.UTC(), v.CreatedAt)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	expires := created.Add(time.Hour)
	row.ProjectID = pgtype.Text{String: "prj_1", Valid: true}
	row.ExpiresAt = pgtype.Timestamptz{Time: expires, Valid: true}
	row.Domain, row.Cidr, row.Ports = "", "10.0.0.0/8", []int32{443}
	v = newEgressRuleView(row)
	assert.Equal(t, "prj_1", v.ProjectID)
	assert.True(t, v.Private)
	assert.Equal(t, []int32{443}, v.Ports)
	if assert.NotNil(t, v.ExpiresAt) {
		assert.Equal(t, expires.UTC(), *v.ExpiresAt)
		assert.Equal(t, time.UTC, v.ExpiresAt.Location())
	}
}

func TestNewEgressRuleRequestViewConvertsNullableColumns(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	row := sqlc.EgressRuleRequest{
		ID: "egq_1", TenantID: "tnt_1", ProjectID: "prj_1", RequestedBy: "usr_1", Domain: "example.com",
		Reason: "need it", Status: "pending", CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}
	v := newEgressRuleRequestView(row)
	assert.Empty(t, v.DecidedBy)
	assert.Empty(t, v.RuleID)
	assert.Nil(t, v.DecidedAt)
	assert.Nil(t, v.ExpiresAt)
	assert.NotNil(t, v.Ports)
	assert.Equal(t, time.UTC, v.CreatedAt.Location())

	decided := created.Add(time.Minute)
	row.Status = "approved"
	row.DecidedBy = pgtype.Text{String: "usr_2", Valid: true}
	row.DecidedAt = pgtype.Timestamptz{Time: decided, Valid: true}
	row.RuleID = pgtype.Text{String: "egr_1", Valid: true}
	v = newEgressRuleRequestView(row)
	assert.Equal(t, "usr_2", v.DecidedBy)
	assert.Equal(t, "egr_1", v.RuleID)
	if assert.NotNil(t, v.DecidedAt) {
		assert.Equal(t, decided.UTC(), *v.DecidedAt)
		assert.Equal(t, time.UTC, v.DecidedAt.Location())
	}
}

func TestNewEgressBlockViewsUseUTC(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	seen := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	v := newEgressBlockViews([]sqlc.EgressBlock{{
		ID: "egb_1", InstanceID: "ins_1", ProjectID: "prj_1", OwnerID: "usr_1", Host: "example.com", Port: 443, Count: 3,
		FirstSeenAt: pgtype.Timestamptz{Time: seen, Valid: true}, LastSeenAt: pgtype.Timestamptz{Time: seen.Add(time.Minute), Valid: true},
	}})
	if assert.Len(t, v, 1) {
		assert.Equal(t, seen.UTC(), v[0].FirstSeenAt)
		assert.Equal(t, time.UTC, v[0].LastSeenAt.Location())
		assert.Equal(t, int32(3), v[0].Count)
	}
}
