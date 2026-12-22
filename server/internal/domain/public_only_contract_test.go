package domain_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestPublicOnlySandboxDriverBoundaryAndPlatformPoolContract(t *testing.T) {
	if err := domain.ValidatePoolTarget("docker", "agent"); err != nil {
		t.Fatalf("platform-pool must allow docker agent: %v", err)
	}
	if err := domain.ValidatePoolTarget("kubernetes", "agent"); err != nil {
		t.Fatalf("platform-pool must allow kubernetes Mode A (agent): %v", err)
	}
	for _, tc := range []struct {
		targetType string
		accessMode string
	}{
		{"kubernetes", "api"},
		{"ssh", "agent"},
		{"sandbox", "api"},
		{"sandbox", ""},
	} {
		if err := domain.ValidatePoolTarget(tc.targetType, tc.accessMode); err == nil {
			t.Fatalf("platform-pool must reject targetType=%q accessMode=%q", tc.targetType, tc.accessMode)
		}
	}

	driverLiterals := map[string]bool{
		domain.SandboxDriverOpenSandbox: true,
		domain.SandboxDriverE2B:         true,
		domain.SandboxDriverCubeSandbox: true,
		domain.SandboxDriverSpace:       true,
		domain.SandboxDriverDaytona:     true,
		domain.SandboxDriverVercel:      true,
	}
	forbiddenSwitchDirs := []string{
		filepath.Join("..", "http", "handler"),
		filepath.Join("..", "lifecycle"),
	}
	fset := token.NewFileSet()
	for _, dir := range forbiddenSwitchDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			full := filepath.Join(dir, entry.Name())
			file, err := parser.ParseFile(fset, full, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", full, err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				sw, ok := n.(*ast.SwitchStmt)
				if !ok {
					return true
				}
				matchedDrivers := 0
				for _, stmt := range sw.Body.List {
					cc, ok := stmt.(*ast.CaseClause)
					if !ok {
						continue
					}
					for _, expr := range cc.List {
						if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
							val := strings.Trim(lit.Value, "\"`")
							if driverLiterals[val] {
								matchedDrivers++
							}
						}
					}
				}
				if matchedDrivers >= 2 {
					pos := fset.Position(sw.Pos())
					t.Errorf("%s:%d switches on %d hardcoded sandbox driver names; use domain.SandboxDriverDescriptor / provider capabilities instead",
						pos.Filename, pos.Line, matchedDrivers)
				}
				return true
			})
		}
	}
}
