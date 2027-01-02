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
	"sync"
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

var (
	codexRawFalse             = []byte("false")
	codexRawTrue              = []byte("true")
	codexRawAuto              = []byte(`"auto"`)
	codexRawNone              = []byte(`"none"`)
	codexRawPriority          = []byte(`"priority"`)
	codexRawMax               = []byte(`"max"`)
	codexRawDeveloper         = []byte(`"developer"`)
	codexRawAnyOf             = []byte("anyOf")
	codexRawAppendStrictFalse = []byte(`,"strict":false`)
	codexRawDefaultText       = []byte(`{"verbosity":"medium"}`)
	codexRawDefaultInclude    = []byte(`["reasoning.encrypted_content"]`)
	codexRawCachedSearch      = []byte(`{"type":"web_search","external_web_access":false}`)
	codexRawLiteCachedSearch  = []byte(`{"type":"additional_tools","role":"developer","tools":[{"type":"web_search","external_web_access":false}]}`)
	codexRawDefaultDevInstr   = buildRawDeveloperMessage(DefaultInstructions)
	codexRawDefaultInstrJSON  = wire.AppendJSONString(nil, DefaultInstructions)
)

const maxCodexPreallocBytes = 64 << 20

func addBoundedCodexCap(acc, delta int) int {
	if delta <= 0 {
		return acc
	}
	if acc >= maxCodexPreallocBytes || delta >= maxCodexPreallocBytes-acc {
		return maxCodexPreallocBytes
	}
	return acc + delta
}

func buildRawDeveloperMessage(text string) []byte {
	capHint := len(text)
	if capHint > maxCodexPreallocBytes {
		capHint = maxCodexPreallocBytes
	}
	buf := make([]byte, 0, capHint+80)
	buf = append(buf, `{"type":"message","role":"developer","content":[{"type":"input_text","text":`...)
	buf = wire.AppendJSONString(buf, text)
	buf = append(buf, `}]}`...)
	return buf
}

func buildRawUserMessageFromRawString(rawText []byte) []byte {
	capHint := len(rawText)
	if capHint > maxCodexPreallocBytes {
		capHint = maxCodexPreallocBytes
	}
	buf := make([]byte, 0, capHint+72)
	buf = append(buf, `{"type":"message","role":"user","content":[{"type":"input_text","text":`...)
	buf = append(buf, rawText...)
	buf = append(buf, `}]}`...)
	return buf
}

func encodeCodexJSON(v any) ([]byte, bool) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return nil, false
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), true
}

func hasNoEscapeOrDupKeys(src []byte, fields []wire.TopLevelField) bool {
	if len(fields) <= 24 {
		for i := range fields {
			if fields[i].HasEscape {
				return false
			}
			ki := src[fields[i].KeyStart+1 : fields[i].KeyEnd-1]
			for j := range i {
				if bytes.Equal(ki, src[fields[j].KeyStart+1:fields[j].KeyEnd-1]) {
					return false
				}
			}
		}
		return true
	}
	seen := make(map[string]struct{}, len(fields))
	for i := range fields {
		if fields[i].HasEscape {
			return false
		}
		k := string(src[fields[i].KeyStart+1 : fields[i].KeyEnd-1])
		if _, dup := seen[k]; dup {
			return false
		}
		seen[k] = struct{}{}
	}
	return true
}

func hasNoEscapeNonASCIIOrDupKeys(src []byte, fields []wire.TopLevelField) bool {
	if len(fields) <= 24 {
		for i := range fields {
			if fields[i].HasEscape || fields[i].HasNonASCII {
				return false
			}
			ki := src[fields[i].KeyStart+1 : fields[i].KeyEnd-1]
			for j := range i {
				if bytes.Equal(ki, src[fields[j].KeyStart+1:fields[j].KeyEnd-1]) {
					return false
				}
			}
		}
		return true
	}
	seen := make(map[string]struct{}, len(fields))
	for i := range fields {
		if fields[i].HasEscape || fields[i].HasNonASCII {
			return false
		}
		k := string(src[fields[i].KeyStart+1 : fields[i].KeyEnd-1])
		if _, dup := seen[k]; dup {
			return false
		}
		seen[k] = struct{}{}
	}
	return true
}

func RewriteResponsesBodyWithMeta(body []byte, modelOverride string) ([]byte, RequestHeaderMeta, bool) {
	if len(bytes.TrimSpace(body)) == 0 {
		return body, RequestHeaderMeta{}, false
	}
	if out, meta, metaOK, fastOK := rewriteResponsesBodyFast(body, modelOverride); fastOK {
		return out, meta, metaOK
	}
	return rewriteResponsesBodySlow(body, modelOverride)
}

type rawCodexInputItem struct {
	raw            []byte
	isObj          bool
	typ            string
	hasType        bool
	typeIsNull     bool
	role           string
	callID         string
	hasCallID      bool
	callIDNull     bool
	callIDEmptyStr bool
	name           string
	hasNameStr     bool
	hasID          bool
	hasStatus      bool
	hasEnc         bool
	toolsFieldAt   int
	toolsRaw       []byte
}

func scanCodexInputItemAt(src []byte, pos int) (it rawCodexInputItem, end int, ok bool) {
	n := len(src)
	if pos >= n {
		return it, 0, false
	}
	if src[pos] != '{' {
		elEnd, valid := wire.SkipJSONValue(src, pos)
		if !valid {
			return it, 0, false
		}
		return rawCodexInputItem{raw: src[pos:elEnd], toolsFieldAt: -1}, elEnd, true
	}
	it.isObj = true
	it.toolsFieldAt = -1
	p := wire.SkipJSONSpace(src, pos+1)
	if p >= n {
		return it, 0, false
	}
	if src[p] == '}' {
		it.raw = src[pos : p+1]
		return it, p + 1, true
	}
	var keyStarts [12]int
	var keyEnds [12]int
	fieldCount := 0
	for {
		if fieldCount >= len(keyStarts) {
			return it, 0, false
		}
		kStart := p
		kEnd, hasEsc, _, valid := wire.ScanJSONStringMeta(src, p)
		if !valid || hasEsc {
			return it, 0, false
		}
		k := src[kStart+1 : kEnd-1]
		for j := range fieldCount {
			if bytes.Equal(k, src[keyStarts[j]+1:keyEnds[j]-1]) {
				return it, 0, false
			}
		}
		keyStarts[fieldCount] = kStart
		keyEnds[fieldCount] = kEnd

		p = wire.SkipJSONSpace(src, kEnd)
		if p >= n || src[p] != ':' {
			return it, 0, false
		}
		vStart := wire.SkipJSONSpace(src, p+1)
		vEnd, valid := wire.SkipJSONValue(src, vStart)
		if !valid {
			return it, 0, false
		}
		v := src[vStart:vEnd]
		switch string(k) {
		case "type":
			it.hasType = true
			if bytes.Equal(v, codexNullLiteral) {
				it.typeIsNull = true
			} else if len(v) >= 2 && v[0] == '"' {
				s, dok := matchKnownCodexItemType(v)
				if !dok {
					return it, 0, false
				}
				it.typ = s
			}
		case "role":
			if len(v) >= 2 && v[0] == '"' {
				s, dok := matchKnownCodexRole(v)
				if !dok {
					return it, 0, false
				}
				it.role = s
			}
		case "call_id":
			it.hasCallID = true
			if bytes.Equal(v, codexNullLiteral) {
				it.callIDNull = true
			} else if len(v) >= 2 && v[0] == '"' {
				s, dok := decodeCodexJSONString(v)
				if !dok {
					return it, 0, false
				}
				it.callID = s
				if s == "" {
					it.callIDEmptyStr = true
				}
			}
		case "name":
			if len(v) >= 2 && v[0] == '"' {
				s, dok := decodeCodexJSONString(v)
				if !dok {
					return it, 0, false
				}
				it.name = s
				it.hasNameStr = true
			}
		case "id":
			it.hasID = true
		case "status":
			it.hasStatus = true
		case "encrypted_content":
			if len(v) >= 2 && v[0] == '"' {
				s, dok := decodeCodexJSONString(v)
				if !dok {
					return it, 0, false
				}
				if strings.TrimSpace(s) != "" {
					it.hasEnc = true
				}
			}
		case "tools":
			it.toolsFieldAt = fieldCount
			it.toolsRaw = v
		}
		fieldCount++
		p = wire.SkipJSONSpace(src, vEnd)
		if p >= n {
			return it, 0, false
		}
		if src[p] == ',' {
			p = wire.SkipJSONSpace(src, p+1)
			continue
		}
		if src[p] == '}' {
			it.raw = src[pos : p+1]
			return it, p + 1, true
		}
		return it, 0, false
	}
}

func appendBuiltInputJSON(out []byte, inputRaw []byte, inputWasArray, allItemsUntouched bool, pre [3][]byte, outItems [][]byte) []byte {
	if allItemsUntouched && inputWasArray && len(outItems) > 0 {
		innerStart := wire.SkipJSONSpace(inputRaw, 1)
		out = append(out, '[')
		wrote := false
		for _, p := range pre {
			if p == nil {
				continue
			}
			if wrote {
				out = append(out, ',')
			}
			out = append(out, p...)
			wrote = true
		}
		if wrote {
			out = append(out, ',')
		}
		out = append(out, inputRaw[innerStart:]...)
		return out
	}
	if len(outItems) == 0 && pre[0] == nil && pre[1] == nil && pre[2] == nil {
		return append(out, '[', ']')
	}
	out = append(out, '[')
	wrote := false
	for _, p := range pre {
		if p == nil {
			continue
		}
		if wrote {
			out = append(out, ',')
		}
		out = append(out, p...)
		wrote = true
	}
	for _, it := range outItems {
		if wrote {
			out = append(out, ',')
		}
		out = append(out, it...)
		wrote = true
	}
	out = append(out, ']')
	return out
}

