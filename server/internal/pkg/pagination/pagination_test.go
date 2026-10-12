package pagination

import "testing"

func TestRoundTrip(t *testing.T) {
	c := Cursor{CreatedAt: "2026-10-10T00:00:00Z", ID: "ins_01"}
	got, err := Decode(Encode(c))
	if err != nil || *got != c {
		t.Fatalf("got %+v, %v", got, err)
	}
	if first, err := Decode(""); err != nil || first != nil {
		t.Fatalf("empty token: %+v, %v", first, err)
	}
	if _, err := Decode("not-base64!"); err == nil {
		t.Fatal("expected error for malformed token")
	}
}

func TestPageSize(t *testing.T) {
	for in, want := range map[int]int{0: DefaultPageSize, -1: DefaultPageSize, 10: 10, 1000: MaxPageSize} {
		if got := PageSize(in); got != want {
			t.Errorf("PageSize(%d) = %d, want %d", in, got, want)
		}
	}
}
