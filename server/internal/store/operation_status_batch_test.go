package store

import (
	"reflect"
	"slices"
	"testing"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestListOperationStatusesByIDsNarrowProjection(t *testing.T) {
	t.Parallel()

	query := findNamedSQLQuery(t, "queries/instances.sql", "ListOperationStatusesByIDs")
	cols := extractProjectedColumns(t, query)

	if slices.Contains(cols, "*") {
		t.Fatalf("ListOperationStatusesByIDs must not use SELECT *:\n%s", query)
	}
	wantCols := []string{"id", "status"}
	if !slices.Equal(cols, wantCols) {
		t.Fatalf("ListOperationStatusesByIDs columns = %v, want %v", cols, wantCols)
	}

	wideFields := reflect.TypeOf(sqlc.Operation{}).NumField()
	narrowType := reflect.TypeOf(sqlc.ListOperationStatusesByIDsRow{})
	if narrowType.NumField() != len(wantCols) {
		t.Fatalf("ListOperationStatusesByIDsRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
	}
	if narrowType.NumField() >= wideFields {
		t.Fatalf("narrow row field count (%d) should be strictly less than full Operation model (%d)", narrowType.NumField(), wideFields)
	}
}
