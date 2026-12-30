package tzcache

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoadBoundaryMatrixParityWithStdlib(t *testing.T) {
	refTime := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	winterTime := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		tz   string
	}{
		{name: "empty", tz: ""},
		{name: "utc", tz: "UTC"},
		{name: "local", tz: "Local"},
		{name: "los_angeles", tz: "America/Los_Angeles"},
		{name: "shanghai", tz: "Asia/Shanghai"},
		{name: "london", tz: "Europe/London"},
		{name: "etc_gmt_plus_5", tz: "Etc/GMT+5"},
		{name: "longest_real_iana", tz: "America/Argentina/ComodRivadavia"},
		{name: "invalid_mars", tz: "Mars/Olympus"},
		{name: "invalid_slash", tz: "invalid/tz"},
		{name: "path_traversal", tz: "../etc/passwd"},
		{name: "leading_slash", tz: "/etc/passwd"},
		{name: "leading_backslash", tz: `\etc\passwd`},
		{name: "nul_byte", tz: "\x00"},
		{name: "nul_suffix", tz: "Asia/Shanghai\x00"},
		{name: "whitespace", tz: "   "},
		{name: "invalid_len_128", tz: "Invalid/" + strings.Repeat("a", 120)},
		{name: "invalid_len_129", tz: "Invalid/" + strings.Repeat("b", 121)},
		{name: "invalid_len_512", tz: "Invalid/" + strings.Repeat("c", 504)},
	}

	c := newCache(defaultMaxValid, defaultMaxInvalid, defaultMaxKeyLen, time.LoadLocation)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantLoc, wantErr := time.LoadLocation(tc.tz)

			for attempt := range 2 {
				gotLoc, gotErr := c.Load(tc.tz)
				if (gotErr != nil) != (wantErr != nil) {
					t.Fatalf("attempt %d: Load(%q) err=%v, want err=%v", attempt, tc.tz, gotErr, wantErr)
				}
				if wantErr != nil {
					if gotLoc != nil {
						t.Fatalf("attempt %d: Load(%q) returned non-nil loc on error: %v", attempt, tc.tz, gotLoc)
					}
					if gotErr.Error() != wantErr.Error() {
						t.Fatalf("attempt %d: Load(%q) err=%q, want %q", attempt, tc.tz, gotErr.Error(), wantErr.Error())
					}
					continue
				}
				if gotLoc == nil {
					t.Fatalf("attempt %d: Load(%q) returned nil loc", attempt, tc.tz)
				}
				if gotLoc.String() != wantLoc.String() {
					t.Fatalf("attempt %d: Load(%q) loc=%q, want %q", attempt, tc.tz, gotLoc.String(), wantLoc.String())
				}
				if gotLoc.String() == "UTC" && (tc.tz == "" || tc.tz == "UTC") && gotLoc != time.UTC {
					t.Fatalf("attempt %d: Load(%q) must return time.UTC", attempt, tc.tz)
				}
				if tc.tz == "Local" && gotLoc != time.Local {
					t.Fatalf("attempt %d: Load(%q) must return time.Local", attempt, tc.tz)
				}
				for _, ts := range []time.Time{refTime, winterTime} {
					gotZone, gotOff := ts.In(gotLoc).Zone()
					wantZone, wantOff := ts.In(wantLoc).Zone()
					if gotZone != wantZone || gotOff != wantOff {
						t.Fatalf("attempt %d: Load(%q) at %s = (%s,%d), want (%s,%d)",
							attempt, tc.tz, ts.Format(time.RFC3339), gotZone, gotOff, wantZone, wantOff)
					}
				}
			}
		})
	}
}

