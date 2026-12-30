package tzcache

import (
	"fmt"
	"strconv"
	"testing"
	"time"
)

var (
	benchSinkLoc *time.Location
	benchSinkErr error
)

func BenchmarkLoad(b *testing.B) {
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
		b.Run("stdlib/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				benchSinkLoc, benchSinkErr = time.LoadLocation(tc.tz)
			}
		})

		b.Run("tzcache/"+tc.name, func(b *testing.B) {
			c := newCache(defaultMaxValid, defaultMaxInvalid, defaultMaxKeyLen, time.LoadLocation)
			_, _ = c.Load(tc.tz)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				benchSinkLoc, benchSinkErr = c.Load(tc.tz)
			}
		})
	}

	floodNames := make([]string, 4096)
	for i := range floodNames {
		floodNames[i] = "Attack/Zone_" + strconv.Itoa(i)
	}

	b.Run("stdlib/BadCondition_RandomInvalidFlood", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			benchSinkLoc, benchSinkErr = time.LoadLocation(floodNames[i%len(floodNames)])
		}
	})

	b.Run("tzcache/BadCondition_RandomInvalidFlood", func(b *testing.B) {
		c := newCache(defaultMaxValid, defaultMaxInvalid, defaultMaxKeyLen, time.LoadLocation)
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			benchSinkLoc, benchSinkErr = c.Load(floodNames[i%len(floodNames)])
		}
		b.StopTimer()
		c.invalidMu.RLock()
		n := len(c.invalid.entries)
		c.invalidMu.RUnlock()
		if n > defaultMaxInvalid {
			b.Fatalf("invalid cache exceeded cap %d: got %d", defaultMaxInvalid, n)
		}
		b.ReportMetric(float64(n), "neg_entries")
	})

	b.Run("tzcache/Parallel_Asia_Shanghai", func(b *testing.B) {
		c := newCache(defaultMaxValid, defaultMaxInvalid, defaultMaxKeyLen, time.LoadLocation)
		_, _ = c.Load("Asia/Shanghai")
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				loc, err := c.Load("Asia/Shanghai")
				if err != nil || loc == nil {
					panic(fmt.Sprintf("unexpected error: %v", err))
				}
			}
		})
	})
}
