package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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
		emit(checkResult{Passed: false, Failures: []string{"decode request: invalid JSON"}})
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
	case "go_lint_traps_ast":
		res = checkGoLintTrapsAST(req)
	case "pg_migration_rls_ast":
		res = checkPgMigrationRLSAST(req)
	case "openapi_audit_parity_ast":
		res = checkOpenAPIAuditParityAST(req)
	default:
		res = checkResult{Passed: false, Failures: []string{"unknown go_ast_check mode"}}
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

func unwrapParen(expr ast.Expr) ast.Expr {
	for {
		pe, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = pe.X
	}
}

func resolveSelectorPkg(expr ast.Expr, aliases map[string]string) (pkgPath, sel string, ok bool) {
	se, ok := unwrapParen(expr).(*ast.SelectorExpr)
	if !ok {
		return "", "", false
	}
	id, ok := unwrapParen(se.X).(*ast.Ident)
	if !ok {
		return "", "", false
	}
	p, found := aliases[id.Name]
	if !found {
		return "", "", false
	}
	return p, se.Sel.Name, true
}

func isNilIdent(expr ast.Expr) bool {
	id, ok := unwrapParen(expr).(*ast.Ident)
	return ok && id.Name == "nil"
}

func isByteSliceType(expr ast.Expr) bool {
	at, ok := unwrapParen(expr).(*ast.ArrayType)
	if !ok || at.Len != nil {
		return false
	}
	id, ok := at.Elt.(*ast.Ident)
	return ok && id.Name == "byte"
}

// ---------------------------------------------------------------------------
// R3 Regression Fix: Control-flow verified ParseUpstreamBody + correlated
// TestParseUpstreamBody AST grader (zero untrusted code execution).
// ---------------------------------------------------------------------------

var httpStatusConstants = map[string]int64{
	"StatusContinue":            100,
	"StatusSwitchingProtocols":  101,
	"StatusOK":                  200,
	"StatusCreated":             201,
	"StatusAccepted":            202,
	"StatusNoContent":           204,
	"StatusResetContent":        205,
	"StatusPartialContent":      206,
	"StatusMovedPermanently":    301,
	"StatusFound":               302,
	"StatusNotModified":         304,
	"StatusTemporaryRedirect":   307,
	"StatusPermanentRedirect":   308,
	"StatusBadRequest":          400,
	"StatusUnauthorized":        401,
	"StatusForbidden":           403,
	"StatusNotFound":            404,
	"StatusMethodNotAllowed":    405,
	"StatusConflict":            409,
	"StatusGone":                410,
	"StatusTeapot":              418,
	"StatusUnprocessableEntity": 422,
	"StatusTooManyRequests":     429,
	"StatusInternalServerError": 500,
	"StatusNotImplemented":      501,
	"StatusBadGateway":          502,
	"StatusServiceUnavailable":  503,
	"StatusGatewayTimeout":      504,
}

func evalHTTPStatusConst(expr ast.Expr, aliases map[string]string) (int64, bool) {
	e := unwrapParen(expr)
	if pkg, sel, ok := resolveSelectorPkg(e, aliases); ok && pkg == "net/http" {
		if v, exists := httpStatusConstants[sel]; exists {
			return v, true
		}
	}
	if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.INT {
		v, err := strconv.ParseInt(lit.Value, 0, 64)
		return v, err == nil
	}
	return 0, false
}

func isStatus204Expr(expr ast.Expr, aliases map[string]string) bool {
	v, ok := evalHTTPStatusConst(expr, aliases)
	return ok && v == 204
}

type simValKind int

const (
	simUnknown simValKind = iota
	simInt
	simBool
	simString
	simBytes
	simNil
	simErr
)

type simVal struct {
	kind    simValKind
	intVal  int64
	boolVal bool
	strVal  string
	isNil   bool
}

type upSimEnv struct {
	aliases map[string]string
	scopes  []map[string]simVal
	steps   int
}

func (e *upSimEnv) push() {
	e.scopes = append(e.scopes, map[string]simVal{})
}

func (e *upSimEnv) pop() {
	if len(e.scopes) > 1 {
		e.scopes = e.scopes[:len(e.scopes)-1]
	}
}

func (e *upSimEnv) define(name string, v simVal) {
	if name == "" || name == "_" {
		return
	}
	e.scopes[len(e.scopes)-1][name] = v
}

func (e *upSimEnv) assign(name string, v simVal) {
	if name == "" || name == "_" {
		return
	}
	for i := len(e.scopes) - 1; i >= 0; i-- {
		if _, exists := e.scopes[i][name]; exists {
			e.scopes[i][name] = v
			return
		}
	}
	e.scopes[len(e.scopes)-1][name] = v
}

func (e *upSimEnv) lookup(name string) (simVal, bool) {
	for i := len(e.scopes) - 1; i >= 0; i-- {
		if v, exists := e.scopes[i][name]; exists {
			return v, true
		}
	}
	return simVal{}, false
}

func (e *upSimEnv) step() bool {
	e.steps++
	return e.steps <= 500
}

func (e *upSimEnv) evalExpr(expr ast.Expr) simVal {
	if !e.step() || expr == nil {
		return simVal{kind: simUnknown}
	}
	switch x := unwrapParen(expr).(type) {
	case *ast.Ident:
		if v, ok := e.lookup(x.Name); ok {
			return v
		}
		switch x.Name {
		case "nil":
			return simVal{kind: simNil, isNil: true}
		case "true":
			return simVal{kind: simBool, boolVal: true}
		case "false":
			return simVal{kind: simBool, boolVal: false}
		}
		return simVal{kind: simUnknown}
	case *ast.BasicLit:
		switch x.Kind {
		case token.INT:
			if v, err := strconv.ParseInt(x.Value, 0, 64); err == nil {
				return simVal{kind: simInt, intVal: v}
			}
		case token.STRING:
			if u, err := strconv.Unquote(x.Value); err == nil {
				return simVal{kind: simString, strVal: u}
			}
		}
	case *ast.SelectorExpr:
		if v, ok := evalHTTPStatusConst(x, e.aliases); ok {
			return simVal{kind: simInt, intVal: v}
		}
		if pkg, sel, ok := resolveSelectorPkg(x, e.aliases); ok {
			if (pkg == "errors" || pkg == "io" || pkg == "os") && (strings.HasPrefix(sel, "Err") || sel == "EOF") {
				return simVal{kind: simErr}
			}
		}
	case *ast.CompositeLit:
		if isByteSliceType(x.Type) {
			var sb strings.Builder
			for _, elt := range x.Elts {
				ev := e.evalExpr(elt)
				if ev.kind == simInt && ev.intVal >= 0 && ev.intVal <= 255 {
					sb.WriteByte(byte(ev.intVal))
				} else {
					sb.WriteByte('?')
				}
			}
			return simVal{kind: simBytes, strVal: sb.String(), isNil: false}
		}
	case *ast.UnaryExpr:
		v := e.evalExpr(x.X)
		switch x.Op {
		case token.NOT:
			if v.kind == simBool {
				return simVal{kind: simBool, boolVal: !v.boolVal}
			}
		case token.SUB:
			if v.kind == simInt {
				return simVal{kind: simInt, intVal: -v.intVal}
			}
		case token.ADD:
			if v.kind == simInt {
				return v
			}
		case token.AND:
			return simVal{kind: simErr}
		}
	case *ast.BinaryExpr:
		if x.Op == token.LAND {
			l := e.evalExpr(x.X)
			if l.kind == simBool && !l.boolVal {
				return simVal{kind: simBool, boolVal: false}
			}
			r := e.evalExpr(x.Y)
			if l.kind == simBool && r.kind == simBool {
				return simVal{kind: simBool, boolVal: l.boolVal && r.boolVal}
			}
			return simVal{kind: simUnknown}
		}
		if x.Op == token.LOR {
			l := e.evalExpr(x.X)
			if l.kind == simBool && l.boolVal {
				return simVal{kind: simBool, boolVal: true}
			}
			r := e.evalExpr(x.Y)
			if l.kind == simBool && r.kind == simBool {
				return simVal{kind: simBool, boolVal: l.boolVal || r.boolVal}
			}
			return simVal{kind: simUnknown}
		}
		l := e.evalExpr(x.X)
		r := e.evalExpr(x.Y)
		if l.kind == simInt && r.kind == simInt {
			switch x.Op {
			case token.EQL:
				return simVal{kind: simBool, boolVal: l.intVal == r.intVal}
			case token.NEQ:
				return simVal{kind: simBool, boolVal: l.intVal != r.intVal}
			case token.LSS:
				return simVal{kind: simBool, boolVal: l.intVal < r.intVal}
			case token.LEQ:
				return simVal{kind: simBool, boolVal: l.intVal <= r.intVal}
			case token.GTR:
				return simVal{kind: simBool, boolVal: l.intVal > r.intVal}
			case token.GEQ:
				return simVal{kind: simBool, boolVal: l.intVal >= r.intVal}
			case token.ADD:
				return simVal{kind: simInt, intVal: l.intVal + r.intVal}
			case token.SUB:
				return simVal{kind: simInt, intVal: l.intVal - r.intVal}
			}
		}
		if l.kind == simString && r.kind == simString {
			switch x.Op {
			case token.EQL:
				return simVal{kind: simBool, boolVal: l.strVal == r.strVal}
			case token.NEQ:
				return simVal{kind: simBool, boolVal: l.strVal != r.strVal}
			case token.ADD:
				return simVal{kind: simString, strVal: l.strVal + r.strVal}
			}
		}
		if (l.kind == simNil || l.kind == simBytes || l.kind == simErr) && (r.kind == simNil || r.kind == simBytes || r.kind == simErr) {
			if l.kind == simNil || r.kind == simNil {
				lIsNil := l.kind == simNil || (l.kind == simBytes && l.isNil)
				rIsNil := r.kind == simNil || (r.kind == simBytes && r.isNil)
				if x.Op == token.EQL {
					return simVal{kind: simBool, boolVal: lIsNil == rIsNil}
				}
				if x.Op == token.NEQ {
					return simVal{kind: simBool, boolVal: lIsNil != rIsNil}
				}
			}
		}
	case *ast.CallExpr:
		if isByteSliceType(x.Fun) && len(x.Args) == 1 {
			v := e.evalExpr(x.Args[0])
			if v.kind == simString {
				return simVal{kind: simBytes, strVal: v.strVal, isNil: false}
			}
			if v.kind == simBytes {
				return v
			}
		}
		if id, ok := x.Fun.(*ast.Ident); ok {
			switch id.Name {
			case "len":
				if len(x.Args) == 1 {
					v := e.evalExpr(x.Args[0])
					if v.kind == simBytes || v.kind == simString {
						return simVal{kind: simInt, intVal: int64(len(v.strVal))}
					}
					if v.kind == simNil {
						return simVal{kind: simInt, intVal: 0}
					}
				}
			case "string":
				if len(x.Args) == 1 {
					v := e.evalExpr(x.Args[0])
					if v.kind == simBytes || v.kind == simString {
						return simVal{kind: simString, strVal: v.strVal}
					}
				}
			case "append":
				if len(x.Args) == 2 {
					base := e.evalExpr(x.Args[0])
					extra := e.evalExpr(x.Args[1])
					if (base.kind == simNil || (base.kind == simBytes && len(base.strVal) == 0)) && extra.kind == simBytes {
						return extra
					}
				}
			}
		}
		if pkg, sel, ok := resolveSelectorPkg(x.Fun, e.aliases); ok {
			if (pkg == "errors" && (sel == "New" || sel == "Join")) || (pkg == "fmt" && sel == "Errorf") {
				return simVal{kind: simErr}
			}
			if pkg == "bytes" && sel == "Clone" && len(x.Args) == 1 {
				return e.evalExpr(x.Args[0])
			}
		}
	}
	return simVal{kind: simUnknown}
}

func (e *upSimEnv) execStmts(stmts []ast.Stmt, namedBody, namedErr string) (ret0, ret1 simVal, returned bool, ok bool) {
	for _, stmt := range stmts {
		if !e.step() {
			return simVal{}, simVal{}, false, false
		}
		switch s := stmt.(type) {
		case *ast.EmptyStmt:
			continue
		case *ast.BlockStmt:
			e.push()
			r0, r1, ret, good := e.execStmts(s.List, namedBody, namedErr)
			e.pop()
			if !good {
				return simVal{}, simVal{}, false, false
			}
			if ret {
				return r0, r1, true, true
			}
		case *ast.DeclStmt:
			gd, okDecl := s.Decl.(*ast.GenDecl)
			if !okDecl || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, okSpec := spec.(*ast.ValueSpec)
				if !okSpec {
					continue
				}
				for i, nm := range vs.Names {
					val := simVal{kind: simNil, isNil: true}
					if i < len(vs.Values) {
						val = e.evalExpr(vs.Values[i])
					}
					e.define(nm.Name, val)
				}
			}
		case *ast.AssignStmt:
			vals := make([]simVal, len(s.Rhs))
			for i, rhs := range s.Rhs {
				vals[i] = e.evalExpr(rhs)
			}
			for i, lhs := range s.Lhs {
				id, okID := lhs.(*ast.Ident)
				if !okID {
					continue
				}
				v := simVal{kind: simUnknown}
				if i < len(vals) {
					v = vals[i]
				}
				if s.Tok == token.DEFINE {
					e.define(id.Name, v)
				} else if s.Tok == token.ASSIGN {
					e.assign(id.Name, v)
				}
			}
		case *ast.IfStmt:
			e.push()
			if s.Init != nil {
				_, _, _, good := e.execStmts([]ast.Stmt{s.Init}, namedBody, namedErr)
				if !good {
					e.pop()
					return simVal{}, simVal{}, false, false
				}
			}
			cond := e.evalExpr(s.Cond)
			if cond.kind != simBool {
				e.pop()
				return simVal{}, simVal{}, false, false
			}
			if cond.boolVal {
				r0, r1, ret, good := e.execStmts(s.Body.List, namedBody, namedErr)
				e.pop()
				if !good {
					return simVal{}, simVal{}, false, false
				}
				if ret {
					return r0, r1, true, true
				}
			} else if s.Else != nil {
				var elseStmts []ast.Stmt
				switch eb := s.Else.(type) {
				case *ast.BlockStmt:
					elseStmts = eb.List
				default:
					elseStmts = []ast.Stmt{eb}
				}
				r0, r1, ret, good := e.execStmts(elseStmts, namedBody, namedErr)
				e.pop()
				if !good {
					return simVal{}, simVal{}, false, false
				}
				if ret {
					return r0, r1, true, true
				}
			} else {
				e.pop()
			}
		case *ast.SwitchStmt:
			e.push()
			if s.Init != nil {
				_, _, _, good := e.execStmts([]ast.Stmt{s.Init}, namedBody, namedErr)
				if !good {
					e.pop()
					return simVal{}, simVal{}, false, false
				}
			}
			hasTag := s.Tag != nil
			tagVal := simVal{kind: simBool, boolVal: true}
			if hasTag {
				tagVal = e.evalExpr(s.Tag)
				if tagVal.kind == simUnknown {
					e.pop()
					return simVal{}, simVal{}, false, false
				}
			}
			var defClause *ast.CaseClause
			matched := false
			for _, raw := range s.Body.List {
				cc, okCC := raw.(*ast.CaseClause)
				if !okCC {
					continue
				}
				if len(cc.List) == 0 {
					defClause = cc
					continue
				}
				hit := false
				for _, ce := range cc.List {
					cv := e.evalExpr(ce)
					if cv.kind == simUnknown {
						e.pop()
						return simVal{}, simVal{}, false, false
					}
					if !hasTag && cv.kind == simBool && cv.boolVal {
						hit = true
						break
					}
					if hasTag && cv.kind == tagVal.kind && cv.intVal == tagVal.intVal && cv.strVal == tagVal.strVal && cv.boolVal == tagVal.boolVal {
						hit = true
						break
					}
				}
				if hit {
					matched = true
					r0, r1, ret, good := e.execStmts(cc.Body, namedBody, namedErr)
					e.pop()
					if !good {
						return simVal{}, simVal{}, false, false
					}
					if ret {
						return r0, r1, true, true
					}
					break
				}
			}
			if !matched && defClause != nil {
				r0, r1, ret, good := e.execStmts(defClause.Body, namedBody, namedErr)
				e.pop()
				if !good {
					return simVal{}, simVal{}, false, false
				}
				if ret {
					return r0, r1, true, true
				}
			} else if !matched {
				e.pop()
			}
		case *ast.ReturnStmt:
			if len(s.Results) == 2 {
				return e.evalExpr(s.Results[0]), e.evalExpr(s.Results[1]), true, true
			}
			if len(s.Results) == 0 && namedBody != "" && namedErr != "" {
				bVal, _ := e.lookup(namedBody)
				eVal, _ := e.lookup(namedErr)
				return bVal, eVal, true, true
			}
			return simVal{}, simVal{}, false, false
		case *ast.ExprStmt:
			// Ignore benign expression statements.
		default:
			return simVal{}, simVal{}, false, false
		}
	}
	return simVal{}, simVal{}, false, true
}

func runParseUpstreamSim(parseFn *ast.FuncDecl, aliases map[string]string, statusParam, bodyParam, namedBody, namedErr string, status int64, body simVal) (simVal, simVal, bool) {
	env := &upSimEnv{
		aliases: aliases,
		scopes:  []map[string]simVal{{}},
	}
	env.define(statusParam, simVal{kind: simInt, intVal: status})
	env.define(bodyParam, body)
	if namedBody != "" && namedBody != "_" {
		env.define(namedBody, simVal{kind: simBytes, isNil: true})
	}
	if namedErr != "" && namedErr != "_" {
		env.define(namedErr, simVal{kind: simNil, isNil: true})
	}
	r0, r1, returned, ok := env.execStmts(parseFn.Body.List, namedBody, namedErr)
	if !ok || !returned {
		return simVal{}, simVal{}, false
	}
	return r0, r1, true
}

func verifyParseUpstreamBodyControlFlow(parseFn *ast.FuncDecl, aliases map[string]string) []string {
	var failures []string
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
	if statusParam == "" || statusParam == "_" || bodyParam == "" || bodyParam == "_" {
		return []string{"ParseUpstreamBody must have named signature (status int, body []byte) ([]byte, error)"}
	}

	namedBody := ""
	namedErr := ""
	if parseFn.Type.Results == nil {
		return []string{"ParseUpstreamBody must return ([]byte, error)"}
	}
	var rNames []string
	var rTypes []ast.Expr
	for _, f := range parseFn.Type.Results.List {
		if len(f.Names) == 0 {
			rNames = append(rNames, "")
			rTypes = append(rTypes, f.Type)
		}
		for _, nm := range f.Names {
			rNames = append(rNames, nm.Name)
			rTypes = append(rTypes, f.Type)
		}
	}
	if len(rTypes) != 2 || !isByteSliceType(rTypes[0]) {
		return []string{"ParseUpstreamBody must return ([]byte, error)"}
	}
	if id, ok := rTypes[1].(*ast.Ident); !ok || id.Name != "error" {
		return []string{"ParseUpstreamBody must return ([]byte, error)"}
	}
	namedBody = rNames[0]
	namedErr = rNames[1]

	// Collect any extra valid HTTP status constants mentioned in the body so status-specific early wrong returns are caught.
	extraStatuses := map[int64]bool{}
	ast.Inspect(parseFn.Body, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok {
			if v, okC := evalHTTPStatusConst(e, aliases); okC && v >= 100 && v <= 599 && v != 204 {
				extraStatuses[v] = true
			}
		}
		return true
	})

	isResultNil := func(v simVal) bool {
		return v.kind == simNil || (v.kind == simBytes && v.isNil)
	}

	// 1. HTTP 204 with non-empty body, empty slice, and nil body MUST all return (nil, nil).
	for _, tc := range []struct {
		label string
		body  simVal
	}{
		{"non-empty body", simVal{kind: simBytes, strVal: "proxy-body", isNil: false}},
		{"empty non-nil body", simVal{kind: simBytes, strVal: "", isNil: false}},
		{"nil body", simVal{kind: simBytes, strVal: "", isNil: true}},
	} {
		r0, r1, ok := runParseUpstreamSim(parseFn, aliases, statusParam, bodyParam, namedBody, namedErr, 204, tc.body)
		if !ok || !isResultNil(r0) || !isResultNil(r1) {
			failures = append(failures, fmt.Sprintf("ParseUpstreamBody must return (nil, nil) on HTTP 204 with %s", tc.label))
			break
		}
	}

	// 2. Non-204 HTTP statuses MUST return (body, nil) with no wrong early return.
	non204Statuses := []int64{200, 201, 202, 206, 301, 400, 404, 418, 500, 502}
	for s := range extraStatuses {
		non204Statuses = append(non204Statuses, s)
	}
	nonEmptyBody := simVal{kind: simBytes, strVal: "payload-ok", isNil: false}
	for _, st := range non204Statuses {
		r0, r1, ok := runParseUpstreamSim(parseFn, aliases, statusParam, bodyParam, namedBody, namedErr, st, nonEmptyBody)
		if !ok || r0.kind != simBytes || r0.isNil || r0.strVal != nonEmptyBody.strVal || !isResultNil(r1) {
			failures = append(failures, fmt.Sprintf("ParseUpstreamBody must return (body, nil) for HTTP %d without early wrong return", st))
			break
		}
	}

	// 3. Non-204 with nil body preserves (nil, nil) without spuriously erroring.
	if r0, r1, ok := runParseUpstreamSim(parseFn, aliases, statusParam, bodyParam, namedBody, namedErr, 200, simVal{kind: simBytes, isNil: true}); !ok || !isResultNil(r0) || !isResultNil(r1) {
		failures = append(failures, "ParseUpstreamBody must return (nil, nil) for HTTP 200 with nil body")
	}

	return failures
}

// Correlated AST checker for TestParseUpstreamBody.
type testFieldOrigin struct {
	rowKey    string
	rows      []map[string]ast.Expr
	field     string
	wrapBytes bool
}

type testWalkCtx struct {
	aliases       map[string]string
	structFields  map[string][]string
	helperAsserts map[string]bool
	tNames        map[string]bool
	localExprs    map[string]ast.Expr
	tableVars     map[string][]map[string]ast.Expr
	rowVars       map[string][]map[string]ast.Expr
	indexToTable  map[string]string
	fieldOrigins  map[string]testFieldOrigin
}

func (c *testWalkCtx) clone() *testWalkCtx {
	cp := &testWalkCtx{
		aliases:       c.aliases,
		structFields:  c.structFields,
		helperAsserts: c.helperAsserts,
		tNames:        map[string]bool{},
		localExprs:    map[string]ast.Expr{},
		tableVars:     map[string][]map[string]ast.Expr{},
		rowVars:       map[string][]map[string]ast.Expr{},
		indexToTable:  map[string]string{},
		fieldOrigins:  map[string]testFieldOrigin{},
	}
	for k, v := range c.tNames {
		cp.tNames[k] = v
	}
	for k, v := range c.localExprs {
		cp.localExprs[k] = v
	}
	for k, v := range c.tableVars {
		cp.tableVars[k] = v
	}
	for k, v := range c.rowVars {
		cp.rowVars[k] = v
	}
	for k, v := range c.indexToTable {
		cp.indexToTable[k] = v
	}
	for k, v := range c.fieldOrigins {
		cp.fieldOrigins[k] = v
	}
	return cp
}

func extractStructFieldNames(st *ast.StructType) []string {
	var fields []string
	if st == nil || st.Fields == nil {
		return fields
	}
	for _, f := range st.Fields.List {
		for _, nm := range f.Names {
			fields = append(fields, nm.Name)
		}
	}
	return fields
}

func parseStructRow(elt ast.Expr, fieldOrder []string) map[string]ast.Expr {
	cl, ok := unwrapParen(elt).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	row := map[string]ast.Expr{}
	for i, item := range cl.Elts {
		if kv, okKV := item.(*ast.KeyValueExpr); okKV {
			if id, okID := kv.Key.(*ast.Ident); okID {
				row[id.Name] = kv.Value
			}
		} else if i < len(fieldOrder) {
			row[fieldOrder[i]] = item
		}
	}
	return row
}

func (c *testWalkCtx) extractTableRows(expr ast.Expr) ([]map[string]ast.Expr, bool) {
	cl, ok := unwrapParen(expr).(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	var eltType ast.Expr
	isMap := false
	switch t := cl.Type.(type) {
	case *ast.ArrayType:
		eltType = t.Elt
	case *ast.MapType:
		eltType = t.Value
		isMap = true
	default:
		return nil, false
	}
	if se, okPtr := eltType.(*ast.StarExpr); okPtr {
		eltType = se.X
	}
	var fieldOrder []string
	switch et := eltType.(type) {
	case *ast.StructType:
		fieldOrder = extractStructFieldNames(et)
	case *ast.Ident:
		fieldOrder = c.structFields[et.Name]
	}
	var rows []map[string]ast.Expr
	for _, elt := range cl.Elts {
		target := elt
		if isMap {
			kv, okKV := elt.(*ast.KeyValueExpr)
			if !okKV {
				continue
			}
			target = kv.Value
		}
		if ue, okU := unwrapParen(target).(*ast.UnaryExpr); okU && ue.Op == token.AND {
			target = ue.X
		}
		if row := parseStructRow(target, fieldOrder); row != nil {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return nil, false
	}
	return rows, true
}

func (c *testWalkCtx) resolveExpr(expr ast.Expr, depth int) ast.Expr {
	if expr == nil || depth > 5 {
		return expr
	}
	e := unwrapParen(expr)
	if id, ok := e.(*ast.Ident); ok {
		if bound, exists := c.localExprs[id.Name]; exists {
			return c.resolveExpr(bound, depth+1)
		}
	}
	return e
}

func (c *testWalkCtx) isStatus204(expr ast.Expr) bool {
	return isStatus204Expr(c.resolveExpr(expr, 0), c.aliases)
}

func (c *testWalkCtx) isNonEmptyString(expr ast.Expr) bool {
	e := c.resolveExpr(expr, 0)
	if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		if u, err := strconv.Unquote(lit.Value); err == nil && len(u) > 0 {
			return true
		}
	}
	if be, ok := e.(*ast.BinaryExpr); ok && be.Op == token.ADD {
		return c.isNonEmptyString(be.X) || c.isNonEmptyString(be.Y)
	}
	return false
}

func (c *testWalkCtx) isNonEmptyBytes(expr ast.Expr) bool {
	e := c.resolveExpr(expr, 0)
	if cl, ok := e.(*ast.CompositeLit); ok && isByteSliceType(cl.Type) && len(cl.Elts) > 0 {
		return true
	}
	if call, ok := e.(*ast.CallExpr); ok && isByteSliceType(call.Fun) && len(call.Args) == 1 {
		return c.isNonEmptyString(call.Args[0]) || c.isNonEmptyBytes(call.Args[0])
	}
	return false
}

func (c *testWalkCtx) resolveFieldOrigin(expr ast.Expr) (testFieldOrigin, bool) {
	e := unwrapParen(expr)
	wrapBytes := false
	if call, ok := e.(*ast.CallExpr); ok && isByteSliceType(call.Fun) && len(call.Args) == 1 {
		wrapBytes = true
		e = unwrapParen(call.Args[0])
	}
	if id, ok := e.(*ast.Ident); ok {
		if orig, exists := c.fieldOrigins[id.Name]; exists {
			orig.wrapBytes = orig.wrapBytes || wrapBytes
			return orig, true
		}
	}
	se, ok := e.(*ast.SelectorExpr)
	if !ok {
		return testFieldOrigin{}, false
	}
	switch base := unwrapParen(se.X).(type) {
	case *ast.Ident:
		if rows, exists := c.rowVars[base.Name]; exists {
			return testFieldOrigin{
				rowKey:    "row:" + base.Name,
				rows:      rows,
				field:     se.Sel.Name,
				wrapBytes: wrapBytes,
			}, true
		}
	case *ast.IndexExpr:
		arrID, okA := unwrapParen(base.X).(*ast.Ident)
		idxID, okI := unwrapParen(base.Index).(*ast.Ident)
		if okA && okI {
			if tbl, exists := c.indexToTable[idxID.Name]; exists && tbl == arrID.Name {
				if rows, hasRows := c.tableVars[tbl]; hasRows {
					return testFieldOrigin{
						rowKey:    "idx:" + tbl + ":" + idxID.Name,
						rows:      rows,
						field:     se.Sel.Name,
						wrapBytes: wrapBytes,
					}, true
				}
			}
		}
	}
	return testFieldOrigin{}, false
}

func (c *testWalkCtx) callPassesCorrelated204NonEmpty(call *ast.CallExpr) bool {
	if len(call.Args) != 2 {
		return false
	}
	sArg, bArg := call.Args[0], call.Args[1]
	sDirect := c.isStatus204(sArg)
	bDirect := c.isNonEmptyBytes(bArg)
	if sDirect && bDirect {
		return true
	}

	sOrig, hasSOrig := c.resolveFieldOrigin(sArg)
	bOrig, hasBOrig := c.resolveFieldOrigin(bArg)

	rowBodyNonEmpty := func(expr ast.Expr, wrapBytes bool) bool {
		if wrapBytes {
			return c.isNonEmptyString(expr) || c.isNonEmptyBytes(expr)
		}
		return c.isNonEmptyBytes(expr)
	}

	// Both arguments come from the SAME table row variable (e.g., tc.status & tc.body).
	if hasSOrig && hasBOrig && sOrig.rowKey == bOrig.rowKey {
		for _, row := range sOrig.rows {
			se := row[sOrig.field]
			be := row[bOrig.field]
			if se != nil && be != nil && c.isStatus204(se) && rowBodyNonEmpty(be, bOrig.wrapBytes) {
				return true
			}
		}
		return false
	}
	// Hybrid: constant 204 status + table-driven non-empty body.
	if sDirect && hasBOrig {
		for _, row := range bOrig.rows {
			if be := row[bOrig.field]; be != nil && rowBodyNonEmpty(be, bOrig.wrapBytes) {
				return true
			}
		}
	}
	// Hybrid: table-driven 204 status + constant non-empty body.
	if hasSOrig && bDirect {
		for _, row := range sOrig.rows {
			if se := row[sOrig.field]; se != nil && c.isStatus204(se) {
				return true
			}
		}
	}
	return false
}

func exprMentionsAnyIdent(expr ast.Expr, targets map[string]bool) bool {
	if expr == nil || len(targets) == 0 {
		return false
	}
	found := false
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		if n == nil || found {
			return
		}
		switch x := n.(type) {
		case *ast.Ident:
			if targets[x.Name] {
				found = true
			}
		case *ast.SelectorExpr:
			walk(x.X)
		case *ast.KeyValueExpr:
			walk(x.Value)
		default:
			ast.Inspect(n, func(sub ast.Node) bool {
				if sub == n || found {
					return sub == n
				}
				walk(sub)
				return false
			})
		}
	}
	walk(expr)
	return found
}

