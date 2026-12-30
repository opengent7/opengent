package notify

import (
	"strconv"
	"testing"
	"time"
)

var benchFormatTimeSink string

func BenchmarkFormatTime(b *testing.B) {
	ts := time.Date(2026, 10, 18, 8, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		tz   string
	}{
		{name: "UTC", tz: "UTC"},
		{name: "Empty", tz: ""},
		{name: "America_Los_Angeles", tz: "America/Los_Angeles"},
		{name: "Asia_Shanghai", tz: "Asia/Shanghai"},
		{name: "Invalid_Mars_Olympus", tz: "Mars/Olympus"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			_ = formatTime(ts, tc.tz)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				benchFormatTimeSink = formatTime(ts, tc.tz)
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
			benchFormatTimeSink = formatTime(ts, floodNames[i%len(floodNames)])
		}
	})
}
