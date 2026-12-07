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

func TestIsNewUserTurnMixedBlocksAndSystemNotes(t *testing.T) {
	cases := []struct {
		name  string
		proto wire.Protocol
		body  string
		want  bool
	}{
		{
			name:  "anthropic_mixed_tool_result_and_system_reminder_text",
			proto: wire.Anthropic,
			body:  `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":"ok"},{"type":"text","text":"<system-reminder>keep going</system-reminder>"}]}]}`,
			want:  false,
		},
		{
			name:  "anthropic_pure_user_text",
			proto: wire.Anthropic,
			body:  `{"messages":[{"role":"user","content":[{"type":"text","text":"new prompt"}]}]}`,
			want:  true,
		},
		{
			name:  "chat_tool_followed_by_system_note",
			proto: wire.Chat,
			body:  `{"messages":[{"role":"tool","content":"result"},{"role":"system","content":"note"}]}`,
			want:  false,
		},
		{
			name:  "chat_new_user_message",
			proto: wire.Chat,
			body:  `{"messages":[{"role":"tool","content":"result"},{"role":"user","content":"next question"}]}`,
			want:  true,
		},
		{
			name:  "responses_function_call_output_followed_by_developer_note",
			proto: wire.Responses,
			body:  `{"input":[{"type":"function_call_output","call_id":"1","output":"ok"},{"role":"developer","content":"reminder"}]}`,
			want:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNewUserTurn(tc.proto, []byte(tc.body)); got != tc.want {
				t.Fatalf("IsNewUserTurn(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}
