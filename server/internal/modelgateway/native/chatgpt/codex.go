// 来源：yetone/magpie internal/provider/codex_request.go、codex_names.go、codex_strict.go、
// codex_expired.go、signin_revoked.go、codex_models.go、subscription_usage.go 与
// internal/gateway/codex_limits.go @36f6f507ae873249e3bde3d482147e6a5dc80e01（MIT，见 ../../LICENSE.magpie 与 ../../UPSTREAM.md）。
package chatgpt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	RoutingHintHeader = "X-Codex-Routing-Hint"

	DefaultInstructions = "You are Codex, based on GPT-5. You are running as a coding agent in the Codex CLI on a user's computer."

	maxUsageBody  = 1 << 20
	maxModelsBody = 4 << 20
)

var (
	expiredWordsRE = regexp.MustCompile(`(?i)\btoken_expired\b|authentication token (is|has) expired|please try refreshing it`)
	revokedWordsRE = regexp.MustCompile(`(?i)\btoken_revoked\b|\btoken_invalidated\b|\brefresh_token_(reused|invalidated|expired|revoked)\b|\binvalid_grant\b|invalidated oauth token|(token|sign-in) (has been|was) revoked`)
	gptVersionRE   = regexp.MustCompile(`^gpt-(\d+)(?:\.(\d+))?(?:$|-)`)
	codexNameOKRE  = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
	semverRE       = regexp.MustCompile(`\d+\.\d+\.\d+`)
	lookaroundRE   = regexp.MustCompile(`\(\?[=!<]`)
)

func IsTokenExpired(status int, body []byte) bool {
	return status == http.StatusUnauthorized && expiredWordsRE.Match(body)
}

func IsTokenRevoked(status int, body []byte) bool {
	return status == http.StatusUnauthorized && revokedWordsRE.Match(body)
}

func ClientHeaders(h http.Header, ver string) {
	if strings.TrimSpace(ver) == "" {
		ver = CodexClientVersion
	}
	h.Set("originator", "codex_cli_rs")
	h.Set("User-Agent", codexUserAgent(ver))
}

func codexUserAgent(ver string) string {
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x86_64"
	case "arm64":
		if runtime.GOOS == "linux" {
			arch = "aarch64"
		}
	}
	switch runtime.GOOS {
	case "darwin":
		return "codex_cli_rs/" + ver + " (Mac OS 15.0.0; " + arch + ") Apple_Terminal/455"
	case "windows":
		return "codex_cli_rs/" + ver + " (Windows 10.0.26100; " + arch + ") WindowsTerminal"
	default:
		return "codex_cli_rs/" + ver + " (Ubuntu 24.4.0; " + arch + ") xterm-256color"
	}
}

func IsCodexOwnClient(originator, ua string) bool {
	o := strings.TrimSpace(originator)
	return strings.HasPrefix(strings.ToLower(o), "codex") && strings.HasPrefix(ua, o+"/")
}

func newerVersion(a, b string) string {
	av := semverRE.FindString(a)
	bv := semverRE.FindString(b)
	if bv == "" {
		return a
	}
	if av == "" {
		return bv
	}
	ap := strings.Split(av, ".")
	bp := strings.Split(bv, ".")
	for i := 0; i < 3; i++ {
		ai, _ := strconv.Atoi(ap[i])
		bi, _ := strconv.Atoi(bp[i])
		if bi > ai {
			return bv
		}
		if ai > bi {
			return av
		}
	}
	return av
}

type RequestHeaderMeta struct {
	PromptCacheKey string
	Model          string
	ServiceTier    string
}

var codexNullLiteral = []byte("null")

