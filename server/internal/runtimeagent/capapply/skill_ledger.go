package capapply

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const (
	t3SettingsRelPath          = ".t3/userdata/settings.json"
	managedSkillsLedgerRelPath = ".t3/userdata/opengent-managed-skills.json"
)

type managedSkillLedgerEntry struct {
	SkillName                         string `json:"skillName"`
	WinningCapabilityID               string `json:"winningCapabilityID"`
	PlatformOwnsGlobalDisable         bool   `json:"platformOwnsGlobalDisable"`
	RestoreMemberGlobalDisableOnClear bool   `json:"restoreMemberGlobalDisableOnClear"`
	LastMemberExplicit                *bool  `json:"lastMemberExplicit"`
	LastEffectiveMode                 string `json:"lastEffectiveMode"`
}

func syncManagedSkillLedger(home string, states []capsync.ManagedSkillState) error {
	ledgerPath := filepath.Join(home, filepath.FromSlash(managedSkillsLedgerRelPath))
	ledger, ledgerRaw, ledgerExisted, err := readManagedSkillLedgerWithRaw(ledgerPath)
	if err != nil {
		if len(states) == 0 && (errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)) {
			return nil
		}
		return err
	}
	if len(states) == 0 && !ledgerExisted {
		return nil
	}

	settingsPath := filepath.Join(home, filepath.FromSlash(t3SettingsRelPath))
	doc, disabled, err := readGlobalDisabledSkills(settingsPath)
	if err != nil {
		return err
	}
	nextDisabled, changed := reconcileManagedSkillLedger(ledger, disabled, states)
	if changed {
		if err := writeGlobalDisabledSkills(settingsPath, doc, nextDisabled); err != nil {
			return err
		}
	}
	return writeManagedSkillLedgerIfChanged(ledgerPath, ledger, ledgerRaw, ledgerExisted)
}

func reconcileManagedSkillLedger(ledger map[string]managedSkillLedgerEntry, disabled []string, states []capsync.ManagedSkillState) ([]string, bool) {
	incoming := make(map[string]capsync.ManagedSkillState, len(states))
	incomingKeys := make([]string, 0, len(states))
	potentialAdds := 0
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
		if st.EffectiveMode == domain.ModeOptional || (st.MemberSet && !st.Enabled) {
			potentialAdds++
		}
	}
	slices.Sort(incomingKeys)

	disabledSet := newDisabledSkillSet(disabled, max(len(disabled), potentialAdds))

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
					entry.PlatformOwnsGlobalDisable = disabledSet.add(name)
				} else {
					entry.PlatformOwnsGlobalDisable = false
				}
				entry.LastEffectiveMode = st.EffectiveMode
			} else {
				switch {
				case entry.LastEffectiveMode == domain.ModeOptional && st.EffectiveMode == domain.ModeDefault:
					if entry.PlatformOwnsGlobalDisable {
						disabledSet.remove(name)
						entry.PlatformOwnsGlobalDisable = false
					}
					entry.LastEffectiveMode = domain.ModeDefault
				case entry.LastEffectiveMode == domain.ModeDefault && st.EffectiveMode == domain.ModeOptional:
					entry.PlatformOwnsGlobalDisable = disabledSet.add(name)
					entry.LastEffectiveMode = domain.ModeOptional
				default:
					entry.LastEffectiveMode = st.EffectiveMode
				}
			}

		case st.MemberSet && st.Enabled:
			if entry.LastMemberExplicit == nil || !*entry.LastMemberExplicit {
				if entry.PlatformOwnsGlobalDisable {
					disabledSet.remove(name)
					entry.PlatformOwnsGlobalDisable = false
				} else if disabledSet.remove(name) {
					entry.RestoreMemberGlobalDisableOnClear = true
				}
				v := true
				entry.LastMemberExplicit = &v
			}
			entry.LastEffectiveMode = st.EffectiveMode

		case st.MemberSet && !st.Enabled:
			if entry.LastMemberExplicit == nil || *entry.LastMemberExplicit {
				if disabledSet.add(name) {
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
					disabledSet.remove(name)
					entry.PlatformOwnsGlobalDisable = false
				}
				if entry.RestoreMemberGlobalDisableOnClear {
					disabledSet.add(name)
					entry.RestoreMemberGlobalDisableOnClear = false
				}
			} else {
				if entry.RestoreMemberGlobalDisableOnClear {
					disabledSet.add(name)
					entry.PlatformOwnsGlobalDisable = false
					entry.RestoreMemberGlobalDisableOnClear = false
				} else if disabledSet.add(name) {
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
	slices.Sort(removedKeys)
	for _, key := range removedKeys {
		entry := ledger[key]
		if entry.PlatformOwnsGlobalDisable {
			disabledSet.remove(entry.SkillName)
		}
		if entry.RestoreMemberGlobalDisableOnClear {
			disabledSet.add(entry.SkillName)
		}
		delete(ledger, key)
	}

	if !disabledSet.mutated {
		return disabled, false
	}
	nextDisabled := disabledSet.slice()
	return nextDisabled, !slices.Equal(disabled, nextDisabled)
}

func readManagedSkillLedger(path string) (map[string]managedSkillLedgerEntry, bool, error) {
	ledger, _, existed, err := readManagedSkillLedgerWithRaw(path)
	return ledger, existed, err
}

func readManagedSkillLedgerWithRaw(path string) (map[string]managedSkillLedgerEntry, []byte, bool, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // Fixed ledger path under agent home.
	if errors.Is(err, os.ErrNotExist) {
		return map[string]managedSkillLedgerEntry{}, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]managedSkillLedgerEntry{}, raw, true, nil
	}
	var out map[string]managedSkillLedgerEntry
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, raw, true, fmt.Errorf("parse managed skills ledger: %w", err)
	}
	if out == nil {
		out = map[string]managedSkillLedgerEntry{}
	}
	return out, raw, true, nil
}

