package main

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/opengent7/opengent/server/internal/http/actionpath"
)

var httpMethods = map[string]bool{
	"get":     true,
	"put":     true,
	"post":    true,
	"delete":  true,
	"options": true,
	"head":    true,
	"patch":   true,
	"trace":   true,
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: specrewrite <input> <output>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "specrewrite:", err)
		os.Exit(1)
	}
}

func run(in, out string) error {
	raw, err := os.ReadFile(in) //nolint:gosec // 构建工具，路径参数来自 Makefile
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse %s: %w", in, err)
	}
	if len(doc.Content) == 0 {
		return fmt.Errorf("parse %s: empty document", in)
	}
	if paths := mapValue(doc.Content[0], "paths"); paths != nil {
		for i := 0; i+1 < len(paths.Content); i += 2 {
			paths.Content[i].Value = actionpath.ToInternal(paths.Content[i].Value)
			stripErrorResponses(paths.Content[i+1])
		}
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil { //nolint:gosec // 同上
		return err
	}
	data, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	return os.WriteFile(out, data, 0o600) //nolint:gosec // 同上
}

// stripErrorResponses drops 4xx, 5xx, and default responses from operation response maps
// in the server-only OpenAPI copy; server handlers return errors via Go error values handled
// centrally by StrictGinServerOptions.HandlerErrorFunc, while components remain untouched.
func stripErrorResponses(pathItem *yaml.Node) {
	if pathItem == nil || pathItem.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(pathItem.Content); i += 2 {
		if !httpMethods[pathItem.Content[i].Value] {
			continue
		}
		op := pathItem.Content[i+1]
		if op == nil || op.Kind != yaml.MappingNode {
			continue
		}
		responses := mapValue(op, "responses")
		if responses == nil || responses.Kind != yaml.MappingNode {
			continue
		}
		kept := make([]*yaml.Node, 0, len(responses.Content))
		for j := 0; j+1 < len(responses.Content); j += 2 {
			if isErrorResponseKey(responses.Content[j].Value) {
				continue
			}
			kept = append(kept, responses.Content[j], responses.Content[j+1])
		}
		if len(kept) > 0 {
			responses.Content = kept
		}
	}
}

func isErrorResponseKey(code string) bool {
	if code == "default" {
		return true
	}
	return len(code) == 3 && (code[0] == '4' || code[0] == '5')
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}