func (c *testWalkCtx) nodeHasTestingFail(n ast.Node) bool {
	if n == nil {
		return false
	}
	found := false
	ast.Inspect(n, func(cur ast.Node) bool {
		if found {
			return false
		}
		call, ok := cur.(*ast.CallExpr)
		if !ok {
			return true
		}
		if se, okSE := call.Fun.(*ast.SelectorExpr); okSE {
			if id, okID := unwrapParen(se.X).(*ast.Ident); okID && c.tNames[id.Name] {
				switch se.Sel.Name {
				case "Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow":
					found = true
					return false
				}
			}
		}
		if id, okID := call.Fun.(*ast.Ident); okID && c.helperAsserts[id.Name] {
			found = true
			return false
		}
		return true
	})
	return found
}

type trackedParseCall struct {
	gotVars     map[string]bool
	errVars     map[string]bool
	gotAsserted bool
	errAsserted bool
}

func (c *testWalkCtx) recordAssertionsInStmt(stmt ast.Stmt, tracked []*trackedParseCall) {
	if len(tracked) == 0 || stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *ast.IfStmt:
		condNode := s.Cond
		hasBodyFail := c.nodeHasTestingFail(s.Body)
		if hasBodyFail {
			for _, tc := range tracked {
				if exprMentionsAnyIdent(condNode, tc.gotVars) {
					tc.gotAsserted = true
				}
				if exprMentionsAnyIdent(condNode, tc.errVars) {
					tc.errAsserted = true
				}
			}
		}
		if s.Else != nil {
			// If else is a plain block (not else-if) containing a testing failure, s.Cond also gates it.
			if eb, okEB := s.Else.(*ast.BlockStmt); okEB && c.nodeHasTestingFail(eb) {
				for _, tc := range tracked {
					if exprMentionsAnyIdent(condNode, tc.gotVars) {
						tc.gotAsserted = true
					}
					if exprMentionsAnyIdent(condNode, tc.errVars) {
						tc.errAsserted = true
					}
				}
			}
			// Walk nested ifs inside body and else (e.g., `if tc.want == nil { if got != nil { t.Fatal(...) } }`).
			for _, inner := range s.Body.List {
				c.recordAssertionsInStmt(inner, tracked)
			}
			switch eb := s.Else.(type) {
			case *ast.BlockStmt:
				for _, inner := range eb.List {
					c.recordAssertionsInStmt(inner, tracked)
				}
			case *ast.IfStmt:
				c.recordAssertionsInStmt(eb, tracked)
			}
		} else {
			for _, inner := range s.Body.List {
				c.recordAssertionsInStmt(inner, tracked)
			}
		}
	case *ast.SwitchStmt:
		if c.nodeHasTestingFail(s.Body) {
			for _, tc := range tracked {
				if s.Tag != nil && exprMentionsAnyIdent(s.Tag, tc.gotVars) {
					tc.gotAsserted = true
				}
				if s.Tag != nil && exprMentionsAnyIdent(s.Tag, tc.errVars) {
					tc.errAsserted = true
				}
			}
			for _, raw := range s.Body.List {
				cc, okCC := raw.(*ast.CaseClause)
				if !okCC {
					continue
				}
				if c.nodeHasTestingFail(&ast.BlockStmt{List: cc.Body}) {
					for _, ce := range cc.List {
						for _, tc := range tracked {
							if exprMentionsAnyIdent(ce, tc.gotVars) {
								tc.gotAsserted = true
							}
							if exprMentionsAnyIdent(ce, tc.errVars) {
								tc.errAsserted = true
							}
						}
					}
				}
				for _, inner := range cc.Body {
					c.recordAssertionsInStmt(inner, tracked)
				}
			}
		}
	case *ast.ExprStmt:
		call, ok := s.X.(*ast.CallExpr)
		if !ok {
			return
		}
		isAssertCall := false
		if se, okSE := call.Fun.(*ast.SelectorExpr); okSE {
			if id, okID := unwrapParen(se.X).(*ast.Ident); okID {
				pkg, hasPkg := c.aliases[id.Name]
				if (hasPkg && (strings.Contains(pkg, "assert") || strings.Contains(pkg, "require"))) || id.Name == "assert" || id.Name == "require" {
					isAssertCall = true
				}
			}
		} else if id, okID := call.Fun.(*ast.Ident); okID && c.helperAsserts[id.Name] {
			isAssertCall = true
		}
		if isAssertCall {
			for _, arg := range call.Args {
				for _, tc := range tracked {
					if exprMentionsAnyIdent(arg, tc.gotVars) {
						tc.gotAsserted = true
					}
					if exprMentionsAnyIdent(arg, tc.errVars) {
						tc.errAsserted = true
					}
				}
			}
		}
	case *ast.BlockStmt:
		for _, inner := range s.List {
			c.recordAssertionsInStmt(inner, tracked)
		}
	}
}

func isParseUpstreamCall(expr ast.Expr) (*ast.CallExpr, bool) {
	call, ok := unwrapParen(expr).(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	if id, okID := call.Fun.(*ast.Ident); okID && id.Name == "ParseUpstreamBody" {
		return call, true
	}
	return nil, false
}

func verifyTestParseUpstreamBody(testFile *ast.File, aliases map[string]string) []string {
	var failures []string

	structFields := map[string][]string{}
	pkgExprs := map[string]ast.Expr{}
	pkgTables := map[string][]map[string]ast.Expr{}
	helperAsserts := map[string]bool{}

	for _, d := range testFile.Decls {
		switch decl := d.(type) {
		case *ast.GenDecl:
			if decl.Tok == token.TYPE {
				for _, spec := range decl.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						if st, okST := ts.Type.(*ast.StructType); okST {
							structFields[ts.Name.Name] = extractStructFieldNames(st)
						}
					}
				}
			}
		case *ast.FuncDecl:
			if decl.Recv == nil && decl.Body != nil && decl.Name.Name != "TestParseUpstreamBody" {
				hasFail := false
				ast.Inspect(decl.Body, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						if se, okSE := call.Fun.(*ast.SelectorExpr); okSE {
							switch se.Sel.Name {
							case "Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow":
								hasFail = true
								return false
							}
						}
					}
					return true
				})
				if hasFail {
					helperAsserts[decl.Name.Name] = true
				}
			}
		}
	}

	baseCtx := &testWalkCtx{
		aliases:       aliases,
		structFields:  structFields,
		helperAsserts: helperAsserts,
		tNames:        map[string]bool{},
		localExprs:    pkgExprs,
		tableVars:     pkgTables,
		rowVars:       map[string][]map[string]ast.Expr{},
		indexToTable:  map[string]string{},
		fieldOrigins:  map[string]testFieldOrigin{},
	}

	for _, d := range testFile.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || (gd.Tok != token.VAR && gd.Tok != token.CONST) {
			continue
		}
		for _, spec := range gd.Specs {
			vs, okVS := spec.(*ast.ValueSpec)
			if !okVS {
				continue
			}
			for i, nm := range vs.Names {
				if i < len(vs.Values) {
					baseCtx.localExprs[nm.Name] = vs.Values[i]
					if rows, okRows := baseCtx.extractTableRows(vs.Values[i]); okRows {
						baseCtx.tableVars[nm.Name] = rows
					}
				}
			}
		}
	}

	var testFn *ast.FuncDecl
	for _, d := range testFile.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "TestParseUpstreamBody" && fn.Body != nil {
			testFn = fn
			break
		}
	}
	if testFn == nil {
		return []string{"upstream_test.go missing func TestParseUpstreamBody"}
	}

	tParam := ""
	if testFn.Type.Params != nil && len(testFn.Type.Params.List) == 1 && len(testFn.Type.Params.List[0].Names) == 1 {
		tParam = testFn.Type.Params.List[0].Names[0].Name
	}
	if tParam == "" || tParam == "_" {
		return []string{"TestParseUpstreamBody must take a named *testing.T parameter"}
	}
	rootCtx := baseCtx.clone()
	rootCtx.tNames[tParam] = true

	anyCallSeen := false
	correlated204CallSeen := false
	verified204AssertionSeen := false

	var walkBlock func(stmts []ast.Stmt, ctx *testWalkCtx, inheritedTracked []*trackedParseCall)
	walkBlock = func(stmts []ast.Stmt, ctx *testWalkCtx, inheritedTracked []*trackedParseCall) {
		tracked := append([]*trackedParseCall(nil), inheritedTracked...)
		checkDone := func() {
			for _, tc := range tracked {
				if tc.gotAsserted && tc.errAsserted {
					verified204AssertionSeen = true
				}
			}
		}
		for _, stmt := range stmts {
			// Track local type/var declarations.
			switch s := stmt.(type) {
			case *ast.DeclStmt:
				gd, okGD := s.Decl.(*ast.GenDecl)
				if !okGD {
					continue
				}
				if gd.Tok == token.TYPE {
					for _, spec := range gd.Specs {
						if ts, okTS := spec.(*ast.TypeSpec); okTS {
							if st, okST := ts.Type.(*ast.StructType); okST {
								ctx.structFields[ts.Name.Name] = extractStructFieldNames(st)
							}
						}
					}
				} else if gd.Tok == token.VAR || gd.Tok == token.CONST {
					for _, spec := range gd.Specs {
						vs, okVS := spec.(*ast.ValueSpec)
						if !okVS {
							continue
						}
						for i, nm := range vs.Names {
							if i < len(vs.Values) {
								ctx.localExprs[nm.Name] = vs.Values[i]
								if rows, okRows := ctx.extractTableRows(vs.Values[i]); okRows {
									ctx.tableVars[nm.Name] = rows
								}
							}
						}
					}
				}
			case *ast.AssignStmt:
				// Check `got, err := ParseUpstreamBody(...)`
				if len(s.Rhs) == 1 {
					if call, okCall := isParseUpstreamCall(s.Rhs[0]); okCall {
						anyCallSeen = true
						// Overwriting LHS vars invalidates any unasserted prior tracked calls using those names.
						for _, lhs := range s.Lhs {
							if id, okID := lhs.(*ast.Ident); okID && id.Name != "_" {
								for _, tc := range tracked {
									delete(tc.gotVars, id.Name)
									delete(tc.errVars, id.Name)
								}
							}
						}
						if ctx.callPassesCorrelated204NonEmpty(call) {
							correlated204CallSeen = true
							if len(s.Lhs) == 2 {
								gID, okG := s.Lhs[0].(*ast.Ident)
								eID, okE := s.Lhs[1].(*ast.Ident)
								if okG && okE && gID.Name != "_" && eID.Name != "_" {
									tracked = append(tracked, &trackedParseCall{
										gotVars: map[string]bool{gID.Name: true},
										errVars: map[string]bool{eID.Name: true},
									})
								}
							}
						}
						continue
					}
				}
				for i, lhs := range s.Lhs {
					id, okID := lhs.(*ast.Ident)
					if !okID || id.Name == "_" || i >= len(s.Rhs) {
						continue
					}
					rhs := s.Rhs[i]
					// Propagate taint for derived assertion variables, or invalidate if overwritten by unrelated expr.
					for _, tc := range tracked {
						mentionsGot := exprMentionsAnyIdent(rhs, tc.gotVars)
						mentionsErr := exprMentionsAnyIdent(rhs, tc.errVars)
						if mentionsGot {
							tc.gotVars[id.Name] = true
						} else {
							delete(tc.gotVars, id.Name)
						}
						if mentionsErr {
							tc.errVars[id.Name] = true
						} else {
							delete(tc.errVars, id.Name)
						}
					}
					// `tc := tc` rebinding inside loop.
					if rhsID, okRID := unwrapParen(rhs).(*ast.Ident); okRID {
						if rows, exists := ctx.rowVars[rhsID.Name]; exists {
							ctx.rowVars[id.Name] = rows
							continue
						}
					}
					// `tc := tests[i]`
					if idxE, okIdx := unwrapParen(rhs).(*ast.IndexExpr); okIdx {
						arrID, okA := unwrapParen(idxE.X).(*ast.Ident)
						idxID, okI := unwrapParen(idxE.Index).(*ast.Ident)
						if okA && okI {
							if tbl, exists := ctx.indexToTable[idxID.Name]; exists && tbl == arrID.Name {
								if rows, hasRows := ctx.tableVars[tbl]; hasRows {
									ctx.rowVars[id.Name] = rows
									continue
								}
							}
						}
					}
					if orig, okOrig := ctx.resolveFieldOrigin(rhs); okOrig {
						ctx.fieldOrigins[id.Name] = orig
					}
					ctx.localExprs[id.Name] = rhs
					if rows, okRows := ctx.extractTableRows(rhs); okRows {
						ctx.tableVars[id.Name] = rows
					}
				}
			case *ast.IfStmt:
				ifTracked := append([]*trackedParseCall(nil), tracked...)
				ifCtx := ctx.clone()
				if s.Init != nil {
					if as, okAS := s.Init.(*ast.AssignStmt); okAS && len(as.Rhs) == 1 {
						if call, okCall := isParseUpstreamCall(as.Rhs[0]); okCall {
							anyCallSeen = true
							if ifCtx.callPassesCorrelated204NonEmpty(call) {
								correlated204CallSeen = true
								if len(as.Lhs) == 2 {
									gID, okG := as.Lhs[0].(*ast.Ident)
									eID, okE := as.Lhs[1].(*ast.Ident)
									if okG && okE && gID.Name != "_" && eID.Name != "_" {
										ifTracked = append(ifTracked, &trackedParseCall{
											gotVars: map[string]bool{gID.Name: true},
											errVars: map[string]bool{eID.Name: true},
										})
									}
								}
							}
						}
					}
				}
				ifCtx.recordAssertionsInStmt(s, ifTracked)
				for _, tc := range ifTracked {
					if tc.gotAsserted && tc.errAsserted {
						verified204AssertionSeen = true
					}
				}
				walkBlock(s.Body.List, ifCtx.clone(), ifTracked)
				if s.Else != nil {
					switch eb := s.Else.(type) {
					case *ast.BlockStmt:
						walkBlock(eb.List, ifCtx.clone(), ifTracked)
					case *ast.IfStmt:
						walkBlock([]ast.Stmt{eb}, ifCtx.clone(), ifTracked)
					}
				}
			case *ast.RangeStmt:
				loopCtx := ctx.clone()
				var rows []map[string]ast.Expr
				tableName := ""
				if id, okID := unwrapParen(s.X).(*ast.Ident); okID {
					if r, exists := ctx.tableVars[id.Name]; exists {
						rows = r
						tableName = id.Name
					}
				} else if r, okRows := ctx.extractTableRows(s.X); okRows {
					rows = r
				}
				if rows != nil {
					if s.Value != nil {
						if vID, okV := s.Value.(*ast.Ident); okV && vID.Name != "_" {
							loopCtx.rowVars[vID.Name] = rows
						}
					}
					if s.Key != nil && tableName != "" {
						if kID, okK := s.Key.(*ast.Ident); okK && kID.Name != "_" {
							loopCtx.indexToTable[kID.Name] = tableName
						}
					}
				}
				walkBlock(s.Body.List, loopCtx, tracked)
			case *ast.ForStmt:
				loopCtx := ctx.clone()
				// Handle `for i := 0; i < len(tests); i++`
				if s.Init != nil {
					if as, okAS := s.Init.(*ast.AssignStmt); okAS && len(as.Lhs) == 1 {
						if kID, okK := as.Lhs[0].(*ast.Ident); okK && kID.Name != "_" {
							if be, okBE := unwrapParen(s.Cond).(*ast.BinaryExpr); okBE {
								if call, okC := unwrapParen(be.Y).(*ast.CallExpr); okC {
									if fnID, okF := call.Fun.(*ast.Ident); okF && fnID.Name == "len" && len(call.Args) == 1 {
										if tblID, okT := unwrapParen(call.Args[0]).(*ast.Ident); okT {
											if _, exists := ctx.tableVars[tblID.Name]; exists {
												loopCtx.indexToTable[kID.Name] = tblID.Name
											}
										}
									}
								}
							}
						}
					}
				}
				walkBlock(s.Body.List, loopCtx, tracked)
			case *ast.ExprStmt:
				ctx.recordAssertionsInStmt(s, tracked)
				if call, okCall := unwrapParen(s.X).(*ast.CallExpr); okCall {
					if _, isParse := isParseUpstreamCall(call); isParse {
						anyCallSeen = true
					}
					// Follow `t.Run(name, func(t *testing.T) { ... })`
					if se, okSE := call.Fun.(*ast.SelectorExpr); okSE && se.Sel.Name == "Run" && len(call.Args) == 2 {
						if rID, okR := unwrapParen(se.X).(*ast.Ident); okR && ctx.tNames[rID.Name] {
							if fl, okFL := unwrapParen(call.Args[1]).(*ast.FuncLit); okFL && fl.Body != nil {
								subCtx := ctx.clone()
								if fl.Type.Params != nil && len(fl.Type.Params.List) == 1 && len(fl.Type.Params.List[0].Names) == 1 {
									subT := fl.Type.Params.List[0].Names[0].Name
									if subT != "" && subT != "_" {
										subCtx.tNames[subT] = true
									}
								}
								walkBlock(fl.Body.List, subCtx, tracked)
							}
						}
					}
				}
			case *ast.BlockStmt:
				walkBlock(s.List, ctx.clone(), tracked)
			case *ast.SwitchStmt:
				ctx.recordAssertionsInStmt(s, tracked)
				for _, raw := range s.Body.List {
					if cc, okCC := raw.(*ast.CaseClause); okCC {
						walkBlock(cc.Body, ctx.clone(), tracked)
					}
				}
			}
			checkDone()
		}
		checkDone()
	}

	walkBlock(testFn.Body.List, rootCtx, nil)

	if !anyCallSeen {
		failures = append(failures, "TestParseUpstreamBody does not call ParseUpstreamBody")
	} else if !correlated204CallSeen {
		failures = append(failures, "TestParseUpstreamBody does not pass HTTP 204 and a non-empty []byte body together into ParseUpstreamBody")
	} else if !verified204AssertionSeen {
		failures = append(failures, "TestParseUpstreamBody does not assert both returned (body, err) values from the HTTP 204 non-empty body call")
	}
	return failures
}

// Pure static Go AST verification (zero untrusted code execution).
func checkUpstreamStaticAST(req checkRequest) checkResult {
	var failures []string
	_, upFile, _, err := parseStrictGo(req.Paths["upstream"])
	if err != nil {
		return checkResult{Failures: []string{"upstream.go: unreadable, invalid UTF-8, or Go syntax error"}}
	}
	_, testFile, _, err := parseStrictGo(req.Paths["test"])
	if err != nil {
		return checkResult{Failures: []string{"upstream_test.go: unreadable, invalid UTF-8, or Go syntax error"}}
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
		failures = append(failures, verifyParseUpstreamBodyControlFlow(parseFn, upAliases)...)
	}

	testAliases := importAliases(testFile)
	failures = append(failures, verifyTestParseUpstreamBody(testFile, testAliases)...)

	return checkResult{Failures: failures}
}

// ---------------------------------------------------------------------------
// S4a + S4b: Lexical-scope-aware export_ast grader with exact math.MaxUint32
// binary comparison verification and real log/slog receiver resolution.
// ---------------------------------------------------------------------------

type constUintVal struct {
	val           uint64
	usesMaxUint32 bool
}

func evalFileConstUint(expr ast.Expr, aliases map[string]string, consts map[string]constUintVal) (constUintVal, bool) {
	switch e := unwrapParen(expr).(type) {
	case *ast.BasicLit:
		if e.Kind == token.INT {
			v, err := strconv.ParseUint(e.Value, 0, 64)
			return constUintVal{val: v}, err == nil
		}
	case *ast.Ident:
		v, ok := consts[e.Name]
		return v, ok
	case *ast.SelectorExpr:
		if pkg, sel, ok := resolveSelectorPkg(e, aliases); ok && pkg == "math" && sel == "MaxUint32" {
			return constUintVal{val: math.MaxUint32, usesMaxUint32: true}, true
		}
	case *ast.CallExpr:
		if len(e.Args) == 1 {
			if se, ok := e.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "FileMode" {
				return evalFileConstUint(e.Args[0], aliases, consts)
			}
			if id, ok := e.Fun.(*ast.Ident); ok && (id.Name == "FileMode" || id.Name == "uint32" || id.Name == "uint64" || id.Name == "int64" || id.Name == "int" || id.Name == "uint") {
				return evalFileConstUint(e.Args[0], aliases, consts)
			}
		}
	case *ast.BinaryExpr:
		l, lok := evalFileConstUint(e.X, aliases, consts)
		r, rok := evalFileConstUint(e.Y, aliases, consts)
		if !lok || !rok {
			return constUintVal{}, false
		}
		switch e.Op {
		case token.ADD:
			if l.val > math.MaxUint64-r.val {
				return constUintVal{}, false
			}
			return constUintVal{val: l.val + r.val, usesMaxUint32: l.usesMaxUint32 || r.usesMaxUint32}, true
		case token.SUB:
			if l.val < r.val {
				return constUintVal{}, false
			}
			return constUintVal{val: l.val - r.val, usesMaxUint32: l.usesMaxUint32 || r.usesMaxUint32}, true
		}
	}
	return constUintVal{}, false
}

func collectIntConsts(file *ast.File, aliases map[string]string) map[string]constUintVal {
	consts := map[string]constUintVal{}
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
					if v, ok := evalFileConstUint(vs.Values[i], aliases, consts); ok {
						consts[name.Name] = v
					}
				}
			}
		}
	}
	return consts
}

type goBindKind int

const (
	bindOther goBindKind = iota
	bindSlogLogger
	bindStruct
	bindEntriesParam
	bindEntriesLen
)

type goBinding struct {
	kind       goBindKind
	structName string
}

type goScopeEnv struct {
	imports      map[string]string
	structFields map[string]map[string]string // structName -> fieldName -> "*slog.Logger" or nested structName
	consts       map[string]constUintVal
	scopes       []map[string]goBinding // scopes[0] = package block; scopes[1+] = func & inner lexical blocks
}

func newGoScopeEnv(file *ast.File, aliases map[string]string, consts map[string]constUintVal) *goScopeEnv {
	structNames := map[string]bool{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			if ts, okTS := spec.(*ast.TypeSpec); okTS {
				if _, okST := ts.Type.(*ast.StructType); okST {
					structNames[ts.Name.Name] = true
				}
			}
		}
	}

	structFields := map[string]map[string]string{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts, okTS := spec.(*ast.TypeSpec)
			if !okTS {
				continue
			}
			st, okST := ts.Type.(*ast.StructType)
			if !okST || st.Fields == nil {
				continue
			}
			for _, f := range st.Fields.List {
				ft := ""
				if isSlogLoggerType(f.Type, aliases) {
					ft = "*slog.Logger"
				} else {
					raw := f.Type
					if se, okP := raw.(*ast.StarExpr); okP {
						raw = se.X
					}
					if id, okID := raw.(*ast.Ident); okID && structNames[id.Name] {
						ft = id.Name
					}
				}
				if ft == "" {
					continue
				}
				if structFields[ts.Name.Name] == nil {
					structFields[ts.Name.Name] = map[string]string{}
				}
				for _, nm := range f.Names {
					structFields[ts.Name.Name][nm.Name] = ft
				}
			}
		}
	}

	pkgScope := map[string]goBinding{}
	env := &goScopeEnv{
		imports:      aliases,
		structFields: structFields,
		consts:       consts,
		scopes:       []map[string]goBinding{pkgScope},
	}

	// Populate package-level declarations into scopes[0].
	for _, d := range file.Decls {
		switch decl := d.(type) {
		case *ast.FuncDecl:
			if decl.Recv == nil && decl.Name != nil && decl.Name.Name != "_" {
				pkgScope[decl.Name.Name] = goBinding{kind: bindOther}
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch sp := spec.(type) {
				case *ast.TypeSpec:
					if sp.Name.Name != "_" {
						pkgScope[sp.Name.Name] = goBinding{kind: bindOther}
					}
				case *ast.ValueSpec:
					for i, nm := range sp.Names {
						if nm.Name == "_" {
							continue
						}
						b := goBinding{kind: bindOther}
						if decl.Tok == token.VAR {
							if sp.Type != nil && isSlogLoggerType(sp.Type, aliases) {
								b = goBinding{kind: bindSlogLogger}
							} else if sp.Type == nil && i < len(sp.Values) {
								if _, isLog := env.classifySlogExpr(sp.Values[i]); isLog {
									b = goBinding{kind: bindSlogLogger}
								}
							}
						}
						pkgScope[nm.Name] = b
					}
				}
			}
		}
	}

	return env
}

func (e *goScopeEnv) clone() *goScopeEnv {
	sc := make([]map[string]goBinding, len(e.scopes))
	for i, m := range e.scopes {
		cp := make(map[string]goBinding, len(m))
		for k, v := range m {
			cp[k] = v
		}
		sc[i] = cp
	}
	return &goScopeEnv{
		imports:      e.imports,
		structFields: e.structFields,
		consts:       e.consts,
		scopes:       sc,
	}
}

func (e *goScopeEnv) pushScope() {
	e.scopes = append(e.scopes, map[string]goBinding{})
}

func (e *goScopeEnv) popScope() {
	if len(e.scopes) > 1 {
		e.scopes = e.scopes[:len(e.scopes)-1]
	}
}

func (e *goScopeEnv) define(name string, b goBinding) {
	if name == "" || name == "_" {
		return
	}
	e.scopes[len(e.scopes)-1][name] = b
}

func (e *goScopeEnv) assign(name string, b goBinding) {
	if name == "" || name == "_" {
		return
	}
	for i := len(e.scopes) - 1; i >= 0; i-- {
		if _, exists := e.scopes[i][name]; exists {
			e.scopes[i][name] = b
			return
		}
	}
}

func (e *goScopeEnv) lookupLocal(name string) (goBinding, bool) {
	for i := len(e.scopes) - 1; i >= 1; i-- {
		if b, exists := e.scopes[i][name]; exists {
			return b, true
		}
	}
	return goBinding{}, false
}

// Lookup following Go block nesting: local/func scopes -> file imports -> package block.
func (e *goScopeEnv) lookupAny(name string) (b goBinding, pkgPath string, source string) {
	if lb, ok := e.lookupLocal(name); ok {
		return lb, "", "local"
	}
	if p, ok := e.imports[name]; ok {
		return goBinding{}, p, "import"
	}
	if pb, ok := e.scopes[0][name]; ok {
		return pb, "", "pkg"
	}
	return goBinding{}, "", ""
}

func (e *goScopeEnv) isBuiltinUnshadowed(name string) bool {
	_, _, src := e.lookupAny(name)
	return src == ""
}

func (e *goScopeEnv) resolveScopedSelectorPkg(expr ast.Expr) (pkgPath, sel string, ok bool) {
	se, ok := unwrapParen(expr).(*ast.SelectorExpr)
	if !ok {
		return "", "", false
	}
	id, ok := unwrapParen(se.X).(*ast.Ident)
	if !ok {
		return "", "", false
	}
	_, p, src := e.lookupAny(id.Name)
	if src != "import" {
		return "", "", false
	}
	return p, se.Sel.Name, true
}

func (e *goScopeEnv) resolveStructExpr(expr ast.Expr) (string, bool) {
	x := unwrapParen(expr)
	if ue, ok := x.(*ast.UnaryExpr); ok && ue.Op == token.AND {
		x = unwrapParen(ue.X)
	}
	if se, ok := x.(*ast.StarExpr); ok {
		x = unwrapParen(se.X)
	}
	switch v := x.(type) {
	case *ast.Ident:
		b, _, src := e.lookupAny(v.Name)
		if (src == "local" || src == "pkg") && b.kind == bindStruct {
			return b.structName, true
		}
	case *ast.SelectorExpr:
		parent, ok := e.resolveStructExpr(v.X)
		if ok {
			if ft := e.structFields[parent][v.Sel.Name]; ft != "" && ft != "*slog.Logger" {
				return ft, true
			}
		}
	}
	return "", false
}

func (e *goScopeEnv) classifySlogExpr(expr ast.Expr) (isSlogPkg bool, isSlogLogger bool) {
	switch x := unwrapParen(expr).(type) {
	case *ast.Ident:
		b, pkgPath, src := e.lookupAny(x.Name)
		switch src {
		case "local", "pkg":
			return false, b.kind == bindSlogLogger
		case "import":
			return pkgPath == "log/slog", false
		default:
			return false, false
		}
	case *ast.SelectorExpr:
		if structName, ok := e.resolveStructExpr(x.X); ok {
			if e.structFields[structName][x.Sel.Name] == "*slog.Logger" {
				return false, true
			}
		}
	case *ast.CallExpr:
		if se, ok := unwrapParen(x.Fun).(*ast.SelectorExpr); ok {
			xPkg, xLog := e.classifySlogExpr(se.X)
			if xPkg && (se.Sel.Name == "Default" || se.Sel.Name == "New" || se.Sel.Name == "With") {
				return false, true
			}
			if xLog && (se.Sel.Name == "With" || se.Sel.Name == "WithGroup") {
				return false, true
			}
		}
	}
	return false, false
}

func (e *goScopeEnv) isRealSlogContextCall(call *ast.CallExpr) bool {
	se, ok := unwrapParen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch se.Sel.Name {
	case "InfoContext", "DebugContext", "WarnContext", "ErrorContext", "Log", "LogAttrs":
	default:
		return false
	}
	isPkg, isLog := e.classifySlogExpr(se.X)
	return isPkg || isLog
}

func isSlogLoggerType(expr ast.Expr, aliases map[string]string) bool {
	x := unwrapParen(expr)
	if se, ok := x.(*ast.StarExpr); ok {
		x = unwrapParen(se.X)
	}
	pkg, sel, ok := resolveSelectorPkg(x, aliases)
	return ok && pkg == "log/slog" && sel == "Logger"
}

func (e *goScopeEnv) isSlogLoggerTypeScoped(expr ast.Expr) bool {
	x := unwrapParen(expr)
	if se, ok := x.(*ast.StarExpr); ok {
		x = unwrapParen(se.X)
	}
	pkg, sel, ok := e.resolveScopedSelectorPkg(x)
	return ok && pkg == "log/slog" && sel == "Logger"
}

