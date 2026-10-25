//nolint:gosec // Restore tests deliberately exercise archived paths and permissions.
package snapshot

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func restoreRoots(t *testing.T) Roots {
	t.Helper()
	base := t.TempDir()
	roots := Roots{"home": filepath.Join(base, "home"), "workspace": filepath.Join(base, "workspace")}
	for _, dir := range roots {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return roots
}

func restoreFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkRestoreFile(t *testing.T, name, want string) {
	t.Helper()
	got, err := os.ReadFile(name)
	if err != nil || string(got) != want {
		t.Fatalf("%s = %q, %v; want %q", name, got, err, want)
	}
}

func TestRestoreReplacesRetainedTrees(t *testing.T) {
	src := restoreRoots(t)
	for _, dir := range src {
		restoreFile(t, filepath.Join(dir, "file"), "snapshot")
		restoreFile(t, filepath.Join(dir, "directory", "nested"), "snapshot directory")
		if err := os.Symlink("file", filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
	}
	var archive bytes.Buffer
	if err := PackTar(&archive, src); err != nil {
		t.Fatal(err)
	}
	dst := restoreRoots(t)
	outside := filepath.Join(t.TempDir(), "keep")
	restoreFile(t, outside, "outside")
	for _, dir := range dst {
		restoreFile(t, filepath.Join(dir, "newer"), "must disappear")
		restoreFile(t, filepath.Join(dir, "readonly", "old"), "must disappear")
		if err := os.Chmod(filepath.Join(dir, "readonly"), 0o500); err != nil {
			t.Fatal(err)
		}
		// Both file/directory changes and an existing symlink must be replaced.
		restoreFile(t, filepath.Join(dir, "directory"), "used to be a file")
		restoreFile(t, filepath.Join(dir, "file", "nested"), "used to be a directory")
		if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		if err := UnpackTar(bytes.NewReader(archive.Bytes()), dst); err != nil {
			t.Fatal(err)
		}
		for _, dir := range dst {
			checkRestoreFile(t, filepath.Join(dir, "file"), "snapshot")
			checkRestoreFile(t, filepath.Join(dir, "directory", "nested"), "snapshot directory")
			checkRestoreFile(t, filepath.Join(dir, "link"), "snapshot")
			for _, name := range []string{"newer", "readonly"} {
				if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("old entry %s remains: %v", name, err)
				}
			}
		}
		checkRestoreFile(t, outside, "outside")
	}
}

type failedRestoreTail struct{ err error }

func (r failedRestoreTail) Read([]byte) (int, error) { return 0, r.err }

func TestRestoreValidationFailureKeepsBothVolumes(t *testing.T) {
	src := restoreRoots(t)
	for _, dir := range src {
		restoreFile(t, filepath.Join(dir, "state"), "restored")
	}
	var archive bytes.Buffer
	if err := PackTar(&archive, src); err != nil {
		t.Fatal(err)
	}
	good := archive.Bytes()
	corrupt := bytes.Clone(good)
	corrupt[0] ^= 0x80
	var missing bytes.Buffer
	tw := tar.NewWriter(&missing)
	if err := tw.WriteHeader(&tar.Header{Name: "home/", Typeflag: tar.TypeDir, Mode: 0o700}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	endFailure := errors.New("authentication failed at the end of the encrypted stream")
	cases := map[string]func() io.Reader{
		"empty":                                func() io.Reader { return bytes.NewReader(nil) },
		"header corruption":                    func() io.Reader { return bytes.NewReader(corrupt) },
		"body truncation":                      func() io.Reader { return bytes.NewReader(good[:1200]) },
		"missing end marker at entry boundary": func() io.Reader { return bytes.NewReader(good[:len(good)-1024]) },
		"one zero block":                       func() io.Reader { return bytes.NewReader(good[:len(good)-512]) },
		"missing workspace":                    func() io.Reader { return bytes.NewReader(missing.Bytes()) },
		"late authentication failure": func() io.Reader {
			return io.MultiReader(bytes.NewReader(good), failedRestoreTail{endFailure})
		},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			dst := restoreRoots(t)
			for _, dir := range dst {
				restoreFile(t, filepath.Join(dir, "state"), "original")
				// A user's similarly named file must survive failed staging cleanup.
				restoreFile(t, filepath.Join(dir, ".opengent-restore-user"), "user")
			}
			for range 3 {
				if err := UnpackTar(input(), dst); err == nil {
					t.Fatal("invalid archive was accepted")
				}
				for _, dir := range dst {
					checkRestoreFile(t, filepath.Join(dir, "state"), "original")
					checkRestoreFile(t, filepath.Join(dir, ".opengent-restore-user"), "user")
					entries, err := os.ReadDir(dir)
					if err != nil || len(entries) != 2 {
						t.Fatalf("staging leaked after failed restore: %v, %v", entries, err)
					}
				}
			}
			if err := UnpackTar(bytes.NewReader(good), dst); err != nil {
				t.Fatalf("valid retry: %v", err)
			}
			for _, dir := range dst {
				checkRestoreFile(t, filepath.Join(dir, "state"), "restored")
			}
		})
	}
}

