package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCustomImageRevisionSummaryQueriesContract(t *testing.T) {
	t.Parallel()

	singleQuery := findNamedSQLQuery(t, "queries/custom_images.sql", "GetCustomImageRevisionSummary")
	if !strings.HasPrefix(singleQuery, "-- name: GetCustomImageRevisionSummary :one") {
		t.Fatalf("GetCustomImageRevisionSummary must be :one:\n%s", singleQuery)
	}
	singleCols := extractProjectedColumns(t, singleQuery)
	wantSingleCols := []string{"latest_revision", "pending_revisions"}
	if !slices.Equal(singleCols, wantSingleCols) {
		t.Errorf("GetCustomImageRevisionSummary columns = %v, want %v", singleCols, wantSingleCols)
	}
	for _, wantFrag := range []string{
		"coalesce(max(revision), 0)::integer AS latest_revision",
		"count(*) FILTER (WHERE approval_status = 'pending')::integer AS pending_revisions",
		"WHERE tenant_id = sqlc.arg('tenant_id') AND custom_image_id = sqlc.arg('custom_image_id')",
	} {
		if !strings.Contains(singleQuery, wantFrag) {
			t.Errorf("GetCustomImageRevisionSummary missing %q:\n%s", wantFrag, singleQuery)
		}
	}
	if strings.Contains(strings.ToUpper(singleQuery), "GROUP BY") {
		t.Errorf("GetCustomImageRevisionSummary must not use GROUP BY so 0-revision images return a zero-valued row:\n%s", singleQuery)
	}

	paramsType := reflect.TypeOf(sqlc.GetCustomImageRevisionSummaryParams{})
	if paramsType.NumField() != 2 {
		t.Errorf("GetCustomImageRevisionSummaryParams field count = %d, want 2", paramsType.NumField())
	}
	for _, name := range []string{"TenantID", "CustomImageID"} {
		f, ok := paramsType.FieldByName(name)
		if !ok || f.Type.Kind() != reflect.String {
			t.Errorf("GetCustomImageRevisionSummaryParams missing string field %q", name)
		}
	}

	singleRowType := reflect.TypeOf(sqlc.GetCustomImageRevisionSummaryRow{})
	batchRowType := reflect.TypeOf(sqlc.CustomImageRevisionSummariesRow{})
	if singleRowType.NumField() != 2 {
		t.Errorf("GetCustomImageRevisionSummaryRow field count = %d, want 2", singleRowType.NumField())
	}
	for _, name := range []string{"LatestRevision", "PendingRevisions"} {
		sf, sok := singleRowType.FieldByName(name)
		bf, bok := batchRowType.FieldByName(name)
		if !sok || !bok || sf.Type != bf.Type {
			t.Errorf("row field %q mismatch: single=(%v, %v) batch=(%v, %v)", name, sok, sf.Type, bok, bf.Type)
		}
	}

	batchQuery := findNamedSQLQuery(t, "queries/custom_images.sql", "CustomImageRevisionSummaries")
	if !strings.HasPrefix(batchQuery, "-- name: CustomImageRevisionSummaries :many") {
		t.Fatalf("CustomImageRevisionSummaries must remain :many:\n%s", batchQuery)
	}
	batchCols := extractProjectedColumns(t, batchQuery)
	wantBatchCols := []string{"custom_image_id", "latest_revision", "pending_revisions"}
	if !slices.Equal(batchCols, wantBatchCols) {
		t.Errorf("CustomImageRevisionSummaries columns = %v, want %v", batchCols, wantBatchCols)
	}
	if !strings.Contains(batchQuery, "GROUP BY custom_image_id") {
		t.Errorf("CustomImageRevisionSummaries must retain GROUP BY custom_image_id for batched List:\n%s", batchQuery)
	}
}
