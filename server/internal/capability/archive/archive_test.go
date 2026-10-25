package archive

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExtractConfinesWritesToDestination(t *testing.T) {
	for _, name := range []string{"directory symlink", "file symlink"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			outside := t.TempDir()
			target := filepath.Join(outside, "keep")
			if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			entry := "link/keep"
			linkTarget := outside
			if name == "file symlink" {
				entry = "link"
				linkTarget = target
			}
			if err := os.Symlink(linkTarget, filepath.Join(dir, "link")); err != nil {
				t.Fatal(err)
			}
			files := Files{entry: {Data: []byte("replacement")}}
			if err := files.Extract(dir); err == nil {
				t.Fatal("extraction through an external symlink succeeded")
			}
			data, err := os.ReadFile(target) //nolint:gosec // 只读取本测试创建的临时文件。
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != "original" {
				t.Fatalf("external file changed: %q", data)
			}
		})
	}
}

func TestExtractIntoCurrentDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	files := Files{"nested/file": {Data: []byte("content")}}
	if err := files.Extract("."); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("nested/file")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "content" {
		t.Fatalf("extracted content = %q", data)
	}
}

func TestExtractKeepsInternalSymlinkBehavior(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nested", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	files := Files{"link/file": {Data: []byte("content")}}
	if err := files.Extract(dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "nested", "file")) //nolint:gosec // 只读取本测试创建的临时文件。
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "content" {
		t.Fatalf("extracted content = %q", data)
	}
}