func decodeCodexJSONString(raw []byte) (string, bool) {
	if len(raw) == 0 || bytes.Equal(raw, codexNullLiteral) {
		return "", true
	}
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		return string(inner), true
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func extractCodexHeaderMeta(body []byte, wantSession, wantRouting bool) (meta RequestHeaderMeta, sessionOK, routingOK bool) {
	var (
		rawKey, rawModel, rawTier []byte
		seen                      uint8
		needSlow                  bool
	)
	ok := wire.VisitObjectFields(body, func(f wire.TopLevelField) bool {
		if f.HasEscape || f.HasNonASCII {
			needSlow = true
			return false
		}
		k := body[f.KeyStart+1 : f.KeyEnd-1]
		switch string(k) {
		case "prompt_cache_key":
			if seen&(1<<0) != 0 {
				needSlow = true
				return false
			}
			seen |= 1 << 0
			rawKey = body[f.ValStart:f.ValEnd]
		case "model":
			if seen&(1<<1) != 0 {
				needSlow = true
				return false
			}
			seen |= 1 << 1
			rawModel = body[f.ValStart:f.ValEnd]
		case "service_tier":
			if seen&(1<<2) != 0 {
				needSlow = true
				return false
			}
			seen |= 1 << 2
			rawTier = body[f.ValStart:f.ValEnd]
		default:
			switch len(k) {
			case 5:
				if wire.EqualFoldASCIIBytes(k, "model") {
					needSlow = true
					return false
				}
			case 12:
				if wire.EqualFoldASCIIBytes(k, "service_tier") {
					needSlow = true
					return false
				}
			case 16:
				if wire.EqualFoldASCIIBytes(k, "prompt_cache_key") {
					needSlow = true
					return false
				}
			}
		}
		return true
	})
	if needSlow {
		if wantSession {
			var v struct {
				Key string `json:"prompt_cache_key"`
			}
			if json.Unmarshal(body, &v) == nil {
				meta.PromptCacheKey = v.Key
				sessionOK = true
			}
		}
		if wantRouting {
			var fields struct {
				Model       string `json:"model"`
				ServiceTier string `json:"service_tier"`
			}
			if json.Unmarshal(body, &fields) == nil {
				meta.Model = fields.Model
				meta.ServiceTier = fields.ServiceTier
				routingOK = true
			}
		}
		return meta, sessionOK, routingOK
	}
	if !ok {
		return RequestHeaderMeta{}, false, false
	}
	if wantSession {
		if key, kok := decodeCodexJSONString(rawKey); kok {
			meta.PromptCacheKey = key
			sessionOK = true
		}
	}
	if wantRouting {
		model, mok := decodeCodexJSONString(rawModel)
		tier, tok := decodeCodexJSONString(rawTier)
		if mok && tok {
			meta.Model = model
			meta.ServiceTier = tier
			routingOK = true
		}
	}
	return meta, sessionOK, routingOK
}

func ApplyRequestHeaders(h http.Header, accessToken, accountID string, body []byte, incoming http.Header, isResponses bool) {
	var meta RequestHeaderMeta
	var sessionOK, routingOK bool
	if body != nil {
		meta, sessionOK, routingOK = extractCodexHeaderMeta(body, true, isResponses)
	}
	applyRequestHeadersCore(h, accessToken, accountID, body != nil, meta, sessionOK, routingOK, incoming, isResponses)
}

func ApplyRequestHeadersWithMeta(h http.Header, accessToken, accountID string, hasBody bool, meta RequestHeaderMeta, incoming http.Header, isResponses bool) {
	applyRequestHeadersCore(h, accessToken, accountID, hasBody, meta, hasBody, hasBody && isResponses, incoming, isResponses)
}

func applyRequestHeadersCore(h http.Header, accessToken, accountID string, hasBody bool, meta RequestHeaderMeta, sessionOK, routingOK bool, incoming http.Header, isResponses bool) {
	h.Set("Authorization", "Bearer "+accessToken)
	if strings.TrimSpace(accountID) != "" {
		h.Set("chatgpt-account-id", strings.TrimSpace(accountID))
	}
	// external: Official Codex CLI never sends OpenAI-Beta over HTTP (only on WebSocket handshake; Magpie 6c3d34064).
	h.Del("OpenAI-Beta")

	inVer := ""
	if incoming != nil {
		inVer = incoming.Get("version")
	}
	ver := newerVersion(CodexClientVersion, inVer)
	h.Set("version", ver)

	kept := false
	if incoming != nil {
		o := strings.TrimSpace(incoming.Get("originator"))
		ua := incoming.Get("User-Agent")
		if IsCodexOwnClient(o, ua) {
			rest := ua[len(o)+1:]
			if m := semverRE.FindStringIndex(rest); m != nil && m[0] == 0 {
				end := m[1]
				for end < len(rest) && rest[end] != ' ' {
					end++
				}
				h.Set("originator", o)
				h.Set("User-Agent", o+"/"+ver+rest[end:])
				kept = true
			}
		}
		if g := strings.TrimSpace(incoming.Get("X-Codex-Guardian")); g != "" {
			h.Set("X-Codex-Guardian", g)
		}
	}
	if !kept {
		ClientHeaders(h, ver)
	}
	if !hasBody {
		return
	}
	h.Set("Accept", "text/event-stream")
	applySessionKeyHeader(h, meta.PromptCacheKey, sessionOK)
	if isResponses {
		applyRoutingHintValues(h, meta.Model, meta.ServiceTier, routingOK)
	}
}

func applySessionKeyHeader(h http.Header, key string, ok bool) {
	h.Del("session_id")
	h.Del("conversation_id")
	if ok && key != "" {
		h.Set("session-id", key)
		h.Set("thread-id", key)
	}
}

func applyRoutingHintValues(h http.Header, model, serviceTier string, ok bool) {
	h.Del(RoutingHintHeader)
	if h.Get("X-Codex-Guardian") == "reviewer" {
		return
	}
	if !ok || model == "" {
		return
	}
	v := "model=" + model
	if serviceTier != "" {
		v += ";tier=" + serviceTier
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return
		}
	}
	h.Set(RoutingHintHeader, v)
}