func writeManagedSkillLedgerIfChanged(path string, ledger map[string]managedSkillLedgerEntry, existingRaw []byte, existed bool) error {
	if ledger == nil {
		ledger = map[string]managedSkillLedgerEntry{}
	}
	raw, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if existed && bytes.Equal(existingRaw, raw) && capsync.IsRegularFileWithMode(path, 0o600) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeAtomicSkillFile(path, raw, 0o600)
}

func readGlobalDisabledSkills(settingsPath string) (map[string]json.RawMessage, []string, error) {
	doc := map[string]json.RawMessage{}
	raw, err := os.ReadFile(settingsPath) //nolint:gosec // Fixed T3 settings path under agent home.
	if errors.Is(err, os.ErrNotExist) {
		return doc, []string{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return doc, []string{}, nil
	}
	cleaned := stripLenientJSON(trimmed)
	if err := json.Unmarshal(cleaned, &doc); err != nil {
		return nil, nil, fmt.Errorf("parse T3 settings.json: %w", err)
	}
	if doc == nil {
		return nil, nil, errors.New("T3 settings.json must be a JSON object")
	}
	disabled := []string{}
	if rawDisabled, ok := doc["disabledSkills"]; ok && len(bytes.TrimSpace(rawDisabled)) > 0 && !bytes.Equal(bytes.TrimSpace(rawDisabled), []byte("null")) {
		var list []string
		if err := json.Unmarshal(rawDisabled, &list); err != nil {
			return nil, nil, fmt.Errorf("parse T3 settings.json disabledSkills: %w", err)
		}
		if list != nil {
			disabled = list
		}
	}
	return doc, disabled, nil
}

func writeGlobalDisabledSkills(settingsPath string, doc map[string]json.RawMessage, disabled []string) error {
	if disabled == nil {
		disabled = []string{}
	}
	encodedList, err := json.Marshal(disabled)
	if err != nil {
		return err
	}
	doc["disabledSkills"] = encodedList
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		return err
	}
	return writeAtomicSkillFile(settingsPath, out, 0o600)
}

