package translate

import (
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestPrefixHash(t *testing.T) {
	turn1 := `{"model":"m","messages":[{"role":"user","content":"SECRET_FIRST"}]}`
	turn2 := `{"model":"m","messages":[{"role":"user","content":"SECRET_FIRST"},{"role":"assistant","content":"a"},{"role":"user","content":"next"}]}`
	other := `{"model":"m","messages":[{"role":"user","content":"SECRET_OTHER"}]}`
	h1, h2, h3 := PrefixHash(wire.Anthropic, []byte(turn1)), PrefixHash(wire.Chat, []byte(turn2)), PrefixHash(wire.Anthropic, []byte(other))
	if h1 == "" || h1 != h2 || h1 == h3 || len(h1) != 64 || strings.Contains(h1, "SECRET") {
		t.Fatalf("hashes %q %q %q", h1, h2, h3)
	}
	cases := []struct {
		proto wire.Protocol
		body  string
		empty bool
	}{
		{wire.Responses, `{"input":[{"role":"user","content":"SECRET_X"}]}`, false},
		{wire.Responses, `{"input":"SECRET_X"}`, false},
		{wire.Anthropic, `{"messages":[{"role":"assistant","content":"x"}]}`, true},
		{wire.Chat, `not json`, true},
		{wire.Chat, `{"model":"m"}`, true},
	}
	for _, tc := range cases {
		if got := PrefixHash(tc.proto, []byte(tc.body)); (got == "") != tc.empty || strings.Contains(got, "SECRET") {
			t.Fatalf("%s %s: %q", tc.proto, tc.body, got)
		}
	}
}
