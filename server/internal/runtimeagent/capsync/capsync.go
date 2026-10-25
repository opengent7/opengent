// Package capsync 在实例内以 agent 身份把 Skill、MCP 与 Agent 插件写入各 Agent 的目录与配置（需求文档 §9.8；
// M1b S2，D-034）。这里是与 Agent 无关的部分：同步计划、托管目录、托管配置段的合并、本地插件市场与命令执行；
// 各 Agent 的路径、格式与插件命令在 runtimeagent/adapter/<agent>。计划中不含密钥的值，只有环境变量名。
package capsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/opengent7/opengent/server/internal/capability/archive"
)

// Plan 是一次同步的期望状态（实例启用的全部条目；未列出的托管条目会被移除）。
type Plan struct {
	ManagedOnly bool     `json:"managed_only,omitempty"`
	Revision    int64    `json:"revision,omitempty"`
	Skills      []Skill  `json:"skills"`
	MCP         []MCP    `json:"mcp"`
	Plugins     []Plugin `json:"plugins"`
	// CodexProvider 是 Codex 的平台模型供应商（config.toml 中的托管键）；nil 表示移除。
	CodexProvider *CodexProvider `json:"codex_provider,omitempty"`
}

// Skill 是一个 Skill 包。Agents 为空表示所有支持 Skill 的 Agent。
type Skill struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Agents []string `json:"agents,omitempty"`
	// Tag 标识内容版本（变化时重新安装）。
	Tag string `json:"tag"`
	Zip []byte `json:"zip"`
}

// Value 是 MCP 的环境变量或请求头的值：字面值，或引用环境变量（密钥只经 T3 进程环境传入）。
type Value struct {
	Literal string `json:"literal,omitempty"`
	Var     string `json:"var,omitempty"`
}

// MCP 是一个 MCP Server。
type MCP struct {
	ID        string           `json:"id"`
	TenantID  string           `json:"tenant_id,omitempty"`
	ProjectID string           `json:"project_id,omitempty"`
	Name      string           `json:"name"`
	Agents    []string         `json:"agents,omitempty"`
	Kind      string           `json:"kind"`
	Command   string           `json:"command,omitempty"`
	Args      []string         `json:"args,omitempty"`
	Env       map[string]Value `json:"env,omitempty"`
	URL       string           `json:"url,omitempty"`
	Transport string           `json:"transport,omitempty"`
	Headers   map[string]Value `json:"headers,omitempty"`
	Version   int32            `json:"version,omitempty"`
}

// Plugin 是一个 Agent 插件包（只适用于 Agent 指定的那个 Agent）。
type Plugin struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Agent string `json:"agent"`
	Tag   string `json:"tag"`
	Zip   []byte `json:"zip"`
}

// CodexProvider 是 Codex 的平台模型供应商。
type CodexProvider struct {
	Model   string `json:"model,omitempty"`
	BaseURL string `json:"base_url"`
	EnvKey  string `json:"env_key"`
}

// For 返回适用于 agent 的条目。
func For[T interface{ agents() []string }](items []T, agent string) []T {
	var out []T
	for _, it := range items {
		if a := it.agents(); len(a) == 0 || slices.Contains(a, agent) {
			out = append(out, it)
		}
	}
	return out
}

func (s Skill) agents() []string { return s.Agents }
func (m MCP) agents() []string   { return m.Agents }

