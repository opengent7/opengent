package oginit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func genModelList(g *proptest.Gen, allowEmpty bool) []string {
	minN := 1
	if allowEmpty {
		minN = 0
	}
	n := g.Int(minN, 6)
	out := make([]string, n)
	for i := range n {
		switch g.Int(0, 5) {
		case 0:
			out[i] = t3TextGenerationModel
		case 1:
			out[i] = "model-" + g.UTF8(1, 8)
		case 2:
			if i > 0 {
				// Intentional duplicate entry.
				out[i] = out[g.Int(0, i-1)]
				continue
			}
			out[i] = "route-" + g.AlphaNum(1, 6)
		default:
			out[i] = "route-" + g.AlphaNum(1, 8)
		}
	}
	return out
}

func genSelectionSlot(g *proptest.Gen, modelLists map[string][]string, providers []string) (present bool, val any) {
	switch g.Int(0, 7) {
	case 0:
		return false, nil
	case 1:
		return true, nil
	case 2:
		return true, "not-an-object-" + g.UTF8(0, 6)
	default:
		prov := proptest.OneOf(g, providers...)
		keyName := "instanceId"
		if g.Int(0, 3) == 0 {
			keyName = "provider"
		}
		models := modelLists[prov]
		var modelVal any
		switch g.Int(0, 4) {
		case 0:
			if len(models) > 0 {
				modelVal = proptest.OneOf(g, models...)
			} else {
				modelVal = "custom-" + g.UTF8(1, 6)
			}
		case 1:
			modelVal = "stale-" + g.AlphaNum(2, 8)
		case 2:
			modelVal = t3TextGenerationModel
		case 3:
			modelVal = ""
		default:
			modelVal = float64(g.Int(1, 99))
		}
		slot := map[string]any{
			keyName: prov,
			"model": modelVal,
		}
		if g.Bool() {
			slot["options"] = []any{map[string]any{"id": "reasoningEffort", "value": proptest.OneOf(g, "low", "medium", "high")}}
		}
		if g.Bool() {
			slot["extraFlag"] = g.Bool()
		}
		return true, slot
	}
}

func genArbitrarySettings(g *proptest.Gen, modelLists map[string][]string, providers []string) map[string]any {
	settings := map[string]any{}

	// Unrelated top-level keys (ASCII + Unicode + nested values).
	nExtra := g.Int(0, 5)
	for i := range nExtra {
		k := fmt.Sprintf("custom_%d_%s", i, g.AlphaNum(1, 4))
		switch g.Int(0, 4) {
		case 0:
			settings[k] = g.UTF8(0, 12)
		case 1:
			settings[k] = float64(g.Int(-100, 100))
		case 2:
			settings[k] = g.Bool()
		case 3:
			settings[k] = []any{g.UTF8(0, 6), float64(i)}
		default:
			settings[k] = map[string]any{"nested": g.UTF8(0, 8)}
		}
	}

	for _, field := range modelSelectionFields {
		if present, val := genSelectionSlot(g, modelLists, providers); present {
			settings[field] = val
		}
	}

	if g.Bool() {
		overrides := map[string]any{}
		nProj := g.Int(0, 3)
		for i := range nProj {
			projID := fmt.Sprintf("prj_%d", i)
			if g.Int(0, 5) == 0 {
				overrides[projID] = "non-object-override"
				continue
			}
			ps := map[string]any{
				"unrelatedProjectKey": g.UTF8(1, 8),
			}
			for _, field := range modelSelectionFields {
				if present, val := genSelectionSlot(g, modelLists, providers); present {
					ps[field] = val
				}
			}
			overrides[projID] = ps
		}
		settings["projectSettingsOverrides"] = overrides
	}

	return settings
}

