package domain

import "slices"

const (
	T3MigrationStatePending   = "pending"
	T3MigrationStatePostReady = "post_ready"
	T3MigrationStateAtRest    = "at_rest"
)

type T3RecordedMigration struct {
	ID   int    `json:"id"`
	Name string `json:"name,omitempty"`
}

func CheckT3MigrationHistoryCompatible(recorded []T3RecordedMigration, targetKnownIDs []int) (bool, []int) {
	if len(recorded) == 0 {
		return true, nil
	}
	known := make(map[int]struct{}, len(targetKnownIDs))
	for _, id := range targetKnownIDs {
		known[id] = struct{}{}
	}
	seenUnknown := map[int]struct{}{}
	var unknown []int
	for _, rec := range recorded {
		if _, ok := known[rec.ID]; !ok {
			if _, dup := seenUnknown[rec.ID]; !dup {
				seenUnknown[rec.ID] = struct{}{}
				unknown = append(unknown, rec.ID)
			}
		}
	}
	if len(unknown) == 0 {
		return true, nil
	}
	slices.Sort(unknown)
	return false, unknown
}
