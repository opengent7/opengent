package capapply

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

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
	ledger, ledgerExisted, err := readManagedSkillLedger(ledgerPath)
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
					if hasDisabledSkill(disabled, name) {
						entry.PlatformOwnsGlobalDisable = false
					} else {
						disabled = addDisabledSkill(disabled, name)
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
						disabled = removeDisabledSkill(disabled, name)
						entry.PlatformOwnsGlobalDisable = false
					}
					entry.LastEffectiveMode = domain.ModeDefault
				case entry.LastEffectiveMode == domain.ModeDefault && st.EffectiveMode == domain.ModeOptional:
					if hasDisabledSkill(disabled, name) {
						entry.PlatformOwnsGlobalDisable = false
					} else {
						disabled = addDisabledSkill(disabled, name)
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
					disabled = removeDisabledSkill(disabled, name)
					entry.PlatformOwnsGlobalDisable = false
				} else if hasDisabledSkill(disabled, name) {
					entry.RestoreMemberGlobalDisableOnClear = true
					disabled = removeDisabledSkill(disabled, name)
				}
				v := true
				entry.LastMemberExplicit = &v
			}
			entry.LastEffectiveMode = st.EffectiveMode

		case st.MemberSet && !st.Enabled:
			if entry.LastMemberExplicit == nil || *entry.LastMemberExplicit {
				if !hasDisabledSkill(disabled, name) {
					disabled = addDisabledSkill(disabled, name)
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
					disabled = removeDisabledSkill(disabled, name)
					entry.PlatformOwnsGlobalDisable = false
				}
				if entry.RestoreMemberGlobalDisableOnClear {
					disabled = addDisabledSkill(disabled, name)
					entry.RestoreMemberGlobalDisableOnClear = false
				}
			} else {
				if entry.RestoreMemberGlobalDisableOnClear {
					disabled = addDisabledSkill(disabled, name)
					entry.PlatformOwnsGlobalDisable = false
					entry.RestoreMemberGlobalDisableOnClear = false
				} else if !hasDisabledSkill(disabled, name) {
					disabled = addDisabledSkill(disabled, name)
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
			disabled = removeDisabledSkill(disabled, entry.SkillName)
		}
		if entry.RestoreMemberGlobalDisableOnClear {
			disabled = addDisabledSkill(disabled, entry.SkillName)
		}
		delete(ledger, key)
	}

	if !slices.Equal(origDisabled, disabled) {
		if err := writeGlobalDisabledSkills(settingsPath, doc, disabled); err != nil {
			return err
		}
	}
	return writeManagedSkillLedger(ledgerPath, ledger)
}

func readManagedSkillLedger(path string) (map[string]managedSkillLedgerEntry, bool, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // Fixed ledger path under agent home.
	if errors.Is(err, os.ErrNotExist) {
		return map[string]managedSkillLedgerEntry{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]managedSkillLedgerEntry{}, true, nil
	}
	var out map[string]managedSkillLedgerEntry
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, true, fmt.Errorf("parse managed skills ledger: %w", err)
	}
	if out == nil {
		out = map[string]managedSkillLedgerEntry{}
	}
	return out, true, nil
}

func writeManagedSkillLedger(path string, ledger map[string]managedSkillLedgerEntry) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if ledger == nil {
		ledger = map[string]managedSkillLedgerEntry{}
	}
	raw, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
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

func hasDisabledSkill(list []string, name string) bool {
	target := strings.TrimSpace(name)
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), target) {
			return true
		}
	}
	return false
}

func addDisabledSkill(list []string, name string) []string {
	target := strings.TrimSpace(name)
	if target == "" || hasDisabledSkill(list, target) {
		return list
	}
	return append(slices.Clone(list), target)
}

func removeDisabledSkill(list []string, name string) []string {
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
