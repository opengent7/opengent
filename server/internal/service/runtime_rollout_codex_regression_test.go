package service

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRollbackSnapshotRestoredVerifiesAllFourImageFields(t *testing.T) {
	baseTracked := sqlc.RuntimeRolloutInstance{
		PreviousRuntimeVersionID:   pgtype.Text{String: "rtv_old", Valid: true},
		PreviousImage:              "reg.test/custom:rev1@sha256:aaa",
		PreviousCustomImageID:      pgtype.Text{String: "img_1", Valid: true},
		PreviousCustomImageBuildID: pgtype.Text{String: "bld_1", Valid: true},
	}
	baseInst := sqlc.AgentInstance{
		RuntimeVersionID:   "rtv_old",
		Image:              "reg.test/custom:rev1@sha256:aaa",
		CustomImageID:      pgtype.Text{String: "img_1", Valid: true},
		CustomImageBuildID: pgtype.Text{String: "bld_1", Valid: true},
	}

	cases := []struct {
		name   string
		mutate func(*sqlc.AgentInstance)
		want   bool
	}{
		{name: "exact 4-field match with no pending state", mutate: func(*sqlc.AgentInstance) {}, want: true},
		{name: "wrong runtime version", mutate: func(i *sqlc.AgentInstance) { i.RuntimeVersionID = "rtv_new" }, want: false},
		{name: "wrong image ref", mutate: func(i *sqlc.AgentInstance) { i.Image = "reg.test/custom:rev2@sha256:bbb" }, want: false},
		{name: "missing custom image id", mutate: func(i *sqlc.AgentInstance) { i.CustomImageID = pgtype.Text{} }, want: false},
		{name: "replaced pinned custom build id", mutate: func(i *sqlc.AgentInstance) { i.CustomImageBuildID = pgtype.Text{String: "bld_2", Valid: true} }, want: false},
		{name: "still has pending runtime version", mutate: func(i *sqlc.AgentInstance) { i.PendingRuntimeVersionID = pgtype.Text{String: "rtv_old", Valid: true} }, want: false},
		{name: "still has pending image", mutate: func(i *sqlc.AgentInstance) { i.PendingImage = []byte(`{"custom_image_id":"img_1"}`) }, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := baseInst
			tc.mutate(&inst)
			if got := rollbackSnapshotRestored(baseTracked, inst); got != tc.want {
				t.Fatalf("rollbackSnapshotRestored = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestForwardRolloutAndApplyPendingMigrationCompatibilityMatrix(t *testing.T) {
	recorded := []domain.T3RecordedMigration{{ID: 1}, {ID: 2}, {ID: 3}}
	if res := domain.EvaluateT3MigrationCompatibility(recorded, []int{1, 2}, "", nil, false, "rtv_target"); res.Compatible || len(res.Unknown) != 1 || res.Unknown[0] != 3 {
		t.Fatalf("omitted migration 3 must fail compatibility: %+v", res)
	}
	if res := domain.EvaluateT3MigrationCompatibility(recorded, nil, "", nil, false, "rtv_target"); res.Compatible {
		t.Fatalf("unknown target migrations must fail closed when instance has recorded migrations: %+v", res)
	}
	if res := domain.EvaluateT3MigrationCompatibility(recorded, []int{1, 2, 3, 4}, "", nil, false, "rtv_target"); !res.Compatible {
		t.Fatalf("superset target migrations must succeed: %+v", res)
	}
	if res := domain.EvaluateT3MigrationCompatibility(nil, []int{1, 2}, "rtv_unverified", []int{1, 2, 3}, true, "rtv_target"); res.Compatible {
		t.Fatalf("unverified newer runtime with extra migration must fail closed: %+v", res)
	}
}