func ApplyRoutingHint(h http.Header, body []byte) {
	meta, _, ok := extractCodexHeaderMeta(body, false, true)
	applyRoutingHintValues(h, meta.Model, meta.ServiceTier, ok)
}

func RewriteResponsesBody(body []byte, modelOverride string) []byte {
	out, _, _ := RewriteResponsesBodyWithMeta(body, modelOverride)
	return out
}

func RewriteResponsesBodyWithMeta(body []byte, modelOverride string) ([]byte, RequestHeaderMeta, bool) {
	if len(bytes.TrimSpace(body)) == 0 {
		return body, RequestHeaderMeta{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil || m == nil {
		return body, RequestHeaderMeta{}, false
	}
	if strings.TrimSpace(modelOverride) != "" {
		m["model"] = strings.TrimSpace(modelOverride)
	}
	for _, k := range []string{
		"max_output_tokens", "max_completion_tokens", "temperature", "top_p",
		"previous_response_id", "user", "safety_identifier", "prompt_cache_options",
	} {
		delete(m, k)
	}
	if m["service_tier"] == "fast" {
		m["service_tier"] = "priority"
	}
	if t := m["service_tier"]; t != "priority" && t != "ultrafast" {
		delete(m, "service_tier")
	}

	model, _ := m["model"].(string)
	if s, ok := m["input"].(string); ok {
		m["input"] = []any{map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{map[string]any{
				"type": "input_text",
				"text": s,
			}},
		}}
	}
	input, _ := m["input"].([]any)
	input = rewriteCodexInput(input, codexOwnBody(m))
	own, _ := m["instructions"].(string)
	if k, _ := m["prompt_cache_key"].(string); k == "" {
		if k = conversationKey(own, input); k != "" {
			m["prompt_cache_key"] = k
		}
	}

	lite := strings.TrimSpace(own) == "" && isCodexLite(m, input)
	codexInstr := ""
	if !lite {
		codexInstr = DefaultInstructions
	}
	if strings.TrimSpace(own) != "" {
		if firstLine(own) == firstLine(codexInstr) {
			codexInstr = own
		} else {
			input = append([]any{developerMessage(own)}, input...)
		}
	}
	if codexInstr != "" && InstructionsAfterInput(model) {
		input = append([]any{developerMessage(codexInstr)}, input...)
		codexInstr = ""
		delete(m, "instructions")
	}
	if input == nil {
		input = []any{}
	}
	m["input"] = input
	if codexInstr != "" {
		m["instructions"] = codexInstr
	}
	m["store"] = false
	m["stream"] = true
	if tc, ok := m["tool_choice"]; !ok || tc == nil || tc == "" {
		m["tool_choice"] = "auto"
	}
	declareSearch(m)
	rewriteCodexToolNames(m)
	rewriteCodexToolStrict(m)
	if _, ok := m["parallel_tool_calls"]; !ok {
		m["parallel_tool_calls"] = true
	}
	if _, ok := m["text"]; !ok {
		m["text"] = map[string]any{"verbosity": "medium"}
	}

	reasoning, _ := m["reasoning"].(map[string]any)
	effort, _ := reasoning["effort"].(string)
	if effort == "ultra" {
		reasoning["effort"] = "max"
	}
	if effort == "none" {
		delete(m, "include")
	} else {
		if reasoning != nil && !lite {
			if _, ok := reasoning["summary"]; !ok {
				reasoning["summary"] = "auto"
			}
		}
		include, _ := m["include"].([]any)
		if !slices.Contains(include, any("reasoning.encrypted_content")) {
			include = append(include, "reasoning.encrypted_content")
		}
		m["include"] = include
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(m) != nil {
		return body, RequestHeaderMeta{}, false
	}
	out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	for k := range m {
		switch k {
		case "model", "service_tier", "prompt_cache_key":
			if v := m[k]; v != nil {
				if _, isStr := v.(string); !isStr {
					return out, RequestHeaderMeta{}, false
				}
			}
		default:
			if strings.EqualFold(k, "model") || strings.EqualFold(k, "service_tier") || strings.EqualFold(k, "prompt_cache_key") {
				return out, RequestHeaderMeta{}, false
			}
		}
	}
	meta := RequestHeaderMeta{
		Model: model,
	}
	meta.PromptCacheKey, _ = m["prompt_cache_key"].(string)
	meta.ServiceTier, _ = m["service_tier"].(string)
	return out, meta, true
}

func InstructionsAfterInput(model string) bool {
	if i := strings.LastIndexByte(model, '/'); i >= 0 {
		model = model[i+1:]
	}
	g := gptVersionRE.FindStringSubmatch(strings.ToLower(model))
	if g == nil {
		return false
	}
	major, _ := strconv.Atoi(g[1])
	minor, _ := strconv.Atoi(g[2])
	return major > 6 || (major == 6 && minor >= 2)
}

func developerMessage(text string) map[string]any {
	return map[string]any{
		"type": "message",
		"role": "developer",
		"content": []any{map[string]any{
			"type": "input_text",
			"text": text,
		}},
	}
}

func conversationKey(instructions string, input []any) string {
	h := sha256.New()
	h.Write([]byte(instructions))
	user := false
	for _, item := range input {
		b, _ := json.Marshal(item)
		h.Write(b)
		if it, _ := item.(map[string]any); it["role"] == "user" {
			user = true
			break
		}
	}
	if !user {
		return ""
	}
	s := hex.EncodeToString(h.Sum(nil))
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32]
}

// external: ChatGPT Codex backend enforces a 64-character limit on tool call IDs.
func BoundCallID(id string) string {
	if len(id) <= 64 {
		return id
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(id)))
	return hex.EncodeToString(sum[:])
}

