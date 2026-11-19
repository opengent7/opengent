package translate

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// fuzzProtocol 把一个字节映射到已开放的协议。
func fuzzProtocol(b uint8) wire.Protocol {
	all := wire.Protocols()
	return all[int(b)%len(all)]
}

// FuzzParseRequest：请求体由实例内的 Agent 发来，网关不能信任它的结构。解析失败只能是不带任何正文的固定错误；解析成功的
// 请求按另外两种协议编码后必须是合法 JSON、带上路由选定的模型，并且能被该协议自己的解析器读回（上游收到的是一个请求，
// 而不是编码失败时的空对象）。
func FuzzParseRequest(f *testing.F) {
	for i, p := range wire.Protocols() {
		f.Add(uint8(i), []byte(clientRequests[p])) //nolint:gosec // 三个协议的下标
	}
	for i := range wire.Protocols() {
		for _, body := range []string{
			``, `null`, `[]`, `{}`, `{"model":1}`, `{"messages":[null]}`, `{"messages":[{"role":"user","content":[null]}]}`,
			`{"input":"hi"}`, `{"input":[{"type":"function_call_output","call_id":"x","output":[{"type":"input_image"}]}]}`,
			`{"messages":[{"role":"assistant","tool_calls":[{"function":{"arguments":"not json"}}]}]}`,
			`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"x","content":[{"type":"image","source":{}}]}]}]}`,
			`{"tools":[{"type":"custom","name":"apply_patch"},{"type":"namespace","name":"mcp","tools":[{"name":"a"}]}],"tool_choice":{"type":"function","name":"a"}}`,
			`{"tools":[{"name":"t","input_schema":"x"}],"tool_choice":{"type":"tool","name":"t"},"thinking":{"type":"enabled","budget_tokens":-1}}`,
			`{"text":{"format":{"type":"json_schema","schema":1}},"reasoning":{"effort":"xhigh"}}`,
			`{"response_format":{"type":"json_schema","json_schema":{"schema":[]}},"stop":"x","max_completion_tokens":1e99}`,
		} {
			f.Add(uint8(i), []byte(body)) //nolint:gosec // 三个协议的下标
		}
	}
	f.Fuzz(func(t *testing.T, proto uint8, body []byte) {
		client := fuzzProtocol(proto)
		r, err := ParseRequest(client, body)
		if err != nil {
			if err != ErrInvalidRequest { //nolint:errorlint // 必须是固定的哨兵错误本身：包装过的错误可能带有正文片段
				t.Fatalf("%s: parse error %v is not ErrInvalidRequest itself", client, err)
			}
			return
		}
		for _, up := range wire.Protocols() {
			if !Supported(client, up) {
				continue
			}
			built, err := BuildRequest(up, r, "upstream-model", "api.example.com")
			if err != nil {
				t.Fatalf("%s->%s: build: %v", client, up, err)
			}
			var head struct {
				Model string `json:"model"`
			}
			if json.Unmarshal(built, &head) != nil || head.Model != "upstream-model" {
				t.Fatalf("%s->%s: built request is not a JSON request for the routed model: %s\nfrom %s", client, up, built, body)
			}
			if _, err := ParseRequest(up, built); err != nil {
				t.Fatalf("%s->%s: built request does not read back: %v\n%s\nfrom %s", client, up, err, built, body)
			}
		}
	})
}

