package policy

import (
	"net/netip"
	"testing"
	"time"
)

func TestMatcherNextExpiryAfterBoundaryMatrix(t *testing.T) {
	var nilM *Matcher
	if !nilM.EarliestExpiry().IsZero() || !nilM.NextExpiryAfter(now).IsZero() || !nilM.NextExpiryAfter(time.Time{}).IsZero() {
		t.Fatal("nil Matcher must return zero expiry")
	}

	noExp := (Policy{Rules: []Rule{
		{Domain: "api.github.com", Action: ActionAllow},
		{CIDR: netip.MustParsePrefix("10.0.0.0/8"), Action: ActionDeny},
	}}).Compile()
	if !noExp.EarliestExpiry().IsZero() || !noExp.NextExpiryAfter(now).IsZero() || !noExp.NextExpiryAfter(time.Time{}).IsZero() {
		t.Fatal("Matcher without expiring rules must return zero expiry")
	}

	t1 := now.Add(10 * time.Second)
	t2 := now.Add(30 * time.Second)
	t3 := now.Add(60 * time.Second)
	tzPlus8 := time.FixedZone("UTC+8", 8*3600)

	rules := []Rule{
		{Domain: "c.example", Action: ActionAllow, ExpiresAt: t3},
		{Domain: "a.example", Action: ActionAllow, ExpiresAt: t1},
		{Domain: "b.example", Action: ActionDeny, ExpiresAt: t2},
		{Domain: "a-dup.example", Action: ActionAllow, ExpiresAt: t1.In(tzPlus8)},
		{Domain: "ignored.example", Action: "invalid-action", ExpiresAt: now.Add(-time.Hour)},
		{Domain: "perm.example", Action: ActionAllow},
	}
	for range 20 {
		rules = append(rules, Rule{Domain: "batch.example", Action: ActionAllow, ExpiresAt: t2})
	}
	m := (Policy{Rules: rules}).Compile()

	if len(m.expiries) != 3 {
		t.Fatalf("deduplicated expiries len = %d, want 3", len(m.expiries))
	}
	if !m.EarliestExpiry().Equal(t1) {
		t.Fatalf("EarliestExpiry = %v, want %v", m.EarliestExpiry(), t1)
	}

	cases := []struct {
		name  string
		after time.Time
		want  time.Time
	}{
		{"zero", time.Time{}, t1},
		{"before_t1", t1.Add(-time.Nanosecond), t1},
		{"at_t1", t1, t2},
		{"at_t1_other_tz", t1.In(tzPlus8), t2},
		{"between_t1_t2", t1.Add(time.Nanosecond), t2},
		{"before_t2", t2.Add(-time.Nanosecond), t2},
		{"at_t2", t2, t3},
		{"between_t2_t3", t2.Add(time.Second), t3},
		{"before_t3", t3.Add(-time.Nanosecond), t3},
		{"at_t3", t3, time.Time{}},
		{"after_t3", t3.Add(time.Hour), time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := m.NextExpiryAfter(tc.after)
			if tc.want.IsZero() {
				if !got.IsZero() {
					t.Fatalf("NextExpiryAfter(%v) = %v, want zero", tc.after, got)
				}
				return
			}
			if !got.Equal(tc.want) {
				t.Fatalf("NextExpiryAfter(%v) = %v, want %v", tc.after, got, tc.want)
			}
		})
	}
}
