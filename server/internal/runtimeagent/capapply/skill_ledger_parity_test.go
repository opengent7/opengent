package capapply

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func reconcileManagedSkillLedgerRef(ledger map[string]managedSkillLedgerEntry, disabled []string, states []capsync.ManagedSkillState) ([]string, bool) {
	origDisabled := slices.Clone(disabled)

	incoming := make(map[string]capsync.ManagedSkillState, len(states))
	incomingKeys := make([]string, 0, len(states))
	for _, st := range states {
		name := strings.TrimSpace(st.SkillName)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, dup := incoming[key]; dup {
			continue
		}
		st.SkillName = name
		incoming[key] = st
		incomingKeys = append(incomingKeys, key)
	}
	sort.Strings(incomingKeys)

	for _, key := range incomingKeys {
		st := incoming[key]
		name := st.SkillName
		entry, existed := ledger[key]
		entry.SkillName = name
		entry.WinningCapabilityID = st.WinningCapabilityID

		switch {
		case !st.MemberSet && entry.LastMemberExplicit == nil:
			if !existed {
				if st.EffectiveMode == domain.ModeOptional {
					if hasDisabledSkillRef(disabled, name) {
						entry.PlatformOwnsGlobalDisable = false
					} else {
						disabled = addDisabledSkillRef(disabled, name)
						entry.PlatformOwnsGlobalDisable = true
					}
				} else {
					entry.PlatformOwnsGlobalDisable = false
				}
				entry.LastEffectiveMode = st.EffectiveMode
			} else {
				switch {
				case entry.LastEffectiveMode == domain.ModeOptional && st.EffectiveMode == domain.ModeDefault:
					if entry.PlatformOwnsGlobalDisable {
						disabled = removeDisabledSkillRef(disabled, name)
						entry.PlatformOwnsGlobalDisable = false
					}
					entry.LastEffectiveMode = domain.ModeDefault
				case entry.LastEffectiveMode == domain.ModeDefault && st.EffectiveMode == domain.ModeOptional:
					if hasDisabledSkillRef(disabled, name) {
						entry.PlatformOwnsGlobalDisable = false
					} else {
						disabled = addDisabledSkillRef(disabled, name)
						entry.PlatformOwnsGlobalDisable = true
					}
					entry.LastEffectiveMode = domain.ModeOptional
				default:
					entry.LastEffectiveMode = st.EffectiveMode
				}
			}

		case st.MemberSet && st.Enabled:
			if entry.LastMemberExplicit == nil || !*entry.LastMemberExplicit {
				if entry.PlatformOwnsGlobalDisable {
					disabled = removeDisabledSkillRef(disabled, name)
					entry.PlatformOwnsGlobalDisable = false
				} else if hasDisabledSkillRef(disabled, name) {
					entry.RestoreMemberGlobalDisableOnClear = true
					disabled = removeDisabledSkillRef(disabled, name)
				}
				v := true
				entry.LastMemberExplicit = &v
			}
			entry.LastEffectiveMode = st.EffectiveMode

		case st.MemberSet && !st.Enabled:
			if entry.LastMemberExplicit == nil || *entry.LastMemberExplicit {
				if !hasDisabledSkillRef(disabled, name) {
					disabled = addDisabledSkillRef(disabled, name)
					entry.PlatformOwnsGlobalDisable = true
				}
				v := false
				entry.LastMemberExplicit = &v
			}
			entry.LastEffectiveMode = st.EffectiveMode

		case !st.MemberSet && entry.LastMemberExplicit != nil:
			entry.LastMemberExplicit = nil
			entry.LastEffectiveMode = st.EffectiveMode
			if st.EffectiveMode == domain.ModeDefault {
				if entry.PlatformOwnsGlobalDisable {
					disabled = removeDisabledSkillRef(disabled, name)
					entry.PlatformOwnsGlobalDisable = false
				}
				if entry.RestoreMemberGlobalDisableOnClear {
					disabled = addDisabledSkillRef(disabled, name)
					entry.RestoreMemberGlobalDisableOnClear = false
				}
			} else {
				if entry.RestoreMemberGlobalDisableOnClear {
					disabled = addDisabledSkillRef(disabled, name)
					entry.PlatformOwnsGlobalDisable = false
					entry.RestoreMemberGlobalDisableOnClear = false
				} else if !hasDisabledSkillRef(disabled, name) {
					disabled = addDisabledSkillRef(disabled, name)
					entry.PlatformOwnsGlobalDisable = true
				}
			}
		}

		ledger[key] = entry
	}

	var removedKeys []string
	for key := range ledger {
		if _, ok := incoming[key]; !ok {
			removedKeys = append(removedKeys, key)
		}
	}
	sort.Strings(removedKeys)
	for _, key := range removedKeys {
		entry := ledger[key]
		if entry.PlatformOwnsGlobalDisable {
			disabled = removeDisabledSkillRef(disabled, entry.SkillName)
		}
		if entry.RestoreMemberGlobalDisableOnClear {
			disabled = addDisabledSkillRef(disabled, entry.SkillName)
		}
		delete(ledger, key)
	}

	return disabled, !slices.Equal(origDisabled, disabled)
}

