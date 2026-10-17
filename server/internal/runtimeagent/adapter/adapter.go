// Package adapter 把与 Agent 无关的平台配置转换为各 Agent 需要的环境变量与配置文件（AGENTS.md §3.2：
// Agent 之间的格式差异只在 Runtime Agent 的适配层处理）。每个 Agent 一个子包。
package adapter

import "github.com/opengent7/opengent/server/internal/oginit"

// ModelProvider 是平台下发的模型供应商（需求文档 §6.5）。APIKey 是明文，只在内存中经过，不写入文件。
type ModelProvider struct {
	// ID 是供应商 ID（凭据代换端点按它找到真实 Key）。
	ID string `json:"id,omitempty"`
	// Substitute 为 true 时平台不下发 Key（D-057）：Runtime Agent 把 BaseURL 改为本地模型端点、APIKey 改为占位值后再交给适配器。
	Substitute bool `json:"substitute,omitempty"`
	// Type 是接口类型：anthropic（Anthropic 兼容）或 openai（OpenAI 兼容）。
	Type    string  `json:"type"`
	BaseURL string  `json:"base_url"`
	APIKey  string  `json:"api_key"`
	Models  []Model `json:"models"`
}

// Model 是供应商提供的模型；第一个为默认模型。
type Model struct {
	Slug string `json:"slug"`
	Name string `json:"name,omitempty"`
}

// Output 是一个 Agent 的配置结果。
type Output struct {
	// Env 进入 T3 进程环境（Agent 子进程继承），可含密钥。
	Env map[string]string
	// Files 写入 agent 家目录（相对路径），不得含密钥。
	Files []oginit.File
	// T3Driver 是 T3 中对应的 Provider 驱动（settings.json 的 providerInstances 键）。
	T3Driver string
	// CustomModels 写入 T3 设置，使模型选择器列出供应商提供的模型（需求文档 §6.5"模型列表"）。
	CustomModels []map[string]string
}

// CustomModels 把模型列表转换为 T3 settings.json 中 customModels 的条目。
func CustomModels(models []Model) []map[string]string {
	out := make([]map[string]string, 0, len(models))
	for _, m := range models {
		e := map[string]string{"slug": m.Slug}
		if m.Name != "" {
			e["name"] = m.Name
		}
		out = append(out, e)
	}
	return out
}
