package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestBreakGlassRequestNormalize(t *testing.T) {
	tests := []struct {
		name    string
		in      BreakGlassRequest
		want    int
		wantErr error
	}{
		{"default duration", BreakGlassRequest{Reason: "  investigate a stuck turn  "}, 60, nil},
		{"explicit duration", BreakGlassRequest{Reason: "investigate a stuck turn", DurationMinutes: 15}, 15, nil},
		{"max duration", BreakGlassRequest{Reason: "investigate a stuck turn", DurationMinutes: 240}, 240, nil},
		{"too short reason", BreakGlassRequest{Reason: "  short  "}, 0, ErrBreakGlassReason},
		{"chinese reason counts runes", BreakGlassRequest{Reason: "排查实例中卡住的回合问题"}, 60, nil},
		{"too long reason", BreakGlassRequest{Reason: strings.Repeat("x", 501)}, 0, ErrBreakGlassReason},
		{"too short duration", BreakGlassRequest{Reason: "investigate a stuck turn", DurationMinutes: 14}, 0, ErrBreakGlassDuration},
		{"too long duration", BreakGlassRequest{Reason: "investigate a stuck turn", DurationMinutes: 241}, 0, ErrBreakGlassDuration},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.in.Normalize()
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err == nil && (got.DurationMinutes != tt.want || got.Reason != strings.TrimSpace(tt.in.Reason)) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestSecurityPolicyBreakGlassApproval(t *testing.T) {
	p := DefaultSecurityPolicy()
	if p.BreakGlassApproval != BreakGlassNotify || p.Validate() != nil {
		t.Fatalf("default policy: %+v", p)
	}
	p.BreakGlassApproval = "auto"
	if !errors.Is(p.Validate(), ErrInvalidBreakGlassApproval) {
		t.Fatal("unknown approval mode must be rejected")
	}
	old, err := ParseSecurityPolicy([]byte(`{"min_sandbox_level":"standard"}`))
	if err != nil || old.BreakGlassApproval != BreakGlassNotify {
		t.Fatalf("stored policies without the field default to notify: %+v %v", old, err)
	}
}

func TestShareRequestNormalize(t *testing.T) {
	cases := []struct {
		in      ShareRequest
		wantErr error
		minutes int
	}{
		{ShareRequest{GranteeID: " usr_1 "}, nil, ShareDefaultMinutes},
		{ShareRequest{GranteeID: "usr_1", DurationMinutes: 15}, nil, 15},
		{ShareRequest{GranteeID: "usr_1", DurationMinutes: ShareMaxMinutes}, nil, ShareMaxMinutes},
		{ShareRequest{GranteeID: "usr_1", DurationMinutes: 14}, ErrShareDuration, 0},
		{ShareRequest{GranteeID: "usr_1", DurationMinutes: ShareMaxMinutes + 1}, ErrShareDuration, 0},
		{ShareRequest{GranteeID: "usr_1", Note: strings.Repeat("字", 501)}, ErrShareNote, 0},
	}
	for _, c := range cases {
		got, err := c.in.Normalize()
		if !errors.Is(err, c.wantErr) {
			t.Fatalf("%+v: err %v, want %v", c.in, err, c.wantErr)
		}
		if err == nil && (got.DurationMinutes != c.minutes || got.GranteeID != "usr_1") {
			t.Fatalf("%+v: got %+v", c.in, got)
		}
	}
}
