package oginit

import (
	"encoding/json"
	"fmt"
)

// provider is accepted alongside instanceId for older T3 settings files.
var modelSelectionFields = [...]string{
	"defaultModelSelection",
	"textGenerationModelSelection",
	"sourceControlWriterModelSelection",
	"reviewGuideModelSelection",
}

// Absent textGenerationModelSelection defaults to this in T3 (contracts settings.ts), so materialize before checking.
const (
	t3TextGenerationField             = "textGenerationModelSelection"
	t3TextGenerationInstance          = "codex"
	t3TextGenerationModel             = "gpt-6-luna"
	t3TextGenerationReasoning         = "low"
	t3EnableProviderUpdateChecksField = "enableProviderUpdateChecks"
)

// 平台实例默认默认拒绝出站且根文件系统只读，未显式设置时默认关闭 T3 启动期的远端模型清单与 npm view 更新检查。
func applyPlatformSettingsDefaults(content []byte) ([]byte, error) {
	var settings map[string]any
	if err := json.Unmarshal(content, &settings); err != nil {
		return nil, fmt.Errorf("settings is not a JSON object: %w", err)
	}
	if settings == nil {
		return nil, fmt.Errorf("settings is not a JSON object")
	}
	if _, ok := settings[t3EnableProviderUpdateChecksField]; ok {
		return content, nil
	}
	settings[t3EnableProviderUpdateChecksField] = false
	return json.MarshalIndent(settings, "", "  ")
}

// Runs post-merge to preserve valid user choices; repairs only selections missing from a non-empty platform model list.
func normalizeModelSelections(content []byte, modelLists map[string][]string) ([]byte, error) {
	var settings map[string]any
	if err := json.Unmarshal(content, &settings); err != nil {
		return nil, fmt.Errorf("settings is not a JSON object: %w", err)
	}
	if settings == nil {
		return nil, fmt.Errorf("settings is not a JSON object")
	}

	if _, ok := settings[t3TextGenerationField]; !ok {
		if models := modelLists[t3TextGenerationInstance]; len(models) > 0 && !containsModel(models, t3TextGenerationModel) {
			settings[t3TextGenerationField] = map[string]any{
				"instanceId": t3TextGenerationInstance,
				"model":      t3TextGenerationModel,
				"options":    []any{map[string]any{"id": "reasoningEffort", "value": t3TextGenerationReasoning}},
			}
		}
	}
	normalizeModelSelectionFields(settings, modelLists)
	if overrides, ok := settings["projectSettingsOverrides"].(map[string]any); ok {
		for _, project := range overrides {
			if projectSettings, ok := project.(map[string]any); ok {
				normalizeModelSelectionFields(projectSettings, modelLists)
			}
		}
	}
	return json.MarshalIndent(settings, "", "  ")
}

func normalizeModelSelectionFields(settings map[string]any, modelLists map[string][]string) {
	for _, field := range modelSelectionFields {
		selection, ok := settings[field].(map[string]any)
		if !ok {
			continue
		}
		instanceID, _ := selection["instanceId"].(string)
		if instanceID == "" {
			instanceID, _ = selection["provider"].(string)
		}
		models := modelLists[instanceID]
		if len(models) == 0 || containsModel(models, selection["model"]) {
			continue
		}
		selection["model"] = models[0]
	}
}

func containsModel(models []string, value any) bool {
	model, ok := value.(string)
	if !ok {
		return false
	}
	for _, candidate := range models {
		if candidate == model {
			return true
		}
	}
	return false
}
