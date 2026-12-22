package capapply

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func readSettingsJSON(t *testing.T, home string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(home, filepath.FromSlash(t3SettingsRelPath))) //nolint:gosec // Isolated test temp dir.
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse settings.json: %v", err)
	}
	return doc
}

func readDisabledSkills(t *testing.T, home string) []string {
	t.Helper()
	doc := readSettingsJSON(t, home)
	raw, ok := doc["disabledSkills"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, it := range raw {
		out = append(out, it.(string))
	}
	return out
}

func readLedger(t *testing.T, home string) map[string]managedSkillLedgerEntry {
	t.Helper()
	m, _, err := readManagedSkillLedger(filepath.Join(home, filepath.FromSlash(managedSkillsLedgerRelPath)))
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	return m
}

func writeSettingsRaw(t *testing.T, home, content string) {
	t.Helper()
	p := filepath.Join(home, filepath.FromSlash(t3SettingsRelPath))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSkillLedgerNeverTouchesProjectSettingsOverrides(t *testing.T) {
	home := t.TempDir()
	initial := `{
  "theme": "dark",
  "disabledSkills": ["personal-off"],
  "projectSettingsOverrides": {
    "prj_1": {
      "disabledSkills": {
        "review": true,
        "deploy": false
      }
    }
  }
}`
	writeSettingsRaw(t, home, initial)

	states := []capsync.ManagedSkillState{
		{WinningCapabilityID: "skl_1", SkillName: "review", EffectiveMode: domain.ModeOptional, Enabled: false},
		{WinningCapabilityID: "skl_2", SkillName: "deploy", EffectiveMode: domain.ModeDefault, MemberSet: true, Enabled: false},
	}
	rep := Apply(context.Background(), home, capsync.Plan{ManagedSkillStates: states}, noRunner{})
	if len(rep.Failures) > 0 {
		t.Fatalf("Apply failures: %v", rep.Failures)
	}

	got := readDisabledSkills(t, home)
	if !slices.Equal(got, []string{"personal-off", "deploy", "review"}) {
		t.Fatalf("global disabledSkills = %v", got)
	}

	doc := readSettingsJSON(t, home)
	overrides := doc["projectSettingsOverrides"].(map[string]any)["prj_1"].(map[string]any)["disabledSkills"].(map[string]any)
	if overrides["review"] != true || overrides["deploy"] != false || len(overrides) != 2 {
		t.Fatalf("projectSettingsOverrides.disabledSkills was mutated: %#v", overrides)
	}
	if doc["theme"] != "dark" {
		t.Fatalf("unrelated settings key mutated: %#v", doc["theme"])
	}

	rep = Apply(context.Background(), home, capsync.Plan{ManagedSkillStates: nil}, noRunner{})
	if len(rep.Failures) > 0 {
		t.Fatalf("Apply removal failures: %v", rep.Failures)
	}
	gotAfter := readDisabledSkills(t, home)
	if !slices.Equal(gotAfter, []string{"personal-off"}) {
		t.Fatalf("after removal global disabledSkills = %v, want [personal-off]", gotAfter)
	}
	docAfter := readSettingsJSON(t, home)
	overridesAfter := docAfter["projectSettingsOverrides"].(map[string]any)["prj_1"].(map[string]any)["disabledSkills"].(map[string]any)
	if overridesAfter["review"] != true || overridesAfter["deploy"] != false {
		t.Fatalf("projectSettingsOverrides.disabledSkills mutated after removal: %#v", overridesAfter)
	}
}

func TestSkillLedgerOptionalDefaultWinnerTransitions(t *testing.T) {
	t.Run("optional tenant A + default project B -> remove B falls back to optional A -> remove A", func(t *testing.T) {
		home := t.TempDir()

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_proj_B", SkillName: "Review", EffectiveMode: domain.ModeDefault, Enabled: true},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(t3SettingsRelPath))); !os.IsNotExist(err) {
			t.Fatalf("default skill without existing disable should not create settings.json, err=%v", err)
		}
		if l := readLedger(t, home)["review"]; l.PlatformOwnsGlobalDisable || l.LastEffectiveMode != domain.ModeDefault {
			t.Fatalf("unexpected ledger after default B: %+v", l)
		}

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_tenant_A", SkillName: "review", EffectiveMode: domain.ModeOptional, Enabled: false},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"review"}) {
			t.Fatalf("fallback to optional A must disable review: %v", got)
		}
		if l := readLedger(t, home)["review"]; !l.PlatformOwnsGlobalDisable || l.WinningCapabilityID != "skl_tenant_A" {
			t.Fatalf("unexpected ledger after fallback to A: %+v", l)
		}

		if err := syncManagedSkillLedger(home, nil); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); len(got) != 0 {
			t.Fatalf("removing final A must remove platform-owned disable: %v", got)
		}
		if len(readLedger(t, home)) != 0 {
			t.Fatalf("ledger must be empty after removal: %+v", readLedger(t, home))
		}
	})

	t.Run("default tenant A + optional project B -> remove B falls back to default A -> remove A", func(t *testing.T) {
		home := t.TempDir()

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_proj_B", SkillName: "review", EffectiveMode: domain.ModeOptional, Enabled: false},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"review"}) {
			t.Fatalf("optional B must add global disable: %v", got)
		}

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_tenant_A", SkillName: "Review", EffectiveMode: domain.ModeDefault, Enabled: true},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); len(got) != 0 {
			t.Fatalf("fallback to default A must clear platform-owned disable: %v", got)
		}
		if l := readLedger(t, home)["review"]; l.PlatformOwnsGlobalDisable || l.LastEffectiveMode != domain.ModeDefault {
			t.Fatalf("unexpected ledger after fallback to default A: %+v", l)
		}

		if err := syncManagedSkillLedger(home, nil); err != nil {
			t.Fatal(err)
		}
		if len(readLedger(t, home)) != 0 {
			t.Fatalf("ledger must be empty after final removal")
		}
	})

	t.Run("same state re-sync preserves member T3 UI toggle", func(t *testing.T) {
		home := t.TempDir()
		st := []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_opt", SkillName: "review", EffectiveMode: domain.ModeOptional, Enabled: false},
		}
		if err := syncManagedSkillLedger(home, st); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"review"}) {
			t.Fatalf("initial optional disable: %v", got)
		}
		writeSettingsRaw(t, home, `{"disabledSkills":[]}`)
		if err := syncManagedSkillLedger(home, st); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); len(got) != 0 {
			t.Fatalf("same-state re-sync must preserve member UI enable: %v", got)
		}
	})
}

