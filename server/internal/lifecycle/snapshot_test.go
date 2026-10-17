package lifecycle

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/snapshot"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSegmentPlanCoversTheDisk(t *testing.T) {
	for _, disk := range []int64{0, 1 << 30, 20 << 30, 200 << 30, 2 << 40} {
		size, count := SegmentPlan(disk)
		if size < snapshot.DefaultSegmentSize || count > 4002 {
			t.Fatalf("disk %d: segment %d × %d", disk, size, count)
		}
		if int64(size)*int64(count) < disk+disk/4 {
			t.Fatalf("disk %d: %d × %d does not cover 1.25× the disk", disk, size, count)
		}
	}
}

func TestSnapshotResumeState(t *testing.T) {
	for _, tc := range []struct {
		resume, desired string
		want            domain.InstanceState
	}{
		{"stopped", "stopped", domain.StateStopped},
		{"failed", "running", domain.StateStopped},
		{"hibernated", "hibernated", domain.StateHibernated},
		// 运行中的实例只有在快照期间收到停止 / 休眠要求时才会释放计算资源。
		{"running", "hibernated", domain.StateHibernated},
		{"running", "stopped", domain.StateStopped},
	} {
		got := snapshotResumeState(sqlc.Operation{ResumeState: tc.resume}, sqlc.AgentInstance{DesiredState: tc.desired})
		if got != tc.want {
			t.Errorf("resume %s desired %s = %s, want %s", tc.resume, tc.desired, got, tc.want)
		}
	}
}

func TestRestoreSnapshotPrefersTheRequestedSnapshot(t *testing.T) {
	op := sqlc.Operation{SnapshotID: pgtype.Text{String: "snp_pre", Valid: true}}
	if restoreSnapshotID(op) != "snp_pre" {
		t.Fatal("rebuild restores its pre-rebuild snapshot by default")
	}
	op.RestoreSnapshotID = pgtype.Text{String: "snp_old", Valid: true}
	if restoreSnapshotID(op) != "snp_old" {
		t.Fatal("rebuild restores the requested snapshot")
	}
}
