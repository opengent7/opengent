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

func TestValidateTimezoneParity(t *testing.T) {
	cases := []struct {
		name    string
		tz      string
		wantErr bool
	}{
		{name: "empty", tz: "", wantErr: true},
		{name: "local_rejected", tz: "Local", wantErr: true},
		{name: "utc", tz: "UTC", wantErr: false},
		{name: "los_angeles", tz: "America/Los_Angeles", wantErr: false},
		{name: "shanghai", tz: "Asia/Shanghai", wantErr: false},
		{name: "london", tz: "Europe/London", wantErr: false},
		{name: "etc_gmt_plus_5", tz: "Etc/GMT+5", wantErr: false},
		{name: "invalid_mars", tz: "Mars/Olympus", wantErr: true},
		{name: "invalid_tz", tz: "invalid/tz", wantErr: true},
		{name: "path_traversal", tz: "../etc/passwd", wantErr: true},
		{name: "nul_byte", tz: "\x00", wantErr: true},
		{name: "over_128_bytes", tz: "Invalid/" + strings.Repeat("x", 160), wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for attempt := range 2 {
				err := ValidateTimezone(tc.tz)
				if tc.wantErr {
					if !errors.Is(err, ErrInvalidTimezone) {
						t.Fatalf("attempt %d: ValidateTimezone(%q) = %v, want ErrInvalidTimezone", attempt, tc.tz, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("attempt %d: ValidateTimezone(%q) = %v, want nil", attempt, tc.tz, err)
				}
			}
		})
	}
}
