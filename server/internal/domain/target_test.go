package domain

import (
	"testing"
	"time"
)

func TestTargetValidation(t *testing.T) {
	for typ, ok := range map[string]bool{"docker": true, "kubernetes": true, "ssh": false, "lambda": false} {
		if (ValidateTargetType(typ) == nil) != ok {
			t.Errorf("target type %s: want accepted=%v", typ, ok)
		}
	}
	for l, ok := range map[string]bool{"standard": true, "gvisor": true, "kata": true, "runc": false} {
		if (ValidateSandboxLevel(l) == nil) != ok {
			t.Errorf("sandbox %s", l)
		}
	}
	cases := []struct {
		mode string
		ids  []string
		ok   bool
	}{
		{"tenant", nil, true}, {"projects", []string{"p"}, true}, {"projects", nil, false}, {"public", nil, false},
	}
	for _, c := range cases {
		if (ValidateVisibility(c.mode, c.ids) == nil) != c.ok {
			t.Errorf("visibility %s %v", c.mode, c.ids)
		}
	}
}

func TestNodeAndTargetStatus(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	fresh, edge, stale := now.Add(-time.Minute), now.Add(-NodeOfflineGrace), now.Add(-NodeOfflineGrace-time.Second)
	cases := []struct {
		hb   *time.Time
		want string
	}{{nil, NodePending}, {&fresh, NodeReady}, {&edge, NodeReady}, {&stale, NodeNotReady}}
	for _, c := range cases {
		if got := NodeStatus(c.hb, now); got != c.want {
			t.Errorf("heartbeat %v: got %s, want %s", c.hb, got, c.want)
		}
	}
	tcases := []struct {
		nodes []NodeView
		want  string
	}{
		{nil, TargetPending},
		{[]NodeView{{NodeReady, false}}, TargetReady},
		{[]NodeView{{NodeReady, true}, {NodeNotReady, false}}, TargetNotReady},
		{[]NodeView{{NodePending, false}, {NodeReady, false}}, TargetReady},
	}
	for _, c := range tcases {
		if got := TargetStatus(c.nodes); got != c.want {
			t.Errorf("%v: got %s, want %s", c.nodes, got, c.want)
		}
	}
}

func TestAPITargetStatus(t *testing.T) {
	for _, tc := range []struct {
		nodes   string
		healthy bool
		want    string
	}{
		{TargetReady, true, TargetReady},
		{TargetReady, false, TargetNotReady},
		{TargetPending, false, TargetPending},
		{TargetNotReady, true, TargetNotReady},
	} {
		if got := APITargetStatus(tc.nodes, tc.healthy); got != tc.want {
			t.Errorf("APITargetStatus(%s, %v) = %s, want %s", tc.nodes, tc.healthy, got, tc.want)
		}
	}
}
