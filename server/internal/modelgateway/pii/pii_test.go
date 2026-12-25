package pii

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestPIIMaskAndRestoreRules(t *testing.T) {
	reg := NewRegistry(16)
	s1 := reg.NewSession("tnt_a")
	defer s1.Clear()

	input := "Email alice@corp.example, phone 13812345678, id 11010519491231002X, ssn 123-45-6789, card 4532-0151-1283-0366, key sk-1234567890abcdefghij1234"
	masked, changed := MaskText(input, s1)
	if !changed {
		t.Fatalf("expected PII to be masked")
	}
	for _, secret := range []string{"alice@corp.example", "13812345678", "11010519491231002X", "123-45-6789", "4532-0151-1283-0366", "sk-1234567890abcdefghij1234"} {
		if strings.Contains(masked, secret) {
			t.Fatalf("masked text still contains %q: %s", secret, masked)
		}
	}
	if got := RestoreText(masked, s1); got != input {
		t.Fatalf("round-trip mismatch:\n got: %s\nwant: %s", got, input)
	}

	s2 := reg.NewSession("tnt_a")
	defer s2.Clear()
	masked2, _ := MaskText(input, s2)
	if masked2 != masked {
		t.Fatalf("same tenant must produce stable placeholders:\n turn1: %s\n turn2: %s", masked, masked2)
	}

	sOther := reg.NewSession("tnt_b")
	defer sOther.Clear()
	maskedOther, _ := MaskText(input, sOther)
	if maskedOther == masked {
		t.Fatalf("different tenants must not share HMAC placeholders")
	}

	safe := "timestamp 1700000000123, bad card 4532-0151-1283-0367, bad id 110105194912310021, bad ssn 000-12-3456"
	if out, c := MaskText(safe, s1); c || out != safe {
		t.Fatalf("false positive on invalid checksums: %q", out)
	}
}

