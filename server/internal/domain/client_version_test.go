package domain

import (
	"strings"
	"testing"
)

func TestClientVersionEvidenceRoundTrip(t *testing.T) {
	for _, raw := range []string{"", "  ", "v1", "rt-1.2.3-rc.2+build.42", "1.2.0", "0.0.5"} {
		e := ParseClientVersionEvidence(raw)
		if err := e.Validate(); err != nil {
			t.Fatalf("Validate(%q): %v", raw, err)
		}
		decoded, err := DecodeClientVersionEvidence(e.State, e.MarshalParts())
		if err != nil || decoded != e {
			t.Fatalf("round trip %q: %#v %v", raw, decoded, err)
		}
	}
	if got := ParseClientVersionEvidence("rt-1.2.3-rc.2+build.42").Parts; got != [4]string{"1", "2", "3", "rc.2"} {
		t.Fatalf("unexpected precedence evidence: %#v", got)
	}
}

func TestClientVersionEvidenceInputAndMinimumMatrix(t *testing.T) {
	cases := []struct {
		raw, minimum, state string
		meets               bool
	}{
		{"", "2.0.0", "absent", true},
		{"1.9.9", "2.0.0", "valid", false},
		{"2.0.0-rc.2", "2.0.0-rc.1", "valid", true},
		{"2.0.0-rc.2", "2.0.0", "valid", false},
		{"1.2.3+private-build", "1.2.3", "valid", true},
		{"v", "", "invalid", false},
		{"1.2.3,2.0.0", "2.0.0", "invalid", false},
	}
	for _, tc := range cases {
		e := ParseClientVersionEvidence(tc.raw)
		if e.State != tc.state {
			t.Errorf("Parse(%q).State = %q, want %q", tc.raw, e.State, tc.state)
			continue
		}
		meets, err := e.MeetsMinimum(tc.minimum)
		if tc.state == "invalid" {
			if err == nil || meets {
				t.Errorf("invalid version %q must fail", tc.raw)
			}
			continue
		}
		if err != nil || meets != tc.meets {
			t.Errorf("MeetsMinimum(%q,%q)=(%v,%v)", tc.raw, tc.minimum, meets, err)
		}
	}
}

func TestClientVersionEvidenceDecodeRejectsMalformedParts(t *testing.T) {
	bad := [][]byte{nil, []byte("null"), []byte("[\"1\",\"2\",null,\"\"]"), []byte("[\"1\",\"2\",\"3\"]"), []byte("[\"01\",\"2\",\"3\",\"\"]"), []byte("[\"1\",\"2\",\"3\",\"rc..1\"]"), []byte("[\"1\",\"2\",\"3\",\"01\"]")}
	for _, raw := range bad {
		if _, err := DecodeClientVersionEvidence("valid", raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, state := range []string{"", "unknown", "absent", "invalid"} {
		if _, err := DecodeClientVersionEvidence(state, []byte("null")); err == nil {
			t.Errorf("accepted state %q with JSON null", state)
		}
	}
	if _, err := DecodeClientVersionEvidence("absent", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeClientVersionEvidence("valid", []byte("{\"0\":\"1\"}")); err == nil {
		t.Fatal("accepted object")
	}
}

func TestClientVersionEvidencePreservesMaxInputBoundary(t *testing.T) {
	raw := "1-" + strings.Repeat("a", 254)
	if len(raw) != 256 {
		t.Fatalf("test setup length %d", len(raw))
	}
	if got := ParseClientVersionEvidence(raw); got.State != "valid" || got.Validate() != nil {
		t.Fatalf("valid expanded evidence rejected: %#v", got)
	}
	tooLong := "1-" + strings.Repeat("a", 255)
	if got := ParseClientVersionEvidence(tooLong); got.State != "invalid" {
		t.Fatalf("overlong version accepted: %#v", got)
	}
}
