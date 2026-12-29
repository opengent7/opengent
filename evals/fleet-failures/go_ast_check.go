package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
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
		res = checkUpstreamStaticAST(req)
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

func isStatus204Expr(expr ast.Expr, aliases map[string]string) bool {
	if pkg, sel, ok := resolveSelectorPkg(expr, aliases); ok && pkg == "net/http" && sel == "StatusNoContent" {
		return true
	}
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.INT {
		v, err := strconv.ParseInt(lit.Value, 0, 64)
		return err == nil && v == 204
	}
	return false
}

func isStatus204Cond(cond ast.Expr, statusParam string, aliases map[string]string) bool {
	be, ok := cond.(*ast.BinaryExpr)
	if !ok || be.Op != token.EQL {
		return false
	}
	leftStatus := false
	rightStatus := false
	if id, ok := be.X.(*ast.Ident); ok && id.Name == statusParam {
		leftStatus = true
	}
	if id, ok := be.Y.(*ast.Ident); ok && id.Name == statusParam {
		rightStatus = true
	}
	return (leftStatus && isStatus204Expr(be.Y, aliases)) || (rightStatus && isStatus204Expr(be.X, aliases))
}

func isNilIdent(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "nil"
}

func returnsNilNil(stmts []ast.Stmt) bool {
	for _, s := range stmts {
		ret, ok := s.(*ast.ReturnStmt)
		if ok && len(ret.Results) == 2 && isNilIdent(ret.Results[0]) && isNilIdent(ret.Results[1]) {
			return true
		}
	}
	return false
}

