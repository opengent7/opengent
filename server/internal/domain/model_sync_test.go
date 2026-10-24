package domain

import (
	"errors"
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
			name:   "empty list disables everything when disable_on_empty_list is on",
			in:     ModelSyncInput{AutoDisable: true, DisableOnEmpty: true, Entries: entries},
			result: ModelSyncResultOK, disable: []string{"mce_a", "mce_b", "mce_b2"},
		},
		{
			name:   "disable_on_empty_list needs auto disable",
			in:     ModelSyncInput{DisableOnEmpty: true, Entries: entries},
			result: ModelSyncResultOK,
		},
		{
			name:   "truncated list never disables, even with disable_on_empty_list",
			in:     ModelSyncInput{Upstream: []string{"model-a"}, Truncated: true, AutoDisable: true, DisableOnEmpty: true, Entries: entries},
			result: ModelSyncResultOK, skipped: ModelSyncSkipTruncated,
		},
		{
			name:   "failure never disables, even with disable_on_empty_list",
			in:     ModelSyncInput{ErrorClass: GatewayTestAuth, AutoDisable: true, DisableOnEmpty: true, Entries: entries},
			result: GatewayTestAuth,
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

func TestResolveModelSyncOptions(t *testing.T) {
	on, off := true, false
	both := ModelSyncOptions{DisableOnEmptyList: true, NotifyEmail: true}
	cases := []struct {
		name         string
		autoDisable  bool
		cur          ModelSyncOptions
		empty, email *bool
		mail         bool
		want         ModelSyncOptions
		field        string
		wantErr      error
	}{
		{name: "defaults stay off", autoDisable: true, mail: true},
		{name: "enable both", autoDisable: true, empty: &on, email: &on, mail: true, want: both},
		{name: "keep current when omitted", autoDisable: true, cur: both, mail: true, want: both},
		{name: "turn one off", autoDisable: true, cur: both, email: &off, mail: true, want: ModelSyncOptions{DisableOnEmptyList: true}},
		{name: "auto disable off clears both", cur: both, mail: true},
		{name: "explicit false without auto disable", empty: &off, email: &off},
		{name: "empty needs auto disable", empty: &on, field: "disable_on_empty_list", wantErr: ErrModelSyncNeedsAutoDisable},
		{name: "email needs auto disable", email: &on, mail: true, field: "notify_email", wantErr: ErrModelSyncNeedsAutoDisable},
		{name: "email needs mail", autoDisable: true, email: &on, field: "notify_email", wantErr: ErrModelSyncMailDisabled},
		{name: "stored email kept when mail is gone", autoDisable: true, cur: both, want: both},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, field, err := ResolveModelSyncOptions(tc.autoDisable, tc.cur, tc.empty, tc.email, tc.mail)
			if !errors.Is(err, tc.wantErr) || field != tc.field || (err == nil && got != tc.want) {
				t.Fatalf("got %+v %q %v", got, field, err)
			}
		})
	}
}