func writeAtomicSkillFile(dst string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(dst), ".og-skill-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

type disabledSkillEntry struct {
	raw  string
	next int
	dead bool
}

type disabledSkillSet struct {
	entries []disabledSkillEntry
	byKey   map[string]int
	alive   int
	mutated bool
}

func newDisabledSkillSet(initial []string, capHint int) disabledSkillSet {
	entries := make([]disabledSkillEntry, len(initial), max(len(initial), capHint))
	byKey := make(map[string]int, max(len(initial), capHint))
	for i, item := range initial {
		key := equalFoldKey(strings.TrimSpace(item))
		prev, exists := byKey[key]
		if !exists {
			prev = -1
		}
		entries[i] = disabledSkillEntry{raw: item, next: prev}
		byKey[key] = i
	}
	return disabledSkillSet{
		entries: entries,
		byKey:   byKey,
		alive:   len(initial),
	}
}

func (s *disabledSkillSet) add(name string) bool {
	target := strings.TrimSpace(name)
	if target == "" {
		return false
	}
	key := equalFoldKey(target)
	if _, ok := s.byKey[key]; ok {
		return false
	}
	idx := len(s.entries)
	s.entries = append(s.entries, disabledSkillEntry{raw: target, next: -1})
	s.byKey[key] = idx
	s.alive++
	s.mutated = true
	return true
}

func (s *disabledSkillSet) remove(name string) bool {
	key := equalFoldKey(strings.TrimSpace(name))
	head, ok := s.byKey[key]
	if !ok {
		return false
	}
	delete(s.byKey, key)
	for idx := head; idx >= 0; idx = s.entries[idx].next {
		s.entries[idx].dead = true
		s.alive--
	}
	s.mutated = true
	return true
}

func (s *disabledSkillSet) slice() []string {
	out := make([]string, 0, s.alive)
	for i := range s.entries {
		if !s.entries[i].dead {
			out = append(out, s.entries[i].raw)
		}
	}
	return out
}

func equalFoldKey(s string) string {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= utf8.RuneSelf {
			return equalFoldKeyUnicode(s)
		}
		if 'A' <= b && b <= 'Z' {
			hasUpper = true
		}
	}
	if !hasUpper {
		return s
	}
	buf := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		b := s[i]
		if 'A' <= b && b <= 'Z' {
			b += 'a' - 'A'
		}
		buf[i] = b
	}
	return string(buf)
}

func equalFoldKeyUnicode(s string) string {
	for i, r := range s {
		if r == utf8.RuneError {
			_, size := utf8.DecodeRuneInString(s[i:])
			if size == 1 {
				return equalFoldKeyUnicodeSlow(s, i)
			}
			continue
		}
		if canonicalFoldRune(r) != r {
			return equalFoldKeyUnicodeSlow(s, i)
		}
	}
	return s
}

func equalFoldKeyUnicodeSlow(s string, firstDiff int) string {
	var b strings.Builder
	b.Grow(len(s))
	b.WriteString(s[:firstDiff])
	for _, r := range s[firstDiff:] {
		b.WriteRune(canonicalFoldRune(r))
	}
	return b.String()
}

func canonicalFoldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}
	minR := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		if next < minR {
			minR = next
		}
	}
	if 'A' <= minR && minR <= 'Z' {
		return minR + ('a' - 'A')
	}
	return minR
}

func stripLenientJSON(src []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(src))
	inString := false
	escaped := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inString {
			buf.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			buf.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				i += 2
				for i < len(src) && src[i] != '\n' {
					i++
				}
				if i < len(src) {
					buf.WriteByte('\n')
				}
				continue
			}
			if src[i+1] == '*' {
				i += 2
				for i+1 < len(src) && (src[i] != '*' || src[i+1] != '/') {
					i++
				}
				i++
				continue
			}
		}
		buf.WriteByte(c)
	}
	raw := buf.Bytes()
	var out bytes.Buffer
	out.Grow(len(raw))
	inString = false
	escaped = false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inString {
			out.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\r' || raw[j] == '\n') {
				j++
			}
			if j < len(raw) && (raw[j] == '}' || raw[j] == ']') {
				continue
			}
		}
		out.WriteByte(c)
	}
	return out.Bytes()
}
