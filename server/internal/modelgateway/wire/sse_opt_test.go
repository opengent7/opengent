package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
)

func TestReadSSEBytesMatchesReadSSE(t *testing.T) {
	cases := []struct {
		name      string
		stream    string
		wantEvs   []sseRecord
		wantAlive int
	}{
		{
			name:   "mixed LF CRLF CR comments and multiline data",
			stream: ": c1\r\nevent: message_start\r\ndata: {\"a\":1}\r\n\r\n: c2\rdata: line1\rdata: line2\r\revent: done\ndata: [DONE]\n\n",
			wantEvs: []sseRecord{
				{event: "message_start", data: `{"a":1}`},
				{event: "", data: "line1\nline2"},
				{event: "done", data: "[DONE]"},
			},
			wantAlive: 5,
		},
		{
			name: "multiline bare JSON error with braces and escapes in strings",
			stream: "{\n" +
				"  \"error\": {\n" +
				"    \"message\": \"bad {brace} [bracket] \\\"quoted }\\\" \\\\\\\"still_str}\\\" \\\\\",\n" +
				"    \"nested\": {\"arr\": [1, 2, {\"k\": \"}\"}]},\n" +
				"    \"unicode\": \"中文🚀\"\n" +
				"  }\n" +
				"}\n",
			wantEvs: []sseRecord{
				{
					event: "error",
					data: "{\n" +
						"  \"error\": {\n" +
						"    \"message\": \"bad {brace} [bracket] \\\"quoted }\\\" \\\\\\\"still_str}\\\" \\\\\",\n" +
						"    \"nested\": {\"arr\": [1, 2, {\"k\": \"}\"}]},\n" +
						"    \"unicode\": \"中文🚀\"\n" +
						"  }\n" +
						"}",
				},
			},
			wantAlive: 1,
		},
		{
			name:      "multiline bare JSON without error key is ignored",
			stream:    "{\n  \"status\": \"ok\",\n  \"items\": [1, 2]\n}\ndata: {\"ok\":true}\n\n",
			wantEvs:   []sseRecord{{event: "", data: `{"ok":true}`}},
			wantAlive: 1,
		},
		{
			name: "malformed multiline bare JSON followed by SSE event",
			stream: "{bad json\n" +
				"more garbage }\n" +
				"still garbage\n" +
				"data: {\"recovered\":true}\n\n",
			wantEvs:   []sseRecord{{event: "", data: `{"recovered":true}`}},
			wantAlive: 1,
		},
		{
			name: "unclosed string across lines in bare JSON rejected",
			stream: "{\"error\": \"unclosed\n" +
				"next line\"}\n" +
				"data: {\"after\":1}\n\n",
			wantEvs:   []sseRecord{{event: "", data: `{"after":1}`}},
			wantAlive: 1,
		},
		{
			name: "trailing garbage after closed bare JSON rejected",
			stream: "{\"error\": 1} trailing\n" +
				"more lines\n" +
				"data: {\"after\":2}\n\n",
			wantEvs:   []sseRecord{{event: "", data: `{"after":2}`}},
			wantAlive: 1,
		},
		{
			name: "mismatched brackets in bare JSON rejected",
			stream: "{\n  \"error\": [1, 2}\n]\n" +
				"data: {\"after\":3}\n\n",
			wantEvs:   []sseRecord{{event: "", data: `{"after":3}`}},
			wantAlive: 1,
		},
		{
			name: "extra closing brace in bare JSON rejected",
			stream: "{\"error\": 1}}\n" +
				"data: {\"after\":4}\n\n",
			wantEvs:   []sseRecord{{event: "", data: `{"after":4}`}},
			wantAlive: 1,
		},
		{
			name:      "bare JSON error with trailing vertical tab trimmed on flush",
			stream:    "{\n  \"error\": {\"code\": 500}\n}\v\n\n",
			wantEvs:   []sseRecord{{event: "error", data: "{\n  \"error\": {\"code\": 500}\n}"}},
			wantAlive: 1,
		},
		{
			name:      "two consecutive bare JSON objects where second is error",
			stream:    "{\"ok\":1}\n{\"error\":{\"code\":429}}\n",
			wantEvs:   []sseRecord{{event: "error", data: `{"error":{"code":429}}`}},
			wantAlive: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var strEvs []sseRecord
			strAlive := 0
			if err := ReadSSEAlive(strings.NewReader(tc.stream), func(ev, data string) error {
				strEvs = append(strEvs, sseRecord{event: ev, data: data})
				return nil
			}, func() { strAlive++ }); err != nil {
				t.Fatalf("ReadSSEAlive: %v", err)
			}

			var byteEvs []sseRecord
			byteAlive := 0
			if err := ReadSSEAliveBytes(iotest.OneByteReader(strings.NewReader(tc.stream)), func(ev string, data []byte) error {
				byteEvs = append(byteEvs, sseRecord{event: ev, data: string(data)})
				return nil
			}, func() { byteAlive++ }); err != nil {
				t.Fatalf("ReadSSEAliveBytes(1-byte): %v", err)
			}

			if !slices.Equal(strEvs, tc.wantEvs) || strAlive != tc.wantAlive {
				t.Fatalf("ReadSSEAlive got events=%+v alive=%d, want events=%+v alive=%d", strEvs, strAlive, tc.wantEvs, tc.wantAlive)
			}
			if !slices.Equal(byteEvs, strEvs) || byteAlive != strAlive {
				t.Fatalf("ReadSSEAliveBytes mismatch: got events=%+v alive=%d, want events=%+v alive=%d", byteEvs, byteAlive, strEvs, strAlive)
			}
		})
	}
}

