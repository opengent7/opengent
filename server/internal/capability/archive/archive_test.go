package archive

import (
	"archive/zip"
	"bytes"
	"errors"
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

func TestExtractZipMatchesFromZipAndRejectsInvalidPackages(t *testing.T) {
	zipBytes, _, err := (Files{
		"SKILL.md":          {Data: []byte("hello"), Exec: false},
		"scripts/a/run.sh":  {Data: []byte("#!/bin/sh\necho ok\n"), Exec: true},
		"scripts/a/help.md": {Data: []byte("help"), Exec: false},
	}).Zip()
	if err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := ExtractZip(zipBytes, dst); err != nil {
		t.Fatalf("ExtractZip valid zip: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "SKILL.md")); err != nil || string(b) != "hello" { //nolint:gosec // test temp dir
		t.Fatalf("SKILL.md mismatch: %q %v", string(b), err)
	}
	if fi, err := os.Lstat(filepath.Join(dst, "scripts", "a", "run.sh")); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("exec mode mismatch: err=%v mode=%04o", err, fi.Mode().Perm())
	}
	if fi, err := os.Lstat(filepath.Join(dst, "scripts", "a", "help.md")); err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("file mode mismatch: err=%v mode=%04o", err, fi.Mode().Perm())
	}

	if err := ExtractZip([]byte("not-a-zip"), t.TempDir()); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("expected ErrInvalidPackage for non-zip, got %v", err)
	}

	var emptyBuf bytes.Buffer
	zw := zip.NewWriter(&emptyBuf)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ExtractZip(emptyBuf.Bytes(), t.TempDir()); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("expected ErrInvalidPackage for empty zip, got %v", err)
	}

	var dupBuf bytes.Buffer
	zwDup := zip.NewWriter(&dupBuf)
	for range 2 {
		w, err := zwDup.Create("dup.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("x"))
	}
	if err := zwDup.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ExtractZip(dupBuf.Bytes(), t.TempDir()); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("expected ErrInvalidPackage for duplicate file, got %v", err)
	}
}
