package gateway

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
)

func TestMemberLimitsMergeAccountOverrides(t *testing.T) {
	n := func(v int32) *int32 { return &v }
	g := &ModelGateway{AccountLimits: route.Limits{MaxConcurrency: 8, MaxRPM: 120}}
	m := route.Member{ProviderID: "mgw_a", Accounts: []string{"a1", "a2", "a3", "a4"}}
	got := g.memberLimits(m, map[string]domain.AccountLimits{
		"a2": {MaxConcurrency: n(1)},               // only concurrency set: rpm from config
		"a3": {MaxConcurrency: n(0), MaxRPM: n(0)}, // explicitly unlimited
		"a4": {MaxRPM: n(10)},                      // only rpm set
		"zz": {MaxConcurrency: n(2), MaxRPM: n(2)}, // another provider's account: ignored
	})
	if got.Limits != g.AccountLimits {
		t.Fatalf("member default %+v", got.Limits)
	}
	want := map[string]route.Limits{"a2": {MaxConcurrency: 1, MaxRPM: 120}, "a3": {}, "a4": {MaxConcurrency: 8, MaxRPM: 10}}
	if len(got.AccountLimits) != len(want) {
		t.Fatalf("account limits %+v", got.AccountLimits)
	}
	for acct, l := range want {
		if got.AccountLimits[acct] != l {
			t.Errorf("%s: %+v, want %+v", acct, got.AccountLimits[acct], l)
		}
	}
	limits := map[string]route.Limits{}
	for _, c := range route.Candidates([]route.Member{got}, nil) {
		limits[c.AccountID] = c.Limits
	}
	if limits["a1"] != g.AccountLimits || limits["a2"] != want["a2"] || limits["a3"] != want["a3"] {
		t.Fatalf("candidate limits %+v", limits)
	}
	if plain := g.memberLimits(m, nil); plain.AccountLimits != nil || plain.Limits != g.AccountLimits {
		t.Fatalf("no overrides: %+v", plain)
	}
}
