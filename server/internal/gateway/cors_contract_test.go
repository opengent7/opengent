package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func parseCommaHeaderValues(values []string) map[string]bool {
	out := map[string]bool{}
	for _, raw := range values {
		for token := range strings.SplitSeq(raw, ",") {
			trimmed := strings.ToLower(strings.Trim(token, " \t"))
			if trimmed != "" {
				out[trimmed] = true
			}
		}
	}
	return out
}

func isValidHTTPFieldName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
			continue
		}
		switch b {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func parseCommaHeaderSet(raw string) map[string]bool {
	return parseCommaHeaderValues([]string{raw})
}

type tsTokenKind int

const (
	tsTokenIdent tsTokenKind = iota
	tsTokenString
	tsTokenPunct
)

type tsToken struct {
	kind tsTokenKind
	val  string
	line int
}

func isTSIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '$'
}

func isTSIdentPart(b byte) bool {
	return isTSIdentStart(b) || (b >= '0' && b <= '9')
}

func normalizeAndValidateTSSource(src string) (string, error) {
	if !utf8.ValidString(src) {
		return "", fmt.Errorf("invalid UTF-8 in httpCors.ts")
	}
	var sb strings.Builder
	sb.Grow(len(src))
	for i := 0; i < len(src); {
		r, size := utf8.DecodeRuneInString(src[i:])
		switch {
		case r == '\r':
			if i+1 < len(src) && src[i+1] == '\n' {
				sb.WriteByte('\n')
				i += 2
				continue
			}
			return "", fmt.Errorf("unsupported bare CR line terminator in httpCors.ts")
		case r == '\u2028' || r == '\u2029':
			return "", fmt.Errorf("unsupported ECMAScript line terminator U+%04X in httpCors.ts", r)
		case r < 0x20 && r != '\n' && r != '\t':
			return "", fmt.Errorf("unsupported control character U+%04X in httpCors.ts", r)
		default:
			sb.WriteString(src[i : i+size])
			i += size
		}
	}
	return sb.String(), nil
}

func tokenizeTS(raw string) ([]tsToken, error) {
	src, err := normalizeAndValidateTSSource(raw)
	if err != nil {
		return nil, err
	}
	var tokens []tsToken
	line := 1
	for i := 0; i < len(src); {
		ch := src[i]
		if ch == '\n' {
			line++
			i++
			continue
		}
		if ch == ' ' || ch == '\t' {
			i++
			continue
		}
		if ch == '/' && i+1 < len(src) && src[i+1] == '/' {
			i += 2
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '/' && i+1 < len(src) && src[i+1] == '*' {
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return nil, fmt.Errorf("unterminated block comment")
			}
			line += strings.Count(src[i+2:i+2+end], "\n")
			i += 2 + end + 2
			continue
		}
		if ch == '"' || ch == '\'' || ch == '`' {
			quote := ch
			tokLine := line
			i++
			var sb strings.Builder
			closed := false
			for i < len(src) {
				c := src[i]
				if c == '\\' {
					if i+1 >= len(src) {
						return nil, fmt.Errorf("unterminated escape sequence in string literal")
					}
					next := src[i+1]
					switch next {
					case '\\', '"', '\'', '`':
						sb.WriteByte(next)
						i += 2
						continue
					default:
						return nil, fmt.Errorf("unsupported escape sequence \\%c in string literal", next)
					}
				}
				if quote == '`' && c == '$' && i+1 < len(src) && src[i+1] == '{' {
					return nil, fmt.Errorf("unsupported template interpolation in TypeScript literal")
				}
				if c == quote {
					i++
					closed = true
					break
				}
				if c == '\n' {
					return nil, fmt.Errorf("unterminated or multiline string literal")
				}
				sb.WriteByte(c)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated string literal")
			}
			tokens = append(tokens, tsToken{kind: tsTokenString, val: sb.String(), line: tokLine})
			continue
		}
		if isTSIdentStart(ch) {
			start := i
			i++
			for i < len(src) && isTSIdentPart(src[i]) {
				i++
			}
			tokens = append(tokens, tsToken{kind: tsTokenIdent, val: src[start:i], line: line})
			continue
		}
		switch ch {
		case '{', '}', '[', ']', ',', '=', ';':
			tokens = append(tokens, tsToken{kind: tsTokenPunct, val: string(ch), line: line})
			i++
		default:
			r, _ := utf8.DecodeRuneInString(src[i:])
			return nil, fmt.Errorf("unsupported character %q in httpCors.ts", r)
		}
	}
	return tokens, nil
}

