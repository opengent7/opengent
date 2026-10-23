package docker

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func layoutTar(t *testing.T, entries map[string]string, extra ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range entries {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(content))
	}
	for _, h := range extra {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	return buf.Bytes()
}

func TestExtractOCILayout(t *testing.T) {
	blob := "blobs/sha256/" + strings.Repeat("a", 64)
	ok := map[string]string{"oci-layout": "{}", "index.json": "{}", blob: "data"}
	dir := t.TempDir()
	if err := ExtractOCILayout(bytes.NewReader(layoutTar(t, ok)), dir, 0); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(blob))); string(b) != "data" { //nolint:gosec // 测试临时目录
		t.Fatal("blob not extracted")
	}
	// 不可信产物：路径穿越、意外文件、链接与超限都被拒绝。
	for name, data := range map[string][]byte{
		"traversal":  layoutTar(t, map[string]string{"../../etc/passwd": "x"}),
		"blob path":  layoutTar(t, map[string]string{"blobs/sha256/../../x": "x"}),
		"bad digest": layoutTar(t, map[string]string{"blobs/sha256/" + strings.Repeat("Z", 64): "x"}),
		"other file": layoutTar(t, map[string]string{"run.sh": "x"}),
		"symlink":    layoutTar(t, nil, &tar.Header{Typeflag: tar.TypeSymlink, Name: "index.json", Linkname: "/etc/shadow"}),
	} {
		if err := ExtractOCILayout(bytes.NewReader(data), t.TempDir(), 0); err == nil {
			t.Errorf("%s: must be rejected", name)
		}
	}
	if err := ExtractOCILayout(bytes.NewReader(layoutTar(t, ok)), t.TempDir(), 3); !errors.Is(err, ErrBuildOutputTooLarge) {
		t.Fatalf("size limit: %v", err)
	}
}

func TestBuildCommand(t *testing.T) {
	cmd := strings.Join(buildCmd(BuildSpec{BaseDigest: "sha256:abc", Platform: "linux/amd64"}), " ")
	for _, want := range []string{
		"--frontend dockerfile.v0", "--oci-layout base=/home/user/base", "context:base=oci-layout://base@sha256:abc",
		"platform=linux/amd64", "type=oci,dest=/home/user/out/image.tar", "--progress plain",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q: %s", want, cmd)
		}
	}
}
