package oginit

import (
	"encoding/json"
	"testing"
)

func TestNormalizeModelSelections(t *testing.T) {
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