func estimateBuiltInputLen(inputRaw []byte, inputWasArray, allItemsUntouched bool, pre [3][]byte, outItems [][]byte) int {
	if allItemsUntouched && inputWasArray && len(outItems) > 0 {
		innerStart := wire.SkipJSONSpace(inputRaw, 1)
		total := addBoundedCodexCap(4, len(inputRaw)-innerStart)
		for _, p := range pre {
			if p != nil {
				total = addBoundedCodexCap(total, len(p))
				total = addBoundedCodexCap(total, 1)
			}
		}
		return total
	}
	total := 2
	for _, p := range pre {
		if p != nil {
			total = addBoundedCodexCap(total, len(p))
			total = addBoundedCodexCap(total, 1)
		}
	}
	for _, it := range outItems {
		total = addBoundedCodexCap(total, len(it))
		total = addBoundedCodexCap(total, 1)
	}
	return total
}

func spliceCodexTopLevel(
	obj wire.TopLevelObject,
	ops []wire.SpliceOp,
	inputIdx int,
	needInputRewrite bool,
	inputRaw []byte,
	inputWasArray bool,
	allItemsUntouched bool,
	pre [3][]byte,
	outItems [][]byte,
	toolsIdx int,
	toolsRaw []byte,
	toolsEdits []codexRawEdit,
) []byte {
	var fieldOp [64]int
	var fieldOpSlice []int
	if len(obj.Fields) <= len(fieldOp) {
		fieldOpSlice = fieldOp[:len(obj.Fields)]
	} else {
		fieldOpSlice = make([]int, len(obj.Fields))
	}
	for i := range fieldOpSlice {
		fieldOpSlice[i] = -1
	}
	var opEmitted [32]bool
	var opEmittedSlice []bool
	if len(ops) <= len(opEmitted) {
		opEmittedSlice = opEmitted[:len(ops)]
	} else {
		opEmittedSlice = make([]bool, len(ops))
	}

	useToolsEdits := toolsIdx >= 0 && len(toolsEdits) > 0
	outCap := 2
	for idx := range obj.Fields {
		f := &obj.Fields[idx]
		if idx == inputIdx && needInputRewrite {
			outCap = addBoundedCodexCap(outCap, len(`"input":`)+1)
			outCap = addBoundedCodexCap(outCap, estimateBuiltInputLen(inputRaw, inputWasArray, allItemsUntouched, pre, outItems))
			continue
		}
		if idx == toolsIdx && useToolsEdits {
			outCap = addBoundedCodexCap(outCap, len(`"tools":`)+1)
			outCap = addBoundedCodexCap(outCap, estimateCodexEditsLen(len(toolsRaw), toolsEdits))
			continue
		}
		matched := -1
		for oi := range ops {
			op := &ops[oi]
			switch op.Kind {
			case wire.SpliceSetExact, wire.SpliceDeleteExact:
				if f.KeyEquals(obj.Src, op.Key) {
					matched = oi
				}
			case wire.SpliceDeleteIndex, wire.SpliceReplaceIndex:
				if idx == op.Index {
					matched = oi
				}
			}
			if matched >= 0 {
				break
			}
		}
		fieldOpSlice[idx] = matched
		if matched < 0 {
			outCap = addBoundedCodexCap(outCap, f.ValEnd-f.KeyStart)
			outCap = addBoundedCodexCap(outCap, 1)
			continue
		}
		op := &ops[matched]
		if op.Kind == wire.SpliceSetExact || op.Kind == wire.SpliceReplaceIndex {
			if !opEmittedSlice[matched] {
				outCap = addBoundedCodexCap(outCap, len(op.Key))
				outCap = addBoundedCodexCap(outCap, len(op.RawValue))
				outCap = addBoundedCodexCap(outCap, 4)
				opEmittedSlice[matched] = true
			}
		}
	}
	if needInputRewrite && inputIdx < 0 {
		outCap = addBoundedCodexCap(outCap, len(`"input":`)+1)
		outCap = addBoundedCodexCap(outCap, estimateBuiltInputLen(inputRaw, inputWasArray, allItemsUntouched, pre, outItems))
	}
	for oi := range ops {
		if opEmittedSlice[oi] {
			continue
		}
		if ops[oi].Kind == wire.SpliceSetExact {
			outCap = addBoundedCodexCap(outCap, len(ops[oi].Key))
			outCap = addBoundedCodexCap(outCap, len(ops[oi].RawValue))
			outCap = addBoundedCodexCap(outCap, 4)
		}
	}

	clear(opEmittedSlice)
	if outCap < 0 {
		outCap = 0
	} else if outCap > maxCodexPreallocBytes {
		outCap = maxCodexPreallocBytes
	}
	out := make([]byte, 0, outCap)
	out = append(out, '{')
	wrote := false
	for idx := range obj.Fields {
		if idx == inputIdx && needInputRewrite {
			if wrote {
				out = append(out, ',')
			}
			out = append(out, `"input":`...)
			out = appendBuiltInputJSON(out, inputRaw, inputWasArray, allItemsUntouched, pre, outItems)
			wrote = true
			continue
		}
		if idx == toolsIdx && useToolsEdits {
			if wrote {
				out = append(out, ',')
			}
			out = append(out, `"tools":`...)
			out = appendAppliedCodexRawEdits(out, toolsRaw, toolsEdits)
			wrote = true
			continue
		}
		matched := fieldOpSlice[idx]
		if matched < 0 {
			if wrote {
				out = append(out, ',')
			}
			f := &obj.Fields[idx]
			out = append(out, obj.Src[f.KeyStart:f.ValEnd]...)
			wrote = true
			continue
		}
		op := &ops[matched]
		if op.Kind == wire.SpliceSetExact || op.Kind == wire.SpliceReplaceIndex {
			if !opEmittedSlice[matched] {
				if wrote {
					out = append(out, ',')
				}
				out = wire.AppendJSONString(out, op.Key)
				out = append(out, ':')
				out = append(out, op.RawValue...)
				wrote = true
				opEmittedSlice[matched] = true
			}
		}
	}
	if needInputRewrite && inputIdx < 0 {
		if wrote {
			out = append(out, ',')
		}
		out = append(out, `"input":`...)
		out = appendBuiltInputJSON(out, inputRaw, inputWasArray, allItemsUntouched, pre, outItems)
		wrote = true
	}
	for oi := range ops {
		if opEmittedSlice[oi] {
			continue
		}
		op := &ops[oi]
		if op.Kind == wire.SpliceSetExact {
			if wrote {
				out = append(out, ',')
			}
			out = wire.AppendJSONString(out, op.Key)
			out = append(out, ':')
			out = append(out, op.RawValue...)
			wrote = true
		}
	}
	out = append(out, '}')
	return out
}

