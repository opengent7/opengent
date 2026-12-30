package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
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
		return checkResult{Failures: []string{fmt.Sprintf("parse export.go: %v", err)}}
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
			failures = append(failures, fmt.Sprintf("NewTestTenantID must use parameter %q in its returned value", paramName))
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
		return checkResult{Failures: []string{fmt.Sprintf("parse config.go: %v", err)}}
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
								failures = append(failures, fmt.Sprintf("%s.Lifecycle.FastPollInterval = 0 executed before load() or on unloaded variable", recv))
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
							failures = append(failures, fmt.Sprintf("success return of %s occurs without calling load()", cfgVar))
						} else if !cur.clearedVars[cfgVar] {
							failures = append(failures, fmt.Sprintf("success return of %s does not guarantee %s.Lifecycle.FastPollInterval == 0 after load()", cfgVar, cfgVar))
						}
					}
				case errClassUnknown:
					// Could return nil error at runtime, so still require cleared if returning a loaded cfg,
					// but do NOT count an opaque error return as a confirmed success return.
					if cfgVar != "" && cur.loadedVars[cfgVar] && !cur.clearedVars[cfgVar] {
						failures = append(failures, fmt.Sprintf("return of %s with indeterminate error does not guarantee %s.Lifecycle.FastPollInterval == 0 after load()", cfgVar, cfgVar))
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
