package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: gensdk <openapi.yaml> <sdk/go dir>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "gensdk:", err)
		os.Exit(1)
	}
}

type spec struct {
	Paths      map[string]map[string]yaml.Node `yaml:"paths"`
	order      []string
	Components struct {
		Schemas struct {
			ErrorCode struct {
				Enum []string `yaml:"enum"`
			} `yaml:"ErrorCode"`
		} `yaml:"schemas"`
	} `yaml:"components"`
}

func (s spec) op(path, method string) (specOp, bool) {
	n, ok := s.Paths[path][method]
	if !ok {
		return specOp{}, false
	}
	var op specOp
	if err := n.Decode(&op); err != nil {
		return specOp{}, false
	}
	return op, true
}

type specOp struct {
	OperationID string                  `yaml:"operationId"`
	Parameters  []specParam             `yaml:"parameters"`
	Tags        []string                `yaml:"tags"`
	Responses   map[string]specResponse `yaml:"responses"`
}

type specParam struct {
	Ref string `yaml:"$ref"`
}

const idempotencyKeyRef = "#/components/parameters/IdempotencyKey"

func (s spec) idempotent(path string, op specOp) bool {
	params := op.Parameters
	if n, ok := s.Paths[path]["parameters"]; ok {
		var shared []specParam
		if err := n.Decode(&shared); err == nil {
			params = append(params, shared...)
		}
	}
	for _, p := range params {
		if p.Ref == idempotencyKeyRef {
			return true
		}
	}
	return false
}

type specResponse struct {
	Ref     string         `yaml:"$ref"`
	Content map[string]any `yaml:"content"`
}

type operation struct {
	ns, name, method, path, operationID string
	idempotent                          bool
}

var methods = []string{"get", "post", "put", "patch", "delete"}

func pascal(s string) string {
	var b strings.Builder
	for _, w := range regexp.MustCompile(`[-_]`).Split(s, -1) {
		if w != "" {
			b.WriteString(strings.ToUpper(w[:1]) + w[1:])
		}
	}
	return b.String()
}

func singular(w string) string {
	switch {
	case strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case regexp.MustCompile(`(ss|x)es$`).MatchString(w):
		return w[:len(w)-2]
	}
	return strings.TrimSuffix(w, "s")
}

func operations(s spec) []operation {
	paths := s.order
	byNS := map[string]map[string]operation{}
	for _, path := range paths {
		for _, method := range methods {
			op, ok := s.op(path, method)
			if !ok {
				continue
			}
			if !jsonSuccess(op) {
				continue
			}
			tag := "default"
			if len(op.Tags) > 0 {
				tag = op.Tags[0]
			}
			plural := pascal(tag)
			name := pascal(op.OperationID)
			for _, noun := range []string{plural, pascal(singular(tag))} {
				loc := regexp.MustCompile(regexp.QuoteMeta(noun) + `([A-Z]|$)`).FindStringIndex(name)
				if loc != nil && loc[0] > 0 {
					if n := name[:loc[0]] + name[loc[0]+len(noun):]; n != "" {
						name = n
					}
					break
				}
			}
			if byNS[plural] == nil {
				byNS[plural] = map[string]operation{}
			}
			ms := byNS[plural]
			if prev, dup := ms[name]; dup {
				delete(ms, name)
				prev.name = pascal(prev.operationID)
				ms[prev.name] = prev
				name = pascal(op.OperationID)
			}
			ms[name] = operation{ns: plural, name: name, method: method, path: path, operationID: op.OperationID}
		}
	}
	var out []operation
	for _, ms := range byNS {
		for _, o := range ms {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ns != out[j].ns {
			return out[i].ns < out[j].ns
		}
		return out[i].name < out[j].name
	})
	return out
}