func rewriteResponsesBodyFast(body []byte, modelOverride string) ([]byte, RequestHeaderMeta, bool, bool) {
	var topBacking [24]wire.TopLevelField
	obj, ok := wire.ParseTopLevelObjectBuf(body, topBacking[:0])
	if !ok {
		return body, RequestHeaderMeta{}, false, true
	}
	if !hasNoEscapeNonASCIIOrDupKeys(body, obj.Fields) {
		return nil, RequestHeaderMeta{}, false, false
	}

	modelIdx := -1
	serviceTierIdx := -1
	promptCacheKeyIdx := -1
	instructionsIdx := -1
	inputIdx := -1
	toolsIdx := -1
	toolChoiceIdx := -1
	reasoningIdx := -1
	includeIdx := -1
	clientMetaIdx := -1
	parallelIdx := -1
	textIdx := -1
	storeIdx := -1
	streamIdx := -1

	var opsBacking [24]wire.SpliceOp
	ops := opsBacking[:0]
	hasCaseConflictMeta := false

	for i := range obj.Fields {
		f := &obj.Fields[i]
		k := body[f.KeyStart+1 : f.KeyEnd-1]
		switch string(k) {
		case "model":
			modelIdx = i
		case "service_tier":
			serviceTierIdx = i
		case "prompt_cache_key":
			promptCacheKeyIdx = i
		case "instructions":
			instructionsIdx = i
		case "input":
			inputIdx = i
		case "tools":
			toolsIdx = i
		case "tool_choice":
			toolChoiceIdx = i
		case "reasoning":
			reasoningIdx = i
		case "include":
			includeIdx = i
		case "client_metadata":
			clientMetaIdx = i
		case "parallel_tool_calls":
			parallelIdx = i
		case "text":
			textIdx = i
		case "store":
			storeIdx = i
		case "stream":
			streamIdx = i
		case "max_output_tokens", "max_completion_tokens", "temperature", "top_p",
			"previous_response_id", "user", "safety_identifier", "prompt_cache_options":
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteIndex, Index: i})
		default:
			switch len(k) {
			case 5:
				if wire.EqualFoldASCIIBytes(k, "model") {
					hasCaseConflictMeta = true
				}
			case 12:
				if wire.EqualFoldASCIIBytes(k, "service_tier") {
					hasCaseConflictMeta = true
				}
			case 16:
				if wire.EqualFoldASCIIBytes(k, "prompt_cache_key") {
					hasCaseConflictMeta = true
				}
			}
		}
	}

	nonStringMeta := false
	model := ""
	if trimmedOverride := strings.TrimSpace(modelOverride); trimmedOverride != "" {
		model = trimmedOverride
		ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "model", RawValue: wire.AppendJSONString(nil, model)})
	} else if modelIdx >= 0 {
		raw := obj.Fields[modelIdx].ValRaw(body)
		if len(raw) > 0 && raw[0] == '"' {
			var dok bool
			model, dok = decodeCodexJSONString(raw)
			if !dok {
				return nil, RequestHeaderMeta{}, false, false
			}
		} else if !bytes.Equal(raw, codexNullLiteral) {
			nonStringMeta = true
		}
	}

	serviceTier := ""
	if serviceTierIdx >= 0 {
		raw := obj.Fields[serviceTierIdx].ValRaw(body)
		switch {
		case wire.JSONStringEquals(raw, "fast"):
			serviceTier = "priority"
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: serviceTierIdx, Key: "service_tier", RawValue: codexRawPriority})
		case wire.JSONStringEquals(raw, "priority"):
			serviceTier = "priority"
		case wire.JSONStringEquals(raw, "ultrafast"):
			serviceTier = "ultrafast"
		default:
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteIndex, Index: serviceTierIdx})
		}
	}

	keepIDs := false
	if clientMetaIdx >= 0 {
		cmRaw := obj.Fields[clientMetaIdx].ValRaw(body)
		if len(cmRaw) > 0 && cmRaw[0] == '{' {
			var cmBacking [8]wire.TopLevelField
			cmObj, cmOK := wire.ParseTopLevelObjectBuf(cmRaw, cmBacking[:0])
			if !cmOK || !hasNoEscapeOrDupKeys(cmRaw, cmObj.Fields) {
				return nil, RequestHeaderMeta{}, false, false
			}
			for i := range cmObj.Fields {
				f := &cmObj.Fields[i]
				if string(cmRaw[f.KeyStart+1:f.KeyEnd-1]) == "x-codex-installation-id" {
					v := cmRaw[f.ValStart:f.ValEnd]
					if len(v) >= 2 && v[0] == '"' {
						if s, dok := decodeCodexJSONString(v); dok && strings.TrimSpace(s) != "" {
							keepIDs = true
						}
					}
					break
				}
			}
		}
	}

	own := ""
	if instructionsIdx >= 0 {
		raw := obj.Fields[instructionsIdx].ValRaw(body)
		if len(raw) >= 2 && raw[0] == '"' {
			var dok bool
			own, dok = decodeCodexJSONString(raw)
			if !dok {
				return nil, RequestHeaderMeta{}, false, false
			}
		}
	}

	promptCacheKey := ""
	hasNonStringCacheKey := false
	if promptCacheKeyIdx >= 0 {
		raw := obj.Fields[promptCacheKeyIdx].ValRaw(body)
		if len(raw) >= 2 && raw[0] == '"' {
			var dok bool
			promptCacheKey, dok = decodeCodexJSONString(raw)
			if !dok {
				return nil, RequestHeaderMeta{}, false, false
			}
		} else if !bytes.Equal(raw, codexNullLiteral) {
			hasNonStringCacheKey = true
		}
	}

	reasoningIsObj := false
	var reasoningObj wire.TopLevelObject
	var reasoningRaw []byte
	effort := ""
	reasoningHasSummary := false
	reasoningContextAllTurns := false
	effortIdx := -1
	if reasoningIdx >= 0 {
		reasoningRaw = obj.Fields[reasoningIdx].ValRaw(body)
		if len(reasoningRaw) > 0 && reasoningRaw[0] == '{' {
			var rBacking [8]wire.TopLevelField
			var rOK bool
			reasoningObj, rOK = wire.ParseTopLevelObjectBuf(reasoningRaw, rBacking[:0])
			if !rOK || !hasNoEscapeOrDupKeys(reasoningRaw, reasoningObj.Fields) {
				return nil, RequestHeaderMeta{}, false, false
			}
			reasoningIsObj = true
			for i := range reasoningObj.Fields {
				f := &reasoningObj.Fields[i]
				v := reasoningRaw[f.ValStart:f.ValEnd]
				switch string(reasoningRaw[f.KeyStart+1 : f.KeyEnd-1]) {
				case "effort":
					effortIdx = i
					if len(v) >= 2 && v[0] == '"' {
						var dok bool
						effort, dok = decodeCodexJSONString(v)
						if !dok {
							return nil, RequestHeaderMeta{}, false, false
						}
					}
				case "summary":
					reasoningHasSummary = true
				case "context":
					if wire.JSONStringEquals(v, "all_turns") {
						reasoningContextAllTurns = true
					}
				}
			}
		}
	}

	var itemsBacking [64]rawCodexInputItem
	var items []rawCodexInputItem
	inputWasArray := false
	var inputRaw []byte
	if inputIdx >= 0 {
		inputRaw = obj.Fields[inputIdx].ValRaw(body)
		switch {
		case len(inputRaw) >= 2 && inputRaw[0] == '"':
			itemsBacking[0] = rawCodexInputItem{
				raw:     buildRawUserMessageFromRawString(inputRaw),
				isObj:   true,
				typ:     "message",
				hasType: true,
				role:    "user",
			}
			items = itemsBacking[:1]
		case len(inputRaw) > 0 && inputRaw[0] == '[':
			inputWasArray = true
			items = itemsBacking[:0]
			p := wire.SkipJSONSpace(inputRaw, 1)
			if p >= len(inputRaw) {
				return nil, RequestHeaderMeta{}, false, false
			}
			if inputRaw[p] != ']' {
				for {
					it, elEnd, itemOK := scanCodexInputItemAt(inputRaw, p)
					if !itemOK {
						return nil, RequestHeaderMeta{}, false, false
					}
					items = append(items, it)
					p = wire.SkipJSONSpace(inputRaw, elEnd)
					if p >= len(inputRaw) {
						return nil, RequestHeaderMeta{}, false, false
					}
					if inputRaw[p] == ',' {
						p = wire.SkipJSONSpace(inputRaw, p+1)
						continue
					}
					if inputRaw[p] == ']' {
						break
					}
					return nil, RequestHeaderMeta{}, false, false
				}
			}
		}
	}

	var calls map[string]string
	for i := range items {
		it := &items[i]
		if !it.isObj {
			continue
		}
		switch it.typ {
		case "function_call", "function_call_output", "local_shell_call", "local_shell_call_output",
			"custom_tool_call", "custom_tool_call_output", "tool_search_call", "tool_search_output":
			if b := BoundCallID(it.callID); b != it.callID {
				it.callID = b
			}
		}
		switch it.typ {
		case "function_call":
			if calls == nil {
				calls = make(map[string]string, 8)
			}
			calls[strings.TrimSpace(it.callID)] = "function_call_output"
		case "local_shell_call":
			if calls == nil {
				calls = make(map[string]string, 8)
			}
			calls[strings.TrimSpace(it.callID)] = "local_shell_call_output"
		case "custom_tool_call":
			if calls == nil {
				calls = make(map[string]string, 8)
			}
			calls[strings.TrimSpace(it.callID)] = "custom_tool_call_output"
		}
	}

	var outItemsBacking [64][]byte
	var outItems [][]byte
	if len(items) <= len(outItemsBacking) {
		outItems = outItemsBacking[:0]
	} else {
		outItems = make([][]byte, 0, len(items))
	}
	allItemsUntouched := inputWasArray
	firstUserOutIdx := -1
	hasAdditionalTools := false
	searched := false
	additionalDeclaresSearch := false
	additionalOffered := false
	firstAdditionalOutIdx := -1
	firstAdditionalToolsRaw := []byte(nil)

	type postToolFix struct {
		outIdx       int
		typ          string
		name         string
		hasNameStr   bool
		toolsFieldAt int
		toolsRaw     []byte
	}
	var postFixes []postToolFix

	for i := range items {
		it := &items[i]
		if !it.isObj {
			outItems = append(outItems, it.raw)
			continue
		}
		if it.typ == "item_reference" {
			allItemsUntouched = false
			continue
		}
		if it.typ == "web_search_call" {
			searched = true
		}
		if it.typ == "additional_tools" {
			hasAdditionalTools = true
		}
		if (it.typ == "function_call_output" || it.typ == "custom_tool_call_output") &&
			(!it.hasCallID || it.callIDNull || it.callIDEmptyStr) {
			outItems = append(outItems, it.raw)
			continue
		}

		isOrphan := false
		switch it.typ {
		case "function_call_output", "custom_tool_call_output", "local_shell_call_output":
			cid := strings.TrimSpace(it.callID)
			want := calls[cid]
			if want != it.typ && (it.typ != "function_call_output" || want != "local_shell_call_output") {
				isOrphan = true
			}
		}
		if isOrphan {
			allItemsUntouched = false
			dec := json.NewDecoder(bytes.NewReader(it.raw))
			dec.UseNumber()
			var rawMap map[string]any
			if dec.Decode(&rawMap) != nil || rawMap == nil {
				return nil, RequestHeaderMeta{}, false, false
			}
			orphan := orphanOutput(rawMap, strings.TrimSpace(it.callID))
			enc, encOK := encodeCodexJSON(orphan)
			if !encOK {
				return nil, RequestHeaderMeta{}, false, false
			}
			outItems = append(outItems, enc)
			continue
		}

		var itemOpsBacking [6]wire.SpliceOp
		itemOps := itemOpsBacking[:0]

		switch it.typ {
		case "function_call", "function_call_output", "local_shell_call", "local_shell_call_output",
			"custom_tool_call", "custom_tool_call_output", "tool_search_call", "tool_search_output":
			if it.hasCallID && !it.callIDNull && len(it.callID) == 64 {
				var cBacking [12]wire.TopLevelField
				if n, ov, fOK := wire.ScanTopLevelFields(it.raw, cBacking[:]); fOK && !ov {
					for fi := range n {
						if string(it.raw[cBacking[fi].KeyStart+1:cBacking[fi].KeyEnd-1]) == "call_id" {
							origCallID, _ := decodeCodexJSONString(it.raw[cBacking[fi].ValStart:cBacking[fi].ValEnd])
							if origCallID != it.callID {
								itemOps = append(itemOps, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: fi, Key: "call_id", RawValue: wire.AppendJSONString(nil, it.callID)})
							}
							break
						}
					}
				}
			}
		}

		if keepIDs {
			if it.typ == "reasoning" && !it.hasEnc && it.hasID {
				itemOps = append(itemOps, wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "id"})
			}
		} else {
			if it.hasID {
				itemOps = append(itemOps, wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "id"})
			}
			if it.hasStatus && (!it.hasType || it.typeIsNull || it.typ == "message" || it.typ == "reasoning") {
				itemOps = append(itemOps, wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "status"})
			}
		}

		effRole := it.role
		if it.role == "system" && (!it.hasType || it.typeIsNull || it.typ == "message") {
			effRole = "developer"
			itemOps = append(itemOps, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "role", RawValue: codexRawDeveloper})
		}

		var itemBytes []byte
		if len(itemOps) == 0 {
			itemBytes = it.raw
		} else {
			allItemsUntouched = false
			var ib [12]wire.TopLevelField
			itemObj, ioOK := wire.ParseTopLevelObjectBuf(it.raw, ib[:0])
			if !ioOK {
				return nil, RequestHeaderMeta{}, false, false
			}
			itemBytes = itemObj.Splice(itemOps...)
		}
		outIdx := len(outItems)
		if effRole == "user" && firstUserOutIdx < 0 {
			firstUserOutIdx = outIdx
		}
		if it.typ == "additional_tools" && firstAdditionalOutIdx < 0 {
			firstAdditionalOutIdx = outIdx
		}
		if ((it.typ == "function_call" || it.typ == "custom_tool_call") && it.hasNameStr && !isValidCodexNameBytes([]byte(it.name))) ||
			((it.typ == "additional_tools" || it.typ == "tool_search_output") && it.toolsFieldAt >= 0 && len(it.toolsRaw) > 0 && it.toolsRaw[0] == '[') {
			postFixes = append(postFixes, postToolFix{
				outIdx:       outIdx,
				typ:          it.typ,
				name:         it.name,
				hasNameStr:   it.hasNameStr,
				toolsFieldAt: it.toolsFieldAt,
				toolsRaw:     it.toolsRaw,
			})
		}
		outItems = append(outItems, itemBytes)
	}

	if promptCacheKey == "" && firstUserOutIdx >= 0 {
		k, ckOK := conversationKeyFromRawItems(own, outItems[:firstUserOutIdx+1])
		if !ckOK {
			return nil, RequestHeaderMeta{}, false, false
		}
		if k != "" {
			promptCacheKey = k
			hasNonStringCacheKey = false
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "prompt_cache_key", RawValue: wire.AppendJSONString(nil, k)})
		}
	}

	for _, pf := range postFixes {
		var pOps [2]wire.SpliceOp
		pOpList := pOps[:0]
		if (pf.typ == "function_call" || pf.typ == "custom_tool_call") && pf.hasNameStr {
			if cleanName := CodexToolName(pf.name); cleanName != pf.name {
				pOpList = append(pOpList, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "name", RawValue: wire.AppendJSONString(nil, cleanName)})
			}
		}
		if (pf.typ == "additional_tools" || pf.typ == "tool_search_output") && pf.toolsFieldAt >= 0 && len(pf.toolsRaw) > 0 && pf.toolsRaw[0] == '[' {
			rewrittenTools, toolsEdits, toolsChg, toolsCnt, hasSearch, tOK := rewriteCodexToolsArrayRaw(pf.toolsRaw)
			if !tOK {
				return nil, RequestHeaderMeta{}, false, false
			}
			if pf.typ == "additional_tools" {
				if hasSearch {
					additionalDeclaresSearch = true
				}
				if toolsCnt > 0 {
					additionalOffered = true
				}
			}
			if toolsChg {
				if len(toolsEdits) > 0 {
					rewrittenTools = appendAppliedCodexRawEdits(make([]byte, 0, estimateCodexEditsLen(len(pf.toolsRaw), toolsEdits)), pf.toolsRaw, toolsEdits)
				}
				pOpList = append(pOpList, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "tools", RawValue: rewrittenTools})
				if pf.typ == "additional_tools" && pf.outIdx == firstAdditionalOutIdx {
					firstAdditionalToolsRaw = rewrittenTools
				}
			} else if pf.typ == "additional_tools" && pf.outIdx == firstAdditionalOutIdx {
				firstAdditionalToolsRaw = pf.toolsRaw
			}
		}
		if len(pOpList) > 0 {
			allItemsUntouched = false
			var ib [12]wire.TopLevelField
			itemObj, ioOK := wire.ParseTopLevelObjectBuf(outItems[pf.outIdx], ib[:0])
			if !ioOK {
				return nil, RequestHeaderMeta{}, false, false
			}
			outItems[pf.outIdx] = itemObj.Splice(pOpList...)
		}
	}

	lite := strings.TrimSpace(own) == "" && (reasoningContextAllTurns || hasAdditionalTools)
	codexInstr := ""
	if !lite {
		codexInstr = DefaultInstructions
	}

	var devOwnBytes, devCodexBytes []byte
	if strings.TrimSpace(own) != "" {
		if firstLine(own) == firstLine(codexInstr) {
			codexInstr = own
		} else {
			devOwnBytes = buildRawDeveloperMessage(own)
		}
	}
	if codexInstr != "" && InstructionsAfterInput(model) {
		if codexInstr == DefaultInstructions {
			devCodexBytes = codexRawDefaultDevInstr
		} else {
			devCodexBytes = buildRawDeveloperMessage(codexInstr)
		}
		codexInstr = ""
		if instructionsIdx >= 0 {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteIndex, Index: instructionsIdx})
		}
	}
	if codexInstr != "" {
		if codexInstr == DefaultInstructions {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "instructions", RawValue: codexRawDefaultInstrJSON})
		} else {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "instructions", RawValue: wire.AppendJSONString(nil, codexInstr)})
		}
	}

	var topToolsRaw []byte
	var topToolsRewritten []byte
	var topToolsEdits []codexRawEdit
	topToolsChanged := false
	topToolsCount := 0
	topToolsDeclaresSearch := false
	topToolsIsArray := false
	topToolsIsNullOrMissing := toolsIdx < 0
	if toolsIdx >= 0 {
		topToolsRaw = obj.Fields[toolsIdx].ValRaw(body)
		if bytes.Equal(topToolsRaw, codexNullLiteral) {
			topToolsIsNullOrMissing = true
		} else if len(topToolsRaw) > 0 && topToolsRaw[0] == '[' {
			topToolsIsArray = true
			var tOK bool
			topToolsRewritten, topToolsEdits, topToolsChanged, topToolsCount, topToolsDeclaresSearch, tOK = rewriteCodexToolsArrayRaw(topToolsRaw)
			if !tOK {
				return nil, RequestHeaderMeta{}, false, false
			}
		}
	}

	toolChoiceRaw := []byte(nil)
	toolChoiceSetAuto := false
	if toolChoiceIdx < 0 {
		toolChoiceSetAuto = true
	} else {
		toolChoiceRaw = obj.Fields[toolChoiceIdx].ValRaw(body)
		if bytes.Equal(toolChoiceRaw, codexNullLiteral) || bytes.Equal(toolChoiceRaw, []byte(`""`)) {
			toolChoiceSetAuto = true
		}
	}

	var liteSearchItem []byte
	overrideToolChoiceNone := false
	if searched && !additionalDeclaresSearch && !topToolsDeclaresSearch && (topToolsIsNullOrMissing || topToolsIsArray) {
		offered := additionalOffered || topToolsCount > 0
		searchLite := firstAdditionalOutIdx >= 0 || reasoningContextAllTurns
		switch {
		case firstAdditionalOutIdx >= 0:
			allItemsUntouched = false
			newTools := appendRawJSONArrayElem(firstAdditionalToolsRaw, codexRawCachedSearch)
			var ib [12]wire.TopLevelField
			addObj, aOK := wire.ParseTopLevelObjectBuf(outItems[firstAdditionalOutIdx], ib[:0])
			if !aOK {
				return nil, RequestHeaderMeta{}, false, false
			}
			outItems[firstAdditionalOutIdx] = addObj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "tools", RawValue: newTools})
		case searchLite:
			liteSearchItem = codexRawLiteCachedSearch
		default:
			baseTools := topToolsRaw
			if topToolsChanged {
				if len(topToolsEdits) > 0 {
					baseTools = appendAppliedCodexRawEdits(make([]byte, 0, estimateCodexEditsLen(len(topToolsRaw), topToolsEdits)), topToolsRaw, topToolsEdits)
					topToolsEdits = nil
				} else {
					baseTools = topToolsRewritten
				}
			}
			topToolsRewritten = appendRawJSONArrayElem(baseTools, codexRawCachedSearch)
			topToolsChanged = true
		}
		if !offered {
			if toolChoiceSetAuto || wire.JSONStringEquals(toolChoiceRaw, "auto") || wire.JSONStringEquals(toolChoiceRaw, "none") {
				overrideToolChoiceNone = true
			}
		}
	}

	if overrideToolChoiceNone {
		ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "tool_choice", RawValue: codexRawNone})
	} else if toolChoiceSetAuto {
		ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "tool_choice", RawValue: codexRawAuto})
	} else if len(toolChoiceRaw) > 0 && toolChoiceRaw[0] == '{' {
		tcRewritten, tcChg, tcOK := rewriteCodexToolChoiceRaw(toolChoiceRaw)
		if !tcOK {
			return nil, RequestHeaderMeta{}, false, false
		}
		if tcChg {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: toolChoiceIdx, Key: "tool_choice", RawValue: tcRewritten})
		}
	}

	if topToolsChanged && len(topToolsEdits) == 0 {
		if toolsIdx >= 0 {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: toolsIdx, Key: "tools", RawValue: topToolsRewritten})
		} else {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "tools", RawValue: topToolsRewritten})
		}
	}

	needInputRewrite := !allItemsUntouched || liteSearchItem != nil || devCodexBytes != nil || devOwnBytes != nil || inputIdx < 0
	inputPre := [3][]byte{liteSearchItem, devCodexBytes, devOwnBytes}

	if storeIdx >= 0 {
		if !bytes.Equal(obj.Fields[storeIdx].ValRaw(body), codexRawFalse) {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: storeIdx, Key: "store", RawValue: codexRawFalse})
		}
	} else {
		ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "store", RawValue: codexRawFalse})
	}
	if streamIdx >= 0 {
		if !bytes.Equal(obj.Fields[streamIdx].ValRaw(body), codexRawTrue) {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: streamIdx, Key: "stream", RawValue: codexRawTrue})
		}
	} else {
		ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "stream", RawValue: codexRawTrue})
	}
	if parallelIdx < 0 {
		ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "parallel_tool_calls", RawValue: codexRawTrue})
	}
	if textIdx < 0 {
		ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "text", RawValue: codexRawDefaultText})
	}

	if reasoningIsObj {
		var rOpsBacking [2]wire.SpliceOp
		rOps := rOpsBacking[:0]
		if effort == "ultra" {
			rOps = append(rOps, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: effortIdx, Key: "effort", RawValue: codexRawMax})
		}
		if effort != "none" && !lite && !reasoningHasSummary {
			rOps = append(rOps, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "summary", RawValue: codexRawAuto})
		}
		if len(rOps) > 0 {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: reasoningIdx, Key: "reasoning", RawValue: reasoningObj.Splice(rOps...)})
		}
	}

	if effort == "none" {
		if includeIdx >= 0 {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteIndex, Index: includeIdx})
		}
	} else {
		if includeIdx < 0 {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "include", RawValue: codexRawDefaultInclude})
		} else {
			incRaw := obj.Fields[includeIdx].ValRaw(body)
			if len(incRaw) == 0 || incRaw[0] != '[' {
				ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: includeIdx, Key: "include", RawValue: codexRawDefaultInclude})
			} else {
				hasEncrypted := false
				wire.VisitArraySpans(incRaw, func(elStart, elEnd int) bool {
					if wire.JSONStringEquals(incRaw[elStart:elEnd], "reasoning.encrypted_content") {
						hasEncrypted = true
						return false
					}
					return true
				})
				if !hasEncrypted {
					newInc := appendRawJSONArrayElem(incRaw, []byte(`"reasoning.encrypted_content"`))
					ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: includeIdx, Key: "include", RawValue: newInc})
				}
			}
		}
	}

	out := spliceCodexTopLevel(obj, ops, inputIdx, needInputRewrite, inputRaw, inputWasArray, allItemsUntouched, inputPre, outItems, toolsIdx, topToolsRaw, topToolsEdits)
	if hasCaseConflictMeta || nonStringMeta || hasNonStringCacheKey {
		return out, RequestHeaderMeta{}, false, true
	}
	return out, RequestHeaderMeta{
		Model:          model,
		PromptCacheKey: promptCacheKey,
		ServiceTier:    serviceTier,
	}, true, true
}