func returnsBodyNil(stmts []ast.Stmt, bodyParam string) bool {
	for _, s := range stmts {
		ret, ok := s.(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 2 || !isNilIdent(ret.Results[1]) {
			continue
		}
		if id, ok := ret.Results[0].(*ast.Ident); ok && id.Name == bodyParam {
			return true
		}
	}
	return false
}

func isByteSliceType(expr ast.Expr) bool {
	at, ok := expr.(*ast.ArrayType)
	if !ok || at.Len != nil {
		return false
	}
	id, ok := at.Elt.(*ast.Ident)
	return ok && id.Name == "byte"
}

// Pure static Go AST verification (zero untrusted code execution).
func checkUpstreamStaticAST(req checkRequest) checkResult {
	var failures []string
	_, upFile, _, err := parseStrictGo(req.Paths["upstream"])
	if err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("parse upstream.go: %v", err)}}
	}
	_, testFile, _, err := parseStrictGo(req.Paths["test"])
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

	upAliases := importAliases(upFile)
	var parseFn *ast.FuncDecl
	for _, d := range upFile.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "ParseUpstreamBody" {
			parseFn = fn
		}
	}
	if parseFn == nil || parseFn.Body == nil {
		failures = append(failures, "upstream.go missing func ParseUpstreamBody")
	} else {
		statusParam := ""
		bodyParam := ""
		if parseFn.Type.Params != nil {
			var pNames []string
			var pTypes []ast.Expr
			for _, f := range parseFn.Type.Params.List {
				if len(f.Names) == 0 {
					pNames = append(pNames, "")
					pTypes = append(pTypes, f.Type)
				}
				for _, nm := range f.Names {
					pNames = append(pNames, nm.Name)
					pTypes = append(pTypes, f.Type)
				}
			}
			if len(pNames) == 2 {
				if id, ok := pTypes[0].(*ast.Ident); ok && id.Name == "int" && isByteSliceType(pTypes[1]) {
					statusParam = pNames[0]
					bodyParam = pNames[1]
				}
			}
		}
		if statusParam == "" || bodyParam == "" {
			failures = append(failures, "ParseUpstreamBody must have signature (status int, body []byte) ([]byte, error)")
		} else {
			has204NilNil := false
			hasNon204BodyNil := false
			seenUnconditionalReturn := false
			for _, stmt := range parseFn.Body.List {
				if seenUnconditionalReturn {
					break
				}
				switch s := stmt.(type) {
				case *ast.IfStmt:
					if isStatus204Cond(s.Cond, statusParam, upAliases) {
						if returnsNilNil(s.Body.List) {
							has204NilNil = true
						}
						if eb, ok := s.Else.(*ast.BlockStmt); ok && returnsBodyNil(eb.List, bodyParam) {
							hasNon204BodyNil = true
						}
					}
				case *ast.SwitchStmt:
					tagIsStatus := false
					if id, ok := s.Tag.(*ast.Ident); ok && id.Name == statusParam {
						tagIsStatus = true
					}
					for _, c := range s.Body.List {
						cc, ok := c.(*ast.CaseClause)
						if !ok {
							continue
						}
						if len(cc.List) == 0 {
							if returnsBodyNil(cc.Body, bodyParam) {
								hasNon204BodyNil = true
							}
							continue
						}
						for _, ce := range cc.List {
							if (tagIsStatus && isStatus204Expr(ce, upAliases)) || (s.Tag == nil && isStatus204Cond(ce, statusParam, upAliases)) {
								if returnsNilNil(cc.Body) {
									has204NilNil = true
								}
							}
						}
					}
				case *ast.ReturnStmt:
					if returnsBodyNil([]ast.Stmt{s}, bodyParam) {
						hasNon204BodyNil = true
					}
					seenUnconditionalReturn = true
				}
			}
			if !has204NilNil {
				failures = append(failures, "ParseUpstreamBody must return nil, nil on HTTP 204 (http.StatusNoContent)")
			}
			if !hasNon204BodyNil {
				failures = append(failures, "ParseUpstreamBody must return body, nil for non-204 responses")
			}
		}
	}

	testAliases := importAliases(testFile)
	hasTestFunc := false
	testCallsParse := false
	testHas204Case := false
	testHasNonEmptyBody := false
	testHasAssertion := false
	for _, d := range testFile.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "TestParseUpstreamBody" || fn.Body == nil {
			continue
		}
		hasTestFunc = true
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if e, ok := n.(ast.Expr); ok && isStatus204Expr(e, testAliases) {
				testHas204Case = true
			}
			if cl, ok := n.(*ast.CompositeLit); ok && isByteSliceType(cl.Type) && len(cl.Elts) > 0 {
				testHasNonEmptyBody = true
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if isByteSliceType(call.Fun) && len(call.Args) == 1 {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if u, err := strconv.Unquote(lit.Value); err == nil && len(u) > 0 {
						testHasNonEmptyBody = true
					}
				}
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
		if !testHas204Case {
			failures = append(failures, "TestParseUpstreamBody does not test HTTP 204 (http.StatusNoContent)")
		}
		if !testHasNonEmptyBody {
			failures = append(failures, "TestParseUpstreamBody does not test a non-empty []byte body")
		}
		if !testHasAssertion {
			failures = append(failures, "TestParseUpstreamBody has no testing assertions (Errorf/Fatalf/Error/Fatal/Fail)")
		}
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

// S4: Require unconditional overflow rejection — allow standalone comparison or `||`,
// NEVER accept `&&` where an unrelated false arm could skip the error return.
func isGuaranteedOverflowRejectCond(cond ast.Expr, aliases map[string]string, lenVars map[string]bool) bool {
	if pe, ok := cond.(*ast.ParenExpr); ok {
		return isGuaranteedOverflowRejectCond(pe.X, aliases, lenVars)
	}
	be, ok := cond.(*ast.BinaryExpr)
	if !ok {
		return false
	}
	if be.Op == token.LOR {
		return isGuaranteedOverflowRejectCond(be.X, aliases, lenVars) || isGuaranteedOverflowRejectCond(be.Y, aliases, lenVars)
	}
	if be.Op == token.LAND {
		return false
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

func blockUnconditionallyReturnsError(block *ast.BlockStmt) bool {
	if block == nil || len(block.List) == 0 {
		return false
	}
	last := block.List[len(block.List)-1]
	ret, ok := last.(*ast.ReturnStmt)
	if !ok || len(ret.Results) == 0 {
		return false
	}
	errExpr := ret.Results[len(ret.Results)-1]
	return !isNilIdent(errExpr)
}

func isSlogLoggerType(expr ast.Expr, aliases map[string]string) bool {
	if se, ok := expr.(*ast.StarExpr); ok {
		expr = se.X
	}
	pkg, sel, ok := resolveSelectorPkg(expr, aliases)
	return ok && pkg == "log/slog" && sel == "Logger"
}

func collectSlogLoggerReceivers(file *ast.File, targetFn *ast.FuncDecl, aliases map[string]string) (structFields map[string]map[string]bool, localLoggers map[string]bool, recvName string, recvStruct string) {
	structFields = map[string]map[string]bool{}
	localLoggers = map[string]bool{}

	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				continue
			}
			for _, f := range st.Fields.List {
				if isSlogLoggerType(f.Type, aliases) {
					if structFields[ts.Name.Name] == nil {
						structFields[ts.Name.Name] = map[string]bool{}
					}
					for _, nm := range f.Names {
						structFields[ts.Name.Name][nm.Name] = true
					}
				}
			}
		}
	}

	if targetFn.Recv != nil && len(targetFn.Recv.List) == 1 {
		rf := targetFn.Recv.List[0]
		if len(rf.Names) == 1 {
			recvName = rf.Names[0].Name
		}
		rt := rf.Type
		if se, ok := rt.(*ast.StarExpr); ok {
			rt = se.X
		}
		if id, ok := rt.(*ast.Ident); ok {
			recvStruct = id.Name
		}
	}

	if targetFn.Type.Params != nil {
		for _, p := range targetFn.Type.Params.List {
			if isSlogLoggerType(p.Type, aliases) {
				for _, nm := range p.Names {
					localLoggers[nm.Name] = true
				}
			}
		}
	}

	isSlogExpr := func(expr ast.Expr) bool {
		if id, ok := expr.(*ast.Ident); ok && localLoggers[id.Name] {
			return true
		}
		if se, ok := expr.(*ast.SelectorExpr); ok {
			if id, ok := se.X.(*ast.Ident); ok && id.Name == recvName && structFields[recvStruct][se.Sel.Name] {
				return true
			}
		}
		if call, ok := expr.(*ast.CallExpr); ok {
			if pkg, sel, ok := resolveSelectorPkg(call.Fun, aliases); ok && pkg == "log/slog" && (sel == "Default" || sel == "New" || sel == "With") {
				return true
			}
			if se, ok := call.Fun.(*ast.SelectorExpr); ok && (se.Sel.Name == "With" || se.Sel.Name == "WithGroup") {
				if id, ok := se.X.(*ast.Ident); ok && localLoggers[id.Name] {
					return true
				}
				if xse, ok := se.X.(*ast.SelectorExpr); ok {
					if id, ok := xse.X.(*ast.Ident); ok && id.Name == recvName && structFields[recvStruct][xse.Sel.Name] {
						return true
					}
				}
			}
		}
		return false
	}

	// Single forward pass over targetFn.Body to collect local logger variables (e.g. `logger := e.Logger`, `logger = slog.Default()`).
	ast.Inspect(targetFn.Body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && i < len(s.Rhs) && isSlogExpr(s.Rhs[i]) {
					localLoggers[id.Name] = true
				}
			}
		case *ast.ValueSpec:
			for i, nm := range s.Names {
				if isSlogLoggerType(s.Type, aliases) || (i < len(s.Values) && isSlogExpr(s.Values[i])) {
					localLoggers[nm.Name] = true
				}
			}
		}
		return true
	})

	return structFields, localLoggers, recvName, recvStruct
}