func jsonSuccess(op specOp) bool {
	codes := make([]string, 0, len(op.Responses))
	for c := range op.Responses {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	for _, c := range codes {
		if !strings.HasPrefix(c, "2") {
			continue
		}
		r := op.Responses[c]
		if r.Content == nil {
			return true
		}
		_, ok := r.Content["application/json"]
		return ok
	}
	return false
}

type genClient struct {
	fset       *token.FileSet
	types      map[string]bool
	imports    map[string]string
	methods    map[string]*ast.FuncType
	rawMethods map[string]*ast.FuncType
	structs    map[string]*ast.StructType
}

func loadClient(path string) (*genClient, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	g := &genClient{
		fset:       fset,
		types:      map[string]bool{},
		imports:    map[string]string{},
		methods:    map[string]*ast.FuncType{},
		rawMethods: map[string]*ast.FuncType{},
		structs:    map[string]*ast.StructType{},
	}
	for _, imp := range f.Imports {
		p := strings.Trim(imp.Path.Value, `"`)
		name := filepath.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		g.imports[name] = p
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				if ts, ok := sp.(*ast.TypeSpec); ok {
					g.types[ts.Name.Name] = true
					if st, ok := ts.Type.(*ast.StructType); ok {
						g.structs[ts.Name.Name] = st
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil || len(d.Recv.List) != 1 {
				continue
			}
			if star, ok := d.Recv.List[0].Type.(*ast.StarExpr); ok {
				if id, ok := star.X.(*ast.Ident); ok {
					switch id.Name {
					case "ClientWithResponses":
						g.methods[d.Name.Name] = d.Type
					case "Client":
						g.rawMethods[d.Name.Name] = d.Type
					}
				}
			}
		}
	}
	return g, nil
}

func (g *genClient) qualify(e ast.Expr, used map[string]bool) ast.Expr {
	switch t := e.(type) {
	case *ast.Ident:
		if g.types[t.Name] {
			used["gen"] = true
			return &ast.SelectorExpr{X: ast.NewIdent("gen"), Sel: ast.NewIdent(t.Name)}
		}
		return t
	case *ast.StarExpr:
		return &ast.StarExpr{X: g.qualify(t.X, used)}
	case *ast.ArrayType:
		return &ast.ArrayType{Len: t.Len, Elt: g.qualify(t.Elt, used)}
	case *ast.MapType:
		return &ast.MapType{Key: g.qualify(t.Key, used), Value: g.qualify(t.Value, used)}
	case *ast.Ellipsis:
		return &ast.Ellipsis{Elt: g.qualify(t.Elt, used)}
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			used[id.Name] = true
		}
		return t
	case *ast.StructType:
		fields := &ast.FieldList{}
		for _, f := range t.Fields.List {
			fields.List = append(fields.List, &ast.Field{Names: f.Names, Type: g.qualify(f.Type, used), Tag: f.Tag})
		}
		return &ast.StructType{Fields: fields}
	}
	return e
}

func (g *genClient) headerOnly(name string) bool {
	st := g.structs[name]
	if st == nil {
		return false
	}
	for _, f := range st.Fields.List {
		for _, n := range f.Names {
			if n.Name != "XOpenGentTenant" && n.Name != "IdempotencyKey" {
				return false
			}
		}
	}
	return true
}

func (g *genClient) expr(e ast.Expr) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, token.NewFileSet(), e)
	return b.String()
}

