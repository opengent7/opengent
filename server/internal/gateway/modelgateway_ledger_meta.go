package gateway

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const llmSessionHMACHKDFLabel = "opengent-llm-session-v1"

// LLMSessionHMACSecretLabel returns the HKDF label used to derive the gateway
// root key for monthly tenant-keyed irreversible session fingerprints (D-133).
func LLMSessionHMACSecretLabel() string { return llmSessionHMACHKDFLabel }

// computeSessionHash computes an irreversible, tenant- and calendar-month-keyed
// HMAC fingerprint (`sesh_<32hex>`) from the client session header.
// Returns "" when rootKey/tenantID is absent or no client session header is present.
func computeSessionHash(rootKey []byte, tenantID, callerScope string, h http.Header, now time.Time) string {
	if len(rootKey) == 0 || tenantID == "" {
		return ""
	}
	raw := route.SessionHeaderValue(h)
	if raw == "" {
		return ""
	}
	month := now.UTC().Format("2006-01")
	subMAC := hmac.New(sha256.New, rootKey)
	_, _ = subMAC.Write([]byte(tenantID))
	_, _ = subMAC.Write([]byte{0})
	_, _ = subMAC.Write([]byte(month))
	subKey := subMAC.Sum(nil)
	defer clear(subKey)

	tagMAC := hmac.New(sha256.New, subKey)
	_, _ = tagMAC.Write([]byte(callerScope))
	_, _ = tagMAC.Write([]byte{0})
	_, _ = tagMAC.Write([]byte(raw))
	tag := tagMAC.Sum(nil)
	return "sesh_" + hex.EncodeToString(tag[:16])
}

// measureContextSegments counts pure raw JSON byte lengths of the system, tools,
// and messages context segments for `/m/` model gateway requests (D-133).
// Never called on `/p/` credential-substitution requests; returns nils for non-objects.
func measureContextSegments(proto wire.Protocol, body []byte) (systemBytes, toolsBytes, messagesBytes *int64) {
	if len(body) == 0 {
		return nil, nil, nil
	}
	var backing [32]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(body, backing[:])
	if !ok {
		return nil, nil, nil
	}
	var fields []wire.TopLevelField
	src := body
	if !overflow {
		fields = backing[:n]
	} else {
		obj, ok := wire.ParseTopLevelObject(body)
		if !ok {
			return nil, nil, nil
		}
		src, fields = obj.Src, obj.Fields
	}
	return measureContextSegmentsFromFields(proto, src, fields)
}

func measureContextSegmentsFromFields(proto wire.Protocol, src []byte, fields []wire.TopLevelField) (systemBytes, toolsBytes, messagesBytes *int64) {
	var sysN, toolsN, msgN int64
	for i := range fields {
		f := &fields[i]
		raw := bytes.TrimSpace(f.ValRaw(src))
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			continue
		}
		rawLen := int64(len(raw))
		switch proto {
		case wire.Anthropic:
			switch {
			case f.KeyEqualFold(src, "system"):
				sysN += rawLen
			case f.KeyEqualFold(src, "tools"):
				toolsN += rawLen
			case f.KeyEqualFold(src, "messages"):
				msgN += rawLen
			}
		case wire.Chat:
			switch {
			case f.KeyEqualFold(src, "tools") || f.KeyEqualFold(src, "functions"):
				toolsN += rawLen
			case f.KeyEqualFold(src, "messages"):
				sPart, mPart := splitChatMessageBytes(raw)
				sysN += sPart
				msgN += mPart
			}
		case wire.Responses:
			switch {
			case f.KeyEqualFold(src, "instructions"):
				sysN += rawLen
			case f.KeyEqualFold(src, "tools"):
				toolsN += rawLen
			case f.KeyEqualFold(src, "input"):
				msgN += rawLen
			}
		case wire.Gemini:
			switch {
			case f.KeyEqualFold(src, "systeminstruction") || f.KeyEqualFold(src, "system_instruction"):
				sysN += rawLen
			case f.KeyEqualFold(src, "tools"):
				toolsN += rawLen
			case f.KeyEqualFold(src, "contents"):
				msgN += rawLen
			}
		}
	}
	return &sysN, &toolsN, &msgN
}

// splitChatMessageBytes attributes system/developer role entries inside OpenAI
// Chat `messages` to systemBytes and all remaining items to messagesBytes using
// a zero-copy byte-span scan so prompt contents are never copied onto the heap.
func splitChatMessageBytes(raw []byte) (sysBytes, msgBytes int64) {
	var itemBacking [8]wire.TopLevelField
	ok := scanJSONArrayElements(raw, func(elem []byte) {
		trimmed := bytes.TrimSpace(elem)
		n := int64(len(trimmed))
		if n == 0 {
			return
		}
		if isChatSystemRole(trimmed, itemBacking[:]) {
			sysBytes += n
		} else {
			msgBytes += n
		}
	})
	if !ok {
		return 0, int64(len(raw))
	}
	return sysBytes, msgBytes
}

// scanJSONArrayElements invokes fn with each zero-copy element slice of a JSON array.
func scanJSONArrayElements(raw []byte, fn func(elem []byte)) bool {
	s := bytes.TrimSpace(raw)
	if len(s) < 2 || s[0] != '[' || s[len(s)-1] != ']' {
		return false
	}
	i := 1
	n := len(s) - 1
	for i < n && isJSONWS(s[i]) {
		i++
	}
	if i == n {
		return true
	}
	for i < n {
		start := i
		depth := 0
		inStr := false
		escaped := false
		for i < n {
			c := s[i]
			if inStr {
				if escaped {
					escaped = false
				} else if c == '\\' {
					escaped = true
				} else if c == '"' {
					inStr = false
				}
				i++
				continue
			}
			switch c {
			case '"':
				inStr = true
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth < 0 {
					return false
				}
			case ',':
				if depth == 0 {
					goto elemEnd
				}
			}
			i++
		}
	elemEnd:
		if inStr || depth != 0 {
			return false
		}
		if len(bytes.TrimSpace(s[start:i])) == 0 {
			return false
		}
		fn(s[start:i])
		if i < n && s[i] == ',' {
			i++
			for i < n && isJSONWS(s[i]) {
				i++
			}
			if i == n {
				return false // trailing comma
			}
		}
	}
	return true
}

func isJSONWS(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func isChatSystemRole(item []byte, backing []wire.TopLevelField) bool {
	n, overflow, ok := wire.ScanTopLevelFields(item, backing)
	if !ok {
		return false
	}
	var fields []wire.TopLevelField
	src := item
	if !overflow {
		fields = backing[:n]
	} else {
		obj, ok := wire.ParseTopLevelObject(item)
		if !ok {
			return false
		}
		src, fields = obj.Src, obj.Fields
	}
	for i := range fields {
		if !fields[i].KeyEqualFold(src, "role") {
			continue
		}
		val := bytes.TrimSpace(fields[i].ValRaw(src))
		if len(val) < 2 || val[0] != '"' || val[len(val)-1] != '"' {
			return false
		}
		inner := val[1 : len(val)-1]
		if bytes.IndexByte(inner, '\\') < 0 {
			trimmed := bytes.TrimSpace(inner)
			return bytes.EqualFold(trimmed, []byte("system")) || bytes.EqualFold(trimmed, []byte("developer"))
		}
		if len(val) <= 64 {
			var role string
			if json.Unmarshal(val, &role) == nil {
				r := strings.ToLower(strings.TrimSpace(role))
				return r == "system" || r == "developer"
			}
		}
	}
	return false
}