// Report 收集同步中的警告与失败，不含密钥。警告表示可降级或成员配置冲突；失败表示期望状态未完整应用，调用方应重试。
type Report struct {
	Removed  []string `json:"removed,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Failures []string `json:"failures,omitempty"`
}

// Warn 记录一条警告。
func (r *Report) Warn(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

// Fail 记录一次未能应用期望状态的失败；调用方应重试完整计划。
func (r *Report) Fail(format string, args ...any) {
	r.Failures = append(r.Failures, fmt.Sprintf(format, args...))
}

// Runner 执行 Agent 的命令行（以当前用户身份，即 agent）。
type Runner interface {
	// Run 执行命令，返回合并的输出；输出可能含凭据或文件内容，不得写入日志或错误报告。
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	// Has 判定命令是否存在。
	Has(name string) bool
}

// ExecRunner 用 os/exec 执行命令，每条命令最长 2 分钟。
type ExecRunner struct{ Dir string }

// Run 实现 Runner。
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

// Has 实现 Runner。
func (ExecRunner) Has(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// Env 是一次同步的环境：agent 家目录与命令执行器。
type Env struct {
	Home   string
	Runner Runner
	Report *Report
}

// Path 返回家目录下的路径。
func (e Env) Path(rel string) string { return filepath.Join(e.Home, filepath.FromSlash(rel)) }

// StateDir 是平台记录托管状态的目录（相对家目录）。
const StateDir = ".opengent/state"

// MarkerFile 是托管目录中的标记文件名：带它的目录由平台管理（可以替换、删除），没有的属于成员。
const MarkerFile = ".opengent-managed.json"

type marker struct {
	Source string `json:"source"`
	ID     string `json:"id"`
	Tag    string `json:"tag"`
}

// SkillStore 是平台托管 Skill 的唯一存放位置（相对家目录）；各 Agent 的 Skill 目录中只放指向这里的符号链接
// （D-034：claude 2.1 与 codex 0.162 实测都会加载符号链接的 Skill 目录）。
const SkillStore = ".opengent/skills"

// SyncSkills 先让 SkillStore 与全部期望的 Skill 一致，再在 agentRoot（例如 .claude/skills）中为 linked 中的 Skill 建立
// 符号链接：指向 SkillStore 的链接视为托管，不再需要的删除；成员自己的同名目录或链接不覆盖并警告；S2 早期版本复制进来的
// 托管目录（带标记文件）换成链接。重复调用（多个 Agent）时存放目录没有变化就不重写。
func SyncSkills(e Env, agentRoot string, linked, all []Skill) error {
	if err := SyncSkillDirs(e, SkillStore, all); err != nil {
		return err
	}
	return linkSkills(e, agentRoot, linked)
}

func linkSkills(e Env, root string, skills []Skill) error {
	dir := e.Path(root)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // Agent 需要读取 Skill 目录
		return err
	}
	store := e.Path(SkillStore)
	want := map[string]bool{}
	for _, s := range skills {
		if _, err := os.Stat(filepath.Join(store, s.Name)); err == nil {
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
		if isLink {
			if target, err := os.Readlink(p); err == nil {
				if !filepath.IsAbs(target) {
					target = filepath.Join(dir, target)
				}
				managed = filepath.Dir(filepath.Clean(target)) == store
			}
		} else if _, ok := readMarker(p); ok && d.IsDir() {
			managed = true // S2 早期版本复制的托管目录，换成链接
		}
		switch {
		case managed && (!want[d.Name()] || !isLink):
			if err := archive.RemoveAll(p); err != nil {
				return err
			}
		case managed:
			delete(want, d.Name()) // 已有正确的链接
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

// SyncSkillDirs 让 root 下的托管 Skill 目录与期望一致：新增或内容变化的重新解压（只读，带标记文件），不再启用的删除；
// 与成员自己的同名目录冲突时跳过并警告。
func SyncSkillDirs(e Env, root string, skills []Skill) error {
	dir := e.Path(root)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // Agent 需要读取 Skill 目录
		return err
	}
	want := map[string]Skill{}
	for _, s := range skills {
		want[s.Name] = s
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	current := map[string]marker{}
	for _, d := range entries {
		if !d.IsDir() {
			continue
		}
		if m, ok := readMarker(filepath.Join(dir, d.Name())); ok {
			current[d.Name()] = m
		} else if _, wanted := want[d.Name()]; wanted {
			e.Report.Warn("skill %s: %s/%s already exists and is not managed by OpenGent; skipped", d.Name(), root, d.Name())
			delete(want, d.Name())
		}
	}
	for name, m := range current {
		if s, ok := want[name]; !ok || s.Tag != m.Tag {
			if err := archive.RemoveAll(filepath.Join(dir, name)); err != nil {
				return err
			}
			delete(current, name)
		}
	}
	for name, s := range want {
		if _, ok := current[name]; ok {
			continue
		}
		files, err := archive.FromZip(s.Zip)
		if err != nil {
			e.Report.Fail("skill %s: %v", name, err)
			continue
		}
		if err := installDir(filepath.Join(dir, name), files, marker{Source: "opengent", ID: s.ID, Tag: s.Tag}); err != nil {
			return fmt.Errorf("install skill %s: %w", name, err)
		}
	}
	return nil
}

func readMarker(dir string) (marker, bool) {
	b, err := os.ReadFile(filepath.Join(dir, MarkerFile)) //nolint:gosec // 家目录内的固定文件名
	if err != nil {
		return marker{}, false
	}
	var m marker
	return m, json.Unmarshal(b, &m) == nil && m.Source == "opengent"
}

// installDir 先解压到临时目录再换入，避免留下半成品。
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

// managedState 记录某个配置文件中由平台管理的键（下次同步时据此替换或删除，不动成员的条目）。
type managedState struct {
	Sections map[string][]string          `json:"sections"`
	Top      []string                     `json:"top"`
	Sources  map[string]map[string]Origin `json:"sources,omitempty"`
}

// Origin 是状态文件中可供成员查看的平台条目来源；只记录控制面已下发的非敏感字段。
type Origin struct {
	Source    string `json:"source"`
	TenantID  string `json:"tenant_id,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Version   int32  `json:"version,omitempty"`
}

// Origin 返回 MCP 条目的平台来源。
func (m MCP) Origin() Origin {
	return Origin{
		Source: "opengent", TenantID: m.TenantID, ProjectID: m.ProjectID,
		ID: m.ID, Name: m.Name, Version: m.Version,
	}
}