func TestMaskRequestBodySkipsHistoricalThinkingBlocks(t *testing.T) {
	reg := NewRegistry(8)
	sess := reg.NewSession("tnt_think")
	defer sess.Clear()

	req := `{
		"model":"claude",
		"messages":[
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"My private thought about alice@corp.example","signature":"sig_123"},
				{"type":"text","text":"Contact alice@corp.example"}
			]},
			{"role":"user","content":"Reply to alice@corp.example"}
		]
	}`
	masked, changed := MaskRequestBodyWithConfig(wire.Anthropic, []byte(req), sess, DefaultConfig())
	if !changed {
		t.Fatalf("expected request body to be masked")
	}
	var parsed struct {
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(masked, &parsed); err != nil {
		t.Fatal(err)
	}
	blocks := parsed.Messages[0].Content.([]any)
	thinking := blocks[0].(map[string]any)["thinking"].(string)
	text := blocks[1].(map[string]any)["text"].(string)
	if !strings.Contains(thinking, "alice@corp.example") {
		t.Fatalf("historical thinking block must NOT be modified: %q", thinking)
	}
	if strings.Contains(text, "alice@corp.example") || !strings.Contains(text, placeholderPrefix) {
		t.Fatalf("assistant text block must be masked: %q", text)
	}
	userText := parsed.Messages[1].Content.(string)
	if strings.Contains(userText, "alice@corp.example") || !strings.Contains(userText, placeholderPrefix) {
		t.Fatalf("user text must be masked: %q", userText)
	}
}

func TestResponseWriterRestoresSplitSSEPlaceholder(t *testing.T) {
	reg := NewRegistry(8)
	sess := reg.NewSession("tnt_sse")
	defer sess.Clear()

	_, _ = MaskText("alice@corp.example", sess)
	var placeholder string
	for k := range sess.orig {
		placeholder = k
	}

	parts := []string{
		"Hello ",
		placeholder[:5],
		placeholder[5:12],
		placeholder[12:20],
		placeholder[20:] + "!",
	}
	rec := httptest.NewRecorder()
	rw := NewResponseWriter(rec, wire.Anthropic, sess)
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.WriteHeader(http.StatusOK)
	for _, p := range parts {
		ev := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":" + mustJSON(p) + "}}\n\n"
		if _, err := rw.Write([]byte(ev)); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = rw.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	if err := rw.Finish(); err != nil {
		t.Fatal(err)
	}

	body := rec.Body.String()
	if strings.Contains(body, placeholderPrefix) {
		t.Fatalf("placeholder leaked to client: %s", body)
	}
	if !strings.Contains(body, "alice@corp.example") {
		t.Fatalf("expected restored email in client SSE stream: %s", body)
	}
}

func TestResponseWriterRestoresNonStreamingJSON(t *testing.T) {
	reg := NewRegistry(8)
	sess := reg.NewSession("tnt_json")
	defer sess.Clear()

	masked, _ := MaskText("Contact alice@corp.example", sess)
	rec := httptest.NewRecorder()
	rw := NewResponseWriter(rec, wire.Chat, sess)
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(http.StatusOK)
	_, _ = rw.Write([]byte(`{"id":"c1","choices":[{"message":{"content":` + mustJSON(masked) + `}}]}`))
	if err := rw.Finish(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.Body.String(), "Contact alice@corp.example") {
		t.Fatalf("expected restored JSON body, got %s", rec.Body.String())
	}
}

func TestResponseWriterCommitsSafeMediaType(t *testing.T) {
	sess := NewRegistry(4).NewSession("tnt_media")
	defer sess.Clear()
	token, _ := MaskText("alice@corp.example", sess)
	const markup = "<script>example()</script>"
	const stream = "text/event-stream; charset=utf-8"
	for _, tc := range []struct {
		name     string
		sess     *Session
		upstream string
		chunks   []string
		wantType string
	}{
		{"implicit header", nil, "", []string{markup}, "application/json"},
		{"passthrough", nil, "text/html", []string{markup}, "application/json"},
		{"header only", nil, "image/svg+xml", nil, "application/json"},
		{"invalid JSON", sess, "text/html; charset=utf-8", []string{markup}, "application/json"},
		{"restored JSON", sess, "application/json", []string{`{"text":"` + token + markup + `"}`}, "application/json"},
		{"oversized JSON", sess, "application/xhtml+xml", []string{strings.Repeat("x", maxRestoreJSON), markup}, "application/json"},
		{"SSE", sess, "TEXT/EVENT-STREAM; charset=iso-8859-1", []string{"event: test\n", "data: " + markup + "\n\n", ": comment\ndata: {broken}\n\n"}, stream},
		{"oversized SSE", sess, "text/event-stream; malformed", []string{"data: " + strings.Repeat("x", maxRestoreSSELine), markup, "\r\n\r\n"}, stream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			rec.Code = 0
			rw := NewResponseWriter(rec, wire.Chat, tc.sess)
			wantStream := tc.wantType == stream
			wantStatus := http.StatusOK
			if tc.upstream != "" {
				wantStatus = http.StatusAccepted
				rw.Header().Set("Content-Type", tc.upstream)
				rw.Header().Add("Content-Type", "text/html")
				rw.WriteHeader(wantStatus)
				if committed := rec.Code != 0; committed != wantStream {
					t.Fatalf("unexpected status immediately after WriteHeader: %d", rec.Code)
				}
				rw.Flush()
				if rec.Flushed != wantStream {
					t.Fatalf("unexpected flush before body: %v", rec.Flushed)
				}
			}
			total := 0
			controller := http.NewResponseController(rw)
			for _, chunk := range tc.chunks {
				if n, err := rw.Write([]byte(chunk)); err != nil || n != len(chunk) {
					t.Fatalf("write = %d, %v", n, err)
				}
				rec.Flushed = false
				if err := controller.Flush(); err != nil || rec.Flushed != wantStream {
					t.Fatalf("downstream flush = %v, error = %v", rec.Flushed, err)
				}
				total += len(chunk)
				wantCommitted := wantStream || tc.sess == nil || total > maxRestoreJSON
				if committed := rec.Code != 0; committed != wantCommitted {
					t.Fatalf("unexpected status after %d bytes: %d", total, rec.Code)
				}
				completeEvent := strings.HasSuffix(chunk, "\n\n") || strings.HasSuffix(chunk, "\r\n\r\n")
				if wantCommitted && (!wantStream || completeEvent) && rec.Body.Len() != total {
					t.Fatalf("before Finish wrote %d of %d bytes", rec.Body.Len(), total)
				}
			}
			if err := rw.Finish(); err != nil {
				t.Fatal(err)
			}
			res := rec.Result()
			defer func() { _ = res.Body.Close() }()
			if ct := res.Header.Values("Content-Type"); len(ct) != 1 || ct[0] != tc.wantType || res.Header.Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("unsafe committed headers: %v", res.Header)
			}
			want := strings.ReplaceAll(strings.Join(tc.chunks, ""), token, "alice@corp.example")
			if res.StatusCode != wantStatus || rec.Body.String() != want {
				t.Errorf("status = %d, response length = %d, want %d bytes", res.StatusCode, rec.Body.Len(), len(want))
			}
		})
	}
}

