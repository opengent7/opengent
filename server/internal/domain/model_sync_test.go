package domain

import (
	"slices"
	"testing"
)

func TestPlanModelSync(t *testing.T) {
	entries := []ModelSyncEntry{
		{ID: "mce_a", BackendModel: "model-a", Enabled: true},
		{ID: "mce_b", BackendModel: "model-b", Enabled: true},
		{ID: "mce_b2", BackendModel: "model-b", Enabled: true},                                                 // 同一后端模型的另一条路由
		{ID: "mce_c", BackendModel: "model-c", Enabled: false},                                                 // 手工停用
		{ID: "mce_d", BackendModel: "model-d", Enabled: false, DisabledReason: CatalogDisabledUpstreamMissing}, // 曾被自动停用
	}
	cases := []struct {
		name       string
		in         ModelSyncInput
		result     string
		addable    []string
		disable    []string
		reappeared []string
		skipped    string
	}{
		{
			name:   "difference without auto disable",
			in:     ModelSyncInput{Upstream: []string{"model-x", "model-a", "model-b", "model-y", "model-x"}, Entries: entries},
			result: ModelSyncResultOK, addable: []string{"model-x", "model-y"},
		},
		{
			name:   "auto disable entries missing upstream",
			in:     ModelSyncInput{Upstream: []string{"model-a", "model-new"}, AutoDisable: true, Entries: entries},
			result: ModelSyncResultOK, addable: []string{"model-new"}, disable: []string{"mce_b", "mce_b2"},
		},
		{
			name:   "manually disabled entries stay as they are",
			in:     ModelSyncInput{Upstream: []string{"model-a", "model-b"}, AutoDisable: true, Entries: entries},
			result: ModelSyncResultOK,
		},
		{
			name:   "reappeared model is not enabled automatically",
			in:     ModelSyncInput{Upstream: []string{"model-a", "model-b", "model-d"}, AutoDisable: true, Entries: entries},
			result: ModelSyncResultOK, reappeared: []string{"mce_d"},
		},
		{
			name:   "failure changes nothing",
			in:     ModelSyncInput{ErrorClass: GatewayTestTimeout, AutoDisable: true, Entries: entries},
			result: GatewayTestTimeout,
		},
		{
			name:   "gateway unavailable",
			in:     ModelSyncInput{ErrorClass: ModelSyncResultGatewayUnavailable, AutoDisable: true, Entries: entries},
			result: ModelSyncResultGatewayUnavailable,
		},
		{
			name:   "unknown failure class",
			in:     ModelSyncInput{ErrorClass: "something_new", AutoDisable: true, Entries: entries},
			result: GatewayTestInternal,
		},
		{
			name:   "truncated list does not disable",
			in:     ModelSyncInput{Upstream: []string{"model-a"}, Truncated: true, AutoDisable: true, Entries: entries},
			result: ModelSyncResultOK, skipped: ModelSyncSkipTruncated,
		},
		{
			name:   "empty list does not disable",
			in:     ModelSyncInput{AutoDisable: true, Entries: entries},
			result: ModelSyncResultOK, skipped: ModelSyncSkipEmpty,
		},
		{
			name:   "empty catalog",
			in:     ModelSyncInput{Upstream: []string{"model-a"}, AutoDisable: true},
			result: ModelSyncResultOK, addable: []string{"model-a"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PlanModelSync(tc.in)
			if got.Result != tc.result || !slices.Equal(got.Addable, tc.addable) || !slices.Equal(got.Disable, tc.disable) ||
				!slices.Equal(got.Reappeared, tc.reappeared) || got.Skipped != tc.skipped {
				t.Fatalf("plan %+v", got)
			}
		})
	}
}

func TestValidateModelSync(t *testing.T) {
	for v, ok := range map[string]bool{"off": true, "on": true, "": false, "daily": false} {
		if err := ValidateModelSync(v); (err == nil) != ok {
			t.Fatalf("%q: %v", v, err)
		}
	}
}
