package config

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// updateReference 重新生成 REFERENCE.md：go test ./internal/config -run TestReference -update（make gen 会执行）。
var updateReference = flag.Bool("update", false, "rewrite REFERENCE.md")

const referenceFile = "REFERENCE.md"

// TestReference 从配置结构、默认值与入口读取环境变量的代码生成配置参考，保证文档与代码一致。
func TestReference(t *testing.T) {
	got, err := renderReference()
	if err != nil {
		t.Fatal(err)
	}
	// 每个配置项都要有说明：新增字段时写字段注释（或在类型注释中以"<字段名>（"提到它）。
	for line := range strings.SplitSeq(string(got), "\n") {
		if strings.HasPrefix(line, "| `") && strings.HasSuffix(line, "|  |") {
			t.Errorf("setting has no description, add a field comment: %s", line)
		}
	}
	if *updateReference {
		if err := os.WriteFile(referenceFile, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(referenceFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is stale: run go test ./internal/config -run TestReference -update (or make gen)", referenceFile)
	}
}

// fieldDocs 返回 "类型.字段" → 字段注释的第一句；字段没有注释时取类型注释中提到该字段的那一句。
func fieldDocs(files []*ast.File) map[string]string {
	docs := map[string]string{}
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts := spec.(*ast.TypeSpec)
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				typeDoc := ts.Doc.Text()
				if typeDoc == "" && len(gd.Specs) == 1 {
					typeDoc = gd.Doc.Text()
				}
				structDocs(ts.Name.Name, typeDoc, st, docs)
			}
		}
	}
	return docs
}

func structDocs(typeName, typeDoc string, st *ast.StructType, docs map[string]string) {
	// 一段注释常常同时说明紧随其后的几个字段（"A / B 是……"）：没有注释的字段沿用上一段提到它的注释。
	last := ""
	for _, field := range st.Fields.List {
		doc := field.Doc.Text()
		if doc == "" {
			doc = field.Comment.Text()
		}
		for _, name := range field.Names {
			d := firstSentence(doc)
			if d == "" && strings.Contains(last, name.Name) {
				d = firstSentence(last)
			}
			if d == "" {
				d = sentenceMentioning(typeDoc, name.Name)
			}
			docs[typeName+"."+name.Name] = d
		}
		if doc != "" {
			last = doc
		}
	}
}

// sentenceMentioning 返回 doc 中第一个以"<字段名>（"或"<字段名> "提到该字段的句子。
func sentenceMentioning(doc, field string) string {
	for _, sent := range strings.SplitAfter(firstSentenceJoin(doc), "。") {
		if strings.Contains(sent, field+"（") || strings.Contains(sent, field+" ") {
			return strings.ReplaceAll(strings.TrimSpace(sent), "|", `\|`)
		}
	}
	return ""
}

func firstSentence(s string) string {
	s = firstSentenceJoin(s)
	if i := strings.Index(s, "。"); i >= 0 {
		s = s[:i+len("。")]
	}
	return strings.ReplaceAll(s, "|", `\|`)
}

// firstSentenceJoin 把多行注释合并为一行：中文与全角标点后的折行处不加空格，其余按空白合并。
func firstSentenceJoin(s string) string {
	var sb strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		prev := lastRune(sb.String())
		joinTight := wide(prev) && (wide(firstRune(line)) || unicode.IsPunct(prev))
		if sb.Len() > 0 && !joinTight {
			sb.WriteByte(' ')
		}
		sb.WriteString(line)
	}
	return sb.String()
}

func wide(r rune) bool { return r > unicode.MaxLatin1 }

func firstRune(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}

func lastRune(s string) rune {
	r, _ := utf8.DecodeLastRuneInString(s)
	return r
}

