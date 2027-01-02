package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestModelMetaGenDoesNotImportModelMeta(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("go", "list", "-f", `{{join .Deps "\n"}}`, ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list deps failed: %v\n%s", err, out)
	}
	deps := strings.Split(strings.TrimSpace(string(out)), "\n")

	const forbidden = "github.com/opengent7/opengent/server/internal/modelgateway/modelmeta"
	if slices.Contains(deps, forbidden) {
		t.Fatalf("modelmetagen must not depend on %s (circular //go:embed bootstrap)", forbidden)
	}
	if slices.Contains(deps, "embed") {
		t.Fatalf("modelmetagen must not depend on embed package")
	}

	const required = "github.com/opengent7/opengent/server/internal/modelgateway/modelmeta/codec"
	if !slices.Contains(deps, required) {
		t.Fatalf("expected modelmetagen to depend on %s; deps=%v", required, deps)
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

func TestModelMetaGenBootstrapsMissingBundledCatalog(t *testing.T) {
	t.Parallel()
	serverRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve server root: %v", err)
	}

	tmpDir := t.TempDir()
	goModContent := "module github.com/opengent7/opengent/server\n\ngo 1.25\n"
	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte(goModContent), 0o600); err != nil {
		t.Fatalf("write temp go.mod: %v", err)
	}

	copyFile(t,
		filepath.Join(serverRoot, "internal", "tools", "modelmetagen", "main.go"),
		filepath.Join(tmpDir, "internal", "tools", "modelmetagen", "main.go"),
	)
	copyFile(t,
		filepath.Join(serverRoot, "internal", "modelgateway", "modelmeta", "catalog.go"),
		filepath.Join(tmpDir, "internal", "modelgateway", "modelmeta", "catalog.go"),
	)
	copyFile(t,
		filepath.Join(serverRoot, "internal", "modelgateway", "modelmeta", "bundled", "api.json.gz"),
		filepath.Join(tmpDir, "internal", "modelgateway", "modelmeta", "bundled", "api.json.gz"),
	)

	codecDir := filepath.Join(serverRoot, "internal", "modelgateway", "modelmeta", "codec")
	entries, err := os.ReadDir(codecDir)
	if err != nil {
		t.Fatalf("readdir codec: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		copyFile(t,
			filepath.Join(codecDir, entry.Name()),
			filepath.Join(tmpDir, "internal", "modelgateway", "modelmeta", "codec", entry.Name()),
		)
	}

	outCatalog := filepath.Join(tmpDir, "internal", "modelgateway", "modelmeta", "bundled", "catalog.bin.gz")
	if _, err := os.Stat(outCatalog); !os.IsNotExist(err) {
		t.Fatalf("expected temp catalog.bin.gz to be absent before generation, stat err=%v", err)
	}

	preBuild := exec.Command("go", "build", "./internal/modelgateway/modelmeta")
	preBuild.Dir = tmpDir
	if out, err := preBuild.CombinedOutput(); err == nil {
		t.Fatalf("expected modelmeta build to fail when catalog.bin.gz is missing, output:\n%s", out)
	}

	genCmd := exec.Command(
		"go", "run", "./internal/tools/modelmetagen",
		"internal/modelgateway/modelmeta/bundled/api.json.gz",
		"internal/modelgateway/modelmeta/bundled/catalog.bin.gz",
	)
	genCmd.Dir = tmpDir
	if out, err := genCmd.CombinedOutput(); err != nil {
		t.Fatalf("modelmetagen failed when catalog.bin.gz was missing: %v\n%s", err, out)
	}

	gotBytes, err := os.ReadFile(outCatalog)
	if err != nil {
		t.Fatalf("read generated catalog.bin.gz: %v", err)
	}
	wantBytes, err := os.ReadFile(filepath.Join(serverRoot, "internal", "modelgateway", "modelmeta", "bundled", "catalog.bin.gz"))
	if err != nil {
		t.Fatalf("read repo catalog.bin.gz: %v", err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("generated catalog.bin.gz mismatch: got %d bytes, want %d bytes", len(gotBytes), len(wantBytes))
	}

	postBuild := exec.Command("go", "build", "./internal/modelgateway/modelmeta")
	postBuild.Dir = tmpDir
	if out, err := postBuild.CombinedOutput(); err != nil {
		t.Fatalf("expected modelmeta build to succeed after generation: %v\n%s", err, out)
	}
}