func hasDisabledSkillRef(list []string, name string) bool {
	target := strings.TrimSpace(name)
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), target) {
			return true
		}
	}
	return false
}

func addDisabledSkillRef(list []string, name string) []string {
	target := strings.TrimSpace(name)
	if target == "" || hasDisabledSkillRef(list, target) {
		return list
	}
	return append(slices.Clone(list), target)
}

func removeDisabledSkillRef(list []string, name string) []string {
	target := strings.TrimSpace(name)
	out := make([]string, 0, len(list))
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), target) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func cloneLedgerMap(src map[string]managedSkillLedgerEntry) map[string]managedSkillLedgerEntry {
	dst := make(map[string]managedSkillLedgerEntry, len(src))
	maps.Copy(dst, src)
	for k, e := range dst {
		if e.LastMemberExplicit != nil {
			v := *e.LastMemberExplicit
			e.LastMemberExplicit = &v
			dst[k] = e
		}
	}
	return dst
}

func TestEqualFoldKeyExhaustiveUnicodeParity(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		sr := string(r)
		kr := equalFoldKey(sr)
		next := unicode.SimpleFold(r)
		for next != r {
			sn := string(next)
			if !strings.EqualFold(sr, sn) {
				t.Fatalf("stdlib mismatch for %U vs %U", r, next)
			}
			if kn := equalFoldKey(sn); kr != kn {
				t.Fatalf("equalFoldKey mismatch for equivalent runes %U (%q) vs %U (%q)", r, kr, next, kn)
			}
			next = unicode.SimpleFold(next)
		}
	}

	tricky := []string{
		"",
		"k", "K", "\u212a",
		"s", "S", "\u017f",
		"ss", "SS", "ß", "ẞ",
		"i", "I", "İ", "ı", "i\u0307",
		"σ", "Σ", "ς",
		"技能", "スキル", "한글",
		"\x80", "\x81", "\ufffd", "a\x80", "a\ufffd", "A\ufffd", "技能\x80", "技能\ufffd",
	}
	for _, a := range tricky {
		ka := equalFoldKey(a)
		for _, b := range tricky {
			want := strings.EqualFold(a, b)
			got := ka == equalFoldKey(b)
			if got != want {
				t.Fatalf("equalFoldKey(%q)==equalFoldKey(%q) = %v, want strings.EqualFold = %v (keys %q vs %q)",
					a, b, got, want, ka, equalFoldKey(b))
			}
		}
	}
}

