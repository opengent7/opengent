package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
)

var (
	generatedHeaderRe = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)
	goDirectiveRe     = regexp.MustCompile(`^//(?:go:[a-z0-9]+(?:\s.*)?|\+build\s+\S.*| \+build\s+\S.*|line\s+\S.*)$`)
	k8sDirectiveRe    = regexp.MustCompile(`^//\s*\+(?:kubebuilder:[a-zA-Z0-9_.:=-]+|k8s:[a-zA-Z0-9_.:=-]+|groupName=\S+|genclient(?::\S+)?).*$`)
	nolintDirectiveRe = regexp.MustCompile(`^//\s*nolint:[a-zA-Z0-9_,-]+(?:\s*//.*)?$`)
	reviveDirectiveRe = regexp.MustCompile(`^//\s*revive:[a-zA-Z0-9_:-]+(?:\s.*)?$`)
	externalPrefixRe  = regexp.MustCompile(`^// external: \S`)
	bannedMarkerRe    = regexp.MustCompile(`(?i)\b(?:TODO|FIXME|HACK|XXX)\b`)
	licenseMarkerRe   = regexp.MustCompile(`(?i)(?:SPDX-License-Identifier:|Copyright\b|Licensed under\b|LICENSE\.[a-zA-Z0-9_-]+|[（(]MIT[,，\s)])`)
	exampleOutputRe   = regexp.MustCompile(`^//\s*(?:Unordered )?[Oo]utput:\s*$`)
)

