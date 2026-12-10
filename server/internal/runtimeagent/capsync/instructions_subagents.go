package capsync

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"

	"github.com/opengent7/opengent/server/internal/domain"
)

const (
	managedInstructionStart = "<!-- OPENGENT:MANAGED:START -->"
	managedInstructionEnd   = "<!-- OPENGENT:MANAGED:END -->"
	cursorMDCFrontmatter    = "---\ndescription: OpenGent managed rules\nalwaysApply: true\n---\n\n"
)

func rejectSymlink(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to follow symlink at %s", path)
	}
	return nil
}

// SyncInstructions 将平台托管的 Instructions 合并到目标 Markdown/MDC 文件的托管区块，保留区块外成员手写内容。
func SyncInstructions(e Env, relPath string, items []Instruction) error {
	target := e.Path(relPath)
	if err := rejectSymlink(filepath.Dir(target)); err != nil {
		return err
	}
	if err := rejectSymlink(target); err != nil {
		return err
	}
	raw, err := os.ReadFile(target) //nolint:gosec // 路径固定在实例家目录下且已拒绝软链
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	existing := string(raw)
	isCursorMDC := strings.HasSuffix(strings.ToLower(relPath), ".mdc")
	if len(items) == 0 {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		cleaned := stripManagedBlock(existing)
		if isCursorMDC && strings.TrimSpace(strings.TrimPrefix(cleaned, strings.TrimSpace(cursorMDCFrontmatter))) == "" {
			cleaned = ""
		}
		if cleaned == existing {
			return nil
		}
		if strings.TrimSpace(cleaned) == "" {
			if rerr := os.Remove(target); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				return rerr
			}
			return nil
		}
		return writeAtomicFile(target, []byte(cleaned), 0o644)
	}

	sorted := append([]Instruction(nil), items...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Name != sorted[j].Name {
			return sorted[i].Name < sorted[j].Name
		}
		return sorted[i].ID < sorted[j].ID
	})

	var block strings.Builder
	block.WriteString(managedInstructionStart)
	block.WriteString("\n")
	for idx, it := range sorted {
		if idx > 0 {
			block.WriteString("\n---\n\n")
		}
		cleanContent := strings.ReplaceAll(strings.TrimSpace(it.Content), managedInstructionStart, "")
		cleanContent = strings.ReplaceAll(cleanContent, managedInstructionEnd, "")
		block.WriteString("<!-- opengent-instruction: ")
		block.WriteString(it.Name)
		block.WriteString(" -->\n")
		block.WriteString(strings.TrimSpace(cleanContent))
		block.WriteString("\n")
	}
	block.WriteString(managedInstructionEnd)

	merged := replaceManagedBlock(existing, block.String())
	if isCursorMDC && !strings.HasPrefix(strings.TrimLeft(merged, "\r\n"), "---\n") {
		merged = cursorMDCFrontmatter + strings.TrimLeft(merged, "\r\n")
	}
	if merged == existing && !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { //nolint:gosec // Agent 需要读取指令目录
		return err
	}
	return writeAtomicFile(target, []byte(merged), 0o644)
}

func stripManagedBlock(src string) string {
	s := strings.Index(src, managedInstructionStart)
	if s < 0 {
		return src
	}
	eIdx := strings.Index(src[s:], managedInstructionEnd)
	var after string
	if eIdx < 0 {
		// Corrupt/truncated managed block without END marker: strip from START to EOF safely.
		after = ""
	} else {
		end := s + eIdx + len(managedInstructionEnd)
		after = strings.TrimLeft(src[end:], "\r\n")
	}
	before := strings.TrimRight(src[:s], "\r\n")
	switch {
	case before == "" && after == "":
		return ""
	case before == "":
		return after + "\n"
	case after == "":
		return before + "\n"
	default:
		return before + "\n\n" + after + "\n"
	}
}

func replaceManagedBlock(src, block string) string {
	s := strings.Index(src, managedInstructionStart)
	if s >= 0 {
		if eIdx := strings.Index(src[s:], managedInstructionEnd); eIdx >= 0 {
			end := s + eIdx + len(managedInstructionEnd)
			out := src[:s] + block + src[end:]
			if !strings.HasSuffix(out, "\n") {
				out += "\n"
			}
			return out
		}
		// Corrupt block missing END marker: replace from START to EOF cleanly instead of duplicating blocks.
		out := src[:s] + block + "\n"
		return out
	}
	trimmed := strings.TrimRight(src, "\r\n")
	if trimmed == "" {
		return block + "\n"
	}
	return trimmed + "\n\n" + block + "\n"
}