func parseConfigFiles() ([]*ast.File, error) {
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range []string{"config.go", "entrypoints.go", "relay.go"} {
		f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}

func renderReference() ([]byte, error) {
	files, err := parseConfigFiles()
	if err != nil {
		return nil, err
	}
	docs := fieldDocs(files)
	var b bytes.Buffer
	b.WriteString(`# 配置参考

> 由 ` + "`reference_test.go`" + ` 从配置结构、默认值与入口代码生成，不要手改；` + "`make gen`" + ` 或
> ` + "`go test ./internal/config -run TestReference -update`" + ` 更新。各项的完整语义见 ` + "`config.go`" + ` 等源文件中的注释。

控制面、Gateway 与公网中继的配置来源优先级为：环境变量 > YAML 配置文件（` + "`--config`" + `）> 默认值。环境变量名由前缀加
YAML 键得到：键全部大写，层级用双下划线分隔（` + "`http.addr`" + ` → ` + "`OPENGENT_HTTP__ADDR`" + `）。类型为列表的项在环境变量中用逗号分隔。
其余组件只读取环境变量，同名命令行参数优先。
`)
	for _, c := range []struct {
		title, prefix string
		typ           reflect.Type
		defaults      map[string]any
	}{
		{"控制面（server）", "OPENGENT_", reflect.TypeFor[Server](), serverDefaults},
		{"Gateway", "OPENGENT_", reflect.TypeFor[Gateway](), gatewayDefaults},
		{"公网中继（relay）", RelayEnvPrefix, reflect.TypeFor[Relay](), relayDefaults},
	} {
		fmt.Fprintf(&b, "\n## %s\n\n| 环境变量 | YAML 键 | 类型 | 默认值 | 说明 |\n| --- | --- | --- | --- | --- |\n", c.title)
		writeKoanf(&b, c.typ, "", c.prefix, c.defaults, docs)
	}
	for _, e := range []struct{ title, fn, typ string }{
		{"Node Agent（node）", "LoadNodeEnv", "NodeEntrypoint"},
		{"K8s / K3s Operator（operator）", "LoadOperatorEnv", "OperatorEntrypoint"},
		{"出站代理（egress）", "LoadEgressEnv", "EgressEntrypoint"},
		{"Runtime Agent（runtime-agent，实例内）", "LoadRuntimeAgentEnv", "RuntimeAgentEntrypoint"},
		{"og-init（实例内）", "LoadOGInitEnv", "OGInitEntrypoint"},
		{"自定义镜像构建步骤（operator build-step，K8s 构建 Pod 内）", "LoadBuildStepEnv", "BuildStepEntrypoint"},
		{"ogctl 与 SDK", "LoadOGCTLEnv", "OGCTLEntrypoint"},
	} {
		rows, err := entrypointRows(files, e.fn, e.typ, docs)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "\n## %s\n\n| 环境变量 | 默认值 | 说明 |\n| --- | --- | --- |\n", e.title)
		for _, r := range rows {
			fmt.Fprintf(&b, "| `%s` | %s | %s |\n", r[0], r[1], r[2])
		}
	}
	return b.Bytes(), nil
}

var durationType = reflect.TypeFor[time.Duration]()

func writeKoanf(b *bytes.Buffer, typ reflect.Type, keyPrefix, envPrefix string, defaults map[string]any, docs map[string]string) {
	for i := range typ.NumField() {
		f := typ.Field(i)
		tag := f.Tag.Get("koanf")
		if tag == "" || tag == "-" {
			continue
		}
		key := keyPrefix + tag
		if f.Type.Kind() == reflect.Struct && f.Type != durationType {
			writeKoanf(b, f.Type, key+".", envPrefix, defaults, docs)
			continue
		}
		env := envPrefix + strings.ToUpper(strings.ReplaceAll(key, ".", "__"))
		def := "—"
		if v, ok := defaults[key]; ok {
			def = "`" + fmt.Sprint(v) + "`"
		}
		fmt.Fprintf(b, "| `%s` | `%s` | %s | %s | %s |\n", env, key, typeName(f.Type), def, docs[typ.Name()+"."+f.Name])
	}
}

