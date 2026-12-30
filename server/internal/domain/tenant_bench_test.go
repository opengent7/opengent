package domain

import (
	"strconv"
	"testing"
	"time"
)

var (
	benchValidateTimezoneSink error
	benchWindowContainsSink   bool
)

func BenchmarkValidateTimezone(b *testing.B) {
	cases := []struct {
		name string
		tz   string
	}{
		{name: "UTC", tz: "UTC"},
		{name: "Empty", tz: ""},
		{name: "Local", tz: "Local"},
		{name: "America_Los_Angeles", tz: "America/Los_Angeles"},
		{name: "Asia_Shanghai", tz: "Asia/Shanghai"},
		{name: "Invalid_Mars_Olympus", tz: "Mars/Olympus"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			_ = ValidateTimezone(tc.tz)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				benchValidateTimezoneSink = ValidateTimezone(tc.tz)
			}
		})
	}

	floodNames := make([]string, 4096)
	for i := range floodNames {
		floodNames[i] = "Attack/Zone_" + strconv.Itoa(i)
	}

	b.Run("BadCondition_RandomInvalidFlood", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			benchValidateTimezoneSink = ValidateTimezone(floodNames[i%len(floodNames)])
		}
	})
}

func BenchmarkMaintenanceWindowContains(b *testing.B) {
	w := &MaintenanceWindow{Days: []int{1}, Start: "02:00", DurationMinutes: 60}
	now := time.Date(2026, 10, 18, 18, 30, 0, 0, time.UTC)

	for _, tc := range []struct {
		name string
		tz   string
	}{
		{name: "UTC", tz: "UTC"},
		{name: "America_Los_Angeles", tz: "America/Los_Angeles"},
		{name: "Asia_Shanghai", tz: "Asia/Shanghai"},
		{name: "Invalid_Mars_Olympus", tz: "Mars/Olympus"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			_ = w.Contains(now, tc.tz)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				benchWindowContainsSink = w.Contains(now, tc.tz)
			}
		})
	}
}
