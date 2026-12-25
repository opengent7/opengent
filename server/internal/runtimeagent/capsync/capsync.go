package capsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/opengent7/opengent/server/internal/capability/archive"
)

type ManagedSkillState struct {
	WinningCapabilityID string `json:"winning_capability_id"`
	SkillName           string `json:"skill_name"`
	EffectiveMode       string `json:"effective_mode"`
	MemberSet           bool   `json:"member_set,omitempty"`
	Enabled             bool   `json:"enabled"`
}

type Plan struct {
	ManagedOnly        bool                `json:"managed_only,omitempty"`
	Revision           int64               `json:"revision,omitempty"`
	Skills             []Skill             `json:"skills"`
	ManagedSkillStates []ManagedSkillState `json:"managed_skill_states,omitempty"`
	MCP                []MCP               `json:"mcp"`
	Plugins            []Plugin            `json:"plugins"`
	Instructions       []Instruction       `json:"instructions,omitempty"`
	Subagents          []Subagent          `json:"subagents,omitempty"`
	CodexProvider      *CodexProvider      `json:"codex_provider,omitempty"`
}

type Instruction struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Agents  []string `json:"agents,omitempty"`
	Content string   `json:"content"`
	Version int32    `json:"version,omitempty"`
}

type Subagent struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Model       string   `json:"model,omitempty"`
	Effort      string   `json:"effort,omitempty"`
	Tools       []string `json:"tools,omitempty"`
	Prompt      string   `json:"prompt"`
	Agents      []string `json:"agents,omitempty"`
	Version     int32    `json:"version,omitempty"`
}

type Skill struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Agents []string `json:"agents,omitempty"`
	Tag    string   `json:"tag"`
	Zip    []byte   `json:"zip"`
}

type Value struct {
	Literal string `json:"literal,omitempty"`
	Var     string `json:"var,omitempty"`
}

type MCP struct {
	ID            string           `json:"id"`
	TenantID      string           `json:"tenant_id,omitempty"`
	ProjectID     string           `json:"project_id,omitempty"`
	Name          string           `json:"name"`
	Agents        []string         `json:"agents,omitempty"`
	Kind          string           `json:"kind"`
	Delivery      string           `json:"delivery,omitempty"`
	Command       string           `json:"command,omitempty"`
	Args          []string         `json:"args,omitempty"`
	Env           map[string]Value `json:"env,omitempty"`
	URL           string           `json:"url,omitempty"`
	Transport     string           `json:"transport,omitempty"`
	Headers       map[string]Value `json:"headers,omitempty"`
	DisabledTools []string         `json:"disabled_tools,omitempty"`
	Version       int32            `json:"version,omitempty"`
}

const (
	MCPDeliveryNative  = "native"
	MCPDeliveryT3      = "t3"
	MCPDeliveryBlocked = "blocked"
)

func NormalizeMCPToolToken(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

type Plugin struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Agent string `json:"agent"`
	Tag   string `json:"tag"`
	Zip   []byte `json:"zip"`
}

type CodexProvider struct {
	Model   string `json:"model,omitempty"`
	BaseURL string `json:"base_url"`
	EnvKey  string `json:"env_key"`
}

func For[T interface{ agents() []string }](items []T, agent string) []T {
	var out []T
	for _, it := range items {
		if a := it.agents(); len(a) == 0 || slices.Contains(a, agent) {
			out = append(out, it)
		}
	}
	return out
}

func (s Skill) agents() []string       { return s.Agents }
func (m MCP) agents() []string         { return m.Agents }
func (i Instruction) agents() []string { return i.Agents }
func (a Subagent) agents() []string    { return a.Agents }

