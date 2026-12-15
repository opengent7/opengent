package wire

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func TestParseProtocol(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Protocol
		ok   bool
	}{
		{"anthropic", Anthropic, true},
		{"chat", Chat, true},
		{"responses", Responses, true},
		{"gemini", Gemini, true},
		{"cohere", "", false},
		{"", "", false},
		{"Anthropic", "", false},
	} {
		if got, ok := ParseProtocol(tc.in); got != tc.want || ok != tc.ok {
			t.Errorf("ParseProtocol(%q) = %q, %v", tc.in, got, ok)
		}
	}
}

func TestReadSSE(t *testing.T) {
	stream := ": keepalive\n\nevent: message_start\ndata: {\"a\":\ndata: 1}\n\ndata: [DONE]"
	type ev struct{ name, data string }
	var got []ev
	alive := 0
	err := ReadSSEAlive(strings.NewReader(stream), func(name, data string) error {
		got = append(got, ev{name, data})
		return nil
	}, func() { alive++ })
	if err != nil {
		t.Fatal(err)
	}
	want := []ev{{"message_start", "{\"a\":\n1}"}, {"", "[DONE]"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("events %+v", got)
	}
	if alive != 3 {
		t.Fatalf("alive %d", alive)
	}
	stop := errors.New("stop")
	if err := ReadSSE(strings.NewReader("data: x\n\ndata: y\n\n"), func(string, string) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("callback error %v", err)
	}
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func TestSSEWriterUsesClock(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 10, 21, 0, 0, 0, 0, time.UTC)}
	rec := httptest.NewRecorder()
	s := NewSSEWriter(rec, clk)
	if s.Quiet() != 1<<63-1 {
		t.Fatal("unbegun stream should be quiet for ever")
	}
	s.Event("message_start", map[string]string{"type": "message_start"})
	clk.now = clk.now.Add(3 * time.Second)
	if s.Quiet() != 3*time.Second {
		t.Fatalf("quiet %s", s.Quiet())
	}
	s.Comment("keepalive")
	s.Event("", "[DONE]")
	if q := s.Quiet(); q != 0 {
		t.Fatalf("quiet after write %s", q)
	}
	want := "event: message_start\ndata: {\"type\":\"message_start\"}\n\n: keepalive\ndata: [DONE]\n\n"
	if rec.Body.String() != want || rec.Header().Get("Content-Type") != "text/event-stream; charset=utf-8" || rec.Code != http.StatusOK {
		t.Fatalf("stream %q headers %v", rec.Body.String(), rec.Header())
	}
}

