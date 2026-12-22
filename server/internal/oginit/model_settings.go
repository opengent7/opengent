package oginit

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
)

var modelSelectionFields = [...]string{
	"defaultModelSelection",
	"textGenerationModelSelection",
	"sourceControlWriterModelSelection",
	"reviewGuideModelSelection",
	"fallbackModelSelection",
	"speechPostProcessingModelSelection",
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

var defaultLockedProviderConfigKeys = map[string]bool{
	"binaryPath":         true,
	"serverUrl":          true,
	"launchArgs":         true,
	"homePath":           true,
	"shadowHomePath":     true,
	"setupMode":          true,
	"source":             true,
	"commandPath":        true,
	"commandArgs":        true,
	"allowInstall":       true,
	"allowRegistryFetch": true,
}

func providerLockedFields(driver string) (configKeys map[string]bool, envNames map[string]bool) {
	configKeys = make(map[string]bool, len(defaultLockedProviderConfigKeys)+4)
	for k := range defaultLockedProviderConfigKeys {
		configKeys[k] = true
	}
	envNames = map[string]bool{}
	if def, ok := domain.LookupProviderDefinition(driver); ok {
		for _, field := range def.LockFields {
			if k, isCfg := strings.CutPrefix(field, "config."); isCfg && k != "" {
				configKeys[k] = true
			} else if name, isEnv := strings.CutPrefix(field, "environment."); isEnv && name != "" {
				envNames[name] = true
			}
		}
	}
	return configKeys, envNames
}

func cloneJSONValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(x))
		for k, val := range x {
			cp[k] = cloneJSONValue(val)
		}
		return cp
	case []any:
		cp := make([]any, len(x))
		for i, val := range x {
			cp[i] = cloneJSONValue(val)
		}
		return cp
	default:
		return v
	}
}

func deepPreserveUnlockedConfig(prev, next map[string]any, lockedKeys map[string]bool) bool {
	changed := false
	for k, prevVal := range prev {
		if lockedKeys[k] {
			continue
		}
		nextVal, exists := next[k]
		if !exists {
			next[k] = cloneJSONValue(prevVal)
			changed = true
			continue
		}
		prevMap, prevIsMap := prevVal.(map[string]any)
		nextMap, nextIsMap := nextVal.(map[string]any)
		if prevIsMap && nextIsMap {
			if deepPreserveUnlockedConfig(prevMap, nextMap, lockedKeys) {
				changed = true
			}
		}
	}
	return changed
}

func preserveUnlockedEnvironment(prevRaw, nextRaw any, lockedEnv map[string]bool) (any, bool) {
	prevList, ok := prevRaw.([]any)
	if !ok || len(prevList) == 0 {
		return nextRaw, false
	}
	var merged []any
	seen := map[string]bool{}
	if nextList, ok := nextRaw.([]any); ok {
		merged = make([]any, 0, len(nextList)+len(prevList))
		for _, item := range nextList {
			merged = append(merged, cloneJSONValue(item))
			if m, ok := item.(map[string]any); ok {
				if name, ok := m["name"].(string); ok && name != "" {
					seen[name] = true
				}
			}
		}
	}
	changed := false
	for _, item := range prevList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		if name == "" || lockedEnv[name] || seen[name] {
			continue
		}
		seen[name] = true
		merged = append(merged, cloneJSONValue(item))
		changed = true
	}
	if !changed {
		return nextRaw, false
	}
	return merged, true
}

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
		driver, _ := nextEntry["driver"].(string)
		if driver == "" {
			driver, _ = prevEntry["driver"].(string)
		}
		lockedCfg, lockedEnv := providerLockedFields(driver)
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
		if accentColor, ok := prevEntry["accentColor"].(string); ok && accentColor != "" {
			if curColor, has := nextEntry["accentColor"].(string); !has || curColor != accentColor {
				nextEntry["accentColor"] = accentColor
				changed = true
			}
		}
		if mergedEnv, envChanged := preserveUnlockedEnvironment(prevEntry["environment"], nextEntry["environment"], lockedEnv); envChanged {
			nextEntry["environment"] = mergedEnv
			changed = true
		}
		for k, prevVal := range prevEntry {
			switch k {
			case "driver", "config", "environment", t3UsageAccessField, "enabled", "displayName", "accentColor":
				continue
			}
			if _, exists := nextEntry[k]; !exists {
				nextEntry[k] = cloneJSONValue(prevVal)
				changed = true
			} else if !reflect.DeepEqual(nextEntry[k], prevVal) {
				if prevMap, ok1 := prevVal.(map[string]any); ok1 {
					if nextMap, ok2 := nextEntry[k].(map[string]any); ok2 {
						if deepPreserveUnlockedConfig(prevMap, nextMap, nil) {
							changed = true
						}
					}
				}
			}
		}
		if prevCfg, ok := prevEntry["config"].(map[string]any); ok && len(prevCfg) > 0 {
			nextCfg, ok := nextEntry["config"].(map[string]any)
			if !ok || nextCfg == nil {
				nextCfg = map[string]any{}
				if deepPreserveUnlockedConfig(prevCfg, nextCfg, lockedCfg) {
					nextEntry["config"] = nextCfg
					changed = true
				}
			} else if deepPreserveUnlockedConfig(prevCfg, nextCfg, lockedCfg) {
				changed = true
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