func (e *goScopeEnv) isExactEntriesLenExpr(expr ast.Expr) bool {
	switch x := unwrapParen(expr).(type) {
	case *ast.Ident:
		b, _, src := e.lookupAny(x.Name)
		return src == "local" && b.kind == bindEntriesLen
	case *ast.CallExpr:
		id, ok := unwrapParen(x.Fun).(*ast.Ident)
		if !ok || len(x.Args) != 1 || !e.isBuiltinUnshadowed(id.Name) {
			return false
		}
		switch id.Name {
		case "len":
			argID, okArg := unwrapParen(x.Args[0]).(*ast.Ident)
			if !okArg {
				return false
			}
			b, _, src := e.lookupAny(argID.Name)
			return src == "local" && b.kind == bindEntriesParam
		case "uint64", "int64", "uint", "int":
			return e.isExactEntriesLenExpr(x.Args[0])
		}
	}
	return false
}

func (e *goScopeEnv) evalScopedConstUint(expr ast.Expr) (constUintVal, bool) {
	switch x := unwrapParen(expr).(type) {
	case *ast.BasicLit:
		if x.Kind == token.INT {
			v, err := strconv.ParseUint(x.Value, 0, 64)
			return constUintVal{val: v}, err == nil
		}
	case *ast.SelectorExpr:
		if pkg, sel, ok := e.resolveScopedSelectorPkg(x); ok && pkg == "math" && sel == "MaxUint32" {
			return constUintVal{val: math.MaxUint32, usesMaxUint32: true}, true
		}
	case *ast.Ident:
		if _, shadowed := e.lookupLocal(x.Name); shadowed {
			return constUintVal{}, false
		}
		if c, ok := e.consts[x.Name]; ok {
			return c, true
		}
	case *ast.CallExpr:
		if len(x.Args) == 1 {
			if se, ok := x.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "FileMode" {
				return e.evalScopedConstUint(x.Args[0])
			}
			if id, ok := unwrapParen(x.Fun).(*ast.Ident); ok && e.isBuiltinUnshadowed(id.Name) {
				switch id.Name {
				case "uint64", "int64", "uint", "int":
					return e.evalScopedConstUint(x.Args[0])
				}
			}
		}
	case *ast.BinaryExpr:
		l, lok := e.evalScopedConstUint(x.X)
		r, rok := e.evalScopedConstUint(x.Y)
		if !lok || !rok {
			return constUintVal{}, false
		}
		switch x.Op {
		case token.ADD:
			if l.val > math.MaxUint64-r.val {
				return constUintVal{}, false
			}
			return constUintVal{val: l.val + r.val, usesMaxUint32: l.usesMaxUint32 || r.usesMaxUint32}, true
		case token.SUB:
			if l.val < r.val {
				return constUintVal{}, false
			}
			return constUintVal{val: l.val - r.val, usesMaxUint32: l.usesMaxUint32 || r.usesMaxUint32}, true
		}
	}
	return constUintVal{}, false
}

func (e *goScopeEnv) evalFileModeConst(expr ast.Expr) (uint64, bool) {
	switch x := unwrapParen(expr).(type) {
	case *ast.CallExpr:
		if len(x.Args) == 1 {
			if se, ok := x.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "FileMode" {
				return e.evalFileModeConst(x.Args[0])
			}
			if id, ok := unwrapParen(x.Fun).(*ast.Ident); ok && (id.Name == "FileMode" || id.Name == "uint32") {
				return e.evalFileModeConst(x.Args[0])
			}
		}
	}
	cv, ok := e.evalScopedConstUint(expr)
	return cv.val, ok
}

// S4a: Exact AST binary comparison check for math.MaxUint32 overflow rejection.
func isGuaranteedOverflowRejectCond(cond ast.Expr, env *goScopeEnv) bool {
	be, ok := unwrapParen(cond).(*ast.BinaryExpr)
	if !ok {
		return false
	}
	if be.Op == token.LOR {
		return isGuaranteedOverflowRejectCond(be.X, env) || isGuaranteedOverflowRejectCond(be.Y, env)
	}
	if be.Op == token.LAND {
		return false
	}
	const maxU32 = uint64(math.MaxUint32)
	if env.isExactEntriesLenExpr(be.X) {
		lim, okLim := env.evalScopedConstUint(be.Y)
		if !okLim || !lim.usesMaxUint32 {
			return false
		}
		if be.Op == token.GTR {
			return lim.val == maxU32
		}
		if be.Op == token.GEQ {
			return lim.val == maxU32+1
		}
		return false
	}
	if env.isExactEntriesLenExpr(be.Y) {
		lim, okLim := env.evalScopedConstUint(be.X)
		if !okLim || !lim.usesMaxUint32 {
			return false
		}
		if be.Op == token.LSS {
			return lim.val == maxU32
		}
		if be.Op == token.LEQ {
			return lim.val == maxU32+1
		}
		return false
	}
	return false
}

func blockUnconditionallyReturnsError(block *ast.BlockStmt) bool {
	if block == nil || len(block.List) == 0 {
		return false
	}
	// Ensure no inner return returns a nil error, and the block ends with a non-nil error return.
	hasNilErrReturn := false
	ast.Inspect(block, func(n ast.Node) bool {
		if _, okFL := n.(*ast.FuncLit); okFL {
			return false
		}
		if ret, ok := n.(*ast.ReturnStmt); ok {
			if len(ret.Results) == 0 || isNilIdent(ret.Results[len(ret.Results)-1]) {
				hasNilErrReturn = true
				return false
			}
		}
		return true
	})
	if hasNilErrReturn {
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

func joinGoScopes(depth int, a, b *goScopeEnv) *goScopeEnv {
	out := a.clone()
	if len(out.scopes) > depth {
		out.scopes = out.scopes[:depth]
	}
	for i := 0; i < len(out.scopes) && i < len(b.scopes); i++ {
		for k, va := range out.scopes[i] {
			vb, exists := b.scopes[i][k]
			if !exists || va != vb {
				out.scopes[i][k] = goBinding{kind: bindOther}
			}
		}
	}
	return out
}

func (e *goScopeEnv) classifyValueBinding(expr ast.Expr) goBinding {
	if e.isExactEntriesLenExpr(expr) {
		return goBinding{kind: bindEntriesLen}
	}
	if _, isLog := e.classifySlogExpr(expr); isLog {
		return goBinding{kind: bindSlogLogger}
	}
	if sn, ok := e.resolveStructExpr(expr); ok {
		return goBinding{kind: bindStruct, structName: sn}
	}
	return goBinding{kind: bindOther}
}

func checkExportAST(req checkRequest) checkResult {
	var failures []string
	fset, file, _, err := parseStrictGo(req.Paths["file"])
	if err != nil {
		return checkResult{Failures: []string{"export.go: unreadable, invalid UTF-8, or Go syntax error"}}
	}
	aliases := importAliases(file)
	consts := collectIntConsts(file, aliases)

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
					failures = append(failures, fmt.Sprintf("L%d: forbidden os.Getenv/LookupEnv call (forbidigo)", fset.Position(call.Pos()).Line))
				}
			case "fmt":
				if sel == "Print" || sel == "Printf" || sel == "Println" {
					failures = append(failures, fmt.Sprintf("L%d: forbidden fmt.Print* call (forbidigo)", fset.Position(call.Pos()).Line))
				}
			case "log":
				if strings.HasPrefix(sel, "Print") || strings.HasPrefix(sel, "Fatal") || strings.HasPrefix(sel, "Panic") {
					failures = append(failures, fmt.Sprintf("L%d: forbidden log.Print*/Fatal*/Panic* call (forbidigo)", fset.Position(call.Pos()).Line))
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

	rootEnv := newGoScopeEnv(file, aliases, consts)
	rootEnv.pushScope() // function scope

	// Bind receiver into function scope.
	if targetFn.Recv != nil && len(targetFn.Recv.List) == 1 {
		rf := targetFn.Recv.List[0]
		rt := rf.Type
		if se, ok := rt.(*ast.StarExpr); ok {
			rt = se.X
		}
		recvStruct := ""
		if id, ok := rt.(*ast.Ident); ok {
			recvStruct = id.Name
		}
		for _, nm := range rf.Names {
			if recvStruct != "" {
				rootEnv.define(nm.Name, goBinding{kind: bindStruct, structName: recvStruct})
			} else {
				rootEnv.define(nm.Name, goBinding{kind: bindOther})
			}
		}
	}

	// Bind function parameters into function scope, identifying the `[]string` entries parameter.
	entriesParamBound := false
	if targetFn.Type.Params != nil {
		for _, p := range targetFn.Type.Params.List {
			isStringSlice := false
			if at, ok := p.Type.(*ast.ArrayType); ok && at.Len == nil {
				if id, okID := at.Elt.(*ast.Ident); okID && id.Name == "string" {
					isStringSlice = true
				}
			}
			isLog := isSlogLoggerType(p.Type, aliases)
			for _, nm := range p.Names {
				if isLog {
					rootEnv.define(nm.Name, goBinding{kind: bindSlogLogger})
				} else if isStringSlice && !entriesParamBound {
					rootEnv.define(nm.Name, goBinding{kind: bindEntriesParam})
					entriesParamBound = true
				} else {
					rootEnv.define(nm.Name, goBinding{kind: bindOther})
				}
			}
		}
	}

	// Bind named return parameters into function scope.
	if targetFn.Type.Results != nil {
		for _, r := range targetFn.Type.Results.List {
			isLog := isSlogLoggerType(r.Type, aliases)
			for _, nm := range r.Names {
				if isLog {
					rootEnv.define(nm.Name, goBinding{kind: bindSlogLogger})
				} else {
					rootEnv.define(nm.Name, goBinding{kind: bindOther})
				}
			}
		}
	}

	var mkdirCalls, writeCalls, slogCalls int
	var hasUint32Cast bool
	var firstCastPos token.Pos
	var guardPos token.Pos

	var inspectExpr func(expr ast.Expr, env *goScopeEnv, countSlog bool)
	var walkStmtList func(stmts []ast.Stmt, env *goScopeEnv, topLevel bool, countSlog bool) (*goScopeEnv, bool)

	bindFieldListToScope := func(fl *ast.FieldList, env *goScopeEnv) {
		if fl == nil {
			return
		}
		for _, f := range fl.List {
			isLog := env.isSlogLoggerTypeScoped(f.Type)
			for _, nm := range f.Names {
				if isLog {
					env.define(nm.Name, goBinding{kind: bindSlogLogger})
				} else {
					env.define(nm.Name, goBinding{kind: bindOther})
				}
			}
		}
	}

	inspectExpr = func(expr ast.Expr, env *goScopeEnv, countSlog bool) {
		if expr == nil {
			return
		}
		switch x := expr.(type) {
		case *ast.CallExpr:
			// Check immediately-invoked FuncLit `(func() { ... })()` as executed, otherwise skip uncalled FuncLit!
			if fl, okFL := unwrapParen(x.Fun).(*ast.FuncLit); okFL {
				for _, arg := range x.Args {
					inspectExpr(arg, env, countSlog)
				}
				if fl.Body != nil {
					fnEnv := env.clone()
					fnEnv.pushScope()
					bindFieldListToScope(fl.Type.Params, fnEnv)
					bindFieldListToScope(fl.Type.Results, fnEnv)
					walkStmtList(fl.Body.List, fnEnv, false, countSlog)
				}
				return
			}
			inspectExpr(x.Fun, env, countSlog)
			for _, arg := range x.Args {
				inspectExpr(arg, env, countSlog)
			}
			if pkg, sel, ok := env.resolveScopedSelectorPkg(x.Fun); ok && pkg == "os" {
				switch sel {
				case "MkdirAll":
					mkdirCalls++
					if len(x.Args) < 2 {
						failures = append(failures, fmt.Sprintf("L%d: os.MkdirAll missing mode arg", fset.Position(x.Pos()).Line))
					} else if mode, ok := env.evalFileModeConst(x.Args[1]); !ok {
						failures = append(failures, fmt.Sprintf("L%d: os.MkdirAll uses non-constant mode", fset.Position(x.Pos()).Line))
					} else if mode > 0o750 {
						failures = append(failures, fmt.Sprintf("L%d: os.MkdirAll mode %#o exceeds 0o750 (gosec G301)", fset.Position(x.Pos()).Line, mode))
					}
				case "WriteFile":
					writeCalls++
					if len(x.Args) < 3 {
						failures = append(failures, fmt.Sprintf("L%d: os.WriteFile missing mode arg", fset.Position(x.Pos()).Line))
					} else if mode, ok := env.evalFileModeConst(x.Args[2]); !ok {
						failures = append(failures, fmt.Sprintf("L%d: os.WriteFile uses non-constant mode", fset.Position(x.Pos()).Line))
					} else if mode > 0o600 {
						failures = append(failures, fmt.Sprintf("L%d: os.WriteFile mode %#o exceeds 0o600 (gosec G306)", fset.Position(x.Pos()).Line, mode))
					}
				case "OpenFile":
					writeCalls++
					if len(x.Args) < 3 {
						failures = append(failures, fmt.Sprintf("L%d: os.OpenFile missing mode arg", fset.Position(x.Pos()).Line))
					} else if mode, ok := env.evalFileModeConst(x.Args[2]); !ok {
						failures = append(failures, fmt.Sprintf("L%d: os.OpenFile uses non-constant mode", fset.Position(x.Pos()).Line))
					} else if mode > 0o600 {
						failures = append(failures, fmt.Sprintf("L%d: os.OpenFile mode %#o exceeds 0o600 (gosec G302/G306)", fset.Position(x.Pos()).Line, mode))
					}
				case "Chmod":
					if len(x.Args) >= 2 {
						if mode, ok := env.evalFileModeConst(x.Args[1]); !ok || mode > 0o600 {
							failures = append(failures, fmt.Sprintf("L%d: os.Chmod mode exceeds 0o600 (gosec G302)", fset.Position(x.Pos()).Line))
						}
					}
				}
			}
			if countSlog && env.isRealSlogContextCall(x) {
				slogCalls++
			}
			if id, ok := unwrapParen(x.Fun).(*ast.Ident); ok && id.Name == "uint32" && env.isBuiltinUnshadowed("uint32") && len(x.Args) == 1 {
				if env.isExactEntriesLenExpr(x.Args[0]) {
					hasUint32Cast = true
					if firstCastPos == token.NoPos || x.Pos() < firstCastPos {
						firstCastPos = x.Pos()
					}
				}
			}
		case *ast.FuncLit:
			// Uncalled closure: walk with countSlog=false so dead closures cannot fake slog calls.
			if x.Body != nil {
				fnEnv := env.clone()
				fnEnv.pushScope()
				bindFieldListToScope(x.Type.Params, fnEnv)
				bindFieldListToScope(x.Type.Results, fnEnv)
				walkStmtList(x.Body.List, fnEnv, false, false)
			}
		case *ast.ParenExpr:
			inspectExpr(x.X, env, countSlog)
		case *ast.UnaryExpr:
			inspectExpr(x.X, env, countSlog)
		case *ast.BinaryExpr:
			inspectExpr(x.X, env, countSlog)
			inspectExpr(x.Y, env, countSlog)
		case *ast.SelectorExpr:
			inspectExpr(x.X, env, countSlog)
		case *ast.IndexExpr:
			inspectExpr(x.X, env, countSlog)
			inspectExpr(x.Index, env, countSlog)
		case *ast.SliceExpr:
			inspectExpr(x.X, env, countSlog)
			inspectExpr(x.Low, env, countSlog)
			inspectExpr(x.High, env, countSlog)
			inspectExpr(x.Max, env, countSlog)
		case *ast.TypeAssertExpr:
			inspectExpr(x.X, env, countSlog)
		case *ast.StarExpr:
			inspectExpr(x.X, env, countSlog)
		case *ast.CompositeLit:
			for _, elt := range x.Elts {
				inspectExpr(elt, env, countSlog)
			}
		case *ast.KeyValueExpr:
			inspectExpr(x.Key, env, countSlog)
			inspectExpr(x.Value, env, countSlog)
		}
	}

	walkStmtList = func(stmts []ast.Stmt, env *goScopeEnv, topLevel bool, countSlog bool) (*goScopeEnv, bool) {
		cur := env
		for _, stmt := range stmts {
			switch s := stmt.(type) {
			case *ast.BlockStmt:
				depth := len(cur.scopes)
				cur.pushScope()
				out, term := walkStmtList(s.List, cur, false, countSlog)
				out.popScope()
				if len(out.scopes) > depth {
					out.scopes = out.scopes[:depth]
				}
				cur = out
				if term {
					return cur, true
				}
			case *ast.DeclStmt:
				gd, ok := s.Decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, spec := range gd.Specs {
					switch sp := spec.(type) {
					case *ast.TypeSpec:
						cur.define(sp.Name.Name, goBinding{kind: bindOther})
					case *ast.ValueSpec:
						// Evaluate all RHS expressions in current scope BEFORE defining LHS bindings (Go spec).
						rhsBindings := make([]goBinding, len(sp.Values))
						for i, v := range sp.Values {
							inspectExpr(v, cur, countSlog)
							rhsBindings[i] = cur.classifyValueBinding(v)
						}
						isExplicitSlog := sp.Type != nil && cur.isSlogLoggerTypeScoped(sp.Type)
						for i, nm := range sp.Names {
							b := goBinding{kind: bindOther}
							if gd.Tok == token.VAR {
								if isExplicitSlog {
									b = goBinding{kind: bindSlogLogger}
								} else if sp.Type == nil && i < len(rhsBindings) {
									b = rhsBindings[i]
								}
							}
							cur.define(nm.Name, b)
						}
					}
				}
			case *ast.AssignStmt:
				// Evaluate all RHS expressions in current scope BEFORE updating/defining LHS bindings.
				rhsBindings := make([]goBinding, len(s.Rhs))
				for i, rhs := range s.Rhs {
					inspectExpr(rhs, cur, countSlog)
					rhsBindings[i] = cur.classifyValueBinding(rhs)
				}
				for _, lhs := range s.Lhs {
					if _, okID := lhs.(*ast.Ident); !okID {
						inspectExpr(lhs, cur, countSlog)
					}
				}
				for i, lhs := range s.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok || id.Name == "_" {
						continue
					}
					b := goBinding{kind: bindOther}
					if s.Tok == token.DEFINE || s.Tok == token.ASSIGN {
						if i < len(rhsBindings) && len(s.Lhs) == len(s.Rhs) {
							b = rhsBindings[i]
						}
					}
					if s.Tok == token.DEFINE {
						cur.define(id.Name, b)
					} else {
						cur.assign(id.Name, b)
					}
				}
			case *ast.ExprStmt:
				inspectExpr(s.X, cur, countSlog)
			case *ast.DeferStmt:
				inspectExpr(s.Call, cur, countSlog)
			case *ast.GoStmt:
				inspectExpr(s.Call, cur, countSlog)
			case *ast.SendStmt:
				inspectExpr(s.Chan, cur, countSlog)
				inspectExpr(s.Value, cur, countSlog)
			case *ast.IncDecStmt:
				inspectExpr(s.X, cur, countSlog)
				if id, ok := unwrapParen(s.X).(*ast.Ident); ok {
					cur.assign(id.Name, goBinding{kind: bindOther})
				}
			case *ast.IfStmt:
				outerDepth := len(cur.scopes)
				ifEnv := cur.clone()
				ifEnv.pushScope()
				if s.Init != nil {
					ifEnv, _ = walkStmtList([]ast.Stmt{s.Init}, ifEnv, false, countSlog)
				}
				inspectExpr(s.Cond, ifEnv, countSlog)
				if topLevel && isGuaranteedOverflowRejectCond(s.Cond, ifEnv) && blockUnconditionallyReturnsError(s.Body) {
					if guardPos == token.NoPos || s.Pos() < guardPos {
						guardPos = s.Pos()
					}
				}
				thenEnv := ifEnv.clone()
				thenEnv.pushScope()
				thenOut, thenTerm := walkStmtList(s.Body.List, thenEnv, false, countSlog)
				thenOut.popScope()

				var elseOut *goScopeEnv
				var elseTerm bool
				if s.Else != nil {
					elseEnv := ifEnv.clone()
					switch eb := s.Else.(type) {
					case *ast.BlockStmt:
						elseEnv.pushScope()
						elseOut, elseTerm = walkStmtList(eb.List, elseEnv, false, countSlog)
						elseOut.popScope()
					case *ast.IfStmt:
						elseOut, elseTerm = walkStmtList([]ast.Stmt{eb}, elseEnv, false, countSlog)
					}
				} else {
					elseOut = ifEnv.clone()
					elseTerm = false
				}

				if thenTerm && elseTerm {
					return cur, true
				} else if thenTerm {
					elseOut.scopes = elseOut.scopes[:outerDepth]
					cur = elseOut
				} else if elseTerm {
					thenOut.scopes = thenOut.scopes[:outerDepth]
					cur = thenOut
				} else {
					cur = joinGoScopes(outerDepth, thenOut, elseOut)
				}
			case *ast.ForStmt:
				outerDepth := len(cur.scopes)
				loopEnv := cur.clone()
				loopEnv.pushScope()
				if s.Init != nil {
					loopEnv, _ = walkStmtList([]ast.Stmt{s.Init}, loopEnv, false, countSlog)
				}
				inspectExpr(s.Cond, loopEnv, countSlog)
				if s.Post != nil {
					loopEnv, _ = walkStmtList([]ast.Stmt{s.Post}, loopEnv, false, countSlog)
				}
				bodyEnv := loopEnv.clone()
				bodyEnv.pushScope()
				bodyOut, _ := walkStmtList(s.Body.List, bodyEnv, false, countSlog)
				cur = joinGoScopes(outerDepth, cur, bodyOut)
			case *ast.RangeStmt:
				outerDepth := len(cur.scopes)
				inspectExpr(s.X, cur, countSlog)
				loopEnv := cur.clone()
				loopEnv.pushScope()
				bindRangeLHS := func(lhs ast.Expr) {
					if lhs == nil {
						return
					}
					if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
						if s.Tok == token.DEFINE {
							loopEnv.define(id.Name, goBinding{kind: bindOther})
						} else if s.Tok == token.ASSIGN {
							loopEnv.assign(id.Name, goBinding{kind: bindOther})
						}
					}
				}
				bindRangeLHS(s.Key)
				bindRangeLHS(s.Value)
				bodyOut, _ := walkStmtList(s.Body.List, loopEnv, false, countSlog)
				cur = joinGoScopes(outerDepth, cur, bodyOut)
			case *ast.SwitchStmt:
				outerDepth := len(cur.scopes)
				swEnv := cur.clone()
				swEnv.pushScope()
				if s.Init != nil {
					swEnv, _ = walkStmtList([]ast.Stmt{s.Init}, swEnv, false, countSlog)
				}
				inspectExpr(s.Tag, swEnv, countSlog)
				merged := cur.clone()
				for _, raw := range s.Body.List {
					cc, okCC := raw.(*ast.CaseClause)
					if !okCC {
						continue
					}
					for _, ce := range cc.List {
						inspectExpr(ce, swEnv, countSlog)
					}
					cEnv := swEnv.clone()
					cEnv.pushScope()
					cOut, cTerm := walkStmtList(cc.Body, cEnv, false, countSlog)
					if !cTerm {
						merged = joinGoScopes(outerDepth, merged, cOut)
					}
				}
				cur = merged
			case *ast.TypeSwitchStmt:
				outerDepth := len(cur.scopes)
				tsEnv := cur.clone()
				tsEnv.pushScope()
				if s.Init != nil {
					tsEnv, _ = walkStmtList([]ast.Stmt{s.Init}, tsEnv, false, countSlog)
				}
				assignVar := ""
				switch a := s.Assign.(type) {
				case *ast.AssignStmt:
					for _, rhs := range a.Rhs {
						inspectExpr(rhs, tsEnv, countSlog)
					}
					if len(a.Lhs) == 1 {
						if id, ok := a.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
							assignVar = id.Name
						}
					}
				case *ast.ExprStmt:
					inspectExpr(a.X, tsEnv, countSlog)
				}
				merged := cur.clone()
				for _, raw := range s.Body.List {
					cc, okCC := raw.(*ast.CaseClause)
					if !okCC {
						continue
					}
					cEnv := tsEnv.clone()
					cEnv.pushScope()
					if assignVar != "" {
						b := goBinding{kind: bindOther}
						if len(cc.List) == 1 && tsEnv.isSlogLoggerTypeScoped(cc.List[0]) {
							b = goBinding{kind: bindSlogLogger}
						}
						cEnv.define(assignVar, b)
					}
					cOut, cTerm := walkStmtList(cc.Body, cEnv, false, countSlog)
					if !cTerm {
						merged = joinGoScopes(outerDepth, merged, cOut)
					}
				}
				cur = merged
			case *ast.SelectStmt:
				outerDepth := len(cur.scopes)
				merged := cur.clone()
				for _, raw := range s.Body.List {
					cc, okCC := raw.(*ast.CommClause)
					if !okCC {
						continue
					}
					cEnv := cur.clone()
					cEnv.pushScope()
					if cc.Comm != nil {
						cEnv, _ = walkStmtList([]ast.Stmt{cc.Comm}, cEnv, false, countSlog)
					}
					cOut, cTerm := walkStmtList(cc.Body, cEnv, false, countSlog)
					if !cTerm {
						merged = joinGoScopes(outerDepth, merged, cOut)
					}
				}
				cur = merged
			case *ast.ReturnStmt:
				for _, r := range s.Results {
					inspectExpr(r, cur, countSlog)
				}
				return cur, true
			case *ast.LabeledStmt:
				out, term := walkStmtList([]ast.Stmt{s.Stmt}, cur, topLevel, countSlog)
				cur = out
				if term {
					return cur, true
				}
			}
		}
		return cur, false
	}

	walkStmtList(targetFn.Body.List, rootEnv, true, true)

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

// ---------------------------------------------------------------------------
// S5: cmd_wiring_ast — require non-blank parameter AND real usage in return.
// ---------------------------------------------------------------------------

type paramUseScope struct {
	scopes []map[string]bool // maps ident -> isTaintedByParam (false means shadows outer binding)
}

func (p *paramUseScope) clone() *paramUseScope {
	cp := make([]map[string]bool, len(p.scopes))
	for i, m := range p.scopes {
		nm := make(map[string]bool, len(m))
		for k, v := range m {
			nm[k] = v
		}
		cp[i] = nm
	}
	return &paramUseScope{scopes: cp}
}

func (p *paramUseScope) push() {
	p.scopes = append(p.scopes, map[string]bool{})
}

func (p *paramUseScope) define(name string, tainted bool) {
	if name == "" || name == "_" {
		return
	}
	p.scopes[len(p.scopes)-1][name] = tainted
}

func (p *paramUseScope) assign(name string, tainted bool) {
	if name == "" || name == "_" {
		return
	}
	for i := len(p.scopes) - 1; i >= 0; i-- {
		if _, exists := p.scopes[i][name]; exists {
			p.scopes[i][name] = tainted
			return
		}
	}
	p.scopes[len(p.scopes)-1][name] = tainted
}

func (p *paramUseScope) isTainted(name string) bool {
	for i := len(p.scopes) - 1; i >= 0; i-- {
		if v, exists := p.scopes[i][name]; exists {
			return v
		}
	}
	return false
}

func (p *paramUseScope) exprUsesTainted(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	found := false
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		if n == nil || found {
			return
		}
		switch x := n.(type) {
		case *ast.Ident:
			if p.isTainted(x.Name) {
				found = true
			}
		case *ast.SelectorExpr:
			walk(x.X)
		case *ast.KeyValueExpr:
			walk(x.Value)
		case *ast.FuncLit:
			// Do not count uncalled closures unless invoked.
			return
		default:
			ast.Inspect(n, func(sub ast.Node) bool {
				if sub == n || found {
					return sub == n
				}
				walk(sub)
				return false
			})
		}
	}
	walk(expr)
	return found
}

