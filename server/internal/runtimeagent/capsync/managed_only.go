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

func RemoveUnmanagedSkills(e Env, root, agent string) error {
	components := strings.Split(filepath.Clean(root), string(filepath.Separator))
	for _, component := range components {
		if component == ".." || component == "" {
			return errors.New("invalid skill root")
		}
	}
	targetDir := filepath.Clean(e.Path(root))
	if e.CleanedSkillRoots != nil && e.CleanedSkillRoots[targetDir] {
		return nil
	}
	path := e.Home
	for _, component := range components {
		path = filepath.Join(path, component)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if e.CleanedSkillRoots != nil {
				e.CleanedSkillRoots[targetDir] = true
			}
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("skill root %s contains a non-directory component", root)
		}
	}
	entries, err := os.ReadDir(targetDir)
	if errors.Is(err, os.ErrNotExist) {
		if e.CleanedSkillRoots != nil {
			e.CleanedSkillRoots[targetDir] = true
		}
		return nil
	}
	if err != nil {
		return err
	}
	store := filepath.Clean(e.Path(SkillStore))
	for _, entry := range entries {
		if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		entryPath := filepath.Join(targetDir, entry.Name())
		if entry.Type()&os.ModeSymlink != 0 && len(e.PreSyncedSkills) > 0 && e.PreSyncedSkills[entry.Name()] {
			if target, rerr := os.Readlink(entryPath); rerr == nil {
				if !filepath.IsAbs(target) {
					target = filepath.Join(targetDir, target)
				}
				if filepath.Clean(target) == filepath.Join(store, entry.Name()) {
					continue
				}
			}
		}
		if _, managed := readMarker(entryPath); managed {
			continue
		}
		if err := archive.RemoveAll(entryPath); err != nil {
			return fmt.Errorf("remove unmanaged skill %s: %w", entry.Name(), err)
		}
		e.Report.Removed = append(e.Report.Removed, agent+" skill "+entry.Name())
	}
	if e.CleanedSkillRoots != nil {
		e.CleanedSkillRoots[targetDir] = true
	}
	return nil
}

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
