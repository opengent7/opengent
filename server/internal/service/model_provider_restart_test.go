package service

import (
	"slices"
	"testing"
)

func TestProviderModelsEqual(t *testing.T) {
	a := []byte(`[{"slug":"gpt-5.4","name":"GPT-5.4"}]`)
	b := []byte(`[{"name":"GPT-5.4","slug":"gpt-5.4"}]`)
	c := []byte(`[{"slug":"gpt-5.4","name":"GPT-5.4"},{"slug":"gpt-5.3","name":"GPT-5.3"}]`)
	if !providerModelsEqual(a, b) {
		t.Fatal("expected structurally equal provider models to compare equal")
	}
	if providerModelsEqual(a, c) {
		t.Fatal("expected different provider models to compare not equal")
	}
}

func TestMergeModelRestartProjectScope(t *testing.T) {
	tests := []struct {
		name string
		a    []string
		b    []string
		want []string
	}{
		{name: "both empty means all projects", a: nil, b: nil, want: []string{}},
		{name: "left empty means all projects", a: []string{}, b: []string{"prj_1"}, want: []string{}},
		{name: "right empty means all projects", a: []string{"prj_1"}, b: nil, want: []string{}},
		{
			name: "union deduplicated and sorted",
			a:    []string{"prj_2", "prj_1"},
			b:    []string{"prj_1", "prj_3"},
			want: []string{"prj_1", "prj_2", "prj_3"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := mergeModelRestartProjectScope(tc.a, tc.b)
			if got == nil {
				t.Fatal("expected non-nil slice for sqlc text[] binding")
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("mergeModelRestartProjectScope(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}