func appendRawJSONArrayElem(arrRaw []byte, elemRaw []byte) []byte {
	elemCap := len(elemRaw)
	if elemCap > maxCodexPreallocBytes {
		elemCap = maxCodexPreallocBytes
	}
	if len(arrRaw) == 0 || arrRaw[0] != '[' || arrRaw[len(arrRaw)-1] != ']' {
		out := make([]byte, 0, elemCap+2)
		out = append(out, '[')
		out = append(out, elemRaw...)
		out = append(out, ']')
		return out
	}
	inner := bytes.TrimSpace(arrRaw[1 : len(arrRaw)-1])
	if len(inner) == 0 {
		out := make([]byte, 0, elemCap+2)
		out = append(out, '[')
		out = append(out, elemRaw...)
		out = append(out, ']')
		return out
	}
	innerCap := len(inner)
	if innerCap > maxCodexPreallocBytes {
		innerCap = maxCodexPreallocBytes
	}
	out := make([]byte, 0, innerCap+elemCap+3)
	out = append(out, '[')
	out = append(out, inner...)
	out = append(out, ',')
	out = append(out, elemRaw...)
	out = append(out, ']')
	return out
}

func conversationKeyFromRawItems(instructions string, rawItems [][]byte) (string, bool) {
	h := sha256.New()
	h.Write([]byte(instructions))
	for _, raw := range rawItems {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var item any
		if dec.Decode(&item) != nil {
			return "", false
		}
		b, err := json.Marshal(item)
		if err != nil {
			return "", false
		}
		h.Write(b)
	}
	s := hex.EncodeToString(h.Sum(nil))
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32], true
}

