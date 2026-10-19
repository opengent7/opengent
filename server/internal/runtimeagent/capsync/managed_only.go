package capsync

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/capability/archive"
)

// RemoveUnmanagedSkills removes personal directories and links without following links
// outside the skill root. A link is managed only when its target carries our marker.
func RemoveUnmanagedSkills(e Env, root, agent string) error {
	// Reject links at every component below the trusted home, so a redirected
	// .claude/.agents directory cannot turn pruning into an external deletion.
	path := e.Home
	for _, component := range strings.Split(filepath.Clean(root), string(filepath.Separator)) {
		if component == ".." || component == "" {
			return errors.New("invalid skill root")
		}
		path = filepath.Join(path, component)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("skill root %s contains a non-directory component", root)
		}
	}
	entries, err := os.ReadDir(e.Path(root))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		path := filepath.Join(e.Path(root), entry.Name())
		if _, managed := readMarker(path); managed {
			continue
		}
		if err := archive.RemoveAll(path); err != nil {
			return fmt.Errorf("remove unmanaged skill %s: %w", entry.Name(), err)
		}
		e.Report.Removed = append(e.Report.Removed, agent+" skill "+entry.Name())
	}
	return nil
}

// DisableUnmanagedPlugins explicitly disables non-platform plugins in the native
// settings, retaining their cache and unrelated preferences. enabledKey is empty
// for boolean entries (Claude) and "enabled" for table entries (Codex). Installed
// includes plugins whose default enablement is not represented in the settings.
// Managed contains the IDs approved by the current platform plan; a marketplace
// suffix alone is not proof that a plugin is managed.
func DisableUnmanagedPlugins(e Env, rel, format, section, enabledKey, agent string, installed, managed []string) error {
	path := e.Path(rel)
	doc := map[string]any{}
	b, err := os.ReadFile(path) //nolint:gosec // Fixed agent config under its home.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(bytes.TrimSpace(b)) > 0 {
		if err := unmarshal(format, b, &doc); err != nil || doc == nil {
			return fmt.Errorf("invalid plugin settings in %s", rel)
		}
	}
	table, _ := doc[section].(map[string]any)
	if table == nil {
		table = map[string]any{}
	}
	for _, id := range installed {
		if _, ok := table[id]; !ok {
			table[id] = true
		}
	}
	var removed []string
	for _, id := range sortedNames(table) {
		if slices.Contains(managed, id) {
			continue
		}
		if enabledKey == "" {
			if table[id] == false {
				continue
			}
			table[id] = false
		} else {
			settings, _ := table[id].(map[string]any)
			if settings == nil {
				settings = map[string]any{}
			}
			if settings[enabledKey] == false {
				continue
			}
			settings[enabledKey] = false
			table[id] = settings
		}
		removed = append(removed, agent+" plugin "+id)
	}
	if len(removed) == 0 {
		return nil
	}
	doc[section] = table
	out, err := marshal(format, doc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := writeAtomic(path, out, 0o600); err != nil {
		return err
	}
	e.Report.Removed = append(e.Report.Removed, removed...)
	return nil
}