type Violation struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Reason string `json:"reason"`
	Text   string `json:"text"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fsFlags := flag.NewFlagSet("commentlint", flag.ContinueOnError)
	fsFlags.SetOutput(stderr)
	jsonOut := fsFlags.Bool("json", false, "output violations as JSON")
	summaryOnly := fsFlags.Bool("summary", false, "output file count and violation count only")
	if err := fsFlags.Parse(args); err != nil {
		return 2
	}
	roots := fsFlags.Args()
	if len(roots) == 0 {
		roots = []string{"."}
	}

	var violations []Violation
	for _, root := range roots {
		vs, err := checkRoot(root)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "commentlint: %v\n", err)
			return 2
		}
		violations = append(violations, vs...)
	}

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].File != violations[j].File {
			return violations[i].File < violations[j].File
		}
		return violations[i].Line < violations[j].Line
	})

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(violations)
	} else if *summaryOnly {
		files := map[string]struct{}{}
		for _, v := range violations {
			files[v.File] = struct{}{}
		}
		_, _ = fmt.Fprintf(stdout, "violations=%d files=%d\n", len(violations), len(files))
	} else {
		for _, v := range violations {
			_, _ = fmt.Fprintf(stdout, "%s:%d: %s (%s)\n", v.File, v.Line, v.Reason, truncate(v.Text, 100))
		}
	}

	if len(violations) > 0 {
		return 1
	}
	return 0
}

func checkRoot(root string) ([]Violation, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return checkFile(root)
	}

	var paths []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if shouldSkipDir(path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || isGeneratedFilename(d.Name()) {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, nil
	}

	workers := min(max(runtime.GOMAXPROCS(0), 1), len(paths))
	if workers == 1 {
		var violations []Violation
		for _, p := range paths {
			vs, cerr := checkFile(p)
			if cerr != nil {
				return nil, cerr
			}
			violations = append(violations, vs...)
		}
		return violations, nil
	}

	type fileResult struct {
		violations []Violation
		err        error
	}

	idxCh := make(chan int, len(paths))
	for i := range paths {
		idxCh <- i
	}
	close(idxCh)

	results := make([]fileResult, len(paths))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range idxCh {
				vs, cerr := checkFile(paths[idx])
				results[idx] = fileResult{violations: vs, err: cerr}
			}
		}()
	}
	wg.Wait()

	var violations []Violation
	for _, res := range results {
		if res.err != nil {
			return nil, res.err
		}
		violations = append(violations, res.violations...)
	}
	return violations, nil
}

func shouldSkipDir(path, name string) bool {
	switch name {
	case ".git", ".build", "vendor", "node_modules", "testdata":
		return true
	}
	slash := filepath.ToSlash(path)
	for _, excluded := range []string{
		"internal/http/gen",
		"internal/store/sqlc",
		"proto/gen",
		"sdk/go/gen",
	} {
		if slash == excluded ||
			strings.HasPrefix(slash, excluded+"/") ||
			strings.HasSuffix(slash, "/"+excluded) ||
			strings.Contains(slash, "/"+excluded+"/") {
			return true
		}
	}
	return false
}

func isGeneratedFilename(name string) bool {
	return strings.HasPrefix(name, "zz_generated.") ||
		strings.HasSuffix(name, ".gen.go") ||
		strings.HasSuffix(name, ".pb.go") ||
		strings.HasSuffix(name, "_gen.go")
}

func checkFile(path string) ([]Violation, error) {
	src, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // CLI checks user-specified source paths
	if err != nil {
		return nil, err
	}
	return checkSource(path, src)
}

func checkSource(path string, src []byte) ([]Violation, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(file.Comments) == 0 {
		return nil, nil
	}
	pkgLine := fset.Position(file.Package).Line
	if isGeneratedGroups(fset, file.Comments, pkgLine) {
		return nil, nil
	}

	exampleRanges := collectExampleRanges(fset, path, file)

	var violations []Violation
	for _, group := range file.Comments {
		violations = append(violations, checkCommentGroup(fset, path, group, pkgLine, exampleRanges)...)
	}
	return violations, nil
}

func isGeneratedGroups(fset *token.FileSet, groups []*ast.CommentGroup, pkgLine int) bool {
	for _, group := range groups {
		if pkgLine > 0 && fset.Position(group.Pos()).Line >= pkgLine {
			break
		}
		for _, c := range group.List {
			if generatedHeaderRe.MatchString(strings.TrimSpace(c.Text)) {
				return true
			}
		}
	}
	return false
}

type lineRange struct {
	start int
	end   int
}

func collectExampleRanges(fset *token.FileSet, path string, file *ast.File) []lineRange {
	if !strings.HasSuffix(path, "_test.go") {
		return nil
	}
	var ranges []lineRange
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || !strings.HasPrefix(fn.Name.Name, "Example") {
			continue
		}
		ranges = append(ranges, lineRange{
			start: fset.Position(fn.Body.Pos()).Line,
			end:   fset.Position(fn.Body.End()).Line,
		})
	}
	return ranges
}

func inRanges(line int, ranges []lineRange) bool {
	for _, r := range ranges {
		if line >= r.start && line <= r.end {
			return true
		}
	}
	return false
}

func checkCommentGroup(fset *token.FileSet, path string, group *ast.CommentGroup, pkgLine int, exampleRanges []lineRange) []Violation {
	if len(group.List) == 0 {
		return nil
	}
	groupStartLine := fset.Position(group.Pos()).Line
	if groupStartLine < pkgLine && isLicenseHeader(group) {
		return nil
	}
	if inRanges(groupStartLine, exampleRanges) && exampleOutputRe.MatchString(strings.TrimSpace(group.List[0].Text)) {
		return nil
	}

	var violations []Violation
	inExternal := false
	for _, c := range group.List {
		line := fset.Position(c.Pos()).Line
		text := strings.TrimSpace(c.Text)

		if strings.HasPrefix(text, "/*") {
			inExternal = false
			violations = append(violations, Violation{
				File:   path,
				Line:   line,
				Reason: "disallowed block comment; only license headers, directives, or '// external: <reason>' are permitted",
				Text:   text,
			})
			continue
		}

		if isDirective(text) {
			inExternal = false
			continue
		}

		if externalPrefixRe.MatchString(text) {
			if bannedMarkerRe.MatchString(text) {
				inExternal = false
				violations = append(violations, Violation{
					File:   path,
					Line:   line,
					Reason: "external comment must not contain TODO/FIXME/HACK/XXX",
					Text:   text,
				})
				continue
			}
			inExternal = true
			continue
		}

		if inExternal {
			if bannedMarkerRe.MatchString(text) {
				violations = append(violations, Violation{
					File:   path,
					Line:   line,
					Reason: "external comment must not contain TODO/FIXME/HACK/XXX",
					Text:   text,
				})
			}
			continue
		}

		reason := "disallowed comment; remove or refactor code, or prefix with '// external: <reason>' for uncontrollable external factors"
		if strings.HasPrefix(text, "//nolint") || strings.HasPrefix(text, "// nolint") {
			reason = "bare nolint directive must specify linter names (e.g. '//nolint:gosec')"
		}
		violations = append(violations, Violation{
			File:   path,
			Line:   line,
			Reason: reason,
			Text:   text,
		})
	}
	return violations
}

func isLicenseHeader(group *ast.CommentGroup) bool {
	for _, c := range group.List {
		if licenseMarkerRe.MatchString(c.Text) {
			return true
		}
	}
	return false
}

func isDirective(text string) bool {
	return goDirectiveRe.MatchString(text) ||
		k8sDirectiveRe.MatchString(text) ||
		nolintDirectiveRe.MatchString(text) ||
		reviveDirectiveRe.MatchString(text)
}

func truncate(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen]) + "..."
}