type Report struct {
	Removed  []string `json:"removed,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Failures []string `json:"failures,omitempty"`
}

func (r *Report) Warn(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

func (r *Report) Fail(format string, args ...any) {
	r.Failures = append(r.Failures, fmt.Sprintf(format, args...))
}

type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	Has(name string) bool
}

type ExecRunner struct{ Dir string }

func (r ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // 固定的 Agent 命令，参数来自平台计划
	cmd.Dir = r.Dir
	cmd.WaitDelay = 5 * time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}

func (ExecRunner) Has(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

type Env struct {
	Home            string
	Runner          Runner
	Report          *Report
	PreSyncedSkills map[string]bool
}

func (e Env) Path(rel string) string { return filepath.Join(e.Home, filepath.FromSlash(rel)) }

const StateDir = ".opengent/state"

const MarkerFile = ".opengent-managed.json"

type marker struct {
	Source    string `json:"source"`
	ID        string `json:"id"`
	Tag       string `json:"tag"`
	ZipSHA256 string `json:"zip_sha256,omitempty"`
}

const maxManifestCacheEntries = 512

type manifestEntry struct {
	sha256 [sha256.Size]byte
	perm   os.FileMode
}

func expectedFilePerm(exec bool) os.FileMode {
	if exec {
		return 0o555
	}
	return 0o444
}

var (
	skillManifestMu    sync.RWMutex
	skillManifestCache = map[[sha256.Size]byte]map[string]manifestEntry{}

	pluginManifestMu    sync.RWMutex
	pluginManifestCache = map[pluginManifestKey]map[string]manifestEntry{}
)

type pluginManifestKey struct {
	zipSHA256      [sha256.Size]byte
	pluginManifest string
	tag            string
}

func hashArchiveFiles(files archive.Files) map[string]manifestEntry {
	manifest := make(map[string]manifestEntry, len(files))
	for rel, f := range files {
		manifest[rel] = manifestEntry{
			sha256: sha256.Sum256(f.Data),
			perm:   expectedFilePerm(f.Exec),
		}
	}
	return manifest
}

func cacheSkillManifest(zipSum [sha256.Size]byte, manifest map[string]manifestEntry) {
	skillManifestMu.Lock()
	if len(skillManifestCache) >= maxManifestCacheEntries {
		clear(skillManifestCache)
	}
	skillManifestCache[zipSum] = manifest
	skillManifestMu.Unlock()
}

func expectedSkillManifest(zipBytes []byte) ([sha256.Size]byte, map[string]manifestEntry, archive.Files, error) {
	zipSum := sha256.Sum256(zipBytes)
	skillManifestMu.RLock()
	cached, ok := skillManifestCache[zipSum]
	skillManifestMu.RUnlock()
	if ok {
		return zipSum, cached, nil, nil
	}
	files, err := archive.FromZip(zipBytes)
	if err != nil {
		return zipSum, nil, nil, err
	}
	manifest := hashArchiveFiles(files)
	cacheSkillManifest(zipSum, manifest)
	return zipSum, manifest, files, nil
}

func cachePluginManifest(key pluginManifestKey, manifest map[string]manifestEntry) {
	pluginManifestMu.Lock()
	if len(pluginManifestCache) >= maxManifestCacheEntries {
		clear(pluginManifestCache)
	}
	pluginManifestCache[key] = manifest
	pluginManifestMu.Unlock()
}

func buildPluginFiles(mk Marketplace, p Plugin) (archive.Files, [sha256.Size]byte, error) {
	zipSum := sha256.Sum256(p.Zip)
	files, err := archive.FromZip(p.Zip)
	if err != nil {
		return nil, zipSum, err
	}
	manifest := map[string]any{}
	f, has := files[mk.PluginManifest]
	if !has || json.Unmarshal(f.Data, &manifest) != nil || manifest == nil {
		return nil, zipSum, fmt.Errorf("missing or invalid %s", mk.PluginManifest)
	}
	manifest["version"] = p.Tag
	b, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, zipSum, err
	}
	files[mk.PluginManifest] = archive.File{Data: b}
	return files, zipSum, nil
}

func expectedPluginManifest(mk Marketplace, p Plugin) (map[string]manifestEntry, error) {
	zipSum := sha256.Sum256(p.Zip)
	key := pluginManifestKey{zipSHA256: zipSum, pluginManifest: mk.PluginManifest, tag: p.Tag}
	pluginManifestMu.RLock()
	cached, ok := pluginManifestCache[key]
	pluginManifestMu.RUnlock()
	if ok {
		return cached, nil
	}
	files, _, err := buildPluginFiles(mk, p)
	if err != nil {
		return nil, err
	}
	manifest := hashArchiveFiles(files)
	cachePluginManifest(key, manifest)
	return manifest, nil
}

const SkillStore = ".opengent/skills"

func SyncSkills(e Env, agentRoot string, linked, all []Skill) error {
	verified := e.PreSyncedSkills
	if verified == nil {
		var err error
		verified, err = SyncSkillDirs(e, SkillStore, all)
		if err != nil {
			return err
		}
	}
	return linkSkills(e, agentRoot, linked, verified)
}

func linkSkills(e Env, root string, skills []Skill, verified map[string]bool) error {
	dir := e.Path(root)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // Agent 需要读取 Skill 目录
		return err
	}
	store := e.Path(SkillStore)
	want := map[string]bool{}
	for _, s := range skills {
		if !verified[s.Name] {
			continue
		}
		if fi, err := os.Lstat(filepath.Join(store, s.Name)); err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.IsDir() {
			want[s.Name] = true
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, d := range entries {
		p := filepath.Join(dir, d.Name())
		isLink := d.Type()&os.ModeSymlink != 0
		managed := false
		exactTarget := false
		if isLink {
			if target, err := os.Readlink(p); err == nil {
				if !filepath.IsAbs(target) {
					target = filepath.Join(dir, target)
				}
				cleanTarget := filepath.Clean(target)
				managed = filepath.Dir(cleanTarget) == store
				exactTarget = cleanTarget == filepath.Join(store, d.Name())
			}
		} else if _, ok := readMarker(p); ok && d.IsDir() {
			managed = true
		}
		switch {
		case managed && (!want[d.Name()] || !isLink || !exactTarget):
			if err := archive.RemoveAll(p); err != nil {
				return err
			}
		case managed:
			delete(want, d.Name())
		case want[d.Name()]:
			e.Report.Warn("skill %s: %s/%s already exists and is not managed by OpenGent; skipped", d.Name(), root, d.Name())
			delete(want, d.Name())
		}
	}
	for name := range want {
		rel, err := filepath.Rel(dir, filepath.Join(store, name))
		if err != nil {
			return err
		}
		if err := os.Symlink(rel, filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("link skill %s: %w", name, err)
		}
	}
	return nil
}

func SyncSkillDirs(e Env, root string, skills []Skill) (map[string]bool, error) {
	dir := e.Path(root)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // Agent 需要读取 Skill 目录
		return nil, err
	}
	want := make(map[string]Skill, len(skills))
	for _, s := range skills {
		want[s.Name] = s
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	current := map[string]marker{}
	for _, d := range entries {
		if !d.IsDir() {
			if _, wanted := want[d.Name()]; wanted {
				e.Report.Warn("skill %s: %s/%s already exists and is not managed by OpenGent; skipped", d.Name(), root, d.Name())
				delete(want, d.Name())
			}
			continue
		}
		if m, ok := readMarker(filepath.Join(dir, d.Name())); ok {
			current[d.Name()] = m
		} else if _, wanted := want[d.Name()]; wanted {
			e.Report.Warn("skill %s: %s/%s already exists and is not managed by OpenGent; skipped", d.Name(), root, d.Name())
			delete(want, d.Name())
		}
	}
	verified := make(map[string]bool, len(want))
	intact := make(map[string]bool, len(want))
	packages := make(map[string]archive.Files)
	zipHashes := make(map[string]string, len(want))
	for name, s := range want {
		zipSum, manifest, files, ferr := expectedSkillManifest(s.Zip)
		if ferr != nil {
			e.Report.Fail("skill %s: %v", name, ferr)
			continue
		}
		zipHex := hex.EncodeToString(zipSum[:])
		zipHashes[name] = zipHex
		if m, ok := current[name]; ok && s.Tag != "" && m.Tag == s.Tag && m.ID == s.ID && m.ZipSHA256 != "" && m.ZipSHA256 == zipHex &&
			skillDirIntact(filepath.Join(dir, name), manifest) {
			intact[name] = true
			verified[name] = true
			continue
		}
		if files == nil {
			files, ferr = archive.FromZip(s.Zip)
			if ferr != nil {
				e.Report.Fail("skill %s: %v", name, ferr)
				continue
			}
		}
		packages[name] = files
	}
	for name := range current {
		if _, ok := want[name]; !ok || (!intact[name] && packages[name] != nil) {
			if err := archive.RemoveAll(filepath.Join(dir, name)); err != nil {
				return nil, err
			}
			delete(current, name)
		}
	}
	for name, s := range want {
		if _, ok := current[name]; ok {
			continue
		}
		files, ok := packages[name]
		if !ok {
			continue
		}
		if err := installDir(filepath.Join(dir, name), files, marker{Source: "opengent", ID: s.ID, Tag: s.Tag, ZipSHA256: zipHashes[name]}); err != nil {
			return nil, fmt.Errorf("install skill %s: %w", name, err)
		}
		verified[name] = true
	}
	return verified, nil
}

func skillDirIntact(dir string, expected map[string]manifestEntry) bool {
	if len(expected) == 0 {
		return false
	}
	return verifyDirMatchesManifest(dir, expected, map[string]bool{MarkerFile: true}, nil)
}

func verifyDirMatchesManifest(dir string, expected map[string]manifestEntry, allowedTopFiles map[string]bool, allowedDirs []string) bool {
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	expectedDirs := make(map[string]bool, len(allowedDirs))
	for _, ad := range allowedDirs {
		clean, cerr := archive.CleanPath(ad)
		if cerr != nil {
			return false
		}
		for d := clean; d != "." && d != "/"; d = path.Dir(d) {
			expectedDirs[d] = true
		}
	}
	cleanExpected := make(map[string]manifestEntry, len(expected))
	for rel, entry := range expected {
		clean, cerr := archive.CleanPath(rel)
		if cerr != nil {
			return false
		}
		cleanExpected[clean] = entry
		for d := path.Dir(clean); d != "." && d != "/"; d = path.Dir(d) {
			expectedDirs[d] = true
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()

	matched := 0
	var walk func(absDir, relPrefix string) bool
	walk = func(absDir, relPrefix string) bool {
		entries, rerr := os.ReadDir(absDir)
		if rerr != nil {
			return false
		}
		for _, entry := range entries {
			name := entry.Name()
			full := filepath.Join(absDir, name)
			fi, lerr := os.Lstat(full)
			if lerr != nil || fi.Mode()&os.ModeSymlink != 0 {
				return false
			}
			rel := name
			if relPrefix != "" {
				rel = relPrefix + "/" + name
			}
			if fi.IsDir() {
				if !expectedDirs[rel] {
					return false
				}
				if !walk(full, rel) {
					return false
				}
				continue
			}
			if !fi.Mode().IsRegular() {
				return false
			}
			if relPrefix == "" && allowedTopFiles[name] {
				if _, alsoExpected := cleanExpected[rel]; !alsoExpected {
					continue
				}
			}
			wantEntry, ok := cleanExpected[rel]
			if !ok {
				return false
			}
			if !rootFileMatchesManifest(root, filepath.FromSlash(rel), wantEntry) {
				return false
			}
			matched++
		}
		return true
	}
	if !walk(dir, "") {
		return false
	}
	return matched == len(cleanExpected)
}

func rootFileMatchesManifest(root *os.Root, rel string, want manifestEntry) bool {
	fi, err := root.Lstat(rel)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return false
	}
	f, err := root.Open(rel)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	openInfo, err := f.Stat()
	if err != nil || !openInfo.Mode().IsRegular() {
		return false
	}
	if openInfo.Mode().Perm() != want.perm || openInfo.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return false
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	var got [sha256.Size]byte
	h.Sum(got[:0])
	return got == want.sha256
}

func readMarker(dir string) (marker, bool) {
	p := filepath.Join(dir, MarkerFile)
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return marker{}, false
	}
	b, err := os.ReadFile(p) //nolint:gosec // 家目录内的固定文件名
	if err != nil {
		return marker{}, false
	}
	var m marker
	return m, json.Unmarshal(b, &m) == nil && m.Source == "opengent"
}

func installDir(dst string, files archive.Files, m marker) error {
	tmp := dst + ".og-tmp"
	_ = archive.RemoveAll(tmp)
	if err := files.Extract(tmp); err != nil {
		_ = archive.RemoveAll(tmp)
		return err
	}
	b, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(tmp, MarkerFile), b, 0o444); err != nil { //nolint:gosec // 标记文件不含密钥
		return err
	}
	return os.Rename(tmp, dst)
}

type managedState struct {
	Sections map[string][]string                   `json:"sections"`
	Top      []string                              `json:"top"`
	Sources  map[string]map[string]Origin          `json:"sources,omitempty"`
	Values   map[string]map[string]json.RawMessage `json:"values,omitempty"`
}

type Origin struct {
	Source    string `json:"source"`
	TenantID  string `json:"tenant_id,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Version   int32  `json:"version,omitempty"`
}

