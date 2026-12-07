package main

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/opengent7/opengent/server/internal/http/actionpath"
)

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
		for i := 0; i < len(paths.Content); i += 2 {
			paths.Content[i].Value = actionpath.ToInternal(paths.Content[i].Value)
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

func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}
