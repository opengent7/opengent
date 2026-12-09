package capability

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/opengent7/opengent/server/internal/capability/magpiemarket"
)

const (
	MaxDiscoveredSkills     = 200
	maxFrontmatterReadBytes = 64 << 10
	MaxSkillContentBytes    = 512 << 10
)

// ParsedSkillInput represents a normalized remote git source parsed from user input
// (owner/repo, GitHub/GitLab tree/blob links, arbitrary HTTPS git URLs, or `npx skills add ...`).
type ParsedSkillInput struct {
	URL     string
	Ref     string
	Path    string
	SkillID string
}

// SkillFrontmatter holds parsed metadata from a SKILL.md YAML frontmatter block.
type SkillFrontmatter struct {
	Name        string
	Description string
	Error       string
}

// SkillCandidate is a discovered SKILL.md inside a git repo or zip archive.
type SkillCandidate struct {
	Path             string
	Name             string
	SuggestedName    string
	Description      string
	FrontmatterError string
}

var (
	githubShorthandRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9_.-]+$`)
	frontmatterNameRE = regexp.MustCompile(`^name[ \t]*:`)
)

// ParseSkillInput normalizes a Magpie-compatible skill source string into a validated HTTPS git source.
func ParseSkillInput(raw string) (ParsedSkillInput, error) {
	s, skillFlag := extractSkillsCLICommand(strings.TrimSpace(raw))
	s = strings.TrimSpace(s)
	if s == "" {
		return ParsedSkillInput{}, invalid("source input is required")
	}
	if strings.HasPrefix(s, "-") {
		return ParsedSkillInput{}, invalid("source input must not start with '-'")
	}
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") {
		return ParsedSkillInput{}, invalid("local filesystem paths are not supported; provide an HTTPS git repository URL, owner/repo, or upload a zip")
	}
	if strings.HasPrefix(strings.ToLower(s), "git@") || strings.HasPrefix(strings.ToLower(s), "ssh://") || strings.HasPrefix(strings.ToLower(s), "http://") {
		return ParsedSkillInput{}, invalid("only HTTPS git repository URLs or GitHub owner/repo shorthands are supported")
	}

	// GitHub shorthand: owner/repo (no dot in owner unless literal hostless repo; disallow host/path like gitlab.com/a/b here).
	if githubShorthandRE.MatchString(s) && !strings.Contains(strings.SplitN(s, "/", 2)[0], ".") {
		repo := strings.TrimSuffix(s, ".git")
		return ParsedSkillInput{
			URL:     "https://github.com/" + repo + ".git",
			SkillID: skillFlag,
		}, nil
	}

	// Allow bare github.com/owner/repo... without scheme for convenience.
	if strings.HasPrefix(strings.ToLower(s), "github.com/") || strings.HasPrefix(strings.ToLower(s), "www.github.com/") {
		s = "https://" + s
	}

	u, err := ValidateGitURL(s)
	if err != nil {
		return ParsedSkillInput{}, err
	}

	host := strings.ToLower(strings.TrimPrefix(u.Hostname(), "www."))
	cleanURLPath := strings.Trim(u.Path, "/")
	if cleanURLPath == "" {
		return ParsedSkillInput{}, invalid("git url must include a repository path")
	}
	if strings.HasSuffix(strings.ToLower(cleanURLPath), ".zip") {
		return ParsedSkillInput{}, invalid("direct .zip URLs are not supported; upload the zip file or provide a git repository URL")
	}

	out := ParsedSkillInput{SkillID: skillFlag}
	segs := strings.Split(cleanURLPath, "/")

	// GitHub tree/blob URL: https://github.com/owner/repo/(tree|blob)/<ref>[/<subpath>]
	if host == "github.com" && len(segs) >= 2 {
		owner, repo := segs[0], strings.TrimSuffix(segs[1], ".git")
		if owner == "" || repo == "" || strings.Contains(owner, "..") || strings.Contains(repo, "..") {
			return ParsedSkillInput{}, invalid("invalid GitHub repository URL")
		}
		out.URL = "https://github.com/" + owner + "/" + repo + ".git"
		if len(segs) >= 4 && (segs[2] == "tree" || segs[2] == "blob") {
			out.Ref = segs[3]
			if len(segs) > 4 {
				sub := strings.Join(segs[4:], "/")
				if segs[2] == "blob" {
					sub = path.Dir(sub)
					if sub == "." {
						sub = ""
					}
				}
				if sub != "" {
					cleaned, cerr := cleanPath(sub)
					if cerr != nil {
						return ParsedSkillInput{}, cerr
					}
					out.Path = cleaned
				}
			}
		} else if len(segs) > 2 {
			return ParsedSkillInput{}, invalid("unsupported GitHub URL path; use repository root, /tree/<ref>/<path>, or /blob/<ref>/<path>/SKILL.md")
		}
		if out.Path != "" && out.SkillID != "" {
			return ParsedSkillInput{}, invalid("path and --skill cannot both be specified")
		}
		return out, nil
	}

	// GitLab style: https://<host>/<group...>/<repo>/-/(tree|blob)/<ref>[/<subpath>]
	if dashIdx := slices.Index(segs, "-"); dashIdx >= 2 && dashIdx+2 < len(segs) && (segs[dashIdx+1] == "tree" || segs[dashIdx+1] == "blob") {
		repoPath := strings.Join(segs[:dashIdx], "/")
		baseU := &url.URL{Scheme: "https", Host: u.Host, Path: "/" + strings.TrimSuffix(repoPath, ".git") + ".git"}
		out.URL = baseU.String()
		out.Ref = segs[dashIdx+2]
		if dashIdx+3 < len(segs) {
			sub := strings.Join(segs[dashIdx+3:], "/")
			if segs[dashIdx+1] == "blob" {
				sub = path.Dir(sub)
				if sub == "." {
					sub = ""
				}
			}
			if sub != "" {
				cleaned, cerr := cleanPath(sub)
				if cerr != nil {
					return ParsedSkillInput{}, cerr
				}
				out.Path = cleaned
			}
		}
		if out.Path != "" && out.SkillID != "" {
			return ParsedSkillInput{}, invalid("path and --skill cannot both be specified")
		}
		return out, nil
	}

	out.URL = u.String()
	return out, nil
}

// extractSkillsCLICommand parses commands like:
//
//	npx skills add owner/repo --skill foo
//	npx -y skills add https://github.com/owner/repo -s foo
//	pnpm dlx skills add owner/repo
//	bunx skills add owner/repo
func extractSkillsCLICommand(input string) (source string, skillID string) {
	fields := splitShellWordsSimple(input)
	if len(fields) < 3 {
		return input, ""
	}
	i := 0
	switch fields[0] {
	case "npx":
		i = 1
		for i < len(fields) && strings.HasPrefix(fields[i], "-") {
			i++
		}
	case "bunx":
		i = 1
	case "pnpm":
		if len(fields) >= 4 && fields[1] == "dlx" {
			i = 2
		} else {
			return input, ""
		}
	default:
		return input, ""
	}
	if i+2 >= len(fields) || (fields[i] != "skills" && !strings.HasPrefix(fields[i], "skills@")) || fields[i+1] != "add" {
		return input, ""
	}
	i += 2
	for ; i < len(fields); i++ {
		tok := fields[i]
		switch {
		case tok == "--skill" || tok == "-s":
			if i+1 < len(fields) {
				skillID = fields[i+1]
				i++
			}
		case strings.HasPrefix(tok, "--skill="):
			skillID = strings.TrimPrefix(tok, "--skill=")
		case strings.HasPrefix(tok, "-"):
			continue
		case source == "":
			source = tok
		}
	}
	if source == "" {
		return input, ""
	}
	return source, skillID
}

func splitShellWordsSimple(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			if c == '\\' && quote == '"' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case ' ', '\t', '\n', '\r':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		case '"', '\'':
			quote = c
			inWord = true
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out
}

// ParseSkillFrontmatter parses name and description from a SKILL.md YAML frontmatter block (at most 64 KiB read).
func ParseSkillFrontmatter(data []byte) SkillFrontmatter {
	if len(data) > maxFrontmatterReadBytes {
		data = data[:maxFrontmatterReadBytes]
	}
	s := strings.TrimPrefix(string(data), "\uFEFF")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	rest, ok := strings.CutPrefix(s, "---\n")
	if !ok {
		return SkillFrontmatter{}
	}
	front, _, found := frontmatterBlock(rest)
	if !found {
		return SkillFrontmatter{}
	}
	var doc struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	var te *yaml.TypeError
	if err := yaml.Unmarshal([]byte(front), &doc); err != nil && !errors.As(err, &te) {
		return SkillFrontmatter{Error: err.Error()}
	}
	return SkillFrontmatter{
		Name:        strings.TrimSpace(doc.Name),
		Description: strings.Join(strings.Fields(doc.Description), " "),
	}
}

func frontmatterBlock(afterOpen string) (front string, afterClose string, ok bool) {
	// Closing delimiter must be on its own line: "---" followed by '\n' or EOF.
	lines := strings.Split(afterOpen, "\n")
	for i, line := range lines {
		if strings.TrimRight(line, " \t") == "---" {
			return strings.Join(lines[:i], "\n"), strings.Join(lines[i+1:], "\n"), true
		}
	}
	return "", "", false
}

// BuildSkillMarkdown produces a valid SKILL.md with yaml.Marshal frontmatter and markdown body.
// If body already begins with a YAML frontmatter block, its body is kept and name/description are normalized.
func BuildSkillMarkdown(name, description, body string) ([]byte, error) {
	name = strings.TrimSpace(name)
	description = strings.Join(strings.Fields(description), " ")
	if name == "" {
		return nil, invalid("skill name is required")
	}
	if len(body) > MaxSkillContentBytes {
		return nil, invalid("skill content must be at most %d bytes", MaxSkillContentBytes)
	}
	normalized := strings.ReplaceAll(strings.TrimPrefix(body, "\uFEFF"), "\r\n", "\n")
	if rest, ok := strings.CutPrefix(normalized, "---\n"); ok {
		if _, tail, closed := frontmatterBlock(rest); closed {
			normalized = strings.TrimLeft(tail, "\n")
		}
	}
	if strings.TrimSpace(normalized) == "" {
		normalized = "# " + name + "\n\n"
		if description != "" {
			normalized += description + "\n"
		} else {
			normalized += "Describe when and how the agent should use this skill.\n"
		}
	} else if !strings.HasSuffix(normalized, "\n") {
		normalized += "\n"
	}

	fm := struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description,omitempty"`
	}{
		Name:        name,
		Description: description,
	}
	head, err := yaml.Marshal(fm)
	if err != nil {
		return nil, fmt.Errorf("marshal skill frontmatter: %w", err)
	}
	var buf bytes.Buffer
	buf.WriteString("---\n")
	buf.Write(head)
	buf.WriteString("---\n\n")
	buf.WriteString(normalized)
	return buf.Bytes(), nil
}

