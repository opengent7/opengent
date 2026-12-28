// 来源：yetone/magpie@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。本文件的 Usage / add / promptCount 取自
// internal/gateway/ir.go，aUsage / aCacheCreation 取自 anthropic.go，cUsage 取自 chat.go，rUsage 取自 responses.go，
// upstreamStop 取自 upstream.go（移除 Upstream / RequestID / ErrType 与 Responses status 字段）。
package meter

import (
	"bytes"
	"encoding/json"
)

type Usage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
	// external: Subset of CacheWrite billed at Anthropic 1h tier (2x vs 1.25x for 5m); do not double-count.
	CacheWrite1h      int    `json:"cache_write_1h,omitempty"`
	Reasoning         int    `json:"reasoning"`
	WebSearchRequests int    `json:"web_search_requests,omitempty"`
	Served            string `json:"served,omitempty"`
	ResponseID        string `json:"response_id,omitempty"`
	Stop              string `json:"stop,omitempty"`
}

const (
	MaxTokenCount        = 1_000_000_000_000
	MaxWebSearchRequests = 1_000_000
)

func clampCount(n, limit int) int {
	if n < 0 {
		return 0
	}
	if n > limit {
		return limit
	}
	return n
}

func satAdd(a, b, limit int) int {
	a = clampCount(a, limit)
	b = clampCount(b, limit)
	if a > limit-b {
		return limit
	}
	return a + b
}

func satSub(a, b, limit int) int {
	a = clampCount(a, limit)
	b = clampCount(b, limit)
	if a <= b {
		return 0
	}
	return a - b
}