func run(specPath, dir string) error {
	raw, err := os.ReadFile(specPath) //nolint:gosec // 构建工具，路径参数来自 Makefile
	if err != nil {
		return err
	}
	var s spec
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return fmt.Errorf("parse %s: %w", specPath, err)
	}
	var doc struct {
		Paths yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	for i := 0; i < len(doc.Paths.Content); i += 2 {
		s.order = append(s.order, doc.Paths.Content[i].Value)
	}
	if err := splitExtendedClientInterfaces(filepath.Join(dir, "gen")); err != nil {
		return err
	}
	g, err := loadClient(filepath.Join(dir, "gen", "client.gen.go"))
	if err != nil {
		return err
	}
	ops := operations(s)
	used := map[string]bool{"context": true}
	var body bytes.Buffer
	byNS := map[string][]operation{}
	var nsOrder []string
	for _, o := range ops {
		if _, ok := byNS[o.ns]; !ok {
			nsOrder = append(nsOrder, o.ns)
		}
		byNS[o.ns] = append(byNS[o.ns], o)
	}

	body.WriteString("// resources 是按 OpenAPI tag 分组的资源命名空间，嵌入 Client。\ntype resources struct {\n")
	for _, ns := range nsOrder {
		fmt.Fprintf(&body, "\t%s *%sResource\n", ns, ns)
	}
	body.WriteString("}\n\nfunc newResources(c *Client) resources {\n\treturn resources{\n")
	for _, ns := range nsOrder {
		fmt.Fprintf(&body, "\t\t%s: &%sResource{c: c},\n", ns, ns)
	}
	body.WriteString("\t}\n}\n\n")

	for _, ns := range nsOrder {
		fmt.Fprintf(&body, "// %sResource 是 %s 命名空间的接口。\ntype %sResource struct{ c *Client }\n\n", ns, ns, ns)
		for _, o := range byNS[ns] {
			if err := g.writeMethod(&body, o, used); err != nil {
				return err
			}
		}
	}

	body.WriteString("// operationTable 是 operationId 到 HTTP 方法与路径模板的映射（契约测试与 Client.Do 使用）。\nvar operationTable = map[string]struct {\n\tMethod, Path string\n\t// Idempotent 表示契约为该操作声明了 Idempotency-Key。\n\tIdempotent bool\n}{\n")
	var all []operation
	for path, item := range s.Paths {
		for _, m := range methods {
			if _, ok := item[m]; ok {
				op, _ := s.op(path, m)
				all = append(all, operation{method: strings.ToUpper(m), path: path, operationID: op.OperationID, idempotent: s.idempotent(path, op)})
			}
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].operationID < all[j].operationID })
	for _, o := range all {
		fmt.Fprintf(&body, "\t%q: {%q, %q, %t},\n", o.operationID, o.method, o.path, o.idempotent)
	}
	body.WriteString("}\n")

	var out bytes.Buffer
	out.WriteString("// Code generated by server/internal/tools/gensdk from server/api/openapi.yaml. DO NOT EDIT.\n\npackage opengent\n\nimport (\n")
	names := make([]string, 0, len(used))
	for n := range used {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		switch n {
		case "context":
			out.WriteString("\t\"context\"\n")
		case "gen":
			out.WriteString("\t\"github.com/opengent7/opengent/sdk/go/gen\"\n")
		default:
			p, ok := g.imports[n]
			if !ok {
				return fmt.Errorf("unknown package %s", n)
			}
			if filepath.Base(p) == n {
				fmt.Fprintf(&out, "\t%q\n", p)
			} else {
				fmt.Fprintf(&out, "\t%s %q\n", n, p)
			}
		}
	}
	out.WriteString(")\n\n")
	out.Write(body.Bytes())
	src, err := format.Source(out.Bytes())
	if err != nil {
		return fmt.Errorf("format: %w\n%s", err, out.String())
	}
	if err := os.WriteFile(filepath.Join(dir, "resources.gen.go"), src, 0o644); err != nil { //nolint:gosec // 生成的源码
		return err
	}
	return writeErrorCodes(dir, s.Components.Schemas.ErrorCode.Enum)
}

var compatOptionalParamsOps = map[string]bool{
	"getInstanceContentAccess": true,
	"createGatewayTicket":      true,
	"createMcpConnection":      true,
	"openInstanceIde":          true,
	"openInstancePreview":      true,
	"connectInstance":          true,
	"connectBreakGlassGrant":   true,
}

func (g *genClient) writeMethod(w *bytes.Buffer, o operation, used map[string]bool) error {
	if compatOptionalParamsOps[o.operationID] {
		if err := g.writeMethodVariant(w, o, o.name, true, used); err != nil {
			return err
		}
		return g.writeMethodVariant(w, o, o.name+"WithOptions", false, used)
	}
	return g.writeMethodVariant(w, o, o.name, false, used)
}