type parsedHTTPCorsModule struct {
	imports    map[string]string
	arrayConst map[string][]tsToken
}

func consumeStatementEnd(tokens []tsToken, pos int, context string) (int, error) {
	if pos >= len(tokens) {
		return pos, nil
	}
	if tokens[pos].kind == tsTokenPunct && tokens[pos].val == ";" {
		return pos + 1, nil
	}
	if pos > 0 && tokens[pos].line > tokens[pos-1].line {
		return pos, nil
	}
	return pos, fmt.Errorf("unsupported trailing token %q after %s", tokens[pos].val, context)
}

func parseHTTPCorsModule(raw string) (*parsedHTTPCorsModule, error) {
	tokens, err := tokenizeTS(raw)
	if err != nil {
		return nil, err
	}
	mod := &parsedHTTPCorsModule{
		imports:    map[string]string{},
		arrayConst: map[string][]tsToken{},
	}
	declared := map[string]bool{}

	for pos := 0; pos < len(tokens); {
		tok := tokens[pos]
		if tok.kind == tsTokenIdent && tok.val == "import" {
			pos++
			if pos >= len(tokens) || tokens[pos].kind != tsTokenPunct || tokens[pos].val != "{" {
				return nil, fmt.Errorf("unsupported import syntax in httpCors.ts")
			}
			pos++
			var names []string
			expectName := true
			closed := false
			for pos < len(tokens) {
				if tokens[pos].kind == tsTokenPunct && tokens[pos].val == "}" {
					pos++
					closed = true
					break
				}
				if !expectName {
					if tokens[pos].kind == tsTokenPunct && tokens[pos].val == "," {
						expectName = true
						pos++
						continue
					}
					return nil, fmt.Errorf("unsupported token %q in import clause", tokens[pos].val)
				}
				if tokens[pos].kind != tsTokenIdent {
					return nil, fmt.Errorf("expected identifier in import clause, got %q", tokens[pos].val)
				}
				names = append(names, tokens[pos].val)
				expectName = false
				pos++
			}
			if !closed || len(names) == 0 {
				return nil, fmt.Errorf("malformed import clause in httpCors.ts")
			}
			if pos+1 >= len(tokens) || tokens[pos].kind != tsTokenIdent || tokens[pos].val != "from" || tokens[pos+1].kind != tsTokenString {
				return nil, fmt.Errorf("expected from <module> in import declaration")
			}
			fromMod := tokens[pos+1].val
			pos += 2
			for _, name := range names {
				if declared[name] {
					return nil, fmt.Errorf("duplicate binding %s in httpCors.ts", name)
				}
				declared[name] = true
				mod.imports[name] = fromMod
			}
			pos, err = consumeStatementEnd(tokens, pos, "import declaration")
			if err != nil {
				return nil, err
			}
			continue
		}

		if tok.kind == tsTokenIdent && tok.val == "export" {
			if pos+3 >= len(tokens) || tokens[pos+1].kind != tsTokenIdent || tokens[pos+1].val != "const" ||
				tokens[pos+2].kind != tsTokenIdent || tokens[pos+3].kind != tsTokenPunct || tokens[pos+3].val != "=" {
				return nil, fmt.Errorf("unsupported export declaration in httpCors.ts")
			}
			name := tokens[pos+2].val
			if declared[name] {
				return nil, fmt.Errorf("duplicate declaration for %s", name)
			}
			declared[name] = true
			pos += 4

			if pos >= len(tokens) {
				return nil, fmt.Errorf("missing initializer for %s", name)
			}
			if tokens[pos].kind == tsTokenString {
				pos++
				pos, err = consumeStatementEnd(tokens, pos, name)
				if err != nil {
					return nil, err
				}
				continue
			}
			if tokens[pos].kind != tsTokenPunct || tokens[pos].val != "[" {
				return nil, fmt.Errorf("unsupported initializer token %q for %s", tokens[pos].val, name)
			}
			pos++
			var elems []tsToken
			expectElem := true
			closed := false
			for pos < len(tokens) {
				if tokens[pos].kind == tsTokenPunct && tokens[pos].val == "]" {
					pos++
					closed = true
					break
				}
				if !expectElem {
					if tokens[pos].kind == tsTokenPunct && tokens[pos].val == "," {
						expectElem = true
						pos++
						continue
					}
					return nil, fmt.Errorf("unexpected token %q in %s array", tokens[pos].val, name)
				}
				if tokens[pos].kind != tsTokenString && tokens[pos].kind != tsTokenIdent {
					return nil, fmt.Errorf("unsupported token %q in %s array", tokens[pos].val, name)
				}
				elems = append(elems, tokens[pos])
				expectElem = false
				pos++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated array for %s", name)
			}
			if pos < len(tokens) && tokens[pos].kind == tsTokenIdent && tokens[pos].val == "as" {
				if pos+1 >= len(tokens) || tokens[pos+1].kind != tsTokenIdent || tokens[pos+1].val != "const" {
					return nil, fmt.Errorf("unsupported type assertion after %s array", name)
				}
				pos += 2
			}
			mod.arrayConst[name] = elems
			pos, err = consumeStatementEnd(tokens, pos, name+" array")
			if err != nil {
				return nil, err
			}
			continue
		}

		return nil, fmt.Errorf("unsupported top-level statement starting with %q in httpCors.ts", tok.val)
	}
	return mod, nil
}

