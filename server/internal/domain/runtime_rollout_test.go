package domain

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRuntimeRolloutBucket(t *testing.T) {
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

func TestMaintenanceWindowContainsTimezoneParity(t *testing.T) {
	w, err := ParseMaintenanceWindow([]byte(`{"days":[1],"start":"02:00","duration_minutes":60}`))
	require.NoError(t, err)

	cases := []struct {
		name string
		zone string
		now  string
		want bool
	}{
		{name: "empty_matches_utc", zone: "", now: "2026-10-19T02:30:00Z", want: true},
		{name: "utc", zone: "UTC", now: "2026-10-19T02:30:00Z", want: true},
		{name: "los_angeles_inside", zone: "America/Los_Angeles", now: "2026-10-19T09:30:00Z", want: true},
		{name: "los_angeles_outside", zone: "America/Los_Angeles", now: "2026-10-19T08:59:59Z", want: false},
		{name: "shanghai_inside", zone: "Asia/Shanghai", now: "2026-10-18T18:30:00Z", want: true},
		{name: "london_inside", zone: "Europe/London", now: "2026-10-19T01:30:00Z", want: true},
		{name: "etc_gmt_plus_5_inside", zone: "Etc/GMT+5", now: "2026-10-19T07:30:00Z", want: true},
		{name: "invalid_mars", zone: "Mars/Olympus", now: "2026-10-19T02:30:00Z", want: false},
		{name: "path_traversal", zone: "../etc/passwd", now: "2026-10-19T02:30:00Z", want: false},
		{name: "nul_byte", zone: "\x00", now: "2026-10-19T02:30:00Z", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.now)
			require.NoError(t, err)
			for range 2 {
				require.Equal(t, tc.want, w.Contains(now, tc.zone))
			}
		})
	}
}

func TestCheckT3MigrationHistoryCompatible(t *testing.T) {
	for _, tt := range []struct {
		name        string
		recorded    []T3RecordedMigration
		target      []int
		wantOK      bool
		wantUnknown []int
	}{
		{"empty recorded always compatible", nil, nil, true, nil},
		{"exact match", []T3RecordedMigration{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}}, []int{1, 2}, true, nil},
		{"target superset", []T3RecordedMigration{{ID: 1}, {ID: 2}}, []int{1, 2, 3, 4}, true, nil},
		{"target missing newer migration", []T3RecordedMigration{{ID: 1}, {ID: 4}, {ID: 3}}, []int{1, 2}, false, []int{3, 4}},
		{"duplicate unknown ids deduplicated and sorted", []T3RecordedMigration{{ID: 9}, {ID: 5}, {ID: 9}}, []int{1, 2}, false, []int{5, 9}},
		{"legacy target with empty known ids fails closed", []T3RecordedMigration{{ID: 1}, {ID: 2}}, nil, false, []int{1, 2}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ok, unknown := CheckT3MigrationHistoryCompatible(tt.recorded, tt.target)
			require.Equal(t, tt.wantOK, ok)
			require.Equal(t, tt.wantUnknown, unknown)
		})
	}
}
