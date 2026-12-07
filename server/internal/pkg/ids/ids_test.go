package ids

import (
	"strings"
	"testing"

	"github.com/oklog/ulid/v2"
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

func TestValidMatchesULIDParseStrict(t *testing.T) {
	candidates := []string{
		New(Instance),
		strings.ToUpper(New(Instance)),
		PoolTenant,
		"ins_00000000000000000000000000",
		"ins_7zzzzzzzzzzzzzzzzzzzzzzzzz",
		"ins_7ZZZZZZZZZZZZZZZZZZZZZZZZZ",
		"ins_80000000000000000000000000", // overflow first char > '7'
		"ins_90000000000000000000000000",
		"ins_a0000000000000000000000000",
		"ins_01j9z3k6x8q2w5e7r9t1y3u5i7", // 'i' and 'u' invalid in Crockford Base32
		"ins_0000000000000000000000000i",
		"ins_0000000000000000000000000l",
		"ins_0000000000000000000000000o",
		"ins_0000000000000000000000000u",
		"ins_0000000000000000000000000I",
		"ins_0000000000000000000000000L",
		"ins_0000000000000000000000000O",
		"ins_0000000000000000000000000U",
		"ins_0000000000000000000000000",   // 25 chars
		"ins_000000000000000000000000000", // 27 chars
		"ins_",
		"ins",
		"",
		"ins-00000000000000000000000000",
	}
	for _, s := range candidates {
		kind := Instance
		if strings.HasPrefix(s, "tnt_") {
			kind = Tenant
		}
		got := Valid(kind, s)
		prefix := string(kind) + "_"
		want := false
		if strings.HasPrefix(s, prefix) {
			_, err := ulid.ParseStrict(strings.ToUpper(strings.TrimPrefix(s, prefix)))
			want = err == nil
		}
		if got != want {
			t.Errorf("Valid(%q, %q) = %v, want %v", kind, s, got, want)
		}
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

func BenchmarkValid(b *testing.B) {
	validID := New(Instance)
	b.Run("valid", func(b *testing.B) {
		for b.Loop() {
			if !Valid(Instance, validID) {
				b.Fatal("expected valid")
			}
		}
	})
	b.Run("wrong-prefix", func(b *testing.B) {
		for b.Loop() {
			if Valid(Tenant, validID) {
				b.Fatal("expected invalid")
			}
		}
	})
	b.Run("invalid-ulid", func(b *testing.B) {
		for b.Loop() {
			if Valid(Instance, "ins_01j9z3k6x8q2w5e7r9t1y3u5i!") {
				b.Fatal("expected invalid")
			}
		}
	})
}
