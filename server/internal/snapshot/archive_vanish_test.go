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
	for _, n := range []string{"keep", ".og-tmp-1", ".og-tmp-link"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(dir, ".og-tmp-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("keep", filepath.Join(dir, ".og-tmp-link")); err != nil {
		t.Fatal(err)
	}
	packEntryHook = func(p string) {
		if strings.HasPrefix(filepath.Base(p), ".og-tmp-") {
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
