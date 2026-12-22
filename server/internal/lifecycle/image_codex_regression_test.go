package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeApplyPendingDB struct {
	inst                sqlc.AgentInstance
	runtimes            map[string]sqlc.RuntimeVersion
	clearedPendingRT    bool
	clearedPendingImage bool
}

func (f *fakeApplyPendingDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec")
}

func (f *fakeApplyPendingDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (f *fakeApplyPendingDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM runtime_versions"):
		id, _ := args[0].(string)
		rv, ok := f.runtimes[id]
		if !ok {
			return structRow{err: pgx.ErrNoRows}
		}
		return structRow{vals: structValues(rv)}
	case strings.Contains(sql, "SET pending_runtime_version_id ="):
		f.clearedPendingRT = true
		f.inst.PendingRuntimeVersionID = pgtype.Text{}
		return structRow{vals: structValues(f.inst)}
	case strings.Contains(sql, "SET pending_image ="):
		f.clearedPendingImage = true
		f.inst.PendingImage = nil
		return structRow{vals: structValues(f.inst)}
	default:
		return structRow{err: errors.New("unexpected QueryRow: " + sql)}
	}
}

func TestApplyPendingIncompatibleMigrationClearsPendingRuntimeAndPendingImageAtomically(t *testing.T) {
	recorded, err := json.Marshal([]domain.T3RecordedMigration{{ID: 1}, {ID: 2}, {ID: 3}})
	if err != nil {
		t.Fatal(err)
	}
	v1Known, err := json.Marshal([]int{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	imgID := "img_1"
	pendingImg, err := json.Marshal(domain.PendingImage{
		CustomImageID:      &imgID,
		CustomImageBuildID: "bld_v1_pinned",
	})
	if err != nil {
		t.Fatal(err)
	}

	db := &fakeApplyPendingDB{
		inst: sqlc.AgentInstance{
			ID:                      "ins_1",
			TenantID:                "tnt_1",
			RuntimeVersionID:        "rtv_v2",
			PendingRuntimeVersionID: pgtype.Text{String: "rtv_v1", Valid: true},
			PendingImage:            pendingImg,
			T3RecordedMigrations:    recorded,
		},
		runtimes: map[string]sqlc.RuntimeVersion{
			"rtv_v1": {
				ID:             "rtv_v1",
				Status:         domain.RuntimePublished,
				ImageRef:       "reg.test/runtime:v1",
				T3V2Migrations: v1Known,
			},
		},
	}

	cur, res, err := ApplyPending(context.Background(), sqlc.New(db), db.inst)
	if err != nil {
		t.Fatalf("ApplyPending: %v", err)
	}
	if res.Applied || res.Waiting || !res.Incompatible {
		t.Fatalf("ApplyPending result = %+v, want Incompatible=true Applied=false Waiting=false", res)
	}
	if !db.clearedPendingRT || !db.clearedPendingImage {
		t.Fatalf("expected both pending_runtime_version_id and pending_image cleared, got rt=%v img=%v", db.clearedPendingRT, db.clearedPendingImage)
	}
	if cur.PendingRuntimeVersionID.Valid || len(cur.PendingImage) != 0 {
		t.Fatalf("returned instance still has pending state: rt=%v img=%s", cur.PendingRuntimeVersionID, string(cur.PendingImage))
	}
}