func rewriteCodexToolChoiceRaw(raw []byte) ([]byte, bool, bool) {
	var backing [8]wire.TopLevelField
	tcObj, ok := wire.ParseTopLevelObjectBuf(raw, backing[:0])
	if !ok || !hasNoEscapeOrDupKeys(raw, tcObj.Fields) {
		return nil, false, false
	}
	typ := ""
	nameIdx := -1
	name := ""
	toolsIdx := -1
	for i := range tcObj.Fields {
		f := &tcObj.Fields[i]
		v := raw[f.ValStart:f.ValEnd]
		switch string(raw[f.KeyStart+1 : f.KeyEnd-1]) {
		case "type":
			if len(v) >= 2 && v[0] == '"' {
				s, dok := decodeCodexJSONString(v)
				if !dok {
					return nil, false, false
				}
				typ = s
			}
		case "name":
			if len(v) >= 2 && v[0] == '"' {
				s, dok := decodeCodexJSONString(v)
				if !dok {
					return nil, false, false
				}
				nameIdx = i
				name = s
			}
		case "tools":
			toolsIdx = i
		}
	}
	switch typ {
	case "function", "custom":
		if nameIdx >= 0 {
			if clean := CodexToolName(name); clean != name {
				return tcObj.Splice(wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: nameIdx, Key: "name", RawValue: wire.AppendJSONString(nil, clean)}), true, true
			}
		}
	case "allowed_tools":
		if toolsIdx >= 0 {
			tRaw := raw[tcObj.Fields[toolsIdx].ValStart:tcObj.Fields[toolsIdx].ValEnd]
			if len(tRaw) > 0 && tRaw[0] == '[' {
				dec := json.NewDecoder(bytes.NewReader(tRaw))
				dec.UseNumber()
				var ts []any
				if dec.Decode(&ts) != nil {
					return nil, false, false
				}
				if rewriteCodexToolNamesSlice(ts) {
					enc, eOK := encodeCodexJSON(ts)
					if !eOK {
						return nil, false, false
					}
					return tcObj.Splice(wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: toolsIdx, Key: "tools", RawValue: enc}), true, true
				}
			}
		}
	}
	return raw, false, true
}

func rewriteCodexToolNamesSlice(ts []any) bool {
	changed := false
	for _, raw := range ts {
		t, _ := raw.(map[string]any)
		switch t["type"] {
		case "function", "custom":
			if n, ok := t["name"].(string); ok {
				if c := CodexToolName(n); c != n {
					t["name"] = c
					changed = true
				}
			}
		case "namespace":
			nested, _ := t["tools"].([]any)
			if rewriteCodexToolNamesSlice(nested) {
				changed = true
			}
		}
	}
	return changed
}

const (
	maxCodexToolCacheEntries     = 2048
	maxCodexToolCacheBytes       = 16 << 20
	maxCodexToolCacheEntryBytes  = 256 << 10
	maxCodexToolsArrayCacheCount = 256
	maxCodexToolsArrayCacheBytes = 16 << 20
	maxCodexToolsArrayEntryBytes = 2 << 20
	maxRawStrictSchemaDepth      = 64
)

func matchKnownCodexItemType(raw []byte) (string, bool) {
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		switch string(inner) {
		case "message":
			return "message", true
		case "reasoning":
			return "reasoning", true
		case "function_call":
			return "function_call", true
		case "function_call_output":
			return "function_call_output", true
		case "local_shell_call":
			return "local_shell_call", true
		case "local_shell_call_output":
			return "local_shell_call_output", true
		case "custom_tool_call":
			return "custom_tool_call", true
		case "custom_tool_call_output":
			return "custom_tool_call_output", true
		case "tool_search_call":
			return "tool_search_call", true
		case "tool_search_output":
			return "tool_search_output", true
		case "item_reference":
			return "item_reference", true
		case "web_search_call":
			return "web_search_call", true
		case "additional_tools":
			return "additional_tools", true
		default:
			if utf8.Valid(inner) {
				return string(inner), true
			}
		}
	}
	return decodeCodexJSONString(raw)
}

func matchKnownCodexRole(raw []byte) (string, bool) {
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		switch string(inner) {
		case "user":
			return "user", true
		case "assistant":
			return "assistant", true
		case "system":
			return "system", true
		case "developer":
			return "developer", true
		default:
			if utf8.Valid(inner) {
				return string(inner), true
			}
		}
	}
	return decodeCodexJSONString(raw)
}