// RewriteSkillFrontmatterName ensures SKILL.md's top-level YAML frontmatter `name` equals targetName.
// For valid YAML mappings it rewrites only the top-level `name` key via yaml.Node (never touching
// nested keys such as `metadata.name` and cleanly replacing multiline block scalars). For unparseable
// frontmatter it falls back to a column-0 `name:` rewrite; if no frontmatter exists, a minimal block
// is prepended.
func RewriteSkillFrontmatterName(data []byte, targetName string) ([]byte, error) {
	targetName = strings.TrimSpace(targetName)
	if targetName == "" {
		return data, nil
	}
	hasBOM := bytes.HasPrefix(data, []byte("\uFEFF"))
	raw := strings.TrimPrefix(string(data), "\uFEFF")
	crlf := strings.Contains(raw, "\r\n")
	norm := strings.ReplaceAll(raw, "\r\n", "\n")

	encodedName, err := yaml.Marshal(struct {
		Name string `yaml:"name"`
	}{Name: targetName})
	if err != nil {
		return nil, fmt.Errorf("marshal frontmatter name: %w", err)
	}
	nameLine := strings.TrimRight(string(encodedName), "\n")

	var rebuilt string
	if rest, ok := strings.CutPrefix(norm, "---\n"); ok {
		if front, tail, closed := frontmatterBlock(rest); closed {
			fm := ParseSkillFrontmatter([]byte(norm))
			if fm.Error == "" && fm.Name == targetName {
				return data, nil
			}
			if rewrittenFront, ok := rewriteTopLevelYAMLName(front, targetName); ok {
				rebuilt = "---\n" + rewrittenFront + "\n---\n" + tail
			} else {
				lines := strings.Split(front, "\n")
				replaced := false
				for i, line := range lines {
					if frontmatterNameRE.MatchString(line) {
						lines[i] = nameLine
						replaced = true
						break
					}
				}
				if !replaced {
					if len(lines) == 1 && lines[0] == "" {
						lines = []string{nameLine}
					} else {
						lines = append([]string{nameLine}, lines...)
					}
				}
				rebuilt = "---\n" + strings.Join(lines, "\n") + "\n---\n" + tail
			}
		}
	}
	if rebuilt == "" {
		rebuilt = "---\n" + nameLine + "\n---\n\n" + strings.TrimLeft(norm, "\n")
	}
	if crlf {
		rebuilt = strings.ReplaceAll(rebuilt, "\n", "\r\n")
	}
	if hasBOM {
		rebuilt = "\uFEFF" + rebuilt
	}
	return []byte(rebuilt), nil
}

