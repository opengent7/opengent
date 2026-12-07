// 来源：yetone/magpie internal/gateway/gateway.go 的 withFields（同协议直通按路由改写 model，rewriteModel）
// @588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。

package native

import (
	"bytes"
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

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
	enc.SetEscapeHTML(false)
	if enc.Encode(m) != nil {
		return body
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}