func TestSkillLedgerBoundaryParity(t *testing.T) {
	bTrue := true
	bFalse := false

	cases := []struct {
		name     string
		ledger   map[string]managedSkillLedgerEntry
		disabled []string
		states   []capsync.ManagedSkillState
	}{
		{
			name:     "pre-existing duplicates preserved on no-op add and all removed on remove",
			ledger:   map[string]managedSkillLedgerEntry{},
			disabled: []string{"Review", " review ", "REVIEW", "other"},
			states: []capsync.ManagedSkillState{
				{WinningCapabilityID: "skl_1", SkillName: "review", EffectiveMode: domain.ModeOptional},
			},
		},
		{
			name: "pre-existing duplicates all removed on explicit enable and restored as single trimmed entry on clear",
			ledger: map[string]managedSkillLedgerEntry{
				"review": {SkillName: "review", PlatformOwnsGlobalDisable: false, LastEffectiveMode: domain.ModeOptional},
			},
			disabled: []string{"  Review  ", "other", "REVIEW"},
			states: []capsync.ManagedSkillState{
				{WinningCapabilityID: "skl_1", SkillName: "review", EffectiveMode: domain.ModeOptional, MemberSet: true, Enabled: true},
			},
		},
		{
			name:     "unicode Kelvin sign and long s fold-equivalence with distinct ToLower keys",
			ledger:   map[string]managedSkillLedgerEntry{},
			disabled: []string{"\u212a-skill", "  \u017f-skill  ", "ß-skill", "İ-skill"},
			states: []capsync.ManagedSkillState{
				{WinningCapabilityID: "skl_1", SkillName: "k-skill", EffectiveMode: domain.ModeOptional},
				{WinningCapabilityID: "skl_2", SkillName: "s-skill", EffectiveMode: domain.ModeOptional},
				{WinningCapabilityID: "skl_3", SkillName: "\u017f-skill", EffectiveMode: domain.ModeOptional, MemberSet: true, Enabled: true},
				{WinningCapabilityID: "skl_4", SkillName: "ss-skill", EffectiveMode: domain.ModeOptional},
				{WinningCapabilityID: "skl_5", SkillName: "i-skill", EffectiveMode: domain.ModeOptional},
				{WinningCapabilityID: "skl_6", SkillName: "İ-skill", EffectiveMode: domain.ModeOptional},
			},
		},
		{
			name: "removed ledger entry with empty/whitespace SkillName removes empty disabled entries",
			ledger: map[string]managedSkillLedgerEntry{
				"orphan-empty": {
					SkillName:                         "   ",
					PlatformOwnsGlobalDisable:         true,
					RestoreMemberGlobalDisableOnClear: true,
					LastEffectiveMode:                 domain.ModeOptional,
				},
			},
			disabled: []string{"", "   ", "keep-me"},
			states:   nil,
		},
		{
			name: "remove then re-add identical string keeps disabledChanged false",
			ledger: map[string]managedSkillLedgerEntry{
				"alpha": {
					SkillName:                         "alpha",
					PlatformOwnsGlobalDisable:         true,
					RestoreMemberGlobalDisableOnClear: true,
					LastMemberExplicit:                &bFalse,
					LastEffectiveMode:                 domain.ModeDefault,
				},
			},
			disabled: []string{"alpha"},
			states: []capsync.ManagedSkillState{
				{WinningCapabilityID: "skl_1", SkillName: "alpha", EffectiveMode: domain.ModeDefault},
			},
		},
		{
			name: "remove then re-add different casing marks disabledChanged true",
			ledger: map[string]managedSkillLedgerEntry{
				"alpha": {
					SkillName:                         "alpha",
					PlatformOwnsGlobalDisable:         true,
					RestoreMemberGlobalDisableOnClear: true,
					LastMemberExplicit:                &bTrue,
					LastEffectiveMode:                 domain.ModeDefault,
				},
			},
			disabled: []string{"ALPHA"},
			states: []capsync.ManagedSkillState{
				{WinningCapabilityID: "skl_1", SkillName: "alpha", EffectiveMode: domain.ModeDefault},
			},
		},
		{
			name:     "empty lists and whitespace-only incoming names",
			ledger:   map[string]managedSkillLedgerEntry{},
			disabled: []string{},
			states: []capsync.ManagedSkillState{
				{WinningCapabilityID: "skl_1", SkillName: "   ", EffectiveMode: domain.ModeOptional},
				{WinningCapabilityID: "skl_2", SkillName: "", EffectiveMode: domain.ModeDefault},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotLedger := cloneLedgerMap(tc.ledger)
			wantLedger := cloneLedgerMap(tc.ledger)
			gotDisabled, gotChanged := reconcileManagedSkillLedger(gotLedger, tc.disabled, tc.states)
			wantDisabled, wantChanged := reconcileManagedSkillLedgerRef(wantLedger, tc.disabled, tc.states)

			if gotChanged != wantChanged {
				t.Fatalf("changed mismatch: got=%v want=%v (gotDisabled=%#v wantDisabled=%#v)",
					gotChanged, wantChanged, gotDisabled, wantDisabled)
			}
			if !reflect.DeepEqual(gotDisabled, wantDisabled) {
				t.Fatalf("disabled mismatch:\n got: %#v\nwant: %#v", gotDisabled, wantDisabled)
			}
			if !reflect.DeepEqual(gotLedger, wantLedger) {
				t.Fatalf("ledger mismatch:\n got: %#v\nwant: %#v", gotLedger, wantLedger)
			}
		})
	}
}

