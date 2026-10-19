package domain

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRuntimeRolloutBucket(t *testing.T) {
	// FNV-1 vectors fix the algorithm across releases and processes.
	for _, tt := range []struct {
		id   string
		want uint32
	}{{"", 61}, {"a", 46}, {"foobar", 90}} {
		t.Run(tt.id, func(t *testing.T) { require.Equal(t, tt.want, RuntimeRolloutBucket(tt.id)) })
	}
	for i := 0; i < 1000; i++ {
		require.Less(t, RuntimeRolloutBucket(fmt.Sprintf("ins_%d", i)), uint32(100))
	}
}

func TestRuntimeRolloutAutoPause(t *testing.T) {
	for _, tt := range []struct {
		name            string
		applied, failed int64
		threshold       int32
		want            bool
	}{
		{"empty", 0, 0, 20, false},
		{"two failures are too few", 0, 2, 20, false},
		{"three failures", 0, 3, 20, true},
		{"at threshold", 4, 1, 20, true},
		{"below threshold", 5, 1, 20, false},
		{"no rounding up", 3, 1, 26, false},
		{"all failed at 100", 0, 3, 100, true},
		{"success", 3, 0, 20, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, RuntimeRolloutAutoPause(tt.applied, tt.failed, tt.threshold))
		})
	}
}

func TestMaintenanceWindow(t *testing.T) {
	for _, tt := range []struct {
		name, raw, zone, now string
		want                 bool
	}{
		{"absent", `null`, "UTC", "2026-10-19T02:00:00Z", false},
		{"start included", `{"days":[1],"start":"02:00","duration_minutes":60}`, "UTC", "2026-10-19T02:00:00Z", true},
		{"before start", `{"days":[1],"start":"02:00","duration_minutes":60}`, "UTC", "2026-10-19T01:59:59Z", false},
		{"end excluded", `{"days":[1],"start":"02:00","duration_minutes":60}`, "UTC", "2026-10-19T03:00:00Z", false},
		{"wrong day", `{"days":[2],"start":"02:00","duration_minutes":60}`, "UTC", "2026-10-19T02:30:00Z", false},
		{"Shanghai", `{"days":[1],"start":"02:00","duration_minutes":60}`, "Asia/Shanghai", "2026-10-18T18:30:00Z", true},
		{"New York", `{"days":[0],"start":"23:00","duration_minutes":120}`, "America/New_York", "2026-10-19T04:30:00Z", true},
		{"cross week", `{"days":[6],"start":"23:30","duration_minutes":120}`, "UTC", "2026-10-18T00:30:00Z", true},
		{"cross week ended", `{"days":[6],"start":"23:30","duration_minutes":120}`, "UTC", "2026-10-18T01:30:00Z", false},
		{"DST forward elapsed minutes", `{"days":[0],"start":"01:30","duration_minutes":120}`, "America/New_York", "2026-03-08T08:00:00Z", true},
		{"DST backward elapsed minutes", `{"days":[0],"start":"00:30","duration_minutes":180}`, "America/New_York", "2026-11-01T07:00:00Z", true},
		{"bad zone", `{"days":[1],"start":"02:00","duration_minutes":60}`, "Bad/Zone", "2026-10-19T02:30:00Z", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, err := ParseMaintenanceWindow([]byte(tt.raw))
			require.NoError(t, err)
			now, err := time.Parse(time.RFC3339, tt.now)
			require.NoError(t, err)
			require.Equal(t, tt.want, w.Contains(now, tt.zone))
		})
	}
}

func TestMaintenanceWindowValidation(t *testing.T) {
	for _, raw := range []string{`{}`, `{"days":[7],"start":"02:00","duration_minutes":60}`, `{"days":[1,1],"start":"02:00","duration_minutes":60}`, `{"days":[1],"start":"2:00","duration_minutes":60}`, `{"days":[1],"start":"24:00","duration_minutes":60}`, `{"days":[1],"start":"02:00","duration_minutes":29}`, `{"days":[1],"start":"02:00","duration_minutes":721}`, `[]`} {
		t.Run(raw, func(t *testing.T) { _, err := ParseMaintenanceWindow([]byte(raw)); require.Error(t, err) })
	}
}