func typeName(t reflect.Type) string {
	switch {
	case t == durationType:
		return "时长"
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.String:
		return "列表"
	case t.Kind() == reflect.Bool:
		return "布尔"
	case t.Kind() >= reflect.Int && t.Kind() <= reflect.Float64:
		return "数字"
	case t.Kind() == reflect.String:
		return "字符串"
	}
	return t.String()
}

// envReaders 是入口代码中读取环境变量的函数（第一个参数是变量名，第二个是默认值）；get 是 LoadOGInitEnv 中的局部封装。
var envReaders = []string{"envValue", "envDuration", "envPort", "envUID", "get"}

// entrypointRows 在入口函数中找出每个读取环境变量的调用，返回 [变量名, 默认值, 说明]。说明取自调用结果赋给的入口结构字段。
func entrypointRows(files []*ast.File, fn, typ string, docs map[string]string) ([][3]string, error) {
	var body *ast.BlockStmt
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == fn {
				body = fd.Body
			}
		}
	}
	if body == nil {
		return nil, fmt.Errorf("entrypoint %s not found", fn)
	}
	// 先赋给局部变量、再放进结构的值（例如 connect := envDuration(...)；Field: connect）。
	varField := map[string]string{}
	ast.Inspect(body, func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok {
				if v, ok := kv.Value.(*ast.Ident); ok {
					varField[v.Name] = k.Name
				}
			}
		}
		return true
	})
	var rows [][3]string
	var failed error
	fieldEnv := map[string]string{}
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); !ok || !slices.Contains(envReaders, id.Name) {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		name, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		def, err := defaultText(call.Args[1], fieldEnv)
		if err != nil {
			failed = fmt.Errorf("%s %s: %w", fn, name, err)
			return false
		}
		field, flagValue := "", ""
		for i := len(stack) - 2; i >= 0 && field == ""; i-- {
			switch p := stack[i].(type) {
			case *ast.BinaryExpr:
				if l, ok := p.Y.(*ast.BasicLit); ok && p.Op == token.EQL {
					flagValue = l.Value
				}
			case *ast.KeyValueExpr:
				if k, ok := p.Key.(*ast.Ident); ok {
					field = k.Name
				}
			case *ast.AssignStmt:
				switch l := p.Lhs[0].(type) {
				case *ast.SelectorExpr:
					field = l.Sel.Name
				case *ast.Ident:
					field = varField[l.Name]
				}
			}
		}
		fieldEnv[field] = name
		doc := docs[typ+"."+field]
		if flagValue != "" {
			doc = strings.TrimSpace("开关：设为 `" + strings.Trim(flagValue, `"`) + "` 时启用。" + doc)
		}
		rows = append(rows, [3]string{name, def, doc})
		return true
	})
	return rows, failed
}

// identDefaults 是入口代码中以标识符给出的默认值的文字说明；出现未登记的标识符时测试失败，需要在这里补上。
var identDefaults = map[string]string{
	"DefaultAgentPackageConnectTimeout": "`" + DefaultAgentPackageConnectTimeout.String() + "`",
	"DefaultAgentPackageHeaderTimeout":  "`" + DefaultAgentPackageHeaderTimeout.String() + "`",
	"defaultEgressImage":                "与组件版本相同的出站代理镜像",
	"DefaultOperatorScheduleTimeout":    "`" + DefaultOperatorScheduleTimeout.String() + "`",
}

// defaultText 把默认值表达式转为文档中的文字：字面量原样显示，空字符串为"—"，c.<字段> 表示与该字段的变量相同。
func defaultText(e ast.Expr, fieldEnv map[string]string) (string, error) {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Value == `""` {
			return "—", nil
		}
		return "`" + strings.Trim(v.Value, `"`) + "`", nil
	case *ast.Ident:
		if t, ok := identDefaults[v.Name]; ok {
			return t, nil
		}
	case *ast.SelectorExpr:
		if env, ok := fieldEnv[v.Sel.Name]; ok {
			return "与 `" + env + "` 相同", nil
		}
	}
	return "", fmt.Errorf("default %T has no text: add it to identDefaults", e)
}