// FuzzTranslateReply：上游的流式回复来自租户配置的任意供应商（含自建的兼容服务），同样不可信。无论内容如何：返回的
// 错误只能是文档列出的固定错误；流式与非流式两条路径对同一份回复的结论（是否结束、是否失败、是否有内容）一致；
// 写给客户端的每个事件都是合法 JSON（或 Chat 的 [DONE]），非流式回复是合法 JSON。
func FuzzTranslateReply(f *testing.F) {
	for i, client := range wire.Protocols() {
		for j, up := range wire.Protocols() {
			if !Supported(client, up) {
				continue
			}
			reply := upstreamReplies[up]
			f.Add(uint8(i), uint8(j), []byte(reply))                //nolint:gosec // 三个协议的下标
			f.Add(uint8(i), uint8(j), []byte(reply[:len(reply)/2])) //nolint:gosec // 三个协议的下标
		}
	}
	for _, reply := range []string{
		"", "data: [DONE]\n\n", "data: null\n\n", "data: {}\n\n", "data: {\"choices\":[null]}\n\n", "event: error\ndata: {\"type\":\"error\"}\n\n",
		"data: {\"type\":\"content_block_delta\",\"index\":-1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"}\"}}\n\n",
		"data: {\"type\":\"content_block_start\",\"index\":9,\"content_block\":{\"type\":\"tool_use\",\"input\":{\"a\":1}}}\n\ndata: {\"type\":\"message_stop\"}\n\n",
		"data: {\"type\":\"response.output_item.done\",\"output_index\":3,\"item\":{\"type\":\"function_call\",\"arguments\":\"{\"}}\n\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n",
		"data: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"x\",\"delta\":\"{\"}\n\ndata: {\"type\":\"response.incomplete\"}\n\n",
		"data: {\"choices\":[{\"index\":1,\"delta\":{\"tool_calls\":[{\"index\":-5,\"function\":{\"arguments\":\"x\"}}]},\"finish_reason\":\"length\"}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"content\":[{\"type\":\"text\",\"text\":\"a\"}]}}],\"usage\":{\"prompt_tokens\":-1}}\ndata: x\n\n",
	} {
		for i := range wire.Protocols() {
			f.Add(uint8(i), uint8(i+1), []byte(reply)) //nolint:gosec // 三个协议的下标
		}
	}
	requests := map[wire.Protocol]*Request{}
	for _, p := range wire.Protocols() {
		r, err := ParseRequest(p, []byte(clientRequests[p]))
		if err != nil {
			f.Fatal(err)
		}
		requests[p] = r
	}
	documented := func(err error) bool {
		return err == nil || errors.Is(err, ErrUpstreamFailed) || errors.Is(err, ErrEndedShort) || errors.Is(err, wire.ErrSSEEventTooLarge)
	}
	f.Fuzz(func(t *testing.T, c, u uint8, reply []byte) {
		client, up := fuzzProtocol(c), fuzzProtocol(u)
		if !Supported(client, up) {
			return
		}
		rec := httptest.NewRecorder()
		streamed, err := Stream(client, up, requests[client], bytes.NewReader(reply), rec, Options{})
		if !documented(err) {
			t.Fatalf("%s<-%s: stream error %v", client, up, err)
		}
		if (err == nil) != (streamed.Ended && !streamed.Failed) {
			t.Fatalf("%s<-%s: stream outcome %+v with error %v", client, up, streamed, err)
		}
		sent := rec.Body.String()
		if err := wire.ReadSSE(strings.NewReader(sent), func(_, data string) error {
			if !json.Valid([]byte(data)) && (client != wire.Chat || data != "[DONE]") {
				t.Fatalf("%s<-%s: the client was sent an event that is not JSON: %q", client, up, data)
			}
			return nil
		}); err != nil {
			t.Fatalf("%s<-%s: what the client was sent is not an event stream: %v", client, up, err)
		}

		body, collected, err := Collect(client, up, requests[client], bytes.NewReader(reply), Options{})
		if !documented(err) {
			t.Fatalf("%s<-%s: collect error %v", client, up, err)
		}
		if collected != streamed {
			t.Fatalf("%s<-%s: collect outcome %+v, stream outcome %+v", client, up, collected, streamed)
		}
		if (err == nil) != (collected.Ended && (!collected.Failed || collected.Said)) {
			t.Fatalf("%s<-%s: collect outcome %+v with error %v", client, up, collected, err)
		}
		if err == nil && !json.Valid(body) {
			t.Fatalf("%s<-%s: collected reply is not JSON: %s", client, up, body)
		}
		if err != nil && body != nil {
			t.Fatalf("%s<-%s: a failed reply rendered %s", client, up, body)
		}
	})
}