func isValidCodexNameBytes(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range b {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}

type codexRawEditKind uint8

const (
	codexEditOneOfToAnyOf codexRawEditKind = iota
	codexEditStrictToFalse
	codexEditAppendStrictFalse
)

type codexRawEdit struct {
	start int
	end   int
	kind  codexRawEditKind
}

func codexRawEditRepl(kind codexRawEditKind) []byte {
	switch kind {
	case codexEditOneOfToAnyOf:
		return codexRawAnyOf
	case codexEditStrictToFalse:
		return codexRawFalse
	case codexEditAppendStrictFalse:
		return codexRawAppendStrictFalse
	default:
		return nil
	}
}

func estimateCodexEditsLen(srcLen int, edits []codexRawEdit) int {
	total := srcLen
	if total < 0 {
		total = 0
	} else if total > maxCodexPreallocBytes {
		total = maxCodexPreallocBytes
	}
	for _, e := range edits {
		span := e.end - e.start
		replLen := len(codexRawEditRepl(e.kind))
		if replLen >= span {
			total = addBoundedCodexCap(total, replLen-span)
		} else {
			shrink := span - replLen
			if shrink >= total {
				total = 0
			} else {
				total -= shrink
			}
		}
	}
	return total
}

func validCodexRawEdits(srcLen int, edits []codexRawEdit) bool {
	prevEnd := 0
	for _, e := range edits {
		if e.start < prevEnd || e.end < e.start || e.end > srcLen {
			return false
		}
		prevEnd = e.end
	}
	return true
}

func appendAppliedCodexRawEdits(dst, src []byte, edits []codexRawEdit) []byte {
	if len(edits) == 0 {
		return append(dst, src...)
	}
	pos := 0
	for _, e := range edits {
		dst = append(dst, src[pos:e.start]...)
		dst = append(dst, codexRawEditRepl(e.kind)...)
		pos = e.end
	}
	return append(dst, src[pos:]...)
}

type codexCacheKey struct {
	sum    [32]byte
	length int
}

type codexToolCacheEntry struct {
	key            codexCacheKey
	edits          []codexRawEdit
	declaresSearch bool
	count          int
	bytes          int
}

type codexToolCache struct {
	mu         sync.RWMutex
	maxEntries int
	maxBytes   int
	maxEntry   int
	entries    map[codexCacheKey]*codexToolCacheEntry
	ring       []*codexToolCacheEntry
	head       int
	size       int
	totalBytes int
}

func newCodexToolCache(maxEntries, maxBytes, maxEntry int) *codexToolCache {
	return &codexToolCache{
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		maxEntry:   maxEntry,
		entries:    make(map[codexCacheKey]*codexToolCacheEntry, min(maxEntries, 256)),
		ring:       make([]*codexToolCacheEntry, maxEntries),
	}
}

var (
	globalCodexToolCache       = newCodexToolCache(maxCodexToolCacheEntries, maxCodexToolCacheBytes, maxCodexToolCacheEntryBytes)
	globalCodexToolsArrayCache = newCodexToolCache(maxCodexToolsArrayCacheCount, maxCodexToolsArrayCacheBytes, maxCodexToolsArrayEntryBytes)
)

func (c *codexToolCache) get(key codexCacheKey) (*codexToolCacheEntry, bool) {
	c.mu.RLock()
	e, ok := c.entries[key]
	c.mu.RUnlock()
	return e, ok
}

func (c *codexToolCache) put(entry *codexToolCacheEntry) {
	if entry.bytes > c.maxEntry || entry.bytes > c.maxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[entry.key]; exists {
		return
	}
	for c.size > 0 && (c.size >= c.maxEntries || c.totalBytes+entry.bytes > c.maxBytes) {
		evict := c.ring[c.head]
		c.ring[c.head] = nil
		c.head = (c.head + 1) % c.maxEntries
		c.size--
		c.totalBytes -= evict.bytes
		delete(c.entries, evict.key)
	}
	tail := (c.head + c.size) % c.maxEntries
	c.ring[tail] = entry
	c.size++
	c.entries[entry.key] = entry
	c.totalBytes += entry.bytes
}

func isStrictBadKeywordBytes(k []byte) bool {
	switch string(k) {
	case "allOf", "not", "if", "then", "else", "uniqueItems", "minProperties", "maxProperties", "patternProperties":
		return true
	}
	return false
}

func isSchemaMapKeyBytes(k []byte) bool {
	switch string(k) {
	case "properties", "$defs", "definitions", "patternProperties", "dependentSchemas":
		return true
	}
	return false
}

func isSchemaOneOrListKeyBytes(k []byte) bool {
	switch string(k) {
	case "items", "additionalProperties", "not", "if", "then", "else",
		"contains", "propertyNames", "unevaluatedProperties", "unevaluatedItems", "contentSchema",
		"anyOf", "oneOf", "allOf", "prefixItems":
		return true
	}
	return false
}

func inspectRawStrictSchema(src []byte, start, end, depth int, oneOfOffsets *[]int) (hasBadOther bool, ok bool) {
	if start >= end {
		return false, true
	}
	if depth >= maxRawStrictSchemaDepth {
		return false, false
	}
	raw := src[start:end]
	switch raw[0] {
	case '[':
		var spansBacking [16]wire.Span
		spans, sOK := wire.ScanArraySpansBuf(raw, spansBacking[:0])
		if !sOK {
			return false, false
		}
		for _, sp := range spans {
			bad, subOK := inspectRawStrictSchema(src, start+sp.Start, start+sp.End, depth+1, oneOfOffsets)
			if !subOK {
				return false, false
			}
			if bad {
				return true, true
			}
		}
		return false, true
	case '{':
		var fieldsBacking [16]wire.TopLevelField
		n, overflow, fOK := wire.ScanTopLevelFields(raw, fieldsBacking[:])
		if !fOK {
			return false, false
		}
		var fields []wire.TopLevelField
		if !overflow {
			fields = fieldsBacking[:n]
		} else {
			obj, pOK := wire.ParseTopLevelObject(raw)
			if !pOK {
				return false, false
			}
			fields = obj.Fields
		}
		if !hasNoEscapeOrDupKeys(raw, fields) {
			return false, false
		}

		oneOfOffset := -1
		hasAnyOf := false
		isTypeObj := false
		hasAPFalse := false
		propsIdx := -1
		reqIdx := -1

		for i := range fields {
			f := &fields[i]
			k := raw[f.KeyStart+1 : f.KeyEnd-1]
			v := raw[f.ValStart:f.ValEnd]
			switch string(k) {
			case "oneOf":
				oneOfOffset = start + f.KeyStart + 1
			case "anyOf":
				hasAnyOf = true
			case "pattern":
				if len(v) >= 2 && v[0] == '"' {
					if bytes.IndexByte(v, '\\') >= 0 {
						p, pOK := decodeCodexJSONString(v)
						if !pOK {
							return false, false
						}
						if lookaroundRE.MatchString(p) {
							return true, true
						}
					} else if bytes.Contains(v, []byte("(?")) && lookaroundRE.Match(v[1:len(v)-1]) {
						return true, true
					}
				}
			case "type":
				if wire.JSONStringEquals(v, "object") {
					isTypeObj = true
				}
			case "additionalProperties":
				if bytes.Equal(v, codexRawFalse) {
					hasAPFalse = true
				}
			case "properties":
				propsIdx = i
			case "required":
				reqIdx = i
			default:
				if isStrictBadKeywordBytes(k) {
					return true, true
				}
			}
		}

		if oneOfOffset >= 0 {
			if hasAnyOf {
				return true, true
			}
			*oneOfOffsets = append(*oneOfOffsets, oneOfOffset)
		}

		var parsedPropsBacking [16]wire.TopLevelField
		var parsedPropsFields []wire.TopLevelField
		parsedPropsValid := false

		if isTypeObj {
			if !hasAPFalse {
				return true, true
			}
			if propsIdx >= 0 {
				pRaw := raw[fields[propsIdx].ValStart:fields[propsIdx].ValEnd]
				if len(pRaw) > 0 && pRaw[0] == '{' {
					pn, pov, pOK := wire.ScanTopLevelFields(pRaw, parsedPropsBacking[:])
					if !pOK {
						return false, false
					}
					if !pov {
						parsedPropsFields = parsedPropsBacking[:pn]
					} else {
						pObj, ppOK := wire.ParseTopLevelObject(pRaw)
						if !ppOK {
							return false, false
						}
						parsedPropsFields = pObj.Fields
					}
					if !hasNoEscapeOrDupKeys(pRaw, parsedPropsFields) {
						return false, false
					}
					parsedPropsValid = true
					if len(parsedPropsFields) > 0 {
						if reqIdx < 0 {
							return true, true
						}
						rRaw := raw[fields[reqIdx].ValStart:fields[reqIdx].ValEnd]
						if len(rRaw) == 0 || rRaw[0] != '[' {
							return true, true
						}
						var rSpansBacking [16]wire.Span
						rSpans, rOK := wire.ScanArraySpansBuf(rRaw, rSpansBacking[:0])
						if !rOK {
							return false, false
						}
						if len(rSpans) < len(parsedPropsFields) {
							return true, true
						}
						if len(parsedPropsFields) <= 8 {
							for pi := range parsedPropsFields {
								pk := pRaw[parsedPropsFields[pi].KeyStart+1 : parsedPropsFields[pi].KeyEnd-1]
								found := false
								for _, rsp := range rSpans {
									rv := rRaw[rsp.Start:rsp.End]
									if len(rv) >= 2 && rv[0] == '"' {
										if bytes.IndexByte(rv[1:len(rv)-1], '\\') < 0 {
											if bytes.Equal(rv[1:len(rv)-1], pk) {
												found = true
												break
											}
										} else if rs, dok := decodeCodexJSONString(rv); dok && rs == string(pk) {
											found = true
											break
										}
									}
								}
								if !found {
									return true, true
								}
							}
						} else {
							reqSet := make(map[string]struct{}, len(rSpans))
							for _, rsp := range rSpans {
								rv := rRaw[rsp.Start:rsp.End]
								if len(rv) >= 2 && rv[0] == '"' {
									if rs, dok := decodeCodexJSONString(rv); dok {
										reqSet[rs] = struct{}{}
									}
								}
							}
							for pi := range parsedPropsFields {
								if _, found := reqSet[string(pRaw[parsedPropsFields[pi].KeyStart+1:parsedPropsFields[pi].KeyEnd-1])]; !found {
									return true, true
								}
							}
						}
					}
				}
			}
		}

		for i := range fields {
			f := &fields[i]
			k := raw[f.KeyStart+1 : f.KeyEnd-1]
			v := raw[f.ValStart:f.ValEnd]
			if len(v) == 0 {
				continue
			}
			if isSchemaMapKeyBytes(k) && v[0] == '{' {
				mBase := start + f.ValStart
				var mFields []wire.TopLevelField
				if i == propsIdx && parsedPropsValid {
					mFields = parsedPropsFields
				} else {
					var mBacking [16]wire.TopLevelField
					mn, mov, mOK := wire.ScanTopLevelFields(v, mBacking[:])
					if !mOK {
						return false, false
					}
					if !mov {
						mFields = mBacking[:mn]
					} else {
						mObj, mpOK := wire.ParseTopLevelObject(v)
						if !mpOK {
							return false, false
						}
						mFields = mObj.Fields
					}
					if !hasNoEscapeOrDupKeys(v, mFields) {
						return false, false
					}
				}
				for mi := range mFields {
					mf := &mFields[mi]
					bad, subOK := inspectRawStrictSchema(src, mBase+mf.ValStart, mBase+mf.ValEnd, depth+1, oneOfOffsets)
					if !subOK {
						return false, false
					}
					if bad {
						return true, true
					}
				}
				continue
			}
			if isSchemaOneOrListKeyBytes(k) && (v[0] == '{' || v[0] == '[') {
				bad, subOK := inspectRawStrictSchema(src, start+f.ValStart, start+f.ValEnd, depth+1, oneOfOffsets)
				if !subOK {
					return false, false
				}
				if bad {
					return true, true
				}
			}
		}
		return false, true
	default:
		return false, true
	}
}

func rewriteSingleCodexToolRawFast(raw []byte) (out []byte, edits []codexRawEdit, changed bool, hasSearch bool, cacheable bool, handled bool) {
	var fBacking [10]wire.TopLevelField
	obj, ok := wire.ParseTopLevelObjectBuf(raw, fBacking[:0])
	if !ok || !hasNoEscapeOrDupKeys(raw, obj.Fields) {
		return nil, nil, false, false, false, false
	}
	typIdx := -1
	nameIdx := -1
	strictIdx := -1
	paramsIdx := -1
	for i := range obj.Fields {
		f := &obj.Fields[i]
		switch string(raw[f.KeyStart+1 : f.KeyEnd-1]) {
		case "type":
			typIdx = i
		case "name":
			nameIdx = i
		case "strict":
			strictIdx = i
		case "parameters":
			paramsIdx = i
		}
	}
	if typIdx < 0 {
		return raw, nil, false, false, true, true
	}
	typRaw := obj.Fields[typIdx].ValRaw(raw)
	if len(typRaw) < 2 || typRaw[0] != '"' || bytes.IndexByte(typRaw, '\\') >= 0 {
		return nil, nil, false, false, false, false
	}
	typ := string(typRaw[1 : len(typRaw)-1])
	if strings.HasPrefix(typ, "web_search") {
		return raw, nil, false, true, true, true
	}
	switch typ {
	case "namespace":
		return nil, nil, false, false, false, false
	case "custom":
		if nameIdx >= 0 {
			nRaw := obj.Fields[nameIdx].ValRaw(raw)
			if len(nRaw) >= 2 && nRaw[0] == '"' {
				if bytes.IndexByte(nRaw, '\\') < 0 && isValidCodexNameBytes(nRaw[1:len(nRaw)-1]) {
					return raw, nil, false, false, true, true
				}
				name, dok := decodeCodexJSONString(nRaw)
				if !dok {
					return nil, nil, false, false, false, false
				}
				if clean := CodexToolName(name); clean != name {
					return obj.Splice(wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: nameIdx, Key: "name", RawValue: wire.AppendJSONString(nil, clean)}), nil, true, false, false, true
				}
			}
		}
		return raw, nil, false, false, true, true
	case "function":
		var nameClean []byte
		if nameIdx >= 0 {
			nRaw := obj.Fields[nameIdx].ValRaw(raw)
			if len(nRaw) >= 2 && nRaw[0] == '"' {
				if bytes.IndexByte(nRaw, '\\') < 0 {
					inner := nRaw[1 : len(nRaw)-1]
					if string(inner) == "web.run" {
						hasSearch = true
					}
					if !isValidCodexNameBytes(inner) {
						if name, dok := decodeCodexJSONString(nRaw); dok {
							if clean := CodexToolName(name); clean != name {
								nameClean = wire.AppendJSONString(nil, clean)
							}
						} else {
							return nil, nil, false, false, false, false
						}
					}
				} else {
					name, dok := decodeCodexJSONString(nRaw)
					if !dok {
						return nil, nil, false, false, false, false
					}
					if name == "web.run" {
						hasSearch = true
					}
					if clean := CodexToolName(name); clean != name {
						nameClean = wire.AppendJSONString(nil, clean)
					}
				}
			}
		}

		setStrictFalse := false
		var oneOfBacking [8]int
		oneOfOffsets := oneOfBacking[:0]
		if strictIdx < 0 {
			setStrictFalse = true
		} else {
			sRaw := obj.Fields[strictIdx].ValRaw(raw)
			switch {
			case bytes.Equal(sRaw, codexRawFalse):
			case bytes.Equal(sRaw, codexRawTrue):
				if paramsIdx < 0 {
					setStrictFalse = true
				} else {
					pf := &obj.Fields[paramsIdx]
					pRaw := raw[pf.ValStart:pf.ValEnd]
					if len(pRaw) == 0 || pRaw[0] != '{' {
						setStrictFalse = true
					} else {
						bad, sOK := inspectRawStrictSchema(raw, pf.ValStart, pf.ValEnd, 0, &oneOfOffsets)
						if !sOK {
							return nil, nil, false, false, false, false
						}
						if bad {
							setStrictFalse = true
							oneOfOffsets = oneOfOffsets[:0]
						}
					}
				}
			default:
				setStrictFalse = true
			}
		}

		if nameClean == nil {
			if !setStrictFalse && len(oneOfOffsets) == 0 {
				return raw, nil, false, hasSearch, true, true
			}
			if setStrictFalse {
				var plan []codexRawEdit
				if strictIdx >= 0 {
					sf := &obj.Fields[strictIdx]
					plan = []codexRawEdit{{start: sf.ValStart, end: sf.ValEnd, kind: codexEditStrictToFalse}}
				} else {
					plan = []codexRawEdit{{start: obj.Close, end: obj.Close, kind: codexEditAppendStrictFalse}}
				}
				if !validCodexRawEdits(len(raw), plan) {
					return nil, nil, false, false, false, false
				}
				return nil, plan, true, hasSearch, true, true
			}
			slices.Sort(oneOfOffsets)
			plan := make([]codexRawEdit, len(oneOfOffsets))
			for i, off := range oneOfOffsets {
				plan[i] = codexRawEdit{start: off, end: off + 5, kind: codexEditOneOfToAnyOf}
			}
			if !validCodexRawEdits(len(raw), plan) {
				return nil, nil, false, false, false, false
			}
			return nil, plan, true, hasSearch, true, true
		}

		var opsBacking [3]wire.SpliceOp
		ops := opsBacking[:0]
		ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: nameIdx, Key: "name", RawValue: nameClean})
		if setStrictFalse {
			if strictIdx >= 0 {
				ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: strictIdx, Key: "strict", RawValue: codexRawFalse})
			} else {
				ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "strict", RawValue: codexRawFalse})
			}
		} else if len(oneOfOffsets) > 0 {
			pf := &obj.Fields[paramsIdx]
			pCopy := make([]byte, pf.ValEnd-pf.ValStart)
			copy(pCopy, raw[pf.ValStart:pf.ValEnd])
			for _, off := range oneOfOffsets {
				rel := off - pf.ValStart
				if rel < 0 || rel+5 > len(pCopy) {
					return nil, nil, false, false, false, false
				}
				pCopy[rel] = 'a'
				pCopy[rel+1] = 'n'
				pCopy[rel+2] = 'y'
			}
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: paramsIdx, Key: "parameters", RawValue: pCopy})
		}
		return obj.Splice(ops...), nil, true, hasSearch, false, true
	default:
		return raw, nil, false, false, true, true
	}
}

