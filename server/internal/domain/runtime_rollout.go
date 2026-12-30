package domain

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/tzcache"
)

const (
	RuntimeRolloutRollbackRollingBack = "rolling_back"
	RuntimeRolloutRollbackRolledBack  = "rolled_back"

	RuntimeRolloutRollbackStatePending             = "pending"
	RuntimeRolloutRollbackStateRollingBack         = "rolling_back"
	RuntimeRolloutRollbackStateRolledBack          = "rolled_back"
	RuntimeRolloutRollbackStateFailed              = "failed"
	RuntimeRolloutRollbackStateSkippedIncompatible = "skipped_incompatible"
	RuntimeRolloutRollbackStateSkippedOverridden   = "skipped_overridden"
	RuntimeRolloutRollbackStateSkippedNotApplied   = "skipped_not_applied"
	RuntimeRolloutRollbackStateWaitingActiveOp     = "waiting_active_op"
)

func RuntimeRolloutBucket(instanceID string) uint32 {
	h := fnv.New32()
	_, _ = h.Write([]byte(instanceID))
	return h.Sum32() % 100
}

func RuntimeRolloutAutoPause(applied, failed int64, threshold int32) bool {
	total := applied + failed
	return total >= 3 && failed*100 >= total*int64(threshold)
}

type MaintenanceWindow struct {
	Days            []int  `json:"days"`
	Start           string `json:"start"`
	DurationMinutes int    `json:"duration_minutes"`
}

func ParseMaintenanceWindow(raw []byte) (*MaintenanceWindow, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var w *MaintenanceWindow
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("maintenance window: %w", err)
	}
	if w == nil {
		return nil, nil
	}
	if len(w.Days) == 0 || len(w.Days) > 7 || w.DurationMinutes < 30 || w.DurationMinutes > 720 {
		return nil, fmt.Errorf("maintenance window requires days and duration between 30 and 720 minutes")
	}
	seen := map[int]bool{}
	for _, d := range w.Days {
		if d < 0 || d > 6 || seen[d] {
			return nil, fmt.Errorf("maintenance window days must be unique and between 0 and 6")
		}
		seen[d] = true
	}
	if _, err := time.Parse("15:04", w.Start); err != nil || len(w.Start) != 5 {
		return nil, fmt.Errorf("maintenance window start must be HH:MM")
	}
	return w, nil
}

func (w *MaintenanceWindow) Contains(now time.Time, timezone string) bool {
	if w == nil {
		return false
	}
	loc, err := tzcache.Load(timezone)
	if err != nil {
		return false
	}
	start, err := time.Parse("15:04", w.Start)
	if err != nil {
		return false
	}
	local := now.In(loc)
	for offset := 0; offset >= -1; offset-- {
		day := local.AddDate(0, 0, offset)
		for _, d := range w.Days {
			if int(day.Weekday()) != d {
				continue
			}
			at := time.Date(day.Year(), day.Month(), day.Day(), start.Hour(), start.Minute(), 0, 0, loc)
			if !now.Before(at) && now.Before(at.Add(time.Duration(w.DurationMinutes)*time.Minute)) {
				return true
			}
		}
	}
	return false
}
