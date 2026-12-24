package service

import (
	"context"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestParseExpectedContentAccess(t *testing.T) {
	grantID := ids.New(ids.BreakGlassGrant)
	tests := []struct {
		name string
		raw  string
		want string
		bad  bool
	}{
		{name: "absent"},
		{name: "owner", raw: "expected_access=owner", want: "owner"},
		{name: "share", raw: "expected_access=share/" + grantID, want: "share/" + grantID},
		{name: "URL encoded share", raw: "expected_access=share%2F" + grantID, want: "share/" + grantID},
		{name: "uppercase grant", raw: "expected_access=share/" + strings.ToUpper(grantID), bad: true},
		{name: "double encoded", raw: "expected_access=share%252F" + grantID, bad: true},
		{name: "alias duplicate", raw: "expected_access=owner&%65xpected_access=owner", bad: true},
		{name: "extra segment", raw: "expected_access=share/" + grantID + "/", bad: true},
		{name: "space", raw: "expected_access=owner+", bad: true},
		{name: "trailing separator", raw: "expected_access=owner&", bad: true},
		{name: "semicolon", raw: "expected_access=owner;", bad: true},
		{name: "unrelated parameter rejected", raw: "other=value", bad: true},
		{name: "duplicate rejected", raw: "expected_access=owner&expected_access=owner", bad: true},
		{name: "empty parameter rejected", raw: "expected_access=owner&&x=y", bad: true},
		{name: "malformed escape rejected", raw: "expected_access=%zz", bad: true},
		{name: "unknown access rejected", raw: "expected_access=break_glass/" + grantID, bad: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := WithExpectedContentAccessRaw(context.Background(), tt.raw)
			got, err := parseExpectedContentAccess(ctx)
			if tt.bad {
				if err == nil {
					t.Fatalf("parseExpectedContentAccess(%q) succeeded, want rejection", tt.raw)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("parseExpectedContentAccess(%q) = %q, %v, want %q", tt.raw, got, err, tt.want)
			}
		})
	}
}
