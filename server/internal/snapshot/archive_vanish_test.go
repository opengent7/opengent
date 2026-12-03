package snapshot

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackTarSkipsEntriesRemovedBeforeRead(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"keep", ".og-tmp-1"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	err := packTar(&buf, Roots{"home": dir}, func(p string) {
		if strings.HasPrefix(filepath.Base(p), WriterTempPrefix) {
			_ = os.Remove(p)
		}
	})
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	tr := tar.NewReader(&buf)
	var names []string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
	}
	if strings.Join(names, ",") != "home/,home/keep" {
		t.Fatalf("entries = %v", names)
	}
}

func TestPackTarFailsWhenOtherEntriesVanish(t *testing.T) {
	for _, tc := range []struct{ name, remove string }{
		{"subtree moved", "workspace"},
		{"regular file removed", "notes.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "workspace", "src"), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{"notes.txt", "workspace/src/main.go"} {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(f), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			target := filepath.Join(dir, tc.remove)
			err := packTar(io.Discard, Roots{"home": dir}, func(p string) {
				if p == target {
					_ = os.Rename(p, filepath.Join(t.TempDir(), "moved"))
				}
			})
			if err == nil {
				t.Fatal("pack must fail when a non-temporary entry vanishes")
			}
		})
	}
}

func TestPackTarFailsWhenRootRenamed(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "workspace")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	err := packTar(io.Discard, Roots{"workspace": root}, func(p string) {
		if p == root {
			_ = os.Rename(root, filepath.Join(parent, "moved"))
		}
	})
	if err == nil {
		t.Fatal("pack must fail when the root is renamed")
	}
}

func TestPackTarFailsWhenTempPrefixedDirOrLinkVanishes(t *testing.T) {
	t.Run("directory child moved", func(t *testing.T) {
		dir := t.TempDir()
		proj := filepath.Join(dir, WriterTempPrefix+"project")
		if err := os.MkdirAll(filepath.Join(proj, "src"), 0o700); err != nil {
			t.Fatal(err)
		}
		child := filepath.Join(proj, "src")
		err := packTar(io.Discard, Roots{"home": dir}, func(p string) {
			if p == child {
				_ = os.Rename(p, filepath.Join(t.TempDir(), "moved"))
			}
		})
		if err == nil {
			t.Fatal("pack must fail when a child of a temp-prefixed directory vanishes")
		}
	})
	t.Run("directory moved", func(t *testing.T) {
		dir := t.TempDir()
		proj := filepath.Join(dir, WriterTempPrefix+"project")
		if err := os.MkdirAll(filepath.Join(proj, "src"), 0o700); err != nil {
			t.Fatal(err)
		}
		err := packTar(io.Discard, Roots{"home": dir}, func(p string) {
			if p == proj {
				_ = os.Rename(p, filepath.Join(t.TempDir(), "moved"))
			}
		})
		if err == nil {
			t.Fatal("pack must fail when a temp-prefixed directory vanishes")
		}
	})
	t.Run("symlink removed", func(t *testing.T) {
		dir := t.TempDir()
		link := filepath.Join(dir, WriterTempPrefix+"link")
		if err := os.Symlink("target", link); err != nil {
			t.Fatal(err)
		}
		err := packTar(io.Discard, Roots{"home": dir}, func(p string) {
			if p == link {
				_ = os.Remove(p)
			}
		})
		if err == nil {
			t.Fatal("pack must fail when a temp-prefixed symlink vanishes")
		}
	})
}
