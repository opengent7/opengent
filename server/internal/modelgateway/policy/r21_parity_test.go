package policy

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func mustScanTopFields(t *testing.T, body []byte) []wire.TopLevelField {
	t.Helper()
	obj, ok := wire.ParseTopLevelObject(body)
	if !ok {
		t.Fatalf("ParseTopLevelObject failed for %s", string(body))
	}
	return obj.Fields
}

func TestR21GeminiDeferredNormalizationParity(t *testing.T) {
	cases := []struct {
		name              string
		body              string
		wantMessageChars  int
		wantLastUserText  string
		wantHasOuterSnake bool
	}{
		{
			name: "camelCase-only multi-key response with whitespace does not normalize",
			body: `{"systemInstruction":{"parts":[{"text":"sys"}]},"contents":[` +
				`{"role":"user","parts":[{"functionResponse":{"name":"readFile","response":{ "b" : 2 , "a" : 1 }}}]},` +
				`{"role":"user","parts":[{"text":"hi"}]}]}`,
			wantMessageChars:  3 + len(`{ "b" : 2 , "a" : 1 }`) + 2,
			wantLastUserText:  "hi",
			wantHasOuterSnake: false,
		},
		{
			name: "outer snake_case system_instruction triggers deferred normalization",
			body: `{"system_instruction":{"parts":[{"text":"sys"}]},"contents":[` +
				`{"role":"user","parts":[{"functionResponse":{"name":"readFile","response":{ "b" : 2 , "a" : 1 }}}]},` +
				`{"role":"user","parts":[{"text":"hi"}]}]}`,
			wantMessageChars:  3 + len(`{"a":1,"b":2}`) + 2,
			wantLastUserText:  "hi",
			wantHasOuterSnake: true,
		},
		{
			name: "outer snake_case function_response triggers deferred normalization of sole output object",
			body: `{"contents":[` +
				`{"role":"user","parts":[{"function_response":{"name":"readFile","response":{"output":{ "z" : 1 , "a" : [ 1 , 2 ] }}}}]},` +
				`{"role":"user","parts":[{"text":"done"}]}]}`,
			wantMessageChars:  len(`{"a":[1,2],"z":1}`) + 4,
			wantLastUserText:  "done",
			wantHasOuterSnake: true,
		},
		{
			name: "camelCase sole error object keeps raw length",
			body: `{"contents":[` +
				`{"role":"user","parts":[{"functionResponse":{"name":"readFile","response":{"error":{ "msg" : "boom" }}}}]},` +
				`{"role":"user","parts":[{"text":"fix"}]}]}`,
			wantMessageChars:  len(`{ "msg" : "boom" }`) + 3,
			wantLastUserText:  "fix",
			wantHasOuterSnake: false,
		},
		{
			name: "outer snake_case sole error object normalizes via deferred span",
			body: `{"generation_config":{"temperature":0.1},"contents":[` +
				`{"role":"user","parts":[{"functionResponse":{"name":"readFile","response":{"error":{ "msg" : "boom" }}}}]},` +
				`{"role":"user","parts":[{"text":"fix"}]}]}`,
			wantMessageChars:  len(`{"msg":"boom"}`) + 3,
			wantLastUserText:  "fix",
			wantHasOuterSnake: true,
		},
		{
			name: "case-alias RESPONSE snake key triggers deferred exact response in another turn",
			body: `{"contents":[` +
				`{"role":"user","parts":[{"functionResponse":{"name":"f1","RESPONSE":{"foo_bar": 1}}}]},` +
				`{"role":"user","parts":[{"functionResponse":{"name":"f2","response":{ "b" : 2 , "a" : 1 }}}]},` +
				`{"role":"user","parts":[{"text":"ok"}]}]}`,
			wantMessageChars:  len(`{"fooBar":1}`) + len(`{"a":1,"b":2}`) + 2,
			wantLastUserText:  "ok",
			wantHasOuterSnake: true,
		},
		{
			name: "duplicate RESPONSE with snake key and exact response normalizes via outer snake key",
			body: `{"contents":[` +
				`{"role":"user","parts":[{"functionResponse":{"name":"f1","RESPONSE":{"foo_bar": 1},"response":{ "k" : 1 }}}]},` +
				`{"role":"user","parts":[{"text":"ok"}]}]}`,
			wantMessageChars:  len(`{"k":1}`) + 2,
			wantLastUserText:  "ok",
			wantHasOuterSnake: true,
		},
		{
			name: "duplicate RESPONSE camelCase and exact response preserves raw length",
			body: `{"contents":[` +
				`{"role":"user","parts":[{"functionResponse":{"name":"f1","RESPONSE":{"fooBar": 1},"response":{ "k" : 1 }}}]},` +
				`{"role":"user","parts":[{"text":"ok"}]}]}`,
			wantMessageChars:  len(`{ "k" : 1 }`) + 2,
			wantLastUserText:  "ok",
			wantHasOuterSnake: false,
		},
		{
			name: "sole output string and null and array responses",
			body: `{"generation_config":{},"contents":[` +
				`{"role":"user","parts":[{"functionResponse":{"name":"f1","response":{"output":"hello"}}}]},` +
				`{"role":"user","parts":[{"functionResponse":{"name":"f2","response":{"output":null}}}]},` +
				`{"role":"user","parts":[{"functionResponse":{"name":"f3","response":[ 1 , 2 , 3 ]}}]},` +
				`{"role":"user","parts":[{"text":"end"}]}]}`,
			wantMessageChars:  len("hello") + len("[1,2,3]") + 3,
			wantLastUserText:  "end",
			wantHasOuterSnake: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			fields := mustScanTopFields(t, raw)

			if gotSnake := geminiHasOuterSnakeKey(raw); gotSnake != tc.wantHasOuterSnake {
				t.Fatalf("geminiHasOuterSnakeKey=%v want %v", gotSnake, tc.wantHasOuterSnake)
			}

			f1, cr1, ok1 := ExtractFeaturesWithLastUser(wire.Gemini, raw)
			f2, cr2, ok2 := ExtractFeaturesFromFieldsWithLastUser(wire.Gemini, raw, fields)
			f3, cr3, ok3 := ExtractFeaturesFromFieldsForContentRoute(wire.Gemini, raw, fields, 0)
			if !ok1 || !ok2 || !ok3 {
				t.Fatalf("extract failed: ok1=%v ok2=%v ok3=%v", ok1, ok2, ok3)
			}
			if f1 != f2 || f1 != f3 {
				t.Fatalf("features mismatch: f1=%+v f2=%+v f3=%+v", f1, f2, f3)
			}
			if cr1.MessageChars != tc.wantMessageChars || cr2.MessageChars != tc.wantMessageChars || cr3.MessageChars != tc.wantMessageChars {
				t.Fatalf("MessageChars: cr1=%d cr2=%d cr3=%d want %d", cr1.MessageChars, cr2.MessageChars, cr3.MessageChars, tc.wantMessageChars)
			}
			if cr1.LastUserText != tc.wantLastUserText || cr2.LastUserText != tc.wantLastUserText {
				t.Fatalf("LastUserText: cr1=%q cr2=%q want %q", cr1.LastUserText, cr2.LastUserText, tc.wantLastUserText)
			}
			if cr3.LastUserText != "" {
				t.Fatalf("maxLastUserBytes=0 must return empty LastUserText, got %q", cr3.LastUserText)
			}
		})
	}
}