func verifySelectionContainer(t *testing.T, scope string, orig, got map[string]any, modelLists map[string][]string, isTopLevel bool) {
	t.Helper()

	// 1. Every unrelated key in orig must be preserved unchanged in got.
	for k, origVal := range orig {
		if slices.Contains(modelSelectionFields[:], k) || (isTopLevel && k == "projectSettingsOverrides") {
			continue
		}
		gotVal, exists := got[k]
		if !exists || !reflect.DeepEqual(gotVal, origVal) {
			t.Fatalf("%s unrelated key %q altered: got=%#v want=%#v", scope, k, gotVal, origVal)
		}
	}

	// 2. Check all 4 model selection slots.
	for _, field := range modelSelectionFields {
		origRaw, origPresent := orig[field]
		gotRaw, gotPresent := got[field]

		if !origPresent {
			if isTopLevel && field == t3TextGenerationField {
				codexModels := modelLists[t3TextGenerationInstance]
				if len(codexModels) > 0 && !slices.Contains(codexModels, t3TextGenerationModel) {
					if !gotPresent {
						t.Fatalf("%s absent %s was not materialized for non-empty codex list %v", scope, field, codexModels)
					}
					sel, ok := gotRaw.(map[string]any)
					if !ok {
						t.Fatalf("%s materialized %s is not an object: %#v", scope, field, gotRaw)
					}
					gotModel, _ := sel["model"].(string)
					if gotModel != codexModels[0] || !slices.Contains(codexModels, gotModel) {
						t.Fatalf("%s materialized %s model=%q, want %q in %v", scope, field, gotModel, codexModels[0], codexModels)
					}
					continue
				}
			}
			if gotPresent {
				t.Fatalf("%s unexpectedly materialized absent field %s: %#v", scope, field, gotRaw)
			}
			continue
		}

		origSel, origIsObj := origRaw.(map[string]any)
		if !origIsObj {
			if !gotPresent || !reflect.DeepEqual(gotRaw, origRaw) {
				t.Fatalf("%s non-object slot %s changed: got=%#v want=%#v", scope, field, gotRaw, origRaw)
			}
			continue
		}
		gotSel, gotIsObj := gotRaw.(map[string]any)
		if !gotIsObj {
			t.Fatalf("%s object slot %s became non-object: %#v", scope, field, gotRaw)
		}

		// Preserve all non-"model" keys inside the selection object.
		for k, v := range origSel {
			if k == "model" {
				continue
			}
			if !reflect.DeepEqual(gotSel[k], v) {
				t.Fatalf("%s.%s[%q] altered: got=%#v want=%#v", scope, field, k, gotSel[k], v)
			}
		}

		instID, _ := origSel["instanceId"].(string)
		if instID == "" {
			instID, _ = origSel["provider"].(string)
		}
		delivered := modelLists[instID]
		if len(delivered) == 0 {
			if !reflect.DeepEqual(gotSel["model"], origSel["model"]) {
				t.Fatalf("%s.%s modified despite empty delivered list for %q: got=%#v want=%#v", scope, field, instID, gotSel["model"], origSel["model"])
			}
			continue
		}

		// Non-empty delivered list D:
		// (a) result model MUST be in D,
		// (b) already-valid original model in D MUST be preserved!
		gotModel, ok := gotSel["model"].(string)
		if !ok || !slices.Contains(delivered, gotModel) {
			t.Fatalf("%s.%s model=%#v not in delivered list %v", scope, field, gotSel["model"], delivered)
		}
		if origModel, ok := origSel["model"].(string); ok && slices.Contains(delivered, origModel) {
			if gotModel != origModel {
				t.Fatalf("%s.%s valid selection %q was overwritten with %q (delivered=%v)", scope, field, origModel, gotModel, delivered)
			}
		}
	}
}