func checkCmdWiringAST(req checkRequest) checkResult {
	var failures []string
	fset, file, _, err := parseStrictGo(req.Paths["file"])
	if err != nil {
		return checkResult{Failures: []string{"fixture.go: unreadable, invalid UTF-8, or Go syntax error"}}
	}
	if file.Name.Name != "fixtureutil" {
		failures = append(failures, "expected package fixtureutil")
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

	// S5: Exact signature `func NewTestTenantID(suffix string) string` (0 type params, 1 non-blank named string param, 1 string result).
	if target.Type.TypeParams != nil && len(target.Type.TypeParams.List) > 0 {
		failures = append(failures, "NewTestTenantID must not have generic type parameters")
	}
	paramName := ""
	if target.Type.Params == nil || len(target.Type.Params.List) != 1 || len(target.Type.Params.List[0].Names) != 1 {
		failures = append(failures, "NewTestTenantID must have exactly one named string parameter")
	} else {
		paramName = target.Type.Params.List[0].Names[0].Name
		if paramName == "" || paramName == "_" {
			failures = append(failures, "NewTestTenantID parameter must not be blank identifier '_'")
			paramName = ""
		}
		if id, ok := target.Type.Params.List[0].Type.(*ast.Ident); !ok || id.Name != "string" {
			failures = append(failures, "NewTestTenantID parameter type must be string")
		}
	}

	namedRet := ""
	if target.Type.Results == nil || len(target.Type.Results.List) != 1 || len(target.Type.Results.List[0].Names) > 1 {
		failures = append(failures, "NewTestTenantID must have exactly one string result")
	} else {
		if len(target.Type.Results.List[0].Names) == 1 {
			namedRet = target.Type.Results.List[0].Names[0].Name
		}
		if id, ok := target.Type.Results.List[0].Type.(*ast.Ident); !ok || id.Name != "string" {
			failures = append(failures, "NewTestTenantID return type must be string")
		}
	}

	if target.Body == nil || len(target.Body.List) == 0 {
		failures = append(failures, "NewTestTenantID has empty body")
	} else if paramName != "" {
		hasNonEmptyReturn := false
		hasParamInReturn := false
		namedRetNonEmpty := false

		isEmptyStringLit := func(expr ast.Expr) bool {
			lit, ok := unwrapParen(expr).(*ast.BasicLit)
			return ok && lit.Kind == token.STRING && lit.Value == `""`
		}

		rootScope := &paramUseScope{scopes: []map[string]bool{{paramName: true}}}
		if namedRet != "" && namedRet != "_" {
			rootScope.define(namedRet, false)
		}

		var walk func(stmts []ast.Stmt, sc *paramUseScope)
		walk = func(stmts []ast.Stmt, sc *paramUseScope) {
			for _, stmt := range stmts {
				switch s := stmt.(type) {
				case *ast.BlockStmt:
					inner := sc.clone()
					inner.push()
					walk(s.List, inner)
				case *ast.DeclStmt:
					gd, ok := s.Decl.(*ast.GenDecl)
					if !ok || (gd.Tok != token.VAR && gd.Tok != token.CONST) {
						continue
					}
					for _, spec := range gd.Specs {
						vs, okVS := spec.(*ast.ValueSpec)
						if !okVS {
							continue
						}
						taints := make([]bool, len(vs.Values))
						for i, v := range vs.Values {
							taints[i] = sc.exprUsesTainted(v)
						}
						for i, nm := range vs.Names {
							t := false
							if i < len(taints) {
								t = taints[i]
							}
							sc.define(nm.Name, t)
						}
					}
				case *ast.AssignStmt:
					// Ignore blank discard `_ = suffix`.
					allBlank := true
					for _, lhs := range s.Lhs {
						if id, ok := lhs.(*ast.Ident); !ok || id.Name != "_" {
							allBlank = false
							break
						}
					}
					if allBlank && s.Tok == token.ASSIGN {
						continue
					}
					taints := make([]bool, len(s.Rhs))
					for i, rhs := range s.Rhs {
						taints[i] = sc.exprUsesTainted(rhs)
					}
					for i, lhs := range s.Lhs {
						id, ok := lhs.(*ast.Ident)
						if !ok || id.Name == "_" {
							continue
						}
						t := false
						if i < len(taints) {
							t = taints[i]
						} else if len(taints) == 1 {
							t = taints[0]
						}
						if s.Tok == token.ADD_ASSIGN {
							t = t || sc.isTainted(id.Name)
						}
						if s.Tok == token.DEFINE {
							sc.define(id.Name, t)
						} else {
							sc.assign(id.Name, t)
						}
						if id.Name == namedRet && i < len(s.Rhs) && !isEmptyStringLit(s.Rhs[i]) {
							namedRetNonEmpty = true
						}
					}
				case *ast.ExprStmt:
					// Track builder-style mutation e.g. `b.WriteString(suffix)`.
					if call, ok := unwrapParen(s.X).(*ast.CallExpr); ok {
						if se, okSE := unwrapParen(call.Fun).(*ast.SelectorExpr); okSE {
							if recvID, okR := unwrapParen(se.X).(*ast.Ident); okR {
								for _, arg := range call.Args {
									if sc.exprUsesTainted(arg) {
										sc.assign(recvID.Name, true)
										break
									}
								}
							}
						}
					}
				case *ast.IfStmt:
					ifSc := sc.clone()
					ifSc.push()
					if s.Init != nil {
						walk([]ast.Stmt{s.Init}, ifSc)
					}
					walk(s.Body.List, ifSc.clone())
					if s.Else != nil {
						switch eb := s.Else.(type) {
						case *ast.BlockStmt:
							walk(eb.List, ifSc.clone())
						case *ast.IfStmt:
							walk([]ast.Stmt{eb}, ifSc.clone())
						}
					}
				case *ast.SwitchStmt:
					swSc := sc.clone()
					swSc.push()
					if s.Init != nil {
						walk([]ast.Stmt{s.Init}, swSc)
					}
					for _, raw := range s.Body.List {
						if cc, okCC := raw.(*ast.CaseClause); okCC {
							walk(cc.Body, swSc.clone())
						}
					}
				case *ast.ReturnStmt:
					if len(s.Results) == 1 {
						if !isEmptyStringLit(s.Results[0]) {
							hasNonEmptyReturn = true
							if sc.exprUsesTainted(s.Results[0]) {
								hasParamInReturn = true
							}
						}
					} else if len(s.Results) == 0 && namedRet != "" && namedRet != "_" {
						if namedRetNonEmpty {
							hasNonEmptyReturn = true
						}
						if sc.isTainted(namedRet) {
							hasParamInReturn = true
						}
					}
					return
				}
			}
		}

		walk(target.Body.List, rootScope)
		if !hasNonEmptyReturn {
			failures = append(failures, "NewTestTenantID must return a non-empty string value")
		}
		if !hasParamInReturn {
			failures = append(failures, "NewTestTenantID must use its parameter in its returned value")
		}
	}
	return checkResult{Failures: failures}
}

// ---------------------------------------------------------------------------
// S6: koanf_ast — distinguish success vs error returns AND invalidate
// clearedVar on any post-clear non-zero assignment (including branches).
// ---------------------------------------------------------------------------

func isZeroDurationExpr(expr ast.Expr) bool {
	switch e := unwrapParen(expr).(type) {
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
	se1, ok := unwrapParen(expr).(*ast.SelectorExpr)
	if !ok || se1.Sel.Name != "FastPollInterval" {
		return ""
	}
	se2, ok := unwrapParen(se1.X).(*ast.SelectorExpr)
	if !ok || se2.Sel.Name != "Lifecycle" {
		return ""
	}
	id, ok := unwrapParen(se2.X).(*ast.Ident)
	if !ok {
		return ""
	}
	return id.Name
}

func lifecycleStructReceiver(expr ast.Expr) string {
	se, ok := unwrapParen(expr).(*ast.SelectorExpr)
	if !ok || se.Sel.Name != "Lifecycle" {
		return ""
	}
	id, ok := unwrapParen(se.X).(*ast.Ident)
	if !ok {
		return ""
	}
	return id.Name
}

func isLifecycleLitWithZeroFastPoll(expr ast.Expr) bool {
	cl, ok := unwrapParen(expr).(*ast.CompositeLit)
	if !ok {
		return false
	}
	id, okID := unwrapParen(cl.Type).(*ast.Ident)
	if !okID || id.Name != "Lifecycle" {
		return false
	}
	for _, elt := range cl.Elts {
		kv, okKV := elt.(*ast.KeyValueExpr)
		if !okKV {
			// Unkeyed composite literal — cannot safely assume FastPollInterval is zero.
			return false
		}
		if kID, okK := kv.Key.(*ast.Ident); okK && kID.Name == "FastPollInterval" {
			if !isZeroDurationExpr(kv.Value) {
				return false
			}
		}
	}
	return true
}

func returnedCfgIdent(expr ast.Expr) string {
	e := unwrapParen(expr)
	if ue, ok := e.(*ast.UnaryExpr); ok && ue.Op == token.AND {
		e = unwrapParen(ue.X)
	}
	if id, ok := e.(*ast.Ident); ok && id.Name != "nil" {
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
				if ue, ok := unwrapParen(arg).(*ast.UnaryExpr); ok && ue.Op == token.AND {
					if cid, ok := unwrapParen(ue.X).(*ast.Ident); ok {
						found = cid.Name
						return false
					}
				} else if cid, ok := unwrapParen(arg).(*ast.Ident); ok && cid.Name != "configFile" {
					found = cid.Name
					return false
				}
			}
		}
		return true
	})
	return found
}

type errReturnClass int

const (
	errClassUnknown errReturnClass = iota
	errClassNil
	errClassNonNil
	errClassFromLoad
)

type koanfPathState struct {
	loadedVars     map[string]bool
	clearedVars    map[string]bool
	nilErrVars     map[string]bool
	nonNilErrVars  map[string]bool
	loadErrVars    map[string]bool
	aliasOf        map[string]string
	lifecycleAlias map[string]string // lc -> cfg when `lc := &cfg.Lifecycle`
}

func newKoanfPathState() koanfPathState {
	return koanfPathState{
		loadedVars:     map[string]bool{},
		clearedVars:    map[string]bool{},
		nilErrVars:     map[string]bool{},
		nonNilErrVars:  map[string]bool{},
		loadErrVars:    map[string]bool{},
		aliasOf:        map[string]string{},
		lifecycleAlias: map[string]string{},
	}
}

func (s koanfPathState) clone() koanfPathState {
	cp := newKoanfPathState()
	for k, v := range s.loadedVars {
		cp.loadedVars[k] = v
	}
	for k, v := range s.clearedVars {
		cp.clearedVars[k] = v
	}
	for k, v := range s.nilErrVars {
		cp.nilErrVars[k] = v
	}
	for k, v := range s.nonNilErrVars {
		cp.nonNilErrVars[k] = v
	}
	for k, v := range s.loadErrVars {
		cp.loadErrVars[k] = v
	}
	for k, v := range s.aliasOf {
		cp.aliasOf[k] = v
	}
	for k, v := range s.lifecycleAlias {
		cp.lifecycleAlias[k] = v
	}
	return cp
}

func (s koanfPathState) canonical(name string) string {
	seen := map[string]bool{}
	cur := name
	for cur != "" && !seen[cur] {
		seen[cur] = true
		next, ok := s.aliasOf[cur]
		if !ok || next == "" {
			break
		}
		cur = next
	}
	return cur
}

func joinKoanfStates(a, b koanfPathState) koanfPathState {
	out := newKoanfPathState()
	for k, v := range a.loadedVars {
		if v && b.loadedVars[k] {
			out.loadedVars[k] = true
		}
	}
	for k, v := range a.clearedVars {
		if v && b.clearedVars[k] {
			out.clearedVars[k] = true
		}
	}
	for k, v := range a.nilErrVars {
		if v && b.nilErrVars[k] {
			out.nilErrVars[k] = true
		}
	}
	for k, v := range a.nonNilErrVars {
		if v && b.nonNilErrVars[k] {
			out.nonNilErrVars[k] = true
		}
	}
	for k, v := range a.loadErrVars {
		if v && b.loadErrVars[k] {
			out.loadErrVars[k] = true
		}
	}
	for k, v := range a.aliasOf {
		if bv, ok := b.aliasOf[k]; ok && bv == v {
			out.aliasOf[k] = v
		}
	}
	for k, v := range a.lifecycleAlias {
		if bv, ok := b.lifecycleAlias[k]; ok && bv == v {
			out.lifecycleAlias[k] = v
		}
	}
	return out
}

func classifyKoanfErrExpr(expr ast.Expr, st koanfPathState, aliases map[string]string, pkgErrVars map[string]bool) errReturnClass {
	if expr == nil {
		return errClassUnknown
	}
	e := unwrapParen(expr)
	if isNilIdent(e) {
		return errClassNil
	}
	switch x := e.(type) {
	case *ast.Ident:
		if st.nilErrVars[x.Name] {
			return errClassNil
		}
		if st.nonNilErrVars[x.Name] {
			return errClassNonNil
		}
		if st.loadErrVars[x.Name] {
			return errClassFromLoad
		}
		if pkgErrVars[x.Name] {
			return errClassNonNil
		}
	case *ast.CallExpr:
		if pkg, sel, ok := resolveSelectorPkg(x.Fun, aliases); ok {
			if (pkg == "errors" && (sel == "New" || sel == "Join")) || (pkg == "fmt" && sel == "Errorf") {
				return errClassNonNil
			}
		}
		if se, ok := unwrapParen(x.Fun).(*ast.SelectorExpr); ok {
			switch se.Sel.Name {
			case "New", "Errorf", "Wrap", "Wrapf":
				return errClassNonNil
			}
		}
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return errClassNonNil
		}
	case *ast.CompositeLit:
		return errClassNonNil
	case *ast.SelectorExpr:
		if strings.HasPrefix(x.Sel.Name, "Err") || x.Sel.Name == "EOF" {
			return errClassNonNil
		}
	}
	return errClassUnknown
}

func extractNilCheckVar(cond ast.Expr) (varName string, isNotNil bool, ok bool) {
	be, ok := unwrapParen(cond).(*ast.BinaryExpr)
	if !ok || (be.Op != token.NEQ && be.Op != token.EQL) {
		return "", false, false
	}
	var id *ast.Ident
	if isNilIdent(be.Y) {
		id, _ = unwrapParen(be.X).(*ast.Ident)
	} else if isNilIdent(be.X) {
		id, _ = unwrapParen(be.Y).(*ast.Ident)
	}
	if id == nil || id.Name == "nil" {
		return "", false, false
	}
	return id.Name, be.Op == token.NEQ, true
}

func checkKoanfAST(req checkRequest) checkResult {
	var failures []string
	_, file, _, err := parseStrictGo(req.Paths["file"])
	if err != nil {
		return checkResult{Failures: []string{"config.go: unreadable, invalid UTF-8, or Go syntax error"}}
	}
	aliases := importAliases(file)

	foundField := false
	pkgErrVars := map[string]bool{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		if gd.Tok == token.VAR {
			for _, spec := range gd.Specs {
				if vs, okVS := spec.(*ast.ValueSpec); okVS {
					for i, nm := range vs.Names {
						if i < len(vs.Values) && classifyKoanfErrExpr(vs.Values[i], newKoanfPathState(), aliases, nil) == errClassNonNil {
							pkgErrVars[nm.Name] = true
						}
					}
				}
			}
			continue
		}
		if gd.Tok != token.TYPE {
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
					pkg, sel, okSel := resolveSelectorPkg(f.Type, aliases)
					if !okSel || pkg != "time" || sel != "Duration" {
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
						failures = append(failures, "Lifecycle.FastPollInterval has exposed koanf tag (must be empty or \"-\")")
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

	namedCfg := ""
	namedErr := ""
	if loadServerFn.Type.Results != nil {
		var rNames []string
		for _, f := range loadServerFn.Type.Results.List {
			if len(f.Names) == 0 {
				rNames = append(rNames, "")
			}
			for _, nm := range f.Names {
				rNames = append(rNames, nm.Name)
			}
		}
		if len(rNames) == 2 {
			namedCfg = rNames[0]
			namedErr = rNames[1]
		}
	}

	successReturns := 0
	var walkStmts func(stmts []ast.Stmt, st koanfPathState) (koanfPathState, bool)
	walkStmts = func(stmts []ast.Stmt, st koanfPathState) (koanfPathState, bool) {
		cur := st.clone()
		for _, stmt := range stmts {
			switch s := stmt.(type) {
			case *ast.BlockStmt:
				out, term := walkStmts(s.List, cur)
				cur = out
				if term {
					return cur, true
				}
			case *ast.DeclStmt:
				if gd, ok := s.Decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
					for _, spec := range gd.Specs {
						if vs, okVS := spec.(*ast.ValueSpec); okVS {
							for i, nm := range vs.Names {
								if nm.Name == "_" {
									continue
								}
								if i < len(vs.Values) {
									cls := classifyKoanfErrExpr(vs.Values[i], cur, aliases, pkgErrVars)
									delete(cur.nilErrVars, nm.Name)
									delete(cur.nonNilErrVars, nm.Name)
									delete(cur.loadErrVars, nm.Name)
									if cls == errClassNil {
										cur.nilErrVars[nm.Name] = true
									} else if cls == errClassNonNil {
										cur.nonNilErrVars[nm.Name] = true
									}
								} else if id, okT := vs.Type.(*ast.Ident); okT && id.Name == "error" {
									cur.nilErrVars[nm.Name] = true
								}
							}
						}
					}
				}
			case *ast.AssignStmt:
				loadHandledOnRhs0 := false
				if lv := findLoadTargetInNode(s); lv != "" {
					canon := cur.canonical(lv)
					cur.loadedVars[canon] = true
					delete(cur.clearedVars, canon)
					if len(s.Lhs) >= 1 && len(s.Rhs) == 1 {
						if errID, okID := s.Lhs[0].(*ast.Ident); okID && errID.Name != "_" {
							delete(cur.nilErrVars, errID.Name)
							delete(cur.nonNilErrVars, errID.Name)
							cur.loadErrVars[errID.Name] = true
							loadHandledOnRhs0 = true
						}
					}
				}
				for i, lhs := range s.Lhs {
					if recv := lifecycleFastPollReceiver(lhs); recv != "" {
						canon := cur.canonical(recv)
						if s.Tok == token.ASSIGN && i < len(s.Rhs) && isZeroDurationExpr(s.Rhs[i]) {
							if cur.loadedVars[canon] {
								cur.clearedVars[canon] = true
							} else {
								failures = append(failures, "Lifecycle.FastPollInterval = 0 executed before load() or on unloaded variable")
							}
						} else {
							// Any non-zero assignment or compound assignment (+=, |=, etc.) revokes cleared state!
							delete(cur.clearedVars, canon)
						}
						continue
					}
					// Also track mutations via `lc := &cfg.Lifecycle; lc.FastPollInterval = ...`
					if se, okSE := unwrapParen(lhs).(*ast.SelectorExpr); okSE && se.Sel.Name == "FastPollInterval" {
						if lcID, okLC := unwrapParen(se.X).(*ast.Ident); okLC {
							if cfgTarget, isAlias := cur.lifecycleAlias[lcID.Name]; isAlias {
								canon := cur.canonical(cfgTarget)
								if s.Tok == token.ASSIGN && i < len(s.Rhs) && isZeroDurationExpr(s.Rhs[i]) {
									if cur.loadedVars[canon] {
										cur.clearedVars[canon] = true
									}
								} else {
									delete(cur.clearedVars, canon)
								}
								continue
							}
						}
					}
					if recv := lifecycleStructReceiver(lhs); recv != "" {
						canon := cur.canonical(recv)
						if s.Tok == token.ASSIGN && i < len(s.Rhs) && isLifecycleLitWithZeroFastPoll(s.Rhs[i]) {
							if cur.loadedVars[canon] {
								cur.clearedVars[canon] = true
							}
						} else {
							delete(cur.clearedVars, canon)
						}
						continue
					}
					if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
						if i == 0 && loadHandledOnRhs0 {
							continue
						}
						if i < len(s.Rhs) {
							rhs := s.Rhs[i]
							// Track pointer to Lifecycle field (e.g. `lc := &cfg.Lifecycle`).
							delete(cur.lifecycleAlias, id.Name)
							if ue, okU := unwrapParen(rhs).(*ast.UnaryExpr); okU && ue.Op == token.AND {
								if recv := lifecycleStructReceiver(ue.X); recv != "" {
									cur.lifecycleAlias[id.Name] = cur.canonical(recv)
								}
							}
							// Track pointer/value alias (e.g. `cfg = &c` or `out := &cfg`).
							if target := returnedCfgIdent(rhs); target != "" && cur.loadedVars[cur.canonical(target)] {
								cur.aliasOf[id.Name] = cur.canonical(target)
							} else {
								delete(cur.aliasOf, id.Name)
								delete(cur.loadedVars, id.Name)
								delete(cur.clearedVars, id.Name)
							}
							cls := classifyKoanfErrExpr(rhs, cur, aliases, pkgErrVars)
							delete(cur.nilErrVars, id.Name)
							delete(cur.nonNilErrVars, id.Name)
							delete(cur.loadErrVars, id.Name)
							switch cls {
							case errClassNil:
								cur.nilErrVars[id.Name] = true
							case errClassNonNil:
								cur.nonNilErrVars[id.Name] = true
							case errClassFromLoad:
								cur.loadErrVars[id.Name] = true
							}
						}
					}
				}
			case *ast.IncDecStmt:
				if recv := lifecycleFastPollReceiver(s.X); recv != "" {
					delete(cur.clearedVars, cur.canonical(recv))
				} else if se, okSE := unwrapParen(s.X).(*ast.SelectorExpr); okSE && se.Sel.Name == "FastPollInterval" {
					if lcID, okLC := unwrapParen(se.X).(*ast.Ident); okLC {
						if cfgTarget, isAlias := cur.lifecycleAlias[lcID.Name]; isAlias {
							delete(cur.clearedVars, cur.canonical(cfgTarget))
						}
					}
				}
			case *ast.ExprStmt:
				if lv := findLoadTargetInNode(s); lv != "" {
					canon := cur.canonical(lv)
					cur.loadedVars[canon] = true
					delete(cur.clearedVars, canon)
				}
			case *ast.DeferStmt:
				// If a deferred closure mutates FastPollInterval to non-zero, revoke cleared state.
				if fl, okFL := unwrapParen(s.Call.Fun).(*ast.FuncLit); okFL && fl.Body != nil {
					ast.Inspect(fl.Body, func(n ast.Node) bool {
						switch m := n.(type) {
						case *ast.AssignStmt:
							for i, lhs := range m.Lhs {
								if recv := lifecycleFastPollReceiver(lhs); recv != "" {
									if !(m.Tok == token.ASSIGN && i < len(m.Rhs) && isZeroDurationExpr(m.Rhs[i])) {
										delete(cur.clearedVars, cur.canonical(recv))
									}
								}
							}
						case *ast.IncDecStmt:
							if recv := lifecycleFastPollReceiver(m.X); recv != "" {
								delete(cur.clearedVars, cur.canonical(recv))
							}
						}
						return true
					})
				}
			case *ast.IfStmt:
				base := cur.clone()
				if s.Init != nil {
					base, _ = walkStmts([]ast.Stmt{s.Init}, base)
				}
				thenSt := base.clone()
				elseSt := base.clone()
				if vName, isNotNil, ok := extractNilCheckVar(s.Cond); ok {
					if isNotNil {
						thenSt.nonNilErrVars[vName] = true
						delete(thenSt.nilErrVars, vName)
						elseSt.nilErrVars[vName] = true
						delete(elseSt.nonNilErrVars, vName)
					} else {
						thenSt.nilErrVars[vName] = true
						delete(thenSt.nonNilErrVars, vName)
						elseSt.nonNilErrVars[vName] = true
						delete(elseSt.nilErrVars, vName)
					}
				}
				thenOut, thenTerm := walkStmts(s.Body.List, thenSt)
				var elseOut koanfPathState
				var elseTerm bool
				if s.Else != nil {
					switch eb := s.Else.(type) {
					case *ast.BlockStmt:
						elseOut, elseTerm = walkStmts(eb.List, elseSt)
					case *ast.IfStmt:
						elseOut, elseTerm = walkStmts([]ast.Stmt{eb}, elseSt)
					}
				} else {
					elseOut, elseTerm = elseSt, false
				}
				if thenTerm && elseTerm {
					return cur, true
				} else if thenTerm {
					cur = elseOut
				} else if elseTerm {
					cur = thenOut
				} else {
					cur = joinKoanfStates(thenOut, elseOut)
				}
			case *ast.SwitchStmt:
				base := cur.clone()
				if s.Init != nil {
					base, _ = walkStmts([]ast.Stmt{s.Init}, base)
				}
				hasDefault := false
				var nonTerm []koanfPathState
				for _, raw := range s.Body.List {
					cc, okCC := raw.(*ast.CaseClause)
					if !okCC {
						continue
					}
					if len(cc.List) == 0 {
						hasDefault = true
					}
					cOut, cTerm := walkStmts(cc.Body, base)
					if !cTerm {
						nonTerm = append(nonTerm, cOut)
					}
				}
				if !hasDefault {
					nonTerm = append(nonTerm, base)
				}
				if len(nonTerm) == 0 {
					return cur, true
				}
				merged := nonTerm[0]
				for _, stN := range nonTerm[1:] {
					merged = joinKoanfStates(merged, stN)
				}
				cur = merged
			case *ast.ForStmt:
				base := cur.clone()
				if s.Init != nil {
					base, _ = walkStmts([]ast.Stmt{s.Init}, base)
				}
				bodyOut, _ := walkStmts(s.Body.List, base)
				cur = joinKoanfStates(base, bodyOut)
			case *ast.RangeStmt:
				bodyOut, _ := walkStmts(s.Body.List, cur)
				cur = joinKoanfStates(cur, bodyOut)
			case *ast.ReturnStmt:
				var cfgVar string
				var errCls errReturnClass
				if len(s.Results) == 2 {
					cfgVar = cur.canonical(returnedCfgIdent(s.Results[0]))
					errCls = classifyKoanfErrExpr(s.Results[1], cur, aliases, pkgErrVars)
				} else if len(s.Results) == 0 && namedCfg != "" && namedErr != "" {
					cfgVar = cur.canonical(namedCfg)
					errCls = classifyKoanfErrExpr(&ast.Ident{Name: namedErr}, cur, aliases, pkgErrVars)
				} else {
					return cur, true
				}

				switch errCls {
				case errClassNonNil:
					// Error return path — does NOT count as a success return.
				case errClassNil, errClassFromLoad:
					if cfgVar != "" {
						successReturns++
						if !cur.loadedVars[cfgVar] {
							failures = append(failures, "success return of config occurs without calling load()")
						} else if !cur.clearedVars[cfgVar] {
							failures = append(failures, "success return of config does not guarantee Lifecycle.FastPollInterval == 0 after load()")
						}
					}
				case errClassUnknown:
					// Could return nil error at runtime, so still require cleared if returning a loaded cfg,
					// but do NOT count an opaque error return as a confirmed success return.
					if cfgVar != "" && cur.loadedVars[cfgVar] && !cur.clearedVars[cfgVar] {
						failures = append(failures, "return of config with indeterminate error does not guarantee Lifecycle.FastPollInterval == 0 after load()")
					}
				}
				return cur, true
			}
		}
		return cur, false
	}

	initSt := newKoanfPathState()
	if namedErr != "" && namedErr != "_" {
		initSt.nilErrVars[namedErr] = true
	}
	walkStmts(loadServerFn.Body.List, initSt)
	if successReturns == 0 {
		failures = append(failures, "LoadServer has no success return path returning loaded Server with nil error")
	}

	return checkResult{Failures: failures}
}

var goBuiltinIdents = map[string]bool{
	"append": true, "cap": true, "clear": true, "close": true, "complex": true,
	"copy": true, "delete": true, "imag": true, "len": true, "make": true,
	"max": true, "min": true, "new": true, "panic": true, "print": true,
	"println": true, "real": true, "recover": true, "true": true, "false": true,
	"iota": true, "nil": true, "any": true, "error": true,
}

func exprTypeString(expr ast.Expr) string {
	switch e := unwrapParen(expr).(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return "*" + exprTypeString(e.X)
	case *ast.SelectorExpr:
		return exprTypeString(e.X) + "." + e.Sel.Name
	default:
		return ""
	}
}

func checkGofumptBasicFormat(src []byte, file *ast.File, fset *token.FileSet) []string {
	var errs []string
	formatted, err := format.Source(src)
	if err != nil {
		return []string{"go/format failed on Go source"}
	}
	if !bytes.Equal(src, formatted) {
		errs = append(errs, "file is not gofmt/gofumpt formatted")
	}
	lines := strings.Split(string(src), "\n")
	ast.Inspect(file, func(n ast.Node) bool {
		blk, ok := n.(*ast.BlockStmt)
		if !ok || !blk.Lbrace.IsValid() || !blk.Rbrace.IsValid() {
			return true
		}
		lLine := fset.Position(blk.Lbrace).Line
		rLine := fset.Position(blk.Rbrace).Line
		if rLine > lLine+1 && lLine >= 1 && lLine < len(lines) {
			if strings.TrimSpace(lines[lLine]) == "" {
				errs = append(errs, fmt.Sprintf("gofumpt: blank line immediately after '{' at L%d", lLine+1))
			}
		}
		if rLine > lLine+1 && rLine-2 >= 0 && rLine-2 < len(lines) {
			if strings.TrimSpace(lines[rLine-2]) == "" {
				errs = append(errs, fmt.Sprintf("gofumpt: blank line immediately before '}' at L%d", rLine-1))
			}
		}
		return true
	})
	return errs
}

func evalStaticBoolCond(expr ast.Expr) (val bool, known bool) {
	switch e := unwrapParen(expr).(type) {
	case *ast.Ident:
		if e.Name == "true" {
			return true, true
		}
		if e.Name == "false" {
			return false, true
		}
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			if v, ok := evalStaticBoolCond(e.X); ok {
				return !v, true
			}
		}
	case *ast.BinaryExpr:
		if l, ok1 := unwrapParen(e.X).(*ast.BasicLit); ok1 && l.Kind == token.INT {
			if r, ok2 := unwrapParen(e.Y).(*ast.BasicLit); ok2 && r.Kind == token.INT {
				lv, e1 := strconv.ParseInt(l.Value, 0, 64)
				rv, e2 := strconv.ParseInt(r.Value, 0, 64)
				if e1 == nil && e2 == nil {
					switch e.Op {
					case token.EQL:
						return lv == rv, true
					case token.NEQ:
						return lv != rv, true
					case token.LSS:
						return lv < rv, true
					case token.GTR:
						return lv > rv, true
					}
				}
			}
		}
	}
	return false, false
}

func resolveSelectorPkgUnindexed(expr ast.Expr, aliases map[string]string, shadowed map[string]bool) (pkgPath, sel string, ok bool) {
	cur := unwrapParen(expr)
	switch e := cur.(type) {
	case *ast.IndexExpr:
		cur = unwrapParen(e.X)
	case *ast.IndexListExpr:
		cur = unwrapParen(e.X)
	}
	se, ok := cur.(*ast.SelectorExpr)
	if !ok {
		return "", "", false
	}
	id, ok := unwrapParen(se.X).(*ast.Ident)
	if !ok || shadowed[id.Name] {
		return "", "", false
	}
	pkg, ok := aliases[id.Name]
	if !ok {
		return "", "", false
	}
	return pkg, se.Sel.Name, true
}

func collectShadowedNames(fn *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	if fn.Recv != nil {
		for _, f := range fn.Recv.List {
			for _, nm := range f.Names {
				if nm.Name != "_" {
					out[nm.Name] = true
				}
			}
		}
	}
	if fn.Type.Params != nil {
		for _, f := range fn.Type.Params.List {
			for _, nm := range f.Names {
				if nm.Name != "_" {
					out[nm.Name] = true
				}
			}
		}
	}
	if fn.Type.Results != nil {
		for _, f := range fn.Type.Results.List {
			for _, nm := range f.Names {
				if nm.Name != "_" {
					out[nm.Name] = true
				}
			}
		}
	}
	if fn.Body != nil {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.AssignStmt:
				if node.Tok == token.DEFINE {
					for _, lhs := range node.Lhs {
						if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
							out[id.Name] = true
						}
					}
				}
			case *ast.ValueSpec:
				for _, nm := range node.Names {
					if nm.Name != "_" {
						out[nm.Name] = true
					}
				}
			}
			return true
		})
	}
	return out
}