func TestReadSSEBareJSONMultilineLargeAndLimit(t *testing.T) {
	t.Run("5000 line bare JSON error parses cleanly", func(t *testing.T) {
		payload := buildBareJSONErrorLines(5000)
		var gotEv, gotData string
		calls := 0
		err := ReadSSEBytes(bytes.NewReader(payload), func(ev string, data []byte) error {
			calls++
			gotEv = ev
			gotData = string(data)
			return nil
		})
		if err != nil || calls != 1 || gotEv != "error" || !json.Valid([]byte(gotData)) {
			t.Fatalf("calls=%d ev=%q valid=%v err=%v", calls, gotEv, json.Valid([]byte(gotData)), err)
		}
	})

	t.Run("adversarial malformed 5000 line bare input stays linear and ignores", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("{malformed}\n")
		for range 5000 {
			b.WriteString("{\"noise\": \"still not valid json\"}\n")
		}
		b.WriteString("data: {\"ok\":1}\n\n")
		var got []string
		err := ReadSSEBytes(strings.NewReader(b.String()), func(_ string, data []byte) error {
			got = append(got, string(data))
			return nil
		})
		if err != nil || len(got) != 1 || got[0] != `{"ok":1}` {
			t.Fatalf("got=%v err=%v", got, err)
		}
	})

	t.Run("bare JSON over maxBareError discarded cleanly", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("{\n\"error\": \"")
		b.WriteString(strings.Repeat("x", maxBareError+128))
		b.WriteString("\"\n}\n")
		b.WriteString("data: {\"ok\":true}\n\n")
		var got []sseRecord
		err := ReadSSEBytes(strings.NewReader(b.String()), func(ev string, data []byte) error {
			got = append(got, sseRecord{event: ev, data: string(data)})
			return nil
		})
		if err != nil || len(got) != 1 || got[0].data != `{"ok":true}` {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	})
}

type testFailWriter struct {
	hdr       http.Header
	code      int
	failAfter int
	writes    int
	flushes   int
	short     bool
	err       error
}

func (w *testFailWriter) Header() http.Header  { return w.hdr }
func (w *testFailWriter) WriteHeader(code int) { w.code = code }
func (w *testFailWriter) Flush()               { w.flushes++ }
func (w *testFailWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes > w.failAfter {
		if w.short {
			return len(p) / 2, nil
		}
		return 0, w.err
	}
	return len(p), nil
}

func TestSSEWriterStickyErrorAndEventBytes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		short   bool
		wantErr error
	}{
		{name: "ErrClosedPipe", err: io.ErrClosedPipe, wantErr: io.ErrClosedPipe},
		{name: "EPIPE", err: syscall.EPIPE, wantErr: syscall.EPIPE},
		{name: "short write", short: true, wantErr: io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fw := &testFailWriter{hdr: make(http.Header), failAfter: 2, err: tc.err, short: tc.short}
			sw := NewSSEWriter(fw, nil)
			if err := sw.EventBytes("ev1", []byte(`{"n":1}`)); err != nil {
				t.Fatalf("write 1: %v", err)
			}
			if err := sw.EventErr("ev2", `{"n":2}`); err != nil {
				t.Fatalf("write 2: %v", err)
			}
			if sw.Err() != nil {
				t.Fatalf("unexpected sticky err before failure: %v", sw.Err())
			}
			err := sw.EventBytes("ev3", []byte(`{"n":3}`))
			if !errors.Is(err, tc.wantErr) || !errors.Is(sw.Err(), tc.wantErr) {
				t.Fatalf("got err=%v sticky=%v want %v", err, sw.Err(), tc.wantErr)
			}
			flushesAtFail := fw.flushes
			sw.Event("ev4", map[string]any{"n": 4})
			if err := sw.EventBytes("ev5", []byte(`{"n":5}`)); !errors.Is(err, tc.wantErr) {
				t.Fatalf("subsequent EventBytes err=%v want %v", err, tc.wantErr)
			}
			if err := sw.EventErr("ev6", map[string]any{"n": 6}); !errors.Is(err, tc.wantErr) {
				t.Fatalf("subsequent EventErr err=%v want %v", err, tc.wantErr)
			}
			sw.Comment("keepalive")
			if fw.writes != 3 {
				t.Fatalf("writes=%d want 3 (sticky error must suppress further writes)", fw.writes)
			}
			if fw.flushes != flushesAtFail {
				t.Fatalf("flushes=%d want %d (sticky error must suppress further flushes)", fw.flushes, flushesAtFail)
			}
		})
	}

	t.Run("EventBytes and EventErr match Event formatting without HTML escaping", func(t *testing.T) {
		rec := httptest.NewRecorder()
		sw := NewSSEWriter(rec, nil)
		_ = sw.EventBytes("delta", []byte(`{"text":"a<b>c&d"}`))
		_ = sw.EventErr("obj", map[string]string{"text": "a<b>c&d"})
		_ = sw.EventErr("", "[DONE]")
		sw.Comment("ping")
		want := "event: delta\ndata: {\"text\":\"a<b>c&d\"}\n\n" +
			"event: obj\ndata: {\"text\":\"a<b>c&d\"}\n\n" +
			"data: [DONE]\n\n" +
			": ping\n"
		if rec.Body.String() != want {
			t.Fatalf("got:\n%q\nwant:\n%q", rec.Body.String(), want)
		}
	})
}