type knownTSImport struct {
	from  string
	value string
}

func resolveArrayStrings(mod *parsedHTTPCorsModule, constName string, knownImports map[string]knownTSImport) ([]string, error) {
	elems, ok := mod.arrayConst[constName]
	if !ok {
		return nil, fmt.Errorf("could not locate export const %s array", constName)
	}
	out := make([]string, 0, len(elems))
	for _, el := range elems {
		switch el.kind {
		case tsTokenString:
			out = append(out, el.val)
		case tsTokenIdent:
			spec, allowed := knownImports[el.val]
			if !allowed {
				return nil, fmt.Errorf("unsupported identifier %q in %s array", el.val, constName)
			}
			if mod.imports[el.val] != spec.from {
				return nil, fmt.Errorf("identifier %q in %s array must be imported from %q", el.val, constName, spec.from)
			}
			out = append(out, spec.value)
		default:
			return nil, fmt.Errorf("unsupported token %q in %s array", el.val, constName)
		}
	}
	return out, nil
}

func verifyLiveHTTPCorsContract(src string, allowedOrigins []string) []string {
	mod, err := parseHTTPCorsModule(src)
	if err != nil {
		return []string{fmt.Sprintf("parse httpCors.ts failed: %v", err)}
	}

	var errs []string
	allowedLiterals, err := resolveArrayStrings(mod, "browserApiCorsAllowedHeaders", map[string]knownTSImport{
		"ORCHESTRATION_PROTOCOL_HEADER": {from: "@t3tools/contracts/environment", value: "x-t3-orchestration-protocol"},
	})
	if err != nil {
		return []string{err.Error()}
	}
	allowSet := parseCommaHeaderSet(preflightAllowedHeaders)
	parsedAllowed := map[string]bool{}
	for _, raw := range allowedLiterals {
		if !isValidHTTPFieldName(raw) {
			errs = append(errs, fmt.Sprintf("T3 Runtime browserApiCorsAllowedHeaders contains invalid HTTP header field name %q", raw))
			continue
		}
		hdr := strings.ToLower(raw)
		parsedAllowed[hdr] = true
		if !allowSet[hdr] {
			errs = append(errs, fmt.Sprintf("Gateway preflightAllowedHeaders is missing T3 Runtime header %q", hdr))
		}
	}
	if len(parsedAllowed) == 0 {
		errs = append(errs, "parsed 0 literal headers from browserApiCorsAllowedHeaders")
	}
	for _, reqHdr := range []string{"range"} {
		if !parsedAllowed[reqHdr] {
			errs = append(errs, fmt.Sprintf("T3 Runtime browserApiCorsAllowedHeaders is missing required D-152 header %q", reqHdr))
		}
	}

	desktopOrigins, err := resolveArrayStrings(mod, "DESKTOP_RENDERER_ORIGINS", nil)
	if err != nil {
		errs = append(errs, err.Error())
	} else {
		defaultSet := map[string]bool{"t3code://app": true, "t3code-dev://app": true}
		if len(desktopOrigins) == 0 {
			errs = append(errs, "parsed 0 origins from DESKTOP_RENDERER_ORIGINS")
		}
		for _, origin := range desktopOrigins {
			if !defaultSet[origin] {
				errs = append(errs, fmt.Sprintf("DESKTOP_RENDERER_ORIGINS includes unexpected origin %q", origin))
			}
		}
	}

	exposedLiterals, err := resolveArrayStrings(mod, "browserApiCorsExposedHeaders", map[string]knownTSImport{
		"ORCHESTRATION_EVENT_LOG_ID_HEADER": {from: "@t3tools/contracts/environment", value: "x-t3-event-log-id"},
	})
	if err != nil {
		return append(errs, err.Error())
	}
	var exposedHeaders []string
	var rawExposedHeaders []string
	parsedExposed := map[string]bool{}
	for _, raw := range exposedLiterals {
		if !isValidHTTPFieldName(raw) {
			errs = append(errs, fmt.Sprintf("T3 Runtime browserApiCorsExposedHeaders contains invalid HTTP header field name %q", raw))
			continue
		}
		hdr := strings.ToLower(raw)
		exposedHeaders = append(exposedHeaders, hdr)
		rawExposedHeaders = append(rawExposedHeaders, raw)
		parsedExposed[hdr] = true
	}
	if len(exposedHeaders) == 0 {
		errs = append(errs, "parsed 0 literal headers from browserApiCorsExposedHeaders")
	}
	for _, reqExposed := range []string{"etag", "content-range"} {
		if !parsedExposed[reqExposed] {
			errs = append(errs, fmt.Sprintf("T3 Runtime browserApiCorsExposedHeaders is missing required D-152 header %q", reqExposed))
		}
	}
	if len(rawExposedHeaders) > 0 {
		p := &instanceProxy{o: InstanceOptions{AllowedOrigins: allowedOrigins}}
		req := httptest.NewRequest(http.MethodGet, "https://ins-01j00000000000000000000000.env.opengent.example.com/api/fs/read", nil)
		req.Header.Set("Origin", "t3code://app")
		resp := &http.Response{
			Request: req,
			Header: http.Header{
				"Access-Control-Allow-Origin":   {"*"},
				"Access-Control-Expose-Headers": rawExposedHeaders,
			},
		}
		if err := p.modifyResponse(resp); err != nil {
			errs = append(errs, fmt.Sprintf("modifyResponse failed: %v", err))
		} else {
			gotExposed := parseCommaHeaderValues(resp.Header.Values("Access-Control-Expose-Headers"))
			for _, hdr := range exposedHeaders {
				if !gotExposed[hdr] {
					errs = append(errs, fmt.Sprintf("Gateway modifyResponse stripped T3 Runtime exposed header %q", hdr))
				}
			}
		}
	}
	return errs
}

