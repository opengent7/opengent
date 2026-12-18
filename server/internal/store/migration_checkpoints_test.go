package store

import (
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestLegacyPlatformScopeTrueMigrationsAreRemediated(t *testing.T) {
	forwardRepairs := map[string]string{
		"20261019180000_snapshot_pack_owner.sql": "20261218120000_repair_snapshot_pack_owner_platform_scope.sql",
	}
	versions := migrationVersions(t)
	checkpointTargets := map[int64]bool{}
	for _, cp := range migrationCheckpoints {
		checkpointTargets[cp.target] = true
	}
	for name := range allowLegacyPlatformScopeTrue {
		v := mustMigrationVersion(t, name)
		if checkpointTargets[v] {
			continue
		}
		repair, ok := forwardRepairs[name]
		if !ok {
			t.Errorf("%s sets app.platform_scope='true' but has neither a Migrate checkpoint nor a forward repair migration", name)
			continue
		}
		if !slices.Contains(versions, mustMigrationVersion(t, repair)) {
			t.Errorf("%s: forward repair %s does not exist", name, repair)
		}
	}
}

func TestMigrationCheckpointsTargetAdjacentExistingVersions(t *testing.T) {
	versions := migrationVersions(t)
	prevTarget := int64(0)
	for _, cp := range migrationCheckpoints {
		i := slices.Index(versions, cp.target)
		if i <= 0 {
			t.Fatalf("checkpoint %q: target %d is not an existing non-initial migration", cp.name, cp.target)
		}
		if versions[i-1] != cp.pre {
			t.Errorf("checkpoint %q: pre=%d, want immediately preceding migration %d", cp.name, cp.pre, versions[i-1])
		}
		if cp.target <= prevTarget {
			t.Errorf("checkpoint %q: checkpoints must be ordered by ascending target", cp.name)
		}
		if cp.cleanup == nil {
			t.Errorf("checkpoint %q: cleanup must not be nil", cp.name)
		}
		prevTarget = cp.target
	}
}

func migrationVersions(t *testing.T) []int64 {
	t.Helper()
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var out []int64
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			out = append(out, mustMigrationVersion(t, e.Name()))
		}
	}
	slices.Sort(out)
	return out
}

func mustMigrationVersion(t *testing.T, name string) int64 {
	t.Helper()
	prefix, _, _ := strings.Cut(name, "_")
	v, err := strconv.ParseInt(prefix, 10, 64)
	if err != nil {
		t.Fatalf("%s: parse version: %v", name, err)
	}
	return v
}