func TestSkillLedgerRandomizedDifferentialParity(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x51c11, 0x1ed9e7)) //nolint:gosec // Deterministic seeded RNG for differential parity testing.

	namePool := []string{
		"review", "Review", "REVIEW", "  review  ",
		"deploy", "Deploy", "\tdeploy\n",
		"k-lint", "K-LINT", "\u212a-lint", " \u212a-LINT ",
		"s-fmt", "S-FMT", "\u017f-fmt", " \u017f-FMT ",
		"straße", "STRASSE", "STRAßE", "straẞe",
		"İ-check", "i-check", "I-check", "ı-check",
		"sigma-σ", "SIGMA-Σ", "sigma-ς",
		"代码审查", "  代码审查  ", "スキル", "한글스킬",
		"skill-a", "skill-b", "skill-c",
		"", "   ",
	}

	modes := []string{domain.ModeOptional, domain.ModeDefault}

	const trials = 600
	for trial := range trials {
		gotLedger := map[string]managedSkillLedgerEntry{}
		wantLedger := map[string]managedSkillLedgerEntry{}

		initLen := rng.IntN(14)
		curDisabled := make([]string, 0, initLen)
		for range initLen {
			curDisabled = append(curDisabled, namePool[rng.IntN(len(namePool))])
		}

		seedLedgerN := rng.IntN(6)
		for range seedLedgerN {
			rawName := namePool[rng.IntN(len(namePool))]
			key := strings.ToLower(strings.TrimSpace(rawName))
			if key == "" {
				key = fmt.Sprintf("orphan-%d", rng.IntN(3))
			}
			var explicit *bool
			switch rng.IntN(3) {
			case 1:
				v := true
				explicit = &v
			case 2:
				v := false
				explicit = &v
			}
			entry := managedSkillLedgerEntry{
				SkillName:                         rawName,
				WinningCapabilityID:               fmt.Sprintf("skl_seed_%d", rng.IntN(5)),
				PlatformOwnsGlobalDisable:         rng.IntN(2) == 0,
				RestoreMemberGlobalDisableOnClear: rng.IntN(2) == 0,
				LastMemberExplicit:                explicit,
				LastEffectiveMode:                 modes[rng.IntN(len(modes))],
			}
			gotLedger[key] = entry
			wantLedger[key] = entry
		}
		wantLedger = cloneLedgerMap(wantLedger)

		rounds := 1 + rng.IntN(4)
		for round := range rounds {
			nStates := rng.IntN(18)
			states := make([]capsync.ManagedSkillState, 0, nStates)
			for i := range nStates {
				memberSet := rng.IntN(3) == 0
				mode := modes[rng.IntN(len(modes))]
				enabled := mode == domain.ModeDefault
				if memberSet {
					enabled = rng.IntN(2) == 0
				}
				states = append(states, capsync.ManagedSkillState{
					WinningCapabilityID: fmt.Sprintf("skl_%d_%d", round, i),
					SkillName:           namePool[rng.IntN(len(namePool))],
					EffectiveMode:       mode,
					MemberSet:           memberSet,
					Enabled:             enabled,
				})
			}

			inputDisabled := slices.Clone(curDisabled)
			gotDisabled, gotChanged := reconcileManagedSkillLedger(gotLedger, inputDisabled, states)
			wantDisabled, wantChanged := reconcileManagedSkillLedgerRef(wantLedger, inputDisabled, states)

			if gotChanged != wantChanged {
				t.Fatalf("trial %d round %d: changed mismatch got=%v want=%v\ngotDisabled=%#v\nwantDisabled=%#v\nstates=%+v",
					trial, round, gotChanged, wantChanged, gotDisabled, wantDisabled, states)
			}
			if !reflect.DeepEqual(gotDisabled, wantDisabled) {
				t.Fatalf("trial %d round %d: disabled mismatch:\n got: %#v\nwant: %#v\ninputDisabled=%#v\nstates=%+v",
					trial, round, gotDisabled, wantDisabled, inputDisabled, states)
			}
			if !reflect.DeepEqual(gotLedger, wantLedger) {
				t.Fatalf("trial %d round %d: ledger mismatch:\n got: %#v\nwant: %#v\nstates=%+v",
					trial, round, gotLedger, wantLedger, states)
			}
			if !reflect.DeepEqual(inputDisabled, curDisabled) {
				t.Fatalf("trial %d round %d: input disabled slice was mutated", trial, round)
			}

			curDisabled = gotDisabled
			if rng.IntN(4) == 0 {
				if rng.IntN(2) == 0 && len(curDisabled) > 0 {
					idx := rng.IntN(len(curDisabled))
					curDisabled = slices.Delete(curDisabled, idx, idx+1)
				} else {
					curDisabled = append(curDisabled, namePool[rng.IntN(len(namePool))])
				}
			}
		}
	}
}
