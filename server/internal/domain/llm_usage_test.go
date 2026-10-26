package domain

import (
	"errors"
	"testing"
)

func TestLLMProtocolPath(t *testing.T) {
	for rest, want := range map[string]string{
		"v1/messages":              LLMPathMessages,
		"messages":                 LLMPathMessages,
		"v1/messages/count_tokens": LLMPathMessages,
		"chat/completions":         LLMPathChatCompletions,
		"/v1/chat/completions/":    LLMPathChatCompletions,
		"responses":                LLMPathResponses,
		"v1/responses/resp_123":    LLMPathResponses,
		"v1/models":                LLMPathModels,
		"v1/models/gpt-x":          LLMPathModels,
		"embeddings":               LLMPathEmbeddings,
		"":                         LLMPathOther,
		"v1/files/messages-export": LLMPathOther,
	} {
		if got := LLMProtocolPath(rest); got != want {
			t.Errorf("LLMProtocolPath(%q) = %q, want %q", rest, got, want)
		}
	}
}

func TestLLMMethod(t *testing.T) {
	for in, want := range map[string]string{
		"GET": "GET", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH", "DELETE": "DELETE", "HEAD": "HEAD", "OPTIONS": "OPTIONS",
		"PROPFIND": "other", "TRACE": "other", "CONNECT": "other", "post": "other", "": "other",
	} {
		if got := LLMMethod(in); got != want {
			t.Errorf("LLMMethod(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLLMOutcome(t *testing.T) {
	cases := []struct {
		name                            string
		status                          int
		proxyFailed, streamBroken, gone bool
		wantStatus, wantClass           string
	}{
		{"ok", 200, false, false, false, LLMStatusSucceeded, LLMErrorNone},
		{"websocket upgrade", 101, false, false, false, LLMStatusSucceeded, LLMErrorNone},
		{"redirect", 302, false, false, false, LLMStatusSucceeded, LLMErrorNone},
		{"last non-error status", 399, false, false, false, LLMStatusSucceeded, LLMErrorNone},
		{"first error status", 400, false, false, false, LLMStatusFailed, LLMErrorUpstreamHTTP},
		{"upstream 4xx", 429, false, false, false, LLMStatusFailed, LLMErrorUpstreamHTTP},
		{"upstream 5xx", 503, false, false, false, LLMStatusFailed, LLMErrorUpstreamHTTP},
		{"unreachable", 502, true, false, false, LLMStatusFailed, LLMErrorUpstreamUnreachable},
		{"stream broken", 200, false, true, false, LLMStatusFailed, LLMErrorUpstreamStream},
		{"client gone before headers", 502, true, false, true, LLMStatusAborted, LLMErrorClientAborted},
		{"client gone mid-stream", 200, false, true, true, LLMStatusAborted, LLMErrorClientAborted},
		// 响应已经完整写出后客户端才断开：不算中止。
		{"client gone after completion", 200, false, false, true, LLMStatusSucceeded, LLMErrorNone},
	}
	for _, tc := range cases {
		s, c := LLMOutcome(tc.status, tc.proxyFailed, tc.streamBroken, tc.gone)
		if s != tc.wantStatus || c != tc.wantClass {
			t.Errorf("%s: got %s/%s, want %s/%s", tc.name, s, c, tc.wantStatus, tc.wantClass)
		}
	}
}

func TestValidateLLMRequest(t *testing.T) {
	type in struct {
		status, class, method, path, scope string
		code                               int32
	}
	ok := in{LLMStatusSucceeded, LLMErrorNone, "POST", LLMPathMessages, LLMTargetTenant, 200}
	cases := []struct {
		name  string
		in    in
		valid bool
	}{
		{"valid", ok, true},
		{"denied", in{LLMStatusDenied, LLMErrorDenied, "POST", LLMPathOther, LLMTargetPlatform, 403}, true},
		{"other method", in{LLMStatusFailed, LLMErrorUpstreamHTTP, "other", LLMPathOther, LLMTargetTenant, 500}, true},
		{"model gateway skeleton", in{LLMStatusFailed, LLMErrorInternal, "POST", LLMPathModelGateway, LLMTargetTenant, 501}, true},
		{"unknown status", in{"done", LLMErrorNone, "POST", LLMPathMessages, LLMTargetTenant, 200}, false},
		{"unknown error class", in{LLMStatusFailed, "boom", "POST", LLMPathMessages, LLMTargetTenant, 500}, false},
		{"succeeded with error", in{LLMStatusSucceeded, LLMErrorUpstreamHTTP, "POST", LLMPathMessages, LLMTargetTenant, 200}, false},
		{"failed without error", in{LLMStatusFailed, LLMErrorNone, "POST", LLMPathMessages, LLMTargetTenant, 500}, false},
		{"raw method", in{LLMStatusSucceeded, LLMErrorNone, "PROPFIND", LLMPathMessages, LLMTargetTenant, 200}, false},
		{"raw path", in{LLMStatusSucceeded, LLMErrorNone, "POST", "v1/messages", LLMTargetTenant, 200}, false},
		{"bad scope", in{LLMStatusSucceeded, LLMErrorNone, "POST", LLMPathMessages, "", 200}, false},
		{"bad status code", in{LLMStatusSucceeded, LLMErrorNone, "POST", LLMPathMessages, LLMTargetTenant, 0}, false},
	}
	for _, tc := range cases {
		err := ValidateLLMRequest(tc.in.status, tc.in.class, tc.in.method, tc.in.path, tc.in.scope, tc.in.code)
		if (err == nil) != tc.valid || (err != nil && !errors.Is(err, ErrInvalidLLMRequest)) {
			t.Errorf("%s: err = %v, valid = %v", tc.name, err, tc.valid)
		}
	}
}

func TestValidateLLMUsage(t *testing.T) {
	cases := []struct {
		status string
		tokens []int64
		ok     bool
	}{
		{"", []int64{0, 0}, true},
		{LLMUsageUnknown, []int64{0}, true},
		{LLMUsageUnknown, []int64{5}, false}, // unknown is written as NULL, never as a count
		{LLMUsageComplete, []int64{1203, 87}, true},
		{LLMUsagePartial, []int64{0, 3}, true},
		{LLMUsageComplete, []int64{-1}, false},
		{"reported", nil, false},
	}
	for _, tc := range cases {
		if err := ValidateLLMUsage(tc.status, tc.tokens...); (err == nil) != tc.ok {
			t.Fatalf("%q %v: %v", tc.status, tc.tokens, err)
		}
	}
}

func TestValidateLLMAttemptResult(t *testing.T) {
	type in struct {
		status, class      string
		code               int32
		latency, firstByte int64
	}
	cases := []struct {
		name  string
		in    in
		valid bool
	}{
		{"succeeded", in{LLMStatusSucceeded, LLMErrorNone, 200, 10, 5}, true},
		{"failed upstream", in{LLMStatusFailed, LLMErrorUpstreamHTTP, 429, 10, 0}, true},
		{"unreachable without status", in{LLMStatusFailed, LLMErrorUpstreamUnreachable, 0, 10, 0}, true},
		{"aborted", in{LLMStatusAborted, LLMErrorClientAborted, 0, 10, 0}, true},
		{"dispatching is not a result", in{LLMAttemptDispatching, LLMErrorNone, 0, 0, 0}, false},
		{"unknown is not a result", in{LLMAttemptUnknown, LLMErrorInternal, 0, 0, 0}, false},
		{"denied never dispatches", in{LLMStatusDenied, LLMErrorDenied, 403, 0, 0}, false},
		{"denied class", in{LLMStatusFailed, LLMErrorDenied, 403, 0, 0}, false},
		{"succeeded with error", in{LLMStatusSucceeded, LLMErrorUpstreamHTTP, 200, 0, 0}, false},
		{"failed without error", in{LLMStatusFailed, LLMErrorNone, 500, 0, 0}, false},
		{"bad status code", in{LLMStatusFailed, LLMErrorUpstreamHTTP, 42, 0, 0}, false},
		{"negative latency", in{LLMStatusSucceeded, LLMErrorNone, 200, -1, 0}, false},
		{"negative first byte", in{LLMStatusSucceeded, LLMErrorNone, 200, 1, -1}, false},
	}
	for _, tc := range cases {
		err := ValidateLLMAttemptResult(tc.in.status, tc.in.class, tc.in.code, tc.in.latency, tc.in.firstByte)
		if (err == nil) != tc.valid || (err != nil && !errors.Is(err, ErrInvalidLLMRequest)) {
			t.Errorf("%s: err = %v, valid = %v", tc.name, err, tc.valid)
		}
	}
}
