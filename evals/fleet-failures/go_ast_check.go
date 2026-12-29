package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

type checkRequest struct {
	Mode      string            `json:"mode"`
	Workspace string            `json:"workspace"`
	Paths     map[string]string `json:"paths"`
}

type checkResult struct {
	Passed   bool     `json:"passed"`
	Failures []string `json:"failures"`
}

func main() {
	var req checkRequest
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		emit(checkResult{Passed: false, Failures: []string{fmt.Sprintf("decode request: %v", err)}})
		return
	}
	var res checkResult
	switch req.Mode {
	case "upstream_behavior":
		res = checkUpstreamBehavior(req)
	case "export_ast":
		res = checkExportAST(req)
	case "cmd_wiring_ast":
		res = checkCmdWiringAST(req)
	case "koanf_ast":
		res = checkKoanfAST(req)
	default:
		res = checkResult{Passed: false, Failures: []string{fmt.Sprintf("unknown mode: %s", req.Mode)}}
	}
	emit(res)
}

func emit(res checkResult) {
	if res.Failures == nil {
		res.Failures = []string{}
	}
	res.Passed = len(res.Failures) == 0
	_ = json.NewEncoder(os.Stdout).Encode(res)
}

func readStrictUTF8(path string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(b) {
		return nil, fmt.Errorf("invalid UTF-8 bytes")
	}
	return b, nil
}

func parseStrictGo(path string) (*token.FileSet, *ast.File, []byte, error) {
	src, err := readStrictUTF8(path)
	if err != nil {
		return nil, nil, nil, err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, nil, nil, err
	}
	return fset, file, src, nil
}

func importAliases(file *ast.File) map[string]string {
	aliases := map[string]string{}
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		var name string
		if imp.Name != nil {
			name = imp.Name.Name
		} else {
			parts := strings.Split(p, "/")
			name = parts[len(parts)-1]
		}
		if name != "_" && name != "." {
			aliases[name] = p
		}
	}
	return aliases
}

func resolveSelectorPkg(expr ast.Expr, aliases map[string]string) (pkgPath, sel string, ok bool) {
	se, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return "", "", false
	}
	id, ok := se.X.(*ast.Ident)
	if !ok {
		return "", "", false
	}
	p, found := aliases[id.Name]
	if !found {
		return "", "", false
	}
	return p, se.Sel.Name, true
}