func TestR21ExtractFeaturesForContentRouteBoundaryMatrix(t *testing.T) {
	utf8Mix := strings.Repeat("a", 15) + "é" + "中" + "😀" + "beta\nline2" + strings.Repeat("汉字🚀", 400)
	escapedUTF8 := `hello\nworld\u4e2d\ud83d\ude00` + strings.Repeat(`x\ty\u00e9`, 200)

	payloads := []struct {
		name  string
		proto wire.Protocol
		body  string
	}{
		{
			name:  "chat string utf8",
			proto: wire.Chat,
			body:  fmt.Sprintf(`{"model":"gpt-5","tools":[{"type":"function","function":{"name":"t"}}],"messages":[{"role":"user","content":%q}]}`, utf8Mix),
		},
		{
			name:  "chat multipart escaped",
			proto: wire.Chat,
			body:  `{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"text","text":"` + escapedUTF8 + `"},{"type":"text","text":"tail_中文_😀"}]}]}`,
		},
		{
			name:  "anthropic multipart text and document",
			proto: wire.Anthropic,
			body: fmt.Sprintf(`{"model":"claude","messages":[{"role":"user","content":[{"type":"text","text":%q},{"type":"document","source":{"type":"text","data":"doc_内容_😀_%s"}}]}]}`,
				"prefix_é_中", strings.Repeat("abc中", 300)),
		},
		{
			name:  "responses with system reminder and multi-run",
			proto: wire.Responses,
			body: fmt.Sprintf(`{"model":"gpt-5","input":[{"role":"assistant","content":"ack"},{"role":"system","content":%q},{"role":"system","content":""},{"role":"user","content":[{"type":"input_text","text":%q},{"type":"text","text":"ending_🚀"}]}]}`,
				"rem_中文_😀", utf8Mix),
		},
		{
			name:  "responses reminder-only near boundary",
			proto: wire.Responses,
			body:  `{"model":"gpt-5","input":[{"role":"assistant","content":"ack"},{"role":"system","content":"中文提醒😀xyz"}]}`,
		},
		{
			name:  "gemini text thought and ranCode",
			proto: wire.Gemini,
			body: fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"thought":true,"text":"skip me"},{"text":%q},{"executableCode":{"language":"PYTHON","code":"print('中😀')\n"}},{"codeExecutionResult":{"outcome":"OUTCOME_FAILED","output":"err_中文\n"}},{"text":"final_🚀"}]}]}`,
				"first_é_中_😀"),
		},
	}

	limits := []int{0, -1, 1, 2, 3, 4, 5, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 31, 32, 64, 1024}

	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			fields := mustScanTopFields(t, raw)

			fullF, fullCR, fullOK := ExtractFeaturesFromFieldsWithLastUser(tc.proto, raw, fields)
			if !fullOK {
				t.Fatalf("full extract failed")
			}

			for _, lim := range limits {
				fBody, crBody, okBody := ExtractFeaturesForContentRoute(tc.proto, raw, lim)
				fFields, crFields, okFields := ExtractFeaturesFromFieldsForContentRoute(tc.proto, raw, fields, lim)
				if !okBody || !okFields {
					t.Fatalf("lim=%d: okBody=%v okFields=%v", lim, okBody, okFields)
				}
				if fBody != fullF || fFields != fullF {
					t.Fatalf("lim=%d: features mismatch: body=%+v fields=%+v full=%+v", lim, fBody, fFields, fullF)
				}
				if crBody.MessageChars != fullCR.MessageChars || crFields.MessageChars != fullCR.MessageChars {
					t.Fatalf("lim=%d: MessageChars mismatch: body=%d fields=%d full=%d", lim, crBody.MessageChars, crFields.MessageChars, fullCR.MessageChars)
				}
				if crBody.LastUserText != crFields.LastUserText {
					t.Fatalf("lim=%d: body vs fields LastUserText mismatch: %q vs %q", lim, crBody.LastUserText, crFields.LastUserText)
				}

				switch {
				case lim == 0:
					if crFields.LastUserText != "" {
						t.Fatalf("lim=0: expected empty LastUserText, got %q", crFields.LastUserText)
					}
				case lim < 0:
					if crFields.LastUserText != fullCR.LastUserText {
						t.Fatalf("lim=%d: expected full LastUserText mismatch", lim)
					}
				default:
					want := truncateUTF8(fullCR.LastUserText, lim)
					if crFields.LastUserText != want {
						t.Fatalf("lim=%d: got %q (%x), want %q (%x)", lim, crFields.LastUserText, []byte(crFields.LastUserText), want, []byte(want))
					}
					if len(crFields.LastUserText) > lim {
						t.Fatalf("lim=%d: len=%d > lim", lim, len(crFields.LastUserText))
					}
					if utf8.ValidString(fullCR.LastUserText) && !utf8.ValidString(crFields.LastUserText) {
						t.Fatalf("lim=%d: invalid UTF-8 output %x", lim, []byte(crFields.LastUserText))
					}
				}
			}
		})
	}
}
