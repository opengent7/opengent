// 来源：yetone/magpie internal/gateway/gateway.go 的 withFields（同协议直通按路由改写 model，rewriteModel）
// @588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。

package native

import (
	"bytes"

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
	if model == "" && !needStreamOpts {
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
	if !needModel && !setOpts {
		return body
	}
	return spliceCompatBody(body, fields, needModel, model, setOpts, rawOpts)
}

func spliceCompatBody(body []byte, fields []wire.TopLevelField, needModel bool, model string, setOpts bool, rawOpts []byte) []byte {
	var ops [2]wire.SpliceOp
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
	obj := wire.TopLevelObject{Src: body, Fields: fields}
	return obj.Splice(ops[:nOps]...)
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