type disconnectedWriter struct {
	*httptest.ResponseRecorder
	writes int
}

func (w *disconnectedWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, io.ErrClosedPipe
}

func (w *disconnectedWriter) FlushError() error { return io.ErrClosedPipe }

func TestResponseWriterDownstreamErrors(t *testing.T) {
	sess := NewRegistry(4).NewSession("tnt_disconnect")
	defer sess.Clear()
	MaskText("alice@corp.example", sess)
	w := &disconnectedWriter{ResponseRecorder: httptest.NewRecorder()}
	rw := NewResponseWriter(w, wire.Chat, sess)
	if _, err := rw.Write([]byte("{")); err != nil {
		t.Fatal(err)
	}
	if err := rw.FlushError(); err != nil || w.Flushed {
		t.Fatalf("buffered JSON flush = %v, error = %v", w.Flushed, err)
	}
	n, err := rw.Write(make([]byte, maxRestoreJSON))
	if !errors.Is(err, io.ErrClosedPipe) || n != 0 || w.writes != 1 {
		t.Fatalf("buffer spill = %d, %v, downstream writes = %d", n, err, w.writes)
	}

	rw = NewResponseWriter(&disconnectedWriter{ResponseRecorder: httptest.NewRecorder()}, wire.Chat, sess)
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.WriteHeader(http.StatusOK)
	if err := rw.FlushError(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("SSE flush = %v", err)
	}
}

func TestRegistryBoundsMaxTenants(t *testing.T) {
	reg := NewRegistry(4)
	for i := 0; i < 10; i++ {
		_ = reg.Key(strings.Repeat("t", i+1))
	}
	if len(reg.keys) != 4 {
		t.Fatalf("expected registry capped at 4 tenants, got %d", len(reg.keys))
	}
}

func TestMaskRequestBodyFoldedKeys(t *testing.T) {
	reg := NewRegistry(4)
	sess := reg.NewSession("tnt_fold")
	defer sess.Clear()

	body := `{"model":"claude-5","MESSAGES":[{"role":"user","CONTENT":"Contact alice@fold.example now"}]}`
	masked, changed := MaskRequestBodyWithConfig(wire.Anthropic, []byte(body), sess, DefaultConfig())
	if !changed || strings.Contains(string(masked), "alice@fold.example") || !strings.Contains(string(masked), "__OG_PII_EMAIL_") {
		t.Fatalf("folded keys bypassed PII masking: changed=%v out=%s", changed, masked)
	}
}

