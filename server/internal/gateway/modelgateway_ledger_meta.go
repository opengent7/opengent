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

func LLMSessionHMACSecretLabel() string { return llmSessionHMACHKDFLabel }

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
	var counts [3]int64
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
				counts[0] += rawLen
			case f.KeyEqualFold(src, "tools"):
				counts[1] += rawLen
			case f.KeyEqualFold(src, "messages"):
				counts[2] += rawLen
			}
		case wire.Chat:
			switch {
			case f.KeyEqualFold(src, "tools") || f.KeyEqualFold(src, "functions"):
				counts[1] += rawLen
			case f.KeyEqualFold(src, "messages"):
				sPart, mPart := splitChatMessageBytes(raw)
				counts[0] += sPart
				counts[2] += mPart
			}
		case wire.Responses:
			switch {
			case f.KeyEqualFold(src, "instructions"):
				counts[0] += rawLen
			case f.KeyEqualFold(src, "tools"):
				counts[1] += rawLen
			case f.KeyEqualFold(src, "input"):
				counts[2] += rawLen
			}
		case wire.Gemini:
			switch {
			case f.KeyEqualFold(src, "systeminstruction") || f.KeyEqualFold(src, "system_instruction"):
				counts[0] += rawLen
			case f.KeyEqualFold(src, "tools"):
				counts[1] += rawLen
			case f.KeyEqualFold(src, "contents"):
				counts[2] += rawLen
			}
		}
	}
	return &counts[0], &counts[1], &counts[2]
}

func splitChatMessageBytes(raw []byte) (sysBytes, msgBytes int64) {
	ok := wire.VisitArraySpans(raw, func(start, end int) bool {
		elem := raw[start:end]
		n := int64(len(elem))
		if n == 0 {
			return true
		}
		if isChatSystemRole(elem) {
			sysBytes += n
		} else {
			msgBytes += n
		}
		return true
	})
	if !ok {
		return 0, int64(len(raw))
	}
	return sysBytes, msgBytes
}

func isChatSystemRole(item []byte) bool {
	if len(item) < 2 || item[0] != '{' {
		return false
	}
	isSys := false
	wire.VisitObjectFields(item, func(f wire.TopLevelField) bool {
		if !f.KeyEqualFold(item, "role") {
			return true
		}
		val := bytes.TrimSpace(f.ValRaw(item))
		if len(val) < 2 || val[0] != '"' || val[len(val)-1] != '"' {
			return false
		}
		inner := val[1 : len(val)-1]
		if bytes.IndexByte(inner, '\\') < 0 {
			trimmed := bytes.TrimSpace(inner)
			isSys = bytes.EqualFold(trimmed, []byte("system")) || bytes.EqualFold(trimmed, []byte("developer"))
			return false
		}
		if len(val) <= 64 {
			var role string
			if json.Unmarshal(val, &role) == nil {
				r := strings.ToLower(strings.TrimSpace(role))
				isSys = r == "system" || r == "developer"
			}
		}
		return false
	})
	return isSys
}
