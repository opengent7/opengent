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
	// Subset of CacheWrite billed at Anthropic's 1h tier (2x vs 1.25x for 5m); do not add on top of CacheWrite.
	CacheWrite1h      int    `json:"cache_write_1h,omitempty"`
	Reasoning         int    `json:"reasoning"`
	WebSearchRequests int    `json:"web_search_requests,omitempty"`
	Served            string `json:"served,omitempty"`
	ResponseID        string `json:"response_id,omitempty"`
	Stop              string `json:"stop,omitempty"`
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

type aUsage struct {
	InputTokens              int             `json:"input_tokens"`
	OutputTokens             int             `json:"output_tokens"`
	CacheReadInputTokens     int             `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int             `json:"cache_creation_input_tokens"`
	CacheCreation            *aCacheCreation `json:"cache_creation,omitempty"`
	ServerToolUse            *serverToolUse  `json:"server_tool_use,omitempty"`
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

type cUsage struct {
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
	// Vendor cache-read aliases: DeepSeek, Moonshot, Mistral, and Claude relays.
	PromptCacheHitTokens     int `json:"prompt_cache_hit_tokens"`
	CachedTokens             int `json:"cached_tokens"`
	NumCachedTokens          int `json:"num_cached_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	// Top-level reasoning_tokens sent by some relays.
	ReasoningTokens int            `json:"reasoning_tokens"`
	ServerToolUse   *serverToolUse `json:"server_tool_use,omitempty"`
}

// Deduplicates Chat streams whose chunks repeat prompt_tokens (which includes cached tokens).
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
	whole := true
	if out.CacheRead == 0 && out.CacheWrite == 0 {
		out.CacheRead, out.CacheWrite = u.CacheReadInputTokens, u.CacheCreationInputTokens
		// Relays forwarding Anthropic fields exclude cached tokens from prompt_tokens when prompt_tokens < cache_read+cache_write.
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

// Responses input_tokens includes both cache_read and cache_write.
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

type gUsage struct {
	PromptTokenCount        int `json:"promptTokenCount"`
	CandidatesTokenCount    int `json:"candidatesTokenCount"`
	CachedContentTokenCount int `json:"cachedContentTokenCount"`
	ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
	TotalTokenCount         int `json:"totalTokenCount"`
}

func (u gUsage) usage() Usage {
	return Usage{
		Input:     max(u.PromptTokenCount-u.CachedContentTokenCount, 0),
		Output:    u.CandidatesTokenCount + u.ThoughtsTokenCount,
		CacheRead: u.CachedContentTokenCount,
		Reasoning: u.ThoughtsTokenCount,
	}
}

func (u gUsage) streamed(p *promptCount) Usage {
	return p.fit(Usage{
		Output:    u.CandidatesTokenCount + u.ThoughtsTokenCount,
		CacheRead: u.CachedContentTokenCount,
		Reasoning: u.ThoughtsTokenCount,
	}, u.PromptTokenCount)
}

type responsesOutputType struct {
	Type string `json:"type"`
}

type responsesIncompleteDetails struct {
	Reason string `json:"reason"`
}

// responsesStopReason maps OpenAI Responses terminal status/incomplete_details strictly through a 4-constant
// static allow-list so zero free-text upstream content can ever enter ledger stop_reason (D-076).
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

// upstreamStop extracts stop_reason / finish_reason / finishReason for Anthropic, Chat, and Gemini payloads.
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
