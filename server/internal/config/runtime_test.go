package config

import (
	"os"
	"testing"
)

func TestHasExplicitGOMEMLIMIT(t *testing.T) {
	t.Run("unset", func(t *testing.T) {
		t.Setenv("GOMEMLIMIT", "")
		if err := os.Unsetenv("GOMEMLIMIT"); err != nil {
			t.Fatal(err)
		}
		if HasExplicitGOMEMLIMIT() {
			t.Fatalf("HasExplicitGOMEMLIMIT() = true, want false when unset")
		}
	})

	cases := []struct {
		name string
		val  string
		want bool
	}{
		{name: "empty", val: "", want: false},
		{name: "off", val: "off", want: true},
		{name: "max int64", val: "9223372036854775807", want: true},
		{name: "byte limit", val: "100MiB", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOMEMLIMIT", tc.val)
			if got := HasExplicitGOMEMLIMIT(); got != tc.want {
				t.Fatalf("HasExplicitGOMEMLIMIT() with %q = %v, want %v", tc.val, got, tc.want)
			}
		})
	}
}