func TestDesktopOriginAndHeadersCORSContract(t *testing.T) {
	allowedOrigins := []string{"https://opengent.example.com", "t3code://app", "t3code-dev://app"}

	t.Run("apiCORS requires allowlisted Origin and permits all SDK and auth headers as exact tokens", func(t *testing.T) {
		handler := apiCORS(allowedOrigins, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		sdkHeaders := []string{
			"Authorization",
			"Content-Type",
			"Accept-Language",
			"Idempotency-Key",
			"X-OpenGent-Tenant",
			"X-OpenGent-Client",
			"X-OpenGent-Client-Version",
			"traceparent",
			"tracestate",
		}

		for _, origin := range []string{"t3code://app", "t3code-dev://app", "https://opengent.example.com"} {
			req := httptest.NewRequest(http.MethodOptions, "https://opengent.example.com/api/v1/me", nil)
			req.Header.Set("Origin", origin)
			req.Header.Set("Access-Control-Request-Method", http.MethodGet)
			req.Header.Set("Access-Control-Request-Headers", strings.Join(sdkHeaders, ", "))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusNoContent {
				t.Fatalf("origin %q preflight: got status %d, want %d", origin, rec.Code, http.StatusNoContent)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != origin {
				t.Fatalf("origin %q: Allow-Origin = %q, want %q", origin, got, origin)
			}
			allowSet := parseCommaHeaderValues(rec.Header().Values("Access-Control-Allow-Headers"))
			for _, h := range sdkHeaders {
				if !allowSet[strings.ToLower(h)] {
					t.Errorf("apiCORS Allow-Headers %v missing exact header token %q", allowSet, h)
				}
			}
			if allowSet["range"] {
				t.Errorf("apiCORS Allow-Headers %v must not allow Range (D-152 scopes Range to instanceProxy)", allowSet)
			}
		}

		stripped := httptest.NewRequest(http.MethodOptions, "https://opengent.example.com/api/v1/me", nil)
		stripped.Header.Set("Access-Control-Request-Method", http.MethodGet)
		stripped.Header.Set("Access-Control-Request-Headers", "authorization")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, stripped)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("missing Origin preflight: got status %d, want %d", rec.Code, http.StatusForbidden)
		}
	})

	t.Run("instanceProxy preflight requires allowlisted Origin and covers all T3 Runtime + OpenGent headers as exact tokens", func(t *testing.T) {
		proxy := NewInstanceProxy(InstanceOptions{
			EnvDomain:      "env.opengent.example.com",
			AllowedOrigins: allowedOrigins,
		})
		const instanceURL = "https://ins-01j00000000000000000000000.env.opengent.example.com/.well-known/t3/environment"

		instanceHeaders := []string{
			"Authorization",
			"Content-Type",
			"Content-Encoding",
			"DPoP",
			"If-None-Match",
			"If-Modified-Since",
			"Range",
			"X-OpenGent-Authorization",
			"X-OpenGent-Client-Version",
			"X-Requested-With",
			"X-T3-Orchestration-Protocol",
			"traceparent",
			"tracestate",
			"b3",
		}

		for _, origin := range []string{"https://opengent.example.com", "t3code://app", "t3code-dev://app"} {
			req := httptest.NewRequest(http.MethodOptions, instanceURL, nil)
			req.Header.Set("Origin", origin)
			req.Header.Set("Access-Control-Request-Method", http.MethodGet)
			req.Header.Set("Access-Control-Request-Headers", strings.Join(instanceHeaders, ", "))
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, req)

			if rec.Code != http.StatusNoContent {
				t.Fatalf("origin %q instance preflight: got status %d, want %d", origin, rec.Code, http.StatusNoContent)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != origin {
				t.Fatalf("origin %q: Allow-Origin = %q, want %q", origin, got, origin)
			}
			if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
				t.Fatalf("origin %q: Allow-Credentials = %q, want true", origin, got)
			}
			allowSet := parseCommaHeaderValues(rec.Header().Values("Access-Control-Allow-Headers"))
			for _, h := range instanceHeaders {
				if !allowSet[strings.ToLower(h)] {
					t.Errorf("instanceProxy Allow-Headers %v missing exact header token %q", allowSet, h)
				}
			}
		}

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodOptions, instanceURL, nil)
		req.Header.Set("Access-Control-Request-Method", http.MethodGet)
		req.Header.Set("Access-Control-Request-Headers", "x-opengent-authorization")
		proxy.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("missing Origin instance preflight: got status %d, want %d", rec.Code, http.StatusForbidden)
		}
	})

	t.Run("instanceProxy preserves Range request header and Content-Range CORS exposure", func(t *testing.T) {
		in := httptest.NewRequest(http.MethodGet, "https://ins-01j00000000000000000000000.env.opengent.example.com/api/fs/read", nil)
		in.Header.Set("Range", "bytes=-512")
		in.Header.Set("X-OpenGent-Client-Version", "1.5")
		in.Header.Set(AuthorizationHeader, "Bearer platform-token")
		out := in.Clone(in.Context())
		scrubInstanceForwardRequest(in, out)
		if out.Header.Get("X-OpenGent-Client-Version") != "" {
			t.Fatal("client version reached instance")
		}
		if got := out.Header.Get("Range"); got != "bytes=-512" {
			t.Fatalf("Range header after scrub = %q, want %q", got, "bytes=-512")
		}
		if got := out.Header.Get(AuthorizationHeader); got != "" {
			t.Fatalf("%s must be stripped before forwarding, got %q", AuthorizationHeader, got)
		}

		p := &instanceProxy{o: InstanceOptions{AllowedOrigins: allowedOrigins}}
		for _, origin := range []string{"https://opengent.example.com", "t3code://app", "t3code-dev://app"} {
			req := httptest.NewRequest(http.MethodGet, "https://ins-01j00000000000000000000000.env.opengent.example.com/api/fs/read", nil)
			req.Header.Set("Origin", origin)
			resp := &http.Response{
				StatusCode: http.StatusPartialContent,
				Request:    req,
				Header: http.Header{
					"Access-Control-Allow-Origin":   {"*"},
					"Access-Control-Expose-Headers": {"ETag", "Content-Range, X-Custom"},
					"Content-Range":                 {"bytes 512-1023/1024"},
				},
			}
			if err := p.modifyResponse(resp); err != nil {
				t.Fatalf("origin %q modifyResponse: %v", origin, err)
			}
			if got := resp.Header.Get("Access-Control-Allow-Origin"); got != origin {
				t.Fatalf("origin %q: Allow-Origin = %q, want %q", origin, got, origin)
			}
			if got := resp.Header.Get("Content-Range"); got != "bytes 512-1023/1024" {
				t.Fatalf("origin %q: Content-Range = %q, want preserved partial range", origin, got)
			}
			exposed := parseCommaHeaderValues(resp.Header.Values("Access-Control-Expose-Headers"))
			for _, hdr := range []string{"etag", "content-range", "x-custom"} {
				if !exposed[hdr] {
					t.Errorf("origin %q: Access-Control-Expose-Headers %v missing %q", origin, exposed, hdr)
				}
			}
		}

		for _, tc := range []struct {
			name   string
			origin string
		}{
			{name: "disallowed origin", origin: "https://evil.example"},
			{name: "missing origin", origin: ""},
		} {
			req := httptest.NewRequest(http.MethodGet, "https://ins-01j00000000000000000000000.env.opengent.example.com/api/fs/read", nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			resp := &http.Response{
				StatusCode: http.StatusPartialContent,
				Request:    req,
				Header: http.Header{
					"Access-Control-Allow-Origin":      {"*"},
					"Access-Control-Allow-Credentials": {"true"},
					"Access-Control-Expose-Headers":    {"ETag", "Content-Range"},
					"Content-Range":                    {"bytes 512-1023/1024"},
				},
			}
			if err := p.modifyResponse(resp); err != nil {
				t.Fatalf("%s modifyResponse: %v", tc.name, err)
			}
			if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
				t.Fatalf("%s: Allow-Origin = %q, want empty", tc.name, got)
			}
			if got := resp.Header.Get("Access-Control-Allow-Credentials"); got != "" {
				t.Fatalf("%s: Allow-Credentials = %q, want empty", tc.name, got)
			}
		}
	})

	t.Run("live httpCors.ts parity guard rejects missing or commented D-152 tokens and malformed syntax", func(t *testing.T) {
		validSrc := `
import { ORCHESTRATION_PROTOCOL_HEADER } from "@t3tools/contracts/environment";
// "ignored-header" ]
export const browserApiCorsAllowedHeaders = [
  "authorization",
  // "commented-unknown"
  'range',
  /* "block-commented-unknown" ] */
  ORCHESTRATION_PROTOCOL_HEADER,
] as const;
export const browserApiCorsExposedHeaders = ["etag", 'content-range'] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", 't3code-dev://app'] as const;
`
		if errs := verifyLiveHTTPCorsContract(validSrc, allowedOrigins); len(errs) != 0 {
			t.Fatalf("valid synthetic httpCors.ts failed: %v", errs)
		}
		if errs := verifyLiveHTTPCorsContract(strings.ReplaceAll(validSrc, "\n", "\r\n"), allowedOrigins); len(errs) != 0 {
			t.Fatalf("valid CRLF synthetic httpCors.ts failed: %v", errs)
		}
		validMixedCaseSrc := `
import { ORCHESTRATION_PROTOCOL_HEADER } from "@t3tools/contracts/environment";
export const browserApiCorsAllowedHeaders = ["Authorization", "Range", ORCHESTRATION_PROTOCOL_HEADER] as const;
export const browserApiCorsExposedHeaders = ["ETag", "Content-Range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`
		if errs := verifyLiveHTTPCorsContract(validMixedCaseSrc, allowedOrigins); len(errs) != 0 {
			t.Fatalf("valid mixed-case synthetic httpCors.ts failed: %v", errs)
		}
		for _, tc := range []struct {
			name      string
			src       string
			wantToken string
		}{
			{
				name: "missing range in allowed headers",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `"range"`,
			},
			{
				name: "line-commented range in allowed headers",
				src: `
export const browserApiCorsAllowedHeaders = [
  "authorization",
  // "range",
] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `"range"`,
			},
			{
				name: "block-commented range in allowed headers",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", /* "range" */] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `"range"`,
			},
			{
				name: "missing etag in exposed headers",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `"etag"`,
			},
			{
				name: "line-commented etag in exposed headers",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = [
  // "etag",
  "content-range",
] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `"etag"`,
			},
			{
				name: "block-commented etag in exposed headers",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = [/* "etag", */ "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `"etag"`,
			},
			{
				name: "missing content-range in exposed headers",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `"content-range"`,
			},
			{
				name: "line-commented content-range in exposed headers",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = [
  "etag",
  // "content-range",
] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `"content-range"`,
			},
			{
				name: "block-commented content-range in exposed headers",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", /* "content-range" */] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `"content-range"`,
			},
			{
				name: "declaration inside comment is ignored",
				src: `
// export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "browserApiCorsAllowedHeaders",
			},
			{
				name: "declaration inside string literal is ignored",
				src: `
export const doc = 'export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;';
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "browserApiCorsExposedHeaders",
			},
			{
				name: "unterminated block comment fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
/* unterminated
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
`,
				wantToken: "unterminated block comment",
			},
			{
				name: "spread element in array fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range", ...extraHeaders] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "unsupported character '.'",
			},
			{
				name: "template interpolation fails closed",
				src: "export const browserApiCorsAllowedHeaders = [\"authorization\", `${rangeHeader}`] as const;\n" +
					"export const browserApiCorsExposedHeaders = [\"etag\", \"content-range\"] as const;\n" +
					"export const DESKTOP_RENDERER_ORIGINS = [\"t3code://app\", \"t3code-dev://app\"] as const;\n",
				wantToken: "template interpolation",
			},
			{
				name: "unexpected runtime allowed header fails",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range", "x-new-runtime-header"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `"x-new-runtime-header"`,
			},
			{
				name: "unexpected single-quoted desktop origin fails",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", 'https://evil.example'] as const;
`,
				wantToken: `"https://evil.example"`,
			},
			{
				name: "unknown identifier in allowed headers fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range", UNKNOWN_HEADER_CONST] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `unsupported identifier "UNKNOWN_HEADER_CONST"`,
			},
			{
				name: "duplicate declaration fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const browserApiCorsExposedHeaders = ["etag"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "duplicate declaration",
			},
			{
				name: "escaped newline in range literal fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "ra\nge"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `unsupported escape sequence \n`,
			},
			{
				name: "escaped carriage return in range literal fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "\range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `unsupported escape sequence \r`,
			},
			{
				name: "unicode escape in exposed header fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-\u0072ange"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `unsupported escape sequence \u`,
			},
			{
				name: "computed filter suffix on exposed headers fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"].filter(h => h !== "content-range");
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "unsupported character '.'",
			},
			{
				name: "multiline slice suffix on allowed headers fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"]
  .slice(0, 1);
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "unsupported character '.'",
			},
			{
				name: "concat suffix on desktop origins fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"].concat(["https://evil.example"]);
`,
				wantToken: "unsupported character '.'",
			},
			{
				name: "post-declaration mutation reference fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"];
browserApiCorsExposedHeaders.pop();
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "unsupported character '.'",
			},
			{
				name: "non-const type assertion suffix fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as string[];
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "unsupported type assertion",
			},
			{
				name: "nested block declaration fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
if (false) {
  const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
}
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "unsupported character '('",
			},
			{
				name: "bare CR after line comment hiding slice suffix fails closed",
				src: "export const browserApiCorsAllowedHeaders = [\"authorization\", \"range\"] as const;\n" +
					"export const browserApiCorsExposedHeaders = [\"etag\", \"content-range\"] // comment\r.slice(0, 1);\n" +
					"export const DESKTOP_RENDERER_ORIGINS = [\"t3code://app\", \"t3code-dev://app\"] as const;\n",
				wantToken: "unsupported bare CR line terminator",
			},
			{
				name: "U+2028 after line comment hiding slice suffix fails closed",
				src: "export const browserApiCorsAllowedHeaders = [\"authorization\", \"range\"] as const;\n" +
					"export const browserApiCorsExposedHeaders = [\"etag\", \"content-range\"] // comment\u2028.slice(0, 1);\n" +
					"export const DESKTOP_RENDERER_ORIGINS = [\"t3code://app\", \"t3code-dev://app\"] as const;\n",
				wantToken: "U+2028",
			},
			{
				name: "U+2029 after line comment hiding slice suffix fails closed",
				src: "export const browserApiCorsAllowedHeaders = [\"authorization\", \"range\"] as const;\n" +
					"export const browserApiCorsExposedHeaders = [\"etag\", \"content-range\"] // comment\u2029.slice(0, 1);\n" +
					"export const DESKTOP_RENDERER_ORIGINS = [\"t3code://app\", \"t3code-dev://app\"] as const;\n",
				wantToken: "U+2029",
			},
			{
				name: "unicode-escaped identifier \\u0048 mutation fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"];
browserApiCorsExposed\u0048eaders.pop();
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "unsupported character '\\\\'",
			},
			{
				name: "unicode-escaped identifier \\u{48} mutation fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"];
