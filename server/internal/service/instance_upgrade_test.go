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

func TestEffectiveInstanceRuntimeVersionID(t *testing.T) {
	inst := sqlc.AgentInstance{RuntimeVersionID: "rtv_new"}
	assert.Equal(t, "rtv_new", effectiveInstanceRuntimeVersionID(inst))

	inst.SandboxRuntimeVersionID = pgtype.Text{String: "", Valid: true}
	assert.Equal(t, "rtv_new", effectiveInstanceRuntimeVersionID(inst))

	inst.SandboxRuntimeVersionID = pgtype.Text{String: "rtv_sandbox_old", Valid: true}
	assert.Equal(t, "rtv_sandbox_old", effectiveInstanceRuntimeVersionID(inst))
}

func TestInstanceViewManagedPolicyAccessors(t *testing.T) {
	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	v := InstanceView{ID: "ins_1"}.WithManagedPolicyState("sha256:desired", "sha256:applied", &at)
	assert.Equal(t, "sha256:desired", v.DesiredManagedPolicyDigest())
	assert.Equal(t, "sha256:applied", v.AppliedManagedPolicyDigest())
	require.NotNil(t, v.PolicyRestartRequiredAt())
	assert.Equal(t, at.UTC(), *v.PolicyRestartRequiredAt())
	assert.Equal(t, time.UTC, v.PolicyRestartRequiredAt().Location())

	cleared := v.WithManagedPolicyState("sha256:desired", "sha256:desired", nil)
	assert.Nil(t, cleared.PolicyRestartRequiredAt())
}

func TestEvaluateRuntimeMigrationCompatibility(t *testing.T) {
	cases := []struct {
		name            string
		recorded        []domain.T3RecordedMigration
		targetKnown     []int
		unverifiedID    string
		unverifiedKnown []int
		unverifiedNewer bool
		targetID        string
		wantOK          bool
		wantUnknown     []int
	}{
		{
			name:        "no recorded and no unverified allows switch",
			targetKnown: []int{1, 2},
			targetID:    "rtv_old",
			wantOK:      true,
		},
		{
			name:        "recorded subset of target allows upgrade",
			recorded:    []domain.T3RecordedMigration{{ID: 1}, {ID: 2}},
			targetKnown: []int{1, 2, 3},
			targetID:    "rtv_new",
			wantOK:      true,
		},
		{
			name:        "recorded exceeds target rejects downgrade with unknown ids",
			recorded:    []domain.T3RecordedMigration{{ID: 1}, {ID: 4}, {ID: 3}},
			targetKnown: []int{1, 2},
			targetID:    "rtv_old",
			wantOK:      false,
			wantUnknown: []int{3, 4},
		},
		{
			name:        "recorded against legacy target without manifest migrations fails closed",
			recorded:    []domain.T3RecordedMigration{{ID: 1}, {ID: 2}},
			targetKnown: nil,
			targetID:    "rtv_legacy",
			wantOK:      false,
			wantUnknown: []int{1, 2},
		},
		{
			name:            "unverified newer runtime with known migrations blocks downgrade",
			targetKnown:     []int{1, 2},
			unverifiedID:    "rtv_new",
			unverifiedKnown: []int{1, 2, 3},
			targetID:        "rtv_old",
			wantOK:          false,
			wantUnknown:     []int{3},
		},
		{
			name:            "unverified runtime with known migrations allows upgrade to superset",
			targetKnown:     []int{1, 2, 3, 4},
			unverifiedID:    "rtv_mid",
			unverifiedKnown: []int{1, 2, 3},
			targetID:        "rtv_new",
			wantOK:          true,
		},
		{
			name:            "unverified legacy runtime blocks downgrade to older target",
			unverifiedID:    "rtv_unver",
			unverifiedNewer: true,
			targetID:        "rtv_older",
			wantOK:          false,
		},
		{
			name:            "unverified legacy runtime allows upgrade to newer target",
			unverifiedID:    "rtv_unver",
			unverifiedNewer: false,
			targetID:        "rtv_newer",
			wantOK:          true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := domain.EvaluateT3MigrationCompatibility(
				tc.recorded, tc.targetKnown, tc.unverifiedID, tc.unverifiedKnown, tc.unverifiedNewer, tc.targetID,
			)
			assert.Equal(t, tc.wantOK, got.Compatible)
			assert.Equal(t, tc.wantUnknown, got.Unknown)
		})
	}
}

type runtimeVersionTestRow struct {
	rv sqlc.RuntimeVersion
}

func (r runtimeVersionTestRow) Scan(dest ...any) error {
	*dest[0].(*string) = r.rv.ID
	*dest[1].(*string) = r.rv.Version
	*dest[2].(*string) = r.rv.ImageRef
	*dest[3].(*string) = r.rv.T3Version
	*dest[4].(*string) = r.rv.RuntimeAgentVersion
	*dest[5].(*string) = r.rv.MinClientVersion
	*dest[6].(*[]byte) = r.rv.AgentConstraints
	*dest[7].(*string) = r.rv.Status
	*dest[8].(*bool) = r.rv.IsDefault
	*dest[9].(*string) = r.rv.BlockedReason
	*dest[10].(*pgtype.Timestamptz) = r.rv.CreatedAt
	*dest[11].(*pgtype.Timestamptz) = r.rv.UpdatedAt
	*dest[12].(*[]string) = r.rv.Features
	*dest[13].(*[]byte) = r.rv.InstalledClis
	*dest[14].(*string) = r.rv.ManifestSource
	*dest[15].(*[]string) = r.rv.CliOrder
	*dest[16].(*string) = r.rv.SettingsDefaultsDigest
	*dest[17].(*[]byte) = r.rv.T3V2Migrations
	*dest[18].(*bool) = r.rv.ControlledAccessV2
	return nil
}

func TestInstanceUpgradeRejectsIncompatibleManualDowngrade(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	inst := sqlc.AgentInstance{
		ID:                   "ins_1",
		TenantID:             "tnt_1",
		ProjectID:            "prj_1",
		OwnerID:              "usr_owner",
		State:                string(domain.StateStopped),
		RuntimeVersionID:     "rtv_2",
		T3RecordedMigrations: []byte(`[{"id":1,"name":"init"},{"id":2,"name":"v2"},{"id":3,"name":"v3"}]`),
	}
	targetRV := sqlc.RuntimeVersion{
		ID:             "rtv_1",
		Version:        "v0.1.0",
		Status:         domain.RuntimePublished,
		T3V2Migrations: []byte(`[1,2]`),
	}
	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: LockInstance "):
				return sandboxRenewInstanceRow{inst: inst}
			case strings.Contains(query, "-- name: GetProjectMemberRole "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = authz.ProjectMember
					return nil
				}}
			case strings.Contains(query, "-- name: GetRuntimeVersion "):
				return runtimeVersionTestRow{rv: targetRV}
			default:
				return instanceErrorRow{err: pgx.ErrNoRows}
			}
		},
	})
	svc := NewInstanceService(queriesTestStore{instanceErrorStore{q: q}}, nil, fixedClock(now), nil, ConnectOptions{})
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_owner"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.Member})

	_, err := svc.Upgrade(ctx, "ins_1", UpgradeInput{RuntimeVersionID: "rtv_1"}, "")
	require.Error(t, err)
	ae := errs.From(err)
	assert.Equal(t, errs.CodeRuntimeUpgradeRequired, ae.Code)
	assert.Equal(t, 409, ae.Status())
	assert.Equal(t, "rtv_1", ae.Details["runtime_version_id"])
	assert.Equal(t, []int{3}, ae.Details["unknown_migrations"])
}
