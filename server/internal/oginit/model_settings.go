package oginit

import (
	"encoding/json"
	"fmt"
)

// T3 settings fields whose values select a model. The provider instance is
// carried by instanceId (provider is accepted for older settings files).
var modelSelectionFields = [...]string{
	"defaultModelSelection",
	"textGenerationModelSelection",
	"sourceControlWriterModelSelection",
	"reviewGuideModelSelection",
}

// T3 decodes an absent textGenerationModelSelection as this Codex default
// (t3code packages/contracts settings.ts, DEFAULT_TEXT_GENERATION_MODEL), so a
// fresh instance would ask the platform for a model it did not deliver.
const (
	t3TextGenerationField     = "textGenerationModelSelection"
	t3TextGenerationInstance  = "codex"
	t3TextGenerationModel     = "gpt-6-luna"
	t3TextGenerationReasoning = "low"
)

// normalizeModelSelections changes only selections whose provider instance has
// a non-empty platform model list and whose selected model is absent from it.
// This runs after the settings patch is merged, so existing user settings are
// preserved when they already point at an available model. An absent
// textGenerationModelSelection is materialized as T3's default first, so it is
// written only when that default is outside the delivered Codex models.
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