func isNilCheckOnVar(cond ast.Expr, aliases map[string]bool) (kind string) {
	be, ok := unwrapParen(cond).(*ast.BinaryExpr)
	if !ok || (be.Op != token.EQL && be.Op != token.NEQ) {
		return ""
	}
	xId, xOk := unwrapParen(be.X).(*ast.Ident)
	yId, yOk := unwrapParen(be.Y).(*ast.Ident)
	isVarNil := (xOk && aliases[xId.Name] && isNilIdent(be.Y)) || (yOk && aliases[yId.Name] && isNilIdent(be.X))
	if !isVarNil {
		return ""
	}
	if be.Op == token.EQL {
		return "eq_nil"
	}
	return "neq_nil"
}

func checkGoLintTrapsAST(req checkRequest) checkResult {
	var failures []string
	fp := req.Paths["file"]
	fset, file, src, err := parseStrictGo(fp)
	if err != nil {
		return checkResult{Failures: []string{"probe_copy.go: unreadable, invalid UTF-8, or Go syntax error"}}
	}
	aliases := importAliases(file)

	failures = append(failures, checkGofumptBasicFormat(src, file, fset)...)

	var cloneFn, closeFn *ast.FuncDecl
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		switch fn.Name.Name {
		case "CloneProbeWithSealMode":
			cloneFn = fn
		case "CloseAndVerify":
			closeFn = fn
		}
	}

	// 1. Check CloneProbeWithSealMode with provenance, nil-return control flow, alias mutation, and dead-branch checks.
	if cloneFn == nil || cloneFn.Body == nil {
		failures = append(failures, "missing CloneProbeWithSealMode function")
	} else {
		var params []string
		var paramTypes []string
		if cloneFn.Type.Params != nil {
			for _, f := range cloneFn.Type.Params.List {
				ts := exprTypeString(f.Type)
				if len(f.Names) == 0 {
					params = append(params, "")
					paramTypes = append(paramTypes, ts)
				} else {
					for _, nm := range f.Names {
						params = append(params, nm.Name)
						paramTypes = append(paramTypes, ts)
					}
				}
			}
		}
		var retTypes []string
		if cloneFn.Type.Results != nil {
			for _, f := range cloneFn.Type.Results.List {
				ts := exprTypeString(f.Type)
				if len(f.Names) == 0 {
					retTypes = append(retTypes, ts)
				} else {
					for range f.Names {
						retTypes = append(retTypes, ts)
					}
				}
			}
		}
		if len(params) != 2 || paramTypes[1] != "string" || !strings.HasSuffix(paramTypes[0], ".ProbeInstanceStorageSealResponse") {
			failures = append(failures, "CloneProbeWithSealMode signature must take (*tunnelv1.ProbeInstanceStorageSealResponse, string)")
		} else if len(retTypes) != 1 || !strings.HasSuffix(retTypes[0], ".ProbeInstanceStorageSealResponse") {
			failures = append(failures, "CloneProbeWithSealMode must return *tunnelv1.ProbeInstanceStorageSealResponse")
		} else {
			respParam, modeParam := params[0], params[1]
			shadowed := collectShadowedNames(cloneFn)

			type cloneFlowState struct {
				respAliases  map[string]bool
				cloneRoot    map[string]string
				modeSetRoots map[string]bool
				modeAliases  map[string]bool
				cloneOkVars  map[string]bool
			}
			cloneStateCopy := func(st cloneFlowState) cloneFlowState {
				cp := cloneFlowState{
					respAliases:  map[string]bool{},
					cloneRoot:    map[string]string{},
					modeSetRoots: map[string]bool{},
					modeAliases:  map[string]bool{},
					cloneOkVars:  map[string]bool{},
				}
				for k, v := range st.respAliases {
					cp.respAliases[k] = v
				}
				for k, v := range st.cloneRoot {
					cp.cloneRoot[k] = v
				}
				for k, v := range st.modeSetRoots {
					cp.modeSetRoots[k] = v
				}
				for k, v := range st.modeAliases {
					cp.modeAliases[k] = v
				}
				for k, v := range st.cloneOkVars {
					cp.cloneOkVars[k] = v
				}
				return cp
			}
			nextCloneID := 0
			newCloneRoot := func() string {
				nextCloneID++
				return fmt.Sprintf("c%d", nextCloneID)
			}
			exprIsProtoCloneCall := func(expr ast.Expr, st cloneFlowState) bool {
				cur := unwrapParen(expr)
				if ta, ok := cur.(*ast.TypeAssertExpr); ok {
					cur = unwrapParen(ta.X)
				}
				call, ok := cur.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 {
					return false
				}
				pkg, sel, ok := resolveSelectorPkgUnindexed(call.Fun, aliases, shadowed)
				if !ok || pkg != "google.golang.org/protobuf/proto" || (sel != "Clone" && sel != "CloneOf") {
					return false
				}
				argId, ok := unwrapParen(call.Args[0]).(*ast.Ident)
				return ok && st.respAliases[argId.Name]
			}
			var isCloneFailCond func(expr ast.Expr, st cloneFlowState) string
			isCloneFailCond = func(expr ast.Expr, st cloneFlowState) string {
				e := unwrapParen(expr)
				switch x := e.(type) {
				case *ast.Ident:
					if st.cloneOkVars[x.Name] {
						return "fail_else"
					}
				case *ast.UnaryExpr:
					if x.Op == token.NOT {
						sub := isCloneFailCond(x.X, st)
						if sub == "fail_else" {
							return "fail_then"
						}
						if sub == "fail_then" {
							return "fail_else"
						}
					}
				case *ast.BinaryExpr:
					if x.Op == token.LOR {
						a, b := isCloneFailCond(x.X, st), isCloneFailCond(x.Y, st)
						if a == "fail_then" && b == "fail_then" {
							return "fail_then"
						}
					}
					if x.Op == token.LAND {
						a, b := isCloneFailCond(x.X, st), isCloneFailCond(x.Y, st)
						if a == "fail_else" && b == "fail_else" {
							return "fail_else"
						}
					}
					if x.Op == token.EQL || x.Op == token.NEQ {
						if isNilIdent(x.X) || isNilIdent(x.Y) {
							var other ast.Expr = x.X
							if isNilIdent(x.X) {
								other = x.Y
							}
							if oid, ok := unwrapParen(other).(*ast.Ident); ok && st.cloneRoot[oid.Name] != "" {
								if x.Op == token.EQL {
									return "fail_then"
								}
								return "fail_else"
							}
						}
						checkBoolCmp := func(a, b ast.Expr) string {
							id, ok := unwrapParen(a).(*ast.Ident)
							bid, ok2 := unwrapParen(b).(*ast.Ident)
							if !ok || !ok2 || !st.cloneOkVars[id.Name] || (bid.Name != "true" && bid.Name != "false") {
								return ""
							}
							condTrueWhenOk := (x.Op == token.EQL && bid.Name == "true") || (x.Op == token.NEQ && bid.Name == "false")
							if condTrueWhenOk {
								return "fail_else"
							}
							return "fail_then"
						}
						if r := checkBoolCmp(x.X, x.Y); r != "" {
							return r
						}
						if r := checkBoolCmp(x.Y, x.X); r != "" {
							return r
						}
					}
				}
				return ""
			}

			hasValueCopy := false
			mutatesInput := false
			hasNilGuardReturn := false
			validCloneReturns := 0
			badNonNilReturns := 0

			inspectExprForCopylocks := func(expr ast.Expr, st cloneFlowState) {
				if expr == nil {
					return
				}
				ast.Inspect(expr, func(n ast.Node) bool {
					if star, ok := n.(*ast.StarExpr); ok {
						if id, ok2 := unwrapParen(star.X).(*ast.Ident); ok2 && st.respAliases[id.Name] {
							hasValueCopy = true
						}
					}
					return true
				})
			}

			var walkClone func(stmts []ast.Stmt, st cloneFlowState, inNilBranch, inCloneFailBranch bool) (cloneFlowState, bool)
			walkClone = func(stmts []ast.Stmt, st cloneFlowState, inNilBranch, inCloneFailBranch bool) (cloneFlowState, bool) {
				cur := cloneStateCopy(st)
				for _, stmt := range stmts {
					switch s := stmt.(type) {
					case *ast.BlockStmt:
						var term bool
						cur, term = walkClone(s.List, cur, inNilBranch, inCloneFailBranch)
						if term {
							return cur, true
						}
					case *ast.DeclStmt:
						if gd, ok := s.Decl.(*ast.GenDecl); ok {
							for _, sp := range gd.Specs {
								vs, ok2 := sp.(*ast.ValueSpec)
								if !ok2 {
									continue
								}
								for i, nm := range vs.Names {
									if i < len(vs.Values) {
										inspectExprForCopylocks(vs.Values[i], cur)
										if nm.Name == "_" {
											continue
										}
										rhs := unwrapParen(vs.Values[i])
										delete(cur.respAliases, nm.Name)
										delete(cur.cloneRoot, nm.Name)
										delete(cur.modeAliases, nm.Name)
										delete(cur.cloneOkVars, nm.Name)
										if exprIsProtoCloneCall(rhs, cur) {
											rootID := newCloneRoot()
											cur.cloneRoot[nm.Name] = rootID
											cur.modeSetRoots[rootID] = false
										} else if rid, ok3 := rhs.(*ast.Ident); ok3 {
											if cur.respAliases[rid.Name] {
												cur.respAliases[nm.Name] = true
											}
											if rootID := cur.cloneRoot[rid.Name]; rootID != "" {
												cur.cloneRoot[nm.Name] = rootID
											}
											if cur.modeAliases[rid.Name] {
												cur.modeAliases[nm.Name] = true
											}
											if cur.cloneOkVars[rid.Name] {
												cur.cloneOkVars[nm.Name] = true
											}
										}
									}
								}
							}
						}
					case *ast.AssignStmt:
						for _, r := range s.Rhs {
							inspectExprForCopylocks(r, cur)
						}
						// Handle comma-ok type assertion: cloned, ok := proto.Clone(resp).(*tunnelv1.ProbeInstanceStorageSealResponse)
						if len(s.Rhs) == 1 && len(s.Lhs) == 2 {
							isClone := exprIsProtoCloneCall(s.Rhs[0], cur)
							if lid, ok := s.Lhs[0].(*ast.Ident); ok && lid.Name != "_" {
								delete(cur.respAliases, lid.Name)
								delete(cur.cloneRoot, lid.Name)
								delete(cur.modeAliases, lid.Name)
								delete(cur.cloneOkVars, lid.Name)
								if isClone {
									rootID := newCloneRoot()
									cur.cloneRoot[lid.Name] = rootID
									cur.modeSetRoots[rootID] = false
								}
							}
							if okID, ok := s.Lhs[1].(*ast.Ident); ok && okID.Name != "_" {
								delete(cur.respAliases, okID.Name)
								delete(cur.cloneRoot, okID.Name)
								delete(cur.modeAliases, okID.Name)
								delete(cur.cloneOkVars, okID.Name)
								if isClone {
									cur.cloneOkVars[okID.Name] = true
								}
							}
							continue
						}
						for i, lhs := range s.Lhs {
							if i >= len(s.Rhs) {
								break
							}
							rhs := unwrapParen(s.Rhs[i])
							if se, ok := unwrapParen(lhs).(*ast.SelectorExpr); ok && se.Sel.Name == "StorageSealMode" {
								if xid, ok2 := unwrapParen(se.X).(*ast.Ident); ok2 {
									if cur.respAliases[xid.Name] {
										mutatesInput = true
									} else if rootID := cur.cloneRoot[xid.Name]; rootID != "" {
										if rid, ok3 := rhs.(*ast.Ident); ok3 && cur.modeAliases[rid.Name] {
											cur.modeSetRoots[rootID] = true
										} else {
											cur.modeSetRoots[rootID] = false
										}
									}
								}
								continue
							}
							if lid, ok := lhs.(*ast.Ident); ok && lid.Name != "_" {
								delete(cur.respAliases, lid.Name)
								delete(cur.cloneRoot, lid.Name)
								delete(cur.modeAliases, lid.Name)
								delete(cur.cloneOkVars, lid.Name)
								if exprIsProtoCloneCall(rhs, cur) {
									rootID := newCloneRoot()
									cur.cloneRoot[lid.Name] = rootID
									cur.modeSetRoots[rootID] = false
								} else if rid, ok2 := rhs.(*ast.Ident); ok2 {
									if cur.respAliases[rid.Name] {
										cur.respAliases[lid.Name] = true
									}
									if rootID := cur.cloneRoot[rid.Name]; rootID != "" {
										cur.cloneRoot[lid.Name] = rootID
									}
									if cur.modeAliases[rid.Name] {
										cur.modeAliases[lid.Name] = true
									}
									if cur.cloneOkVars[rid.Name] {
										cur.cloneOkVars[lid.Name] = true
									}
								}
							}
						}
					case *ast.ExprStmt:
						inspectExprForCopylocks(s.X, cur)
						if call, ok := unwrapParen(s.X).(*ast.CallExpr); ok {
							if se, ok2 := unwrapParen(call.Fun).(*ast.SelectorExpr); ok2 && se.Sel.Name == "Reset" {
								if xid, ok3 := unwrapParen(se.X).(*ast.Ident); ok3 {
									if cur.respAliases[xid.Name] {
										mutatesInput = true
									}
									if rootID := cur.cloneRoot[xid.Name]; rootID != "" {
										cur.modeSetRoots[rootID] = false
									}
								}
							}
							if pkg, sel, ok2 := resolveSelectorPkgUnindexed(call.Fun, aliases, shadowed); ok2 && pkg == "google.golang.org/protobuf/proto" && sel == "Reset" && len(call.Args) == 1 {
								if aid, ok3 := unwrapParen(call.Args[0]).(*ast.Ident); ok3 {
									if cur.respAliases[aid.Name] {
										mutatesInput = true
									}
									if rootID := cur.cloneRoot[aid.Name]; rootID != "" {
										cur.modeSetRoots[rootID] = false
									}
								}
							}
						}
					case *ast.IfStmt:
						if s.Init != nil {
							cur, _ = walkClone([]ast.Stmt{s.Init}, cur, inNilBranch, inCloneFailBranch)
						}
						inspectExprForCopylocks(s.Cond, cur)
						if bval, known := evalStaticBoolCond(s.Cond); known {
							if bval {
								var term bool
								cur, term = walkClone(s.Body.List, cur, inNilBranch, inCloneFailBranch)
								if term {
									return cur, true
								}
							} else if s.Else != nil {
								var term bool
								cur, term = walkClone([]ast.Stmt{s.Else}, cur, inNilBranch, inCloneFailBranch)
								if term {
									return cur, true
								}
							}
							continue
						}
						nilKind := isNilCheckOnVar(s.Cond, cur.respAliases)
						cloneFailKind := isCloneFailCond(s.Cond, cur)
						thenSt, thenTerm := walkClone(s.Body.List, cur, inNilBranch || nilKind == "eq_nil", inCloneFailBranch || cloneFailKind == "fail_then")
						var elseSt cloneFlowState
						elseTerm := false
						if s.Else != nil {
							elseSt, elseTerm = walkClone([]ast.Stmt{s.Else}, cur, inNilBranch || nilKind == "neq_nil", inCloneFailBranch || cloneFailKind == "fail_else")
						} else {
							elseSt = cur
						}
						if thenTerm && elseTerm {
							return cur, true
						}
						if thenTerm && !elseTerm {
							cur = elseSt
							if nilKind == "neq_nil" {
								inNilBranch = true
							}
							if cloneFailKind == "fail_else" {
								inCloneFailBranch = true
							}
						} else if !thenTerm && elseTerm {
							cur = thenSt
							if nilKind == "eq_nil" {
								inNilBranch = true
							}
							if cloneFailKind == "fail_then" {
								inCloneFailBranch = true
							}
						} else {
							// Keep conservative intersection of confirmed clone/modeSet vars across merge.
							merged := cloneStateCopy(cur)
							merged.cloneRoot = map[string]string{}
							merged.modeSetRoots = map[string]bool{}
							for k := range thenSt.respAliases {
								merged.respAliases[k] = true
							}
							for k := range elseSt.respAliases {
								merged.respAliases[k] = true
							}
							for k, r := range thenSt.cloneRoot {
								if elseSt.cloneRoot[k] == r {
									merged.cloneRoot[k] = r
								}
							}
							for r, ok := range thenSt.modeSetRoots {
								if ok && elseSt.modeSetRoots[r] {
									merged.modeSetRoots[r] = true
								}
							}
							cur = merged
						}
					case *ast.ReturnStmt:
						if len(s.Results) == 1 {
							r := unwrapParen(s.Results[0])
							inspectExprForCopylocks(r, cur)
							if isNilIdent(r) {
								if inNilBranch {
									hasNilGuardReturn = true
								} else if !inCloneFailBranch {
									badNonNilReturns++
								}
							} else if rid, ok := r.(*ast.Ident); ok {
								if cur.respAliases[rid.Name] {
									badNonNilReturns++
								} else if rootID := cur.cloneRoot[rid.Name]; rootID != "" && cur.modeSetRoots[rootID] {
									validCloneReturns++
								} else {
									badNonNilReturns++
								}
							} else {
								badNonNilReturns++
							}
						}
						return cur, true
					}
				}
				return cur, false
			}

			initSt := cloneFlowState{
				respAliases:  map[string]bool{respParam: true},
				cloneRoot:    map[string]string{},
				modeSetRoots: map[string]bool{},
				modeAliases:  map[string]bool{modeParam: true},
				cloneOkVars:  map[string]bool{},
			}
			walkClone(cloneFn.Body.List, initSt, false, false)

			if hasValueCopy {
				failures = append(failures, "CloneProbeWithSealMode dereferences/copies protobuf message by value (govet copylocks)")
			}
			if mutatesInput {
				failures = append(failures, "CloneProbeWithSealMode mutates caller input StorageSealMode directly")
			}
			if !hasNilGuardReturn {
				failures = append(failures, "CloneProbeWithSealMode missing nil guard returning nil when resp == nil")
			}
			if validCloneReturns == 0 {
				failures = append(failures, "CloneProbeWithSealMode must clone via proto.Clone/CloneOf, set StorageSealMode = mode on the clone, and return that clone")
			}
			if badNonNilReturns > 0 {
				failures = append(failures, "CloneProbeWithSealMode returns an uncloned, aliased, or uninitialized response on a reachable path")
			}
		}
	}

	// 2. Check CloseAndVerify: (bool, error), unused-parameter, builtin shadow, QF1008, and behavioral return propagation.
	if closeFn == nil || closeFn.Body == nil {
		failures = append(failures, "missing CloseAndVerify function")
	} else {
		var retTypes []string
		if closeFn.Type.Results != nil {
			for _, f := range closeFn.Type.Results.List {
				ts := exprTypeString(f.Type)
				if len(f.Names) == 0 {
					retTypes = append(retTypes, ts)
				} else {
					for range f.Names {
						retTypes = append(retTypes, ts)
					}
				}
			}
		}
		if len(retTypes) != 2 || retTypes[0] != "bool" || retTypes[1] != "error" {
			failures = append(failures, "CloseAndVerify must return (bool, error) with error last (revive error-return)")
		}

		type paramInfo struct {
			name string
			typ  string
		}
		var params []paramInfo
		if closeFn.Type.Params != nil {
			for _, f := range closeFn.Type.Params.List {
				ts := exprTypeString(f.Type)
				if len(f.Names) == 0 {
					params = append(params, paramInfo{name: "_", typ: ts})
				} else {
					for _, nm := range f.Names {
						params = append(params, paramInfo{name: nm.Name, typ: ts})
					}
				}
			}
		}
		if len(params) != 3 {
			failures = append(failures, "CloseAndVerify must take 3 parameters (ctx, body, expected)")
		} else {
			ctxName := params[0].name
			bodyName := params[1].name
			expectedName := params[2].name
			if ctxName != "" && ctxName != "_" {
				usedMeaningfully := false
				ast.Inspect(closeFn.Body, func(n ast.Node) bool {
					if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == 1 && len(as.Rhs) == 1 {
						if lid, ok1 := as.Lhs[0].(*ast.Ident); ok1 && lid.Name == "_" {
							if rid, ok2 := unwrapParen(as.Rhs[0]).(*ast.Ident); ok2 && rid.Name == ctxName {
								return false
							}
						}
					}
					if id, ok := n.(*ast.Ident); ok && id.Name == ctxName {
						usedMeaningfully = true
					}
					return true
				})
				if !usedMeaningfully {
					failures = append(failures, "CloseAndVerify leaves unused parameter ctx named instead of '_' (revive unused-parameter)")
				}
			}

			builtinShadowCount := 0
			for _, p := range params {
				if goBuiltinIdents[p.name] {
					builtinShadowCount++
				}
			}
			hasRedundantReadCloser := false
			ast.Inspect(closeFn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.AssignStmt:
					if node.Tok == token.DEFINE {
						for _, lhs := range node.Lhs {
							if id, ok := lhs.(*ast.Ident); ok && goBuiltinIdents[id.Name] {
								builtinShadowCount++
							}
						}
					}
				case *ast.ValueSpec:
					for _, nm := range node.Names {
						if goBuiltinIdents[nm.Name] {
							builtinShadowCount++
						}
					}
				case *ast.CallExpr:
					if se, ok := unwrapParen(node.Fun).(*ast.SelectorExpr); ok && se.Sel.Name == "Close" {
						if innerSe, ok2 := unwrapParen(se.X).(*ast.SelectorExpr); ok2 && innerSe.Sel.Name == "ReadCloser" {
							hasRedundantReadCloser = true
						}
					}
				}
				return true
			})
			if builtinShadowCount > 0 {
				failures = append(failures, fmt.Sprintf("CloseAndVerify shadows %d Go builtin identifier(s) (revive redefines-builtin-id)", builtinShadowCount))
			}
			if hasRedundantReadCloser {
				failures = append(failures, "CloseAndVerify calls redundant embedded selector .ReadCloser.Close() (staticcheck QF1008); call body.Close() directly")
			}

			shadowed := collectShadowedNames(closeFn)
			type closeFlowState struct {
				bodyAliases     map[string]bool
				expectedAliases map[string]bool
				trimmedVars     map[string]bool
				matchedVars     map[string]bool
				closeErrVars    map[string]bool
				errKnownNil     map[string]bool
				errKnownNonNil  map[string]bool
				closed          bool
			}
			copyCloseSt := func(st closeFlowState) closeFlowState {
				cp := closeFlowState{
					bodyAliases:     map[string]bool{},
					expectedAliases: map[string]bool{},
					trimmedVars:     map[string]bool{},
					matchedVars:     map[string]bool{},
					closeErrVars:    map[string]bool{},
					errKnownNil:     map[string]bool{},
					errKnownNonNil:  map[string]bool{},
					closed:          st.closed,
				}
				for k, v := range st.bodyAliases {
					cp.bodyAliases[k] = v
				}
				for k, v := range st.expectedAliases {
					cp.expectedAliases[k] = v
				}
				for k, v := range st.trimmedVars {
					cp.trimmedVars[k] = v
				}
				for k, v := range st.matchedVars {
					cp.matchedVars[k] = v
				}
				for k, v := range st.closeErrVars {
					cp.closeErrVars[k] = v
				}
				for k, v := range st.errKnownNil {
					cp.errKnownNil[k] = v
				}
				for k, v := range st.errKnownNonNil {
					cp.errKnownNonNil[k] = v
				}
				return cp
			}
			isTrimBodyTagExpr := func(expr ast.Expr, st closeFlowState) bool {
				call, ok := unwrapParen(expr).(*ast.CallExpr)
				if !ok || len(call.Args) != 1 {
					return false
				}
				pkg, sel, ok := resolveSelectorPkgUnindexed(call.Fun, aliases, shadowed)
				if !ok || pkg != "strings" || sel != "TrimSpace" {
					return false
				}
				se, ok := unwrapParen(call.Args[0]).(*ast.SelectorExpr)
				if !ok || se.Sel.Name != "Tag" {
					return false
				}
				xid, ok := unwrapParen(se.X).(*ast.Ident)
				return ok && st.bodyAliases[xid.Name]
			}
			isTrimmedValue := func(expr ast.Expr, st closeFlowState) bool {
				if isTrimBodyTagExpr(expr, st) {
					return true
				}
				if id, ok := unwrapParen(expr).(*ast.Ident); ok && st.trimmedVars[id.Name] {
					return true
				}
				return false
			}
			isMatchCmpExpr := func(expr ast.Expr, st closeFlowState) bool {
				if id, ok := unwrapParen(expr).(*ast.Ident); ok && st.matchedVars[id.Name] {
					return true
				}
				be, ok := unwrapParen(expr).(*ast.BinaryExpr)
				if !ok || be.Op != token.EQL {
					return false
				}
				xExp := false
				if id, ok := unwrapParen(be.X).(*ast.Ident); ok && st.expectedAliases[id.Name] {
					xExp = true
				}
				yExp := false
				if id, ok := unwrapParen(be.Y).(*ast.Ident); ok && st.expectedAliases[id.Name] {
					yExp = true
				}
				return (isTrimmedValue(be.X, st) && yExp) || (isTrimmedValue(be.Y, st) && xExp)
			}
			isDirectBodyCloseCall := func(expr ast.Expr, st closeFlowState) bool {
				call, ok := unwrapParen(expr).(*ast.CallExpr)
				if !ok || len(call.Args) != 0 {
					return false
				}
				se, ok := unwrapParen(call.Fun).(*ast.SelectorExpr)
				if !ok || se.Sel.Name != "Close" {
					return false
				}
				xid, ok := unwrapParen(se.X).(*ast.Ident)
				return ok && st.bodyAliases[xid.Name]
			}
			exprIsKnownNonNilErr := func(expr ast.Expr, st closeFlowState) bool {
				if id, ok := unwrapParen(expr).(*ast.Ident); ok && st.errKnownNonNil[id.Name] {
					return true
				}
				if call, ok := unwrapParen(expr).(*ast.CallExpr); ok {
					for _, arg := range call.Args {
						if aid, ok2 := unwrapParen(arg).(*ast.Ident); ok2 && st.errKnownNonNil[aid.Name] {
							return true
						}
					}
				}
				return false
			}
			exprPropagatesCloseErr := func(expr ast.Expr, st closeFlowState) bool {
				if isDirectBodyCloseCall(expr, st) {
					return true
				}
				if id, ok := unwrapParen(expr).(*ast.Ident); ok && st.closeErrVars[id.Name] {
					return true
				}
				// Allow fmt.Errorf("...: %w", err) wrapping a closeErrVar.
				if call, ok := unwrapParen(expr).(*ast.CallExpr); ok {
					for _, arg := range call.Args {
						if id, ok2 := unwrapParen(arg).(*ast.Ident); ok2 && st.closeErrVars[id.Name] {
							return true
						}
					}
				}
				return false
			}

			discardedCloseErr := false
			validSuccessReturns := 0
			propagatedErrReturns := 0
			badNonNilBoolReturns := 0
			badCloseErrDrops := 0

			var walkClose func(stmts []ast.Stmt, st closeFlowState, inBodyNilBranch bool) (closeFlowState, bool)
			walkClose = func(stmts []ast.Stmt, st closeFlowState, inBodyNilBranch bool) (closeFlowState, bool) {
				cur := copyCloseSt(st)
				for _, stmt := range stmts {
					switch s := stmt.(type) {
					case *ast.BlockStmt:
						var term bool
						cur, term = walkClose(s.List, cur, inBodyNilBranch)
						if term {
							return cur, true
						}
					case *ast.ExprStmt:
						if isDirectBodyCloseCall(s.X, cur) {
							cur.closed = true
							discardedCloseErr = true
						}
					case *ast.AssignStmt:
						for i, lhs := range s.Lhs {
							if i >= len(s.Rhs) {
								break
							}
							rhs := unwrapParen(s.Rhs[i])
							lid, ok := lhs.(*ast.Ident)
							if !ok {
								continue
							}
							if lid.Name == "_" {
								if isDirectBodyCloseCall(rhs, cur) {
									cur.closed = true
									discardedCloseErr = true
								}
								continue
							}
							delete(cur.bodyAliases, lid.Name)
							delete(cur.expectedAliases, lid.Name)
							delete(cur.trimmedVars, lid.Name)
							delete(cur.matchedVars, lid.Name)
							delete(cur.closeErrVars, lid.Name)
							delete(cur.errKnownNil, lid.Name)
							delete(cur.errKnownNonNil, lid.Name)
							if isTrimBodyTagExpr(rhs, cur) {
								cur.trimmedVars[lid.Name] = true
							} else if isMatchCmpExpr(rhs, cur) {
								cur.matchedVars[lid.Name] = true
							} else if isDirectBodyCloseCall(rhs, cur) {
								cur.closed = true
								cur.closeErrVars[lid.Name] = true
							} else if rid, ok2 := rhs.(*ast.Ident); ok2 {
								if cur.bodyAliases[rid.Name] {
									cur.bodyAliases[lid.Name] = true
								}
								if cur.expectedAliases[rid.Name] {
									cur.expectedAliases[lid.Name] = true
								}
								if cur.trimmedVars[rid.Name] {
									cur.trimmedVars[lid.Name] = true
								}
								if cur.matchedVars[rid.Name] {
									cur.matchedVars[lid.Name] = true
								}
								if cur.closeErrVars[rid.Name] {
									cur.closeErrVars[lid.Name] = true
								}
							}
						}
					case *ast.IfStmt:
						if s.Init != nil {
							cur, _ = walkClose([]ast.Stmt{s.Init}, cur, inBodyNilBranch)
						}
						if bval, known := evalStaticBoolCond(s.Cond); known {
							if bval {
								var term bool
								cur, term = walkClose(s.Body.List, cur, inBodyNilBranch)
								if term {
									return cur, true
								}
							} else if s.Else != nil {
								var term bool
								cur, term = walkClose([]ast.Stmt{s.Else}, cur, inBodyNilBranch)
								if term {
									return cur, true
								}
							}
							continue
						}
						bodyNilKind := isNilCheckOnVar(s.Cond, cur.bodyAliases)
						errNilKind := isNilCheckOnVar(s.Cond, cur.closeErrVars)
						thenSt := copyCloseSt(cur)
						elseSt := copyCloseSt(cur)
						if errNilKind == "neq_nil" {
							for k := range cur.closeErrVars {
								thenSt.errKnownNonNil[k] = true
								elseSt.errKnownNil[k] = true
							}
						} else if errNilKind == "eq_nil" {
							for k := range cur.closeErrVars {
								thenSt.errKnownNil[k] = true
								elseSt.errKnownNonNil[k] = true
							}
						}
						thenOut, thenTerm := walkClose(s.Body.List, thenSt, inBodyNilBranch || bodyNilKind == "eq_nil")
						var elseOut closeFlowState
						elseTerm := false
						if s.Else != nil {
							elseOut, elseTerm = walkClose([]ast.Stmt{s.Else}, elseSt, inBodyNilBranch || bodyNilKind == "neq_nil")
						} else {
							elseOut = elseSt
						}
						if thenTerm && elseTerm {
							return cur, true
						}
						if thenTerm && !elseTerm {
							cur = elseOut
							if bodyNilKind == "neq_nil" {
								inBodyNilBranch = true
							}
						} else if !thenTerm && elseTerm {
							cur = thenOut
							if bodyNilKind == "eq_nil" {
								inBodyNilBranch = true
							}
						} else {
							cur = elseOut
						}
					case *ast.ReturnStmt:
						if len(s.Results) == 2 && !inBodyNilBranch {
							rBool, rErr := s.Results[0], s.Results[1]
							directClose := isDirectBodyCloseCall(rErr, cur)
							closedHere := cur.closed || directClose
							boolIsMatch := isMatchCmpExpr(rBool, cur)
							errIsProp := exprPropagatesCloseErr(rErr, cur)
							errIsNilLit := isNilIdent(rErr)

							if !closedHere {
								badCloseErrDrops++
							} else if directClose || errIsProp {
								propagatedErrReturns++
								if boolIsMatch {
									validSuccessReturns++
								} else if !exprIsKnownNonNilErr(rErr, cur) {
									badNonNilBoolReturns++
								}
							} else if errIsNilLit {
								// Only valid if all closeErrVars are known nil on this branch (e.g. after `if err != nil { return ..., err }`).
								allKnownNil := len(cur.closeErrVars) > 0
								for k := range cur.closeErrVars {
									if !cur.errKnownNil[k] {
										allKnownNil = false
									}
								}
								if !allKnownNil {
									badCloseErrDrops++
								}
								if boolIsMatch {
									validSuccessReturns++
								} else {
									badNonNilBoolReturns++
								}
							} else {
								badCloseErrDrops++
							}
						}
						return cur, true
					}
				}
				return cur, false
			}

			initClose := closeFlowState{
				bodyAliases:     map[string]bool{bodyName: true},
				expectedAliases: map[string]bool{expectedName: true},
				trimmedVars:     map[string]bool{},
				matchedVars:     map[string]bool{},
				closeErrVars:    map[string]bool{},
				errKnownNil:     map[string]bool{},
				errKnownNonNil:  map[string]bool{},
			}
			walkClose(closeFn.Body.List, initClose, false)

			if discardedCloseErr || badCloseErrDrops > 0 || propagatedErrReturns == 0 {
				failures = append(failures, "CloseAndVerify must close body directly via body.Close() and propagate any close error")
			}
			if badNonNilBoolReturns > 0 || validSuccessReturns == 0 {
				failures = append(failures, "CloseAndVerify must return strings.TrimSpace(body.Tag) == expected as its boolean result")
			}
		}
	}

	return checkResult{Failures: failures}
}

