package pii

import (
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// Bijection proof: RestoreText(MaskText(s)) == s across all PII classes, boundary text, and random combinations.
func TestInvariantPIIMaskRestoreBijection(t *testing.T) {
	reg := NewRegistry(16)
	fragments := []string{
		"alice@corp.example",
		"ops+AKIA1234567890ABCDEF@company.com",
		"sk-1234567890abcdefghij1234",
		"AKIA1234567890ABCDEF",
		"ghp_1234567890abcdefghijklmnopqrstuvwxyz",
		"glpat-1234567890abcdefghij",
		"11010519491231002X",
		"13812345678",
		"123-45-6789",
		"4111-1111-1111-1111",
		"4532 0151 1283 0366",
		"3782-822463-10005",
		"__OG_PII_",
		"__OG_PII_x",
		"__OG_PII_FAKE_000000000000__",
		"__OG_PII_FAKE_000000000000__@company.com",
		" is mine ",
		" 中文测试 ",
		"\n\t",
		"-",
		"/",
		"\"",
		", ",
	}

	rng := rand.New(rand.NewPCG(20261207, 1001)) //nolint:gosec // deterministic PRNG for invariant test
	for i := range 500 {
		var sb strings.Builder
		parts := 1 + rng.IntN(12)
		for range parts {
			sb.WriteString(fragments[rng.IntN(len(fragments))])
		}
		orig := sb.String()
		sess := reg.NewSession("tnt_bij")
		masked, _ := MaskText(orig, sess)
		for tok, val := range sess.orig {
			for otherTok := range sess.orig {
				if strings.Contains(val, otherTok) {
					sess.Clear()
					t.Fatalf("iter %d: nested session placeholder stored: %q -> %q (contains %q)", i, tok, val, otherTok)
				}
			}
		}
		restored := RestoreText(masked, sess)
		sess.Clear()
		if restored != orig {
			t.Fatalf("iter %d: bijection violated:\n orig:     %q\n masked:   %q\n restored: %q", i, orig, masked, restored)
		}
	}
}

// MG-1 zero-leakage proof: valid credit cards followed by words/punctuation/delimiters are always masked.
func TestInvariantCreditCardBeforeWordZeroLeakage(t *testing.T) {
	reg := NewRegistry(8)
	cards := []string{
		"4111-1111-1111-1111",
		"4111 1111 1111 1111",
		"4111111111111111",
		"4532-0151-1283-0366",
		"5500-0000-0000-0004",
		"3782-822463-10005",
		"6011-1111-1111-1117",
		"4000-0000-0000-6",        // 13-digit Visa Luhn valid
		"4111-1111-1111-1111-003", // 19-digit Visa Luhn valid
	}
	suffixes := []string{
		" is mine",
		" next",
		"-foo",
		":bar",
		"/baz",
		".",
		",",
		"\n",
		")",
		"\"",
		" 卡号",
		" 123",
		" 08/29",
		"",
	}
	for _, card := range cards {
		if !validCard(card) {
			t.Fatalf("test fixture card %q failed validCard", card)
		}
		for _, suffix := range suffixes {
			input := "Card " + card + suffix
			sess := reg.NewSession("tnt_card")
			masked, changed := MaskText(input, sess)
			if !changed || strings.Contains(masked, card) || !strings.Contains(masked, "__OG_PII_CARD_") {
				sess.Clear()
				t.Fatalf("credit card leaked on %q -> %q (changed=%v)", input, masked, changed)
			}
			if got := RestoreText(masked, sess); got != input {
				sess.Clear()
				t.Fatalf("round-trip failed on %q -> %q -> %q", input, masked, got)
			}
			sess.Clear()
		}
	}
}

// MG-2 proof: secret-inside-email masks cleanly without nested placeholders and restores identically;
// RestoreText also handles nested sessions cleanly and terminates on cyclic sessions.
func TestInvariantNestedSecretInEmailBijection(t *testing.T) {
	reg := NewRegistry(8)
	cases := []struct {
		name  string
		input string
		leaks []string
	}{
		{
			name:  "mg2-aws-key-in-plus-email",
			input: "ops+AKIA1234567890ABCDEF@company.com",
			leaks: []string{"AKIA1234567890ABCDEF", "@company.com", "ops+"},
		},
		{
			name:  "aws-key-direct-email",
			input: "AKIA1234567890ABCDEF@company.com",
			leaks: []string{"AKIA1234567890ABCDEF", "@company.com"},
		},
		{
			name:  "openai-key-in-email",
			input: "dev+sk-1234567890abcdefghij1234@corp.io",
			leaks: []string{"sk-1234567890abcdefghij1234", "@corp.io"},
		},
		{
			name:  "github-pat-in-email",
			input: "ci+ghp_1234567890abcdefghijklmnopqrstuvwxyz@git.example",
			leaks: []string{"ghp_1234567890abcdefghijklmnopqrstuvwxyz", "@git.example"},
		},
		{
			name:  "gitlab-pat-in-email",
			input: "ops+glpat-1234567890abcdefghij@gitlab.example",
			leaks: []string{"glpat-1234567890abcdefghij", "@gitlab.example"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := reg.NewSession("tnt_nested")
			defer sess.Clear()

			masked, changed := MaskText(tc.input, sess)
			if !changed {
				t.Fatalf("expected %q to be masked", tc.input)
			}
			for _, leak := range tc.leaks {
				if strings.Contains(masked, leak) {
					t.Fatalf("masked %q still leaked %q", masked, leak)
				}
			}
			for tok, val := range sess.orig {
				if strings.Contains(val, placeholderPrefix) {
					t.Fatalf("nested placeholder in session map: %q -> %q", tok, val)
				}
			}
			// Single-pass restoration must completely restore the original string.
			once, _ := restoreTextOnce(masked, sess)
			if once != tc.input {
				t.Fatalf("single-pass restore incomplete: got %q want %q", once, tc.input)
			}
			if got := RestoreText(masked, sess); got != tc.input {
				t.Fatalf("RestoreText mismatch: got %q want %q", got, tc.input)
			}
		})
	}

	// Pre-existing placeholder inside an email must not be double-masked.
	t.Run("existing-placeholder-not-double-masked", func(t *testing.T) {
		sess := reg.NewSession("tnt_pre")
		defer sess.Clear()
		tok, _ := MaskText("AKIA1234567890ABCDEF", sess)
		withEmail := "ops+" + tok + "@company.com"
		out, changed := MaskText(withEmail, sess)
		if changed || out != withEmail {
			t.Fatalf("expected existing placeholder inside email not to be re-masked: changed=%v out=%q", changed, out)
		}
		if got := RestoreText(out, sess); got != "ops+AKIA1234567890ABCDEF@company.com" {
			t.Fatalf("restore failed: got %q", got)
		}
	})

	// White-box test: RestoreText resolves multi-layer nesting and terminates on cycles.
	t.Run("restore-nested-and-cyclic-sessions-terminate", func(t *testing.T) {
		nested := &Session{orig: map[string]string{
			"__OG_PII_EMAIL_000000000001__":  "ops+__OG_PII_SECRET_000000000002__@company.com",
			"__OG_PII_SECRET_000000000002__": "AKIA1234567890ABCDEF",
		}}
		if got := RestoreText("__OG_PII_EMAIL_000000000001__", nested); got != "ops+AKIA1234567890ABCDEF@company.com" {
			t.Fatalf("nested session restore failed: got %q", got)
		}

		cyclic := &Session{orig: map[string]string{
			"__OG_PII_A_000000000001__": "__OG_PII_B_000000000002__",
			"__OG_PII_B_000000000002__": "__OG_PII_A_000000000001__",
			"__OG_PII_C_000000000003__": "__OG_PII_C_000000000003__",
		}}
		_ = RestoreText("__OG_PII_A_000000000001__ __OG_PII_C_000000000003__", cyclic)
	})
}

// MG-4 proof: 3-protocol field coverage including Anthropic document.source.data and Responses custom_tool_call.input / object tool_search_call.arguments.
func TestInvariantThreeProtocolFieldCoverage(t *testing.T) {
	reg := NewRegistry(8)

	t.Run("anthropic-document-source-data-and-thinking-preservation", func(t *testing.T) {
		sess := reg.NewSession("tnt_ant_cov")
		defer sess.Clear()
		req := `{
			"model":"claude-5",
			"system":"System contact sys@corp.example",
			"messages":[
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"Keep secret think@corp.example untouched","signature":"sig_1"},
					{"type":"tool_use","id":"tu_1","name":"search","input":{"query":"Find tool@corp.example"}}
				]},
				{"role":"user","content":[
					{"type":"document","source":{"type":"text","media_type":"text/plain","data":"Document secret doc@corp.example and Card 4111-1111-1111-1111 is mine"}},
					{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}},
					{"type":"document","source":{"type":"content","content":[{"type":"text","text":"Content doc nested@corp.example"}]}},
					{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}},
					{"type":"tool_result","tool_use_id":"tu_1","content":[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"Tool doc resdoc@corp.example"}}]}
				]}
			]
		}`
		masked, changed := MaskRequestBody(wire.Anthropic, []byte(req), sess)
		if !changed {
			t.Fatal("expected Anthropic request to be masked")
		}
		s := string(masked)
		for _, secret := range []string{"sys@corp.example", "tool@corp.example", "doc@corp.example", "4111-1111-1111-1111", "nested@corp.example", "resdoc@corp.example"} {
			if strings.Contains(s, secret) {
				t.Fatalf("Anthropic masked body leaked %q: %s", secret, s)
			}
		}
		for _, preserved := range []string{"think@corp.example", "JVBERi0xLjQK", "iVBORw0KGgo="} {
			if !strings.Contains(s, preserved) {
				t.Fatalf("Anthropic masked body corrupted preserved field %q: %s", preserved, s)
			}
		}
		restored := string(restoreJSONBody(masked, sess))
		for _, orig := range []string{"sys@corp.example", "tool@corp.example", "doc@corp.example", "4111-1111-1111-1111", "nested@corp.example", "resdoc@corp.example"} {
			if !strings.Contains(restored, orig) {
				t.Fatalf("restoreJSONBody lost %q: %s", orig, restored)
			}
		}
	})

	t.Run("chat-content-and-tool-calls", func(t *testing.T) {
		sess := reg.NewSession("tnt_chat_cov")
		defer sess.Clear()
		req := `{
			"model":"gpt-4o",
			"messages":[
				{"role":"user","content":[{"type":"text","text":"Email chat@corp.example"}]},
				{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"send","arguments":"{\"to\":\"arg@corp.example\",\"card\":\"4111-1111-1111-1111 is valid\"}"}}]}
			]
		}`
		masked, changed := MaskRequestBody(wire.Chat, []byte(req), sess)
		if !changed {
			t.Fatal("expected Chat request to be masked")
		}
		s := string(masked)
		for _, secret := range []string{"chat@corp.example", "arg@corp.example", "4111-1111-1111-1111"} {
			if strings.Contains(s, secret) {
				t.Fatalf("Chat masked body leaked %q: %s", secret, s)
			}
		}
		restored := string(restoreJSONBody(masked, sess))
		for _, orig := range []string{"chat@corp.example", "arg@corp.example", "4111-1111-1111-1111"} {
			if !strings.Contains(restored, orig) {
				t.Fatalf("Chat restoreJSONBody lost %q: %s", orig, restored)
			}
		}
	})

	t.Run("responses-custom-tool-call-input-and-object-arguments", func(t *testing.T) {
		sess := reg.NewSession("tnt_resp_cov")
		defer sess.Clear()
		req := `{
			"model":"gpt-5",
			"instructions":"Instr instr@corp.example",
			"input":[
				{"type":"reasoning","summary":[{"type":"summary_text","text":"Keep reason@corp.example"}]},
				{"type":"message","role":"user","content":[{"type":"input_text","text":"Msg msg@corp.example"}]},
				{"type":"function_call","call_id":"fc1","name":"lookup","arguments":"{\"email\":\"fc@corp.example\"}"},
				{"type":"tool_search_call","call_id":"ts1","arguments":{"query":"find objarg@corp.example","filters":["nested@corp.example"]}},
				{"type":"custom_tool_call","call_id":"ct1","name":"apply_patch","input":"echo custom@corp.example && echo 4111-1111-1111-1111 ok"},
				{"type":"custom_tool_call_output","call_id":"ct1","output":"Out out@corp.example"}
			]
		}`
		masked, changed := MaskRequestBody(wire.Responses, []byte(req), sess)
		if !changed {
			t.Fatal("expected Responses request to be masked")
		}
		s := string(masked)
		for _, secret := range []string{"instr@corp.example", "msg@corp.example", "fc@corp.example", "objarg@corp.example", "nested@corp.example", "custom@corp.example", "4111-1111-1111-1111", "out@corp.example"} {
			if strings.Contains(s, secret) {
				t.Fatalf("Responses masked body leaked %q: %s", secret, s)
			}
		}
		if !strings.Contains(s, "reason@corp.example") {
			t.Fatalf("Responses reasoning item must remain untouched: %s", s)
		}
		restored := string(restoreJSONBody(masked, sess))
		for _, orig := range []string{"instr@corp.example", "msg@corp.example", "fc@corp.example", "objarg@corp.example", "nested@corp.example", "custom@corp.example", "4111-1111-1111-1111", "out@corp.example"} {
			if !strings.Contains(restored, orig) {
				t.Fatalf("Responses restoreJSONBody lost %q: %s", orig, restored)
			}
		}
	})
}

// Exhaustive chunk-invariance proof for streamReplacer across all chunk sizes 1..len(s).
func TestInvariantStreamReplacerChunkInvariance(t *testing.T) {
	reg := NewRegistry(8)
	sess := reg.NewSession("tnt_stream_rep")
	defer sess.Clear()

	tokEmail, _ := MaskText("alice@corp.example", sess)
	tokKey, _ := MaskText("AKIA1234567890ABCDEF", sess)

	inputs := []string{
		"Hello " + tokEmail + "!",
		tokEmail + tokKey + tokEmail,
		`{"prefix":"__OG_PII_x"}`,
		`{"email":"` + tokEmail + `","prefix":"__OG_PII_x"}`,
		"__OG_PII___OG_PII_" + tokEmail + "__OG_PII_",
		"__OG_PII_" + strings.Repeat("a", 30) + tokEmail,
		"__OG_PII_" + strings.Repeat("a", 39) + tokEmail,
		"__OG_PII_" + strings.Repeat("a", 40) + tokEmail,
		"__OG_PII_ab__" + tokEmail[2:],
		"trailing _",
		"trailing __OG_PII",
	}

	for _, in := range inputs {
		want := RestoreText(in, sess)
		for chunkSize := 1; chunkSize <= len(in); chunkSize++ {
			rep := streamReplacer{sess: sess}
			var got strings.Builder
			for off := 0; off < len(in); off += chunkSize {
				got.WriteString(rep.push(in[off:min(off+chunkSize, len(in))]))
			}
			got.WriteString(rep.flush())
			if got.String() != want {
				t.Fatalf("chunk=%d in=%q:\n got: %q\nwant: %q", chunkSize, in, got.String(), want)
			}
		}
	}
}

// MG-3 proof: streaming chunk-invariance, valid SSE event framing, intact JSON tool arguments,
// multi-choice / parallel tool calls, Responses done events, and case-insensitive Content-Type.
func TestInvariantStreamingResponseWriterAllProtocols(t *testing.T) {
	reg := NewRegistry(8)

	runStream := func(proto wire.Protocol, ct string, sess *Session, raw string, chunkSize int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, proto, sess)
		rw.Header().Set("Content-Type", ct)
		rw.WriteHeader(http.StatusOK)
		b := []byte(raw)
		for off := 0; off < len(b); off += chunkSize {
			if _, err := rw.Write(b[off:min(off+chunkSize, len(b))]); err != nil {
				t.Fatalf("Write(chunk=%d) error: %v", chunkSize, err)
			}
		}
		if err := rw.Finish(); err != nil {
			t.Fatalf("Finish(chunk=%d) error: %v", chunkSize, err)
		}
		return rec.Body.String()
	}

	t.Run("anthropic-framing-and-intact-tool-json", func(t *testing.T) {
		sess := reg.NewSession("tnt_sse_ant")
		defer sess.Clear()
		tok, _ := MaskText("alice@corp.example", sess)

		var raw strings.Builder
		emit := func(ev string, payload any) {
			b, _ := json.Marshal(payload)
			raw.WriteString("event: " + ev + "\ndata: " + string(b) + "\n\n")
		}
		emit("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1"}})
		emit("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		for _, part := range []string{"Hi ", tok[:7], tok[7:18], tok[18:], " __OG_PII_x"} {
			emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": part}})
		}
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		emit("content_block_start", map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "tool_use", "id": "tu_1", "name": "lookup", "input": map[string]any{}}})
		for _, pj := range []string{`{"email":"`, tok[:10], tok[10:], `","prefix":"`, `__OG_PII_x`, `"}`} {
			emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": pj}})
		}
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 1})
		emit("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}})
		emit("message_stop", map[string]any{"type": "message_stop"})

		stream := raw.String()
		var refOut string
		for _, cs := range []int{1, 3, 7, 29, len(stream)} {
			out := runStream(wire.Anthropic, "TEXT/EVENT-STREAM; charset=UTF-8", sess, stream, cs)
			if cs == 1 {
				refOut = out
			} else if out != refOut {
				t.Fatalf("anthropic chunk=%d diverged from chunk=1:\n got: %s\nwant: %s", cs, out, refOut)
			}
			if strings.Contains(out, tok) {
				t.Fatalf("anthropic chunk=%d leaked placeholder %q: %s", cs, tok, out)
			}
			var gotText, gotJSON strings.Builder
			err := wire.ReadSSE(strings.NewReader(out), func(ev, data string) error {
				var m map[string]any
				if err := json.Unmarshal([]byte(data), &m); err != nil {
					t.Fatalf("invalid JSON in SSE event %q: %v (%s)", ev, err, data)
				}
				typ, _ := m["type"].(string)
				if ev != typ {
					t.Fatalf("SSE event header mismatch: event=%q vs payload type=%q (%s)", ev, typ, data)
				}
				if typ == "content_block_delta" {
					d := m["delta"].(map[string]any)
					switch d["type"] {
					case "text_delta":
						gotText.WriteString(d["text"].(string))
					case "input_json_delta":
						gotJSON.WriteString(d["partial_json"].(string))
					}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("ReadSSE error: %v", err)
			}
			if want := "Hi alice@corp.example __OG_PII_x"; gotText.String() != want {
				t.Fatalf("chunk=%d text=%q want %q", cs, gotText.String(), want)
			}
			var parsedArgs map[string]string
			if err := json.Unmarshal([]byte(gotJSON.String()), &parsedArgs); err != nil {
				t.Fatalf("chunk=%d truncated/invalid tool JSON %q: %v", cs, gotJSON.String(), err)
			}
			if parsedArgs["email"] != "alice@corp.example" || parsedArgs["prefix"] != "__OG_PII_x" {
				t.Fatalf("chunk=%d tool args=%+v", cs, parsedArgs)
			}
		}
	})

	t.Run("chat-multi-choice-and-parallel-tool-calls", func(t *testing.T) {
		sess := reg.NewSession("tnt_sse_chat")
		defer sess.Clear()
		tokA, _ := MaskText("alice@corp.example", sess)
		tokB, _ := MaskText("bob@corp.example", sess)

		var raw strings.Builder
		emit := func(payload any) {
			b, _ := json.Marshal(payload)
			raw.WriteString("data: " + string(b) + "\n\n")
		}
		// Interleave choice 0 text, choice 1 text, and choice 0 parallel tool_calls[0] & tool_calls[1].
		emit(map[string]any{"id": "c1", "choices": []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "A:" + tokA[:9]}},
			map[string]any{"index": 1, "delta": map[string]any{"role": "assistant", "content": "B:" + tokB[:11]}},
		}})
		emit(map[string]any{"id": "c1", "choices": []any{
			map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{
				map[string]any{"index": 0, "id": "call_0", "type": "function", "function": map[string]any{"name": "f0", "arguments": `{"a":"` + tokA[:8]}},
				map[string]any{"index": 1, "id": "call_1", "type": "function", "function": map[string]any{"name": "f1", "arguments": `{"b":"` + tokB[:8]}},
			}}},
		}})
		emit(map[string]any{"id": "c1", "choices": []any{
			map[string]any{"index": 0, "delta": map[string]any{"content": tokA[9:] + " _"}},
			map[string]any{"index": 1, "delta": map[string]any{"content": tokB[11:] + " end_"}, "finish_reason": "stop"},
		}})
		emit(map[string]any{"id": "c1", "choices": []any{
			map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{
				map[string]any{"index": 0, "function": map[string]any{"arguments": tokA[8:] + `","prefix":"__OG_PII_x`}},
				map[string]any{"index": 1, "function": map[string]any{"arguments": tokB[8:] + `","prefix":"__OG_PII_y`}},
			}}},
		}})
		emit(map[string]any{"id": "c1", "choices": []any{
			map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{
				map[string]any{"index": 0, "function": map[string]any{"arguments": `"}`}},
				map[string]any{"index": 1, "function": map[string]any{"arguments": `"}`}},
			}}},
		}})
		emit(map[string]any{"id": "c1", "choices": []any{
			map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"},
		}})
		raw.WriteString("data: [DONE]\n\n")

		stream := raw.String()
		var refOut string
		for _, cs := range []int{1, 5, 19, len(stream)} {
			out := runStream(wire.Chat, "Text/Event-Stream", sess, stream, cs)
			if cs == 1 {
				refOut = out
			} else if out != refOut {
				t.Fatalf("chat chunk=%d diverged from chunk=1", cs)
			}
			if strings.Contains(out, tokA) || strings.Contains(out, tokB) {
				t.Fatalf("chat chunk=%d leaked placeholder: %s", cs, out)
			}
			texts := map[int]*strings.Builder{}
			args := map[int]*strings.Builder{}
			names := map[int]string{}
			sawDone := false
			err := wire.ReadSSE(strings.NewReader(out), func(_, data string) error {
				if data == "[DONE]" {
					sawDone = true
					return nil
				}
				var m map[string]any
				if err := json.Unmarshal([]byte(data), &m); err != nil {
					t.Fatalf("invalid JSON in chat chunk: %v (%s)", err, data)
				}
				for _, cr := range m["choices"].([]any) {
					c := cr.(map[string]any)
					idx := int(c["index"].(float64))
					d, _ := c["delta"].(map[string]any)
					if s, ok := d["content"].(string); ok && s != "" {
						if texts[idx] == nil {
							texts[idx] = &strings.Builder{}
						}
						_, _ = texts[idx].WriteString(s)
					}
					if tcs, ok := d["tool_calls"].([]any); ok {
						for _, tcr := range tcs {
							tc := tcr.(map[string]any)
							ti := int(tc["index"].(float64))
							fn, _ := tc["function"].(map[string]any)
							if nm, ok := fn["name"].(string); ok && nm != "" {
								names[ti] += nm
							}
							if a, ok := fn["arguments"].(string); ok && a != "" {
								if args[ti] == nil {
									args[ti] = &strings.Builder{}
								}
								_, _ = args[ti].WriteString(a)
							}
						}
					}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("ReadSSE error: %v", err)
			}
			if !sawDone {
				t.Fatalf("chunk=%d missing [DONE]", cs)
			}
			if texts[0].String() != "A:alice@corp.example _" {
				t.Fatalf("chunk=%d choice 0 text=%q", cs, texts[0].String())
			}
			if texts[1].String() != "B:bob@corp.example end_" {
				t.Fatalf("chunk=%d choice 1 text=%q", cs, texts[1].String())
			}
			if names[0] != "f0" || names[1] != "f1" {
				t.Fatalf("chunk=%d duplicated or lost tool names: %+v", cs, names)
			}
			var a0, a1 map[string]string
			if err := json.Unmarshal([]byte(args[0].String()), &a0); err != nil {
				t.Fatalf("chunk=%d tool 0 invalid JSON %q: %v", cs, args[0].String(), err)
			}
			if err := json.Unmarshal([]byte(args[1].String()), &a1); err != nil {
				t.Fatalf("chunk=%d tool 1 invalid JSON %q: %v", cs, args[1].String(), err)
			}
			if a0["a"] != "alice@corp.example" || a0["prefix"] != "__OG_PII_x" {
				t.Fatalf("chunk=%d tool 0 args=%+v", cs, a0)
			}
			if a1["b"] != "bob@corp.example" || a1["prefix"] != "__OG_PII_y" {
				t.Fatalf("chunk=%d tool 1 args=%+v", cs, a1)
			}
		}
	})

	t.Run("responses-done-events-and-intact-tool-json", func(t *testing.T) {
		sess := reg.NewSession("tnt_sse_resp")
		defer sess.Clear()
		tok, _ := MaskText("alice@corp.example", sess)

		var raw strings.Builder
		emit := func(ev string, payload any) {
			b, _ := json.Marshal(payload)
			raw.WriteString("event: " + ev + "\ndata: " + string(b) + "\n\n")
		}
		emit("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "output_index": 0, "content_index": 0, "delta": "Hello " + tok[:10]})
		emit("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "output_index": 0, "content_index": 0, "delta": tok[10:] + " __OG_PII_x"})
		emit("response.output_text.done", map[string]any{"type": "response.output_text.done", "output_index": 0, "content_index": 0, "text": "Hello " + tok + " __OG_PII_x"})
		emit("response.content_part.done", map[string]any{"type": "response.content_part.done", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "Hello " + tok + " __OG_PII_x"}})
		emit("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 0, "item": map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": "Hello " + tok + " __OG_PII_x"}}}})

		emit("response.function_call_arguments.delta", map[string]any{"type": "response.function_call_arguments.delta", "output_index": 1, "delta": `{"email":"` + tok[:12]})
		emit("response.function_call_arguments.delta", map[string]any{"type": "response.function_call_arguments.delta", "output_index": 1, "delta": tok[12:] + `","prefix":"__OG_PII_x"}`})
		emit("response.function_call_arguments.done", map[string]any{"type": "response.function_call_arguments.done", "output_index": 1, "arguments": `{"email":"` + tok + `","prefix":"__OG_PII_x"}`})
		emit("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 1, "item": map[string]any{"type": "function_call", "call_id": "c1", "arguments": `{"email":"` + tok + `","prefix":"__OG_PII_x"}`}})
		emit("response.completed", map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_1", "output": []any{map[string]any{"type": "function_call", "arguments": `{"email":"` + tok + `"}`}}}})

		stream := raw.String()
		var refOut string
		for _, cs := range []int{1, 4, 17, len(stream)} {
			out := runStream(wire.Responses, "TEXT/EVENT-STREAM", sess, stream, cs)
			if cs == 1 {
				refOut = out
			} else if out != refOut {
				t.Fatalf("responses chunk=%d diverged from chunk=1", cs)
			}
			if strings.Contains(out, tok) {
				t.Fatalf("responses chunk=%d leaked placeholder %q in done/completed events:\n%s", cs, tok, out)
			}
			var gotText, gotArgs strings.Builder
			sawDone := map[string]bool{}
			err := wire.ReadSSE(strings.NewReader(out), func(ev, data string) error {
				var m map[string]any
				if err := json.Unmarshal([]byte(data), &m); err != nil {
					t.Fatalf("invalid JSON in responses SSE %q: %v (%s)", ev, err, data)
				}
				typ, _ := m["type"].(string)
				if ev != typ {
					t.Fatalf("responses SSE event header mismatch: event=%q vs type=%q (%s)", ev, typ, data)
				}
				switch typ {
				case "response.output_text.delta":
					gotText.WriteString(m["delta"].(string))
				case "response.function_call_arguments.delta":
					gotArgs.WriteString(m["delta"].(string))
				case "response.function_call_arguments.done", "response.output_item.done", "response.content_part.done", "response.output_text.done", "response.completed":
					sawDone[typ] = true
					if !strings.Contains(data, "alice@corp.example") {
						t.Fatalf("event %q did not restore email: %s", typ, data)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("ReadSSE error: %v", err)
			}
			for _, wantEv := range []string{"response.output_text.done", "response.content_part.done", "response.function_call_arguments.done", "response.output_item.done", "response.completed"} {
				if !sawDone[wantEv] {
					t.Fatalf("chunk=%d missing %s", cs, wantEv)
				}
			}
			if gotText.String() != "Hello alice@corp.example __OG_PII_x" {
				t.Fatalf("chunk=%d text=%q", cs, gotText.String())
			}
			var parsedArgs map[string]string
			if err := json.Unmarshal([]byte(gotArgs.String()), &parsedArgs); err != nil {
				t.Fatalf("chunk=%d invalid reassembled function_call args %q: %v", cs, gotArgs.String(), err)
			}
			if parsedArgs["email"] != "alice@corp.example" || parsedArgs["prefix"] != "__OG_PII_x" {
				t.Fatalf("chunk=%d args=%+v", cs, parsedArgs)
			}
		}
	})
}
