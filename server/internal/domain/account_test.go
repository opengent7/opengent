package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestValidateNewPassword(t *testing.T) {
	cases := []struct {
		name, password, current string
		want                    error
	}{
		{"too short", "short", "", ErrPasswordTooShort},
		{"min length", strings.Repeat("a", MinPasswordLength), "", nil},
		{"multibyte counted as characters", strings.Repeat("密", MinPasswordLength), "", nil},
		{"too long", strings.Repeat("a", MaxPasswordLength+1), "", ErrPasswordTooLong},
		{"unchanged", "same-password-1", "same-password-1", ErrPasswordUnchanged},
		{"changed", "new-password-12", "old-password-12", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateNewPassword(tc.password, tc.current); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRefreshReuseIsTheft(t *testing.T) {
	revoked := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	grace := 30 * time.Second
	if RefreshReuseIsTheft(revoked, revoked.Add(grace), grace) {
		t.Fatal("reuse within grace must not be treated as theft")
	}
	if !RefreshReuseIsTheft(revoked, revoked.Add(grace+time.Second), grace) {
		t.Fatal("reuse after grace must be treated as theft")
	}
}
