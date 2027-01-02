package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRuntimeRolloutProgressBatchQueryContract(t *testing.T) {
	t.Parallel()

	single := findNamedSQLQuery(t, "queries/runtime_rollout.sql", "GetRuntimeRolloutProgress")
	batch := findNamedSQLQuery(t, "queries/runtime_rollout.sql", "ListRuntimeRolloutProgressByIDs")

	if !strings.Contains(batch, "-- scope: platform ") {
		t.Fatalf("ListRuntimeRolloutProgressByIDs must declare -- scope: platform:\n%s", batch)
	}
	if !strings.Contains(batch, "(SELECT app_platform_scope())") {
		t.Fatalf("ListRuntimeRolloutProgressByIDs must use InitPlan-wrapped (SELECT app_platform_scope()):\n%s", batch)
	}
	if !strings.Contains(batch, "rollout_id = ANY(sqlc.arg('rollout_ids')::text[])") {
		t.Fatalf("ListRuntimeRolloutProgressByIDs must filter by rollout_id = ANY(sqlc.arg('rollout_ids')::text[]):\n%s", batch)
	}
	if !strings.Contains(batch, "GROUP BY rollout_id") {
		t.Fatalf("ListRuntimeRolloutProgressByIDs must GROUP BY rollout_id:\n%s", batch)
	}

	singleCols := extractProjectedColumns(t, single)
	batchCols := extractProjectedColumns(t, batch)
	if slices.Contains(batchCols, "*") {
		t.Fatalf("ListRuntimeRolloutProgressByIDs must not use SELECT *:\n%s", batch)
	}
	wantCols := append([]string{"rollout_id"}, singleCols...)
	if !slices.Equal(batchCols, wantCols) {
		t.Fatalf("ListRuntimeRolloutProgressByIDs columns = %v, want %v", batchCols, wantCols)
	}

	for _, status := range []string{"pending", "waiting_image", "upgrading", "applied", "failed"} {
		clause := "count(*) FILTER (WHERE status = '" + status + "')::bigint AS " + status
		if !strings.Contains(single, clause) {
			t.Fatalf("GetRuntimeRolloutProgress missing expected clause %q:\n%s", clause, single)
		}
		if !strings.Contains(batch, clause) {
			t.Fatalf("ListRuntimeRolloutProgressByIDs missing matching clause %q:\n%s", clause, batch)
		}
	}

	singleType := reflect.TypeOf(sqlc.GetRuntimeRolloutProgressRow{})
	batchType := reflect.TypeOf(sqlc.ListRuntimeRolloutProgressByIDsRow{})
	if batchType.NumField() != singleType.NumField()+1 {
		t.Fatalf("ListRuntimeRolloutProgressByIDsRow fields = %d, want %d", batchType.NumField(), singleType.NumField()+1)
	}
	if f := batchType.Field(0); f.Name != "RolloutID" || f.Type.Kind() != reflect.String {
		t.Fatalf("first field = %s %s, want RolloutID string", f.Name, f.Type)
	}
	for i := range singleType.NumField() {
		sf := singleType.Field(i)
		bf := batchType.Field(i + 1)
		if sf.Name != bf.Name || sf.Type != bf.Type {
			t.Fatalf("field %d mismatch: batch=%s %s single=%s %s", i+1, bf.Name, bf.Type, sf.Name, sf.Type)
		}
	}
}