browserApiCorsExposed\u{48}eaders.pop();
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "unsupported character '\\\\'",
			},
			{
				name: "known identifier imported from untrusted module fails closed",
				src: `
import { ORCHESTRATION_PROTOCOL_HEADER } from "./untrusted";
export const browserApiCorsAllowedHeaders = ["authorization", "range", ORCHESTRATION_PROTOCOL_HEADER] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: `must be imported from "@t3tools/contracts/environment"`,
			},
			{
				name: "leading U+00A0 in content-range fails closed",
				src: "export const browserApiCorsAllowedHeaders = [\"authorization\", \"range\"] as const;\n" +
					"export const browserApiCorsExposedHeaders = [\"etag\", \"\u00a0content-range\"] as const;\n" +
					"export const DESKTOP_RENDERER_ORIGINS = [\"t3code://app\", \"t3code-dev://app\"] as const;\n",
				wantToken: "invalid HTTP header field name",
			},
			{
				name: "leading U+00A0 in range fails closed",
				src: "export const browserApiCorsAllowedHeaders = [\"authorization\", \"\u00a0range\"] as const;\n" +
					"export const browserApiCorsExposedHeaders = [\"etag\", \"content-range\"] as const;\n" +
					"export const DESKTOP_RENDERER_ORIGINS = [\"t3code://app\", \"t3code-dev://app\"] as const;\n",
				wantToken: "invalid HTTP header field name",
			},
			{
				name: "empty header name fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range", ""] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "invalid HTTP header field name",
			},
			{
				name: "embedded whitespace in exposed header fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range", "x bad"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "invalid HTTP header field name",
			},
			{
				name: "leading ASCII space in range fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", " range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "invalid HTTP header field name",
			},
			{
				name: "invalid comma separator inside single exposed header fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag, content-range"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "invalid HTTP header field name",
			},
			{
				name: "invalid colon separator inside exposed header fails closed",
				src: `
export const browserApiCorsAllowedHeaders = ["authorization", "range"] as const;
export const browserApiCorsExposedHeaders = ["etag", "content-range", "x:bad"] as const;
export const DESKTOP_RENDERER_ORIGINS = ["t3code://app", "t3code-dev://app"] as const;
`,
				wantToken: "invalid HTTP header field name",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				errs := verifyLiveHTTPCorsContract(tc.src, allowedOrigins)
				if len(errs) == 0 || !strings.Contains(strings.Join(errs, "; "), tc.wantToken) {
					t.Fatalf("expected contract error mentioning %s, got %v", tc.wantToken, errs)
				}
			})
		}
	})

	t.Run("live parity with t3code/apps/server/src/httpCors.ts when submodule is checked out", func(t *testing.T) {
		httpCorsPath := filepath.Join("..", "..", "..", "t3code", "apps", "server", "src", "httpCors.ts")
		raw, err := os.ReadFile(httpCorsPath)
		if errors.Is(err, os.ErrNotExist) {
			t.Skip("t3code submodule not checked out; skipping live httpCors.ts parity check")
		}
		if err != nil {
			t.Fatalf("read %s: %v", httpCorsPath, err)
		}
		for _, problem := range verifyLiveHTTPCorsContract(string(raw), allowedOrigins) {
			t.Errorf("%s (%s)", problem, httpCorsPath)
		}
	})
}