func (m MCP) Origin() Origin {
	return Origin{
		Source: "opengent", TenantID: m.TenantID, ProjectID: m.ProjectID,
		ID: m.ID, Name: m.Name, Version: m.Version,
	}
}

func loadState(e Env, name string) (managedState, error) {
	var st managedState
	b, err := os.ReadFile(e.Path(StateDir + "/" + name)) //nolint:gosec // 家目录内的固定文件名
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return managedState{}, err
	}
	return st, nil
}

func (st managedState) ownsMCP(section, name string, current any) bool {
	origin := st.Sources[section][name]
	if origin.Source != "opengent" || origin.Name != name {
		return false
	}
	previous := st.Values[section][name]
	if len(previous) == 0 {
		return false
	}
	var compact bytes.Buffer
	raw, err := json.Marshal(current)
	return err == nil && json.Compact(&compact, previous) == nil && bytes.Equal(compact.Bytes(), raw)
}

func saveState(e Env, name string, st managedState) error {
	if err := os.MkdirAll(e.Path(StateDir), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(e.Path(StateDir+"/"+name), b, 0o600)
}

type Managed struct {
	Sections   map[string]map[string]any
	Top        map[string]any
	Owned      map[string][]string
	Origins    map[string]map[string]Origin
	Only       map[string]string
	NestedOnly map[string]map[string]string
}

func MergeConfig(e Env, rel, format, stateName string, m Managed) error {
	path := e.Path(rel)
	doc := map[string]any{}
	exists := false
	if b, err := os.ReadFile(path); err == nil { //nolint:gosec // 家目录内的固定文件
		exists = true
		if len(bytes.TrimSpace(b)) > 0 {
			if err := unmarshal(format, b, &doc); err != nil {
				return fmt.Errorf("%s is not valid %s; managed entries were not written: %w", rel, format, err)
			}
			if doc == nil {
				return fmt.Errorf("%s must contain an object; managed entries were not written", rel)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var removed []string
	for scopes, sections := range m.NestedOnly {
		scoped, _ := doc[scopes].(map[string]any)
		for _, scope := range scoped {
			config, _ := scope.(map[string]any)
			for section, prefix := range sections {
				table, _ := config[section].(map[string]any)
				for _, name := range sortedNames(table) {
					removed = append(removed, prefix+" "+name)
				}
				delete(config, section)
			}
		}
	}
	prev, err := loadState(e, stateName)
	if err != nil {
		return fmt.Errorf("read managed state %s: %w", stateName, err)
	}
	next := managedState{Sections: map[string][]string{}, Sources: map[string]map[string]Origin{}, Values: map[string]map[string]json.RawMessage{}}
	for _, k := range prev.Top {
		if _, keep := m.Top[k]; !keep {
			delete(doc, k)
		}
	}
	for k, v := range m.Top {
		doc[k] = v
		next.Top = append(next.Top, k)
	}
	sections := map[string]bool{}
	for s := range prev.Sections {
		sections[s] = true
	}
	for s := range m.Sections {
		sections[s] = true
	}
	for section := range m.Only {
		sections[section] = true
	}
	for section := range sections {
		table, _ := doc[section].(map[string]any)
		if table == nil {
			table = map[string]any{}
		}
		_, tracksMCP := m.Origins[section]
		for _, name := range prev.Sections[section] {
			_, stillManaged := m.Sections[section][name]
			if tracksMCP && !stillManaged && !prev.ownsMCP(section, name, table[name]) {
				continue
			}
			delete(table, name)
		}
		for _, name := range m.Owned[section] {
			delete(table, name)
		}
		if prefix, only := m.Only[section]; only {
			for _, name := range sortedNames(table) {
				removed = append(removed, prefix+" "+name)
				delete(table, name)
			}
		}
		names := sortedNames(m.Sections[section])
		for _, name := range names {
			if _, exists := table[name]; exists {
				e.Report.Warn("%s: %s.%s is defined by the member; the managed entry was skipped", rel, section, name)
				continue
			}
			table[name] = m.Sections[section][name]
			next.Sections[section] = append(next.Sections[section], name)
			if raw, merr := json.Marshal(m.Sections[section][name]); merr == nil {
				if next.Values[section] == nil {
					next.Values[section] = map[string]json.RawMessage{}
				}
				next.Values[section][name] = append(json.RawMessage(nil), raw...)
			}
			if origin, ok := m.Origins[section][name]; ok {
				if next.Sources[section] == nil {
					next.Sources[section] = map[string]Origin{}
				}
				next.Sources[section][name] = origin
			}
		}
		if len(table) == 0 {
			delete(doc, section)
		} else {
			doc[section] = table
		}
	}
	sort.Strings(next.Top)
	if !exists && len(doc) == 0 {
		return saveState(e, stateName, next)
	}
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
	sort.Strings(removed)
	e.Report.Removed = append(e.Report.Removed, slices.Compact(removed)...)
	return saveState(e, stateName, next)
}

func sortedNames(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func unmarshal(format string, b []byte, v *map[string]any) error {
	if format == "toml" {
		return toml.Unmarshal(b, v)
	}
	return json.Unmarshal(b, v)
}

func marshal(format string, v map[string]any) ([]byte, error) {
	if format == "toml" {
		return toml.Marshal(v)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	return append(b, '\n'), err
}

func writeAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".og-tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

const MarketplaceName = "opengent"

type Marketplace struct {
	Dir            string
	ManifestPath   string
	PluginManifest string
	Entry          func(name, path, version string) map[string]any
	Header         map[string]any
}

func marketplaceManifestBytes(mk Marketplace, entries []map[string]any) ([]byte, error) {
	doc := map[string]any{"name": MarketplaceName, "plugins": entries}
	for k, v := range mk.Header {
		doc[k] = v
	}
	if entries == nil {
		doc["plugins"] = []any{}
	}
	return json.MarshalIndent(doc, "", "  ")
}

func MarketplaceIntact(e Env, mk Marketplace, plugins []Plugin) bool {
	mpRel, err := archive.CleanPath(mk.ManifestPath)
	if err != nil {
		return false
	}
	expected := make(map[string]manifestEntry)
	var entries []map[string]any
	seen := make(map[string]bool, len(plugins))
	for _, p := range plugins {
		if p.Name == "" || strings.Contains(p.Name, "/") || strings.Contains(p.Name, "\\") || p.Name == "." || p.Name == ".." || seen[p.Name] {
			return false
		}
		seen[p.Name] = true
		pManifest, perr := expectedPluginManifest(mk, p)
		if perr != nil {
			return false
		}
		for rel, entry := range pManifest {
			fullRel, cerr := archive.CleanPath("plugins/" + p.Name + "/" + rel)
			if cerr != nil {
				return false
			}
			expected[fullRel] = entry
		}
		entries = append(entries, mk.Entry(p.Name, "./plugins/"+p.Name, p.Tag))
	}
	mpBytes, err := marketplaceManifestBytes(mk, entries)
	if err != nil {
		return false
	}
	expected[mpRel] = manifestEntry{
		sha256: sha256.Sum256(mpBytes),
		perm:   0o444,
	}
	return verifyDirMatchesManifest(e.Path(mk.Dir), expected, nil, []string{"plugins"})
}

func BuildMarketplace(e Env, mk Marketplace, plugins []Plugin) ([]Plugin, error) {
	dir := e.Path(mk.Dir)
	stage := dir + ".og-stage"
	backup := dir + ".og-backup"
	if err := archive.RemoveAll(stage); err != nil {
		return nil, err
	}
	if err := archive.RemoveAll(backup); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(stage, "plugins"), 0o755); err != nil { //nolint:gosec // Agent 需要读取市场
		return nil, err
	}
	var entries []map[string]any
	var ok []Plugin
	failed := false
	for _, p := range plugins {
		files, zipSum, err := buildPluginFiles(mk, p)
		if err != nil {
			e.Report.Fail("plugin %s: %v", p.Name, err)
			failed = true
			continue
		}
		cachePluginManifest(pluginManifestKey{zipSHA256: zipSum, pluginManifest: mk.PluginManifest, tag: p.Tag}, hashArchiveFiles(files))
		if err := files.Extract(filepath.Join(stage, "plugins", p.Name)); err != nil {
			return nil, fmt.Errorf("extract plugin %s: %w", p.Name, err)
		}
		entries = append(entries, mk.Entry(p.Name, "./plugins/"+p.Name, p.Tag))
		ok = append(ok, p)
	}
	if failed {
		_ = archive.RemoveAll(stage)
		return nil, nil
	}
	b, _ := marketplaceManifestBytes(mk, entries)
	mp := filepath.Join(stage, filepath.FromSlash(mk.ManifestPath))
	if err := os.MkdirAll(filepath.Dir(mp), 0o755); err != nil { //nolint:gosec // Agent 需要读取市场
		return nil, err
	}
	if err := os.WriteFile(mp, b, 0o444); err != nil { //nolint:gosec // 同上
		return nil, err
	}
	if err := os.Rename(dir, backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = archive.RemoveAll(stage)
		return nil, err
	}
	if err := os.Rename(stage, dir); err != nil {
		if _, statErr := os.Stat(backup); statErr == nil {
			_ = os.Rename(backup, dir)
		}
		_ = archive.RemoveAll(stage)
		return nil, err
	}
	if err := archive.RemoveAll(backup); err != nil {
		return nil, err
	}
	return ok, nil
}

type PluginState struct {
	Registered bool              `json:"registered"`
	Installed  map[string]string `json:"installed"`
}

func LoadPluginState(e Env, name string) PluginState {
	st := PluginState{Installed: map[string]string{}}
	b, err := os.ReadFile(e.Path(StateDir + "/" + name)) //nolint:gosec // 家目录内的固定文件名
	if err == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.Installed == nil {
		st.Installed = map[string]string{}
	}
	return st
}

func SavePluginState(e Env, name string, st PluginState) error {
	if err := os.MkdirAll(e.Path(StateDir), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	return writeAtomic(e.Path(StateDir+"/"+name), b, 0o600)
}

func PluginTag(original string, platformVersion int32) string {
	original = strings.TrimSpace(original)
	if original == "" {
		original = "0.0.0"
	}
	return fmt.Sprintf("%s-og.%d", original, platformVersion)
}