func TestLoadExportedDefaultCache(t *testing.T) {
	if loc, err := Load(""); err != nil || loc != time.UTC {
		t.Fatalf("Load(\"\") = (%v, %v), want (UTC, nil)", loc, err)
	}
	if loc, err := Load("UTC"); err != nil || loc != time.UTC {
		t.Fatalf("Load(\"UTC\") = (%v, %v), want (UTC, nil)", loc, err)
	}
	if loc, err := Load("Local"); err != nil || loc != time.Local {
		t.Fatalf("Load(\"Local\") = (%v, %v), want (Local, nil)", loc, err)
	}

	loc1, err := Load("America/Los_Angeles")
	if err != nil || loc1.String() != "America/Los_Angeles" {
		t.Fatalf("Load(America/Los_Angeles) = (%v, %v)", loc1, err)
	}
	loc2, err := Load("America/Los_Angeles")
	if err != nil || loc2 != loc1 {
		t.Fatalf("second Load(America/Los_Angeles) did not return cached pointer: %p vs %p, err=%v", loc2, loc1, err)
	}

	err1 := func() error {
		_, err := Load("Mars/Olympus")
		return err
	}()
	if err1 == nil {
		t.Fatal("Load(Mars/Olympus) unexpectedly succeeded")
	}
	if _, err2 := Load("Mars/Olympus"); err2 == nil || err2.Error() != err1.Error() {
		t.Fatalf("cached invalid error = %v, want %v", err2, err1)
	}
}

