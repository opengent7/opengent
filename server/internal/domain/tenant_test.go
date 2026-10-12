package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeName(t *testing.T) {
	cases := []struct {
		in, want string
		err      error
	}{
		{"  Acme  ", "Acme", nil},
		{"   ", "", ErrInvalidName},
		{strings.Repeat("名", MaxNameLength), strings.Repeat("名", MaxNameLength), nil},
		{strings.Repeat("a", MaxNameLength+1), "", ErrInvalidName},
	}
	for _, tc := range cases {
		got, err := NormalizeName(tc.in)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("NormalizeName(%q) = %q, %v", tc.in, got, err)
		}
	}
}

func TestValidateLocaleAndTimezone(t *testing.T) {
	for _, l := range []string{"zh-CN", "en-US"} {
		if err := ValidateLocale(l); err != nil {
			t.Errorf("%s: %v", l, err)
		}
	}
	if !errors.Is(ValidateLocale("fr-FR"), ErrInvalidLocale) {
		t.Error("fr-FR must be rejected")
	}
	for tz, ok := range map[string]bool{"Asia/Shanghai": true, "UTC": true, "Mars/Base": false, "Local": false, "": false} {
		if got := ValidateTimezone(tz) == nil; got != ok {
			t.Errorf("timezone %q: valid=%v, want %v", tz, got, ok)
		}
	}
	if ValidateDescription(strings.Repeat("a", MaxDescriptionLength+1)) == nil {
		t.Error("long description must be rejected")
	}
}
