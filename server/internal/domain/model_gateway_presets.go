package domain

import "slices"

// 预设模板分类与地区/套餐切换标签（D-125）。
const (
	// PresetCategoryVendor 表示模型原厂官方 API 预设。
	PresetCategoryVendor = "vendor"
	// PresetCategoryRelay 表示多厂商聚合或中转站 API 预设。
	PresetCategoryRelay = "relay"

	// PresetRegionLabelRegion 表示按地域（如 China / Global）切换端点。
	PresetRegionLabelRegion = "region"
	// PresetRegionLabelPlan 表示按套餐或计费方式（如 Coding Plan / Pay as you go）切换端点。
	PresetRegionLabelPlan = "plan"
)

// GatewayPresetRegion 是预设模板的一个地区或套餐端点选项（D-125）。
type GatewayPresetRegion struct {
	ID                string
	Name              string
	ChatBaseURL       string
	ResponsesBaseURL  string
	AnthropicBaseURL  string
	ModelsURL         string
	AuthHeader        string
	FetchModels       bool
	WebsiteURL        string
	KeysURL           string
	RecommendedModels []string
}

// GatewayPreset 是内置的自有模型供应商或聚合中转站预设模板（D-125）。
// 全部预设均为面向多租户 API Key 的公网 HTTPS 端点，刻意排除本地回环服务（Ollama / LM Studio 等）、
// 个人订阅 OAuth 登录与推广追踪参数。
type GatewayPreset struct {
	ID                string
	Name              string
	ShortName         string
	Category          string
	UpstreamProvider  string
	BaseAPI           string
	ChatBaseURL       string
	ResponsesBaseURL  string
	AnthropicBaseURL  string
	ModelsURL         string
	AuthHeader        string
	FetchModels       bool
	Note              string
	WebsiteURL        string
	KeysURL           string
	RegionLabel       string
	Regions           []GatewayPresetRegion
	RecommendedModels []string
}

var (
	volcenginePlanModels = []string{
		"ark-code-latest",
		"doubao-seed-2.1-pro",
		"doubao-seed-2.1-lite",
		"doubao-seed-2.0-mini",
		"glm-5.4",
		"glm-5.3",
		"deepseek-v4.1-flash",
		"deepseek-v4-pro",
		"kimi-k3.1-pro",
	}
	alibabaTokenPlanModels = []string{
		"qwen4-max",
		"qwen3.8-max",
		"qwen3.8-flash",
		"qwen3.7-max",
		"qwen3.7-plus",
		"deepseek-v4.1-flash",
		"deepseek-v4-pro",
		"glm-5.3",
	}
	tencentPlanModels = []string{
		"tc-code-latest",
		"hy4",
		"hy4-flash",
		"glm-5.4",
		"glm-5.3",
		"kimi-k3.1-pro",
		"deepseek-v4.1-flash",
		"deepseek-v4-pro",
		"minimax-m3.1-flash",
	}
	qianfanPersonalPlanModels = []string{
		"qianfan-code-latest",
		"deepseek-v4.1-flash",
		"deepseek-v4-pro",
		"deepseek-v4-pro-0813",
		"deepseek-v4-flash-0731",
		"glm-5.3",
		"glm-5.3-flash",
		"glm-5.2",
		"glm-5.1",
	}
	qianfanEnterprisePlanModels = []string{
		"qianfan-code-latest",
		"deepseek-v4.1-flash",
		"deepseek-v4-pro",
		"deepseek-v4-pro-0813",
		"deepseek-v4-flash",
		"deepseek-v4-flash-0731",
		"deepseek-v3.2",
		"glm-5.3",
		"glm-5.3-flash",
		"glm-5.2",
		"glm-5.1",
		"glm-5",
	}
)

