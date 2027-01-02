package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRuntimeRolloutSweepDiscoveryQueryProjection(t *testing.T) {
	t.Parallel()

	query := findNamedSQLQuery(t, "queries/runtime_rollout.sql", "GetRuntimeRolloutSweepDiscovery")
	if !strings.Contains(query, "-- scope: platform ") {
		t.Fatalf("GetRuntimeRolloutSweepDiscovery must declare -- scope: platform:\n%s", query)
	}
	cols := extractProjectedColumns(t, query)
	if slices.Contains(cols, "*") {
		t.Fatalf("GetRuntimeRolloutSweepDiscovery must not use SELECT *:\n%s", query)
	}

	wantCols := []string{
		"has_blocked",
		"has_cancelled",
		"has_failed_auto_builds",
		"has_when_idle_images",
		"has_rolling_back",
		"has_open_rollout",
	}
	if !slices.Equal(cols, wantCols) {
		t.Fatalf("GetRuntimeRolloutSweepDiscovery columns = %v, want %v", cols, wantCols)
	}
	if got := strings.Count(strings.ToUpper(query), "EXISTS ("); got < len(wantCols) {
		t.Fatalf("GetRuntimeRolloutSweepDiscovery EXISTS count = %d, want >= %d", got, len(wantCols))
	}
	if got := strings.Count(query, "(SELECT app_platform_scope())"); got != len(wantCols) {
		t.Fatalf("GetRuntimeRolloutSweepDiscovery (SELECT app_platform_scope()) count = %d, want %d", got, len(wantCols))
	}
	if strings.Contains(query, "ORDER BY") || strings.Contains(query, "LIMIT") {
		t.Fatalf("GetRuntimeRolloutSweepDiscovery must not sort or materialize bounded lists:\n%s", query)
	}

	rowType := reflect.TypeOf(sqlc.GetRuntimeRolloutSweepDiscoveryRow{})
	if rowType.NumField() != len(wantCols) {
		t.Fatalf("GetRuntimeRolloutSweepDiscoveryRow field count = %d, want %d", rowType.NumField(), len(wantCols))
	}
	for i := range rowType.NumField() {
		f := rowType.Field(i)
		if f.Type.Kind() != reflect.Bool {
			t.Errorf("GetRuntimeRolloutSweepDiscoveryRow.%s has kind %s, want bool", f.Name, f.Type.Kind())
		}
	}

	agentCols := reflect.TypeOf(sqlc.AgentInstance{}).NumField()
	if rowType.NumField() >= agentCols {
		t.Fatalf("discovery row field count (%d) must be far smaller than AgentInstance (%d)", rowType.NumField(), agentCols)
	}

	for _, tc := range []struct {
		file string
		name string
	}{
		{file: "queries/runtime_rollout.sql", name: "ListBlockedRuntimeInstances"},
		{file: "queries/runtime_rollout.sql", name: "ListCancelledRolloutChanges"},
		{file: "queries/custom_images.sql", name: "ListUnnotifiedFailedAutoBuilds"},
		{file: "queries/custom_images.sql", name: "ListWhenIdleImageInstances"},
		{file: "queries/runtime_rollout.sql", name: "ListRollingBackRuntimeRollouts"},
		{file: "queries/runtime_rollout.sql", name: "GetOpenRuntimeRollout"},
		{file: "queries/runtime_rollout.sql", name: "ClearFailedRolloutChanges"},
	} {
		_ = findNamedSQLQuery(t, tc.file, tc.name)
	}
}
