// Package meter 是模型网关中唯一读取正文元数据的地方（D-076）：在内存中读取固定白名单——请求的 `model`、`stream`
// （Responses 请求另有 `previous_response_id`、`store` 与 `conversation` 是否存在，D-085）；
// 响应（含流式事件）的 `id`、`model`、`usage` 中的各 Token 计数、`stop_reason` / `finish_reason`——只用于路由与用量
// 统计。其余请求与响应内容不进入任何返回值、日志或错误；白名单的增减需要追加决策。
//
// 来源：yetone/magpie@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。本文件的 Usage / add / promptCount 取自
// internal/gateway/ir.go，aUsage / aCacheCreation 取自 anthropic.go，cUsage 取自 chat.go，rUsage 取自 responses.go，
// upstreamStop 取自 upstream.go。OpenGent 改动：Usage 删掉 Upstream（OpenRouter 的 provider 字段）、RequestID
// （Host 从响应头取）与 ErrType（上游 error.type）；upstreamStop 不再读取 Responses 的 status / incomplete_details；
// 合入 df26923a1（promptCount 避免多 chunk 重复计缓存）、cbc9dd7f0（num_cached_tokens）与 ab60a229c（顶层 reasoning_tokens）。
package meter

import (
	"bytes"
	"encoding/json"
)

// Usage 是一次回复报告的用量，只有 D-076 白名单内的值。
type Usage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
	// CacheWrite1h is how many of the CacheWrite tokens were written to
	// be kept for an hour, which Anthropic bills at 2× input where a
	// 5-minute write is 1.25×, when its usage says so (cache_creation's
	// ephemeral_1h_input_tokens)
	CacheWrite1h int `json:"cache_write_1h,omitempty"`
	Reasoning    int `json:"reasoning"`
	// WebSearchRequests is the count of upstream provider-native server-side web search
	// requests (usage.server_tool_use.web_search_requests, D-076 / D-122).
	WebSearchRequests int `json:"web_search_requests,omitempty"`
	// Served: the model the vendor's reply says answered, when it named
	// one — which may not be the one it was asked for
	Served string `json:"served,omitempty"`
	// ResponseID is the response's own id (message / chat completion / response id).
	ResponseID string `json:"response_id,omitempty"`
	// Stop is why the upstream said its reply ended, in its own words
	// (stop_reason, finish_reason): "" when it said none, as a stream that
	// just stops does (upstreamStop)
	Stop string `json:"stop,omitempty"`
}

func (u *Usage) add(v Usage) {
	if v.Input > 0 {
		u.Input = v.Input
	}
	if v.Output > 0 {
		u.Output = v.Output
	}
	if v.CacheRead > 0 {
		u.CacheRead = v.CacheRead
	}
	if v.CacheWrite > 0 {
		u.CacheWrite = v.CacheWrite
	}
	if v.CacheWrite1h > 0 {
		u.CacheWrite1h = v.CacheWrite1h
	}
	if v.Reasoning > 0 {
		u.Reasoning = v.Reasoning
	}
	if v.WebSearchRequests > 0 {
		u.WebSearchRequests = max(u.WebSearchRequests, v.WebSearchRequests)
	}
	if v.Served != "" {
		u.Served = v.Served
	}
	if v.ResponseID != "" {
		u.ResponseID = v.ResponseID
	}
	if v.Stop != "" {
		u.Stop = v.Stop
	}
}

// Accumulate sums token and web-search counts from another upstream call (e.g. a bounded
// stream-interruption continuation round, D-122) into u while preserving latest metadata.
func (u *Usage) Accumulate(v Usage) {
	u.Input += v.Input
	u.Output += v.Output
	u.CacheRead += v.CacheRead
	u.CacheWrite += v.CacheWrite
	u.CacheWrite1h += v.CacheWrite1h
	u.Reasoning += v.Reasoning
	u.WebSearchRequests += v.WebSearchRequests
	if v.Served != "" {
		u.Served = v.Served
	}
	if v.ResponseID != "" {
		u.ResponseID = v.ResponseID
	}
	if v.Stop != "" {
		u.Stop = v.Stop
	}
}

// aUsage is Anthropic Messages' usage block.
type aUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	// CacheCreation splits the cache writes by how long they are kept,
	// which Anthropic bills apart: 1.25× input for 5 minutes, 2× for an
	// hour
	CacheCreation *aCacheCreation `json:"cache_creation,omitempty"`
	ServerToolUse *serverToolUse  `json:"server_tool_use,omitempty"`
}

type serverToolUse struct {
	WebSearchRequests int `json:"web_search_requests"`
}

type aCacheCreation struct {
	Ephemeral5m int `json:"ephemeral_5m_input_tokens"`
	Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
}

func (u aUsage) usage() Usage {
	out := Usage{Input: u.InputTokens, Output: u.OutputTokens, CacheRead: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens}
	if c := u.CacheCreation; c != nil {
		out.CacheWrite = max(out.CacheWrite, c.Ephemeral5m+c.Ephemeral1h)
		out.CacheWrite1h = c.Ephemeral1h
	}
	if u.ServerToolUse != nil && u.ServerToolUse.WebSearchRequests > 0 {
		out.WebSearchRequests = u.ServerToolUse.WebSearchRequests
	}
	return out
}