func codexOwnBody(m map[string]any) bool {
	meta, _ := m["client_metadata"].(map[string]any)
	if len(meta) == 0 {
		return false
	}
	v, _ := meta["x-codex-installation-id"].(string)
	return strings.TrimSpace(v) != ""
}

func rewriteCodexInput(input []any, keepIDs bool) []any {
	calls := map[string]string{}
	for _, item := range input {
		it, _ := item.(map[string]any)
		id, _ := it["call_id"].(string)
		switch it["type"] {
		case "function_call", "function_call_output", "local_shell_call", "local_shell_call_output",
			"custom_tool_call", "custom_tool_call_output", "tool_search_call", "tool_search_output":
			if b := BoundCallID(id); b != id {
				id = b
				it["call_id"] = id
			}
		}
		switch it["type"] {
		case "function_call":
			calls[strings.TrimSpace(id)] = "function_call_output"
		case "local_shell_call":
			calls[strings.TrimSpace(id)] = "local_shell_call_output"
		case "custom_tool_call":
			calls[strings.TrimSpace(id)] = "custom_tool_call_output"
		}
	}
	out := make([]any, 0, len(input))
	for _, item := range input {
		it, ok := item.(map[string]any)
		if !ok {
			out = append(out, item)
			continue
		}
		if it["type"] == "item_reference" {
			continue
		}
		if (it["type"] == "function_call_output" || it["type"] == "custom_tool_call_output") &&
			(it["call_id"] == nil || it["call_id"] == "") {
			out = append(out, it)
			continue
		}
		if keepIDs {
			// external: A reasoning item keeps its id only alongside encrypted_content so backend never 404s (Magpie 6c3d34064).
			if it["type"] == "reasoning" {
				enc, _ := it["encrypted_content"].(string)
				if strings.TrimSpace(enc) == "" {
					delete(it, "id")
				}
			}
		} else {
			delete(it, "id")
			if t := it["type"]; t == nil || t == "message" || t == "reasoning" {
				delete(it, "status")
			}
		}
		switch t, _ := it["type"].(string); t {
		case "function_call_output", "custom_tool_call_output", "local_shell_call_output":
			id, _ := it["call_id"].(string)
			id = strings.TrimSpace(id)
			want := calls[id]
			if want != t && (t != "function_call_output" || want != "local_shell_call_output") {
				it = orphanOutput(it, id)
			}
		}
		if it["role"] == "system" && (it["type"] == nil || it["type"] == "message") {
			it["role"] = "developer"
		}
		out = append(out, it)
	}
	return out
}

func orphanOutput(it map[string]any, id string) map[string]any {
	name, _ := it["name"].(string)
	if name == "" {
		name = "tool"
	}
	if id == "" {
		id = "unknown"
	}
	text, ok := it["output"].(string)
	if !ok {
		b, _ := json.Marshal(it["output"])
		text = string(b)
	}
	if len(text) > 16000 {
		text = strings.ToValidUTF8(text[:16000], "") + "\n...[truncated]"
	}
	return map[string]any{
		"type":    "message",
		"role":    "assistant",
		"content": "[Previous " + name + " result; call_id=" + id + "]: " + text,
	}
}

func isCodexLite(m map[string]any, input []any) bool {
	if r, _ := m["reasoning"].(map[string]any); r["context"] == "all_turns" {
		return true
	}
	for _, raw := range input {
		if it, _ := raw.(map[string]any); it["type"] == "additional_tools" {
			return true
		}
	}
	return false
}