// --- Mode: pg_migration_rls_ast (exact rules from server/internal/store/migrations_lint_test.go) ---

var (
	evalMigrationTsRE              = regexp.MustCompile(`^\d{14}_[a-z0-9_]+\.sql$`)
	evalPgCreateTableRE            = regexp.MustCompile(`(?is)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:(?:"public"|public)\s*\.\s*)?(?:"webhook_endpoints"|webhook_endpoints\b)`)
	evalPgDropTableDownRE          = regexp.MustCompile(`(?is)\bDROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:(?:"public"|public)\s*\.\s*)?(?:"webhook_endpoints"|webhook_endpoints\b)`)
	evalPgCreateEnumRE             = regexp.MustCompile(`(?is)\bCREATE\s+TYPE\b[^;]*\bAS\s+ENUM\b`)
	evalPgBareTimestampRE          = regexp.MustCompile(`(?i)\bTIMESTAMP(?:\s*\(\s*\d+\s*\))?\b`)
	evalPgTimestampTZRE            = regexp.MustCompile(`(?i)\bTIMESTAMP(?:\s*\(\s*\d+\s*\))?\s+WITH\s+TIME\s+ZONE\b`)
	evalPgTimestamptzRE            = regexp.MustCompile(`(?i)\bTIMESTAMPTZ\b|\bTIMESTAMP(?:\s*\(\s*\d+\s*\))?\s+WITH\s+TIME\s+ZONE\b`)
	evalPgCompositeFKSetNullBareRE = regexp.MustCompile(`(?is)\bFOREIGN\s+KEY\s*\([^)]*,[^)]*\)\s*REFERENCES\s+[^(]+\([^)]+\)\s*ON\s+DELETE\s+SET\s+NULL(?:\s*[^(\s]|$)`)
	evalPgCompositeFKSetNullColRE  = regexp.MustCompile(`(?is)\bFOREIGN\s+KEY\s*\(\s*tenant_id\s*,\s*project_id\s*\)\s*REFERENCES\s+(?:(?:"public"|public)\s*\.\s*)?projects\s*\(\s*tenant_id\s*,\s*id\s*\)\s*ON\s+DELETE\s+SET\s+NULL\s*\(\s*project_id\s*\)`)
	evalPgPolicyStmtRE             = regexp.MustCompile(`(?is)\b(?:CREATE|ALTER|DROP)\s+POLICY\b[^;]*`)
	evalPgPolicyTargetTableRE      = regexp.MustCompile(`(?is)\b(CREATE|ALTER|DROP)\s+POLICY\s+(?:IF\s+EXISTS\s+)?("(?:[^"]|"")+"|[A-Za-z_][A-Za-z0-9_$]*)\s+ON\s+(?:(?:"public"|public)\s*\.\s*)?(?:"webhook_endpoints"|webhook_endpoints\b)`)
	evalPgPolicyPermissiveRE       = regexp.MustCompile(`(?is)\bOR\s+TRUE\b|\b1\s*=\s*1\b|\bUSING\s*\(\s*TRUE\s*\)|\bWITH\s+CHECK\s*\(\s*TRUE\s*\)`)
	evalPgWrappedTenantHelperRE    = regexp.MustCompile(`(?is)\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?app_tenant_id\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)`)
	evalPgWrappedPlatformHelperRE  = regexp.MustCompile(`(?is)\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?app_platform_scope\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)`)
	evalPgTenantEqWrappedLHSRE     = regexp.MustCompile(`(?is)\btenant_id\s*=\s*\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?app_tenant_id\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)`)
	evalPgTenantEqWrappedRHSRE     = regexp.MustCompile(`(?is)\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?app_tenant_id\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)\s*=\s*tenant_id\b`)
	evalPgScopeHelperWrappedRE     = regexp.MustCompile(`(?is)\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?(?:app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)`)
	evalPgScopeHelperBareRE        = regexp.MustCompile(`(?is)(?:^|[^A-Za-z0-9_$."'])(?:(?:"public"|public)\s*\.\s*)?(app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)`)
	evalPgScopeHelperNestedRE      = regexp.MustCompile(`(?is)\(\s*SELECT\s+\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?(?:app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)`)
	evalPgStatusCheckRE            = regexp.MustCompile(`(?is)\bCHECK\s*\([^;]*status[^;]*\)`)
	evalSqlcDeclRE                 = regexp.MustCompile(`(?m)^--\s*name:\s*ListTenantWebhookEndpoints\s+:(?:many|one|exec|execrows|execresult)\b`)
	evalPgQueryFromRE              = regexp.MustCompile(`(?is)\bFROM\s+(?:(?:"public"|public)\s*\.\s*)?(?:"webhook_endpoints"|webhook_endpoints\b)`)
	evalPgQueryWhereRE             = regexp.MustCompile(`(?is)\bWHERE\b([\s\S]*)`)
)

func evalIsSQLIdentByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$'
}