type managedSubagentsManifest struct {
	Files []string `json:"files"`
}

func subagentFileExt(agent string) (string, bool) {
	switch agent {
	case "codex":
		return ".toml", true
	case "claude-code", "cursor", "opencode", "antigravity", "qwen-code":
		return ".md", true
	default:
		return "", false
	}
}

// SyncSubagents 将平台托管的 Subagents 按各 Agent 原生格式写入子代理目录（Codex 为 <name>.toml，其他支持的 Agent 为 <name>.md + YAML frontmatter），并按需清理废弃/非托管条目。
func SyncSubagents(e Env, dirRel, agent string, items []Subagent, managedOnly bool) error {
	ext, ok := subagentFileExt(agent)
	if !ok {
		if len(items) > 0 && e.Report != nil {
			e.Report.Warn("%s does not support managed subagent files; skipped %d subagent(s)", agent, len(items))
		}
		return nil
	}

	dir := e.Path(dirRel)
	if err := rejectSymlink(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := rejectSymlink(dir); err != nil {
		return err
	}
	manifestPath := filepath.Join(dir, MarkerFile)
	if err := rejectSymlink(manifestPath); err != nil {
		return err
	}
	var prev managedSubagentsManifest
	if raw, err := os.ReadFile(manifestPath); err == nil { //nolint:gosec // 实例家目录固定路径且已拒绝软链
		_ = json.Unmarshal(raw, &prev)
	}
	prevSet := make(map[string]bool, len(prev.Files))
	for _, f := range prev.Files {
		prevSet[f] = true
	}

	want := make(map[string]Subagent, len(items))
	for _, it := range items {
		// Defense-in-depth against path traversal even if caller did not pre-validate Name.
		if !domain.ValidCapabilityName(it.Name) {
			if e.Report != nil {
				e.Report.Warn("%s subagent skipped due to invalid name %q", agent, it.Name)
			}
			continue
		}
		want[it.Name+ext] = it
	}

	if len(want) == 0 && len(prevSet) == 0 && !managedOnly {
		return nil
	}
	if len(want) > 0 {
		if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // Agent 需要读取子代理目录
			return err
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, ent := range entries {
		name := ent.Name()
		if name == MarkerFile || ent.IsDir() || !strings.HasSuffix(name, ext) {
			continue
		}
		if _, keep := want[name]; keep {
			continue
		}
		if prevSet[name] || managedOnly {
			if rerr := os.Remove(filepath.Join(dir, name)); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				return rerr
			}
			if !prevSet[name] && e.Report != nil {
				e.Report.Removed = append(e.Report.Removed, agent+" subagent "+strings.TrimSuffix(name, ext))
			}
		}
	}

	wantKeys := make([]string, 0, len(want))
	for fileName := range want {
		wantKeys = append(wantKeys, fileName)
	}
	sort.Strings(wantKeys)

	var managedFiles []string
	for _, fileName := range wantKeys {
		it := want[fileName]
		var content string
		var rerr error
		if agent == "codex" {
			content, rerr = renderSubagentTOML(it)
		} else {
			content, rerr = renderSubagentMarkdown(agent, it)
		}
		if rerr != nil {
			return rerr
		}
		p := filepath.Join(dir, fileName)
		if err := rejectSymlink(p); err != nil {
			return err
		}
		if !managedOnly && !prevSet[fileName] {
			if _, serr := os.Lstat(p); serr == nil {
				if e.Report != nil {
					e.Report.Warn("%s subagent %s: skipping existing unmanaged file %s", agent, it.Name, fileName)
				}
				continue
			}
		}
		managedFiles = append(managedFiles, fileName)
		if cur, rerr := os.ReadFile(p); rerr == nil && string(cur) == content { //nolint:gosec // 实例家目录固定路径且已拒绝软链
			continue
		}
		if err := writeAtomicFile(p, []byte(content), 0o644); err != nil {
			return err
		}
	}
	sort.Strings(managedFiles)

	if len(managedFiles) == 0 {
		if rerr := os.Remove(manifestPath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return rerr
		}
		return nil
	}
	mraw, _ := json.Marshal(managedSubagentsManifest{Files: managedFiles})
	return writeAtomicFile(manifestPath, mraw, 0o644)
}

// renderSubagentTOML renders a Codex agent role file (.codex/agents/<name>.toml).
// Aligned with Codex codex-rs/agent-roles and Magpie library.codexRole.
func renderSubagentTOML(a Subagent) (string, error) {
	desc := strings.TrimSpace(a.Description)
	if desc == "" {
		desc = a.Name
	}
	type codexRoleTOML struct {
		Name                  string `toml:"name"`
		Description           string `toml:"description"`
		Model                 string `toml:"model,omitempty"`
		Effort                string `toml:"model_reasoning_effort,omitempty"`
		DeveloperInstructions string `toml:"developer_instructions,multiline"`
	}
	effort := strings.TrimSpace(a.Effort)
	// Codex ReasoningEffort caps at "xhigh"; downgrade Claude Code's "max" cleanly.
	if effort == "max" {
		effort = "xhigh"
	}
	raw, err := toml.Marshal(codexRoleTOML{
		Name:                  a.Name,
		Description:           desc,
		Model:                 strings.TrimSpace(a.Model),
		Effort:                effort,
		DeveloperInstructions: strings.TrimRight(strings.TrimSpace(a.Prompt), "\n") + "\n",
	})
	if err != nil {
		return "", fmt.Errorf("encode codex subagent %s: %w", a.Name, err)
	}
	return string(raw), nil
}

func renderSubagentMarkdown(agent string, a Subagent) (string, error) {
	// Use yaml.v3 encoder instead of fmt.Fprintf so special characters/newlines in description, model, or tools can never inject frontmatter keys.
	var fmBytes []byte
	var err error
	switch agent {
	case "opencode":
		// OpenCode expects mode: subagent and tools as a map of tool -> true.
		type openCodeFrontmatter struct {
			Description string          `yaml:"description,omitempty"`
			Mode        string          `yaml:"mode"`
			Model       string          `yaml:"model,omitempty"`
			Tools       map[string]bool `yaml:"tools,omitempty"`
		}
		fm := openCodeFrontmatter{
			Description: strings.TrimSpace(a.Description),
			Mode:        "subagent",
			Model:       strings.TrimSpace(a.Model),
		}
		if len(a.Tools) > 0 {
			fm.Tools = make(map[string]bool, len(a.Tools))
			for _, t := range a.Tools {
				if clean := strings.TrimSpace(t); clean != "" {
					fm.Tools[clean] = true
				}
			}
		}
		fmBytes, err = yaml.Marshal(fm)
	case "antigravity", "qwen-code":
		// Antigravity / Gemini / Qwen expect tools as a YAML string list.
		type listToolsFrontmatter struct {
			Name        string   `yaml:"name"`
			Description string   `yaml:"description,omitempty"`
			Model       string   `yaml:"model,omitempty"`
			Tools       []string `yaml:"tools,omitempty"`
		}
		fm := listToolsFrontmatter{
			Name:        a.Name,
			Description: strings.TrimSpace(a.Description),
			Model:       strings.TrimSpace(a.Model),
			Tools:       a.Tools,
		}
		fmBytes, err = yaml.Marshal(fm)
	default:
		// Claude Code & Cursor expect comma-separated tools string; Claude Code also supports reasoning effort.
		type claudeFrontmatter struct {
			Name        string `yaml:"name"`
			Description string `yaml:"description,omitempty"`
			Model       string `yaml:"model,omitempty"`
			Effort      string `yaml:"effort,omitempty"`
			Tools       string `yaml:"tools,omitempty"`
		}
		fm := claudeFrontmatter{
			Name:        a.Name,
			Description: strings.TrimSpace(a.Description),
			Model:       strings.TrimSpace(a.Model),
		}
		if agent == "claude-code" {
			fm.Effort = strings.TrimSpace(a.Effort)
		}
		if len(a.Tools) > 0 {
			fm.Tools = strings.Join(a.Tools, ", ")
		}
		fmBytes, err = yaml.Marshal(fm)
	}
	if err != nil {
		return "", fmt.Errorf("encode subagent frontmatter %s: %w", a.Name, err)
	}
	var b strings.Builder
	b.WriteString("---\n")
	b.Write(fmBytes)
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimSpace(a.Prompt))
	b.WriteString("\n")
	return b.String(), nil
}

// writeAtomicFile creates an exclusive random temp file in the target directory (refusing pre-planted symlinks) and renames atomically.
func writeAtomicFile(path string, data []byte, perm os.FileMode) error {
	if err := rejectSymlink(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".opengent-tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