func cachedSearch() map[string]any {
	return map[string]any{"type": "web_search", "external_web_access": false}
}

func declareSearch(m map[string]any) bool {
	input, ok := m["input"].([]any)
	if !ok {
		return false
	}
	searched, offered := false, false
	var additional map[string]any
	for _, raw := range input {
		it, _ := raw.(map[string]any)
		switch it["type"] {
		case "web_search_call":
			searched = true
		case "additional_tools":
			tools, _ := it["tools"].([]any)
			if declaresSearch(tools) {
				return false
			}
			offered = offered || len(tools) > 0
			if additional == nil {
				additional = it
			}
		}
	}
	if !searched {
		return false
	}
	var tools []any
	switch t := m["tools"].(type) {
	case nil:
	case []any:
		tools = t
	default:
		return false
	}
	if declaresSearch(tools) {
		return false
	}
	offered = offered || len(tools) > 0
	reasoning, _ := m["reasoning"].(map[string]any)
	lite := additional != nil || reasoning["context"] == "all_turns"
	switch {
	case additional != nil:
		have, _ := additional["tools"].([]any)
		additional["tools"] = append(have, cachedSearch())
	case lite:
		m["input"] = append([]any{map[string]any{
			"type":  "additional_tools",
			"role":  "developer",
			"tools": []any{cachedSearch()},
		}}, input...)
	default:
		m["tools"] = append(tools, cachedSearch())
	}
	if !offered {
		switch c := m["tool_choice"].(type) {
		case nil:
			m["tool_choice"] = "none"
		case string:
			if c == "" || c == "auto" || c == "none" {
				m["tool_choice"] = "none"
			}
		}
	}
	return true
}

func declaresSearch(tools []any) bool {
	for _, raw := range tools {
		t, _ := raw.(map[string]any)
		typ, _ := t["type"].(string)
		name, _ := t["name"].(string)
		switch {
		case strings.HasPrefix(typ, "web_search"):
			return true
		case typ == "function" && name == "web.run":
			return true
		case typ == "namespace" && name == "web":
			inner, _ := t["tools"].([]any)
			for _, rawInner := range inner {
				f, _ := rawInner.(map[string]any)
				if f["type"] == "function" && f["name"] == "run" {
					return true
				}
			}
		}
	}
	return false
}

func CodexToolName(name string) string {
	if codexNameOKRE.MatchString(name) {
		return name
	}
	b := []byte(name)
	out := make([]byte, 0, len(b)+9)
	for _, c := range b {
		if c == '_' || c == '.' || c == '-' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			out = append(out, c)
		} else {
			out = append(out, '_')
		}
	}
	if len(out) > 55 {
		out = out[:55]
	}
	sum := sha256.Sum256(b)
	return string(out) + "_" + hex.EncodeToString(sum[:4])
}

func rewriteCodexToolNames(m map[string]any) {
	fix := func(o map[string]any) {
		if n, ok := o["name"].(string); ok {
			if c := CodexToolName(n); c != n {
				o["name"] = c
			}
		}
	}
	var fixTools func(ts []any)
	fixTools = func(ts []any) {
		for _, raw := range ts {
			t, _ := raw.(map[string]any)
			switch t["type"] {
			case "function", "custom":
				fix(t)
			case "namespace":
				nested, _ := t["tools"].([]any)
				fixTools(nested)
			}
		}
	}
	if ts, ok := m["tools"].([]any); ok {
		fixTools(ts)
	}
	if input, ok := m["input"].([]any); ok {
		for _, raw := range input {
			it, _ := raw.(map[string]any)
			switch it["type"] {
			case "function_call", "custom_tool_call":
				fix(it)
			case "additional_tools", "tool_search_output":
				nested, _ := it["tools"].([]any)
				fixTools(nested)
			}
		}
	}
	if tc, ok := m["tool_choice"].(map[string]any); ok {
		switch tc["type"] {
		case "function", "custom":
			fix(tc)
		case "allowed_tools":
			nested, _ := tc["tools"].([]any)
			fixTools(nested)
		}
	}
}

func rewriteCodexToolStrict(m map[string]any) {
	var fixTools func(ts []any)
	fixTools = func(ts []any) {
		for _, raw := range ts {
			tm, _ := raw.(map[string]any)
			switch tm["type"] {
			case "function":
				fixStrictTool(tm)
			case "namespace":
				nested, _ := tm["tools"].([]any)
				fixTools(nested)
			}
		}
	}
	if ts, ok := m["tools"].([]any); ok {
		fixTools(ts)
	}
	if input, ok := m["input"].([]any); ok {
		for _, raw := range input {
			it, _ := raw.(map[string]any)
			switch it["type"] {
			case "additional_tools", "tool_search_output":
				nested, _ := it["tools"].([]any)
				fixTools(nested)
			}
		}
	}
}

