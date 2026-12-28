// 来源：yetone/magpie internal/gateway/gateway.go 的 withFields（同协议直通按路由改写 model，rewriteModel）
// @588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。

package native

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func isSimpleJSONStringModel(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c < 0x20 || c >= 0x80 || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func rawModelMatches(raw []byte, model string) bool {
	if isSimpleJSONStringModel(model) {
		return len(raw) == len(model)+2 && raw[0] == '"' && raw[len(raw)-1] == '"' && string(raw[1:len(raw)-1]) == model
	}
	var modelBuf [128]byte
	return bytes.Equal(raw, wire.AppendJSONString(modelBuf[:0], model))
}

func compatBody(proto wire.Protocol, body []byte, model string, stream bool) []byte {
	// external: Gemini carries model and stream in the URL path; injecting "model" into JSON bodies fails upstream validation.
	if proto == wire.Gemini {
		return body
	}
	needStreamOpts := proto == wire.Chat && stream
	needThinkingBudget := proto == wire.Anthropic && bytes.Contains(body, []byte(`"thinking"`))
	if model == "" && !needStreamOpts && !needThinkingBudget {
		return body
	}
	var fieldBuf [16]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(body, fieldBuf[:])
	if !ok {
		return body
	}
	var fields []wire.TopLevelField
	if !overflow {
		fields = fieldBuf[:n]
	} else {
		obj, ok := wire.ParseTopLevelObject(body)
		if !ok {
			return body
		}
		fields = obj.Fields
	}

	needModel := false
	if model != "" {
		exactCount := 0
		exactMatches := false
		for i := range fields {
			if fields[i].KeyEquals(body, "model") {
				exactCount++
				if exactCount == 1 {
					exactMatches = rawModelMatches(fields[i].ValRaw(body), model)
				} else {
					exactMatches = false
				}
			}
		}
		needModel = exactCount != 1 || !exactMatches
	}

	var rawOpts []byte
	setOpts := false
	if needStreamOpts {
		rawOpts, setOpts = ensureChatStreamOptions(body, fields)
	}
	var rawThinking []byte
	setThinking := false
	if needThinkingBudget {
		rawThinking, setThinking = ensureAnthropicThinkingBudget(body, fields)
	}
	if !needModel && !setOpts && !setThinking {
		return body
	}
	return spliceCompatBody(body, fields, needModel, model, setOpts, rawOpts, setThinking, rawThinking)
}

func spliceCompatBody(body []byte, fields []wire.TopLevelField, needModel bool, model string, setOpts bool, rawOpts []byte, setThinking bool, rawThinking []byte) []byte {
	var ops [3]wire.SpliceOp
	nOps := 0
	var modelBuf [128]byte
	if needModel {
		ops[nOps] = wire.SpliceOp{
			Kind:     wire.SpliceSetExact,
			Key:      "model",
			RawValue: wire.AppendJSONString(modelBuf[:0], model),
		}
		nOps++
	}
	if setOpts {
		ops[nOps] = wire.SpliceOp{
			Kind:     wire.SpliceSetExact,
			Key:      "stream_options",
			RawValue: rawOpts,
		}
		nOps++
	}
	if setThinking {
		ops[nOps] = wire.SpliceOp{
			Kind:     wire.SpliceSetExact,
			Key:      "thinking",
			RawValue: rawThinking,
		}
		nOps++
	}
	obj := wire.TopLevelObject{Src: body, Fields: fields}
	return obj.Splice(ops[:nOps]...)
}

func ensureAnthropicThinkingBudget(src []byte, fields []wire.TopLevelField) ([]byte, bool) {
	var rawThinking, rawOutputConfig, rawMaxTokens []byte
	for i := range fields {
		f := &fields[i]
		switch {
		case f.KeyEquals(src, "thinking"):
			rawThinking = f.ValRaw(src)
		case f.KeyEquals(src, "output_config"):
			rawOutputConfig = f.ValRaw(src)
		case f.KeyEquals(src, "max_tokens"):
			rawMaxTokens = f.ValRaw(src)
		}
	}
	if len(rawThinking) < 2 || rawThinking[0] != '{' {
		return nil, false
	}
	var thBuf [8]wire.TopLevelField
	tn, tOver, ok := wire.ScanTopLevelFields(rawThinking, thBuf[:])
	if !ok {
		return nil, false
	}
	var thFields []wire.TopLevelField
	if !tOver {
		thFields = thBuf[:tn]
	} else {
		obj, ok := wire.ParseTopLevelObject(rawThinking)
		if !ok {
			return nil, false
		}
		thFields = obj.Fields
	}
	var rawType, rawBudget []byte
	for i := range thFields {
		f := &thFields[i]
		switch {
		case f.KeyEquals(rawThinking, "type"):
			rawType = f.ValRaw(rawThinking)
		case f.KeyEquals(rawThinking, "budget_tokens"):
			rawBudget = f.ValRaw(rawThinking)
		}
	}
	if !wire.JSONStringEquals(rawType, "enabled") {
		return nil, false
	}
	if bt, ok := parsePositiveJSONNumber(rawBudget); ok && bt > 0 {
		return nil, false
	}

	effort := ""
	if len(rawOutputConfig) >= 2 && rawOutputConfig[0] == '{' {
		effort = parseEffortFromOutputConfig(rawOutputConfig)
	}
	budget := 10000
	switch effort {
	case "low", "minimal":
		budget = 4096
	case "medium":
		budget = 10000
	case "high":
		budget = 24000
	case "xhigh", "max":
		budget = 32000
	}
	if len(rawMaxTokens) > 0 {
		if maxTokens, ok := parseJSONInt(rawMaxTokens); ok && maxTokens > 0 && budget >= maxTokens {
			if maxTokens > 2048 {
				budget = maxTokens - 1024
			} else if maxTokens > 1024 {
				budget = maxTokens - 1
			} else {
				return nil, false
			}
		}
	}
	var numBuf [24]byte
	rawVal := strconv.AppendInt(numBuf[:0], int64(budget), 10)
	thObj := wire.TopLevelObject{Src: rawThinking, Fields: thFields}
	return thObj.Splice(wire.SpliceOp{
		Kind:     wire.SpliceSetExact,
		Key:      "budget_tokens",
		RawValue: rawVal,
	}), true
}

func parseEffortFromOutputConfig(rawOutputConfig []byte) string {
	var ocBuf [8]wire.TopLevelField
	on, oOver, ok := wire.ScanTopLevelFields(rawOutputConfig, ocBuf[:])
	if !ok {
		return parseEffortFromOutputConfigSlow(rawOutputConfig)
	}
	var ocFields []wire.TopLevelField
	if !oOver {
		ocFields = ocBuf[:on]
	} else if obj, ok := wire.ParseTopLevelObject(rawOutputConfig); ok {
		ocFields = obj.Fields
	} else {
		return parseEffortFromOutputConfigSlow(rawOutputConfig)
	}
	var rawEffort []byte
	effortCount := 0
	for i := range ocFields {
		f := &ocFields[i]
		if !f.KeyEqualFold(rawOutputConfig, "effort") {
			continue
		}
		if f.HasEscape || f.HasNonASCII || !f.KeyEquals(rawOutputConfig, "effort") {
			return parseEffortFromOutputConfigSlow(rawOutputConfig)
		}
		effortCount++
		if effortCount > 1 {
			return parseEffortFromOutputConfigSlow(rawOutputConfig)
		}
		rawEffort = f.ValRaw(rawOutputConfig)
	}
	if effortCount == 0 {
		return ""
	}
	if len(rawEffort) < 2 || rawEffort[0] != '"' || rawEffort[len(rawEffort)-1] != '"' {
		return parseEffortFromOutputConfigSlow(rawOutputConfig)
	}
	inner := rawEffort[1 : len(rawEffort)-1]
	if bytes.IndexByte(inner, '\\') >= 0 {
		return parseEffortFromOutputConfigSlow(rawOutputConfig)
	}
	return strings.ToLower(strings.TrimSpace(string(inner)))
}

func parseEffortFromOutputConfigSlow(rawOutputConfig []byte) string {
	var oc struct {
		Effort string `json:"effort"`
	}
	if json.Unmarshal(rawOutputConfig, &oc) == nil {
		return strings.ToLower(strings.TrimSpace(oc.Effort))
	}
	return ""
}

func parsePositiveJSONNumber(raw []byte) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	c := raw[0]
	if c < '0' || c > '9' {
		if c != '-' {
			return 0, false
		}
	}
	if v, ok := parseJSONInt(raw); ok {
		return float64(v), true
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func parseJSONInt(raw []byte) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	neg := false
	i := 0
	if raw[0] == '-' {
		neg = true
		i = 1
		if i >= len(raw) {
			return 0, false
		}
	}
	n := 0
	for ; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		if n > (1<<30)/10 {
			v, err := strconv.Atoi(string(raw))
			return v, err == nil
		}
		n = n*10 + int(c-'0')
	}
	if neg {
		return -n, true
	}
	return n, true
}

