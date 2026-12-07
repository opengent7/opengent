package snapshot

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func TestPropSnapshotPackTarDeterminismAndRoundTrip(t *testing.T) {
	proptest.Check(t, 20, func(t *testing.T, g *proptest.Gen) {
		srcHome := t.TempDir()
		srcWork := t.TempDir()
		dstHome := t.TempDir()
		dstWork := t.TempDir()

		wantFiles := map[string][]byte{}
		wantLinks := map[string]string{}
		wantDirs := map[string]bool{}

		populate := func(rootName, rootDir string) {
			nDirs := g.Int(1, 3)
			dirs := []string{""}
			for range nDirs {
				sub := strings.ToLower(g.AlphaNum(2, 6))
				if g.Bool() {
					sub = filepath.Join(sub, strings.ToLower(g.AlphaNum(2, 5)))
				}
				full := filepath.Join(rootDir, sub)
				if err := os.MkdirAll(full, 0o750); err != nil {
					t.Fatal(err)
				}
				dirs = append(dirs, sub)
				wantDirs[rootName+"/"+filepath.ToSlash(sub)] = true
			}
			for range g.Int(2, 6) {
				d := proptest.OneOf(g, dirs...)
				fname := strings.ToLower(g.AlphaNum(2, 8)) + proptest.OneOf(g, ".txt", ".go", ".json")
				rel := filepath.Join(d, fname)
				full := filepath.Join(rootDir, rel)
				data := g.Bytes(0, 512)
				mode := fs.FileMode(0o640)
				if g.Bool() {
					mode = 0o750
				}
				if err := os.WriteFile(full, data, mode); err != nil {
					t.Fatal(err)
				}
				wantFiles[rootName+"/"+filepath.ToSlash(rel)] = data
			}
			// Add 1 relative symlink.
			linkName := "lnk_" + strings.ToLower(g.AlphaNum(2, 6))
			linkTarget := "target_" + strings.ToLower(g.AlphaNum(2, 6))
			if err := os.Symlink(linkTarget, filepath.Join(rootDir, linkName)); err != nil {
				t.Fatal(err)
			}
			wantLinks[rootName+"/"+linkName] = linkTarget
		}

		populate("home", srcHome)
		populate("workspace", srcWork)

		srcRoots := Roots{"home": srcHome, "workspace": srcWork}
		var tar1, tar2 bytes.Buffer
		if err := PackTar(&tar1, srcRoots); err != nil {
			t.Fatalf("PackTar 1: %v", err)
		}
		if err := PackTar(&tar2, srcRoots); err != nil {
			t.Fatalf("PackTar 2: %v", err)
		}
		// Compare entry order, metadata (excluding OS-updated atime), and body bytes for determinism.
		tr1, tr2 := tar.NewReader(bytes.NewReader(tar1.Bytes())), tar.NewReader(bytes.NewReader(tar2.Bytes()))
		for {
			h1, err1 := tr1.Next()
			h2, err2 := tr2.Next()
			if errors.Is(err1, io.EOF) && errors.Is(err2, io.EOF) {
				break
			}
			if err1 != nil || err2 != nil {
				t.Fatalf("PackTar determinism stream mismatch: err1=%v err2=%v", err1, err2)
			}
			if h1.Name != h2.Name || h1.Typeflag != h2.Typeflag || h1.Mode != h2.Mode ||
				h1.Size != h2.Size || h1.Linkname != h2.Linkname || !h1.ModTime.Equal(h2.ModTime) {
				t.Fatalf("PackTar non-deterministic header: %+v vs %+v", h1, h2)
			}
			b1, err1 := io.ReadAll(tr1)
			b2, err2 := io.ReadAll(tr2)
			if err1 != nil || err2 != nil || !bytes.Equal(b1, b2) {
				t.Fatalf("PackTar non-deterministic body for %q", h1.Name)
			}
		}

		dstRoots := Roots{"home": dstHome, "workspace": dstWork}
		if err := UnpackTar(bytes.NewReader(tar1.Bytes()), dstRoots); err != nil {
			t.Fatalf("UnpackTar: %v", err)
		}

		for key, want := range wantFiles {
			rootName, rel, _ := strings.Cut(key, "/")
			got, err := os.ReadFile(filepath.Join(dstRoots[rootName], filepath.FromSlash(rel)))
			if err != nil {
				t.Fatalf("missing unpacked file %q: %v", key, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("unpacked file %q content mismatch", key)
			}
		}
		for key, wantTarget := range wantLinks {
			rootName, rel, _ := strings.Cut(key, "/")
			gotTarget, err := os.Readlink(filepath.Join(dstRoots[rootName], filepath.FromSlash(rel)))
			if err != nil || gotTarget != wantTarget {
				t.Fatalf("unpacked symlink %q = %q (err=%v), want %q", key, gotTarget, err, wantTarget)
			}
		}
		for key := range wantDirs {
			rootName, rel, _ := strings.Cut(key, "/")
			st, err := os.Lstat(filepath.Join(dstRoots[rootName], filepath.FromSlash(rel)))
			if err != nil || !st.IsDir() {
				t.Fatalf("unpacked dir %q missing or not dir: err=%v", key, err)
			}
		}
	})
}

func TestPropSnapshotVanishingEntryPrecision(t *testing.T) {
	proptest.Check(t, 80, func(t *testing.T, g *proptest.Gen) {
		dir := t.TempDir()
		sub := "sub_" + strings.ToLower(g.AlphaNum(2, 6))
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}

		// Always create surviving regular files that must stay in the archive.
		keepFiles := map[string][]byte{
			"keep_" + strings.ToLower(g.AlphaNum(2, 6)):                     g.Bytes(1, 64),
			sub + "/keep_" + strings.ToLower(g.AlphaNum(2, 6)):              g.Bytes(1, 64),
			"prefix" + WriterTempPrefix + strings.ToLower(g.AlphaNum(2, 4)): g.Bytes(1, 32),
		}
		for rel, data := range keepFiles {
			if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}

		scenario := g.Int(0, 3)
		switch scenario {
		case 0:
			// Vanishing regular .og-tmp-* files (root and nested) MUST be skipped cleanly.
			vanishSet := map[string]bool{}
			for range g.Int(1, 3) {
				parent := dir
				if g.Bool() {
					parent = filepath.Join(dir, sub)
				}
				p := filepath.Join(parent, WriterTempPrefix+strings.ToLower(g.AlphaNum(4, 10)))
				if err := os.WriteFile(p, g.Bytes(1, 64), 0o600); err != nil {
					t.Fatal(err)
				}
				vanishSet[p] = true
			}
			var buf bytes.Buffer
			err := packTar(&buf, Roots{"home": dir}, func(p string) {
				if vanishSet[p] {
					_ = os.Remove(p)
				}
			})
			if err != nil {
				t.Fatalf("vanishing regular %s* files must be skipped, got err: %v", WriterTempPrefix, err)
			}
			// Verify all kept files are present and vanished temp files are absent.
			tr := tar.NewReader(&buf)
			seen := map[string][]byte{}
			for {
				hdr, rerr := tr.Next()
				if errors.Is(rerr, io.EOF) {
					break
				}
				if rerr != nil {
					t.Fatalf("read packed tar: %v", rerr)
				}
				if strings.HasPrefix(filepath.Base(hdr.Name), WriterTempPrefix) {
					t.Fatalf("vanished temp file %q still present in tar", hdr.Name)
				}
				if hdr.Typeflag == tar.TypeReg {
					b, rerr := io.ReadAll(tr)
					if rerr != nil {
						t.Fatal(rerr)
					}
					seen[hdr.Name] = b
				}
			}
			for rel, want := range keepFiles {
				got, ok := seen["home/"+rel]
				if !ok || !bytes.Equal(got, want) {
					t.Fatalf("surviving file %q missing or corrupted after temp file vanished", rel)
				}
			}

		case 1:
			// Vanishing non-temp regular file (including near-miss prefixes) MUST fail.
			nearMiss := proptest.OneOf(g,
				"regular_"+strings.ToLower(g.AlphaNum(3, 6)),
				".og-tm-"+strings.ToLower(g.AlphaNum(3, 6)),
				"x"+WriterTempPrefix+strings.ToLower(g.AlphaNum(3, 6)),
			)
			target := filepath.Join(dir, nearMiss)
			if err := os.WriteFile(target, []byte("important"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := packTar(io.Discard, Roots{"home": dir}, func(p string) {
				if p == target {
					_ = os.Remove(p)
				}
			})
			if err == nil {
				t.Fatalf("packTar succeeded when non-temp regular file %q vanished", nearMiss)
			}

		case 2:
			// Vanishing temp-prefixed directory MUST fail.
			tmpDir := filepath.Join(dir, WriterTempPrefix+"dir_"+strings.ToLower(g.AlphaNum(3, 6)))
			if err := os.MkdirAll(filepath.Join(tmpDir, "inner"), 0o700); err != nil {
				t.Fatal(err)
			}
			moved := filepath.Join(t.TempDir(), "moved")
			err := packTar(io.Discard, Roots{"home": dir}, func(p string) {
				if p == tmpDir {
					_ = os.Rename(p, moved)
				}
			})
			if err == nil {
				t.Fatalf("packTar succeeded when temp-prefixed directory %q vanished", tmpDir)
			}

		case 3:
			// Vanishing temp-prefixed symlink MUST fail.
			tmpLink := filepath.Join(dir, WriterTempPrefix+"lnk_"+strings.ToLower(g.AlphaNum(3, 6)))
			if err := os.Symlink("some-target", tmpLink); err != nil {
				t.Fatal(err)
			}
			err := packTar(io.Discard, Roots{"home": dir}, func(p string) {
				if p == tmpLink {
					_ = os.Remove(p)
				}
			})
			if err == nil {
				t.Fatalf("packTar succeeded when temp-prefixed symlink %q vanished", tmpLink)
			}
		}
	})
}

func TestPropSnapshotUnpackTarPreservesDestinationOnUnsafeArchive(t *testing.T) {
	proptest.Check(t, 60, func(t *testing.T, g *proptest.Gen) {
		dst := t.TempDir()
		existingFile := filepath.Join(dst, "preserve.txt")
		existingData := []byte("ORIGINAL_" + g.AlphaNum(8, 16))
		if err := os.WriteFile(existingFile, existingData, 0o600); err != nil {
			t.Fatal(err)
		}

		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		_ = tw.WriteHeader(&tar.Header{Name: "home/", Typeflag: tar.TypeDir, Mode: 0o755})
		badName := proptest.OneOf(g,
			"home/../escape.txt",
			"home/a/../../escape.txt",
			"other/file.txt",
			"/etc/passwd",
		)
		_ = tw.WriteHeader(&tar.Header{Name: badName, Typeflag: tar.TypeReg, Mode: 0o644, Size: 3})
		_, _ = tw.Write([]byte("bad"))
		_ = tw.Close()

		if err := UnpackTar(bytes.NewReader(buf.Bytes()), Roots{"home": dst}); !errors.Is(err, ErrUnsafeEntry) {
			t.Fatalf("expected ErrUnsafeEntry for %q, got %v", badName, err)
		}
		got, err := os.ReadFile(existingFile)
		if err != nil || !bytes.Equal(got, existingData) {
			t.Fatalf("existing destination data corrupted after failed UnpackTar: err=%v got=%q", err, got)
		}
	})
}