func TestMaskRequestBodyUnicodeEscapedPIINoFalseNegative(t *testing.T) {
	reg := NewRegistry(4)
	cases := []struct {
		name   string
		body   string
		secret string
		prefix string
	}{
		{
			name:   "unicode escaped at-sign in email",
			body:   `{"model":"claude-5","messages":[{"role":"user","content":"Contact alice\u0040corp.example"}]}`,
			secret: "alice@corp.example",
			prefix: "__OG_PII_EMAIL_",
		},
		{
			name:   "unicode escaped hyphen in secret",
			body:   `{"model":"claude-5","messages":[{"role":"user","content":"Key sk\u002d1234567890abcdefghij1234"}]}`,
			secret: "sk-1234567890abcdefghij1234",
			prefix: "__OG_PII_SECRET_",
		},
		{
			name:   "unicode escaped digit in phone",
			body:   `{"model":"claude-5","messages":[{"role":"user","content":"Call \u00313812345678"}]}`,
			secret: "13812345678",
			prefix: "__OG_PII_CN_PHONE_",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := reg.NewSession("tnt_esc")
			defer sess.Clear()
			masked, changed := MaskRequestBodyWithConfig(wire.Anthropic, []byte(tc.body), sess, DefaultConfig())
			if !changed || strings.Contains(string(masked), tc.secret) || !strings.Contains(string(masked), tc.prefix) {
				t.Fatalf("escaped PII bypassed prefilter: changed=%v out=%s", changed, masked)
			}
			if restored := string(restoreJSONBody(masked, sess)); !strings.Contains(restored, tc.secret) {
				t.Fatalf("restore failed for %q: %s", tc.secret, restored)
			}
		})
	}
}