func (u Usage) Believed() Usage {
	u.Input = clampCount(u.Input, MaxTokenCount)
	u.Output = clampCount(u.Output, MaxTokenCount)
	u.CacheRead = clampCount(u.CacheRead, MaxTokenCount)
	u.CacheWrite = clampCount(u.CacheWrite, MaxTokenCount)
	u.CacheWrite1h = clampCount(u.CacheWrite1h, MaxTokenCount)
	if u.CacheWrite1h > u.CacheWrite {
		u.CacheWrite1h = u.CacheWrite
	}
	u.Reasoning = clampCount(u.Reasoning, MaxTokenCount)
	u.WebSearchRequests = clampCount(u.WebSearchRequests, MaxWebSearchRequests)
	return u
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

func (u *Usage) addAnthropicDelta(v Usage, replacesPrompt bool) {
	if replacesPrompt {
		prevWrite := u.CacheWrite
		prevWrite1h := u.CacheWrite1h
		u.Input = max(v.Input, 0)
		u.CacheRead = max(v.CacheRead, 0)
		u.CacheWrite = max(v.CacheWrite, 0)
		switch {
		case v.CacheWrite1h > 0:
			u.CacheWrite1h = v.CacheWrite1h
		case v.CacheWrite > 0 && v.CacheWrite == prevWrite:
			u.CacheWrite1h = prevWrite1h
		default:
			u.CacheWrite1h = 0
		}
		if v.Output > 0 {
			u.Output = v.Output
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
		return
	}
	u.add(v)
}

func (u *Usage) addStreamed(v Usage, hasInput bool) {
	u.add(v)
	if hasInput {
		u.Input = v.Input
	}
}

func (u *Usage) Accumulate(v Usage) {
	v = v.Believed()
	*u = u.Believed()
	u.Input = satAdd(u.Input, v.Input, MaxTokenCount)
	u.Output = satAdd(u.Output, v.Output, MaxTokenCount)
	u.CacheRead = satAdd(u.CacheRead, v.CacheRead, MaxTokenCount)
	u.CacheWrite = satAdd(u.CacheWrite, v.CacheWrite, MaxTokenCount)
	u.CacheWrite1h = satAdd(u.CacheWrite1h, v.CacheWrite1h, MaxTokenCount)
	if u.CacheWrite1h > u.CacheWrite {
		u.CacheWrite1h = u.CacheWrite
	}
	u.Reasoning = satAdd(u.Reasoning, v.Reasoning, MaxTokenCount)
	u.WebSearchRequests = satAdd(u.WebSearchRequests, v.WebSearchRequests, MaxWebSearchRequests)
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

type aUsage struct {
	InputTokens              *int            `json:"input_tokens,omitempty"`
	OutputTokens             int             `json:"output_tokens"`
	CacheReadInputTokens     int             `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int             `json:"cache_creation_input_tokens"`
	CacheCreation            *aCacheCreation `json:"cache_creation,omitempty"`
	ServerToolUse            *serverToolUse  `json:"server_tool_use,omitempty"`
}

func (u aUsage) countsPrompt() bool {
	if u.InputTokens == nil {
		return false
	}
	out := u.usage()
	return out.Input > 0 || out.CacheRead > 0 || out.CacheWrite > 0
}

type serverToolUse struct {
	WebSearchRequests int `json:"web_search_requests"`
}

type aCacheCreation struct {
	Ephemeral5m int `json:"ephemeral_5m_input_tokens"`
	Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
}

func (u aUsage) usage() Usage {
	in := 0
	if u.InputTokens != nil {
		in = clampCount(*u.InputTokens, MaxTokenCount)
	}
	out := Usage{
		Input:      in,
		Output:     clampCount(u.OutputTokens, MaxTokenCount),
		CacheRead:  clampCount(u.CacheReadInputTokens, MaxTokenCount),
		CacheWrite: clampCount(u.CacheCreationInputTokens, MaxTokenCount),
	}
	if c := u.CacheCreation; c != nil {
		e5 := clampCount(c.Ephemeral5m, MaxTokenCount)
		e1 := clampCount(c.Ephemeral1h, MaxTokenCount)
		out.CacheWrite = max(out.CacheWrite, satAdd(e5, e1, MaxTokenCount))
		out.CacheWrite1h = e1
	}
	if u.ServerToolUse != nil && u.ServerToolUse.WebSearchRequests > 0 {
		out.WebSearchRequests = clampCount(u.ServerToolUse.WebSearchRequests, MaxWebSearchRequests)
	}
	return out
}

type ChatUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details,omitempty"`
	// external: Vendor cache-read token aliases across DeepSeek, Moonshot, Mistral, and Claude relays.
	PromptCacheHitTokens     int            `json:"prompt_cache_hit_tokens"`
	CachedTokens             int            `json:"cached_tokens"`
	NumCachedTokens          int            `json:"num_cached_tokens"`
	CacheReadInputTokens     int            `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int            `json:"cache_creation_input_tokens"`
	ReasoningTokens          int            `json:"reasoning_tokens"`
	ServerToolUse            *serverToolUse `json:"server_tool_use,omitempty"`
}

type PromptCount struct{ prompt, read, write int }

func (p *PromptCount) Fit(u Usage, prompt int) Usage {
	if clamped := clampCount(prompt, MaxTokenCount); clamped > 0 {
		p.prompt = clamped
	}
	if clamped := clampCount(u.CacheRead, MaxTokenCount); clamped > 0 {
		p.read = clamped
	}
	if clamped := clampCount(u.CacheWrite, MaxTokenCount); clamped > 0 {
		p.write = clamped
	}
	u.Input = satSub(p.prompt, satAdd(p.read, p.write, MaxTokenCount), MaxTokenCount)
	u.CacheRead, u.CacheWrite = p.read, p.write
	return u
}

func (u ChatUsage) usage() Usage {
	out, _ := u.Counted()
	return out
}

func (u ChatUsage) Counted() (Usage, bool) {
	prompt := clampCount(u.PromptTokens, MaxTokenCount)
	out := Usage{Output: clampCount(u.CompletionTokens, MaxTokenCount)}
	if d := u.PromptTokensDetails; d != nil {
		out.CacheRead = clampCount(d.CachedTokens, MaxTokenCount)
		out.CacheWrite = clampCount(d.CacheWriteTokens, MaxTokenCount)
	}
	for _, n := range []int{u.PromptCacheHitTokens, u.CachedTokens, u.NumCachedTokens} {
		if out.CacheRead == 0 {
			out.CacheRead = clampCount(n, MaxTokenCount)
		}
	}
	whole := true
	if out.CacheRead == 0 && out.CacheWrite == 0 {
		out.CacheRead = clampCount(u.CacheReadInputTokens, MaxTokenCount)
		out.CacheWrite = clampCount(u.CacheCreationInputTokens, MaxTokenCount)
		// external: Relays forwarding Anthropic fields exclude cached tokens from prompt_tokens when prompt_tokens < cache_read+cache_write.
		whole = prompt >= satAdd(out.CacheRead, out.CacheWrite, MaxTokenCount)
	}
	out.Input = prompt
	if whole {
		out.Input = satSub(prompt, satAdd(out.CacheRead, out.CacheWrite, MaxTokenCount), MaxTokenCount)
	}
	if u.CompletionTokensDetails != nil {
		out.Reasoning = clampCount(u.CompletionTokensDetails.ReasoningTokens, MaxTokenCount)
	}
	if out.Reasoning == 0 && u.ReasoningTokens > 0 {
		out.Reasoning = clampCount(u.ReasoningTokens, MaxTokenCount)
	}
	if u.ServerToolUse != nil && u.ServerToolUse.WebSearchRequests > 0 {
		out.WebSearchRequests = clampCount(u.ServerToolUse.WebSearchRequests, MaxWebSearchRequests)
	}
	return out, whole
}

func (u ChatUsage) Streamed(p *PromptCount) (Usage, bool) {
	out, whole := u.Counted()
	if !whole {
		return out, false
	}
	return p.Fit(out, clampCount(u.PromptTokens, MaxTokenCount)), p.prompt > 0
}

type rUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	ServerToolUse *serverToolUse `json:"server_tool_use,omitempty"`
}

func (u rUsage) usage() Usage {
	d := u.InputTokensDetails
	in := clampCount(u.InputTokens, MaxTokenCount)
	cr := clampCount(d.CachedTokens, MaxTokenCount)
	cw := clampCount(d.CacheWriteTokens, MaxTokenCount)
	out := Usage{
		Input: satSub(in, satAdd(cr, cw, MaxTokenCount), MaxTokenCount), Output: clampCount(u.OutputTokens, MaxTokenCount),
		CacheRead: cr, CacheWrite: cw, Reasoning: clampCount(u.OutputTokensDetails.ReasoningTokens, MaxTokenCount),
	}
	if u.ServerToolUse != nil && u.ServerToolUse.WebSearchRequests > 0 {
		out.WebSearchRequests = clampCount(u.ServerToolUse.WebSearchRequests, MaxWebSearchRequests)
	}
	return out
}

type gUsage struct {
	PromptTokenCount        int `json:"promptTokenCount"`
	CandidatesTokenCount    int `json:"candidatesTokenCount"`
	CachedContentTokenCount int `json:"cachedContentTokenCount"`
	ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
	TotalTokenCount         int `json:"totalTokenCount"`
}

func (u gUsage) usage() Usage {
	prompt := clampCount(u.PromptTokenCount, MaxTokenCount)
	cached := clampCount(u.CachedContentTokenCount, MaxTokenCount)
	cand := clampCount(u.CandidatesTokenCount, MaxTokenCount)
	thoughts := clampCount(u.ThoughtsTokenCount, MaxTokenCount)
	return Usage{
		Input:     satSub(prompt, cached, MaxTokenCount),
		Output:    satAdd(cand, thoughts, MaxTokenCount),
		CacheRead: cached,
		Reasoning: thoughts,
	}
}

func (u gUsage) streamed(p *PromptCount) (Usage, bool) {
	prompt := clampCount(u.PromptTokenCount, MaxTokenCount)
	cached := clampCount(u.CachedContentTokenCount, MaxTokenCount)
	cand := clampCount(u.CandidatesTokenCount, MaxTokenCount)
	thoughts := clampCount(u.ThoughtsTokenCount, MaxTokenCount)
	return p.Fit(Usage{
		Output:    satAdd(cand, thoughts, MaxTokenCount),
		CacheRead: cached,
		Reasoning: thoughts,
	}, prompt), p.prompt > 0
}

type responsesOutputType struct {
	Type string `json:"type"`
}

type responsesIncompleteDetails struct {
	Reason string `json:"reason"`
}

func responsesStopReason(status string, inc *responsesIncompleteDetails, output []responsesOutputType) string {
	switch status {
	case "completed":
		for _, item := range output {
			if item.Type == "function_call" {
				return "tool_calls"
			}
		}
		return "end_turn"
	case "incomplete":
		if inc == nil {
			return ""
		}
		switch inc.Reason {
		case "max_output_tokens":
			return "max_output_tokens"
		case "content_filter", "content-filter":
			return "content_filter"
		}
	}
	return ""
}

func upstreamStop(b []byte) string {
	if !bytes.Contains(b, []byte(`stop_reason"`)) && !bytes.Contains(b, []byte(`finish_reason"`)) && !bytes.Contains(b, []byte(`finishReason"`)) {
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
		Candidates []struct {
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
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
	for _, c := range v.Candidates {
		if c.FinishReason != "" {
			return c.FinishReason
		}
	}
	return ""
}
