package gateway

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestComputeSessionHashIsolationAndRotation(t *testing.T) {
	rootKey := []byte("0123456789abcdef0123456789abcdef")
	h := http.Header{}
	h.Set("X-Claude-Code-Session-Id", "sess-raw-secret-123")
	jan := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	feb := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

	a1 := computeSessionHash(rootKey, "ten_a", "inst_1", h, jan)
	a2 := computeSessionHash(rootKey, "ten_a", "inst_1", h, jan.Add(2*time.Hour))
	b := computeSessionHash(rootKey, "ten_b", "inst_1", h, jan)
	aFeb := computeSessionHash(rootKey, "ten_a", "inst_1", h, feb)

	if !strings.HasPrefix(a1, "sesh_") || len(a1) != 5+32 {
		t.Fatalf("unexpected session_hash format: %q", a1)
	}
	if strings.Contains(a1, "sess-raw") {
		t.Fatalf("session_hash must never echo plaintext header: %q", a1)
	}
	if a1 != a2 {
		t.Fatalf("same tenant/caller/month must produce deterministic hash: %q vs %q", a1, a2)
	}
	if a1 == b {
		t.Fatalf("different tenants must produce distinct session_hash values")
	}
	if a1 == aFeb {
		t.Fatalf("different calendar months must rotate session_hash")
	}
	if got := computeSessionHash(nil, "ten_a", "inst_1", h, jan); got != "" {
		t.Fatalf("missing rootKey must fail closed to empty, got %q", got)
	}
	if got := computeSessionHash(rootKey, "ten_a", "inst_1", http.Header{}, jan); got != "" {
		t.Fatalf("missing session header must return empty, got %q", got)
	}
}

func measureContextSegmentsForTest(proto wire.Protocol, body []byte) (systemBytes, toolsBytes, messagesBytes *int64) {
	if len(body) == 0 {
		return nil, nil, nil
	}
	obj, ok := wire.ParseTopLevelObject(body)
	if !ok {
		return nil, nil, nil
	}
	return measureContextSegmentsFromFields(proto, obj.Src, obj.Fields)
}

func TestMeasureContextSegmentsAcrossProtocols(t *testing.T) {
	cases := []struct {
		name     string
		proto    wire.Protocol
		body     string
		wantSys  bool
		wantTool bool
		wantMsg  bool
	}{
		{
			name:     "anthropic",
			proto:    wire.Anthropic,
			body:     `{"model":"claude","system":"you are helpful","tools":[{"name":"search"}],"messages":[{"role":"user","content":"hi"}]}`,
			wantSys:  true,
			wantTool: true,
			wantMsg:  true,
		},
		{
			name:     "chat_splits_system_and_developer",
			proto:    wire.Chat,
			body:     `{"model":"gpt-4o","tools":[{"type":"function"}],"messages":[{"role":"system","content":"sys"},{"role":"developer","content":"dev"},{"role":"user","content":"hello"}]}`,
			wantSys:  true,
			wantTool: true,
			wantMsg:  true,
		},
		{
			name:     "responses",
			proto:    wire.Responses,
			body:     `{"model":"gpt-5","instructions":"be brief","tools":[{"type":"function"}],"input":[{"role":"user","content":"hello"}]}`,
			wantSys:  true,
			wantTool: true,
			wantMsg:  true,
		},
		{
			name:     "gemini",
			proto:    wire.Gemini,
			body:     `{"systemInstruction":{"parts":[{"text":"sys"}]},"tools":[{"functionDeclarations":[]}],"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			wantSys:  true,
			wantTool: true,
			wantMsg:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sys, tools, msg := measureContextSegmentsForTest(tc.proto, []byte(tc.body))
			if sys == nil || tools == nil || msg == nil {
				t.Fatalf("expected non-nil counts, got sys=%v tools=%v msg=%v", sys, tools, msg)
			}
			if tc.wantSys && *sys <= 0 {
				t.Fatalf("expected system_bytes > 0, got %d", *sys)
			}
			if tc.wantTool && *tools <= 0 {
				t.Fatalf("expected tools_bytes > 0, got %d", *tools)
			}
			if tc.wantMsg && *msg <= 0 {
				t.Fatalf("expected messages_bytes > 0, got %d", *msg)
			}
		})
	}

	sys, tools, msg := measureContextSegmentsForTest(wire.Chat, []byte("not json"))
	if sys != nil || tools != nil || msg != nil {
		t.Fatalf("invalid JSON must return nil segment counts")
	}

	chatBody := `{"model":"gpt-4o","messages":[{"role":"system","content":"a, \"b\", [c]"},{"role":"developer","content":"d"},{"role":"user","content":"u"}]}`
	csys, ctools, cmsg := measureContextSegmentsForTest(wire.Chat, []byte(chatBody))
	wantSys := int64(len(`{"role":"system","content":"a, \"b\", [c]"}`) + len(`{"role":"developer","content":"d"}`))
	wantMsg := int64(len(`{"role":"user","content":"u"}`))
	if csys == nil || *csys != wantSys || ctools == nil || *ctools != 0 || cmsg == nil || *cmsg != wantMsg {
		t.Fatalf("chat split bytes = (%v,%v,%v), want (%d,0,%d)", csys, ctools, cmsg, wantSys, wantMsg)
	}

	if s, m := splitChatMessageBytes([]byte(`[{"role":"system"}, ,{"role":"user"}]`)); s != 0 || m != int64(len(`[{"role":"system"}, ,{"role":"user"}]`)) {
		t.Fatalf("malformed array split = (%d,%d), want fallback to raw length", s, m)
	}

	advChat := `{"model":"gpt-5","messages":[{"content":"big \"escaped\" [payload]","role":"sy\u0073tem"},{"content":"mid dev","role":"dev\u0065loper"},{"content":"user msg","role":"user"}]}`
	asys, _, amsg := measureContextSegmentsForTest(wire.Chat, []byte(advChat))
	wantAdvSys := int64(len(`{"content":"big \"escaped\" [payload]","role":"sy\u0073tem"}`) + len(`{"content":"mid dev","role":"dev\u0065loper"}`))
	wantAdvMsg := int64(len(`{"content":"user msg","role":"user"}`))
	if asys == nil || *asys != wantAdvSys || amsg == nil || *amsg != wantAdvMsg {
		t.Fatalf("adversarial chat split = (%v,%v), want (%d,%d)", asys, amsg, wantAdvSys, wantAdvMsg)
	}
}
