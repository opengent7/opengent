//nolint:gosec // 测试夹具需要构造各种权限与路径的文件，验证它们原样恢复
package snapshot

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// fixture 建立一个带各种文件类型的家目录与工作区。
func fixture(t *testing.T) Roots {
	t.Helper()
	base := t.TempDir()
	home, ws := filepath.Join(base, "home"), filepath.Join(base, "workspace")
	big := make([]byte, 3*ChunkSize+12345) // 跨多个加密块
	_, _ = rand.Read(big)
	mtime := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(home, ".t3", "userdata"), 0o700))
	must(os.WriteFile(filepath.Join(home, ".t3", "userdata", "statev2.sqlite"), []byte("sqlite-bytes"), 0o600))
	must(os.WriteFile(filepath.Join(home, ".bashrc"), []byte("export X=1\n"), 0o644))
	must(os.WriteFile(filepath.Join(home, "empty"), nil, 0o640))
	must(os.Symlink("../workspace/project", filepath.Join(home, "project-link")))
	must(os.Symlink("/etc/passwd", filepath.Join(home, "absolute-link")))
	must(os.MkdirAll(filepath.Join(ws, "project", "bin"), 0o755))
	must(os.WriteFile(filepath.Join(ws, "project", "blob.bin"), big, 0o600))
	must(os.WriteFile(filepath.Join(ws, "project", "bin", "run.sh"), []byte("#!/bin/sh\n"), 0o755))
	must(os.Chtimes(filepath.Join(ws, "project", "bin", "run.sh"), mtime, mtime))
	must(os.MkdirAll(filepath.Join(ws, "readonly"), 0o755))
	must(os.WriteFile(filepath.Join(ws, "readonly", "keep.txt"), []byte("ro"), 0o444))
	must(os.Chmod(filepath.Join(ws, "readonly"), 0o555))
	must(syscall.Mkfifo(filepath.Join(ws, "fifo"), 0o600)) // 不打包
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(ws, "readonly"), 0o755) })
	return Roots{"home": home, "workspace": ws}
}

// seal 打包、加密并切段，返回段内容。
func seal(t *testing.T, roots Roots, key []byte, id string, segment int) [][]byte {
	t.Helper()
	var segs [][]byte
	sw := &SegmentWriter{Size: segment, Put: func(_ int, data []byte) error {
		segs = append(segs, append([]byte(nil), data...))
		return nil
	}}
	enc, err := NewEncrypter(sw, key, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := Pack(enc, roots); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	return segs
}

func open(segs [][]byte, key []byte, id string) (io.Reader, error) {
	sr := &SegmentReader{Count: len(segs), Get: func(i int) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(segs[i])), nil
	}}
	return NewDecrypter(sr, key, id)
}

func restore(t *testing.T, segs [][]byte, key []byte, id string) (Roots, error) {
	t.Helper()
	base := t.TempDir()
	dst := Roots{"home": filepath.Join(base, "home"), "workspace": filepath.Join(base, "workspace")}
	for _, d := range dst {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dst["workspace"], "readonly"), 0o755) })
	r, err := open(segs, key, id)
	if err != nil {
		return dst, err
	}
	return dst, Unpack(r, dst)
}

func TestRoundTrip(t *testing.T) {
	src := fixture(t)
	key, _ := NewKey()
	segs := seal(t, src, key, "snp_1", 1<<20)
	if len(segs) < 2 {
		t.Fatalf("expected several segments, got %d", len(segs))
	}
	// 对象存储中只有密文：任何段都不包含明文中的标记内容。
	for _, s := range segs {
		if bytes.Contains(s, []byte("sqlite-bytes")) || bytes.Contains(s, []byte("export X=1")) {
			t.Fatal("plaintext found in an uploaded segment")
		}
	}
	dst, err := restore(t, segs, key, "snp_1")
	if err != nil {
		t.Fatal(err)
	}
	for name, dir := range src {
		compareTrees(t, dir, dst[name])
	}
	if _, err := os.Lstat(filepath.Join(dst["workspace"], "fifo")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("named pipes must not be restored")
	}
}