func fixStrictTool(t map[string]any) {
	s, ok := t["strict"].(bool)
	if !ok {
		t["strict"] = false
		return
	}
	if !s {
		return
	}
	params, _ := t["parameters"].(map[string]any)
	if params == nil {
		t["strict"] = false
		return
	}
	if hasKey(params, "oneOf") {
		asAny, ok := oneOfAsAnyOf(params).(map[string]any)
		if ok && !hasUnsupportedStrictKeyword(asAny) {
			t["parameters"] = asAny
			return
		}
		t["strict"] = false
		return
	}
	if hasUnsupportedStrictKeyword(params) {
		t["strict"] = false
	}
}

func hasKey(v any, key string) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			if k == key || hasKey(c, key) {
				return true
			}
		}
	case []any:
		for _, c := range x {
			if hasKey(c, key) {
				return true
			}
		}
	}
	return false
}

var (
	schemaMaps        = []string{"properties", "$defs", "definitions", "patternProperties", "dependentSchemas"}
	schemaOne         = []string{"items", "additionalProperties", "not", "if", "then", "else", "contains", "propertyNames", "unevaluatedProperties", "unevaluatedItems", "contentSchema"}
	schemaList        = []string{"anyOf", "oneOf", "allOf", "prefixItems"}
	strictBadKeywords = map[string]bool{"allOf": true, "not": true, "if": true, "then": true, "else": true, "uniqueItems": true, "minProperties": true, "maxProperties": true, "patternProperties": true, "oneOf": true}
)

func oneOfAsAnyOf(s any) any {
	switch x := s.(type) {
	case []any:
		out := make([]any, len(x))
		for i, c := range x {
			out[i] = oneOfAsAnyOf(c)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = v
		}
		for _, k := range schemaMaps {
			if m, ok := x[k].(map[string]any); ok {
				c := make(map[string]any, len(m))
				for n, sub := range m {
					c[n] = oneOfAsAnyOf(sub)
				}
				out[k] = c
			}
		}
		for _, k := range append(append([]string(nil), schemaOne...), schemaList...) {
			if v, ok := x[k]; ok {
				out[k] = oneOfAsAnyOf(v)
			}
		}
		if v, hasOne := out["oneOf"]; hasOne {
			if _, hasAny := out["anyOf"]; !hasAny {
				out["anyOf"] = v
				delete(out, "oneOf")
			}
		}
		return out
	default:
		return s
	}
}

func hasUnsupportedStrictKeyword(v any) bool {
	switch x := v.(type) {
	case []any:
		for _, c := range x {
			if hasUnsupportedStrictKeyword(c) {
				return true
			}
		}
	case map[string]any:
		for k, c := range x {
			if strictBadKeywords[k] {
				return true
			}
			if k == "pattern" {
				if p, ok := c.(string); ok && lookaroundRE.MatchString(p) {
					return true
				}
			}
		}
		if x["type"] == "object" {
			if ap, ok := x["additionalProperties"].(bool); !ok || ap {
				return true
			}
			if props, ok := x["properties"].(map[string]any); ok && len(props) > 0 {
				reqList, _ := x["required"].([]any)
				reqSet := make(map[string]bool, len(reqList))
				for _, r := range reqList {
					if rs, ok := r.(string); ok {
						reqSet[rs] = true
					}
				}
				for name := range props {
					if !reqSet[name] {
						return true
					}
				}
			}
		}
		for _, k := range schemaMaps {
			if m, ok := x[k].(map[string]any); ok {
				for _, sub := range m {
					if hasUnsupportedStrictKeyword(sub) {
						return true
					}
				}
			}
		}
		for _, k := range append(append([]string(nil), schemaOne...), schemaList...) {
			if sub, ok := x[k]; ok && hasUnsupportedStrictKeyword(sub) {
				return true
			}
		}
	}
	return false
}

func CodexGoesOnCredits(has, unlimited bool, balance string) bool {
	if unlimited {
		return true
	}
	if !has {
		return false
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(balance), 64)
	return err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n > 0
}

