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

type ParsedSkillInput struct {
	URL     string
	Ref     string
	Path    string
	SkillID string
}

type SkillFrontmatter struct {
	Name        string
	Description string
	Error       string
}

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

	if githubShorthandRE.MatchString(s) && !strings.Contains(strings.SplitN(s, "/", 2)[0], ".") {
		repo := strings.TrimSuffix(s, ".git")
		return ParsedSkillInput{
			URL:     "https://github.com/" + repo + ".git",
			SkillID: skillFlag,
		}, nil
	}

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

	if host == "github.com" && len(segs) >= 2 {
		owner, repo := segs[0], strings.TrimSuffix(segs[1], ".git")
		if owner == "" || repo == "" || strings.Contains(owner, "..") || strings.Contains(repo, "..") {
			return ParsedSkillInput{}, invalid("invalid GitHub repository URL")
		}
		out.URL = "https://github.com/" + owner + "/" + repo + ".git"
		if len(segs) >= 4 && (segs[2] == "tree" || segs[2] == "blob") {
			out.Ref = segs[3]
			cleaned, cerr := parseSkillSubpath(segs[2], segs[4:], out.SkillID)
			if cerr != nil {
				return ParsedSkillInput{}, cerr
			}
			out.Path = cleaned
		} else if len(segs) > 2 {
			return ParsedSkillInput{}, invalid("unsupported GitHub URL path; use repository root, /tree/<ref>/<path>, or /blob/<ref>/<path>/SKILL.md")
		}
		return out, nil
	}

	if dashIdx := slices.Index(segs, "-"); dashIdx >= 2 && dashIdx+2 < len(segs) && (segs[dashIdx+1] == "tree" || segs[dashIdx+1] == "blob") {
		repoPath := strings.Join(segs[:dashIdx], "/")
		baseU := &url.URL{Scheme: "https", Host: u.Host, Path: "/" + strings.TrimSuffix(repoPath, ".git") + ".git"}
		out.URL = baseU.String()
		out.Ref = segs[dashIdx+2]
		cleaned, cerr := parseSkillSubpath(segs[dashIdx+1], segs[dashIdx+3:], out.SkillID)
		if cerr != nil {
			return ParsedSkillInput{}, cerr
		}
		out.Path = cleaned
		return out, nil
	}

	out.URL = u.String()
	return out, nil
}

func parseSkillSubpath(kind string, segs []string, skillID string) (string, error) {
	var cleaned string
	if len(segs) > 0 {
		sub := strings.Join(segs, "/")
		if kind == "blob" {
			sub = path.Dir(sub)
			if sub == "." {
				sub = ""
			}
		}
		if sub != "" {
			var err error
			cleaned, err = cleanPath(sub)
			if err != nil {
				return "", err
			}
		}
	}
	if cleaned != "" && skillID != "" {
		return "", invalid("path and --skill cannot both be specified")
	}
	return cleaned, nil
}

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
	lines := strings.Split(afterOpen, "\n")
	for i, line := range lines {
		if strings.TrimRight(line, " \t") == "---" {
			return strings.Join(lines[:i], "\n"), strings.Join(lines[i+1:], "\n"), true
		}
	}
	return "", "", false
}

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
		rel, ok := skillRelDir(dir, baseDir)
		if !ok || skipSkillRelDir(rel) {
			continue
		}
		rawDirs = append(rawDirs, dir)
		byDir[dir] = f.Data
	}
	out, truncated := buildSkillCandidates(rawDirs, byDir, "")
	return out, truncated, nil
}

func skillRelDir(dir, baseDir string) (string, bool) {
	if baseDir == "" {
		return dir, true
	}
	if dir == baseDir {
		return "", true
	}
	return strings.CutPrefix(dir, baseDir+"/")
}

func buildSkillCandidates(rawDirs []string, byDir map[string][]byte, skillID string) ([]SkillCandidate, bool) {
	filtered := filterSkillDirs(rawDirs)
	if want := strings.TrimSpace(skillID); want != "" {
		filtered = matchSkillDirs(filtered, byDir, want)
	}
	truncated := len(filtered) > MaxDiscoveredSkills
	if truncated {
		filtered = filtered[:MaxDiscoveredSkills]
	}
	out := make([]SkillCandidate, 0, len(filtered))
	for _, dir := range filtered {
		out = append(out, buildSkillCandidate(dir, byDir[dir]))
	}
	return out, truncated
}

func matchSkillDirs(dirs []string, byDir map[string][]byte, want string) []string {
	var fmMatch, dirMatch []string
	for _, dir := range dirs {
		fm := ParseSkillFrontmatter(byDir[dir])
		if fm.Name != "" && strings.EqualFold(fm.Name, want) {
			fmMatch = append(fmMatch, dir)
		} else if dir != "" && strings.EqualFold(path.Base(dir), want) {
			dirMatch = append(dirMatch, dir)
		}
	}
	if len(fmMatch) > 0 {
		return fmMatch
	}
	return dirMatch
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

func inSlashInterval(d, o string) bool {
	return len(d) > len(o) && d[len(o)] <= '/' && strings.HasPrefix(d, o)
}

func filterSkillDirs(dirs []string) []string {
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	if len(dirs) <= 1 {
		out := make([]string, len(dirs))
		copy(out, dirs)
		return out
	}

	rootChildren := 0
	childCount := make(map[string]uint8)
	for _, d := range dirs {
		idx := strings.LastIndexByte(d, '/')
		if idx < 0 {
			if d != "" {
				rootChildren++
			}
			continue
		}
		if idx > 0 && idx+1 < len(d) {
			parent := d[:idx]
			if childCount[parent] < 2 {
				childCount[parent]++
			}
		}
	}
	if dirs[0] == "" && rootChildren <= 1 {
		return []string{""}
	}

	out := make([]string, 0, len(dirs))
	var active []string
	for i, d := range dirs {
		for len(active) > 0 && !inSlashInterval(d, active[len(active)-1]) {
			active = active[:len(active)-1]
		}
		if len(active) > 0 && d[len(active[len(active)-1])] == '/' {
			continue
		}
		out = append(out, d)
		if d != "" && childCount[d] <= 1 && i+1 < len(dirs) && inSlashInterval(dirs[i+1], d) {
			active = append(active, d)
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
