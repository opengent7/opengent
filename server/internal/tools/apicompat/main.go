package main

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: apicompat <base spec> <current spec>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "apicompat:", err)
		os.Exit(1)
	}
}

func run(baseFile, curFile string) error {
	base, err := load(baseFile)
	if err != nil {
		return err
	}
	cur, err := load(curFile)
	if err != nil {
		return err
	}
	if problems := compare(base, cur); len(problems) > 0 {
		return fmt.Errorf("%d published operation(s) changed:\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
	fmt.Printf("apicompat: all %d published operations unchanged\n", len(base))
	return nil
}

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

func load(name string) (map[string]string, error) {
	raw, err := os.ReadFile(name) //nolint:gosec // 构建工具，路径参数来自 Makefile
	if err != nil {
		return nil, err
	}
	var doc struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", name, err)
	}
	ops := map[string]string{}
	for path, item := range doc.Paths {
		for method, node := range item {
			if !slices.Contains(methods, method) {
				continue
			}
			var op struct {
				OperationID string `yaml:"operationId"`
			}
			if err := node.Decode(&op); err != nil {
				return nil, fmt.Errorf("parse %s %s %s: %w", name, method, path, err)
			}
			if op.OperationID == "" {
				return nil, fmt.Errorf("%s: %s %s has no operationId", name, strings.ToUpper(method), path)
			}
			ops[op.OperationID] = strings.ToUpper(method) + " " + path
		}
	}
	return ops, nil
}

func compare(base, cur map[string]string) []string {
	var problems []string
	for id, was := range base {
		switch now, ok := cur[id]; {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s (%s) was removed or renamed", id, was))
		case now != was:
			problems = append(problems, fmt.Sprintf("%s moved from %s to %s", id, was, now))
		}
	}
	slices.Sort(problems)
	return problems
}
