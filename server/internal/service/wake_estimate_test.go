package service

import "testing"

func TestWakeEstimate(t *testing.T) {
	cases := []struct {
		name    string
		samples []int64
		want    *int
	}{
		{"no samples", nil, nil},
		{"below minimum", []int64{4000000, 6000000}, nil},
		{"odd count median", []int64{9000000, 3000000, 5000000}, intPtr(5)},
		{"even count median rounds up", []int64{3000000, 4000000, 5000000, 6001000}, intPtr(5)},
		{"sub-second rounds up", []int64{100000, 200000, 300000}, intPtr(1)},
		{"even count half-millisecond rounds up", []int64{900000, 1000000, 1001000, 1100000}, intPtr(2)},
		{"just over a second rounds up", []int64{1000001, 1000001, 1000001}, intPtr(2)},
		{"five samples", []int64{1000000, 2000000, 30000000, 4000000, 5000000}, intPtr(4)},
		{"negative samples filtered before median", []int64{-5000000, 2000000, 3000000, 4000000}, intPtr(3)},
		{"insufficient after filtering negatives", []int64{-1, 1000000, 2000000}, nil},
		{"zero duration non-negative", []int64{0, 0, 0}, intPtr(0)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := wakeEstimate(c.samples)
			if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
				t.Fatalf("wakeEstimate(%v) = %v, want %v", c.samples, derefInt(got), derefInt(c.want))
			}
		})
	}
}

func intPtr(v int) *int { return &v }

func derefInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