func rewriteSingleCodexToolRaw(raw []byte) (out []byte, edits []codexRawEdit, changed bool, hasSearch bool, cacheable bool, ok bool) {
	if len(raw) == 0 || raw[0] != '{' {
		return raw, nil, false, false, true, true
	}
	key := codexCacheKey{sum: sha256.Sum256(raw), length: len(raw)}
	if e, hit := globalCodexToolCache.get(key); hit && validCodexRawEdits(len(raw), e.edits) {
		if len(e.edits) == 0 {
			return raw, nil, false, e.declaresSearch, true, true
		}
		return nil, e.edits, true, e.declaresSearch, true, true
	}

	if fastOut, fastEdits, fastChg, fastSearch, fastCacheable, handled := rewriteSingleCodexToolRawFast(raw); handled {
		if len(fastEdits) > 0 && !validCodexRawEdits(len(raw), fastEdits) {
			return nil, nil, false, false, false, false
		}
		if fastCacheable {
			globalCodexToolCache.put(&codexToolCacheEntry{
				key:            key,
				edits:          fastEdits,
				declaresSearch: fastSearch,
				bytes:          len(fastEdits)*24 + 96,
			})
		}
		return fastOut, fastEdits, fastChg, fastSearch, fastCacheable, true
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var tm map[string]any
	if dec.Decode(&tm) != nil || tm == nil {
		return nil, nil, false, false, false, false
	}

	hasSearch = declaresSearch([]any{tm})
	modified := false
	var fixToolObj func(o map[string]any)
	fixToolObj = func(o map[string]any) {
		switch o["type"] {
		case "function":
			if n, ok := o["name"].(string); ok {
				if c := CodexToolName(n); c != n {
					o["name"] = c
					modified = true
				}
			}
			if fixStrictTool(o) {
				modified = true
			}
		case "custom":
			if n, ok := o["name"].(string); ok {
				if c := CodexToolName(n); c != n {
					o["name"] = c
					modified = true
				}
			}
		case "namespace":
			nested, _ := o["tools"].([]any)
			for _, subRaw := range nested {
				if sub, ok := subRaw.(map[string]any); ok {
					fixToolObj(sub)
				}
			}
		}
	}
	fixToolObj(tm)

	if !modified {
		globalCodexToolCache.put(&codexToolCacheEntry{
			key:            key,
			edits:          nil,
			declaresSearch: hasSearch,
			bytes:          96,
		})
		return raw, nil, false, hasSearch, true, true
	}
	outBytes, eOK := encodeCodexJSON(tm)
	if !eOK {
		return nil, nil, false, false, false, false
	}
	return outBytes, nil, true, hasSearch, false, true
}

func rewriteCodexToolsArrayRaw(toolsRaw []byte) (out []byte, edits []codexRawEdit, changed bool, count int, hasSearch bool, ok bool) {
	arrKey := codexCacheKey{sum: sha256.Sum256(toolsRaw), length: len(toolsRaw)}
	if e, hit := globalCodexToolsArrayCache.get(arrKey); hit && validCodexRawEdits(len(toolsRaw), e.edits) {
		if len(e.edits) == 0 {
			return toolsRaw, nil, false, e.count, e.declaresSearch, true
		}
		return nil, e.edits, true, e.count, e.declaresSearch, true
	}

	var spanBacking [64]wire.Span
	spans, sOK := wire.ScanArraySpansBuf(toolsRaw, spanBacking[:0])
	if !sOK {
		return nil, nil, false, 0, false, false
	}
	count = len(spans)
	if count == 0 {
		return toolsRaw, nil, false, 0, false, true
	}

	allCacheable := true
	var arrayEdits []codexRawEdit
	var rewritten [][]byte

	materializePrior := func(upTo int) {
		rewritten = make([][]byte, count)
		edIdx := 0
		for j := range upTo {
			sp := spans[j]
			startIdx := edIdx
			for edIdx < len(arrayEdits) && arrayEdits[edIdx].end <= sp.End {
				edIdx++
			}
			elRaw := toolsRaw[sp.Start:sp.End]
			if edIdx == startIdx {
				rewritten[j] = elRaw
				continue
			}
			relEdits := make([]codexRawEdit, edIdx-startIdx)
			for k := range relEdits {
				ed := arrayEdits[startIdx+k]
				relEdits[k] = codexRawEdit{start: ed.start - sp.Start, end: ed.end - sp.Start, kind: ed.kind}
			}
			rewritten[j] = appendAppliedCodexRawEdits(make([]byte, 0, estimateCodexEditsLen(len(elRaw), relEdits)), elRaw, relEdits)
		}
		arrayEdits = nil
	}

	for i, sp := range spans {
		elRaw := toolsRaw[sp.Start:sp.End]
		elOut, elEdits, elChg, elSearch, elCacheable, elOK := rewriteSingleCodexToolRaw(elRaw)
		if !elOK {
			return nil, nil, false, 0, false, false
		}
		if elSearch {
			hasSearch = true
		}
		if allCacheable && elCacheable {
			for _, ed := range elEdits {
				arrayEdits = append(arrayEdits, codexRawEdit{
					start: sp.Start + ed.start,
					end:   sp.Start + ed.end,
					kind:  ed.kind,
				})
			}
			continue
		}
		if allCacheable {
			allCacheable = false
			materializePrior(i)
		}
		if !elChg {
			rewritten[i] = elRaw
		} else if len(elEdits) > 0 {
			rewritten[i] = appendAppliedCodexRawEdits(make([]byte, 0, estimateCodexEditsLen(len(elRaw), elEdits)), elRaw, elEdits)
		} else {
			rewritten[i] = elOut
		}
	}

	if allCacheable {
		if !validCodexRawEdits(len(toolsRaw), arrayEdits) {
			return nil, nil, false, 0, false, false
		}
		globalCodexToolsArrayCache.put(&codexToolCacheEntry{
			key:            arrKey,
			edits:          arrayEdits,
			declaresSearch: hasSearch,
			count:          count,
			bytes:          len(arrayEdits)*24 + 96,
		})
		if len(arrayEdits) == 0 {
			return toolsRaw, nil, false, count, hasSearch, true
		}
		return nil, arrayEdits, true, count, hasSearch, true
	}

	totalLen := addBoundedCodexCap(2, count)
	for _, b := range rewritten {
		totalLen = addBoundedCodexCap(totalLen, len(b))
	}
	if totalLen > maxCodexPreallocBytes {
		totalLen = maxCodexPreallocBytes
	}
	buf := make([]byte, 0, totalLen)
	buf = append(buf, '[')
	for i, b := range rewritten {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, b...)
	}
	buf = append(buf, ']')
	return buf, nil, true, count, hasSearch, true
}

