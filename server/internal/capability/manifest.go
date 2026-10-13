package capability

import (
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// ManifestDir 返回各 Agent 插件清单所在的目录（D-033：Claude Code 为 .claude-plugin，Codex 为 .codex-plugin）。
func ManifestDir(agent string) (string, bool) {
	switch agent {
	case "claude-code":
		return ".claude-plugin", true
	case "codex":
		return ".codex-plugin", true
	}
	return "", false
}

// Hook 是插件中的一个命令钩子。
type Hook struct {
	Event   string `json:"event"`
	Matcher string `json:"matcher"`
	Command string `json:"command"`
}

// MCPServer 是插件中的一个 MCP Server。
type MCPServer struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Command string `json:"command"`
	URL     string `json:"url"`
}

// Manifest 是插件的审查摘要（需求文档 §9.8"Agent 插件的发布审查"）。
type Manifest struct {
	Name        string      `json:"name"`
	Version     string      `json:"version"`
	Description string      `json:"description"`
	Commands    []string    `json:"commands"`
	Agents      []string    `json:"agents"`
	Skills      []string    `json:"skills"`
	Hooks       []Hook      `json:"hooks"`
	MCPServers  []MCPServer `json:"mcp_servers"`
	Apps        []string    `json:"apps"`
	Env         []string    `json:"env"`
	Domains     []string    `json:"domains"`
}

// 插件运行时由 Agent 提供的变量，不需要平台密钥。
var builtinEnv = []string{
	"CLAUDE_PLUGIN_ROOT", "CLAUDE_PLUGIN_DATA", "CLAUDE_PROJECT_DIR", "CODEX_PLUGIN_ROOT", "PLUGIN_ROOT",
	"HOME", "PATH", "PWD", "USER", "SHELL", "TMPDIR",
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-[^}]*)?\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// ParsePlugin 从包中读取插件清单与约定目录，生成审查摘要。只解析，不执行任何内容。
// 组件位置以清单中的路径字段为准（字符串或字符串数组；hooks 与 mcpServers 也可以内联），缺省时使用约定目录：
// commands/、agents/、skills/、hooks/hooks.json、.mcp.json、.app.json。
func ParsePlugin(fs Files, agent string) (Manifest, error) {
	dir, ok := ManifestDir(agent)
	if !ok {
		return Manifest{}, invalid("plugins for %s are not supported", agent)
	}
	raw, ok := fs[dir+"/plugin.json"]
	if !ok {
		return Manifest{}, invalid("missing %s/plugin.json (not a %s plugin)", dir, agent)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw.Data, &doc); err != nil {
		return Manifest{}, invalid("%s/plugin.json is not a JSON object", dir)
	}
	m := Manifest{}
	_ = json.Unmarshal(doc["name"], &m.Name)
	_ = json.Unmarshal(doc["version"], &m.Version)
	_ = json.Unmarshal(doc["description"], &m.Description)
	if m.Name == "" {
		return Manifest{}, invalid("%s/plugin.json has no name", dir)
	}
	env := map[string]bool{}
	domains := map[string]bool{}

	for _, d := range componentPaths(doc["commands"], "commands") {
		m.Commands = append(m.Commands, markdownNames(fs, d)...)
	}
	for _, d := range componentPaths(doc["agents"], "agents") {
		m.Agents = append(m.Agents, markdownNames(fs, d)...)
	}
	for _, d := range componentPaths(doc["skills"], "skills") {
		m.Skills = append(m.Skills, skillNames(fs, d)...)
	}
	for _, src := range componentDocs(fs, doc["hooks"], "hooks/hooks.json") {
		m.Hooks = append(m.Hooks, parseHooks(src)...)
	}
	for _, src := range componentDocs(fs, doc["mcpServers"], ".mcp.json") {
		servers, refs := parseMCP(src)
		m.MCPServers = append(m.MCPServers, servers...)
		for _, r := range refs {
			env[r] = true
		}
	}
	for _, src := range componentDocs(fs, doc["apps"], ".app.json") {
		m.Apps = append(m.Apps, objectKeys(src, "apps")...)
	}
	for _, h := range m.Hooks {
		collectEnv(h.Command, env)
	}
	for _, s := range m.MCPServers {
		if u, err := url.Parse(s.URL); err == nil && u.Hostname() != "" {
			domains[strings.ToLower(u.Hostname())] = true
		}
	}
	m.Env, m.Domains = sortedKeys(env), sortedKeys(domains)
	sortUnique(&m.Commands)
	sortUnique(&m.Agents)
	sortUnique(&m.Skills)
	sortUnique(&m.Apps)
	sort.Slice(m.Hooks, func(i, j int) bool {
		a, b := m.Hooks[i], m.Hooks[j]
		return a.Event+a.Matcher+a.Command < b.Event+b.Matcher+b.Command
	})
	sort.Slice(m.MCPServers, func(i, j int) bool { return m.MCPServers[i].Name < m.MCPServers[j].Name })
	if m.Hooks == nil {
		m.Hooks = []Hook{}
	}
	if m.MCPServers == nil {
		m.MCPServers = []MCPServer{}
	}
	return m, nil
}

