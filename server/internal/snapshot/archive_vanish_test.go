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

// 遍历后、读取前消失的文件跳过（停止 T3 后迟到的环境 ID 写入会改名 .og-tmp-* 临时文件）。
func TestPackTarSkipsEntriesRemovedBeforeRead(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"keep", ".og-tmp-1"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	packEntryHook = func(p string) {
		if strings.HasPrefix(filepath.Base(p), WriterTempPrefix) {
			_ = os.Remove(p)
		}
	}
	t.Cleanup(func() { packEntryHook = nil })
	var buf bytes.Buffer
	if err := PackTar(&buf, Roots{"home": dir}); err != nil {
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

// 其他条目消失（例如整个子目录在遍历后被移走）仍然失败，不能得到缺少数据的快照。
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
			packEntryHook = func(p string) {
				if p == target {
					_ = os.Rename(p, filepath.Join(t.TempDir(), "moved"))
				}
			}
			t.Cleanup(func() { packEntryHook = nil })
			if err := PackTar(io.Discard, Roots{"home": dir}); err == nil {
				t.Fatal("pack must fail when a non-temporary entry vanishes")
			}
		})
	}
}

// 根目录在遍历开始前被移走时失败。
func TestPackTarFailsWhenRootRenamed(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "workspace")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	packEntryHook = func(p string) {
		if p == root {
			_ = os.Rename(root, filepath.Join(parent, "moved"))
		}
	}
	t.Cleanup(func() { packEntryHook = nil })
	if err := PackTar(io.Discard, Roots{"workspace": root}); err == nil {
		t.Fatal("pack must fail when the root is renamed")
	}
}

// 带临时文件前缀的目录或符号链接消失仍然失败：只有 og-init 写入的普通临时文件可以跳过。
func TestPackTarFailsWhenTempPrefixedDirOrLinkVanishes(t *testing.T) {
	t.Run("directory child moved", func(t *testing.T) {
		dir := t.TempDir()
		proj := filepath.Join(dir, WriterTempPrefix+"project")
		if err := os.MkdirAll(filepath.Join(proj, "src"), 0o700); err != nil {
			t.Fatal(err)
		}
		child := filepath.Join(proj, "src")
		packEntryHook = func(p string) {
			if p == child {
				_ = os.Rename(p, filepath.Join(t.TempDir(), "moved"))
			}
		}
		t.Cleanup(func() { packEntryHook = nil })
		if err := PackTar(io.Discard, Roots{"home": dir}); err == nil {
			t.Fatal("pack must fail when a child of a temp-prefixed directory vanishes")
		}
	})
	t.Run("directory moved", func(t *testing.T) {
		dir := t.TempDir()
		proj := filepath.Join(dir, WriterTempPrefix+"project")
		if err := os.MkdirAll(filepath.Join(proj, "src"), 0o700); err != nil {
			t.Fatal(err)
		}
		packEntryHook = func(p string) {
			if p == proj {
				_ = os.Rename(p, filepath.Join(t.TempDir(), "moved"))
			}
		}
		t.Cleanup(func() { packEntryHook = nil })
		if err := PackTar(io.Discard, Roots{"home": dir}); err == nil {
			t.Fatal("pack must fail when a temp-prefixed directory vanishes")
		}
	})
	t.Run("symlink removed", func(t *testing.T) {
		dir := t.TempDir()
		link := filepath.Join(dir, WriterTempPrefix+"link")
		if err := os.Symlink("target", link); err != nil {
			t.Fatal(err)
		}
		packEntryHook = func(p string) {
			if p == link {
				_ = os.Remove(p)
			}
		}
		t.Cleanup(func() { packEntryHook = nil })
		if err := PackTar(io.Discard, Roots{"home": dir}); err == nil {
			t.Fatal("pack must fail when a temp-prefixed symlink vanishes")
		}
	})
}