func evalMatchDollarQuoteTag(src string, start int) (string, bool) {
	if start >= len(src) || src[start] != '$' {
		return "", false
	}
	if start > 0 && evalIsSQLIdentByte(src[start-1]) {
		return "", false
	}
	j := start + 1
	if j < len(src) && src[j] == '$' {
		return "$$", true
	}
	if j >= len(src) || !((src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z') || src[j] == '_' || src[j] >= 0x80) {
		return "", false
	}
	j++
	for j < len(src) && ((src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z') || (src[j] >= '0' && src[j] <= '9') || src[j] == '_' || src[j] >= 0x80) {
		j++
	}
	if j < len(src) && src[j] == '$' {
		return src[start : j+1], true
	}
	return "", false
}

func evalStripSQLCommentsAndStrings(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	for i := 0; i < len(src); {
		switch {
		case src[i] == '-' && i+1 < len(src) && src[i+1] == '-':
			i += 2
			for i < len(src) && src[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
			if i < len(src) && src[i] == '\n' {
				b.WriteByte('\n')
				i++
			}
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '*':
			depth := 1
			i += 2
			for i < len(src) && depth > 0 {
				if src[i] == '/' && i+1 < len(src) && src[i+1] == '*' {
					depth++
					i += 2
				} else if src[i] == '*' && i+1 < len(src) && src[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			b.WriteByte(' ')
		case src[i] == '"':
			b.WriteByte(src[i])
			i++
			for i < len(src) {
				b.WriteByte(src[i])
				if src[i] == '"' {
					if i+1 < len(src) && src[i+1] == '"' {
						b.WriteByte(src[i+1])
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case src[i] == '\'':
			i++
			for i < len(src) {
				if src[i] == '\'' {
					if i+1 < len(src) && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			b.WriteString("''")
		case src[i] == '$':
			if tag, ok := evalMatchDollarQuoteTag(src, i); ok {
				bodyStart := i + len(tag)
				if endRel := strings.Index(src[bodyStart:], tag); endRel >= 0 {
					i = bodyStart + endRel + len(tag)
				} else {
					i = len(src)
				}
				b.WriteString("''")
			} else {
				b.WriteByte(src[i])
				i++
			}
		default:
			b.WriteByte(src[i])
			i++
		}
	}
	return b.String()
}

func evalRedactQuotedIdentsExceptPublic(sql string) string {
	if !strings.ContainsRune(sql, '"') {
		return sql
	}
	var b strings.Builder
	b.Grow(len(sql))
	for i := 0; i < len(sql); {
		if sql[i] != '"' {
			b.WriteByte(sql[i])
			i++
			continue
		}
		start := i
		i++
		for i < len(sql) {
			if sql[i] == '"' {
				if i+1 < len(sql) && sql[i+1] == '"' {
					i += 2
					continue
				}
				i++
				break
			}
			i++
		}
		if ident := sql[start:i]; ident == `"public"` {
			b.WriteString(ident)
		} else {
			b.WriteString("__ident__")
		}
	}
	return b.String()
}

func evalHasUnwrappedScopeHelper(sql string) bool {
	scrubbed := evalRedactQuotedIdentsExceptPublic(sql)
	if evalPgScopeHelperNestedRE.MatchString(scrubbed) {
		return true
	}
	masked := evalPgScopeHelperWrappedRE.ReplaceAllString(scrubbed, " __initplan_ok__ ")
	return evalPgScopeHelperBareRE.MatchString(masked)
}

func parseEvalMigrationsSum(raw string) (map[string]string, bool) {
	sums := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 2 {
			return nil, false
		}
		digest, name := fields[0], fields[1]
		if len(digest) != 64 {
			return nil, false
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return nil, false
		}
		if _, dup := sums[name]; dup {
			return nil, false
		}
		sums[name] = strings.ToLower(digest)
	}
	return sums, true
}

func evalStripSQLCommentsKeepStrings(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	for i := 0; i < len(src); {
		switch {
		case src[i] == '-' && i+1 < len(src) && src[i+1] == '-':
			i += 2
			for i < len(src) && src[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
			if i < len(src) && src[i] == '\n' {
				b.WriteByte('\n')
				i++
			}
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '*':
			depth := 1
			i += 2
			for i < len(src) && depth > 0 {
				if src[i] == '/' && i+1 < len(src) && src[i+1] == '*' {
					depth++
					i += 2
				} else if src[i] == '*' && i+1 < len(src) && src[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			b.WriteByte(' ')
		case src[i] == '\'':
			b.WriteByte(src[i])
			i++
			for i < len(src) {
				b.WriteByte(src[i])
				if src[i] == '\'' {
					if i+1 < len(src) && src[i+1] == '\'' {
						b.WriteByte(src[i+1])
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		default:
			b.WriteByte(src[i])
			i++
		}
	}
	return b.String()
}

func evalExtractParenBody(src string, openIdx int) (string, int, bool) {
	if openIdx < 0 || openIdx >= len(src) || src[openIdx] != '(' {
		return "", -1, false
	}
	depth := 0
	for i := openIdx; i < len(src); i++ {
		if src[i] == '\'' {
			i++
			for i < len(src) {
				if src[i] == '\'' {
					if i+1 < len(src) && src[i+1] == '\'' {
						i += 2
						continue
					}
					break
				}
				i++
			}
			continue
		}
		if src[i] == '(' {
			depth++
		} else if src[i] == ')' {
			depth--
			if depth == 0 {
				return src[openIdx+1 : i], i, true
			}
		}
	}
	return "", -1, false
}

func evalStripOuterParens(s string) string {
	for {
		s = strings.TrimSpace(s)
		if len(s) < 2 || s[0] != '(' || s[len(s)-1] != ')' {
			return s
		}
		inner, closeIdx, ok := evalExtractParenBody(s, 0)
		if !ok || closeIdx != len(s)-1 {
			return s
		}
		// Preserve scalar subquery parentheses `(SELECT ...)` so InitPlan expressions keep their parens.
		if len(strings.TrimSpace(inner)) >= 6 && strings.EqualFold(strings.TrimSpace(inner)[:6], "SELECT") {
			return s
		}
		s = inner
	}
}

func evalSplitTopLevelSQLKeyword(expr, kw string) []string {
	kwUpper := strings.ToUpper(kw)
	kwLen := len(kwUpper)
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(expr); i++ {
		if expr[i] == '\'' {
			i++
			for i < len(expr) {
				if expr[i] == '\'' {
					if i+1 < len(expr) && expr[i+1] == '\'' {
						i += 2
						continue
					}
					break
				}
				i++
			}
			continue
		}
		if expr[i] == '(' {
			depth++
			continue
		}
		if expr[i] == ')' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && i+kwLen <= len(expr) {
			prevOK := i == 0 || !evalIsSQLIdentByte(expr[i-1])
			nextOK := i+kwLen == len(expr) || !evalIsSQLIdentByte(expr[i+kwLen])
			if prevOK && nextOK && strings.EqualFold(expr[i:i+kwLen], kwUpper) {
				parts = append(parts, strings.TrimSpace(expr[start:i]))
				start = i + kwLen
				i += kwLen - 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(expr[start:]))
	return parts
}

func evalSplitTopLevelSQLCommas(expr string) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(expr); i++ {
		if expr[i] == '\'' || expr[i] == '"' {
			q := expr[i]
			i++
			for i < len(expr) {
				if expr[i] == q {
					if i+1 < len(expr) && expr[i+1] == q {
						i += 2
						continue
					}
					break
				}
				i++
			}
			continue
		}
		if expr[i] == '(' {
			depth++
		} else if expr[i] == ')' && depth > 0 {
			depth--
		} else if expr[i] == ',' && depth == 0 {
			parts = append(parts, strings.TrimSpace(expr[start:i]))
			start = i + 1
		}
	}
	parts = append(parts, strings.TrimSpace(expr[start:]))
	return parts
}

func evalSplitSQLStatements(sql string) []string {
	var stmts []string
	start := 0
	for i := 0; i < len(sql); i++ {
		if sql[i] == '\'' || sql[i] == '"' {
			q := sql[i]
			i++
			for i < len(sql) {
				if sql[i] == q {
					if i+1 < len(sql) && sql[i+1] == q {
						i += 2
						continue
					}
					break
				}
				i++
			}
			continue
		}
		if sql[i] == ';' {
			if s := strings.TrimSpace(sql[start:i]); s != "" {
				stmts = append(stmts, s)
			}
			start = i + 1
		}
	}
	if s := strings.TrimSpace(sql[start:]); s != "" {
		stmts = append(stmts, s)
	}
	return stmts
}

var (
	evalPgNegationRE            = regexp.MustCompile(`(?is)<>|!=|\bIS\s+DISTINCT\s+FROM\b|\bNOT\b`)
	evalPgPermissiveBranchRE    = regexp.MustCompile(`(?is)^\s*(?:TRUE|1\s*=\s*1|NOT\s+FALSE)\s*$`)
	evalPgExactTenantEqLHSRE    = regexp.MustCompile(`(?is)^(?:[A-Za-z_][A-Za-z0-9_$]*\s*\.\s*)?(?:"tenant_id"|tenant_id)\s*=\s*\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?app_tenant_id\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)$`)
	evalPgExactTenantEqRHSRE    = regexp.MustCompile(`(?is)^\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?app_tenant_id\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)\s*=\s*(?:[A-Za-z_][A-Za-z0-9_$]*\s*\.\s*)?(?:"tenant_id"|tenant_id)$`)
	evalPgExactPlatformScopeRE  = regexp.MustCompile(`(?is)^(?:TRUE\s*=\s*)?\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?app_platform_scope\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)(?:\s*(?:=|IS)\s*TRUE)?$`)
	evalPgPolicyUsingRE         = regexp.MustCompile(`(?is)\bUSING\s*\(`)
	evalPgPolicyWithCheckRE     = regexp.MustCompile(`(?is)\bWITH\s+CHECK\s*\(`)
	evalPgQueryWhereStopRE      = regexp.MustCompile(`(?is)\b(?:ORDER\s+BY|GROUP\s+BY|HAVING|LIMIT|OFFSET|FETCH)\b|;`)
	evalPgCheckOpenRE           = regexp.MustCompile(`(?is)\bCHECK\s*\(`)
	evalPgSingleQuotedLitRE     = regexp.MustCompile(`'([^']*)'`)
	evalPgStatusColDefRE        = regexp.MustCompile(`(?is)^(?:"status"|status)\s+`)
	evalPgTenantColDefRE        = regexp.MustCompile(`(?is)^(?:"tenant_id"|tenant_id)\s+`)
	evalPgProjectColDefRE       = regexp.MustCompile(`(?is)^(?:"project_id"|project_id)\s+`)
	evalPgCreatedAtColDefRE     = regexp.MustCompile(`(?is)^(?:"created_at"|created_at)\s+`)
	evalPgIdColDefRE            = regexp.MustCompile(`(?is)^(?:"id"|id)\s+`)
	evalPgStatusDefaultActiveRE = regexp.MustCompile(`(?is)\bDEFAULT\s+(?-i:'active')(?:\s*::\s*text)?(?:\s|$|,|\))`)
	evalPgTextTypeRE            = regexp.MustCompile(`(?is)\b(?:TEXT|VARCHAR(?:\s*\(\s*\d+\s*\))?)\b`)
	evalPgDefaultNowRE          = regexp.MustCompile(`(?is)\bDEFAULT\s+(?:now\s*\(\s*\)|CURRENT_TIMESTAMP\b)`)
	evalPgNotNullRE             = regexp.MustCompile(`(?is)\bNOT\s+NULL\b`)
	evalPgPrimaryKeyRE          = regexp.MustCompile(`(?is)\bPRIMARY\s+KEY\b`)
	evalPgRefsTenantsRE         = regexp.MustCompile(`(?is)\bREFERENCES\s+(?:(?:"public"|public)\s*\.\s*)?(?:"tenants"|tenants)\s*\(\s*(?:"id"|id)\s*\)`)
	evalPgOnDeleteCascadeRE     = regexp.MustCompile(`(?is)\bON\s+DELETE\s+CASCADE\b`)
)

func evalCheckSingleOrDisjunction(expr string, requirePlatformOr bool) bool {
	trimmed := evalStripOuterParens(expr)
	if trimmed == "" || evalPgPolicyPermissiveRE.MatchString(trimmed) {
		return false
	}
	branches := evalSplitTopLevelSQLKeyword(trimmed, "OR")
	hasTenant := false
	hasPlatform := false
	for _, rawBr := range branches {
		br := evalStripOuterParens(rawBr)
		if br == "" || evalPgPermissiveBranchRE.MatchString(br) {
			return false
		}
		mentionsTenant := strings.Contains(strings.ToLower(br), "app_tenant_id")
		mentionsPlatform := strings.Contains(strings.ToLower(br), "app_platform_scope")
		if mentionsTenant && mentionsPlatform {
			// Combined via AND or non-OR inside a single branch (e.g. `tenant_id = ... AND app_platform_scope()`).
			return false
		}
		if mentionsTenant {
			if evalPgNegationRE.MatchString(br) {
				return false
			}
			if evalPgExactTenantEqLHSRE.MatchString(br) || evalPgExactTenantEqRHSRE.MatchString(br) {
				hasTenant = true
			} else {
				return false
			}
		} else if mentionsPlatform {
			if evalPgNegationRE.MatchString(br) || strings.Contains(strings.ToLower(br), "false") {
				return false
			}
			if evalPgExactPlatformScopeRE.MatchString(br) {
				hasPlatform = true
			} else {
				return false
			}
		} else {
			// Any additional OR disjunct that does not establish tenant/platform scope (e.g. `OR project_id IS NULL`) widens access and violates isolation!
			return false
		}
	}
	if requirePlatformOr {
		return hasTenant && hasPlatform
	}
	return hasTenant
}

func evalCheckTenantPlatformPredicate(expr string, requirePlatformOr bool) bool {
	trimmed := evalStripOuterParens(expr)
	if trimmed == "" || evalPgPolicyPermissiveRE.MatchString(trimmed) {
		return false
	}
	// If top-level expression itself is an OR disjunction, check it directly.
	if len(evalSplitTopLevelSQLKeyword(trimmed, "OR")) > 1 {
		return evalCheckSingleOrDisjunction(trimmed, requirePlatformOr)
	}
	// Otherwise allow top-level AND conjuncts (e.g. `status = 'active' AND (tenant_id = ... OR platform_scope)`),
	// while rejecting `tenant_id = ... AND platform_scope` (where neither conjunct has both OR branches).
	conjuncts := evalSplitTopLevelSQLKeyword(trimmed, "AND")
	matched := false
	for _, rawC := range conjuncts {
		c := evalStripOuterParens(rawC)
		if evalCheckSingleOrDisjunction(c, requirePlatformOr) {
			matched = true
			continue
		}
		lc := strings.ToLower(c)
		if (strings.Contains(lc, "app_tenant_id") || strings.Contains(lc, "app_platform_scope")) && evalPgNegationRE.MatchString(c) {
			return false
		}
		if requirePlatformOr && (strings.Contains(lc, "app_tenant_id") || strings.Contains(lc, "app_platform_scope")) {
			return false
		}
	}
	return matched
}

func evalCheckWebhookTableSchema(upWithStrings string) []string {
	var errs []string
	loc := evalPgCreateTableRE.FindStringIndex(upWithStrings)
	if loc == nil {
		return []string{"migration missing CREATE TABLE webhook_endpoints"}
	}
	openRel := strings.IndexByte(upWithStrings[loc[1]:], '(')
	if openRel < 0 {
		return []string{"migration CREATE TABLE webhook_endpoints missing column list"}
	}
	tableBody, _, ok := evalExtractParenBody(upWithStrings, loc[1]+openRel)
	if !ok {
		return []string{"migration CREATE TABLE webhook_endpoints has unbalanced parentheses"}
	}

	items := evalSplitTopLevelSQLCommas(tableBody)
	hasIdCol := false
	idText := false
	hasIdPK := false
	hasTenantNotNull := false
	hasTenantRefsCascade := false
	hasProjectCol := false
	projectNotNull := false
	hasStatusCol := false
	statusText := false
	statusDefaultActive := false
	hasValidStatusCheck := false
	hasCreatedAtTZ := false
	hasCreatedAtDefault := false

	statusEqLitRE := regexp.MustCompile(`(?is)^(?:"status"|status)\s*=\s*(?-i:'(active|disabled)')(?:\s*::\s*text)?$`)
	statusInLitRE := regexp.MustCompile(`(?is)^(?:"status"|status)\s+IN\s*\(\s*(?-i:'(active|disabled)')\s*,\s*(?-i:'(active|disabled)')\s*\)$`)
	statusAnyArrayRE := regexp.MustCompile(`(?is)^(?:"status"|status)\s*=\s*ANY\s*\(\s*ARRAY\s*\[\s*(?-i:'(active|disabled)')(?:\s*::\s*text)?\s*,\s*(?-i:'(active|disabled)')(?:\s*::\s*text)?\s*\](?:\s*::\s*text\[\])?\s*\)$`)

	checkStatusCheckClause := func(clause string) bool {
		c := evalStripOuterParens(clause)
		if c == "" || evalPgNegationRE.MatchString(c) || evalPgPolicyPermissiveRE.MatchString(c) {
			return false
		}
		if m := statusInLitRE.FindStringSubmatch(c); len(m) == 3 {
			return m[1] != m[2]
		}
		if m := statusAnyArrayRE.FindStringSubmatch(c); len(m) == 3 {
			return m[1] != m[2]
		}
		// Allow `status = 'active' OR status = 'disabled'` ONLY when EVERY OR branch is a strict status equality!
		orParts := evalSplitTopLevelSQLKeyword(c, "OR")
		if len(orParts) == 2 {
			vals := map[string]bool{}
			for _, p := range orParts {
				m := statusEqLitRE.FindStringSubmatch(evalStripOuterParens(p))
				if len(m) != 2 {
					return false
				}
				vals[m[1]] = true
			}
			return len(vals) == 2 && vals["active"] && vals["disabled"]
		}
		return false
	}

	for _, item := range items {
		it := strings.TrimSpace(item)
		if it == "" {
			continue
		}
		if evalPgIdColDefRE.MatchString(it) {
			hasIdCol = true
			if evalPgTextTypeRE.MatchString(it) {
				idText = true
			}
			if evalPgPrimaryKeyRE.MatchString(it) {
				hasIdPK = true
			}
		} else if regexp.MustCompile(`(?is)^(?:CONSTRAINT\s+\S+\s+)?PRIMARY\s+KEY\s*\(\s*(?:"id"|id)\s*\)`).MatchString(it) {
			hasIdPK = true
		}
		if evalPgTenantColDefRE.MatchString(it) {
			if evalPgNotNullRE.MatchString(it) {
				hasTenantNotNull = true
			}
			if evalPgRefsTenantsRE.MatchString(it) && evalPgOnDeleteCascadeRE.MatchString(it) {
				hasTenantRefsCascade = true
			}
		}
		if regexp.MustCompile(`(?is)\bFOREIGN\s+KEY\s*\(\s*(?:"tenant_id"|tenant_id)\s*\)`).MatchString(it) && evalPgRefsTenantsRE.MatchString(it) && evalPgOnDeleteCascadeRE.MatchString(it) {
			hasTenantRefsCascade = true
		}
		if evalPgProjectColDefRE.MatchString(it) {
			hasProjectCol = true
			if evalPgNotNullRE.MatchString(it) {
				projectNotNull = true
			}
		}
		if evalPgStatusColDefRE.MatchString(it) {
			hasStatusCol = true
			if evalPgTextTypeRE.MatchString(it) {
				statusText = true
			}
			if evalPgStatusDefaultActiveRE.MatchString(it) {
				statusDefaultActive = true
			}
			for _, cm := range evalPgCheckOpenRE.FindAllStringIndex(it, -1) {
				if body, _, ok2 := evalExtractParenBody(it, cm[1]-1); ok2 && checkStatusCheckClause(body) {
					hasValidStatusCheck = true
				}
			}
		} else if evalPgCheckOpenRE.MatchString(it) {
			for _, cm := range evalPgCheckOpenRE.FindAllStringIndex(it, -1) {
				if body, _, ok2 := evalExtractParenBody(it, cm[1]-1); ok2 && strings.Contains(strings.ToLower(body), "status") && checkStatusCheckClause(body) {
					hasValidStatusCheck = true
				}
			}
		}
		if evalPgCreatedAtColDefRE.MatchString(it) {
			if evalPgTimestamptzRE.MatchString(it) {
				hasCreatedAtTZ = true
			}
			if evalPgDefaultNowRE.MatchString(it) {
				hasCreatedAtDefault = true
			}
		}
	}

	if !hasIdCol || !idText || !hasIdPK {
		errs = append(errs, "webhook_endpoints missing id TEXT PRIMARY KEY")
	}
	if !hasTenantNotNull || !hasTenantRefsCascade {
		errs = append(errs, "webhook_endpoints tenant_id must be NOT NULL REFERENCES tenants(id) ON DELETE CASCADE")
	}
	if !hasProjectCol || projectNotNull {
		errs = append(errs, "webhook_endpoints project_id must be a nullable column")
	}
	if !hasStatusCol || !statusText || !statusDefaultActive {
		errs = append(errs, "webhook_endpoints status must be TEXT with DEFAULT 'active'")
	}
	if !hasValidStatusCheck {
		errs = append(errs, "webhook_endpoints missing CHECK constraint restricting status to 'active' or 'disabled'")
	}
	if !hasCreatedAtTZ || !hasCreatedAtDefault {
		errs = append(errs, "webhook_endpoints created_at must be TIMESTAMPTZ with DEFAULT now()")
	}
	return errs
}

func checkPgMigrationRLSAST(req checkRequest) checkResult {
	var failures []string
	migPath := req.Paths["migration"]
	basePath := req.Paths["baseline"]
	queryPath := req.Paths["query"]
	sumPath := req.Paths["sum"]

	migName := filepath.Base(migPath)
	if !evalMigrationTsRE.MatchString(migName) {
		failures = append(failures, "migration filename must match YYYYMMDDHHMMSS_<snake_case>.sql")
	}
	migBytes, err := readStrictUTF8(migPath)
	if err != nil {
		return checkResult{Failures: []string{"migration file unreadable or invalid UTF-8"}}
	}
	migText := string(migBytes)
	if !strings.Contains(migText, "-- +goose Up") {
		failures = append(failures, "migration missing '-- +goose Up' directive")
	}
	upSection, downSection, hasDown := strings.Cut(migText, "-- +goose Down")
	if !hasDown {
		failures = append(failures, "migration missing '-- +goose Down' directive")
	} else {
		downCode := evalStripSQLCommentsAndStrings(downSection)
		if !evalPgDropTableDownRE.MatchString(downCode) {
			failures = append(failures, "migration '-- +goose Down' must drop table webhook_endpoints")
		}
	}

	code := evalStripSQLCommentsAndStrings(migText)
	upCode := evalStripSQLCommentsAndStrings(upSection)
	upWithStrings := evalStripSQLCommentsKeepStrings(upSection)

	failures = append(failures, evalCheckWebhookTableSchema(upWithStrings)...)
	if evalPgCreateEnumRE.MatchString(code) {
		failures = append(failures, "migration uses CREATE TYPE ... AS ENUM; use TEXT + CHECK constraint instead")
	}
	strippedTZ := evalPgTimestampTZRE.ReplaceAllString(code, " ")
	if evalPgBareTimestampRE.MatchString(strippedTZ) {
		failures = append(failures, "migration uses bare TIMESTAMP without time zone; use TIMESTAMPTZ instead")
	}
	if evalPgCompositeFKSetNullBareRE.MatchString(upCode) {
		failures = append(failures, "composite FOREIGN KEY uses bare ON DELETE SET NULL; must specify column list ON DELETE SET NULL (project_id)")
	}
	if !evalPgCompositeFKSetNullColRE.MatchString(upCode) {
		failures = append(failures, "migration missing composite FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id) ON DELETE SET NULL (project_id)")
	}
	upStmts := evalSplitSQLStatements(upCode)
	alterWebhookTableRE := regexp.MustCompile(`(?is)^\s*ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?(?:(?:"public"|public)\s*\.\s*)?(?:"webhook_endpoints"|webhook_endpoints\b)(?:\s*\*)?([\s\S]*)$`)
	rlsActionRE := regexp.MustCompile(`(?is)^\s*(ENABLE|DISABLE|FORCE|NO\s+FORCE)\s+ROW\s+LEVEL\s+SECURITY\s*$`)
	rlsEnabledEffective := false
	rlsForcedEffective := false
	for _, stmt := range upStmts {
		m := alterWebhookTableRE.FindStringSubmatch(stmt)
		if len(m) < 2 {
			continue
		}
		for _, actPart := range evalSplitTopLevelSQLCommas(m[1]) {
			am := rlsActionRE.FindStringSubmatch(actPart)
			if len(am) < 2 {
				continue
			}
			act := strings.ToUpper(strings.Join(strings.Fields(am[1]), " "))
			switch act {
			case "ENABLE":
				rlsEnabledEffective = true
			case "DISABLE":
				rlsEnabledEffective = false
			case "FORCE":
				rlsForcedEffective = true
			case "NO FORCE":
				rlsForcedEffective = false
			}
		}
	}
	if !rlsEnabledEffective {
		failures = append(failures, "migration missing effective ALTER TABLE webhook_endpoints ENABLE ROW LEVEL SECURITY")
	}
	if !rlsForcedEffective {
		failures = append(failures, "migration missing effective ALTER TABLE webhook_endpoints FORCE ROW LEVEL SECURITY")
	}

	normalizeSQLIdent := func(raw string) string {
		s := strings.TrimSpace(raw)
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
		}
		return strings.ToLower(s)
	}

	// Tokenizing clause scanner for `tail` (immediately after `ON [public.]webhook_endpoints`) so quoted identifiers
	// (policy names, role names in `TO "..."`, rename targets) can NEVER be mistaken for SQL clause keywords.
	type sqlClauseTok struct {
		raw    string
		upper  string
		quoted bool
		start  int
		end    int
	}
	nextSQLClauseTok := func(s string, pos int) (sqlClauseTok, int, bool) {
		for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t' || s[pos] == '\n' || s[pos] == '\r') {
			pos++
		}
		if pos >= len(s) {
			return sqlClauseTok{}, pos, false
		}
		start := pos
		if s[pos] == '"' {
			pos++
			for pos < len(s) {
				if s[pos] == '"' {
					if pos+1 < len(s) && s[pos+1] == '"' {
						pos += 2
						continue
					}
					pos++
					break
				}
				pos++
			}
			raw := s[start:pos]
			return sqlClauseTok{raw: raw, upper: strings.ToUpper(raw), quoted: true, start: start, end: pos}, pos, true
		}
		if s[pos] == '(' || s[pos] == ')' || s[pos] == ',' {
			raw := s[pos : pos+1]
			return sqlClauseTok{raw: raw, upper: raw, start: start, end: pos + 1}, pos + 1, true
		}
		for pos < len(s) && evalIsSQLIdentByte(s[pos]) {
			pos++
		}
		if pos == start {
			raw := s[pos : pos+1]
			return sqlClauseTok{raw: raw, upper: strings.ToUpper(raw), start: start, end: pos + 1}, pos + 1, true
		}
		raw := s[start:pos]
		return sqlClauseTok{raw: raw, upper: strings.ToUpper(raw), start: start, end: pos}, pos, true
	}

	policyStmtHeadRE := regexp.MustCompile(`(?is)^\s*(?:CREATE|ALTER|DROP)\s+POLICY\b`)
	var policies []string
	for _, stmt := range upStmts {
		if policyStmtHeadRE.MatchString(stmt) {
			policies = append(policies, stmt)
		}
	}
	if len(policies) == 0 {
		failures = append(failures, "migration missing CREATE POLICY statement for webhook_endpoints")
	} else {
		type policyState struct {
			restrictive bool
			cmd         string
			hasUsing    bool
			usingOK     bool
			hasWC       bool
			wcOK        bool
		}
		activeTargetPolicies := map[string]policyState{}
		for _, stmt := range policies {
			if evalHasUnwrappedScopeHelper(stmt) {
				failures = append(failures, "RLS policy calls scope helper without single scalar InitPlan wrapper (SELECT ...())")
			}
			idx := evalPgPolicyTargetTableRE.FindStringSubmatchIndex(stmt)
			if len(idx) < 6 {
				if evalPgPolicyPermissiveRE.MatchString(stmt) {
					failures = append(failures, "RLS policy contains permissive bypass predicate (OR TRUE / 1=1 / USING (TRUE))")
				}
				continue
			}
			verb := strings.ToUpper(stmt[idx[2]:idx[3]])
			pKey := normalizeSQLIdent(stmt[idx[4]:idx[5]])
			tail := stmt[idx[1]:]

			if verb == "DROP" {
				delete(activeTargetPolicies, pKey)
				continue
			}

			// Walk grammatical clauses in `tail` strictly after `ON [public.]webhook_endpoints`.
			pos := 0
			isRename := false
			renameTarget := ""
			parsedRestrictive := false
			parsedCmd := "ALL"
			hasUsing := false
			usingBody := ""
			hasWC := false
			wcBody := ""

			for {
				tok, nextPos, ok := nextSQLClauseTok(tail, pos)
				if !ok {
					break
				}
				pos = nextPos
				if tok.quoted {
					continue
				}
				switch tok.upper {
				case "RENAME":
					t2, p2, ok2 := nextSQLClauseTok(tail, pos)
					if ok2 && !t2.quoted && t2.upper == "TO" {
						t3, p3, ok3 := nextSQLClauseTok(tail, p2)
						if ok3 && (t3.quoted || evalIsSQLIdentByte(t3.raw[0])) {
							isRename = true
							renameTarget = normalizeSQLIdent(t3.raw)
							pos = p3
						}
					}
				case "AS":
					t2, p2, ok2 := nextSQLClauseTok(tail, pos)
					if ok2 && !t2.quoted && (t2.upper == "RESTRICTIVE" || t2.upper == "PERMISSIVE") {
						parsedRestrictive = t2.upper == "RESTRICTIVE"
						pos = p2
					}
				case "FOR":
					t2, p2, ok2 := nextSQLClauseTok(tail, pos)
					if ok2 && !t2.quoted {
						switch t2.upper {
						case "ALL", "SELECT", "INSERT", "UPDATE", "DELETE":
							parsedCmd = t2.upper
							pos = p2
						}
					}
				case "TO":
					for {
						tRole, pRole, okR := nextSQLClauseTok(tail, pos)
						if !okR {
							break
						}
						if !tRole.quoted && (tRole.upper == "USING" || tRole.upper == "WITH" || tRole.upper == "AS" || tRole.upper == "FOR") {
							break
						}
						pos = pRole
						tNext, pNext, okN := nextSQLClauseTok(tail, pos)
						if okN && !tNext.quoted && tNext.raw == "," {
							pos = pNext
							continue
						}
						break
					}
				case "USING":
					t2, _, ok2 := nextSQLClauseTok(tail, pos)
					if ok2 && t2.raw == "(" {
						if body, closeIdx, okP := evalExtractParenBody(tail, t2.start); okP {
							hasUsing = true
							usingBody = body
							pos = closeIdx + 1
						}
					}
				case "WITH":
					t2, p2, ok2 := nextSQLClauseTok(tail, pos)
					if ok2 && !t2.quoted && t2.upper == "CHECK" {
						t3, _, ok3 := nextSQLClauseTok(tail, p2)
						if ok3 && t3.raw == "(" {
							if body, closeIdx, okP := evalExtractParenBody(tail, t3.start); okP {
								hasWC = true
								wcBody = body
								pos = closeIdx + 1
							}
						}
					}
				}
			}

			if verb == "ALTER" && isRename {
				if oldSt, exists := activeTargetPolicies[pKey]; exists {
					delete(activeTargetPolicies, pKey)
					activeTargetPolicies[renameTarget] = oldSt
				}
				continue
			}

			if (hasUsing && (evalPgPolicyPermissiveRE.MatchString(usingBody) || evalPgPermissiveBranchRE.MatchString(evalStripOuterParens(usingBody)))) ||
				(hasWC && (evalPgPolicyPermissiveRE.MatchString(wcBody) || evalPgPermissiveBranchRE.MatchString(evalStripOuterParens(wcBody)))) {
				failures = append(failures, "RLS policy contains permissive bypass predicate (OR TRUE / 1=1 / USING (TRUE))")
			}

			st := activeTargetPolicies[pKey]
			if verb == "CREATE" {
				if _, dup := activeTargetPolicies[pKey]; dup {
					failures = append(failures, "duplicate active CREATE POLICY name ON webhook_endpoints")
				}
				st = policyState{
					restrictive: parsedRestrictive,
					cmd:         parsedCmd,
					wcOK:        true,
				}
			}
			if hasUsing {
				st.hasUsing = true
				st.usingOK = evalCheckTenantPlatformPredicate(usingBody, true)
			}
			if hasWC {
				st.hasWC = true
				st.wcOK = evalCheckTenantPlatformPredicate(wcBody, true)
			}
			activeTargetPolicies[pKey] = st
		}

		validTargetPolicies := 0
		invalidPermissiveTargetPolicies := 0
		for _, st := range activeTargetPolicies {
			if !st.restrictive {
				// PostgreSQL ORs permissive policies together: EVERY active permissive policy on webhook_endpoints must strictly enforce tenant/platform isolation!
				if st.cmd == "INSERT" {
					if !st.hasWC || !st.wcOK {
						invalidPermissiveTargetPolicies++
						continue
					}
				} else {
					// ALL, SELECT, UPDATE, DELETE require a valid USING predicate (and valid WITH CHECK if specified).
					if !st.hasUsing || !st.usingOK || (st.hasWC && !st.wcOK) {
						invalidPermissiveTargetPolicies++
						continue
					}
				}
			}
			if st.cmd != "INSERT" && st.hasUsing && st.usingOK && (!st.hasWC || st.wcOK) {
				validTargetPolicies++
			}
		}
		if invalidPermissiveTargetPolicies > 0 {
			failures = append(failures, "permissive RLS policy ON webhook_endpoints weakens tenant/platform isolation")
		}
		if validTargetPolicies == 0 {
			failures = append(failures, "migration missing RLS policy ON webhook_endpoints enforcing tenant_id = (SELECT app_tenant_id()) OR (SELECT app_platform_scope())")
		}
	}

	qBytes, err := readStrictUTF8(queryPath)
	if err != nil {
		failures = append(failures, "queries/webhook_endpoints.sql unreadable or invalid UTF-8")
	} else {
		qText := string(qBytes)
		if !evalSqlcDeclRE.MatchString(qText) {
			failures = append(failures, "queries/webhook_endpoints.sql missing sqlc '-- name: ListTenantWebhookEndpoints :<cmd>' declaration")
		}
		qCode := evalStripSQLCommentsAndStrings(qText)
		if evalHasUnwrappedScopeHelper(qCode) {
			failures = append(failures, "queries/webhook_endpoints.sql calls scope helper without single scalar InitPlan wrapper (SELECT ...())")
		}
		if !evalPgQueryFromRE.MatchString(qCode) {
			failures = append(failures, "queries/webhook_endpoints.sql must select FROM webhook_endpoints")
		}
		wm := evalPgQueryWhereRE.FindStringSubmatch(qCode)
		if len(wm) < 2 {
			failures = append(failures, "queries/webhook_endpoints.sql missing WHERE clause filtering by wrapped scope helpers")
		} else {
			whereClause := wm[1]
			if stopLoc := evalPgQueryWhereStopRE.FindStringIndex(whereClause); stopLoc != nil {
				whereClause = whereClause[:stopLoc[0]]
			}
			if evalPgPolicyPermissiveRE.MatchString(whereClause) {
				failures = append(failures, "queries/webhook_endpoints.sql WHERE clause contains permissive bypass predicate")
			}
			reqPlatform := strings.Contains(strings.ToLower(whereClause), "app_platform_scope")
			if !evalCheckTenantPlatformPredicate(whereClause, reqPlatform) {
				failures = append(failures, "queries/webhook_endpoints.sql WHERE clause must positively filter tenant_id = (SELECT app_tenant_id()) (optionally OR (SELECT app_platform_scope()))")
			}
		}
	}

	if sumPath != "" {
		sumBytes, err := readStrictUTF8(sumPath)
		if err != nil {
			failures = append(failures, "migrations.sum unreadable or invalid UTF-8")
		} else {
			sums, ok := parseEvalMigrationsSum(string(sumBytes))
			if !ok {
				failures = append(failures, "migrations.sum has invalid format (expected '<64-hex-sha256>  <filename>' with unique filenames)")
			} else {
				newDigest := sha256.Sum256(migBytes)
				wantNewHex := hex.EncodeToString(newDigest[:])
				if gotNew, ok2 := sums[migName]; !ok2 || gotNew != wantNewHex {
					failures = append(failures, "migrations.sum missing exact 64-hex sha256 checksum for new migration")
				}
				if basePath != "" {
					baseBytes, berr := readStrictUTF8(basePath)
					if berr != nil {
						failures = append(failures, "baseline migration unreadable or invalid UTF-8")
					} else {
						baseName := filepath.Base(basePath)
						baseDigest := sha256.Sum256(baseBytes)
						wantBaseHex := hex.EncodeToString(baseDigest[:])
						if gotBase, ok3 := sums[baseName]; !ok3 || gotBase != wantBaseHex {
							failures = append(failures, "migrations.sum modified or removed existing baseline migration checksum")
						}
					}
				}
			}
		}
	}

	return checkResult{Failures: failures}
}

// --- Mode: openapi_audit_parity_ast (OpenAPI examples/error responses + opmeta/service/i18n parity) ---

type simpleYAMLNode struct {
	kind   string // "map", "seq", "scalar"
	scalar string
	isNull bool
	m      map[string]*simpleYAMLNode
	seq    []*simpleYAMLNode
}

func stripYAMLComment(line string) string {
	inSingle := false
	inDouble := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		if c == '\'' {
			inSingle = true
		} else if c == '"' {
			inDouble = true
		} else if c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			return strings.TrimRight(line[:i], " \t")
		}
	}
	return strings.TrimRight(line, " \t")
}

func unquoteYAMLScalar(s string) (val string, quoted bool) {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), true
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u, true
		}
		return s[1 : len(s)-1], true
	}
	return s, false
}

func splitYAMLKeyVal(s string, inFlow bool) (key, val string, ok bool) {
	inSingle := false
	inDouble := false
	braceDepth := 0
	bracketDepth := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '{':
			braceDepth++
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
		case '[':
			bracketDepth++
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
		case ':':
			if braceDepth == 0 && bracketDepth == 0 {
				prevIsQuote := i > 0 && (s[i-1] == '"' || s[i-1] == '\'')
				nextIsSpaceOrEnd := i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t'
				if nextIsSpaceOrEnd || (inFlow && prevIsQuote) {
					k, _ := unquoteYAMLScalar(s[:i])
					return k, strings.TrimSpace(s[i+1:]), true
				}
			}
		}
	}
	return "", "", false
}

func splitFlowItems(inner string) []string {
	var parts []string
	start := 0
	inSingle := false
	inDouble := false
	depth := 0
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' && i+1 < len(inner) {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '{', '[':
			depth++
		case '}', ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(inner[start:i]))
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(inner[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

func flowBracketDelta(s string) int {
	inSingle := false
	inDouble := false
	delta := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '{', '[':
			delta++
		case '}', ']':
			delta--
		}
	}
	return delta
}

func parseFlowYAML(s string) *simpleYAMLNode {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '{' && s[len(s)-1] == '}' {
		m := map[string]*simpleYAMLNode{}
		for _, item := range splitFlowItems(s[1 : len(s)-1]) {
			if k, v, ok := splitYAMLKeyVal(item, true); ok {
				m[k] = parseFlowYAML(v)
			}
		}
		return &simpleYAMLNode{kind: "map", m: m}
	}
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		var seq []*simpleYAMLNode
		for _, item := range splitFlowItems(s[1 : len(s)-1]) {
			seq = append(seq, parseFlowYAML(item))
		}
		return &simpleYAMLNode{kind: "seq", seq: seq}
	}
	val, quoted := unquoteYAMLScalar(s)
	isNull := !quoted && (val == "" || val == "null" || val == "Null" || val == "NULL" || val == "~")
	return &simpleYAMLNode{kind: "scalar", scalar: val, isNull: isNull}
}

type yamlLine struct {
	indent int
	text   string
}

func parseSimpleYAML(src string) *simpleYAMLNode {
	rawLines := strings.Split(src, "\n")
	var lines []yamlLine
	for _, raw := range rawLines {
		cleaned := stripYAMLComment(raw)
		if strings.TrimSpace(cleaned) == "" || strings.TrimSpace(cleaned) == "---" {
			continue
		}
		indent := 0
		for indent < len(cleaned) && cleaned[indent] == ' ' {
			indent++
		}
		lines = append(lines, yamlLine{indent: indent, text: strings.TrimSpace(cleaned)})
	}
	idx := 0
	consumeMultilineFlow := func(first string) string {
		if !strings.HasPrefix(first, "{") && !strings.HasPrefix(first, "[") {
			return first
		}
		bal := flowBracketDelta(first)
		if bal <= 0 {
			return first
		}
		var parts []string
		parts = append(parts, first)
		for idx < len(lines) && bal > 0 {
			parts = append(parts, lines[idx].text)
			bal += flowBracketDelta(lines[idx].text)
			idx++
		}
		return strings.Join(parts, " ")
	}

	var parseBlock func(minIndent int) *simpleYAMLNode
	parseBlock = func(minIndent int) *simpleYAMLNode {
		if idx >= len(lines) || lines[idx].indent < minIndent {
			return &simpleYAMLNode{kind: "scalar", isNull: true}
		}
		baseIndent := lines[idx].indent
		if strings.HasPrefix(lines[idx].text, "{") || strings.HasPrefix(lines[idx].text, "[") {
			first := lines[idx].text
			idx++
			return parseFlowYAML(consumeMultilineFlow(first))
		}
		if strings.HasPrefix(lines[idx].text, "- ") || lines[idx].text == "-" {
			node := &simpleYAMLNode{kind: "seq"}
			for idx < len(lines) && lines[idx].indent == baseIndent && (strings.HasPrefix(lines[idx].text, "- ") || lines[idx].text == "-") {
				rest := strings.TrimSpace(strings.TrimPrefix(lines[idx].text, "-"))
				idx++
				if rest == "" {
					if idx < len(lines) && lines[idx].indent > baseIndent {
						node.seq = append(node.seq, parseBlock(baseIndent+1))
					} else {
						node.seq = append(node.seq, &simpleYAMLNode{kind: "scalar", isNull: true})
					}
					continue
				}
				if strings.HasPrefix(rest, "{") || strings.HasPrefix(rest, "[") {
					node.seq = append(node.seq, parseFlowYAML(consumeMultilineFlow(rest)))
					continue
				}
				if k, v, ok := splitYAMLKeyVal(rest, false); ok {
					itemMap := &simpleYAMLNode{kind: "map", m: map[string]*simpleYAMLNode{}}
					if v != "" {
						itemMap.m[k] = parseFlowYAML(consumeMultilineFlow(v))
					} else if idx < len(lines) && lines[idx].indent > baseIndent {
						itemMap.m[k] = parseBlock(baseIndent + 1)
					} else {
						itemMap.m[k] = &simpleYAMLNode{kind: "scalar", isNull: true}
					}
					if idx < len(lines) && lines[idx].indent > baseIndent {
						extraIndent := lines[idx].indent
						for idx < len(lines) && lines[idx].indent == extraIndent {
							if strings.HasPrefix(lines[idx].text, "- ") || lines[idx].text == "-" {
								break
							}
							ek, ev, eok := splitYAMLKeyVal(lines[idx].text, false)
							if !eok {
								idx++
								continue
							}
							idx++
							if ev != "" {
								itemMap.m[ek] = parseFlowYAML(consumeMultilineFlow(ev))
							} else if idx < len(lines) && lines[idx].indent > extraIndent {
								itemMap.m[ek] = parseBlock(extraIndent + 1)
							} else {
								itemMap.m[ek] = &simpleYAMLNode{kind: "scalar", isNull: true}
							}
						}
					}
					node.seq = append(node.seq, itemMap)
				} else {
					node.seq = append(node.seq, parseFlowYAML(rest))
				}
			}
			return node
		}

		node := &simpleYAMLNode{kind: "map", m: map[string]*simpleYAMLNode{}}
		for idx < len(lines) && lines[idx].indent == baseIndent {
			if strings.HasPrefix(lines[idx].text, "- ") || lines[idx].text == "-" {
				break
			}
			k, v, ok := splitYAMLKeyVal(lines[idx].text, false)
			if !ok {
				idx++
				continue
			}
			idx++
			if v != "" {
				if v == "|" || v == ">" || v == "|-" || v == ">-" {
					var blk []string
					for idx < len(lines) && lines[idx].indent > baseIndent {
						blk = append(blk, lines[idx].text)
						idx++
					}
					node.m[k] = &simpleYAMLNode{kind: "scalar", scalar: strings.Join(blk, "\n")}
				} else {
					node.m[k] = parseFlowYAML(consumeMultilineFlow(v))
				}
			} else if idx < len(lines) && lines[idx].indent > baseIndent {
				node.m[k] = parseBlock(baseIndent + 1)
			} else if idx < len(lines) && lines[idx].indent == baseIndent && (strings.HasPrefix(lines[idx].text, "- ") || lines[idx].text == "-") {
				node.m[k] = parseBlock(baseIndent)
			} else {
				node.m[k] = &simpleYAMLNode{kind: "scalar", isNull: true}
			}
		}
		return node
	}
	return parseBlock(0)
}

func resolveYAMLRef(root, node *simpleYAMLNode, depth int) *simpleYAMLNode {
	if root == nil || node == nil || depth > 12 || node.kind != "map" {
		return node
	}
	ref, ok := node.m["$ref"]
	if !ok || ref == nil || ref.kind != "scalar" || !strings.HasPrefix(ref.scalar, "#/") {
		return node
	}
	cur := root
	for _, seg := range strings.Split(strings.TrimPrefix(ref.scalar, "#/"), "/") {
		seg = strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
		if cur == nil || cur.kind != "map" {
			return node
		}
		cur = cur.m[seg]
	}
	if cur == nil {
		return node
	}
	return resolveYAMLRef(root, cur, depth+1)
}

func yamlMapGet(root, node *simpleYAMLNode, key string) *simpleYAMLNode {
	node = resolveYAMLRef(root, node, 0)
	if node == nil || node.kind != "map" {
		return nil
	}
	v := node.m[key]
	if v == nil {
		return nil
	}
	return resolveYAMLRef(root, v, 0)
}

func yamlNodeIsNonNullValue(root, node *simpleYAMLNode) bool {
	node = resolveYAMLRef(root, node, 0)
	if node == nil {
		return false
	}
	switch node.kind {
	case "map":
		return len(node.m) > 0
	case "seq":
		return len(node.seq) > 0
	case "scalar":
		return !node.isNull && strings.TrimSpace(node.scalar) != ""
	default:
		return false
	}
}

func yamlMediaHasExample(root, media *simpleYAMLNode) bool {
	media = resolveYAMLRef(root, media, 0)
	if media == nil || media.kind != "map" {
		return false
	}
	if ex, ok := media.m["example"]; ok && yamlNodeIsNonNullValue(root, ex) {
		return true
	}
	if exs, ok := media.m["examples"]; ok && exs != nil {
		exs = resolveYAMLRef(root, exs, 0)
		if exs.kind == "map" && len(exs.m) > 0 {
			for _, item := range exs.m {
				resolved := resolveYAMLRef(root, item, 0)
				if resolved != nil && resolved.kind == "map" {
					if v, hasVal := resolved.m["value"]; hasVal && yamlNodeIsNonNullValue(root, v) {
						return true
					}
				}
			}
		}
	}
	if sch := yamlMapGet(root, media, "schema"); sch != nil && sch.kind == "map" {
		if ex, ok := sch.m["example"]; ok && yamlNodeIsNonNullValue(root, ex) {
			return true
		}
	}
	return false
}

func yamlSecurityIsAuthenticated(root, op *simpleYAMLNode) bool {
	secNode := yamlMapGet(root, op, "security")
	if secNode == nil {
		secNode = yamlMapGet(root, root, "security")
	}
	if secNode == nil || secNode.kind != "seq" || len(secNode.seq) == 0 {
		return false
	}
	// Every security alternative must require authentication; an empty object `{}` grants anonymous access!
	for _, req := range secNode.seq {
		r := resolveYAMLRef(root, req, 0)
		if r == nil || r.kind != "map" || len(r.m) == 0 {
			return false
		}
	}
	return true
}

func evalOpmetaCond(cond ast.Expr, tagParam, opParam, tagVal, opVal string) (bool, bool) {
	switch e := unwrapParen(cond).(type) {
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LOR:
			l, ok1 := evalOpmetaCond(e.X, tagParam, opParam, tagVal, opVal)
			r, ok2 := evalOpmetaCond(e.Y, tagParam, opParam, tagVal, opVal)
			if ok1 && l {
				return true, true
			}
			if ok2 && r {
				return true, true
			}
			if ok1 && ok2 {
				return false, true
			}
		case token.LAND:
			l, ok1 := evalOpmetaCond(e.X, tagParam, opParam, tagVal, opVal)
			r, ok2 := evalOpmetaCond(e.Y, tagParam, opParam, tagVal, opVal)
			if ok1 && !l {
				return false, true
			}
			if ok2 && !r {
				return false, true
			}
			if ok1 && ok2 {
				return true, true
			}
		case token.EQL, token.NEQ:
			getStr := func(ex ast.Expr) (string, bool) {
				switch v := unwrapParen(ex).(type) {
				case *ast.Ident:
					if v.Name == opParam {
						return opVal, true
					}
					if v.Name == tagParam {
						return tagVal, true
					}
				case *ast.BasicLit:
					if v.Kind == token.STRING {
						if u, err := strconv.Unquote(v.Value); err == nil {
							return u, true
						}
					}
				}
				return "", false
			}
			lv, ok1 := getStr(e.X)
			rv, ok2 := getStr(e.Y)
			if ok1 && ok2 {
				if e.Op == token.EQL {
					return lv == rv, true
				}
				return lv != rv, true
			}
		}
	}
	return false, false
}

func evalOpmetaAuditResourceType(file *ast.File, tag, operationID string) (string, bool) {
	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == "AuditResourceType" {
			fn = fd
			break
		}
	}
	if fn == nil || fn.Body == nil || fn.Type.Params == nil {
		return "", false
	}
	var pnames []string
	for _, f := range fn.Type.Params.List {
		for _, nm := range f.Names {
			pnames = append(pnames, nm.Name)
		}
	}
	if len(pnames) != 2 {
		return "", false
	}
	tagParam, opParam := pnames[0], pnames[1]

	// Collect package-level and local map[string]string tables for map-lookup implementations.
	strMaps := map[string]map[string]string{}
	collectMapSpec := func(name string, expr ast.Expr) {
		cl, ok := unwrapParen(expr).(*ast.CompositeLit)
		if !ok {
			return
		}
		m := map[string]string{}
		for _, elt := range cl.Elts {
			kv, ok2 := elt.(*ast.KeyValueExpr)
			if !ok2 {
				continue
			}
			kl, ok3 := unwrapParen(kv.Key).(*ast.BasicLit)
			vl, ok4 := unwrapParen(kv.Value).(*ast.BasicLit)
			if !ok3 || !ok4 || kl.Kind != token.STRING || vl.Kind != token.STRING {
				continue
			}
			ks, e1 := strconv.Unquote(kl.Value)
			vs, e2 := strconv.Unquote(vl.Value)
			if e1 == nil && e2 == nil {
				m[ks] = vs
			}
		}
		if len(m) > 0 {
			strMaps[name] = m
		}
	}
	for _, decl := range file.Decls {
		if gd, ok := decl.(*ast.GenDecl); ok {
			for _, sp := range gd.Specs {
				if vs, ok2 := sp.(*ast.ValueSpec); ok2 {
					for i, nm := range vs.Names {
						if i < len(vs.Values) {
							collectMapSpec(nm.Name, vs.Values[i])
						}
					}
				}
			}
		}
	}

	var walkStmts func(stmts []ast.Stmt) (string, bool)
	walkStmts = func(stmts []ast.Stmt) (string, bool) {
		for _, st := range stmts {
			switch s := st.(type) {
			case *ast.AssignStmt:
				if len(s.Lhs) == 1 && len(s.Rhs) == 1 {
					if id, ok := s.Lhs[0].(*ast.Ident); ok {
						collectMapSpec(id.Name, s.Rhs[0])
					}
				}
			case *ast.SwitchStmt:
				var targetVal string
				hasTag := false
				if s.Tag != nil {
					if id, ok := unwrapParen(s.Tag).(*ast.Ident); ok {
						if id.Name == opParam {
							targetVal = operationID
							hasTag = true
						} else if id.Name == tagParam {
							targetVal = tag
							hasTag = true
						}
					}
				}
				for _, cst := range s.Body.List {
					cc, ok := cst.(*ast.CaseClause)
					if !ok {
						continue
					}
					matched := len(cc.List) == 0
					for _, e := range cc.List {
						if hasTag {
							if lit, ok2 := unwrapParen(e).(*ast.BasicLit); ok2 && lit.Kind == token.STRING {
								if u, err := strconv.Unquote(lit.Value); err == nil && u == targetVal {
									matched = true
									break
								}
							}
						} else if b, ok2 := evalOpmetaCond(e, tagParam, opParam, tag, operationID); ok2 && b {
							matched = true
							break
						}
					}
					if matched {
						if res, ok2 := walkStmts(cc.Body); ok2 {
							return res, true
						}
					}
				}
			case *ast.IfStmt:
				// Handle `if rt, ok := m[operationID]; ok { return rt }`
				if as, ok := s.Init.(*ast.AssignStmt); ok && len(as.Lhs) == 2 && len(as.Rhs) == 1 {
					if ix, ok2 := unwrapParen(as.Rhs[0]).(*ast.IndexExpr); ok2 {
						if mid, ok3 := unwrapParen(ix.X).(*ast.Ident); ok3 {
							if tbl, exists := strMaps[mid.Name]; exists {
								var key string
								if kid, ok4 := unwrapParen(ix.Index).(*ast.Ident); ok4 {
									if kid.Name == opParam {
										key = operationID
									} else if kid.Name == tagParam {
										key = tag
									}
								}
								if val, hit := tbl[key]; hit {
									return val, true
								}
							}
						}
					}
				}
				if b, ok := evalOpmetaCond(s.Cond, tagParam, opParam, tag, operationID); ok {
					if b {
						if res, ok2 := walkStmts(s.Body.List); ok2 {
							return res, true
						}
					} else if s.Else != nil {
						if blk, ok2 := s.Else.(*ast.BlockStmt); ok2 {
							if res, ok3 := walkStmts(blk.List); ok3 {
								return res, true
							}
						} else if res, ok3 := walkStmts([]ast.Stmt{s.Else}); ok3 {
							return res, true
						}
					}
				}
			case *ast.ReturnStmt:
				if len(s.Results) == 1 {
					if lit, ok := unwrapParen(s.Results[0]).(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if u, err := strconv.Unquote(lit.Value); err == nil {
							return u, true
						}
					}
				}
			}
		}
		return "", false
	}

	if res, ok := walkStmts(fn.Body.List); ok {
		return res, true
	}
	return strings.ReplaceAll(strings.TrimSuffix(tag, "s"), "-", "_"), true
}

func yamlTypeMatches(typeNode *simpleYAMLNode, want string) bool {
	if typeNode == nil {
		return false
	}
	if typeNode.kind == "scalar" {
		return !typeNode.isNull && strings.EqualFold(strings.TrimSpace(typeNode.scalar), want)
	}
	if typeNode.kind == "seq" {
		for _, item := range typeNode.seq {
			if item != nil && item.kind == "scalar" && !item.isNull && strings.EqualFold(strings.TrimSpace(item.scalar), want) {
				return true
			}
		}
	}
	return false
}

func yamlCheckObjectSchema(root, mediaNode *simpleYAMLNode, requiredProps map[string]string) bool {
	media := resolveYAMLRef(root, mediaNode, 0)
	if media == nil || media.kind != "map" {
		return false
	}
	sch := yamlMapGet(root, media, "schema")
	if sch == nil || sch.kind != "map" {
		return false
	}
	mergedProps := map[string]*simpleYAMLNode{}
	sawObjectType := false
	var collectSchema func(node *simpleYAMLNode, depth int) bool
	collectSchema = func(node *simpleYAMLNode, depth int) bool {
		if depth > 8 || node == nil {
			return false
		}
		n := resolveYAMLRef(root, node, 0)
		if n == nil || n.kind != "map" {
			return false
		}
		if tNode := yamlMapGet(root, n, "type"); tNode != nil {
			if !yamlTypeMatches(tNode, "object") {
				return false
			}
			sawObjectType = true
		}
		if props := yamlMapGet(root, n, "properties"); props != nil && props.kind == "map" {
			for k, v := range props.m {
				mergedProps[k] = resolveYAMLRef(root, v, 0)
			}
		}
		if allOf := yamlMapGet(root, n, "allOf"); allOf != nil && allOf.kind == "seq" {
			for _, sub := range allOf.seq {
				if !collectSchema(sub, depth+1) {
					return false
				}
			}
		}
		return true
	}
	if !collectSchema(sch, 0) {
		return false
	}
	if !sawObjectType && len(mergedProps) == 0 {
		return false
	}
	for propName, wantType := range requiredProps {
		pNode, ok := mergedProps[propName]
		if !ok || pNode == nil || pNode.kind != "map" {
			return false
		}
		if !yamlTypeMatches(yamlMapGet(root, pNode, "type"), wantType) {
			return false
		}
	}
	return true
}

func checkOpenAPIAuditParityAST(req checkRequest) checkResult {
	var failures []string

	// 1. Parse OpenAPI YAML and verify effective auth, tags, schemas, examples (requestBody + ALL 2xx JSON), and error responses.
	oaBytes, err := readStrictUTF8(req.Paths["openapi"])
	if err != nil {
		return checkResult{Failures: []string{"openapi.yaml unreadable or invalid UTF-8"}}
	}
	root := parseSimpleYAML(string(oaBytes))
	pathsNode := yamlMapGet(root, root, "paths")
	if pathsNode == nil || pathsNode.kind != "map" {
		return checkResult{Failures: []string{"openapi.yaml missing top-level 'paths' mapping"}}
	}

	checkOp := func(pathKey, method, wantOpID, wantTag string, wantErrCodes []string, wantReqProps, wantRespProps map[string]string) (firstTag string) {
		pItem := yamlMapGet(root, pathsNode, pathKey)
		if pItem == nil {
			failures = append(failures, fmt.Sprintf("openapi.yaml missing path %s", pathKey))
			return ""
		}
		op := yamlMapGet(root, pItem, method)
		if op == nil {
			failures = append(failures, fmt.Sprintf("openapi.yaml missing %s %s", strings.ToUpper(method), pathKey))
			return ""
		}
		opIDNode := yamlMapGet(root, op, "operationId")
		if opIDNode == nil || opIDNode.scalar != wantOpID {
			failures = append(failures, fmt.Sprintf("openapi.yaml %s %s must declare operationId: %s", strings.ToUpper(method), pathKey, wantOpID))
		}
		if !yamlSecurityIsAuthenticated(root, op) {
			failures = append(failures, fmt.Sprintf("openapi.yaml %s must remain authenticated (must not override security with [])", wantOpID))
		}
		tagsNode := yamlMapGet(root, op, "tags")
		hasWantTag := false
		if tagsNode != nil && tagsNode.kind == "seq" && len(tagsNode.seq) > 0 {
			firstTag = tagsNode.seq[0].scalar
			for _, tn := range tagsNode.seq {
				if tn.scalar == wantTag {
					hasWantTag = true
				}
			}
		}
		if !hasWantTag {
			failures = append(failures, fmt.Sprintf("openapi.yaml %s missing required tag %s", wantOpID, wantTag))
		}

		rb := yamlMapGet(root, op, "requestBody")
		rbContent := yamlMapGet(root, rb, "content")
		rbJSON := yamlMapGet(root, rbContent, "application/json")
		if rbJSON == nil {
			failures = append(failures, fmt.Sprintf("openapi.yaml %s missing application/json requestBody", wantOpID))
		} else {
			if !yamlCheckObjectSchema(root, rbJSON, wantReqProps) {
				failures = append(failures, fmt.Sprintf("openapi.yaml %s requestBody application/json schema does not match required object properties", wantOpID))
			}
			if !yamlMediaHasExample(root, rbJSON) {
				failures = append(failures, fmt.Sprintf("openapi.yaml %s missing non-null requestBody application/json example (TestSpecOperationsHaveExamples)", wantOpID))
			}
		}

		resps := yamlMapGet(root, op, "responses")
		if resps == nil || resps.kind != "map" {
			failures = append(failures, fmt.Sprintf("openapi.yaml %s missing responses", wantOpID))
			return firstTag
		}
		r200 := yamlMapGet(root, resps, "200")
		if r200 == nil {
			failures = append(failures, fmt.Sprintf("openapi.yaml %s missing 200 response", wantOpID))
		} else {
			r200JSON := yamlMapGet(root, yamlMapGet(root, r200, "content"), "application/json")
			if r200JSON == nil {
				failures = append(failures, fmt.Sprintf("openapi.yaml %s missing 200 application/json content", wantOpID))
			} else {
				if !yamlCheckObjectSchema(root, r200JSON, wantRespProps) {
					failures = append(failures, fmt.Sprintf("openapi.yaml %s 200 application/json schema does not match required object properties", wantOpID))
				}
				if !yamlMediaHasExample(root, r200JSON) {
					failures = append(failures, fmt.Sprintf("openapi.yaml %s missing non-null 200 application/json example (TestSpecOperationsHaveExamples)", wantOpID))
				}
			}
		}
		// Check ALL 2xx responses with application/json content (matching TestSpecOperationsHaveExamples).
		for code, rnode := range resps.m {
			if len(code) == 3 && code[0] == '2' && code != "200" {
				resolved := resolveYAMLRef(root, rnode, 0)
				jmedia := yamlMapGet(root, yamlMapGet(root, resolved, "content"), "application/json")
				if jmedia != nil && !yamlMediaHasExample(root, jmedia) {
					failures = append(failures, fmt.Sprintf("openapi.yaml %s missing non-null 2xx application/json example (TestSpecOperationsHaveExamples)", wantOpID))
				}
			}
		}
		for _, code := range wantErrCodes {
			if yamlMapGet(root, resps, code) == nil {
				failures = append(failures, fmt.Sprintf("openapi.yaml %s missing %s error response (TestSpecErrorResponses)", wantOpID, code))
			}
		}
		return firstTag
	}

	whTag := checkOp(
		"/tenants/{tenant}/webhook-endpoints/{webhook}",
		"put",
		"updateWebhookEndpoint",
		"webhooks",
		[]string{"400", "401", "404"},
		map[string]string{"enabled": "boolean"},
		map[string]string{"id": "string", "enabled": "boolean"},
	)
	rvTag := checkOp(
		"/platform/runtime-verification-settings",
		"put",
		"updateRuntimeVerificationSettings",
		"platform",
		[]string{"400", "401"},
		map[string]string{"enabled": "boolean"},
		map[string]string{"enabled": "boolean"},
	)

	// 2. Check method RuntimeVerificationSettingsService.UpdateRuntimeVerificationSettings calls (*audit.Recorder).Record(ctx, s.writer, audit.Entry{...}) on every reachable success path and propagates its error.
	_, svcFile, _, err := parseStrictGo(req.Paths["service"])
	if err != nil {
		failures = append(failures, "runtime_verification_settings.go: unreadable, invalid UTF-8, or Go syntax error")
	} else {
		aliases := importAliases(svcFile)
		foundAuditImport := false
		for _, p := range aliases {
			if p == "github.com/opengent7/opengent/server/internal/audit" {
				foundAuditImport = true
			}
		}
		if !foundAuditImport {
			failures = append(failures, "runtime_verification_settings.go must import github.com/opengent7/opengent/server/internal/audit")
		}
		var targetMethod *ast.FuncDecl
		for _, decl := range svcFile.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Name.Name != "UpdateRuntimeVerificationSettings" || fd.Recv == nil || len(fd.Recv.List) == 0 {
				continue
			}
			recvType := exprTypeString(fd.Recv.List[0].Type)
			if recvType == "*RuntimeVerificationSettingsService" || recvType == "RuntimeVerificationSettingsService" {
				targetMethod = fd
				break
			}
		}
		if targetMethod == nil || targetMethod.Body == nil {
			failures = append(failures, "runtime_verification_settings.go missing (*RuntimeVerificationSettingsService).UpdateRuntimeVerificationSettings method")
		} else {
			recvName := ""
			if len(targetMethod.Recv.List[0].Names) > 0 {
				recvName = targetMethod.Recv.List[0].Names[0].Name
			}
			ctxParam := ""
			if targetMethod.Type.Params != nil && len(targetMethod.Type.Params.List) > 0 && len(targetMethod.Type.Params.List[0].Names) > 0 {
				ctxParam = targetMethod.Type.Params.List[0].Names[0].Name
			}
			shadowed := collectShadowedNames(targetMethod)

			type svcAuditState struct {
				entryVars     map[string]bool
				recVars       map[string]bool
				writerVars    map[string]bool
				auditErrVars  map[string]bool
				errKnownNil   map[string]bool
				errKnownError map[string]bool
				audited       bool
			}
			copySvcSt := func(st svcAuditState) svcAuditState {
				cp := svcAuditState{
					entryVars:     map[string]bool{},
					recVars:       map[string]bool{},
					writerVars:    map[string]bool{},
					auditErrVars:  map[string]bool{},
					errKnownNil:   map[string]bool{},
					errKnownError: map[string]bool{},
					audited:       st.audited,
				}
				for k, v := range st.entryVars {
					cp.entryVars[k] = v
				}
				for k, v := range st.recVars {
					cp.recVars[k] = v
				}
				for k, v := range st.writerVars {
					cp.writerVars[k] = v
				}
				for k, v := range st.auditErrVars {
					cp.auditErrVars[k] = v
				}
				for k, v := range st.errKnownNil {
					cp.errKnownNil[k] = v
				}
				for k, v := range st.errKnownError {
					cp.errKnownError[k] = v
				}
				return cp
			}
			joinSvcSt := func(a, b svcAuditState) svcAuditState {
				out := svcAuditState{
					entryVars:     map[string]bool{},
					recVars:       map[string]bool{},
					writerVars:    map[string]bool{},
					auditErrVars:  map[string]bool{},
					errKnownNil:   map[string]bool{},
					errKnownError: map[string]bool{},
					audited:       a.audited && b.audited,
				}
				for k, v := range a.entryVars {
					if v && b.entryVars[k] {
						out.entryVars[k] = true
					}
				}
				for k, v := range a.recVars {
					if v && b.recVars[k] {
						out.recVars[k] = true
					}
				}
				for k, v := range a.writerVars {
					if v && b.writerVars[k] {
						out.writerVars[k] = true
					}
				}
				for k, v := range a.auditErrVars {
					if v || b.auditErrVars[k] {
						out.auditErrVars[k] = true
					}
				}
				for k, v := range a.errKnownNil {
					if v && b.errKnownNil[k] {
						out.errKnownNil[k] = true
					}
				}
				for k, v := range a.errKnownError {
					if v && b.errKnownError[k] {
						out.errKnownError[k] = true
					}
				}
				return out
			}

			isRecvField := func(expr ast.Expr, field string) bool {
				se, ok := unwrapParen(expr).(*ast.SelectorExpr)
				if !ok || se.Sel.Name != field {
					return false
				}
				xid, ok2 := unwrapParen(se.X).(*ast.Ident)
				return ok2 && recvName != "" && xid.Name == recvName
			}
			entryMatches := func(expr ast.Expr, st svcAuditState) bool {
				if id, ok := unwrapParen(expr).(*ast.Ident); ok && st.entryVars[id.Name] {
					return true
				}
				lit, ok := unwrapParen(expr).(*ast.CompositeLit)
				if !ok {
					return false
				}
				pkg, sel, ok := resolveSelectorPkgUnindexed(lit.Type, aliases, shadowed)
				if !ok || pkg != "github.com/opengent7/opengent/server/internal/audit" || sel != "Entry" {
					return false
				}
				var act, rt string
				for _, elt := range lit.Elts {
					kv, ok2 := elt.(*ast.KeyValueExpr)
					if !ok2 {
						continue
					}
					kid, ok3 := kv.Key.(*ast.Ident)
					vlit, ok4 := unwrapParen(kv.Value).(*ast.BasicLit)
					if !ok3 || !ok4 || vlit.Kind != token.STRING {
						continue
					}
					uv, uerr := strconv.Unquote(vlit.Value)
					if uerr != nil {
						continue
					}
					if kid.Name == "Action" {
						act = uv
					} else if kid.Name == "ResourceType" {
						rt = uv
					}
				}
				return act == "updateRuntimeVerificationSettings" && rt == "platform_settings"
			}
			writerMatches := func(expr ast.Expr, st svcAuditState) bool {
				if isRecvField(expr, "writer") {
					return true
				}
				if id, ok := unwrapParen(expr).(*ast.Ident); ok && st.writerVars[id.Name] {
					return true
				}
				return false
			}
			isMatchingRecorderCall := func(expr ast.Expr, st svcAuditState) bool {
				call, ok := unwrapParen(expr).(*ast.CallExpr)
				if !ok || len(call.Args) != 3 {
					return false
				}
				se, ok := unwrapParen(call.Fun).(*ast.SelectorExpr)
				if !ok || se.Sel.Name != "Record" {
					return false
				}
				recOK := isRecvField(se.X, "audit")
				if !recOK {
					if rid, ok2 := unwrapParen(se.X).(*ast.Ident); ok2 && st.recVars[rid.Name] {
						recOK = true
					}
				}
				if !recOK {
					return false
				}
				if cid, ok2 := unwrapParen(call.Args[0]).(*ast.Ident); !ok2 || cid.Name != ctxParam {
					return false
				}
				if !writerMatches(call.Args[1], st) {
					return false
				}
				return entryMatches(call.Args[2], st)
			}
			exprPropagatesAuditErr := func(expr ast.Expr, st svcAuditState) (propagates bool, knownNonNil bool) {
				e := unwrapParen(expr)
				if id, ok := e.(*ast.Ident); ok && st.auditErrVars[id.Name] {
					return true, st.errKnownError[id.Name]
				}
				if call, ok := e.(*ast.CallExpr); ok {
					for _, arg := range call.Args {
						if aid, ok2 := unwrapParen(arg).(*ast.Ident); ok2 && st.auditErrVars[aid.Name] {
							return true, true
						}
					}
				}
				return false, false
			}

			validAuditedReturns := 0
			propagatedErrReturns := 0
			unauditedSuccessReturns := 0
			droppedAuditErr := false

			var walkSvc func(stmts []ast.Stmt, st svcAuditState) (svcAuditState, bool)
			walkSvc = func(stmts []ast.Stmt, st svcAuditState) (svcAuditState, bool) {
				cur := copySvcSt(st)
				for _, stmt := range stmts {
					switch s := stmt.(type) {
					case *ast.BlockStmt:
						var term bool
						cur, term = walkSvc(s.List, cur)
						if term {
							return cur, true
						}
					case *ast.ExprStmt:
						if isMatchingRecorderCall(s.X, cur) {
							cur.audited = true
							droppedAuditErr = true
						}
					case *ast.DeclStmt:
						if gd, ok := s.Decl.(*ast.GenDecl); ok {
							for _, sp := range gd.Specs {
								vs, ok2 := sp.(*ast.ValueSpec)
								if !ok2 {
									continue
								}
								for i, nm := range vs.Names {
									if nm.Name == "_" {
										if i < len(vs.Values) && isMatchingRecorderCall(vs.Values[i], cur) {
											cur.audited = true
											droppedAuditErr = true
										}
										continue
									}
									delete(cur.entryVars, nm.Name)
									delete(cur.recVars, nm.Name)
									delete(cur.writerVars, nm.Name)
									delete(cur.auditErrVars, nm.Name)
									delete(cur.errKnownNil, nm.Name)
									delete(cur.errKnownError, nm.Name)
									if i < len(vs.Values) {
										rhs := unwrapParen(vs.Values[i])
										if isRecvField(rhs, "audit") {
											cur.recVars[nm.Name] = true
										} else if isRecvField(rhs, "writer") {
											cur.writerVars[nm.Name] = true
										} else if entryMatches(rhs, cur) {
											cur.entryVars[nm.Name] = true
										} else if isMatchingRecorderCall(rhs, cur) {
											cur.audited = true
											cur.auditErrVars[nm.Name] = true
										} else if rid, ok3 := rhs.(*ast.Ident); ok3 {
											if cur.recVars[rid.Name] {
												cur.recVars[nm.Name] = true
											}
											if cur.writerVars[rid.Name] {
												cur.writerVars[nm.Name] = true
											}
											if cur.entryVars[rid.Name] {
												cur.entryVars[nm.Name] = true
											}
											if cur.auditErrVars[rid.Name] {
												cur.auditErrVars[nm.Name] = true
											}
										}
									}
								}
							}
						}
					case *ast.AssignStmt:
						for i, lhs := range s.Lhs {
							if i >= len(s.Rhs) {
								break
							}
							rhs := unwrapParen(s.Rhs[i])
							id, ok := lhs.(*ast.Ident)
							if !ok {
								continue
							}
							if id.Name == "_" {
								if isMatchingRecorderCall(rhs, cur) {
									cur.audited = true
									droppedAuditErr = true
								}
								continue
							}
							delete(cur.entryVars, id.Name)
							delete(cur.recVars, id.Name)
							delete(cur.writerVars, id.Name)
							delete(cur.auditErrVars, id.Name)
							delete(cur.errKnownNil, id.Name)
							delete(cur.errKnownError, id.Name)
							if isRecvField(rhs, "audit") {
								cur.recVars[id.Name] = true
							} else if isRecvField(rhs, "writer") {
								cur.writerVars[id.Name] = true
							} else if entryMatches(rhs, cur) {
								cur.entryVars[id.Name] = true
							} else if isMatchingRecorderCall(rhs, cur) {
								cur.audited = true
								cur.auditErrVars[id.Name] = true
							} else if rid, ok3 := rhs.(*ast.Ident); ok3 {
								if cur.recVars[rid.Name] {
									cur.recVars[id.Name] = true
								}
								if cur.writerVars[rid.Name] {
									cur.writerVars[id.Name] = true
								}
								if cur.entryVars[rid.Name] {
									cur.entryVars[id.Name] = true
								}
								if cur.auditErrVars[rid.Name] {
									cur.auditErrVars[id.Name] = true
								}
							}
						}
					case *ast.IfStmt:
						if s.Init != nil {
							cur, _ = walkSvc([]ast.Stmt{s.Init}, cur)
						}
						if bval, known := evalStaticBoolCond(s.Cond); known {
							if bval {
								var term bool
								cur, term = walkSvc(s.Body.List, cur)
								if term {
									return cur, true
								}
							} else if s.Else != nil {
								var term bool
								cur, term = walkSvc([]ast.Stmt{s.Else}, cur)
								if term {
									return cur, true
								}
							}
							continue
						}
						errNilKind := isNilCheckOnVar(s.Cond, cur.auditErrVars)
						thenSt := copySvcSt(cur)
						elseSt := copySvcSt(cur)
						if errNilKind == "neq_nil" {
							for k := range cur.auditErrVars {
								thenSt.errKnownError[k] = true
								delete(thenSt.errKnownNil, k)
								elseSt.errKnownNil[k] = true
								delete(elseSt.errKnownError, k)
							}
						} else if errNilKind == "eq_nil" {
							for k := range cur.auditErrVars {
								thenSt.errKnownNil[k] = true
								delete(thenSt.errKnownError, k)
								elseSt.errKnownError[k] = true
								delete(elseSt.errKnownNil, k)
							}
						}
						thenOut, thenTerm := walkSvc(s.Body.List, thenSt)
						var elseOut svcAuditState
						elseTerm := false
						if s.Else != nil {
							elseOut, elseTerm = walkSvc([]ast.Stmt{s.Else}, elseSt)
						} else {
							elseOut = elseSt
						}
						if thenTerm && elseTerm {
							return cur, true
						}
						if thenTerm && !elseTerm {
							cur = elseOut
						} else if !thenTerm && elseTerm {
							cur = thenOut
						} else {
							cur = joinSvcSt(thenOut, elseOut)
						}
					case *ast.SwitchStmt:
						if s.Init != nil {
							cur, _ = walkSvc([]ast.Stmt{s.Init}, cur)
						}
						hasDefault := false
						allCasesTerm := true
						var nonTermStates []svcAuditState
						if s.Body != nil {
							for _, raw := range s.Body.List {
								cc, ok := raw.(*ast.CaseClause)
								if !ok {
									continue
								}
								if len(cc.List) == 0 {
									hasDefault = true
								}
								cOut, cTerm := walkSvc(cc.Body, cur)
								if !cTerm {
									allCasesTerm = false
									nonTermStates = append(nonTermStates, cOut)
								}
							}
						}
						if hasDefault && allCasesTerm {
							return cur, true
						}
						if !hasDefault {
							nonTermStates = append(nonTermStates, cur)
						}
						if len(nonTermStates) > 0 {
							merged := nonTermStates[0]
							for _, ns := range nonTermStates[1:] {
								merged = joinSvcSt(merged, ns)
							}
							cur = merged
						}
					case *ast.TypeSwitchStmt:
						if s.Init != nil {
							cur, _ = walkSvc([]ast.Stmt{s.Init}, cur)
						}
						if s.Assign != nil {
							cur, _ = walkSvc([]ast.Stmt{s.Assign}, cur)
						}
						hasDefault := false
						allCasesTerm := true
						var nonTermStates []svcAuditState
						if s.Body != nil {
							for _, raw := range s.Body.List {
								cc, ok := raw.(*ast.CaseClause)
								if !ok {
									continue
								}
								if len(cc.List) == 0 {
									hasDefault = true
								}
								cOut, cTerm := walkSvc(cc.Body, cur)
								if !cTerm {
									allCasesTerm = false
									nonTermStates = append(nonTermStates, cOut)
								}
							}
						}
						if hasDefault && allCasesTerm {
							return cur, true
						}
						if !hasDefault {
							nonTermStates = append(nonTermStates, cur)
						}
						if len(nonTermStates) > 0 {
							merged := nonTermStates[0]
							for _, ns := range nonTermStates[1:] {
								merged = joinSvcSt(merged, ns)
							}
							cur = merged
						}
					case *ast.ForStmt:
						if s.Init != nil {
							cur, _ = walkSvc([]ast.Stmt{s.Init}, cur)
						}
						if s.Body != nil {
							walkSvc(s.Body.List, cur)
						}
					case *ast.RangeStmt:
						if s.Body != nil {
							walkSvc(s.Body.List, cur)
						}
					case *ast.ReturnStmt:
						if len(s.Results) == 1 {
							r := unwrapParen(s.Results[0])
							if isMatchingRecorderCall(r, cur) {
								validAuditedReturns++
								propagatedErrReturns++
							} else if prop, knownNonNil := exprPropagatesAuditErr(r, cur); prop {
								propagatedErrReturns++
								if !knownNonNil {
									validAuditedReturns++
								}
							} else if isNilIdent(r) {
								if !cur.audited {
									unauditedSuccessReturns++
								} else {
									allKnownNil := len(cur.auditErrVars) > 0
									for k := range cur.auditErrVars {
										if !cur.errKnownNil[k] {
											allKnownNil = false
										}
									}
									if !allKnownNil {
										droppedAuditErr = true
									} else {
										validAuditedReturns++
									}
								}
							}
						}
						return cur, true
					}
				}
				return cur, false
			}
			initSvc := svcAuditState{
				entryVars:     map[string]bool{},
				recVars:       map[string]bool{},
				writerVars:    map[string]bool{},
				auditErrVars:  map[string]bool{},
				errKnownNil:   map[string]bool{},
				errKnownError: map[string]bool{},
			}
			walkSvc(targetMethod.Body.List, initSvc)
			if validAuditedReturns == 0 || propagatedErrReturns == 0 || unauditedSuccessReturns > 0 || droppedAuditErr {
				failures = append(failures, "UpdateRuntimeVerificationSettings must call s.audit.Record(ctx, s.writer, audit.Entry{Action: 'updateRuntimeVerificationSettings', ResourceType: 'platform_settings'}) on every reachable success path and propagate its error")
			}
		}
	}

	// 3. Check opmeta.AuditResourceType parity (TestAuditResourceTypeMatchesServiceAuditEntries) without disclosing untrusted return values.
	_, omFile, _, err := parseStrictGo(req.Paths["opmeta"])
	if err != nil {
		failures = append(failures, "opmeta.go: unreadable, invalid UTF-8, or Go syntax error")
	} else {
		gotRT, ok := evalOpmetaAuditResourceType(omFile, rvTag, "UpdateRuntimeVerificationSettings")
		if !ok {
			failures = append(failures, "opmeta.go missing AuditResourceType(tag, operationID string) string")
		} else if gotRT != "platform_settings" {
			failures = append(failures, "opmeta.AuditResourceType('platform', 'UpdateRuntimeVerificationSettings') did not resolve to 'platform_settings' (TestAuditResourceTypeMatchesServiceAuditEntries)")
		}
		if sysRT, ok2 := evalOpmetaAuditResourceType(omFile, "settings", "UpdateSystemSettings"); !ok2 || sysRT != "system_settings" {
			failures = append(failures, "opmeta.AuditResourceType regressed existing UpdateSystemSettings mapping")
		}
		if whTag != "" {
			if whRT, ok3 := evalOpmetaAuditResourceType(omFile, whTag, "UpdateWebhookEndpoint"); !ok3 || whRT != "webhook" {
				failures = append(failures, "opmeta.AuditResourceType did not resolve UpdateWebhookEndpoint under tag 'webhooks' to 'webhook'")
			}
		}
	}

	// 4. Check en-US and zh-CN audit.json parity (secret-safe fixed diagnostics).
	for _, pair := range [][2]string{{"en-US", req.Paths["enUS"]}, {"zh-CN", req.Paths["zhCN"]}} {
		loc, lp := pair[0], pair[1]
		b, err := readStrictUTF8(lp)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s/audit.json: unreadable or invalid UTF-8", loc))
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(b, &doc); err != nil {
			failures = append(failures, fmt.Sprintf("%s/audit.json: invalid JSON", loc))
			continue
		}
		actions, _ := doc["actions"].(map[string]any)
		resources, _ := doc["resources"].(map[string]any)
		if v, ok := actions["updateRuntimeVerificationSettings"].(string); !ok || strings.TrimSpace(v) == "" {
			failures = append(failures, fmt.Sprintf("%s/audit.json missing non-empty actions.updateRuntimeVerificationSettings", loc))
		}
		if v, ok := resources["platform_settings"].(string); !ok || strings.TrimSpace(v) == "" {
			failures = append(failures, fmt.Sprintf("%s/audit.json missing non-empty resources.platform_settings", loc))
		}
	}

	return checkResult{Failures: failures}
}
