package ids

import (
	"strings"
	"testing"
)

func TestNewAndValid(t *testing.T) {
	id := New(Instance)
	if !strings.HasPrefix(id, "ins_") || len(id) != len("ins_")+26 {
		t.Fatalf("unexpected id %q", id)
	}
	if id != strings.ToLower(id) {
		t.Fatalf("id must be lowercase: %q", id)
	}
	if !Valid(Instance, id) {
		t.Fatalf("Valid(%q) = false", id)
	}
	if Valid(Tenant, id) {
		t.Fatal("instance id must not validate as tenant id")
	}
	if Valid(Instance, "ins_not-a-ulid") {
		t.Fatal("malformed ulid must not validate")
	}
}

func TestUnregisteredKindPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	New(Kind("zzz"))
}

func TestNewIsStrictlyMonotonicWithinSameMillisecond(t *testing.T) {
	prev := New(Operation)
	for i := range 1000 {
		cur := New(Operation)
		if cur <= prev {
			t.Fatalf("id[%d] = %q <= prev %q (must be strictly monotonic)", i, cur, prev)
		}
		prev = cur
	}
}