func TestMaskRequestBodyConflictingTypeAliasesDeterministic(t *testing.T) {
	reg := NewRegistry(4)
	anthropicPayload := `{"model":"claude-5","messages":[{"role":"user","content":[{"type":"text","TYPE":"thinking","Type":"thinking","text":"secret sk-1234567890abcdefghij1234 alice@corp.example"}]}]}`
	responsesPayload := `{"model":"gpt-5","input":[{"type":"function_call","TYPE":"reasoning","Type":"message","arguments":"{\"email\":\"alice@corp.example\"}"},{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"reply to alice@corp.example"}]}]}`
	for i := range 100 {
		sess := reg.NewSession("tnt_det")
		maskedA, chgA := MaskRequestBodyWithConfig(wire.Anthropic, []byte(anthropicPayload), sess, DefaultConfig())
		if !chgA || strings.Contains(string(maskedA), "alice@corp.example") || strings.Contains(string(maskedA), "sk-1234567890abcdefghij1234") {
			sess.Clear()
			t.Fatalf("iteration %d: conflicting Anthropic type aliases bypassed PII masking: %s", i, maskedA)
		}
		maskedR, chgR := MaskRequestBodyWithConfig(wire.Responses, []byte(responsesPayload), sess, DefaultConfig())
		if !chgR || strings.Contains(string(maskedR), "alice@corp.example") {
			sess.Clear()
			t.Fatalf("iteration %d: conflicting Responses type aliases or array output bypassed PII masking: %s", i, maskedR)
		}
		sess.Clear()
	}
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestPIIFailClosedBeyondMaxSessionEntries(t *testing.T) {
	reg := NewRegistry(4)
	sess := reg.NewSession("tnt_cap")
	defer sess.Clear()

	var sb strings.Builder
	for i := range maxSessionEntries + 25 {
		sb.WriteString("user")
		sb.WriteString(strings.Repeat("0", 4))
		sb.WriteString(string(rune('a' + (i/26)%26)))
		sb.WriteString(string(rune('a' + i%26)))
		sb.WriteString(strings.Repeat("x", (i/676)+1))
		sb.WriteString("@corp.example ")
	}
	target := "overflow-secret-alice@corp.example"
	sb.WriteString(target)

	masked, changed := MaskText(sb.String(), sess)
	if !changed {
		t.Fatalf("expected masking to occur")
	}
	if strings.Contains(masked, target) {
		t.Fatalf("PII beyond maxSessionEntries leaked in plaintext")
	}
	if len(sess.orig) != maxSessionEntries {
		t.Fatalf("session restore map exceeded cap: got %d want %d", len(sess.orig), maxSessionEntries)
	}
}

func TestPIIFakePlaceholderPrefixDoesNotBypassMasking(t *testing.T) {
	reg := NewRegistry(4)
	sess := reg.NewSession("tnt_fake")
	defer sess.Clear()

	cases := []struct {
		in   string
		leak string
	}{
		{"__OG_PII_alice@corp.example", "alice@corp.example"},
		{"__OG_PII_EMAIL_000000000000__alice@corp.example", "alice@corp.example"},
		{"sk-__OG_PII_12345678901234567890", "12345678901234567890"},
	}
	for _, tc := range cases {
		masked, changed := MaskText(tc.in, sess)
		if !changed || strings.Contains(masked, tc.leak) {
			t.Fatalf("fake placeholder prefix bypassed masking on %q -> %q", tc.in, masked)
		}
		if got := RestoreText(masked, sess); got != tc.in {
			t.Fatalf("round-trip failed on %q -> %q -> %q", tc.in, masked, got)
		}
	}
}

func TestResponseWriterSSEBoundsAndCROnly(t *testing.T) {
	reg := NewRegistry(4)
	sess := reg.NewSession("tnt_sse_bounds")
	defer sess.Clear()
	maskedEmail, _ := MaskText("alice@corp.example", sess)

	rec := httptest.NewRecorder()
	rw := NewResponseWriter(rec, wire.Chat, sess)
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.WriteHeader(http.StatusOK)
	payload := `data: {"choices":[{"index":0,"delta":{"content":"` + maskedEmail + `"}}]}` + "\r\r"
	if _, err := rw.Write([]byte(payload)); err != nil {
		t.Fatalf("write CR-only SSE: %v", err)
	}
	if err := rw.Finish(); err != nil {
		t.Fatalf("finish CR-only SSE: %v", err)
	}
	if !strings.Contains(rec.Body.String(), "alice@corp.example") {
		t.Fatalf("CR-only SSE failed to restore placeholder: %q", rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	rw2 := NewResponseWriter(rec2, wire.Anthropic, sess)
	rw2.Header().Set("Content-Type", "text/event-stream")
	rw2.WriteHeader(http.StatusOK)
	for i := range maxHeldStreams + 50 {
		line := `data: {"type":"content_block_delta","index":` + strconv.Itoa(i) + `,"delta":{"type":"text_delta","text":"hi"}}` + "\n\n"
		if _, err := rw2.Write([]byte(line)); err != nil {
			t.Fatalf("write block %d: %v", i, err)
		}
	}
	if len(rw2.streams) > maxHeldStreams {
		t.Fatalf("rw.streams exceeded maxHeldStreams: got %d > %d", len(rw2.streams), maxHeldStreams)
	}
	if err := rw2.Finish(); err != nil {
		t.Fatalf("finish bounded streams: %v", err)
	}
	if len(rw2.streams) != 0 {
		t.Fatalf("expected streams cleared after Finish, got %d", len(rw2.streams))
	}
}

func FuzzPIIMaskAndRestore(f *testing.F) {
	f.Add("email alice@example.com phone 13812345678 id 11010519491231002X")
	f.Add("__OG_PII_FAKE_000000000000__ and real bob@corp.io")
	f.Add("")
	reg := NewRegistry(4)
	f.Fuzz(func(t *testing.T, in string) {
		if len(in) > 16<<10 {
			in = in[:16<<10]
		}
		sess := reg.NewSession("tnt_fuzz")
		defer sess.Clear()
		masked, _ := MaskText(in, sess)
		restored := RestoreText(masked, sess)
		if restored != in {
			t.Fatalf("lossy round-trip on %q -> %q -> %q", in, masked, restored)
		}
	})
}
