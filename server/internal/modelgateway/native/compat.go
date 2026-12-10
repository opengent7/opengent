// 来源：yetone/magpie internal/gateway/gateway.go 的 withFields（同协议直通按路由改写 model，rewriteModel）
// @588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。

package native

import (
	"bytes"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func scanTopObject(body []byte, backing []wire.TopLevelField) (wire.TopLevelObject, bool) {
	n, overflow, ok := wire.ScanTopLevelFields(body, backing)
	if !ok {
		return wire.TopLevelObject{}, false
	}
	if !overflow {
		return wire.TopLevelObject{Src: body, Fields: backing[:n]}, true
	}
	return wire.ParseTopLevelObject(body)
}

func compatBody(proto wire.Protocol, body []byte, model string, stream bool) []byte {
	// Gemini carries model & stream in the URL path; never inject "model" into Gemini JSON bodies.
	if proto == wire.Gemini {
		return body
	}
	needStreamOpts := proto == wire.Chat && stream
	if model == "" && !needStreamOpts {
		return body
	}
	var fieldBuf [16]wire.TopLevelField
	obj, ok := scanTopObject(body, fieldBuf[:])
	if !ok {
		return body
	}
	var ops [2]wire.SpliceOp
	nOps := 0
	if model != "" {
		var modelBuf [128]byte
		ops[nOps] = wire.SpliceOp{
			Kind:     wire.SpliceSetExact,
			Key:      "model",
			RawValue: wire.AppendJSONString(modelBuf[:0], model),
		}
		nOps++
	}
	if needStreamOpts {
		if rawOpts, set := ensureChatStreamOptions(obj); set {
			ops[nOps] = wire.SpliceOp{
				Kind:     wire.SpliceSetExact,
				Key:      "stream_options",
				RawValue: rawOpts,
			}
			nOps++
		}
	}
	if nOps == 0 {
		return body
	}
	return obj.Splice(ops[:nOps]...)
}

var defaultStreamOptionsRaw = []byte(`{"include_usage":true}`)

func ensureChatStreamOptions(obj wire.TopLevelObject) ([]byte, bool) {
	var exactVal, aliasVal []byte
	for i := range obj.Fields {
		f := &obj.Fields[i]
		if !f.KeyEqualFold(obj.Src, "stream_options") {
			continue
		}
		if f.KeyEquals(obj.Src, "stream_options") {
			exactVal = f.ValRaw(obj.Src)
		} else {
			aliasVal = f.ValRaw(obj.Src)
		}
	}
	val := exactVal
	if val == nil {
		val = aliasVal
	}
	if val == nil || bytes.Equal(val, []byte("null")) {
		return defaultStreamOptionsRaw, true
	}
	if val[0] != '{' {
		// Non-object stream_options: match legacy json.Unmarshal error behavior by leaving untouched.
		return nil, false
	}
	var subBuf [8]wire.TopLevelField
	subObj, ok := scanTopObject(val, subBuf[:])
	if !ok {
		return nil, false
	}
	var incExact, incAlias []byte
	for i := range subObj.Fields {
		f := &subObj.Fields[i]
		if !f.KeyEqualFold(subObj.Src, "include_usage") {
			continue
		}
		if f.KeyEquals(subObj.Src, "include_usage") {
			incExact = f.ValRaw(subObj.Src)
		} else {
			incAlias = f.ValRaw(subObj.Src)
		}
	}
	incVal := incExact
	if incVal == nil {
		incVal = incAlias
	}
	if bytes.Equal(incVal, []byte("true")) {
		return nil, false
	}
	return subObj.Splice(wire.SpliceOp{
		Kind:     wire.SpliceSetExact,
		Key:      "include_usage",
		RawValue: []byte("true"),
	}), true
}