// componentPaths 返回组件目录：清单字段为字符串或字符串数组时使用它们（相对插件根目录），否则用约定目录。
func componentPaths(field json.RawMessage, def string) []string {
	var one string
	var many []string
	switch {
	case json.Unmarshal(field, &one) == nil && one != "":
		many = []string{one}
	case json.Unmarshal(field, &many) == nil && len(many) > 0:
	default:
		many = []string{def}
	}
	out := make([]string, 0, len(many))
	for _, p := range many {
		if c, err := cleanPath(strings.TrimPrefix(p, "./")); err == nil {
			out = append(out, strings.TrimSuffix(c, "/"))
		}
	}
	return out
}

// componentDocs 返回组件的 JSON 文档：清单字段是对象时内联，是路径（或路径数组）时读取文件，缺省时读取约定文件。
func componentDocs(fs Files, field json.RawMessage, def string) []json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(field, &obj) == nil && obj != nil {
		return []json.RawMessage{field}
	}
	var out []json.RawMessage
	for _, p := range componentPaths(field, def) {
		if f, ok := fs[p]; ok {
			out = append(out, f.Data)
		}
	}
	return out
}

// markdownNames 列出目录下的 Markdown 文件名（去掉扩展名，子目录用 / 连接）。
func markdownNames(fs Files, dir string) []string {
	var out []string
	for p := range fs {
		rest, ok := strings.CutPrefix(p, dir+"/")
		if ok && strings.HasSuffix(rest, ".md") {
			out = append(out, strings.TrimSuffix(rest, ".md"))
		}
	}
	return out
}

// skillNames 列出目录下含 SKILL.md 的子目录。
func skillNames(fs Files, dir string) []string {
	var out []string
	for p := range fs {
		rest, ok := strings.CutPrefix(p, dir+"/")
		if ok && path.Base(rest) == "SKILL.md" && path.Dir(rest) != "." {
			out = append(out, path.Dir(rest))
		}
	}
	return out
}

// parseHooks 解析 {"hooks": {Event: [{matcher, hooks: [{type, command}]}]}} 或直接 {Event: [...]}。
func parseHooks(src json.RawMessage) []Hook {
	var wrapped struct {
		Hooks map[string]json.RawMessage `json:"hooks"`
	}
	events := map[string]json.RawMessage{}
	if json.Unmarshal(src, &wrapped) == nil && wrapped.Hooks != nil {
		events = wrapped.Hooks
	} else {
		_ = json.Unmarshal(src, &events)
	}
	var out []Hook
	for event, raw := range events {
		var groups []struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		}
		if json.Unmarshal(raw, &groups) != nil {
			continue
		}
		for _, g := range groups {
			for _, h := range g.Hooks {
				if h.Type == "command" || h.Command != "" {
					out = append(out, Hook{Event: event, Matcher: g.Matcher, Command: h.Command})
				}
			}
		}
	}
	return out
}

// parseMCP 解析 {"mcpServers": {name: {...}}} 或直接 {name: {...}}，返回服务器与引用的环境变量。
func parseMCP(src json.RawMessage) ([]MCPServer, []string) {
	var wrapped struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	servers := map[string]json.RawMessage{}
	if json.Unmarshal(src, &wrapped) == nil && wrapped.Servers != nil {
		servers = wrapped.Servers
	} else {
		_ = json.Unmarshal(src, &servers)
	}
	var out []MCPServer
	env := map[string]bool{}
	for name, raw := range servers {
		var s struct {
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			URL     string            `json:"url"`
			Env     map[string]string `json:"env"`
			Headers map[string]string `json:"headers"`
		}
		if json.Unmarshal(raw, &s) != nil {
			continue
		}
		srv := MCPServer{Name: name, Type: s.Type, URL: s.URL}
		if s.URL == "" {
			srv.Type = "stdio"
			srv.Command = strings.TrimSpace(s.Command + " " + strings.Join(s.Args, " "))
		} else if srv.Type == "" {
			srv.Type = "http"
		}
		for _, v := range append([]string{s.Command, s.URL}, s.Args...) {
			collectEnv(v, env)
		}
		for k, v := range s.Env {
			collectEnv(v, env)
			if v == "" {
				env[k] = true // 未给值的环境变量需要由平台提供
			}
		}
		for _, v := range s.Headers {
			collectEnv(v, env)
		}
		out = append(out, srv)
	}
	return out, sortedKeys(env)
}

func collectEnv(s string, into map[string]bool) {
	for _, m := range envRef.FindAllStringSubmatch(s, -1) {
		name := m[1]
		if name == "" {
			name = m[2]
		}
		if !slices.Contains(builtinEnv, name) {
			into[name] = true
		}
	}
}

// objectKeys 返回 JSON 对象（或其中 field 字段对象）的键。
func objectKeys(src json.RawMessage, field string) []string {
	obj := map[string]json.RawMessage{}
	if json.Unmarshal(src, &obj) != nil {
		return nil
	}
	if inner, ok := obj[field]; ok {
		sub := map[string]json.RawMessage{}
		if json.Unmarshal(inner, &sub) == nil {
			obj = sub
		}
	}
	return sortedKeys(obj)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortUnique(s *[]string) {
	slices.Sort(*s)
	*s = slices.Compact(*s)
	if *s == nil {
		*s = []string{}
	}
}
