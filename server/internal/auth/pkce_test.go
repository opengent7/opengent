package auth

import (
	"strings"
	"testing"
)

func TestVerifyPKCE(t *testing.T) {
	// RFC 7636 附录 B 的示例。
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if !VerifyPKCE(challenge, verifier) {
		t.Fatal("RFC 7636 example must verify")
	}
	for _, tc := range []struct{ name, challenge, verifier string }{
		{"other verifier", challenge, strings.Repeat("a", 43)},
		{"plain challenge", verifier, verifier},
		{"short verifier", challenge, "abc"},
		{"bad characters", challenge, strings.Repeat("a", 42) + " "},
	} {
		if VerifyPKCE(tc.challenge, tc.verifier) {
			t.Errorf("%s: must not verify", tc.name)
		}
	}
}

func TestValidPKCEValue(t *testing.T) {
	for v, want := range map[string]bool{
		strings.Repeat("a", 43):       true,
		strings.Repeat("a", 128):      true,
		strings.Repeat("a", 42):       false,
		strings.Repeat("a", 129):      false,
		strings.Repeat("a", 42) + "+": false,
		strings.Repeat("-._~", 11):    true,
	} {
		if got := ValidPKCEValue(v); got != want {
			t.Errorf("%q: got %v, want %v", v, got, want)
		}
	}
}
