package store

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPhase1AStaticGuards(t *testing.T) {
	queryFiles, err := filepath.Glob("queries/*.sql")
	if err != nil {
		t.Fatalf("glob queries: %v", err)
	}
	bareFailRE := regexp.MustCompile(`(?m)^-- name:\s*FailSnapshot\b`)
	for _, f := range queryFiles {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if bareFailRE.Match(raw) {
			t.Errorf("%s defines bare FailSnapshot; use FailSnapshotCAS :execrows instead", f)
		}
	}

	expectedTriggers := map[string]bool{
		"trg_agent_instances_clean_snapshot_guard":         false,
		"trg_agent_instances_monotonic_data_generation":    false,
		"trg_instance_tunnel_renewals_issued_at":           false,
		"trg_operations_record_sandbox_dispatch":           false,
		"trg_snapshots_block_delete_while_cleanup_pending": false,
		"trg_snapshots_presign_state_guard":                false,
		"trg_verify_p6_target_owner_scope":                 false,
	}
	createTableRE := regexp.MustCompile(`(?is)CREATE\s+TABLE\s+instance_placement_transitions\s*\((.*?)\);`)
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		raw, err := fs.ReadFile(migrations, "migrations/"+e.Name())
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		up, _, _ := strings.Cut(string(raw), "-- +goose Down")
		for trig := range expectedTriggers {
			if strings.Contains(up, "CREATE TRIGGER "+trig) {
				expectedTriggers[trig] = true
			}
		}
		if m := createTableRE.FindStringSubmatch(up); len(m) == 2 {
			body := strings.ToUpper(m[1])
			if strings.Contains(body, "REFERENCES") || strings.Contains(body, "FOREIGN KEY") {
				t.Errorf("%s: instance_placement_transitions must have zero foreign keys", e.Name())
			}
		}
	}
	for trig, found := range expectedTriggers {
		if !found {
			t.Errorf("Phase 1A trigger %s not found in migrations", trig)
		}
	}
}