func rewriteResponsesBodySlow(body []byte, modelOverride string) ([]byte, RequestHeaderMeta, bool) {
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
	if isValidCodexNameBytes([]byte(name)) {
		return name
	}
	b := []byte(name)
	capHint := len(b)
	if capHint > 55 {
		capHint = 55
	}
	out := make([]byte, 0, capHint)
	for _, c := range b {
		if len(out) == 55 {
			break
		}
		if c == '_' || c == '.' || c == '-' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			out = append(out, c)
		} else {
			out = append(out, '_')
		}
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

func fixStrictTool(t map[string]any) bool {
	s, ok := t["strict"].(bool)
	if !ok {
		t["strict"] = false
		return true
	}
	if !s {
		return false
	}
	params, _ := t["parameters"].(map[string]any)
	if params == nil {
		t["strict"] = false
		return true
	}
	hasOneOf, hasBadOther := inspectStrictSchema(params)
	if hasBadOther {
		t["strict"] = false
		return true
	}
	if hasOneOf {
		renameOneOfInPlace(params)
		return true
	}
	return false
}

var (
	schemaMaps        = []string{"properties", "$defs", "definitions", "patternProperties", "dependentSchemas"}
	schemaOne         = []string{"items", "additionalProperties", "not", "if", "then", "else", "contains", "propertyNames", "unevaluatedProperties", "unevaluatedItems", "contentSchema"}
	schemaList        = []string{"anyOf", "oneOf", "allOf", "prefixItems"}
	schemaOneAndList  = append(append([]string(nil), schemaOne...), schemaList...)
	strictBadKeywords = map[string]bool{"allOf": true, "not": true, "if": true, "then": true, "else": true, "uniqueItems": true, "minProperties": true, "maxProperties": true, "patternProperties": true, "oneOf": true}
)

func renameOneOfInPlace(s any) {
	switch x := s.(type) {
	case []any:
		for _, c := range x {
			renameOneOfInPlace(c)
		}
	case map[string]any:
		for _, k := range schemaMaps {
			if m, ok := x[k].(map[string]any); ok {
				for _, sub := range m {
					renameOneOfInPlace(sub)
				}
			}
		}
		for _, k := range schemaOneAndList {
			if v, ok := x[k]; ok {
				renameOneOfInPlace(v)
			}
		}
		if v, hasOne := x["oneOf"]; hasOne {
			if _, hasAny := x["anyOf"]; !hasAny {
				x["anyOf"] = v
				delete(x, "oneOf")
			}
		}
	}
}

func inspectStrictSchema(v any) (hasOneOf bool, hasBadOther bool) {
	switch x := v.(type) {
	case []any:
		for _, c := range x {
			o, b := inspectStrictSchema(c)
			if b {
				return false, true
			}
			if o {
				hasOneOf = true
			}
		}
	case map[string]any:
		_, hasAnyOf := x["anyOf"]
		for k, c := range x {
			if k == "oneOf" {
				if hasAnyOf {
					return false, true
				}
				hasOneOf = true
				continue
			}
			if strictBadKeywords[k] {
				return false, true
			}
			if k == "pattern" {
				if p, ok := c.(string); ok && lookaroundRE.MatchString(p) {
					return false, true
				}
			}
		}
		if x["type"] == "object" {
			if ap, ok := x["additionalProperties"].(bool); !ok || ap {
				return false, true
			}
			if props, ok := x["properties"].(map[string]any); ok && len(props) > 0 {
				reqList, _ := x["required"].([]any)
				if len(reqList) < len(props) {
					return false, true
				}
				if len(props) <= 8 {
					for name := range props {
						found := false
						for _, r := range reqList {
							if rs, ok := r.(string); ok && rs == name {
								found = true
								break
							}
						}
						if !found {
							return false, true
						}
					}
				} else {
					reqSet := make(map[string]bool, len(reqList))
					for _, r := range reqList {
						if rs, ok := r.(string); ok {
							reqSet[rs] = true
						}
					}
					for name := range props {
						if !reqSet[name] {
							return false, true
						}
					}
				}
			}
		}
		for _, k := range schemaMaps {
			if m, ok := x[k].(map[string]any); ok {
				for _, sub := range m {
					o, b := inspectStrictSchema(sub)
					if b {
						return false, true
					}
					if o {
						hasOneOf = true
					}
				}
			}
		}
		for _, k := range schemaOneAndList {
			if sub, ok := x[k]; ok {
				o, b := inspectStrictSchema(sub)
				if b {
					return false, true
				}
				if o {
					hasOneOf = true
				}
			}
		}
	}
	return hasOneOf, false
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
