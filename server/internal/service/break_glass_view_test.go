package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestNewBreakGlassGrantViewConvertsNullableColumns(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 11, 18, 10, 0, 0, 0, shanghai)
	row := sqlc.BreakGlassGrant{
		ID: accessTestGrantID, TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_1", RequesterID: "usr_2",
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

func breakGlassGrantTestRow(g sqlc.BreakGlassGrant) pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*string) = g.ID
		*dest[1].(*string) = g.TenantID
		*dest[2].(*string) = g.ProjectID
		*dest[3].(*string) = g.InstanceID
		*dest[4].(*string) = g.OwnerID
		*dest[5].(*string) = g.RequesterID
		*dest[6].(*string) = g.Reason
		*dest[7].(*int32) = g.DurationMinutes
		*dest[8].(*bool) = g.IncludeFilesystem
		*dest[9].(*string) = g.ApprovalMode
		*dest[10].(*string) = g.Status
		*dest[11].(*pgtype.Timestamptz) = g.ApprovalDeadline
		*dest[12].(*pgtype.Timestamptz) = g.ActivatedAt
		*dest[13].(*pgtype.Timestamptz) = g.ExpiresAt
		*dest[14].(*pgtype.Timestamptz) = g.DecidedAt
		*dest[15].(*pgtype.Text) = g.DecidedBy
		*dest[16].(*pgtype.Timestamptz) = g.RevokedAt
		*dest[17].(*pgtype.Text) = g.RevokedBy
		*dest[18].(*bool) = g.SessionsRevoked
		*dest[19].(*pgtype.Timestamptz) = g.CreatedAt
		*dest[20].(*pgtype.Timestamptz) = g.UpdatedAt
		*dest[21].(*string) = g.Kind
		*dest[22].(*pgtype.Timestamptz) = g.LegacyResweepAfter
		*dest[23].(*pgtype.Timestamptz) = g.RevokeNextAttemptAt
		*dest[24].(*int32) = g.RevokeAttempts
		return nil
	}}
}

func projectTestRow(p sqlc.Project) pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*string) = p.ID
		*dest[1].(*string) = p.TenantID
		*dest[2].(*string) = p.Name
		*dest[3].(*string) = p.Slug
		*dest[4].(*string) = p.Description
		*dest[5].(*string) = p.Status
		*dest[6].(*[]byte) = p.QuotaOverrides
		*dest[7].(*[]string) = p.AllowedInstanceClasses
		*dest[8].(*pgtype.Text) = p.CreatedBy
		*dest[9].(*pgtype.Timestamptz) = p.CreatedAt
		*dest[10].(*pgtype.Timestamptz) = p.UpdatedAt
		*dest[11].(*pgtype.Text) = p.DefaultCustomImageID
		*dest[12].(*bool) = p.MemberImageChoice
		*dest[13].(*bool) = p.StandardImageChoice
		*dest[14].(*string) = p.ModelKeyIssuers
		*dest[15].(*[]byte) = p.ModelGatewayDefaults
		return nil
	}}
}

func TestBreakGlassConnectClientVersionAndControlledAccessV2(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	runtimes := map[string]sqlc.RuntimeVersion{
		"rtv_old": {ID: "rtv_old", Version: "v0.1.0", MinClientVersion: "1.0.0", ControlledAccessV2: false, ControlledAccessV2Known: true},
		"rtv_new": {ID: "rtv_new", Version: "v0.2.0", MinClientVersion: "2.0.0", ControlledAccessV2: true},
	}
	grant := sqlc.BreakGlassGrant{
		ID:          accessTestGrantID,
		TenantID:    "tnt_1",
		ProjectID:   "prj_1",
		InstanceID:  "ins_1",
		OwnerID:     "usr_owner",
		RequesterID: "usr_admin",
		Status:      domain.BreakGlassActive,
		Kind:        domain.GrantKindBreakGlass,
		ExpiresAt:   pgtype.Timestamptz{Time: now.Add(30 * time.Minute), Valid: true},
	}
	inst := sqlc.AgentInstance{
		ID:                      "ins_1",
		TenantID:                "tnt_1",
		ProjectID:               "prj_1",
		OwnerID:                 "usr_owner",
		State:                   string(domain.StateRunning),
		RuntimeVersionID:        "rtv_old",
		SandboxRuntimeVersionID: pgtype.Text{String: "rtv_new", Valid: true},
	}
	proj := sqlc.Project{ID: "prj_1", TenantID: "tnt_1", Status: "active"}

	var queriedRT []string
	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetPlatformT3Policy "), strings.Contains(query, "-- name: GetTenantT3Policy "):
				return allowRemotePolicyRow()
			case strings.Contains(query, "-- name: GetBreakGlassGrant "):
				return breakGlassGrantTestRow(grant)
			case strings.Contains(query, "-- name: GetActiveSessionUser "):
				return loginTestRow()
			case strings.Contains(query, "-- name: GetTenant "):
				return funcRow{scan: func(dest ...any) error { *dest[3].(*string) = "active"; return nil }}
			case strings.Contains(query, "-- name: GetMembership "):
				return breakGlassQualificationMembershipRow("tnt_1", "usr_admin", authz.TenantAdmin, "active")
			case strings.Contains(query, "-- name: GetInstanceForShare "):
				return sandboxRenewInstanceRow{inst: inst}
			case strings.Contains(query, "-- name: GetProject "):
				return projectTestRow(proj)
			case strings.Contains(query, "-- name: GetRuntimeVersionByID "):
				rtID := args[0].(string)
				queriedRT = append(queriedRT, rtID)
				rv, ok := runtimes[rtID]
				if !ok {
					return instanceErrorRow{err: pgx.ErrNoRows}
				}
				return funcRow{scan: func(dest ...any) error {
					*dest[19].(*bool) = rv.ControlledAccessV2Known
					return (runtimeVersionTestRow{rv: rv}).Scan(dest...)
				}}
			default:
				return instanceErrorRow{err: pgx.ErrNoRows}
			}
		},
	})

	svc := NewBreakGlassService(instanceErrorStore{q: q}, nil, fixedClock(now), nil, nil, nil, nil)
	ctx := tenant.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin", SessionID: "ses_1"}),
		tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin},
	)

	_, err := svc.Connect(WithClientVersion(ctx, "1.8.0"), accessTestGrantID, false)
	require.Error(t, err)
	ae := errs.From(err)
	assert.Equal(t, errs.CodeClientUpgradeRequired, ae.Code)
	assert.Equal(t, 409, ae.Status())
	assert.Equal(t, "1.8.0", ae.Details["client_version"])
	assert.Equal(t, "2.0.0", ae.Details["min_client_version"])
	assert.Equal(t, []string{"rtv_new"}, queriedRT)

	v2, err := runtimeRevocationSupport(ctx, q, inst)
	require.NoError(t, err)
	assert.True(t, v2)
	staleSandbox := inst
	staleSandbox.RuntimeVersionID = "rtv_new"
	staleSandbox.SandboxRuntimeVersionID = pgtype.Text{String: "rtv_old", Valid: true}
	v2, err = runtimeRevocationSupport(ctx, q, staleSandbox)
	require.NoError(t, err)
	assert.False(t, v2)
}
