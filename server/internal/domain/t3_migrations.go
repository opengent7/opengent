package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
)

const (
	T3MigrationStatePending   = "pending"
	T3MigrationStatePostReady = "post_ready"
	T3MigrationStateAtRest    = "at_rest"
)

type T3RecordedMigration struct {
	ID   int    `json:"id"`
	Name string `json:"name,omitempty"`
}

type T3MigrationCompatResult struct {
	Compatible bool
	Unknown    []int
	Reason     string
}

func ParseT3RecordedMigrations(raw []byte) ([]T3RecordedMigration, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var out []T3RecordedMigration
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, fmt.Errorf("parse t3_recorded_migrations: %w", err)
	}
	return out, nil
}

func ParseRuntimeT3V2Migrations(raw []byte) ([]int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var out []int
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, fmt.Errorf("parse t3_v2_migrations: %w", err)
	}
	return out, nil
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

func EvaluateT3MigrationCompatibility(
	recorded []T3RecordedMigration,
	targetKnown []int,
	unverifiedRuntimeID string,
	unverifiedKnown []int,
	unverifiedNewerThanTarget bool,
	targetRuntimeID string,
) T3MigrationCompatResult {
	if len(recorded) > 0 {
		if len(targetKnown) == 0 {
			ids := make([]int, 0, len(recorded))
			seen := map[int]struct{}{}
			for _, rec := range recorded {
				if _, dup := seen[rec.ID]; !dup {
					seen[rec.ID] = struct{}{}
					ids = append(ids, rec.ID)
				}
			}
			slices.Sort(ids)
			return T3MigrationCompatResult{
				Compatible: false,
				Unknown:    ids,
				Reason:     "target_migrations_unknown",
			}
		}
		ok, unknown := CheckT3MigrationHistoryCompatible(recorded, targetKnown)
		if !ok {
			return T3MigrationCompatResult{
				Compatible: false,
				Unknown:    unknown,
				Reason:     "unknown_t3_migrations",
			}
		}
	}
	if unverifiedRuntimeID != "" && unverifiedRuntimeID != targetRuntimeID {
		if len(unverifiedKnown) > 0 {
			synthetic := make([]T3RecordedMigration, 0, len(unverifiedKnown))
			for _, id := range unverifiedKnown {
				synthetic = append(synthetic, T3RecordedMigration{ID: id})
			}
			if len(targetKnown) == 0 {
				return T3MigrationCompatResult{
					Compatible: false,
					Unknown:    slices.Clone(unverifiedKnown),
					Reason:     "t3_migrations_unverified",
				}
			}
			if ok, unknown := CheckT3MigrationHistoryCompatible(synthetic, targetKnown); !ok {
				return T3MigrationCompatResult{
					Compatible: false,
					Unknown:    unknown,
					Reason:     "t3_migrations_unverified",
				}
			}
		} else if unverifiedNewerThanTarget {
			return T3MigrationCompatResult{
				Compatible: false,
				Reason:     "t3_migrations_unverified",
			}
		}
	}
	return T3MigrationCompatResult{Compatible: true}
}