func FetchUsage(ctx context.Context, client *http.Client, ep Endpoints, accessToken, accountID string, now time.Time) (*domain.SubscriptionQuotaSnapshot, error) {
	target := ep.backendBase() + "/wham/usage"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(accountID) != "" {
		req.Header.Set("chatgpt-account-id", strings.TrimSpace(accountID))
	}
	ClientHeaders(req.Header, CodexClientVersion)

	res, err := httpClientOrDefault(client).Do(req)
	if err != nil {
		return nil, errors.New("chatgpt usage endpoint unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(res.Body, maxUsageBody))
	defer clear(b)

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, &StatusError{
			Operation:    "usage",
			StatusCode:   res.StatusCode,
			TokenExpired: IsTokenExpired(res.StatusCode, b),
			TokenRevoked: IsTokenRevoked(res.StatusCode, b),
		}
	}

	var data struct {
		PlanType string `json:"plan_type"`
		Credits  *struct {
			Has       bool   `json:"has_credits"`
			Unlimited bool   `json:"unlimited"`
			Balance   string `json:"balance"`
		} `json:"credits"`
		RateLimit struct {
			Primary   *whamWindow `json:"primary_window"`
			Secondary *whamWindow `json:"secondary_window"`
		} `json:"rate_limit"`
		SpendControl *struct {
			IndividualLimit *struct {
				Limit      any `json:"limit"`
				Used       any `json:"used"`
				ResetAt    any `json:"reset_at"`
				ResetAfter any `json:"reset_after_seconds"`
			} `json:"individual_limit"`
		} `json:"spend_control"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, errors.New("chatgpt usage response invalid")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	onCredits := data.Credits != nil && CodexGoesOnCredits(data.Credits.Has, data.Credits.Unlimited, data.Credits.Balance)
	windows := make([]domain.SubscriptionQuotaWindow, 0, 2)
	if data.RateLimit.Primary != nil {
		windows = append(windows, data.RateLimit.Primary.toDomain(now, onCredits))
	}
	if data.RateLimit.Secondary != nil {
		windows = append(windows, data.RateLimit.Secondary.toDomain(now, onCredits))
	}
	if len(windows) == 0 && data.SpendControl != nil && data.SpendControl.IndividualLimit != nil {
		l := data.SpendControl.IndividualLimit
		limit, ok1 := finiteJSONNumber(l.Limit)
		used, ok2 := finiteJSONNumber(l.Used)
		if ok1 && ok2 && limit > 0 && used >= 0 {
			w := domain.SubscriptionQuotaWindow{
				Name:        "Spending limit",
				UsedPercent: min(100, used/limit*100),
			}
			if at, ok := finiteJSONNumber(l.ResetAt); ok && at > 0 {
				w.ResetsAt = time.Unix(int64(at), 0).UTC().Format(time.RFC3339)
			} else if after, ok := finiteJSONNumber(l.ResetAfter); ok && after > 0 {
				w.ResetsAt = now.UTC().Add(time.Duration(after) * time.Second).Format(time.RFC3339)
			}
			windows = append(windows, w)
		}
	}
	return &domain.SubscriptionQuotaSnapshot{
		PlanType:   strings.TrimSpace(data.PlanType),
		HasCredits: onCredits,
		ObservedAt: now.UTC().Format(time.RFC3339),
		Windows:    windows,
	}, nil
}

type whamWindow struct {
	UsedPercent     float64 `json:"used_percent"`
	LimitWindowSecs int64   `json:"limit_window_seconds"`
	ResetAt         int64   `json:"reset_at"`
	ResetAfterSecs  int64   `json:"reset_after_seconds"`
}

func (w whamWindow) toDomain(now time.Time, hasCredits bool) domain.SubscriptionQuotaWindow {
	out := domain.SubscriptionQuotaWindow{
		Name:          windowDurationName(w.LimitWindowSecs),
		UsedPercent:   clampPercent(w.UsedPercent),
		WindowSeconds: w.LimitWindowSecs,
		HasCredits:    hasCredits,
	}
	if w.ResetAt > 0 {
		out.ResetsAt = time.Unix(w.ResetAt, 0).UTC().Format(time.RFC3339)
	} else if w.ResetAfterSecs > 0 {
		out.ResetsAt = now.UTC().Add(time.Duration(w.ResetAfterSecs) * time.Second).Format(time.RFC3339)
	}
	return out
}

func windowDurationName(seconds int64) string {
	if seconds > 0 && seconds%(24*60*60) == 0 {
		return fmt.Sprintf("%dd", seconds/(24*60*60))
	}
	if seconds > 0 && seconds%(60*60) == 0 {
		return fmt.Sprintf("%dh", seconds/(60*60))
	}
	return "allowance"
}

func isImageActiveLimit(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return strings.Contains(s, "image") || strings.Contains(s, "dalle")
}

func ParseRateLimitHeaders(h http.Header, now time.Time) ([]domain.SubscriptionQuotaWindow, *bool) {
	if h == nil || isImageActiveLimit(h.Get("x-codex-active-limit")) {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var creditsActive *bool
	if has, ok1 := parseHeaderBool(h.Get("x-codex-credits-has-credits")); ok1 {
		if unlimited, ok2 := parseHeaderBool(h.Get("x-codex-credits-unlimited")); ok2 {
			on := CodexGoesOnCredits(has, unlimited, h.Get("x-codex-credits-balance"))
			creditsActive = &on
		}
	}
	var windows []domain.SubscriptionQuotaWindow
	for _, which := range []string{"primary", "secondary"} {
		pre := "x-codex-" + which + "-"
		used, err := strconv.ParseFloat(strings.TrimSpace(h.Get(pre+"used-percent")), 64)
		if err != nil || math.IsNaN(used) || math.IsInf(used, 0) {
			continue
		}
		mins, err := strconv.ParseInt(strings.TrimSpace(h.Get(pre+"window-minutes")), 10, 64)
		if err != nil || mins <= 0 || mins > 366*24*60 {
			continue
		}
		secs := mins * 60
		w := domain.SubscriptionQuotaWindow{
			Name:          windowDurationName(secs),
			UsedPercent:   clampPercent(used),
			WindowSeconds: secs,
		}
		if creditsActive != nil {
			w.HasCredits = *creditsActive
		}
		const (
			minValidResetUnix  = int64(946684800)
			maxValidResetUnix  = int64(4102444800)
			maxValidResetAfter = int64(366 * 86400)
		)
		if at, err := strconv.ParseInt(strings.TrimSpace(h.Get(pre+"reset-at")), 10, 64); err == nil && at >= minValidResetUnix && at <= maxValidResetUnix {
			w.ResetsAt = time.Unix(at, 0).UTC().Format(time.RFC3339)
		} else if after, err := strconv.ParseInt(strings.TrimSpace(h.Get(pre+"reset-after-seconds")), 10, 64); err == nil && after > 0 && after <= maxValidResetAfter {
			w.ResetsAt = now.UTC().Add(time.Duration(after) * time.Second).Format(time.RFC3339)
		}
		windows = append(windows, w)
	}
	return windows, creditsActive
}

func FetchModels(ctx context.Context, client *http.Client, ep Endpoints, accessToken, accountID string) ([]modelgateway.UpstreamModel, error) {
	target := ep.codexBase() + "/models?client_version=" + url.QueryEscape(CodexClientVersion)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	ApplyRequestHeaders(req.Header, accessToken, accountID, nil, nil, false)
	req.Header.Set("Accept", "application/json")

	res, err := httpClientOrDefault(client).Do(req)
	if err != nil {
		return nil, errors.New("chatgpt models endpoint unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(res.Body, maxModelsBody))
	if res.StatusCode != http.StatusOK {
		return nil, &StatusError{
			Operation:    "models",
			StatusCode:   res.StatusCode,
			TokenExpired: IsTokenExpired(res.StatusCode, b),
			TokenRevoked: IsTokenRevoked(res.StatusCode, b),
		}
	}
	var list struct {
		Models []struct {
			Slug        string `json:"slug"`
			DisplayName string `json:"display_name"`
			Visibility  string `json:"visibility"`
			Priority    int    `json:"priority"`
			Context     int64  `json:"context_window"`
			MaxContext  int64  `json:"max_context_window"`
		} `json:"models"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, errors.New("chatgpt models response invalid")
	}
	sort.SliceStable(list.Models, func(i, j int) bool { return list.Models[i].Priority < list.Models[j].Priority })
	seen := make(map[string]bool, len(list.Models))
	out := make([]modelgateway.UpstreamModel, 0, len(list.Models))
	for _, item := range list.Models {
		id := strings.TrimSpace(item.Slug)
		if id == "" || item.Visibility == "hide" || !safeModelText(id, 256) || seen[id] {
			continue
		}
		seen[id] = true
		m := modelgateway.UpstreamModel{
			ID:                 id,
			SupportedProtocols: []wire.Protocol{wire.Responses},
		}
		if name := strings.TrimSpace(item.DisplayName); safeModelText(name, 128) && name != id {
			m.DisplayName = name
		}
		if ctxTokens := max(item.Context, item.MaxContext); ctxTokens > 0 && ctxTokens <= 100_000_000 {
			m.ContextTokens = &ctxTokens
		}
		out = append(out, m)
	}
	if len(out) == 0 {
		return nil, errors.New("chatgpt listed no models")
	}
	return out, nil
}

func parseHeaderBool(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1":
		return true, true
	case "false", "0":
		return false, true
	}
	return false, false
}

func finiteJSONNumber(v any) (float64, bool) {
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case json.Number:
		var err error
		n, err = x.Float64()
		if err != nil {
			return 0, false
		}
	case string:
		var err error
		n, err = strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return n, !math.IsNaN(n) && !math.IsInf(n, 0)
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if math.IsInf(v, 1) || v > 100 {
		return 100
	}
	return v
}

func safeModelText(s string, limit int) bool {
	if s == "" || len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}