func TestLoadBypassesCacheForSpecialAndOversizedKeys(t *testing.T) {
	var calls atomic.Int64
	c := newCache(defaultMaxValid, defaultMaxInvalid, defaultMaxKeyLen, func(name string) (*time.Location, error) {
		calls.Add(1)
		return time.LoadLocation(name)
	})

	for range 5 {
		if loc, err := c.Load(""); err != nil || loc != time.UTC {
			t.Fatalf("Load(\"\") = (%v, %v)", loc, err)
		}
		if loc, err := c.Load("UTC"); err != nil || loc != time.UTC {
			t.Fatalf("Load(\"UTC\") = (%v, %v)", loc, err)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("empty/UTC must not call loader, got %d calls", got)
	}

	for range 3 {
		if loc, err := c.Load("Local"); err != nil || loc != time.Local {
			t.Fatalf("Load(\"Local\") = (%v, %v)", loc, err)
		}
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("Local must delegate every call without caching, got %d calls, want 3", got)
	}

	exact128 := "Invalid/" + strings.Repeat("x", defaultMaxKeyLen-len("Invalid/"))
	if len(exact128) != defaultMaxKeyLen {
		t.Fatalf("len(exact128) = %d, want %d", len(exact128), defaultMaxKeyLen)
	}
	for range 3 {
		if _, err := c.Load(exact128); err == nil {
			t.Fatal("expected error for 128-byte invalid key")
		}
	}
	if got := calls.Load(); got != 4 {
		t.Fatalf("128-byte invalid key should cache after 1 load, total calls=%d, want 4", got)
	}

	over128 := "Invalid/" + strings.Repeat("y", defaultMaxKeyLen+1-len("Invalid/"))
	if len(over128) != defaultMaxKeyLen+1 {
		t.Fatalf("len(over128) = %d, want %d", len(over128), defaultMaxKeyLen+1)
	}
	for range 3 {
		if _, err := c.Load(over128); err == nil {
			t.Fatal("expected error for >128-byte invalid key")
		}
	}
	if got := calls.Load(); got != 7 {
		t.Fatalf(">128-byte invalid key must bypass negative cache, total calls=%d, want 7", got)
	}

	c.invalidMu.RLock()
	_, overCached := c.invalid.entries[over128]
	_, exactCached := c.invalid.entries[exact128]
	c.invalidMu.RUnlock()
	if overCached {
		t.Fatal(">128-byte key must not be present in invalid cache")
	}
	if !exactCached {
		t.Fatal("128-byte key must be present in invalid cache")
	}
}

func TestNegativeCacheCapEvictionFIFO(t *testing.T) {
	var calls atomic.Int64
	c := newCache(defaultMaxValid, defaultMaxInvalid, defaultMaxKeyLen, func(name string) (*time.Location, error) {
		calls.Add(1)
		return nil, errors.New("unknown time zone " + name)
	})

	total := defaultMaxInvalid + 64
	for i := range total {
		name := fmt.Sprintf("Invalid/Zone_%04d", i)
		if _, err := c.Load(name); err == nil {
			t.Fatalf("Load(%q) unexpectedly succeeded", name)
		}
	}

	c.invalidMu.RLock()
	entryCount := len(c.invalid.entries)
	orderLen := len(c.invalid.order)
	_, oldestPresent := c.invalid.entries["Invalid/Zone_0000"]
	_, boundaryEvicted := c.invalid.entries[fmt.Sprintf("Invalid/Zone_%04d", 63)]
	_, boundaryRetained := c.invalid.entries[fmt.Sprintf("Invalid/Zone_%04d", 64)]
	_, newestPresent := c.invalid.entries[fmt.Sprintf("Invalid/Zone_%04d", total-1)]
	c.invalidMu.RUnlock()

	if entryCount != defaultMaxInvalid {
		t.Fatalf("invalid entries = %d, want %d", entryCount, defaultMaxInvalid)
	}
	if orderLen != defaultMaxInvalid {
		t.Fatalf("invalid ring len = %d, want %d", orderLen, defaultMaxInvalid)
	}
	if oldestPresent || boundaryEvicted {
		t.Fatalf("oldest entries should have been FIFO-evicted (oldest=%v, idx63=%v)", oldestPresent, boundaryEvicted)
	}
	if !boundaryRetained || !newestPresent {
		t.Fatalf("recent entries should be retained (idx64=%v, newest=%v)", boundaryRetained, newestPresent)
	}

	beforeHits := calls.Load()
	for i := 64; i < total; i++ {
		if _, err := c.Load(fmt.Sprintf("Invalid/Zone_%04d", i)); err == nil {
			t.Fatalf("expected cached error for idx %d", i)
		}
	}
	if calls.Load() != beforeHits {
		t.Fatalf("retained invalid entries triggered %d extra loads", calls.Load()-beforeHits)
	}

	if _, err := c.Load("Invalid/Zone_0000"); err == nil {
		t.Fatal("expected error for reloaded evicted key")
	}
	if calls.Load() != beforeHits+1 {
		t.Fatalf("evicted key did not trigger reload: calls=%d, want %d", calls.Load(), beforeHits+1)
	}
}

func TestValidCacheCapBoundAndFIFOEviction(t *testing.T) {
	t.Run("real_iana_small_cap", func(t *testing.T) {
		var calls atomic.Int64
		c := newCache(4, 4, defaultMaxKeyLen, func(name string) (*time.Location, error) {
			calls.Add(1)
			return time.LoadLocation(name)
		})

		zones := []string{
			"America/Los_Angeles",
			"Asia/Shanghai",
			"Europe/London",
			"Etc/GMT+5",
			"America/New_York",
			"Asia/Tokyo",
		}
		for _, z := range zones {
			loc, err := c.Load(z)
			if err != nil || loc.String() != z {
				t.Fatalf("Load(%q) = (%v, %v)", z, loc, err)
			}
		}

		c.validMu.RLock()
		gotEntries := len(c.valid.entries)
		gotOrder := len(c.valid.order)
		_, firstPresent := c.valid.entries[zones[0]]
		_, secondPresent := c.valid.entries[zones[1]]
		_, thirdPresent := c.valid.entries[zones[2]]
		_, lastPresent := c.valid.entries[zones[5]]
		c.validMu.RUnlock()

		if gotEntries != 4 || gotOrder != 4 {
			t.Fatalf("valid cache len=(%d,%d), want (4,4)", gotEntries, gotOrder)
		}
		if firstPresent || secondPresent {
			t.Fatalf("oldest valid zones should be evicted: z0=%v z1=%v", firstPresent, secondPresent)
		}
		if !thirdPresent || !lastPresent {
			t.Fatalf("newest valid zones should remain cached: z2=%v z5=%v", thirdPresent, lastPresent)
		}
	})

	t.Run("default_1024_cap_bound", func(t *testing.T) {
		c := newCache(defaultMaxValid, defaultMaxInvalid, defaultMaxKeyLen, func(name string) (*time.Location, error) {
			return time.FixedZone(name, 0), nil
		})
		for i := range defaultMaxValid + 176 {
			name := fmt.Sprintf("Synthetic/Zone_%04d", i)
			loc, err := c.Load(name)
			if err != nil || loc.String() != name {
				t.Fatalf("Load(%q) = (%v, %v)", name, loc, err)
			}
		}

		c.validMu.RLock()
		gotEntries := len(c.valid.entries)
		gotOrder := len(c.valid.order)
		c.validMu.RUnlock()

		if gotEntries != defaultMaxValid || gotOrder != defaultMaxValid {
			t.Fatalf("valid cache len=(%d,%d), want (%d,%d)", gotEntries, gotOrder, defaultMaxValid, defaultMaxValid)
		}
	})
}

func TestDefaultCacheNegativeCapBounded(t *testing.T) {
	for i := range defaultMaxInvalid + 80 {
		if _, err := Load(fmt.Sprintf("DefaultCapTest/Invalid_%04d", i)); err == nil {
			t.Fatalf("unexpected success for invalid zone %d", i)
		}
	}

	defaultCache.invalidMu.RLock()
	gotEntries := len(defaultCache.invalid.entries)
	gotOrder := len(defaultCache.invalid.order)
	defaultCache.invalidMu.RUnlock()

	if gotEntries > defaultMaxInvalid || gotOrder > defaultMaxInvalid {
		t.Fatalf("defaultCache invalid cache exceeded cap %d: entries=%d order=%d",
			defaultMaxInvalid, gotEntries, gotOrder)
	}
}

func TestLoadHighConcurrencyStress(t *testing.T) {
	c := newCache(8, 16, defaultMaxKeyLen, time.LoadLocation)
	validZones := []string{
		"", "UTC", "Local",
		"America/Los_Angeles", "Asia/Shanghai", "Europe/London",
		"Etc/GMT+5", "America/New_York", "Asia/Tokyo",
		"Europe/Berlin", "Australia/Sydney", "Pacific/Auckland",
		"Asia/Singapore", "America/Chicago",
	}
	over128 := "Invalid/" + strings.Repeat("z", defaultMaxKeyLen+32)

	const workers = 16
	const iters = 200
	var wg sync.WaitGroup
	errCh := make(chan error, workers)

	for w := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := range iters {
				vz := validZones[(workerID+i)%len(validZones)]
				loc, err := c.Load(vz)
				if err != nil || loc == nil {
					errCh <- fmt.Errorf("valid zone %q failed: loc=%v err=%v", vz, loc, err)
					return
				}

				if _, err := c.Load("Mars/Olympus"); err == nil {
					errCh <- errors.New("repeated invalid zone unexpectedly succeeded")
					return
				}

				evictName := fmt.Sprintf("Flood/W%02d_%04d", workerID, i)
				if _, err := c.Load(evictName); err == nil {
					errCh <- fmt.Errorf("flood invalid zone %q unexpectedly succeeded", evictName)
					return
				}

				if i%20 == 0 {
					if _, err := c.Load(over128); err == nil {
						errCh <- errors.New("oversized invalid zone unexpectedly succeeded")
						return
					}
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	c.validMu.RLock()
	validEntries := len(c.valid.entries)
	validOrder := len(c.valid.order)
	c.validMu.RUnlock()

	c.invalidMu.RLock()
	invalidEntries := len(c.invalid.entries)
	invalidOrder := len(c.invalid.order)
	c.invalidMu.RUnlock()

	if validEntries > 8 || validOrder > 8 {
		t.Fatalf("valid cache exceeded cap 8: entries=%d order=%d", validEntries, validOrder)
	}
	if invalidEntries > 16 || invalidOrder > 16 {
		t.Fatalf("invalid cache exceeded cap 16: entries=%d order=%d", invalidEntries, invalidOrder)
	}
}