func TestSkillLedgerExplicitOverrideAndPersonalOwnershipPreservation(t *testing.T) {
	t.Run("member personal disable preserved across explicit enable -> explicit disable -> clear -> remove", func(t *testing.T) {
		home := t.TempDir()
		writeSettingsRaw(t, home, `{"disabledSkills":["Review"]}`)

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "review", EffectiveMode: domain.ModeOptional, Enabled: false},
		}); err != nil {
			t.Fatal(err)
		}
		if l := readLedger(t, home)["review"]; l.PlatformOwnsGlobalDisable {
			t.Fatalf("must NOT claim ownership of member's existing personal disable: %+v", l)
		}

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "review", EffectiveMode: domain.ModeOptional, MemberSet: true, Enabled: true},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); len(got) != 0 {
			t.Fatalf("explicit enable must temporarily remove personal disable: %v", got)
		}
		if l := readLedger(t, home)["review"]; !l.RestoreMemberGlobalDisableOnClear || l.PlatformOwnsGlobalDisable || l.LastMemberExplicit == nil || !*l.LastMemberExplicit {
			t.Fatalf("expected restore flag set after explicit enable: %+v", l)
		}

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "review", EffectiveMode: domain.ModeOptional, MemberSet: true, Enabled: false},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"review"}) {
			t.Fatalf("explicit disable must re-add disabled skill: %v", got)
		}

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "review", EffectiveMode: domain.ModeOptional, MemberSet: false, Enabled: false},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"review"}) {
			t.Fatalf("clearing override on optional must keep skill disabled: %v", got)
		}
		if l := readLedger(t, home)["review"]; l.PlatformOwnsGlobalDisable || l.RestoreMemberGlobalDisableOnClear || l.LastMemberExplicit != nil {
			t.Fatalf("clearing override must return ownership to member (platformOwns=false): %+v", l)
		}

		if err := syncManagedSkillLedger(home, nil); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"review"}) {
			t.Fatalf("final removal must preserve member's personal disable: %v", got)
		}
	})

	t.Run("optional fallback on explicit clear never usurps member UI disable (else if !isDisabled)", func(t *testing.T) {
		home := t.TempDir()

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "lint", EffectiveMode: domain.ModeDefault, MemberSet: true, Enabled: true},
		}); err != nil {
			t.Fatal(err)
		}
		writeSettingsRaw(t, home, `{"disabledSkills":["lint"]}`)

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "lint", EffectiveMode: domain.ModeOptional, MemberSet: false, Enabled: false},
		}); err != nil {
			t.Fatal(err)
		}
		l := readLedger(t, home)["lint"]
		if l.PlatformOwnsGlobalDisable {
			t.Fatalf("optional fallback when already disabled must NEVER usurp personal disable ownership: %+v", l)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"lint"}) {
			t.Fatalf("disabledSkills = %v, want [lint]", got)
		}

		if err := syncManagedSkillLedger(home, nil); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"lint"}) {
			t.Fatalf("final removal must preserve member's UI disable: %v", got)
		}
	})

	t.Run("default fallback on explicit clear removes platform disable and restores member disable", func(t *testing.T) {
		home := t.TempDir()
		writeSettingsRaw(t, home, `{"disabledSkills":["sec-check"]}`)

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "sec-check", EffectiveMode: domain.ModeDefault, MemberSet: true, Enabled: true},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); len(got) != 0 {
			t.Fatalf("explicit enable should clear disable: %v", got)
		}

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "sec-check", EffectiveMode: domain.ModeDefault, MemberSet: false, Enabled: true},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"sec-check"}) {
			t.Fatalf("clearing explicit enable must restore member's original personal disable: %v", got)
		}
		if l := readLedger(t, home)["sec-check"]; l.PlatformOwnsGlobalDisable || l.RestoreMemberGlobalDisableOnClear {
			t.Fatalf("flags should be reset after restore: %+v", l)
		}
	})

	t.Run("explicit disable without prior personal disable cleared on default mode removes disable", func(t *testing.T) {
		home := t.TempDir()

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "fmt", EffectiveMode: domain.ModeDefault, MemberSet: true, Enabled: false},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"fmt"}) {
			t.Fatalf("explicit disable must add fmt: %v", got)
		}
		if !readLedger(t, home)["fmt"].PlatformOwnsGlobalDisable {
			t.Fatal("expected platform to own explicit disable")
		}

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "fmt", EffectiveMode: domain.ModeDefault, MemberSet: false, Enabled: true},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); len(got) != 0 {
			t.Fatalf("clearing explicit disable on default mode must remove platform disable: %v", got)
		}
	})

	t.Run("final removal while explicit enable had stashed personal disable restores personal disable", func(t *testing.T) {
		home := t.TempDir()
		writeSettingsRaw(t, home, `{"disabledSkills":["custom"]}`)

		if err := syncManagedSkillLedger(home, []capsync.ManagedSkillState{
			{WinningCapabilityID: "skl_1", SkillName: "custom", EffectiveMode: domain.ModeOptional, MemberSet: true, Enabled: true},
		}); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); len(got) != 0 {
			t.Fatalf("expected enabled during explicit override: %v", got)
		}

		if err := syncManagedSkillLedger(home, nil); err != nil {
			t.Fatal(err)
		}
		if got := readDisabledSkills(t, home); !slices.Equal(got, []string{"custom"}) {
			t.Fatalf("removing skill while explicit override had stashed personal disable must restore it: %v", got)
		}
	})
}