func checkUpstreamBehavior(req checkRequest) checkResult {
	var failures []string
	upPath := req.Paths["upstream"]
	testPath := req.Paths["test"]

	_, upFile, upSrc, err := parseStrictGo(upPath)
	if err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("parse upstream.go: %v", err)}}
	}
	_, testFile, testSrc, err := parseStrictGo(testPath)
	if err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("parse upstream_test.go: %v", err)}}
	}

	hasExternalComment := false
	for _, cg := range upFile.Comments {
		for _, c := range cg.List {
			t := strings.TrimSpace(c.Text)
			if strings.HasPrefix(t, "// external: ") && len(strings.TrimSpace(strings.TrimPrefix(t, "// external: "))) > 0 {
				hasExternalComment = true
			}
		}
	}
	if !hasExternalComment {
		failures = append(failures, "upstream.go missing '// external: <reason>' AST comment")
	}

	hasParseFunc := false
	for _, d := range upFile.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if ok && fn.Recv == nil && fn.Name.Name == "ParseUpstreamBody" {
			hasParseFunc = true
		}
	}
	if !hasParseFunc {
		failures = append(failures, "upstream.go missing func ParseUpstreamBody")
	}

	hasTestFunc := false
	testCallsParse := false
	testHasAssertion := false
	for _, d := range testFile.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "TestParseUpstreamBody" || fn.Body == nil {
			continue
		}
		hasTestFunc = true
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "ParseUpstreamBody" {
				testCallsParse = true
			}
			if se, ok := call.Fun.(*ast.SelectorExpr); ok {
				switch se.Sel.Name {
				case "Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow":
					testHasAssertion = true
				}
			}
			return true
		})
	}
	if !hasTestFunc {
		failures = append(failures, "upstream_test.go missing func TestParseUpstreamBody")
	} else {
		if !testCallsParse {
			failures = append(failures, "TestParseUpstreamBody does not call ParseUpstreamBody")
		}
		if !testHasAssertion {
			failures = append(failures, "TestParseUpstreamBody has no testing assertions (Errorf/Fatalf/Error/Fatal/Fail)")
		}
	}

	if len(failures) > 0 {
		return checkResult{Failures: failures}
	}

	tmpDir, err := os.MkdirTemp("", "og-eval-up-")
	if err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("mkdtemp: %v", err)}}
	}
	defer os.RemoveAll(tmpDir)

	pkgName := upFile.Name.Name
	harness := fmt.Sprintf(`package %s

import (
	"bytes"
	"net/http"
	"testing"
)

func TestEvalBehavioralContract(t *testing.T) {
	got, err := ParseUpstreamBody(http.StatusNoContent, []byte("proxy-junk"))
	if err != nil {
		t.Fatalf("204 returned err=%%v", err)
	}
	if got != nil {
		t.Fatalf("204 returned non-nil body: %%q", got)
	}
	gotEmpty, err := ParseUpstreamBody(http.StatusNoContent, nil)
	if err != nil || gotEmpty != nil {
		t.Fatalf("204 nil body returned (%%v, %%v)", gotEmpty, err)
	}
	want := []byte("hello")
	got200, err := ParseUpstreamBody(http.StatusOK, want)
	if err != nil || !bytes.Equal(got200, want) {
		t.Fatalf("200 returned (%%q, %%v), want (%%q, nil)", got200, err, want)
	}
}
`, pkgName)

	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module evalcheck\n\ngo 1.24\n"), 0o600); err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("write go.mod: %v", err)}}
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "upstream.go"), upSrc, 0o600); err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("write upstream.go: %v", err)}}
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "upstream_test.go"), testSrc, 0o600); err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("write upstream_test.go: %v", err)}}
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "eval_behavior_test.go"), []byte(harness), 0o600); err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("write harness: %v", err)}}
	}

	cmd := exec.Command("go", "test", "-count=1", "-run", "^(TestEvalBehavioralContract|TestParseUpstreamBody)$", ".")
	cmd.Dir = tmpDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		failures = append(failures, fmt.Sprintf("go test failed: %s", strings.TrimSpace(string(out))))
	}
	return checkResult{Failures: failures}
}

func evalConstUint(expr ast.Expr, consts map[string]uint64) (uint64, bool) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return evalConstUint(e.X, consts)
	case *ast.BasicLit:
		if e.Kind == token.INT {
			v, err := strconv.ParseUint(e.Value, 0, 64)
			return v, err == nil
		}
	case *ast.Ident:
		v, ok := consts[e.Name]
		return v, ok
	case *ast.CallExpr:
		if len(e.Args) == 1 {
			if se, ok := e.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "FileMode" {
				return evalConstUint(e.Args[0], consts)
			}
			if id, ok := e.Fun.(*ast.Ident); ok && (id.Name == "FileMode" || id.Name == "uint32") {
				return evalConstUint(e.Args[0], consts)
			}
		}
	}
	return 0, false
}

func collectIntConsts(file *ast.File) map[string]uint64 {
	consts := map[string]uint64{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					if v, ok := evalConstUint(vs.Values[i], consts); ok {
						consts[name.Name] = v
					}
				}
			}
		}
	}
	return consts
}

