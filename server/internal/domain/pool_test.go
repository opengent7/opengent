package domain

import "testing"

func TestValidatePoolTarget(t *testing.T) {
	cases := []struct {
		typ, mode string
		ok        bool
	}{
		{"docker", "agent", true},
		{"docker", "", true},
		{"kubernetes", "agent", true},
		{"kubernetes", "api", false},
		{"ssh", "agent", false},
		{"sandbox", "", false},
	}
	for _, c := range cases {
		if got := ValidatePoolTarget(c.typ, c.mode) == nil; got != c.ok {
			t.Errorf("ValidatePoolTarget(%q, %q) ok = %v, want %v", c.typ, c.mode, got, c.ok)
		}
	}
}

func TestPoolSandboxLevel(t *testing.T) {
	for in, want := range map[string]string{"standard": "gvisor", "": "gvisor", "gvisor": "gvisor", "kata": "kata"} {
		if got := PoolSandboxLevel(in); got != want {
			t.Errorf("PoolSandboxLevel(%q) = %q, want %q", in, got, want)
		}
	}
}