func (g *genClient) writeMethodVariant(w *bytes.Buffer, o operation, methodName string, omitParams bool, used map[string]bool) error {
	base := pascal(o.operationID)
	ft, ok := g.methods[base+"WithResponse"]
	if !ok {
		if _, ok := g.methods[base+"WithBodyWithResponse"]; ok {
			return nil
		}
		return fmt.Errorf("client method %sWithResponse not found", base)
	}
	var params, args []string
	for _, f := range ft.Params.List {
		if star, ok := f.Type.(*ast.StarExpr); ok && len(f.Names) == 1 && f.Names[0].Name == "params" {
			if id, ok := star.X.(*ast.Ident); ok && (omitParams || g.headerOnly(id.Name)) {
				args = append(args, "nil")
				continue
			}
		}
		typ := g.expr(g.qualify(f.Type, used))
		for _, n := range f.Names {
			params = append(params, n.Name+" "+typ)
			if _, ell := f.Type.(*ast.Ellipsis); ell {
				args = append(args, n.Name+"...")
			} else {
				args = append(args, n.Name)
			}
		}
	}
	st := g.structs[base+"Resp"]
	if st == nil {
		return fmt.Errorf("response type %sResp not found", base)
	}
	type jsonField struct {
		name string
		typ  ast.Expr
	}
	var fields []jsonField
	for _, f := range st.Fields.List {
		for _, n := range f.Names {
			if strings.HasPrefix(n.Name, "JSON2") {
				fields = append(fields, jsonField{name: n.Name, typ: f.Type})
			}
		}
	}
	sort.Slice(fields, func(i, j int) bool { return fields[i].name < fields[j].name })
	if _, ok := g.rawMethods[base]; !ok {
		return fmt.Errorf("raw client method %s not found", base)
	}
	fmt.Fprintf(w, "// %s 调用 %s（%s %s）。\n", methodName, o.operationID, strings.ToUpper(o.method), o.path)
	call := fmt.Sprintf("r.c.raw.%s(%s)", base, strings.Join(args, ", "))
	if len(fields) == 0 {
		fmt.Fprintf(w, "func (r *%sResource) %s(%s) error {\n\treturn doNoContent(%s)\n}\n\n",
			o.ns, methodName, strings.Join(params, ", "), call)
		return nil
	}
	rt := g.expr(g.qualify(fields[0].typ, used))
	if star, ok := fields[0].typ.(*ast.StarExpr); ok {
		if _, isStruct := star.X.(*ast.StructType); isStruct {
			fmt.Fprintf(w, "func (r *%sResource) %s(%s) (out %s, err error) {\n\tresp, err := %s\n\treturn doJSONFor(out, resp, err)\n}\n\n",
				o.ns, methodName, strings.Join(params, ", "), rt, call)
			return nil
		}
		elem := g.expr(g.qualify(star.X, used))
		fmt.Fprintf(w, "func (r *%sResource) %s(%s) (%s, error) {\n\treturn doJSON[%s](%s)\n}\n\n",
			o.ns, methodName, strings.Join(params, ", "), rt, elem, call)
		return nil
	}
	return fmt.Errorf("response field %s.%s has non-pointer type %s", base+"Resp", fields[0].name, rt)
}

func writeErrorCodes(dir string, codes []string) error {
	var b bytes.Buffer
	b.WriteString("// Code generated by server/internal/tools/gensdk from server/api/openapi.yaml. DO NOT EDIT.\n\npackage opengent\n\n")
	b.WriteString("// 已知的错误码（OpenAPI ErrorCode）。服务端可能返回更新版本新增的错误码，因此 APIError.Code 是 string。\nconst (\n")
	for _, c := range codes {
		fmt.Fprintf(&b, "\tCode%s = %q\n", pascal(strings.ToLower(c)), c)
	}
	b.WriteString(")\n")
	src, err := format.Source(b.Bytes())
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "errorcodes.gen.go"), src, 0o644) //nolint:gosec // 生成的源码
}
