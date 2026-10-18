package systemd

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func tarOf(t *testing.T, entries []tar.Header, bodies map[string]string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range entries {
		h.Size = int64(len(bodies[h.Name]))
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(bodies[h.Name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func TestExtract(t *testing.T) {
	dst := t.TempDir()
	r := tarOf(t, []tar.Header{
		{Name: "usr/bin/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "usr/bin/tool", Typeflag: tar.TypeReg, Mode: 0o4755},
		{Name: "bin", Typeflag: tar.TypeSymlink, Linkname: "usr/bin"},
		{Name: "usr/bin/tool2", Typeflag: tar.TypeLink, Linkname: "usr/bin/tool"},
		{Name: "tmp/", Typeflag: tar.TypeDir, Mode: 0o1777},
		{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0o644},
	}, map[string]string{"usr/bin/tool": "#!/bin/sh\n", "../escape": "x"})
	if err := extract(context.Background(), r, dst); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dst, "usr/bin/tool"))
	if err != nil || st.Mode()&os.ModeSetuid != 0 || st.Mode().Perm() != 0o755 {
		t.Fatalf("tool: %v %v", st.Mode(), err)
	}
	if l, err := os.Readlink(filepath.Join(dst, "bin")); err != nil || l != "usr/bin" {
		t.Fatalf("symlink: %q %v", l, err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "usr/bin/tool2")); //nolint:gosec // 测试目录
	err != nil || string(b) != "#!/bin/sh\n" {
		t.Fatalf("hard link: %q %v", b, err)
	}
	if st, err := os.Stat(filepath.Join(dst, "tmp")); err != nil || st.Mode()&os.ModeSticky == 0 {
		t.Fatalf("sticky tmp: %v %v", st.Mode(), err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dst), "escape")); !os.IsNotExist(err) {
		t.Fatal("entries outside the root must be skipped")
	}
}

func TestExtractRefusesSymlinkEscape(t *testing.T) {
	parent := t.TempDir()
	dst := filepath.Join(parent, "rootfs")
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	r := tarOf(t, []tar.Header{
		{Name: "etc", Typeflag: tar.TypeSymlink, Linkname: parent},
		{Name: "etc/passwd", Typeflag: tar.TypeReg, Mode: 0o644},
	}, map[string]string{"etc/passwd": "pwned"})
	if err := extract(context.Background(), r, dst); err == nil {
		t.Fatal("writing through a symlink that leaves the root must fail")
	}
	if _, err := os.Stat(filepath.Join(parent, "passwd")); !os.IsNotExist(err) {
		t.Fatal("a file was written outside the root")
	}
}

func TestInsecureRegistry(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1:15001": true, "localhost:5000": true, "10.42.0.1:15002": true,
		"registry.cn-hangzhou.aliyuncs.com": false, "8.8.8.8:5000": false,
	} {
		if insecureRegistry(host, nil) != want {
			t.Errorf("%s: want %v", host, want)
		}
	}
	if !insecureRegistry("reg.example.com", []string{"reg.example.com"}) {
		t.Fatal("configured insecure registry")
	}
}
