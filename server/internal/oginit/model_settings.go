package oginit

import (
	"encoding/json"
	"fmt"
)

var modelSelectionFields = [...]string{
	"defaultModelSelection",
	"textGenerationModelSelection",
	"sourceControlWriterModelSelection",
	"reviewGuideModelSelection",
}

// external: Upstream T3 defaults omitted textGenerationModelSelection to this value, so materialize before validation.
const (
	t3TextGenerationField             = "textGenerationModelSelection"
	t3TextGenerationInstance          = "codex"
	t3TextGenerationModel             = "gpt-6-luna"
	t3TextGenerationReasoning         = "low"
	t3EnableProviderUpdateChecksField = "enableProviderUpdateChecks"
	t3ProviderInstancesField          = "providerInstances"
	t3UsageAccessField                = "usageAccess"
	t3UsageAccessAllowed              = "allowed"
	t3UsageAccessDenied               = "denied"
)

func isValidUsageAccess(value any) (string, bool) {
	s, ok := value.(string)
	if !ok {
		return "", false
	}
	if s == t3UsageAccessAllowed || s == t3UsageAccessDenied {
		return s, true
	}
	return "", false
}

func preserveProviderUsageAccess(existing, content []byte) ([]byte, error) {
	return preserveProviderUserSettings(existing, content)
}

func preserveProviderUserSettings(existing, content []byte) ([]byte, error) {
	if len(existing) == 0 {
		return content, nil
	}
	var prev map[string]any
	if err := unmarshalLenientJSON(existing, &prev); err != nil || prev == nil {
		return content, nil
	}
	prevInstances, ok := prev[t3ProviderInstancesField].(map[string]any)
	if !ok || len(prevInstances) == 0 {
		return content, nil
	}
	var settings map[string]any
	if err := json.Unmarshal(content, &settings); err != nil {
		return nil, fmt.Errorf("settings is not a JSON object: %w", err)
	}
	if settings == nil {
		return nil, fmt.Errorf("settings is not a JSON object")
	}
	nextInstances, ok := settings[t3ProviderInstancesField].(map[string]any)
	if !ok || len(nextInstances) == 0 {
		return content, nil
	}
	changed := false
	for id, rawNext := range nextInstances {
		prevEntry, ok := prevInstances[id].(map[string]any)
		if !ok {
			continue
		}
		nextEntry, ok := rawNext.(map[string]any)
		if !ok {
			continue
		}
		if access, valid := isValidUsageAccess(prevEntry[t3UsageAccessField]); valid && nextEntry[t3UsageAccessField] != access {
			nextEntry[t3UsageAccessField] = access
			changed = true
		}
		if enabled, ok := prevEntry["enabled"].(bool); ok {
			if curEnabled, has := nextEntry["enabled"].(bool); !has || curEnabled != enabled {
				nextEntry["enabled"] = enabled
				changed = true
			}
		}
		if displayName, ok := prevEntry["displayName"].(string); ok && displayName != "" {
			if curName, has := nextEntry["displayName"].(string); !has || curName != displayName {
				nextEntry["displayName"] = displayName
				changed = true
			}
		}
		if prevCfg, ok := prevEntry["config"].(map[string]any); ok && len(prevCfg) > 0 {
			if customModels, hasCustom := prevCfg["customModels"]; hasCustom {
				nextCfg, ok := nextEntry["config"].(map[string]any)
				if !ok || nextCfg == nil {
					nextCfg = map[string]any{}
					nextEntry["config"] = nextCfg
				}
				if _, platformPinned := nextCfg["customModels"]; !platformPinned {
					nextCfg["customModels"] = customModels
					changed = true
				}
			}
		}
	}
	if !changed {
		return content, nil
	}
	return json.MarshalIndent(settings, "", "  ")
}

func applyPlatformSettingsDefaults(content []byte) ([]byte, error) {
	var settings map[string]any
	if err := json.Unmarshal(content, &settings); err != nil {
		return nil, fmt.Errorf("settings is not a JSON object: %w", err)
	}
	if settings == nil {
		return nil, fmt.Errorf("settings is not a JSON object")
	}
	changed := false
	if _, ok := settings[t3EnableProviderUpdateChecksField]; !ok {
		settings[t3EnableProviderUpdateChecksField] = false
		changed = true
	}
	if instances, ok := settings[t3ProviderInstancesField].(map[string]any); ok {
		for _, raw := range instances {
			entry, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if _, valid := isValidUsageAccess(entry[t3UsageAccessField]); !valid {
				entry[t3UsageAccessField] = t3UsageAccessAllowed
				changed = true
			}
		}
	}
	if !changed {
		return content, nil
	}
	return json.MarshalIndent(settings, "", "  ")
}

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