func loadState(e Env, name string) managedState {
	st := managedState{Sections: map[string][]string{}, Sources: map[string]map[string]Origin{}}
	b, err := os.ReadFile(e.Path(StateDir + "/" + name)) //nolint:gosec // 家目录内的固定文件名
	if err == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.Sections == nil {
		st.Sections = map[string][]string{}
	}
	if st.Sources == nil {
		st.Sources = map[string]map[string]Origin{}
	}
	return st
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

// Managed 描述一个配置文件中的托管内容：Sections 为"表名 → 条目名 → 值"（例如 mcpServers），Top 为顶层键。
// Owned 列出平台保留的条目名（例如 model_providers.opengent）：即使文件中已有同名条目也由平台覆盖或删除。
type Managed struct {
	Sections map[string]map[string]any
	Top      map[string]any
	Owned    map[string][]string
	Origins  map[string]map[string]Origin
	// Only maps exclusive sections to the agent/kind prefix used in removal reports.
	Only map[string]string
	// NestedOnly covers unowned sections inside named scopes, such as project MCP settings.
	NestedOnly map[string]map[string]string
}

// MergeConfig 把托管内容合并进配置文件（format 为 json 或 toml）：先删除上次托管而这次没有的键，再写入这次的；
// 成员自己的同名条目保留并警告（不覆盖）。文件不存在时新建；格式错误时不修改并返回错误。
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
	prev := loadState(e, stateName)
	next := managedState{Sections: map[string][]string{}, Sources: map[string]map[string]Origin{}}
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
		for _, name := range append(slices.Clone(prev.Sections[section]), m.Owned[section]...) {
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
		return saveState(e, stateName, next) // 没有托管内容时不创建配置文件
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

// MarketplaceName 是平台本地插件市场的名称（插件标识为 <插件>@opengent）。
const MarketplaceName = "opengent"

// Marketplace 描述一个 Agent 的插件市场格式。
type Marketplace struct {
	// Dir 是市场目录（相对家目录）。
	Dir string
	// ManifestPath 是市场清单相对市场目录的路径，例如 .claude-plugin/marketplace.json。
	ManifestPath string
	// PluginManifest 是插件清单相对插件目录的路径，例如 .claude-plugin/plugin.json。
	PluginManifest string
	// Entry 生成清单中的一个插件条目。
	Entry func(name, path, version string) map[string]any
	// Header 是清单的其他字段。
	Header map[string]any
}

// BuildMarketplace 重建本地插件市场目录：每个插件解压到 plugins/<name>，插件清单中的版本改为 Tag（Agent 按版本缓存插件，
// 内容变化时版本必须变化），并生成市场清单。返回实际写入的插件（无效的包跳过并警告）。
func BuildMarketplace(e Env, mk Marketplace, plugins []Plugin) ([]Plugin, error) {
	dir := e.Path(mk.Dir)
	if err := archive.RemoveAll(dir); err != nil {
		return nil, err
	}
	var entries []map[string]any
	var ok []Plugin
	for _, p := range plugins {
		files, err := archive.FromZip(p.Zip)
		if err != nil {
			e.Report.Fail("plugin %s: %v", p.Name, err)
			continue
		}
		manifest := map[string]any{}
		f, has := files[mk.PluginManifest]
		if !has || json.Unmarshal(f.Data, &manifest) != nil || manifest == nil {
			e.Report.Fail("plugin %s: missing or invalid %s", p.Name, mk.PluginManifest)
			continue
		}
		manifest["version"] = p.Tag
		b, _ := json.MarshalIndent(manifest, "", "  ")
		files[mk.PluginManifest] = archive.File{Data: b}
		if err := files.Extract(filepath.Join(dir, "plugins", p.Name)); err != nil {
			return nil, fmt.Errorf("extract plugin %s: %w", p.Name, err)
		}
		entries = append(entries, mk.Entry(p.Name, "./plugins/"+p.Name, p.Tag))
		ok = append(ok, p)
	}
	doc := map[string]any{"name": MarketplaceName, "plugins": entries}
	for k, v := range mk.Header {
		doc[k] = v
	}
	if entries == nil {
		doc["plugins"] = []any{}
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	mp := filepath.Join(dir, filepath.FromSlash(mk.ManifestPath))
	if err := os.MkdirAll(filepath.Dir(mp), 0o755); err != nil { //nolint:gosec // Agent 需要读取市场
		return nil, err
	}
	if err := os.WriteFile(mp, b, 0o444); err != nil { //nolint:gosec // 同上
		return nil, err
	}
	return ok, nil
}

// PluginState 记录上次安装到 Agent 的插件版本（名称 → Tag），未变化时跳过 Agent 命令（命令较慢，影响唤醒耗时）。
type PluginState struct {
	Registered bool              `json:"registered"`
	Installed  map[string]string `json:"installed"`
}

// LoadPluginState 读取插件状态。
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

// SavePluginState 保存插件状态。
func SavePluginState(e Env, name string, st PluginState) error {
	if err := os.MkdirAll(e.Path(StateDir), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	return writeAtomic(e.Path(StateDir+"/"+name), b, 0o600)
}

// PluginTag 生成插件在本地市场中的版本：原版本加平台版本号，例如 0.3.0-og.2。
func PluginTag(original string, platformVersion int32) string {
	original = strings.TrimSpace(original)
	if original == "" {
		original = "0.0.0"
	}
	return fmt.Sprintf("%s-og.%d", original, platformVersion)
}