// compareTrees 比较内容、权限、符号链接目标与普通文件的修改时间。
func compareTrees(t *testing.T, want, got string) {
	t.Helper()
	err := filepath.WalkDir(want, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(want, p)
		wi, _ := d.Info()
		if wi.Mode()&fs.ModeNamedPipe != 0 {
			return nil
		}
		gi, err := os.Lstat(filepath.Join(got, rel))
		if err != nil {
			t.Errorf("%s missing: %v", rel, err)
			return nil
		}
		if wi.Mode() != gi.Mode() {
			t.Errorf("%s mode %v, want %v", rel, gi.Mode(), wi.Mode())
		}
		switch {
		case wi.Mode()&fs.ModeSymlink != 0:
			wl, _ := os.Readlink(p)
			gl, _ := os.Readlink(filepath.Join(got, rel))
			if wl != gl {
				t.Errorf("%s link %q, want %q", rel, gl, wl)
			}
		case wi.Mode().IsRegular():
			wb, _ := os.ReadFile(p)
			gb, _ := os.ReadFile(filepath.Join(got, rel))
			if !bytes.Equal(wb, gb) {
				t.Errorf("%s content differs", rel)
			}
			if !wi.ModTime().Equal(gi.ModTime()) {
				t.Errorf("%s mtime %v, want %v", rel, gi.ModTime(), wi.ModTime())
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTamperingIsDetected(t *testing.T) {
	src := fixture(t)
	key, _ := NewKey()
	segs := seal(t, src, key, "snp_1", 1<<20)
	other, _ := NewKey()
	flip := func(s [][]byte, seg, at int) [][]byte {
		out := make([][]byte, len(s))
		for i := range s {
			out[i] = append([]byte(nil), s[i]...)
		}
		out[seg][at] ^= 1
		return out
	}
	cases := map[string]struct {
		segs [][]byte
		key  []byte
		id   string
		want error
	}{
		"last segment missing":    {segs[:len(segs)-1], key, "snp_1", ErrTruncated},
		"segments reordered":      {append([][]byte{segs[1], segs[0]}, segs[2:]...), key, "snp_1", ErrNotSnapshot},
		"a byte flipped":          {flip(segs, 1, 100), key, "snp_1", ErrCorrupt},
		"wrong key":               {segs, other, "snp_1", ErrCorrupt},
		"another snapshot's data": {segs, key, "snp_2", ErrCorrupt},
		"data appended after end": {append(append([][]byte{}, segs...), []byte("extra")), key, "snp_1", ErrCorrupt},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r, err := open(c.segs, c.key, c.id)
			if err == nil {
				_, err = io.Copy(io.Discard, r)
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestDecrypterChecksSourceAfterFinalChunk(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	var encrypted bytes.Buffer
	enc, err := NewEncrypter(&encrypted, key, "snp_tail")
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	sourceFailure := errors.New("snapshot source failed")
	cases := []struct {
		name string
		tail io.Reader
		want error
	}{
		{name: "source error", tail: failedRestoreTail{sourceFailure}, want: sourceFailure},
		{name: "empty read before trailing data", tail: &delayedSnapshotTail{}, want: ErrCorrupt},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := io.MultiReader(bytes.NewReader(encrypted.Bytes()), tc.tail)
			dec, err := NewDecrypter(source, key, "snp_tail")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(io.Discard, dec); !errors.Is(err, tc.want) {
				t.Fatalf("read error = %v, want %v", err, tc.want)
			}
			if _, err := dec.Read(make([]byte, 1)); !errors.Is(err, tc.want) {
				t.Fatalf("retry error = %v, want %v", err, tc.want)
			}
		})
	}
}

type delayedSnapshotTail struct {
	waited bool
}

func (r *delayedSnapshotTail) Read(p []byte) (int, error) {
	if !r.waited {
		r.waited = true
		return 0, nil
	}
	return copy(p, "extra"), io.EOF
}

func TestEmptyTreesAndEmptyStream(t *testing.T) {
	base := t.TempDir()
	src := Roots{"home": filepath.Join(base, "h"), "workspace": filepath.Join(base, "w")}
	for _, d := range src {
		_ = os.MkdirAll(d, 0o700)
	}
	key, _ := NewKey()
	segs := seal(t, src, key, "snp_e", 1<<20)
	if len(segs) != 1 {
		t.Fatalf("segments = %d", len(segs))
	}
	if _, err := restore(t, segs, key, "snp_e"); err != nil {
		t.Fatal(err)
	}
}

// unsafeArchive 生成只含给定 tar 项的压缩流。
func unsafeArchive(t *testing.T, entries ...*tar.Header) io.Reader {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, h := range entries {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			_, _ = tw.Write(bytes.Repeat([]byte("x"), int(h.Size)))
		}
	}
	_ = tw.Close()
	_ = zw.Close()
	return &buf
}

func TestUnpackRejectsUnsafeEntries(t *testing.T) {
	file := func(name string) *tar.Header {
		return &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}
	}
	cases := map[string][]*tar.Header{
		"parent traversal":  {file("home/../../etc/passwd")},
		"absolute path":     {file("/etc/passwd")},
		"unknown root":      {file("etc/passwd")},
		"device file":       {{Name: "home/dev", Typeflag: tar.TypeChar, Mode: 0o600}},
		"write via symlink": {{Name: "home/escape", Typeflag: tar.TypeSymlink, Linkname: "/tmp"}, file("home/escape/owned")},
		"hard link":         {{Name: "home/hl", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			roots := Roots{"home": filepath.Join(base, "home"), "workspace": filepath.Join(base, "workspace")}
			for _, d := range roots {
				_ = os.MkdirAll(d, 0o700)
			}
			if err := Unpack(unsafeArchive(t, entries...), roots); err == nil {
				t.Fatal("unsafe archive was accepted")
			}
			if _, err := os.Stat("/tmp/owned"); err == nil {
				t.Fatal("a file was written outside the root")
			}
		})
	}
	// setuid / setgid 位被去掉。
	base := t.TempDir()
	roots := Roots{"home": filepath.Join(base, "home"), "workspace": filepath.Join(base, "workspace")}
	for _, d := range roots {
		_ = os.MkdirAll(d, 0o700)
	}
	if err := Unpack(unsafeArchive(t,
		&tar.Header{Name: "home/", Typeflag: tar.TypeDir, Mode: 0o700},
		&tar.Header{Name: "workspace/", Typeflag: tar.TypeDir, Mode: 0o700},
		&tar.Header{Name: "home/suid", Typeflag: tar.TypeReg, Mode: 0o4755, Size: 1}), roots); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(filepath.Join(roots["home"], "suid")); info.Mode()&fs.ModeSetuid != 0 || info.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v", info.Mode())
	}
}