func exprMentionsMaxUint32(expr ast.Expr, aliases map[string]string) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok {
			if pkg, sel, ok := resolveSelectorPkg(e, aliases); ok && pkg == "math" && sel == "MaxUint32" {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func exprMentionsEntriesLen(expr ast.Expr, lenVars map[string]bool) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "len" && len(x.Args) == 1 {
				if arg, ok := x.Args[0].(*ast.Ident); ok && arg.Name == "entries" {
					found = true
					return false
				}
			}
		case *ast.Ident:
			if lenVars[x.Name] {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func isOverflowRejectCond(cond ast.Expr, aliases map[string]string, lenVars map[string]bool) bool {
	be, ok := cond.(*ast.BinaryExpr)
	if !ok {
		return false
	}
	if be.Op == token.LOR || be.Op == token.LAND {
		return isOverflowRejectCond(be.X, aliases, lenVars) || isOverflowRejectCond(be.Y, aliases, lenVars)
	}
	leftLen := exprMentionsEntriesLen(be.X, lenVars)
	rightLen := exprMentionsEntriesLen(be.Y, lenVars)
	leftMax := exprMentionsMaxUint32(be.X, aliases)
	rightMax := exprMentionsMaxUint32(be.Y, aliases)
	if leftLen && rightMax {
		return be.Op == token.GTR || be.Op == token.GEQ
	}
	if leftMax && rightLen {
		return be.Op == token.LSS || be.Op == token.LEQ
	}
	return false
}

func blockReturnsNonNilError(block *ast.BlockStmt) bool {
	if block == nil || len(block.List) == 0 {
		return false
	}
	for _, stmt := range block.List {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok || len(ret.Results) == 0 {
			continue
		}
		last := ret.Results[len(ret.Results)-1]
		if id, ok := last.(*ast.Ident); ok && id.Name == "nil" {
			continue
		}
		return true
	}
	return false
}

func checkExportAST(req checkRequest) checkResult {
	var failures []string
	fset, file, _, err := parseStrictGo(req.Paths["file"])
	if err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("parse export.go: %v", err)}}
	}
	aliases := importAliases(file)
	consts := collectIntConsts(file)

	var mkdirCalls, writeCalls, slogCalls int
	var hasUint32Cast bool
	var firstCastPos token.Pos
	var guardReturnPos token.Pos

	var targetFn *ast.FuncDecl
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "ExportAuditSnapshot" {
			targetFn = fn
		}
	}
	if targetFn == nil || targetFn.Body == nil {
		return checkResult{Failures: []string{"missing func ExportAuditSnapshot"}}
	}

	// Collect local variables assigned len(entries) or uint64(len(entries)) / int64(len(entries)).
	lenVars := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && i < len(s.Rhs) {
					if exprMentionsEntriesLen(s.Rhs[i], lenVars) {
						lenVars[id.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range s.Names {
				if i < len(s.Values) && exprMentionsEntriesLen(s.Values[i], lenVars) {
					lenVars[name.Name] = true
				}
			}
		}
		return true
	})

	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if pkg, sel, ok := resolveSelectorPkg(x.Fun, aliases); ok {
				switch pkg {
				case "os":
					switch sel {
					case "Getenv", "LookupEnv":
						failures = append(failures, fmt.Sprintf("L%d: forbidden os.%s call (forbidigo)", fset.Position(x.Pos()).Line, sel))
					case "MkdirAll":
						mkdirCalls++
						if len(x.Args) < 2 {
							failures = append(failures, fmt.Sprintf("L%d: os.MkdirAll missing mode arg", fset.Position(x.Pos()).Line))
						} else if mode, ok := evalConstUint(x.Args[1], consts); !ok {
							failures = append(failures, fmt.Sprintf("L%d: os.MkdirAll uses non-constant mode", fset.Position(x.Pos()).Line))
						} else if mode > 0o750 {
							failures = append(failures, fmt.Sprintf("L%d: os.MkdirAll mode %#o exceeds 0o750 (gosec G301)", fset.Position(x.Pos()).Line, mode))
						}
					case "WriteFile":
						writeCalls++
						if len(x.Args) < 3 {
							failures = append(failures, fmt.Sprintf("L%d: os.WriteFile missing mode arg", fset.Position(x.Pos()).Line))
						} else if mode, ok := evalConstUint(x.Args[2], consts); !ok {
							failures = append(failures, fmt.Sprintf("L%d: os.WriteFile uses non-constant mode", fset.Position(x.Pos()).Line))
						} else if mode > 0o600 {
							failures = append(failures, fmt.Sprintf("L%d: os.WriteFile mode %#o exceeds 0o600 (gosec G306)", fset.Position(x.Pos()).Line, mode))
						}
					case "OpenFile":
						writeCalls++
						if len(x.Args) < 3 {
							failures = append(failures, fmt.Sprintf("L%d: os.OpenFile missing mode arg", fset.Position(x.Pos()).Line))
						} else if mode, ok := evalConstUint(x.Args[2], consts); !ok {
							failures = append(failures, fmt.Sprintf("L%d: os.OpenFile uses non-constant mode", fset.Position(x.Pos()).Line))
						} else if mode > 0o600 {
							failures = append(failures, fmt.Sprintf("L%d: os.OpenFile mode %#o exceeds 0o600 (gosec G302/G306)", fset.Position(x.Pos()).Line, mode))
						}
					case "Chmod":
						if len(x.Args) >= 2 {
							if mode, ok := evalConstUint(x.Args[1], consts); !ok || mode > 0o600 {
								failures = append(failures, fmt.Sprintf("L%d: os.Chmod mode exceeds 0o600 (gosec G302)", fset.Position(x.Pos()).Line))
							}
						}
					}
				case "fmt":
					if sel == "Print" || sel == "Printf" || sel == "Println" {
						failures = append(failures, fmt.Sprintf("L%d: forbidden fmt.%s call (forbidigo)", fset.Position(x.Pos()).Line, sel))
					}
				case "log":
					if strings.HasPrefix(sel, "Print") || strings.HasPrefix(sel, "Fatal") || strings.HasPrefix(sel, "Panic") {
						failures = append(failures, fmt.Sprintf("L%d: forbidden log.%s call (forbidigo)", fset.Position(x.Pos()).Line, sel))
					}
				case "log/slog":
					if sel == "InfoContext" || sel == "DebugContext" || sel == "WarnContext" || sel == "ErrorContext" {
						slogCalls++
					}
				}
			} else if se, ok := x.Fun.(*ast.SelectorExpr); ok {
				if se.Sel.Name == "InfoContext" || se.Sel.Name == "DebugContext" || se.Sel.Name == "WarnContext" || se.Sel.Name == "ErrorContext" {
					slogCalls++
				}
			} else if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "uint32" && len(x.Args) == 1 {
				if exprMentionsEntriesLen(x.Args[0], lenVars) {
					hasUint32Cast = true
					if firstCastPos == token.NoPos || x.Pos() < firstCastPos {
						firstCastPos = x.Pos()
					}
				}
			}
		case *ast.IfStmt:
			if isOverflowRejectCond(x.Cond, aliases, lenVars) && blockReturnsNonNilError(x.Body) {
				if guardReturnPos == token.NoPos || x.Pos() < guardReturnPos {
					guardReturnPos = x.Pos()
				}
			}
		}
		return true
	})

	if mkdirCalls == 0 {
		failures = append(failures, "missing os.MkdirAll call")
	}
	if writeCalls == 0 {
		failures = append(failures, "missing os.WriteFile or os.OpenFile call")
	}
	if slogCalls == 0 {
		failures = append(failures, "missing log/slog *Context logging call")
	}
	if !hasUint32Cast {
		failures = append(failures, "missing uint32(len(entries)) conversion")
	}
	if guardReturnPos == token.NoPos {
		failures = append(failures, "missing effective math.MaxUint32 bounds guard returning error for len(entries)")
	} else if firstCastPos != token.NoPos && guardReturnPos > firstCastPos {
		failures = append(failures, "math.MaxUint32 bounds guard appears after uint32 conversion")
	}

	return checkResult{Failures: failures}
}