func rewriteTopLevelYAMLName(front, targetName string) (string, bool) {
	if strings.TrimSpace(front) == "" {
		return "", false
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(front), &doc); err != nil {
		return "", false
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return "", false
	}
	mapping := doc.Content[0]
	valNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: targetName}
	found := false
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		k := mapping.Content[i]
		if k.Kind == yaml.ScalarNode && k.Value == "name" {
			oldVal := mapping.Content[i+1]
			valNode.HeadComment = oldVal.HeadComment
			valNode.LineComment = oldVal.LineComment
			valNode.FootComment = oldVal.FootComment
			mapping.Content[i+1] = valNode
			found = true
			break
		}
	}
	if !found {
		keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "name"}
		mapping.Content = append([]*yaml.Node{keyNode, valNode}, mapping.Content...)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		_ = enc.Close()
		return "", false
	}
	if err := enc.Close(); err != nil {
		return "", false
	}
	return strings.TrimRight(buf.String(), "\n"), true
}

// DiscoverSkillsInFiles scans an archive/file map for SKILL.md entries up to depth 6,
// respecting Magpie's collection semantics (nested skills inside a skill are skipped unless
// the parent has 2+ direct child skills).
func DiscoverSkillsInFiles(fs Files, baseDir string) ([]SkillCandidate, bool, error) {
	baseDir = strings.Trim(strings.TrimPrefix(baseDir, "./"), "/")
	if baseDir != "" {
		if _, err := cleanPath(baseDir); err != nil {
			return nil, false, err
		}
	}
	rawDirs := []string{}
	byDir := map[string][]byte{}
	for p, f := range fs {
		if path.Base(p) != "SKILL.md" {
			continue
		}
		dir := path.Dir(p)
		if dir == "." {
			dir = ""
		}
		rel := dir
		if baseDir != "" {
			if dir == baseDir {
				rel = ""
			} else if cut, ok := strings.CutPrefix(dir, baseDir+"/"); ok {
				rel = cut
			} else {
				continue
			}
		}
		if skipSkillRelDir(rel) {
			continue
		}
		rawDirs = append(rawDirs, dir)
		byDir[dir] = f.Data
	}
	filtered := filterSkillDirs(rawDirs)
	truncated := len(filtered) > MaxDiscoveredSkills
	if truncated {
		filtered = filtered[:MaxDiscoveredSkills]
	}
	out := make([]SkillCandidate, 0, len(filtered))
	for _, dir := range filtered {
		out = append(out, buildSkillCandidate(dir, byDir[dir]))
	}
	return out, truncated, nil
}