// cUsage is OpenAI Chat Completions' usage block, with the cache counts
// other vendors and relays give under their own names.
type cUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"` // OpenRouter's
	} `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details,omitempty"`
	// what others say was read from their cache, when prompt_tokens_details
	// doesn't: DeepSeek's hits, Moonshot's cached_tokens, Mistral's
	// num_cached_tokens, and Anthropic's own names from relays in front of Claude
	PromptCacheHitTokens     int `json:"prompt_cache_hit_tokens"`
	CachedTokens             int `json:"cached_tokens"`
	NumCachedTokens          int `json:"num_cached_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	// top-level reasoning_tokens sent by some relays/providers (ab60a229c)
	ReasoningTokens int            `json:"reasoning_tokens"`
	ServerToolUse   *serverToolUse `json:"server_tool_use,omitempty"`
}

// promptCount is a stream's prompt as one count, for a wire whose prompt
// count takes in what was read from the cache and written to it (Chat's
// prompt_tokens), when its chunks count it more than once (df26923a1).
type promptCount struct{ prompt, read, write int }

func (p *promptCount) fit(u Usage, prompt int) Usage {
	if prompt > 0 {
		p.prompt = prompt
	}
	if u.CacheRead > 0 {
		p.read = u.CacheRead
	}
	if u.CacheWrite > 0 {
		p.write = u.CacheWrite
	}
	u.Input = max(p.prompt-p.read-p.write, 0)
	u.CacheRead, u.CacheWrite = p.read, p.write
	return u
}

func (u cUsage) usage() Usage {
	out, _ := u.counted()
	return out
}

func (u cUsage) counted() (Usage, bool) {
	out := Usage{Output: u.CompletionTokens}
	if d := u.PromptTokensDetails; d != nil {
		out.CacheRead, out.CacheWrite = d.CachedTokens, d.CacheWriteTokens
	}
	for _, n := range []int{u.PromptCacheHitTokens, u.CachedTokens, u.NumCachedTokens} {
		if out.CacheRead == 0 {
			out.CacheRead = n
		}
	}
	whole := true // prompt_tokens counts what was cached too, as OpenAI's does
	if out.CacheRead == 0 && out.CacheWrite == 0 {
		out.CacheRead, out.CacheWrite = u.CacheReadInputTokens, u.CacheCreationInputTokens
		// Anthropic's names, and less than they come to: counted as
		// Anthropic counts, only what was neither read nor written
		whole = u.PromptTokens >= out.CacheRead+out.CacheWrite
	}
	out.Input = u.PromptTokens
	if whole {
		out.Input = max(u.PromptTokens-out.CacheRead-out.CacheWrite, 0)
	}
	if u.CompletionTokensDetails != nil {
		out.Reasoning = u.CompletionTokensDetails.ReasoningTokens
	}
	if out.Reasoning == 0 && u.ReasoningTokens > 0 {
		out.Reasoning = u.ReasoningTokens
	}
	if u.ServerToolUse != nil && u.ServerToolUse.WebSearchRequests > 0 {
		out.WebSearchRequests = u.ServerToolUse.WebSearchRequests
	}
	return out, whole
}

func (u cUsage) streamed(p *promptCount) Usage {
	out, whole := u.counted()
	if !whole {
		return out
	}
	return p.fit(out, u.PromptTokens)
}

// rUsage is OpenAI Responses' usage block.
type rUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
		// what was written to the cache, which Codex reads too (#589)
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	ServerToolUse *serverToolUse `json:"server_tool_use,omitempty"`
}

// usage: input_tokens is the whole prompt, what was read from the cache and
// what was written to it among it.
func (u rUsage) usage() Usage {
	d := u.InputTokensDetails
	out := Usage{
		Input: max(u.InputTokens-d.CachedTokens-d.CacheWriteTokens, 0), Output: u.OutputTokens,
		CacheRead: d.CachedTokens, CacheWrite: d.CacheWriteTokens, Reasoning: u.OutputTokensDetails.ReasoningTokens,
	}
	if u.ServerToolUse != nil && u.ServerToolUse.WebSearchRequests > 0 {
		out.WebSearchRequests = u.ServerToolUse.WebSearchRequests
	}
	return out
}

// upstreamStop is why an upstream said its reply ended: Anthropic's
// stop_reason (top level or in message_delta's delta) or a Chat choice's
// finish_reason. OpenGent: Responses' status / incomplete_details are not
// in the D-076 allow-list and are not read.
func upstreamStop(b []byte) string {
	if !bytes.Contains(b, []byte(`stop_reason"`)) && !bytes.Contains(b, []byte(`finish_reason"`)) {
		return ""
	}
	var v struct {
		StopReason string `json:"stop_reason"`
		Delta      struct {
			StopReason string `json:"stop_reason"`
		} `json:"delta"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	switch {
	case v.Delta.StopReason != "":
		return v.Delta.StopReason
	case v.StopReason != "":
		return v.StopReason
	}
	for _, c := range v.Choices {
		if c.FinishReason != "" {
			return c.FinishReason
		}
	}
	return ""
}
