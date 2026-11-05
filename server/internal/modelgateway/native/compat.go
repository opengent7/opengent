// 来源：yetone/magpie internal/gateway/gateway.go 的 withFields（同协议直通按路由改写 model，rewriteModel）
// @f0b99745ed059c3e7da5e21afcbd3d17b17aed46（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。
// OpenGent 改动（D-078，只在内存中）：只迁 §6.3.2 对照表列出的同协议改写——按路由改写 `model`；新写 Chat 流式请求补
// `stream_options.include_usage`（否则上游不报告用量，计量不完整）。其余按供应商的正文改写（thinking、metadata、
// 计费行、工具 schema 等）与按错误正文学习后重发不迁入。

package native

import (
	"bytes"
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// compatBody is the client's body as the upstream is sent it on the same protocol: the route's model in place
// of the client's, and a Chat stream asked to report its usage. A body it can't read goes as it came (the
// upstream answers it as it would without the gateway).
func compatBody(proto wire.Protocol, body []byte, model string, stream bool) []byte {
	fields := map[string]any{}
	if model != "" {
		fields["model"] = model
	}
	if proto == wire.Chat && stream {
		var v struct {
			StreamOptions map[string]any `json:"stream_options"`
		}
		if json.Unmarshal(body, &v) == nil {
			opts := v.StreamOptions
			if opts == nil {
				opts = map[string]any{}
			}
			if on, _ := opts["include_usage"].(bool); !on {
				opts["include_usage"] = true
				fields["stream_options"] = opts
			}
		}
	}
	if len(fields) == 0 {
		return body
	}
	return withFields(body, fields)
}

// withFields sets top-level fields, keeping every other field as it was.
func withFields(body []byte, fields map[string]any) []byte {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return body
	}
	for k, v := range fields {
		m[k] = v
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // <, > and & as the agent wrote them
	if enc.Encode(m) != nil {
		return body
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}