func skipSkillRelDir(rel string) bool {
	if rel == "" {
		return false
	}
	parts := strings.Split(rel, "/")
	if len(parts) > maxSkillDiscoveryDepth {
		return true
	}
	for _, seg := range parts {
		if seg == ".git" || seg == "node_modules" || seg == "__MACOSX" {
			return true
		}
	}
	return false
}

// filterSkillDirs sorts candidate skill directories and drops a SKILL.md nested inside
// another skill unless that outer directory is a collection holding 2+ direct child skills.
func filterSkillDirs(dirs []string) []string {
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	isCollection := func(outer string) bool {
		n := 0
		for _, d := range dirs {
			var below string
			if outer == "" {
				below = d
			} else if rest, ok := strings.CutPrefix(d, outer+"/"); ok {
				below = rest
			}
			if below == "" || strings.Contains(below, "/") {
				continue
			}
			n++
			if n > 1 {
				return true
			}
		}
		return false
	}
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		nested := slices.ContainsFunc(out, func(o string) bool {
			return (o == "" && d != "" || (o != "" && strings.HasPrefix(d, o+"/"))) && !isCollection(o)
		})
		if !nested {
			out = append(out, d)
		}
	}
	return out
}

func buildSkillCandidate(dir string, raw []byte) SkillCandidate {
	fm := ParseSkillFrontmatter(raw)
	fallback := ""
	if dir != "" {
		fallback = path.Base(dir)
	}
	displayName := fm.Name
	if displayName == "" {
		displayName = fallback
	}
	if displayName == "" {
		displayName = "skill"
	}
	suggestedSource := fm.Name
	if suggestedSource == "" || dropsNonASCIILetters(suggestedSource) {
		if fallback != "" {
			suggestedSource = fallback
		}
	}
	suggested := magpiemarket.SlugifyName(suggestedSource)
	desc := truncateRunes(fm.Description, 500)
	return SkillCandidate{
		Path:             dir,
		Name:             displayName,
		SuggestedName:    suggested,
		Description:      desc,
		FrontmatterError: fm.Error,
	}
}

func dropsNonASCIILetters(s string) bool {
	for _, r := range s {
		if r > 127 {
			return true
		}
	}
	return false
}

func truncateRunes(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:maxLen-1])) + "…"
}
