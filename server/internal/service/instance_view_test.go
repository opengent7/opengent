package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestNewInstanceViewParsesStoredJSON(t *testing.T) {
	at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	warning := domain.MarshalRebuildWarning(domain.InstanceRebuildWarning{
		Code: "rebuild_data_not_protected", Reason: domain.RebuildWarningNoSnapshot, OccurredAt: at,
	})
	row := sqlc.AgentInstance{
		ID: "ins_1", State: string(domain.StateArchived), RebuildWarning: warning,
		ArchiveExpiresAt: pgtype.Timestamptz{Time: at, Valid: true}, DeleteAfter: pgtype.Timestamptz{Time: at, Valid: true},
		TargetID: pgtype.Text{String: "tgt_1", Valid: true}, CreatedAt: pgtype.Timestamptz{Time: at, Valid: true},
	}
	v := newInstanceView(row)
	if v.RebuildWarning == nil || v.RebuildWarning.Reason != domain.RebuildWarningNoSnapshot {
		t.Fatalf("rebuild warning = %+v", v.RebuildWarning)
	}
	if v.ArchiveExpiresAt == nil || v.ArchiveExpiresAt.Location() != time.UTC || v.DeleteAfter != nil {
		t.Fatalf("archived instance times: archive %v, delete %v", v.ArchiveExpiresAt, v.DeleteAfter)
	}
	if v.TargetID != "tgt_1" || v.NodeID != "" || v.CreatedAt.Location() != time.UTC {
		t.Fatalf("target %q node %q created %v", v.TargetID, v.NodeID, v.CreatedAt)
	}
	if v.row.ID != "ins_1" {
		t.Fatal("the view must keep the row for service-internal use")
	}

	row.State = string(domain.StateDeletePending)
	if v := newInstanceView(row); v.ArchiveExpiresAt != nil || v.DeleteAfter == nil {
		t.Fatalf("delete-pending instance times: archive %v, delete %v", v.ArchiveExpiresAt, v.DeleteAfter)
	}

	for _, raw := range []string{"", "null", "{", `{"reason":"no_snapshot"}`} {
		row.RebuildWarning, row.EgressWarning, row.ImageWarning = []byte(raw), []byte(raw), []byte(raw)
		v := newInstanceView(row)
		if v.RebuildWarning != nil || v.EgressWarning != nil || v.ImageWarning != nil {
			t.Fatalf("stored JSON %q: rebuild %+v egress %+v image %+v", raw, v.RebuildWarning, v.EgressWarning, v.ImageWarning)
		}
	}
	for _, raw := range []string{"", "null", "{"} {
		row.PendingImage = []byte(raw)
		if v := newInstanceView(row); v.PendingImage != nil {
			t.Fatalf("pending image %q = %+v", raw, v.PendingImage)
		}
	}
}