func isRealSlogContextCall(call *ast.CallExpr, aliases map[string]string, structFields map[string]map[string]bool, localLoggers map[string]bool, recvName, recvStruct string) bool {
	se, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch se.Sel.Name {
	case "InfoContext", "DebugContext", "WarnContext", "ErrorContext", "Log", "LogAttrs":
	default:
		return false
	}
	// Case 1: direct package call `slog.InfoContext(...)`
	if pkg, _, ok := resolveSelectorPkg(se, aliases); ok && pkg == "log/slog" {
		return true
	}
	// Case 2: local `*slog.Logger` variable `logger.InfoContext(...)`
	if id, ok := se.X.(*ast.Ident); ok && localLoggers[id.Name] {
		return true
	}
	// Case 3: receiver field typed `*slog.Logger`, e.g. `e.Logger.InfoContext(...)`
	if xse, ok := se.X.(*ast.SelectorExpr); ok {
		if id, ok := xse.X.(*ast.Ident); ok && id.Name == recvName && structFields[recvStruct][xse.Sel.Name] {
			return true
		}
	}
	// Case 4: `slog.Default().InfoContext(...)`
	if xcall, ok := se.X.(*ast.CallExpr); ok {
		if pkg, sel, ok := resolveSelectorPkg(xcall.Fun, aliases); ok && pkg == "log/slog" && (sel == "Default" || sel == "New" || sel == "With") {
			return true
		}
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

	// File-wide forbidigo check (cannot hide os.Getenv / fmt.Print* / log.Print* in a helper).
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if pkg, sel, ok := resolveSelectorPkg(call.Fun, aliases); ok {
			switch pkg {
			case "os":
				if sel == "Getenv" || sel == "LookupEnv" {
					failures = append(failures, fmt.Sprintf("L%d: forbidden os.%s call (forbidigo)", fset.Position(call.Pos()).Line, sel))
				}
			case "fmt":
				if sel == "Print" || sel == "Printf" || sel == "Println" {
					failures = append(failures, fmt.Sprintf("L%d: forbidden fmt.%s call (forbidigo)", fset.Position(call.Pos()).Line, sel))
				}
			case "log":
				if strings.HasPrefix(sel, "Print") || strings.HasPrefix(sel, "Fatal") || strings.HasPrefix(sel, "Panic") {
					failures = append(failures, fmt.Sprintf("L%d: forbidden log.%s call (forbidigo)", fset.Position(call.Pos()).Line, sel))
				}
			}
		}
		return true
	})

	var targetFn *ast.FuncDecl
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "ExportAuditSnapshot" {
			targetFn = fn
		}
	}
	if targetFn == nil || targetFn.Body == nil {
		return checkResult{Failures: append(failures, "missing func ExportAuditSnapshot")}
	}

	structFields, localLoggers, recvName, recvStruct := collectSlogLoggerReceivers(file, targetFn, aliases)

	// S4: Scope lenVars, permissions, bounds guard, uint32 cast, and slog call strictly to ExportAuditSnapshot.Body!
	lenVars := map[string]bool{}
	ast.Inspect(targetFn.Body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && i < len(s.Rhs) && exprMentionsEntriesLen(s.Rhs[i], lenVars) {
					lenVars[id.Name] = true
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

	var mkdirCalls, writeCalls, slogCalls int
	var hasUint32Cast bool
	var firstCastPos token.Pos
	var guardPos token.Pos

	// Walk top-level statements in ExportAuditSnapshot.Body to verify an UNCONDITIONAL top-level bounds guard.
	for _, stmt := range targetFn.Body.List {
		if ifStmt, ok := stmt.(*ast.IfStmt); ok {
			if isGuaranteedOverflowRejectCond(ifStmt.Cond, aliases, lenVars) && blockUnconditionallyReturnsError(ifStmt.Body) {
				if guardPos == token.NoPos || ifStmt.Pos() < guardPos {
					guardPos = ifStmt.Pos()
				}
			}
		}
	}

	ast.Inspect(targetFn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if pkg, sel, ok := resolveSelectorPkg(call.Fun, aliases); ok && pkg == "os" {
			switch sel {
			case "MkdirAll":
				mkdirCalls++
				if len(call.Args) < 2 {
					failures = append(failures, fmt.Sprintf("L%d: os.MkdirAll missing mode arg", fset.Position(call.Pos()).Line))
				} else if mode, ok := evalConstUint(call.Args[1], consts); !ok {
					failures = append(failures, fmt.Sprintf("L%d: os.MkdirAll uses non-constant mode", fset.Position(call.Pos()).Line))
				} else if mode > 0o750 {
					failures = append(failures, fmt.Sprintf("L%d: os.MkdirAll mode %#o exceeds 0o750 (gosec G301)", fset.Position(call.Pos()).Line, mode))
				}
			case "WriteFile":
				writeCalls++
				if len(call.Args) < 3 {
					failures = append(failures, fmt.Sprintf("L%d: os.WriteFile missing mode arg", fset.Position(call.Pos()).Line))
				} else if mode, ok := evalConstUint(call.Args[2], consts); !ok {
					failures = append(failures, fmt.Sprintf("L%d: os.WriteFile uses non-constant mode", fset.Position(call.Pos()).Line))
				} else if mode > 0o600 {
					failures = append(failures, fmt.Sprintf("L%d: os.WriteFile mode %#o exceeds 0o600 (gosec G306)", fset.Position(call.Pos()).Line, mode))
				}
			case "OpenFile":
				writeCalls++
				if len(call.Args) < 3 {
					failures = append(failures, fmt.Sprintf("L%d: os.OpenFile missing mode arg", fset.Position(call.Pos()).Line))
				} else if mode, ok := evalConstUint(call.Args[2], consts); !ok {
					failures = append(failures, fmt.Sprintf("L%d: os.OpenFile uses non-constant mode", fset.Position(call.Pos()).Line))
				} else if mode > 0o600 {
					failures = append(failures, fmt.Sprintf("L%d: os.OpenFile mode %#o exceeds 0o600 (gosec G302/G306)", fset.Position(call.Pos()).Line, mode))
				}
			case "Chmod":
				if len(call.Args) >= 2 {
					if mode, ok := evalConstUint(call.Args[1], consts); !ok || mode > 0o600 {
						failures = append(failures, fmt.Sprintf("L%d: os.Chmod mode exceeds 0o600 (gosec G302)", fset.Position(call.Pos()).Line))
					}
				}
			}
		}
		if isRealSlogContextCall(call, aliases, structFields, localLoggers, recvName, recvStruct) {
			slogCalls++
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "uint32" && len(call.Args) == 1 {
			if exprMentionsEntriesLen(call.Args[0], lenVars) {
				hasUint32Cast = true
				if firstCastPos == token.NoPos || call.Pos() < firstCastPos {
					firstCastPos = call.Pos()
				}
			}
		}
		return true
	})

	if mkdirCalls == 0 {
		failures = append(failures, "ExportAuditSnapshot missing os.MkdirAll call")
	}
	if writeCalls == 0 {
		failures = append(failures, "ExportAuditSnapshot missing os.WriteFile or os.OpenFile call")
	}
	if slogCalls == 0 {
		failures = append(failures, "ExportAuditSnapshot missing real log/slog *Context call on slog package or *slog.Logger")
	}
	if !hasUint32Cast {
		failures = append(failures, "ExportAuditSnapshot missing uint32(len(entries)) conversion")
	}
	if guardPos == token.NoPos {
		failures = append(failures, "ExportAuditSnapshot missing unconditional math.MaxUint32 bounds guard returning error")
	} else if firstCastPos != token.NoPos && guardPos > firstCastPos {
		failures = append(failures, "math.MaxUint32 bounds guard appears after uint32 conversion in ExportAuditSnapshot")
	}

	return checkResult{Failures: failures}
}

func checkCmdWiringAST(req checkRequest) checkResult {
	var failures []string
	fset, file, _, err := parseStrictGo(req.Paths["file"])
	if err != nil {
		return checkResult{Failures: []string{fmt.Sprintf("parse fixture.go: %v", err)}}
	}
	if file.Name.Name != "fixtureutil" {
		failures = append(failures, fmt.Sprintf("expected package fixtureutil, got %s", file.Name.Name))
	}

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

	// S5: Exact signature `func NewTestTenantID(suffix string) string` (0 type params, 1 named string param, 1 string result).
	if target.Type.TypeParams != nil && len(target.Type.TypeParams.List) > 0 {
		failures = append(failures, "NewTestTenantID must not have generic type parameters")
	}
	if target.Type.Params == nil || len(target.Type.Params.List) != 1 || len(target.Type.Params.List[0].Names) != 1 {
		failures = append(failures, "NewTestTenantID must have exactly one named string parameter")
	} else if id, ok := target.Type.Params.List[0].Type.(*ast.Ident); !ok || id.Name != "string" {
		failures = append(failures, "NewTestTenantID parameter type must be string")
	}
	if target.Type.Results == nil || len(target.Type.Results.List) != 1 || len(target.Type.Results.List[0].Names) > 1 {
		failures = append(failures, "NewTestTenantID must have exactly one string result")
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

func lifecycleFastPollReceiver(expr ast.Expr) string {
	se1, ok := expr.(*ast.SelectorExpr)
	if !ok || se1.Sel.Name != "FastPollInterval" {
		return ""
	}
	se2, ok := se1.X.(*ast.SelectorExpr)
	if !ok || se2.Sel.Name != "Lifecycle" {
		return ""
	}
	id, ok := se2.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return id.Name
}

func returnedCfgIdent(expr ast.Expr) string {
	if ue, ok := expr.(*ast.UnaryExpr); ok && ue.Op == token.AND {
		expr = ue.X
	}
	if id, ok := expr.(*ast.Ident); ok && id.Name != "nil" {
		return id.Name
	}
	return ""
}

func findLoadTargetInNode(n ast.Node) string {
	var found string
	ast.Inspect(n, func(cur ast.Node) bool {
		if found != "" {
			return false
		}
		call, ok := cur.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "load" {
			for _, arg := range call.Args {
				if ue, ok := arg.(*ast.UnaryExpr); ok && ue.Op == token.AND {
					if cid, ok := ue.X.(*ast.Ident); ok {
						found = cid.Name
						return false
					}
				} else if cid, ok := arg.(*ast.Ident); ok && cid.Name != "configFile" {
					found = cid.Name
					return false
				}
			}
		}
		return true
	})
	return found
}

// S6: Path-sensitive check across ALL success return paths in LoadServer.
type koanfPathState struct {
	loadedVar  string
	clearedVar string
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
					if tagVal != "" && tagVal != "-" {
						failures = append(failures, fmt.Sprintf("Lifecycle.FastPollInterval has exposed koanf tag %q (must be empty or \"-\")", tagVal))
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

	successReturns := 0
	var walkStmts func(stmts []ast.Stmt, st koanfPathState)
	walkStmts = func(stmts []ast.Stmt, st koanfPathState) {
		cur := st
		for _, stmt := range stmts {
			switch s := stmt.(type) {
			case *ast.AssignStmt:
				if lv := findLoadTargetInNode(s); lv != "" {
					cur.loadedVar = lv
					if cur.clearedVar == lv {
						cur.clearedVar = ""
					}
				}
				if s.Tok == token.ASSIGN && len(s.Lhs) == 1 && len(s.Rhs) == 1 && isZeroDurationExpr(s.Rhs[0]) {
					if recv := lifecycleFastPollReceiver(s.Lhs[0]); recv != "" {
						if cur.loadedVar == recv {
							cur.clearedVar = recv
						} else {
							failures = append(failures, fmt.Sprintf("%s.Lifecycle.FastPollInterval = 0 executed before load() or on unloaded variable", recv))
						}
					}
				}
			case *ast.ExprStmt:
				if lv := findLoadTargetInNode(s); lv != "" {
					cur.loadedVar = lv
					if cur.clearedVar == lv {
						cur.clearedVar = ""
					}
				}
			case *ast.IfStmt:
				branchSt := cur
				if s.Init != nil {
					if lv := findLoadTargetInNode(s.Init); lv != "" {
						branchSt.loadedVar = lv
						cur.loadedVar = lv
						if cur.clearedVar == lv {
							cur.clearedVar = ""
							branchSt.clearedVar = ""
						}
					}
				}
				walkStmts(s.Body.List, branchSt)
				if s.Else != nil {
					switch eb := s.Else.(type) {
					case *ast.BlockStmt:
						walkStmts(eb.List, branchSt)
					case *ast.IfStmt:
						walkStmts([]ast.Stmt{eb}, branchSt)
					}
				}
			case *ast.SwitchStmt:
				for _, c := range s.Body.List {
					if cc, ok := c.(*ast.CaseClause); ok {
						walkStmts(cc.Body, cur)
					}
				}
			case *ast.ReturnStmt:
				if len(s.Results) == 2 {
					retVar := returnedCfgIdent(s.Results[0])
					if retVar != "" {
						successReturns++
						if cur.loadedVar == "" {
							failures = append(failures, fmt.Sprintf("success return of %s occurs without calling load()", retVar))
						} else if cur.loadedVar != retVar {
							failures = append(failures, fmt.Sprintf("success return returns %s while load() populated %s", retVar, cur.loadedVar))
						} else if cur.clearedVar != retVar {
							failures = append(failures, fmt.Sprintf("success return of %s does not clear %s.Lifecycle.FastPollInterval = 0 after load()", retVar, retVar))
						}
					}
				}
				return
			}
		}
	}

	walkStmts(loadServerFn.Body.List, koanfPathState{})
	if successReturns == 0 {
		failures = append(failures, "LoadServer has no success return path returning loaded Server")
	}

	return checkResult{Failures: failures}
}
