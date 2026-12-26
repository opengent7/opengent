package oginit

import (
	"encoding/json"
	"testing"
)

func TestNormalizeModelSelections(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		settings  string
		modelList map[string][]string
		want      string
	}{
		{
			name:      "selection in list is preserved",
			settings:  `{"textGenerationModelSelection":{"instanceId":"codex","model":"route-b"}}`,
			modelList: map[string][]string{"codex": {"route-a", "route-b"}},
			want:      `{"textGenerationModelSelection":{"instanceId":"codex","model":"route-b"}}`,
		},
		{
			name:      "selection outside list uses first model",
			settings:  `{"textGenerationModelSelection":{"instanceId":"codex","model":"gpt-6-luna","options":[{"id":"reasoningEffort","value":"low"}]}}`,
			modelList: map[string][]string{"codex": {"route-a", "route-b"}},
			want:      `{"textGenerationModelSelection":{"instanceId":"codex","model":"route-a","options":[{"id":"reasoningEffort","value":"low"}]}}`,
		},
		{
			name:      "absent text generation selection gets the first codex model",
			settings:  `{"theme":"dark"}`,
			modelList: map[string][]string{"codex": {"route-a"}},
			want:      `{"theme":"dark","textGenerationModelSelection":{"instanceId":"codex","model":"route-a","options":[{"id":"reasoningEffort","value":"low"}]}}`,
		},
		{
			name:      "absent text generation selection stays absent when the T3 default is delivered",
			settings:  `{}`,
			modelList: map[string][]string{"codex": {"route-a", "gpt-6-luna"}},
			want:      `{}`,
		},
		{
			name:      "absent text generation selection stays absent without codex models",
			settings:  `{}`,
			modelList: map[string][]string{"claudeAgent": {"claude-first"}},
			want:      `{}`,
		},
		{
			name:      "empty list leaves selection unchanged",
			settings:  `{"textGenerationModelSelection":{"instanceId":"codex","model":"gpt-6-luna"}}`,
			modelList: map[string][]string{"codex": {}},
			want:      `{"textGenerationModelSelection":{"instanceId":"codex","model":"gpt-6-luna"}}`,
		},
		{
			name: "multiple provider instances are handled independently",
			settings: `{
  "defaultModelSelection":{"instanceId":"codex","model":"old-codex"},
  "textGenerationModelSelection":{"instanceId":"claudeAgent","model":"claude-ok"},
  "sourceControlWriterModelSelection":{"instanceId":"claudeAgent","model":"old-claude"},
  "reviewGuideModelSelection":null,
  "projectSettingsOverrides":{"prj_1":{"defaultModelSelection":{"instanceId":"codex","model":"codex-ok"},"reviewGuideModelSelection":{"instanceId":"claudeAgent","model":"old-review"}}}
}`,
			modelList: map[string][]string{"codex": {"codex-first", "codex-ok"}, "claudeAgent": {"claude-first", "claude-ok"}},
			want: `{
  "defaultModelSelection": {
    "instanceId": "codex",
    "model": "codex-first"
  },
  "textGenerationModelSelection": {
    "instanceId": "claudeAgent",
    "model": "claude-ok"
  },
  "sourceControlWriterModelSelection": {
    "instanceId": "claudeAgent",
    "model": "claude-first"
  },
  "reviewGuideModelSelection": null,
  "projectSettingsOverrides": {
    "prj_1": {
      "defaultModelSelection": {
        "instanceId": "codex",
        "model": "codex-ok"
      },
      "reviewGuideModelSelection": {
        "instanceId": "claudeAgent",
        "model": "claude-first"
      }
    }
  }
}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeModelSelections([]byte(tt.settings), tt.modelList)
			if err != nil {
				t.Fatal(err)
			}
			var gotJSON, wantJSON any
			if err := json.Unmarshal(got, &gotJSON); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tt.want), &wantJSON); err != nil {
				t.Fatal(err)
			}
			gotBytes, _ := json.Marshal(gotJSON)
			wantBytes, _ := json.Marshal(wantJSON)
			if string(gotBytes) != string(wantBytes) {
				t.Fatalf("normalized settings = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestPreserveProviderUsageAccessAndDefaults(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		existing string
		merged   string
		want     map[string]string
	}{
		{
			name:   "fresh settings default usageAccess to allowed",
			merged: `{"providerInstances":{"codex":{"driver":"codex"},"claudeAgent":{"driver":"claudeAgent"}}}`,
			want:   map[string]string{"codex": "allowed", "claudeAgent": "allowed"},
		},
		{
			name:     "existing denied choice survives incoming allowed default",
			existing: `{"providerInstances":{"codex":{"driver":"codex","usageAccess":"denied"},"claudeAgent":{"driver":"claudeAgent","usageAccess":"allowed"}}}`,
			merged:   `{"providerInstances":{"codex":{"driver":"codex","usageAccess":"allowed"},"claudeAgent":{"driver":"claudeAgent"},"opencode":{"driver":"opencode"}}}`,
			want:     map[string]string{"codex": "denied", "claudeAgent": "allowed", "opencode": "allowed"},
		},
		{
			name:     "removed providers stay removed and invalid usageAccess resets to allowed",
			existing: `{"providerInstances":{"stale":{"driver":"pi","usageAccess":"denied"},"codex":{"driver":"codex","usageAccess":"bogus"}}}`,
			merged:   `{"providerInstances":{"codex":{"driver":"codex"}}}`,
			want:     map[string]string{"codex": "allowed"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			preserved, err := preserveProviderUserSettings([]byte(tt.existing), []byte(tt.merged))
			if err != nil {
				t.Fatalf("preserveProviderUserSettings: %v", err)
			}
			gotBytes, err := applyPlatformSettingsDefaults(preserved)
			if err != nil {
				t.Fatalf("applyPlatformSettingsDefaults: %v", err)
			}
			var got struct {
				EnableProviderUpdateChecks bool                      `json:"enableProviderUpdateChecks"`
				ProviderInstances          map[string]map[string]any `json:"providerInstances"`
			}
			if err := json.Unmarshal(gotBytes, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got.EnableProviderUpdateChecks {
				t.Fatal("expected enableProviderUpdateChecks=false")
			}
			if len(got.ProviderInstances) != len(tt.want) {
				t.Fatalf("providerInstances keys = %v, want %v", got.ProviderInstances, tt.want)
			}
			for id, wantAccess := range tt.want {
				if got.ProviderInstances[id]["usageAccess"] != wantAccess {
					t.Fatalf("provider %s usageAccess = %v, want %q", id, got.ProviderInstances[id]["usageAccess"], wantAccess)
				}
			}
		})
	}
}
