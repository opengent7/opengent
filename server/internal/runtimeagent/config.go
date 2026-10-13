package runtimeagent

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
)

// T3SettingsPath 是 T3 服务端设置文件相对 agent 家目录的路径（T3CODE_HOME=~/.t3）。
const T3SettingsPath = ".t3/userdata/settings.json"

// Expand 把下发的配置展开为 T3 进程的环境变量与要写入家目录的文件：每个模型供应商经对应 Agent 的适配器
// 生成环境变量与配置文件，并把供应商提供的模型写入 T3 设置（providerInstances.<driver>.config.customModels），
// 使模型选择器列出这些模型（需求文档 §6.5、R7）。
//
// M1a 中平台只管理 providerInstances 顶层字段，每次启动合并更新该字段；成员在 T3 中对 Provider 的修改不保留
// （平台模式下这些设置项在客户端只读，见需求文档 C7）。
func Expand(req ConfigRequest) (map[string]string, []oginit.File, error) {
	env := maps.Clone(req.Env)
	if env == nil {
		env = map[string]string{}
	}
	files := append([]oginit.File(nil), req.Files...)
	instances := map[string]any{}
	seen := map[string]bool{}
	for _, p := range req.ModelProviders {
		if seen[p.Type] {
			return nil, nil, fmt.Errorf("duplicate model provider type %q", p.Type)
		}
		seen[p.Type] = true
		var out adapter.Output
		switch p.Type {
		case "anthropic":
			out = claudecode.Configure(p)
		case "openai":
			out = codex.Configure(p)
		default:
			return nil, nil, fmt.Errorf("unsupported model provider type %q", p.Type)
		}
		maps.Copy(env, out.Env)
		files = append(files, out.Files...)
		instances[out.T3Driver] = map[string]any{
			"driver": out.T3Driver,
			"config": map[string]any{"customModels": out.CustomModels},
		}
	}
	// 绑定的密钥在模型供应商之后注入：成员或项目可以用自己的 env 密钥覆盖同名变量（例如自带的 API Key）。
	for _, s := range req.Secrets {
		if s.EnvName != "" {
			env[s.EnvName] = s.Value
		}
	}
	if len(req.Secrets) > 0 {
		env["OPENGENT_SECRETS_DIR"] = oginit.SecretsDir
	}
	settings, err := json.MarshalIndent(map[string]any{"providerInstances": instances}, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	files = append(files, oginit.File{Path: T3SettingsPath, Content: string(settings) + "\n", Mode: 0o600, MergeJSON: true})
	if !seen["openai"] && !hasFilePath(files, codex.ConfigPath) {
		files = append(files, oginit.File{Path: codex.ConfigPath, Delete: true})
	}
	return env, files, nil
}

func hasFilePath(files []oginit.File, path string) bool {
	for _, f := range files {
		if f.Path == path {
			return true
		}
	}
	return false
}
