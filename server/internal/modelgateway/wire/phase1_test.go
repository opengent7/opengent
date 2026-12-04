package wire

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadSSEBareJSONErrorLine(t *testing.T) {
	stream := "event: message_start\ndata: {\"type\":\"message_start\"}\n\n" +
		"{\"error\":{\"code\":400,\"message\":\"bad\"}}\n"
	var events []string
	var payloads []string
	err := ReadSSE(strings.NewReader(stream), func(ev, data string) error {
		events = append(events, ev)
		payloads = append(payloads, data)
		return nil
	})
	if err != nil {
		t.Fatalf("ReadSSE: %v", err)
	}
	if len(events) != 2 || events[1] != "error" || !strings.Contains(payloads[1], `"code":400`) {
		t.Fatalf("got events=%v payloads=%v", events, payloads)
	}
}

func TestReadRequestBodySanitizesInvalidUTF8AndLoneSurrogates(t *testing.T) {
	raw := append([]byte(`{"text":"ok `), 0xff, 0xfe)
	raw = append(raw, []byte(` \ud800 \udc00 \ud83d\ude00"}`)...)
	req := httptest.NewRequest(http.MethodPost, "/m/chat/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	got, status, err := ReadRequestBody(rec, req, Limits{Body: 1 << 20})
	if err != nil || status != 0 {
		t.Fatalf("ReadRequestBody status=%d err=%v", status, err)
	}
	// Valid surrogate pair \ud83d\ude00 kept; invalid UTF-8 bytes and lone surrogates become U+FFFD / \ufffd.
	want := `{"text":"ok ` + "\uFFFD\uFFFD" + ` \ufffd \ufffd \ud83d\ude00"}`
	if string(got) != want {
		t.Fatalf("got %q want %q", string(got), want)
	}
}
