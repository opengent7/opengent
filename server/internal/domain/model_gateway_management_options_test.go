package domain

import (
	"testing"
)

func TestQuotaToUSD(t *testing.T) {
	for _, c := range []struct{ quota, qpu, want string }{
		{"500000", "500000", "1"},
		{"5000", "500000", "0.01"},
		{"1", "500000", "0.000002"},
		{"0", "500000", "0"},
		{"750", "1000.5", "0.749625187406"},
		{"", "500000", ""},
		{"abc", "500000", ""},
		{"100", "", ""},
		{"100", "0", ""},
		{"100", "-1", ""},
		{"100", "x", ""},
	} {
		if got := QuotaToUSD(c.quota, c.qpu); got != c.want {
			t.Errorf("QuotaToUSD(%q, %q) = %q, want %q", c.quota, c.qpu, got, c.want)
		}
	}
	if !costMatches("0.0100", QuotaToUSD("5050", "500000")) || costMatches("0.0100", QuotaToUSD("5200", "500000")) {
		t.Fatal("1 % rule on converted costs")
	}
}
