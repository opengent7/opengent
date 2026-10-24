package domain

import (
	"strings"
	"testing"
	"time"
)

func TestContinuationHash(t *testing.T) {
	h := ContinuationHash("resp_abc")
	if len(h) != 64 || strings.ToLower(h) != h || strings.Contains(h, "resp_abc") {
		t.Fatalf("hash %q", h)
	}
	if ContinuationHash("resp_abc") != h || ContinuationHash("resp_abd") == h {
		t.Fatal("the hash must be deterministic and distinguish IDs")
	}
	if ContinuationRef("resp_abc") != "sha256:"+h || ContinuationRef("") != "" {
		t.Fatalf("ref %q", ContinuationRef("resp_abc"))
	}
}

func TestValidResponseID(t *testing.T) {
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"resp_68af0a1b2c3d", true},
		{"", false},
		{strings.Repeat("r", 256), true},
		{"resp_" + strings.Repeat("A", 420), true}, // a relay's 425-character ID
		{strings.Repeat("r", MaxResponseIDLen), true},
		{strings.Repeat("r", MaxResponseIDLen+1), false},
		{"resp 1", false},
		{"resp_\n1", false},
		{"resp_\x00", false},
		{"resp_\xff", false},
	} {
		if got := ValidResponseID(tc.id); got != tc.want {
			t.Errorf("ValidResponseID(%q) = %v, want %v", tc.id, got, tc.want)
		}
	}
}

func TestContinuationTTL(t *testing.T) {
	for _, tc := range []struct {
		ttl  time.Duration
		want bool
	}{
		{DefaultContinuationTTL, true},
		{MinContinuationTTL, true},
		{MaxContinuationTTL, true},
		{MinContinuationTTL - time.Second, false},
		{MaxContinuationTTL + time.Second, false},
		{0, false},
	} {
		if got := ValidContinuationTTL(tc.ttl); got != tc.want {
			t.Errorf("ValidContinuationTTL(%s) = %v, want %v", tc.ttl, got, tc.want)
		}
	}
	created := time.Date(2026, 10, 25, 8, 0, 0, 0, time.FixedZone("CST", 8*3600))
	exp := ContinuationExpiry(created, time.Hour)
	if exp.Location() != time.UTC || !exp.Equal(created.Add(time.Hour)) {
		t.Fatalf("expiry %v", exp)
	}
	if !ContinuationLive(exp, exp.Add(-time.Nanosecond)) || ContinuationLive(exp, exp) || ContinuationLive(exp, exp.Add(time.Second)) {
		t.Fatal("a binding is live strictly before its expiry")
	}
}