func TestWriteError(t *testing.T) {
	for _, tc := range []struct {
		proto  Protocol
		status int
		typ    string
	}{
		{Anthropic, http.StatusNotImplemented, "api_error"},
		{Anthropic, http.StatusRequestEntityTooLarge, "request_too_large"},
		{Chat, http.StatusForbidden, "permission_error"},
		{Responses, http.StatusTooManyRequests, "rate_limit_error"},
		{Chat, http.StatusRequestEntityTooLarge, "api_error"},
	} {
		rec := httptest.NewRecorder()
		WriteError(rec, tc.proto, tc.status, errs.CodeUnavailable, "the model gateway is not implemented yet")
		if rec.Code != tc.status || rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s %d: status %d", tc.proto, tc.status, rec.Code)
		}
		var v struct {
			Type  string `json:"type"`
			Error struct {
				Type    string  `json:"type"`
				Message string  `json:"message"`
				Code    string  `json:"code"`
				Param   *string `json:"param"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		if v.Error.Type != tc.typ || v.Error.Code != "UNAVAILABLE" || v.Error.Message != "the model gateway is not implemented yet" ||
			(tc.proto == Anthropic) != (v.Type == "error") {
			t.Fatalf("%s %d: body %s", tc.proto, tc.status, rec.Body.String())
		}
	}
}

func TestEndsWithEvent(t *testing.T) {
	for p, want := range map[Protocol]bool{Anthropic: true, Responses: true, Gemini: true, Chat: false, "unknown": false} {
		if p.EndsWithEvent() != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
}

func TestAllowedEndpoint(t *testing.T) {
	for _, c := range []struct {
		p      Protocol
		method string
		path   string
		want   bool
	}{
		{Anthropic, "POST", "v1/messages", true},
		{Anthropic, "POST", "v1/messages/count_tokens", true},
		{Chat, "POST", "v1/chat/completions", true},
		{Responses, "POST", "v1/responses", true},
		{Responses, "POST", "v1/responses/compact", true},
		{Anthropic, "GET", "v1/messages", false},
		{Anthropic, "POST", "v1/messages/batches", false},
		{Anthropic, "GET", "v1/messages/batches/msgbatch_1/results", false},
		{Anthropic, "POST", "v1/files", false},
		{Anthropic, "POST", "v1/messages/", false},
		{Anthropic, "POST", "/v1/messages", false},
		{Anthropic, "POST", "v1//messages", false},
		{Anthropic, "POST", "v1/./messages", false},
		{Anthropic, "POST", "V1/Messages", false},
		{Anthropic, "POST", "v1/chat/completions", false},
		{Chat, "GET", "v1/files", false},
		{Chat, "DELETE", "v1/files/file_1", false},
		{Chat, "POST", "v1/fine_tuning/jobs", false},
		{Chat, "POST", "v1/batches", false},
		{Chat, "GET", "v1/models", false},
		{Responses, "GET", "v1/responses/resp_1", false},
		{Responses, "DELETE", "v1/responses/resp_1", false},
		{Responses, "POST", "v1/responses/resp_1/cancel", false},
		{Responses, "POST", "v1/files", false},
	} {
		if got := AllowedEndpoint(c.p, c.method, c.path); got != c.want {
			t.Errorf("%s %s %s = %v", c.p, c.method, c.path, got)
		}
	}
}

func TestIsEventStreamContentType(t *testing.T) {
	for _, tc := range []struct {
		ct   string
		want bool
	}{
		{"text/event-stream", true},
		{"Text/Event-Stream; charset=utf-8", true},
		{"TEXT/EVENT-STREAM ; charset=UTF-8", true},
		{"application/json", false},
		{"text/event-stream-extra", false},
		{"", false},
	} {
		if got := IsEventStreamContentType(tc.ct); got != tc.want {
			t.Errorf("IsEventStreamContentType(%q) = %v, want %v", tc.ct, got, tc.want)
		}
	}
}

func TestSniffEventStream(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ct      string
		body    string
		oneByte bool
		wantSSE bool
	}{
		{name: "declared header", ct: "text/event-stream", body: `{"not":"even-read"}`, wantSSE: true},
		{name: "omitted ct event prefix", ct: "", body: "event: response.created\ndata: {}\n\n", wantSSE: true},
		{name: "text/plain ct data prefix", ct: "text/plain; charset=utf-8", body: "data: {\"ok\":true}\n\n", wantSSE: true},
		{name: "fragmented 1-byte reads", ct: "", body: "\r\n  event: ping\ndata: {}\n\n", oneByte: true, wantSSE: true},
		{name: "utf8 bom + comment keepalive", ct: "application/octet-stream", body: "\xef\xbb\xbf: keepalive\n\ndata: [DONE]\n\n", wantSSE: true},
		{name: "json object not sse", ct: "application/json", body: `{"id":"resp_1"}`, wantSSE: false},
		{name: "empty body not sse", ct: "", body: "", wantSSE: false},
		{name: "plain error text not sse", ct: "text/plain", body: "upstream error", wantSSE: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var src io.Reader = strings.NewReader(tc.body)
			if tc.oneByte {
				src = iotest.OneByteReader(src)
			}
			r, gotSSE, err := SniffEventStream(tc.ct, src)
			if err != nil {
				t.Fatalf("SniffEventStream unexpected err: %v", err)
			}
			if gotSSE != tc.wantSSE {
				t.Fatalf("gotSSE = %v, want %v", gotSSE, tc.wantSSE)
			}
			replayed, err := io.ReadAll(r)
			if err != nil {
				t.Fatalf("ReadAll replayed err: %v", err)
			}
			if string(replayed) != tc.body {
				t.Fatalf("replayed body mismatch: got %q, want %q", string(replayed), tc.body)
			}
		})
	}
}