var defaultStreamOptionsRaw = []byte(`{"include_usage":true}`)

func ensureChatStreamOptions(src []byte, fields []wire.TopLevelField) ([]byte, bool) {
	var exactVal, aliasVal []byte
	for i := range fields {
		f := &fields[i]
		if !f.KeyEqualFold(src, "stream_options") {
			continue
		}
		if f.KeyEquals(src, "stream_options") {
			exactVal = f.ValRaw(src)
		} else {
			aliasVal = f.ValRaw(src)
		}
	}
	val := exactVal
	if val == nil {
		val = aliasVal
	}
	if val == nil || bytes.Equal(val, []byte("null")) {
		return defaultStreamOptionsRaw, true
	}
	if len(val) == 0 || val[0] != '{' {
		return nil, false
	}
	var subBuf [8]wire.TopLevelField
	sn, sOver, ok := wire.ScanTopLevelFields(val, subBuf[:])
	if !ok {
		return nil, false
	}
	var subFields []wire.TopLevelField
	if !sOver {
		subFields = subBuf[:sn]
	} else {
		subObj, ok := wire.ParseTopLevelObject(val)
		if !ok {
			return nil, false
		}
		subFields = subObj.Fields
	}
	var incExact, incAlias []byte
	for i := range subFields {
		f := &subFields[i]
		if !f.KeyEqualFold(val, "include_usage") {
			continue
		}
		if f.KeyEquals(val, "include_usage") {
			incExact = f.ValRaw(val)
		} else {
			incAlias = f.ValRaw(val)
		}
	}
	incVal := incExact
	if incVal == nil {
		incVal = incAlias
	}
	if bytes.Equal(incVal, []byte("true")) {
		return nil, false
	}
	return spliceIncludeUsage(val, subFields), true
}

func spliceIncludeUsage(val []byte, subFields []wire.TopLevelField) []byte {
	subObj := wire.TopLevelObject{Src: val, Fields: subFields}
	return subObj.Splice(wire.SpliceOp{
		Kind:     wire.SpliceSetExact,
		Key:      "include_usage",
		RawValue: []byte("true"),
	})
}