var builtinGatewayPresets = []GatewayPreset{
	// ── Official Vendors ───────────────────────────────────────────────────
	{
		ID:               "anthropic",
		Name:             "Anthropic",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamAnthropic,
		BaseAPI:          GatewayProtocolAnthropic,
		AnthropicBaseURL: "https://api.anthropic.com",
		FetchModels:      true,
		Note:             "Claude Messages API",
		WebsiteURL:       "https://console.anthropic.com",
		KeysURL:          "https://console.anthropic.com/settings/keys",
	},
	{
		ID:               "openai",
		Name:             "OpenAI",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAI,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.openai.com/v1",
		ResponsesBaseURL: "https://api.openai.com/v1",
		FetchModels:      true,
		Note:             "Chat Completions & Responses",
		WebsiteURL:       "https://platform.openai.com",
		KeysURL:          "https://platform.openai.com/api-keys",
	},
	{
		ID:               "google",
		Name:             "Google Gemini",
		ShortName:        "Gemini",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamGemini,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://generativelanguage.googleapis.com/v1beta/openai",
		FetchModels:      true,
		Note:             "Gemini Developer API",
		WebsiteURL:       "https://aistudio.google.com",
		KeysURL:          "https://aistudio.google.com/apikey",
	},
	{
		ID:               "deepseek",
		Name:             "DeepSeek",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.deepseek.com/v1",
		ResponsesBaseURL: "https://api.deepseek.com/v1",
		AnthropicBaseURL: "https://api.deepseek.com/anthropic",
		FetchModels:      true,
		WebsiteURL:       "https://platform.deepseek.com",
		KeysURL:          "https://platform.deepseek.com/api_keys",
	},
	{
		ID:               "xai",
		Name:             "xAI",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.x.ai/v1",
		ResponsesBaseURL: "https://api.x.ai/v1",
		AnthropicBaseURL: "https://api.x.ai",
		FetchModels:      true,
		WebsiteURL:       "https://console.x.ai",
		KeysURL:          "https://console.x.ai",
	},
	{
		ID:               "zhipu",
		Name:             "Zhipu GLM",
		ShortName:        "智谱 GLM",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://open.bigmodel.cn/api/paas/v4",
		AnthropicBaseURL: "https://open.bigmodel.cn/api/anthropic",
		FetchModels:      true,
		Note:             "Pay as you go · Coding Plan",
		WebsiteURL:       "https://open.bigmodel.cn",
		KeysURL:          "https://open.bigmodel.cn/usercenter/proj-mgmt/apikeys",
		RegionLabel:      PresetRegionLabelPlan,
		Regions: []GatewayPresetRegion{
			{
				ID:               "api",
				Name:             "Pay as you go",
				ChatBaseURL:      "https://open.bigmodel.cn/api/paas/v4",
				AnthropicBaseURL: "https://open.bigmodel.cn/api/anthropic",
				FetchModels:      true,
			},
			{
				ID:               "coding",
				Name:             "Coding Plan",
				ChatBaseURL:      "https://open.bigmodel.cn/api/coding/paas/v4",
				ResponsesBaseURL: "https://open.bigmodel.cn/api/v1",
				AnthropicBaseURL: "https://open.bigmodel.cn/api/anthropic",
				FetchModels:      true,
			},
		},
	},
	{
		ID:               "zai",
		Name:             "Z.ai",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.z.ai/api/paas/v4",
		AnthropicBaseURL: "https://api.z.ai/api/anthropic",
		FetchModels:      true,
		Note:             "Pay as you go · Coding Plan",
		WebsiteURL:       "https://z.ai",
		KeysURL:          "https://z.ai/manage-apikey/apikey-list",
		RegionLabel:      PresetRegionLabelPlan,
		Regions: []GatewayPresetRegion{
			{
				ID:               "api",
				Name:             "Pay as you go",
				ChatBaseURL:      "https://api.z.ai/api/paas/v4",
				AnthropicBaseURL: "https://api.z.ai/api/anthropic",
				FetchModels:      true,
			},
			{
				ID:               "coding",
				Name:             "Coding Plan",
				ChatBaseURL:      "https://api.z.ai/api/coding/paas/v4",
				ResponsesBaseURL: "https://api.z.ai/api/v1",
				AnthropicBaseURL: "https://api.z.ai/api/anthropic",
				FetchModels:      true,
			},
		},
	},
	{
		ID:               "moonshot",
		Name:             "Kimi (Moonshot)",
		ShortName:        "Kimi",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.moonshot.ai/v1",
		AnthropicBaseURL: "https://api.moonshot.ai/anthropic",
		FetchModels:      true,
		Note:             "Global · China · Kimi Code",
		WebsiteURL:       "https://platform.kimi.ai",
		KeysURL:          "https://platform.kimi.ai/console/api-keys",
		RegionLabel:      PresetRegionLabelRegion,
		Regions: []GatewayPresetRegion{
			{
				ID:               "global",
				Name:             "Global",
				ChatBaseURL:      "https://api.moonshot.ai/v1",
				AnthropicBaseURL: "https://api.moonshot.ai/anthropic",
				FetchModels:      true,
				WebsiteURL:       "https://platform.kimi.ai",
				KeysURL:          "https://platform.kimi.ai/console/api-keys",
			},
			{
				ID:               "cn",
				Name:             "China",
				ChatBaseURL:      "https://api.moonshot.cn/v1",
				AnthropicBaseURL: "https://api.moonshot.cn/anthropic",
				FetchModels:      true,
				WebsiteURL:       "https://platform.kimi.com",
				KeysURL:          "https://platform.kimi.com/console/api-keys",
			},
			{
				ID:               "kimi-code-global",
				Name:             "Kimi Code · Global",
				ChatBaseURL:      "https://api.kimi.ai/coding/v1",
				AnthropicBaseURL: "https://api.kimi.ai/coding",
				FetchModels:      true,
				WebsiteURL:       "https://www.kimi.ai/code",
				KeysURL:          "https://www.kimi.ai/code/console",
			},
			{
				ID:               "kimi-code-cn",
				Name:             "Kimi Code · China",
				ChatBaseURL:      "https://api.kimi.com/coding/v1",
				AnthropicBaseURL: "https://api.kimi.com/coding",
				FetchModels:      true,
				WebsiteURL:       "https://www.kimi.com/code",
				KeysURL:          "https://www.kimi.com/code/console",
			},
		},
	},
	{
		ID:               "qwen",
		Name:             "Qwen / Alibaba Cloud",
		ShortName:        "通义千问 / 百炼",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://dashscope.aliyuncs.com/compatible-mode/v1",
		AnthropicBaseURL: "https://dashscope.aliyuncs.com/apps/anthropic",
		FetchModels:      true,
		Note:             "DashScope · Bailian Token Plan",
		WebsiteURL:       "https://bailian.console.aliyun.com",
		KeysURL:          "https://bailian.console.aliyun.com",
		RegionLabel:      PresetRegionLabelRegion,
		Regions: []GatewayPresetRegion{
			{
				ID:               "cn",
				Name:             "DashScope · China",
				ChatBaseURL:      "https://dashscope.aliyuncs.com/compatible-mode/v1",
				AnthropicBaseURL: "https://dashscope.aliyuncs.com/apps/anthropic",
				FetchModels:      true,
				WebsiteURL:       "https://bailian.console.aliyun.com",
				KeysURL:          "https://bailian.console.aliyun.com",
			},
			{
				ID:               "intl",
				Name:             "DashScope · Global",
				ChatBaseURL:      "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
				AnthropicBaseURL: "https://dashscope-intl.aliyuncs.com/apps/anthropic",
				FetchModels:      true,
				WebsiteURL:       "https://modelstudio.console.alibabacloud.com",
				KeysURL:          "https://modelstudio.console.alibabacloud.com",
			},
			{
				ID:                "bailian-plan",
				Name:              "Bailian Token Plan · China",
				ChatBaseURL:       "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1",
				AnthropicBaseURL:  "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic",
				FetchModels:       true,
				WebsiteURL:        "https://help.aliyun.com/zh/model-studio/token-plan-overview",
				KeysURL:           "https://bailian.console.aliyun.com/cn-beijing/subscription/token-plan/personal",
				RecommendedModels: alibabaTokenPlanModels,
			},
			{
				ID:                "alibaba-plan-intl",
				Name:              "Model Studio Token Plan · Global",
				ChatBaseURL:       "https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1",
				AnthropicBaseURL:  "https://token-plan.ap-southeast-1.maas.aliyuncs.com/apps/anthropic",
				FetchModels:       true,
				WebsiteURL:        "https://www.alibabacloud.com/help/en/model-studio/token-plan-personal-quick-start",
				KeysURL:           "https://modelstudio.console.alibabacloud.com",
				RecommendedModels: alibabaTokenPlanModels,
			},
		},
	},
	{
		ID:                "volcengine",
		Name:              "Volcengine Ark",
		ShortName:         "火山方舟",
		Category:          PresetCategoryVendor,
		UpstreamProvider:  UpstreamOpenAICompatible,
		BaseAPI:           GatewayProtocolChat,
		ChatBaseURL:       "https://ark.cn-beijing.volces.com/api/coding/v3",
		ResponsesBaseURL:  "https://ark.cn-beijing.volces.com/api/coding/v3",
		AnthropicBaseURL:  "https://ark.cn-beijing.volces.com/api/coding",
		FetchModels:       false,
		Note:              "Coding Plan · Agent Plan · Pay as you go",
		WebsiteURL:        "https://www.volcengine.com/docs/82379/1925114",
		KeysURL:           "https://ark.volcengine.com/region:cn-beijing/apikey",
		RegionLabel:       PresetRegionLabelPlan,
		RecommendedModels: volcenginePlanModels,
		Regions: []GatewayPresetRegion{
			{
				ID:                "coding",
				Name:              "Coding Plan",
				ChatBaseURL:       "https://ark.cn-beijing.volces.com/api/coding/v3",
				ResponsesBaseURL:  "https://ark.cn-beijing.volces.com/api/coding/v3",
				AnthropicBaseURL:  "https://ark.cn-beijing.volces.com/api/coding",
				FetchModels:       false,
				RecommendedModels: volcenginePlanModels,
			},
			{
				ID:                "agent",
				Name:              "Agent Plan",
				ChatBaseURL:       "https://ark.cn-beijing.volces.com/api/plan/v3",
				ResponsesBaseURL:  "https://ark.cn-beijing.volces.com/api/plan/v3",
				AnthropicBaseURL:  "https://ark.cn-beijing.volces.com/api/plan",
				FetchModels:       false,
				RecommendedModels: volcenginePlanModels,
			},
			{
				ID:               "api",
				Name:             "Pay as you go",
				ChatBaseURL:      "https://ark.cn-beijing.volces.com/api/v3",
				ResponsesBaseURL: "https://ark.cn-beijing.volces.com/api/v3",
				FetchModels:      true,
			},
		},
	},
	{
		ID:               "minimax",
		Name:             "MiniMax",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.minimax.io/v1",
		AnthropicBaseURL: "https://api.minimax.io/anthropic",
		FetchModels:      true,
		Note:             "Global · China",
		WebsiteURL:       "https://platform.minimax.io",
		KeysURL:          "https://platform.minimax.io/user-center/basic-information/interface-key",
		RegionLabel:      PresetRegionLabelRegion,
		Regions: []GatewayPresetRegion{
			{
				ID:               "global",
				Name:             "Global",
				ChatBaseURL:      "https://api.minimax.io/v1",
				AnthropicBaseURL: "https://api.minimax.io/anthropic",
				FetchModels:      true,
				WebsiteURL:       "https://platform.minimax.io",
				KeysURL:          "https://platform.minimax.io/user-center/basic-information/interface-key",
			},
			{
				ID:               "cn",
				Name:             "China",
				ChatBaseURL:      "https://api.minimaxi.com/v1",
				AnthropicBaseURL: "https://api.minimaxi.com/anthropic",
				FetchModels:      true,
				WebsiteURL:       "https://platform.minimaxi.com",
				KeysURL:          "https://platform.minimaxi.com/user-center/basic-information/interface-key",
			},
		},
	},
	{
		ID:                "tencent-cloud",
		Name:              "Tencent Cloud TokenHub",
		ShortName:         "腾讯云 TokenHub",
		Category:          PresetCategoryVendor,
		UpstreamProvider:  UpstreamOpenAICompatible,
		BaseAPI:           GatewayProtocolChat,
		ChatBaseURL:       "https://tokenhub.tencentmaas.com/plan/v3",
		ResponsesBaseURL:  "https://tokenhub.tencentmaas.com/plan/v3",
		AnthropicBaseURL:  "https://tokenhub.tencentmaas.com/plan/anthropic",
		FetchModels:       true,
		Note:              "Token Plan · Pay as you go",
		WebsiteURL:        "https://cloud.tencent.com/document/product/1823/130060",
		KeysURL:           "https://console.cloud.tencent.com/tokenhub/tokenplan",
		RegionLabel:       PresetRegionLabelPlan,
		RecommendedModels: tencentPlanModels,
		Regions: []GatewayPresetRegion{
			{
				ID:                "plan",
				Name:              "Token Plan · China",
				ChatBaseURL:       "https://tokenhub.tencentmaas.com/plan/v3",
				ResponsesBaseURL:  "https://tokenhub.tencentmaas.com/plan/v3",
				AnthropicBaseURL:  "https://tokenhub.tencentmaas.com/plan/anthropic",
				FetchModels:       true,
				WebsiteURL:        "https://cloud.tencent.com/document/product/1823/130060",
				KeysURL:           "https://console.cloud.tencent.com/tokenhub/tokenplan",
				RecommendedModels: tencentPlanModels,
			},
			{
				ID:               "cn",
				Name:             "Pay as you go · China",
				ChatBaseURL:      "https://tokenhub.tencentmaas.com/v1",
				ResponsesBaseURL: "https://tokenhub.tencentmaas.com/v1",
				AnthropicBaseURL: "https://tokenhub.tencentmaas.com",
				FetchModels:      true,
				WebsiteURL:       "https://cloud.tencent.com/document/product/1823/130078",
				KeysURL:          "https://console.cloud.tencent.com/tokenhub/apikey",
			},
			{
				ID:               "intl",
				Name:             "Pay as you go · Global",
				ChatBaseURL:      "https://tokenhub-intl.tencentmaas.com/v1",
				ResponsesBaseURL: "https://tokenhub-intl.tencentmaas.com/v1",
				AnthropicBaseURL: "https://tokenhub-intl.tencentmaas.com",
				FetchModels:      true,
				WebsiteURL:       "https://www.tencentcloud.com/document/product/1300/78939",
				KeysURL:          "https://console.tencentcloud.com/tokenhub/apikey",
			},
		},
	},
	{
		ID:                "baidu-qianfan",
		Name:              "Baidu Qianfan",
		ShortName:         "百度千帆",
		Category:          PresetCategoryVendor,
		UpstreamProvider:  UpstreamOpenAICompatible,
		BaseAPI:           GatewayProtocolChat,
		ChatBaseURL:       "https://qianfan.baidubce.com/v2/tokenplan/personal",
		ResponsesBaseURL:  "https://qianfan.baidubce.com/v2/tokenplan/personal",
		AnthropicBaseURL:  "https://qianfan.baidubce.com/anthropic/tokenplan/personal",
		FetchModels:       false,
		Note:              "Token Plan · Pay as you go",
		WebsiteURL:        "https://cloud.baidu.com/doc/qianfan/s/Dmrabu8b6",
		KeysURL:           "https://console.bce.baidu.com/qianfan/resource/token-plan",
		RegionLabel:       PresetRegionLabelPlan,
		RecommendedModels: qianfanPersonalPlanModels,
		Regions: []GatewayPresetRegion{
			{
				ID:                "personal",
				Name:              "Token Plan Personal",
				ChatBaseURL:       "https://qianfan.baidubce.com/v2/tokenplan/personal",
				ResponsesBaseURL:  "https://qianfan.baidubce.com/v2/tokenplan/personal",
				AnthropicBaseURL:  "https://qianfan.baidubce.com/anthropic/tokenplan/personal",
				FetchModels:       false,
				RecommendedModels: qianfanPersonalPlanModels,
			},
			{
				ID:                "team",
				Name:              "Token Plan Enterprise",
				ChatBaseURL:       "https://qianfan.baidubce.com/v2/tokenplan/team",
				ResponsesBaseURL:  "https://qianfan.baidubce.com/v2/tokenplan/team",
				AnthropicBaseURL:  "https://qianfan.baidubce.com/anthropic/tokenplan/team",
				FetchModels:       false,
				RecommendedModels: qianfanEnterprisePlanModels,
			},
			{
				ID:               "api",
				Name:             "Pay as you go",
				ChatBaseURL:      "https://qianfan.baidubce.com/v2",
				ResponsesBaseURL: "https://qianfan.baidubce.com/v2",
				AnthropicBaseURL: "https://qianfan.baidubce.com/anthropic",
				FetchModels:      true,
				KeysURL:          "https://console.bce.baidu.com/iam/#/iam/apikey/list",
			},
		},
	},
	{
		ID:               "stepfun",
		Name:             "StepFun",
		ShortName:        "阶跃星辰",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.stepfun.ai/step_plan/v1",
		AnthropicBaseURL: "https://api.stepfun.ai/step_plan",
		FetchModels:      true,
		Note:             "Step Plan · Pay as you go",
		WebsiteURL:       "https://platform.stepfun.ai",
		KeysURL:          "https://platform.stepfun.ai/interface-key",
		RegionLabel:      PresetRegionLabelPlan,
		Regions: []GatewayPresetRegion{
			{
				ID:               "plan-global",
				Name:             "Step Plan · Global",
				ChatBaseURL:      "https://api.stepfun.ai/step_plan/v1",
				AnthropicBaseURL: "https://api.stepfun.ai/step_plan",
				FetchModels:      true,
				WebsiteURL:       "https://platform.stepfun.ai",
				KeysURL:          "https://platform.stepfun.ai/interface-key",
			},
			{
				ID:               "api-global",
				Name:             "Pay as you go · Global",
				ChatBaseURL:      "https://api.stepfun.ai/v1",
				AnthropicBaseURL: "https://api.stepfun.ai",
				FetchModels:      true,
				WebsiteURL:       "https://platform.stepfun.ai",
				KeysURL:          "https://platform.stepfun.ai/interface-key",
			},
			{
				ID:               "plan-cn",
				Name:             "Step Plan · China",
				ChatBaseURL:      "https://api.stepfun.com/step_plan/v1",
				AnthropicBaseURL: "https://api.stepfun.com/step_plan",
				FetchModels:      true,
				WebsiteURL:       "https://platform.stepfun.com",
				KeysURL:          "https://platform.stepfun.com/interface-key",
			},
			{
				ID:               "api-cn",
				Name:             "Pay as you go · China",
				ChatBaseURL:      "https://api.stepfun.com/v1",
				AnthropicBaseURL: "https://api.stepfun.com",
				FetchModels:      true,
				WebsiteURL:       "https://platform.stepfun.com",
				KeysURL:          "https://platform.stepfun.com/interface-key",
			},
		},
	},
	{
		ID:               "xiaomi",
		Name:             "Xiaomi MiMo",
		ShortName:        "小米 MiMo",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://token-plan-cn.xiaomimimo.com/v1",
		ResponsesBaseURL: "https://token-plan-cn.xiaomimimo.com/v1",
		AnthropicBaseURL: "https://token-plan-cn.xiaomimimo.com/anthropic",
		FetchModels:      true,
		Note:             "Token Plan · Pay as you go",
		WebsiteURL:       "https://platform.xiaomimimo.com",
		KeysURL:          "https://platform.xiaomimimo.com/token-plan",
		RegionLabel:      PresetRegionLabelPlan,
		Regions: []GatewayPresetRegion{
			{
				ID:               "plan-cn",
				Name:             "Plan · China",
				ChatBaseURL:      "https://token-plan-cn.xiaomimimo.com/v1",
				ResponsesBaseURL: "https://token-plan-cn.xiaomimimo.com/v1",
				AnthropicBaseURL: "https://token-plan-cn.xiaomimimo.com/anthropic",
				FetchModels:      true,
			},
			{
				ID:               "plan-sgp",
				Name:             "Plan · Singapore",
				ChatBaseURL:      "https://token-plan-sgp.xiaomimimo.com/v1",
				ResponsesBaseURL: "https://token-plan-sgp.xiaomimimo.com/v1",
				AnthropicBaseURL: "https://token-plan-sgp.xiaomimimo.com/anthropic",
				FetchModels:      true,
			},
			{
				ID:               "plan-ams",
				Name:             "Plan · Europe",
				ChatBaseURL:      "https://token-plan-ams.xiaomimimo.com/v1",
				ResponsesBaseURL: "https://token-plan-ams.xiaomimimo.com/v1",
				AnthropicBaseURL: "https://token-plan-ams.xiaomimimo.com/anthropic",
				FetchModels:      true,
			},
			{
				ID:               "api",
				Name:             "Pay as you go",
				ChatBaseURL:      "https://api.xiaomimimo.com/v1",
				ResponsesBaseURL: "https://api.xiaomimimo.com/v1",
				AnthropicBaseURL: "https://api.xiaomimimo.com/anthropic",
				FetchModels:      true,
			},
		},
	},
	{
		ID:               "mistral",
		Name:             "Mistral",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.mistral.ai/v1",
		ResponsesBaseURL: "https://api.mistral.ai/v1",
		FetchModels:      true,
		WebsiteURL:       "https://console.mistral.ai",
		KeysURL:          "https://console.mistral.ai/api-keys",
	},
	{
		ID:               "groq",
		Name:             "Groq",
		Category:         PresetCategoryVendor,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.groq.com/openai/v1",
		ResponsesBaseURL: "https://api.groq.com/openai/v1",
		FetchModels:      true,
		WebsiteURL:       "https://console.groq.com",
		KeysURL:          "https://console.groq.com/keys",
	},

	// ── Aggregators & Relays ───────────────────────────────────────────────
	{
		ID:               "openrouter",
		Name:             "OpenRouter",
		Category:         PresetCategoryRelay,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://openrouter.ai/api/v1",
		AnthropicBaseURL: "https://openrouter.ai/api",
		FetchModels:      true,
		Note:             "Multi-vendor aggregator",
		WebsiteURL:       "https://openrouter.ai",
		KeysURL:          "https://openrouter.ai/keys",
	},
	{
		ID:               "siliconflow",
		Name:             "SiliconFlow",
		ShortName:        "硅基流动",
		Category:         PresetCategoryRelay,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.siliconflow.cn/v1",
		FetchModels:      true,
		Note:             "China · Global",
		WebsiteURL:       "https://cloud.siliconflow.cn",
		KeysURL:          "https://cloud.siliconflow.cn/account/ak",
		RegionLabel:      PresetRegionLabelRegion,
		Regions: []GatewayPresetRegion{
			{
				ID:          "cn",
				Name:        "China",
				ChatBaseURL: "https://api.siliconflow.cn/v1",
				FetchModels: true,
				WebsiteURL:  "https://cloud.siliconflow.cn",
				KeysURL:     "https://cloud.siliconflow.cn/account/ak",
			},
			{
				ID:          "intl",
				Name:        "Global",
				ChatBaseURL: "https://api.siliconflow.com/v1",
				FetchModels: true,
				WebsiteURL:  "https://cloud.siliconflow.com",
				KeysURL:     "https://cloud.siliconflow.com/account/ak",
			},
		},
	},
	{
		ID:               "vercel",
		Name:             "Vercel AI Gateway",
		ShortName:        "Vercel",
		Category:         PresetCategoryRelay,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://ai-gateway.vercel.sh/v1",
		ResponsesBaseURL: "https://ai-gateway.vercel.sh/v1",
		AnthropicBaseURL: "https://ai-gateway.vercel.sh",
		FetchModels:      true,
		WebsiteURL:       "https://vercel.com/docs/ai-gateway",
		KeysURL:          "https://vercel.com/docs/ai-gateway",
	},
	{
		ID:               "together",
		Name:             "Together AI",
		Category:         PresetCategoryRelay,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.together.xyz/v1",
		FetchModels:      true,
		WebsiteURL:       "https://api.together.ai",
		KeysURL:          "https://api.together.ai/settings/api-keys",
	},
	{
		ID:               "fireworks",
		Name:             "Fireworks AI",
		Category:         PresetCategoryRelay,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api.fireworks.ai/inference/v1",
		FetchModels:      true,
		WebsiteURL:       "https://fireworks.ai",
		KeysURL:          "https://app.fireworks.ai/settings/users/api-keys",
	},
	{
		ID:               "nvidia",
		Name:             "NVIDIA NIM",
		Category:         PresetCategoryRelay,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://integrate.api.nvidia.com/v1",
		FetchModels:      true,
		WebsiteURL:       "https://build.nvidia.com",
		KeysURL:          "https://build.nvidia.com/settings/api-keys",
	},
	{
		ID:               "modelscope",
		Name:             "ModelScope",
		ShortName:        "魔搭",
		Category:         PresetCategoryRelay,
		UpstreamProvider: UpstreamOpenAICompatible,
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://api-inference.modelscope.cn/v1",
		ResponsesBaseURL: "https://api-inference.modelscope.cn/v1",
		FetchModels:      true,
		Note:             "API-Inference",
		WebsiteURL:       "https://modelscope.cn/docs/model-service/API-Inference/intro",
		KeysURL:          "https://modelscope.cn/my/myaccesstoken",
	},
}

// GatewayPresets 返回内置模型供应商与中转站预设模板的深拷贝列表（D-125）。
func GatewayPresets() []GatewayPreset {
	out := make([]GatewayPreset, len(builtinGatewayPresets))
	for i, p := range builtinGatewayPresets {
		p.RecommendedModels = slices.Clone(p.RecommendedModels)
		if len(p.Regions) > 0 {
			regs := make([]GatewayPresetRegion, len(p.Regions))
			for j, r := range p.Regions {
				r.RecommendedModels = slices.Clone(r.RecommendedModels)
				regs[j] = r
			}
			p.Regions = regs
		}
		out[i] = p
	}
	return out
}