func TestCompressedRestoreValidatesStreamBeforeReplacement(t *testing.T) {
	src := restoreRoots(t)
	for _, dir := range src {
		restoreFile(t, filepath.Join(dir, "state"), "snapshot")
	}
	var raw bytes.Buffer
	if err := PackTar(&raw, src); err != nil {
		t.Fatal(err)
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderCRC(true))
	if err != nil {
		t.Fatal(err)
	}
	data := enc.EncodeAll(raw.Bytes(), nil)
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	bad := bytes.Clone(data)
	bad[len(bad)-1] ^= 1
	lateError := errors.New("compressed source failed after its last data frame")
	inputs := map[string]func() io.Reader{
		"checksum":  func() io.Reader { return bytes.NewReader(bad) },
		"truncated": func() io.Reader { return bytes.NewReader(data[:len(data)-1]) },
		"trailing error": func() io.Reader {
			return io.MultiReader(bytes.NewReader(data), failedRestoreTail{lateError})
		},
	}
	for name, input := range inputs {
		t.Run(name, func(t *testing.T) {
			dst := restoreRoots(t)
			for _, dir := range dst {
				restoreFile(t, filepath.Join(dir, "state"), "original")
			}
			if err := Unpack(input(), dst); err == nil {
				t.Fatal("corrupt compressed archive accepted")
			}
			for _, dir := range dst {
				checkRestoreFile(t, filepath.Join(dir, "state"), "original")
			}
			if err := Unpack(bytes.NewReader(data), dst); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEncryptedRestoreSourceFailurePreservesExistingData(t *testing.T) {
	src := restoreRoots(t)
	for _, dir := range src {
		restoreFile(t, filepath.Join(dir, "state"), "snapshot")
	}
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	var encrypted bytes.Buffer
	enc, err := NewEncrypter(&encrypted, key, "snp_source_failure")
	if err != nil {
		t.Fatal(err)
	}
	if err := Pack(enc, src); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	sourceFailure := errors.New("snapshot source failed after its final encrypted chunk")
	source := io.MultiReader(bytes.NewReader(encrypted.Bytes()), failedRestoreTail{sourceFailure})
	dec, err := NewDecrypter(source, key, "snp_source_failure")
	if err != nil {
		t.Fatal(err)
	}
	dst := restoreRoots(t)
	for _, dir := range dst {
		restoreFile(t, filepath.Join(dir, "state"), "original")
	}
	if err := Unpack(dec, dst); !errors.Is(err, sourceFailure) {
		t.Fatalf("restore error = %v, want %v", err, sourceFailure)
	}
	for _, dir := range dst {
		checkRestoreFile(t, filepath.Join(dir, "state"), "original")
	}
}

func TestRestoreSyncErrorIsReturned(t *testing.T) {
	// Pipes cannot be fsynced on Linux or macOS. Use a real kernel I/O error,
	// without adding fault-injection configuration to the restore API.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if err := syncAndCloseRestore(r); err == nil {
		t.Fatal("fsync failure must prevent successful restoration")
	}
	if _, err := r.Stat(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("failed fsync did not close the descriptor: %v", err)
	}
}

func TestRestoreDirectorySyncCannotFollowOutsideSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := syncRestoreDirectory(root, "link"); err == nil {
		t.Fatal("directory sync escaped the restore root")
	}
	// Real directory fsync must work on both supported development/test hosts.
	if err := syncRestoreDirectory(root, "."); err != nil {
		t.Fatal(err)
	}
}