func TestNormalizeModelSelectionsProp(t *testing.T) {
	t.Parallel()

	proptest.Check(t, 300, func(t *testing.T, g *proptest.Gen) {
		providers := []string{"codex", "claudeAgent", "other-" + g.AlphaNum(1, 4), "模型-" + g.AlphaNum(1, 3)}
		modelLists := map[string][]string{}
		for _, p := range providers {
			if g.Int(0, 3) != 0 {
				modelLists[p] = genModelList(g, true)
			}
		}

		origObj := genArbitrarySettings(g, modelLists, providers)
		origBytes, err := json.Marshal(origObj)
		if err != nil {
			t.Fatal(err)
		}

		out1, err := normalizeModelSelections(origBytes, modelLists)
		if err != nil {
			t.Fatalf("normalizeModelSelections failed: %v", err)
		}
		var gotObj map[string]any
		if err := json.Unmarshal(out1, &gotObj); err != nil {
			t.Fatalf("normalized output invalid JSON: %v", err)
		}

		verifySelectionContainer(t, "root", origObj, gotObj, modelLists, true)
		if origOv, ok := origObj["projectSettingsOverrides"].(map[string]any); ok {
			gotOv, ok := gotObj["projectSettingsOverrides"].(map[string]any)
			if !ok {
				t.Fatalf("projectSettingsOverrides lost or non-object: %#v", gotObj["projectSettingsOverrides"])
			}
			for pid, origProj := range origOv {
				origPM, isObj := origProj.(map[string]any)
				if !isObj {
					if !reflect.DeepEqual(gotOv[pid], origProj) {
						t.Fatalf("non-object project override %s altered: got=%#v want=%#v", pid, gotOv[pid], origProj)
					}
					continue
				}
				gotPM, ok := gotOv[pid].(map[string]any)
				if !ok {
					t.Fatalf("project override %s became non-object: %#v", pid, gotOv[pid])
				}
				verifySelectionContainer(t, "project."+pid, origPM, gotPM, modelLists, false)
			}
		}

		// Idempotence: apply(apply(s, D), D) == apply(s, D).
		out2, err := normalizeModelSelections(out1, modelLists)
		if err != nil {
			t.Fatalf("second normalizeModelSelections failed: %v", err)
		}
		if !bytes.Equal(out1, out2) {
			t.Fatalf("normalizeModelSelections not idempotent:\nfirst:\n%s\nsecond:\n%s", out1, out2)
		}
	})
}

func TestNormalizeModelSelectionsEmptyDeliveredListUntouchedProp(t *testing.T) {
	t.Parallel()

	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		providers := []string{"codex", "claudeAgent", "custom"}
		seedLists := map[string][]string{"codex": {"a", "b"}, "claudeAgent": {"c"}}
		origObj := genArbitrarySettings(g, seedLists, providers)
		origBytes, err := json.Marshal(origObj)
		if err != nil {
			t.Fatal(err)
		}

		var emptyLists map[string][]string
		switch g.Int(0, 2) {
		case 0:
			emptyLists = nil
		case 1:
			emptyLists = map[string][]string{}
		default:
			emptyLists = map[string][]string{"codex": {}, "claudeAgent": nil, "custom": {}}
		}

		out, err := normalizeModelSelections(origBytes, emptyLists)
		if err != nil {
			t.Fatalf("normalizeModelSelections with empty D failed: %v", err)
		}
		var before, after any
		if err := json.Unmarshal(origBytes, &before); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out, &after); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("empty delivered list mutated settings:\nbefore=%s\nafter=%s", origBytes, out)
		}
	})
}

func TestNormalizeModelSelectionsRejectsNonObjectJSONProp(t *testing.T) {
	t.Parallel()

	proptest.Check(t, 80, func(t *testing.T, g *proptest.Gen) {
		bad := proptest.OneOf(g,
			"null",
			"[]",
			"[1,2,3]",
			`"hello"`,
			"42",
			"true",
			"{invalid",
			"",
			g.AlphaNum(1, 16),
		)
		if _, err := normalizeModelSelections([]byte(bad), map[string][]string{"codex": {"m1"}}); err == nil {
			t.Fatalf("expected error for non-object JSON %q", bad)
		}
	})
}