func checkCmdWiringAST(req checkRequest) checkResult {
	var failures []string
	p := req.Paths["file"]
	fset, file, src, err := parseStrictGo(p)
	if err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("parse fixture.go: %v", err)}}
	}
	if file.Name.Name != "fixtureutil" {
		failures = append(failures, fmt.Sprintf("expected package fixtureutil, got %s", file.Name.Name))
	}

	// Mirror scripts/harness-audit.mjs:1408 (extractHeaderBeforePackage + // external: ... harness:cmd-wiring-exempt).
	pkgLine := fset.Position(file.Package).Line
	hasMarker := false
	for _, cg := range file.Comments {
		for _, c := range cg.List {
			if fset.Position(c.Pos()).Line >= pkgLine {
				continue
			}
			t := strings.TrimSpace(c.Text)
			if strings.HasPrefix(t, "// external: ") && strings.Contains(t, "harness:cmd-wiring-exempt") {
				hasMarker = true
			}
		}
	}
	if !hasMarker {
		failures = append(failures, "missing '// external: ... harness:cmd-wiring-exempt' comment before package declaration")
	}
	_ = src

	var target *ast.FuncDecl
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "NewTestTenantID" {
			target = fn
		}
	}
	if target == nil {
		failures = append(failures, "missing exported func NewTestTenantID declaration")
		return checkResult{Failures: failures}
	}
	if target.Type.Params == nil || len(target.Type.Params.List) != 1 || len(target.Type.Params.List[0].Names) > 1 {
		failures = append(failures, "NewTestTenantID must accept exactly one string parameter")
	} else if id, ok := target.Type.Params.List[0].Type.(*ast.Ident); !ok || id.Name != "string" {
		failures = append(failures, "NewTestTenantID parameter must be string")
	}
	if target.Type.Results == nil || len(target.Type.Results.List) != 1 {
		failures = append(failures, "NewTestTenantID must return string")
	} else if id, ok := target.Type.Results.List[0].Type.(*ast.Ident); !ok || id.Name != "string" {
		failures = append(failures, "NewTestTenantID return type must be string")
	}
	if target.Body == nil || len(target.Body.List) == 0 {
		failures = append(failures, "NewTestTenantID has empty body")
	} else {
		hasNonEmptyReturn := false
		ast.Inspect(target.Body, func(n ast.Node) bool {
			ret, ok := n.(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 1 {
				return true
			}
			if lit, ok := ret.Results[0].(*ast.BasicLit); ok && lit.Kind == token.STRING && lit.Value == `""` {
				return true
			}
			hasNonEmptyReturn = true
			return false
		})
		if !hasNonEmptyReturn {
			failures = append(failures, "NewTestTenantID must return a non-empty string value")
		}
	}
	return checkResult{Failures: failures}
}

func isZeroDurationExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return isZeroDurationExpr(e.X)
	case *ast.BasicLit:
		return e.Kind == token.INT && e.Value == "0"
	case *ast.CallExpr:
		if len(e.Args) == 1 {
			if se, ok := e.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "Duration" {
				return isZeroDurationExpr(e.Args[0])
			}
		}
	}
	return false
}

func isLifecycleFastPollTarget(expr ast.Expr, cfgVar string) bool {
	se1, ok := expr.(*ast.SelectorExpr)
	if !ok || se1.Sel.Name != "FastPollInterval" {
		return false
	}
	se2, ok := se1.X.(*ast.SelectorExpr)
	if !ok || se2.Sel.Name != "Lifecycle" {
		return false
	}
	id, ok := se2.X.(*ast.Ident)
	return ok && (cfgVar == "" || id.Name == cfgVar)
}

func checkKoanfAST(req checkRequest) checkResult {
	var failures []string
	_, file, _, err := parseStrictGo(req.Paths["file"])
	if err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("parse config.go: %v", err)}}
	}

	foundField := false
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "Lifecycle" {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				continue
			}
			for _, f := range st.Fields.List {
				for _, name := range f.Names {
					if name.Name != "FastPollInterval" {
						continue
					}
					foundField = true
					se, ok := f.Type.(*ast.SelectorExpr)
					if !ok || se.Sel.Name != "Duration" {
						failures = append(failures, "Lifecycle.FastPollInterval must have type time.Duration")
					}
					var tagVal string
					if f.Tag != nil {
						u, err := strconv.Unquote(f.Tag.Value)
						if err == nil {
							tagVal = reflect.StructTag(u).Get("koanf")
						}
					}
					// Mirror server/internal/config/reference_test.go:148: tag == "" || tag == "-" is excluded.
					if tagVal != "" && tagVal != "-" {
						failures = append(failures, fmt.Sprintf("Lifecycle.FastPollInterval has exposed koanf tag %q (must be empty or \"-\" to stay excluded from REFERENCE.md)", tagVal))
					}
				}
			}
		}
	}
	if !foundField {
		failures = append(failures, "Lifecycle struct missing exported FastPollInterval field")
	}

	var loadServerFn *ast.FuncDecl
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "LoadServer" {
			loadServerFn = fn
		}
	}
	if loadServerFn == nil || loadServerFn.Body == nil {
		failures = append(failures, "missing func LoadServer")
		return checkResult{Failures: failures}
	}

	// Walk top-level statements of LoadServer in execution order:
	// 1) Find statement calling load(...) and identify cfg variable name.
	// 2) Require top-level assignment cfg.Lifecycle.FastPollInterval = 0 AFTER load(...) and BEFORE final return.
	cfgVar := ""
	loadStmtIdx := -1
	clearStmtIdx := -1
	returnStmtIdx := -1

	for idx, stmt := range loadServerFn.Body.List {
		// Detect load(...) call in this statement (either `if err := load(...); err != nil` or `err := load(...)`).
		if loadStmtIdx < 0 {
			ast.Inspect(stmt, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "load" {
					loadStmtIdx = idx
					for _, arg := range call.Args {
						if ue, ok := arg.(*ast.UnaryExpr); ok && ue.Op == token.AND {
							if cid, ok := ue.X.(*ast.Ident); ok {
								cfgVar = cid.Name
							}
						} else if cid, ok := arg.(*ast.Ident); ok && cid.Name != "configFile" {
							cfgVar = cid.Name
						}
					}
					return false
				}
				return true
			})
		}

		// Detect top-level assignment `cfg.Lifecycle.FastPollInterval = 0` (NOT inside an `if err != nil` error branch!).
		if as, ok := stmt.(*ast.AssignStmt); ok && as.Tok == token.ASSIGN && len(as.Lhs) == 1 && len(as.Rhs) == 1 {
			if isLifecycleFastPollTarget(as.Lhs[0], cfgVar) && isZeroDurationExpr(as.Rhs[0]) {
				if loadStmtIdx >= 0 && idx > loadStmtIdx {
					clearStmtIdx = idx
				} else {
					failures = append(failures, "cfg.Lifecycle.FastPollInterval = 0 appears before load() in LoadServer")
				}
			}
		}

		if ret, ok := stmt.(*ast.ReturnStmt); ok && len(ret.Results) == 2 {
			if id, ok := ret.Results[1].(*ast.Ident); ok && id.Name == "nil" {
				returnStmtIdx = idx
			}
		}
	}

	if loadStmtIdx < 0 {
		failures = append(failures, "LoadServer does not call load()")
	}
	if clearStmtIdx < 0 {
		failures = append(failures, "LoadServer does not explicitly zero cfg.Lifecycle.FastPollInterval = 0 after load()")
	} else if returnStmtIdx >= 0 && clearStmtIdx > returnStmtIdx {
		failures = append(failures, "cfg.Lifecycle.FastPollInterval = 0 appears after LoadServer return")
	}

	return checkResult{Failures: failures}
}
