//nolint:gosec // Restore tests deliberately exercise archived paths and permissions.
package snapshot

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestRestoreBulkSyncFSSuccessAndDeviceDedup(t *testing.T) {
	src := fixture(t)
	var archive bytes.Buffer
	if err := PackTar(&archive, src); err != nil {
		t.Fatal(err)
	}

	dst := restoreRoots(t)
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dst["workspace"], "readonly"), 0o755) })

	var calls atomic.Int32
	policy := restoreSyncStrategy{
		bulkSync: true,
		syncFS: func(fd int) error {
			if fd < 0 {
				return errors.New("invalid fd")
			}
			calls.Add(1)
			return nil
		},
	}

	if err := restoreArchiveWithStrategy(bytes.NewReader(archive.Bytes()), dst, nil, policy); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got < 1 || got > 2 {
		t.Fatalf("expected 1-2 deduplicated syncFS calls on same filesystem, got %d", got)
	}
	for name, dir := range src {
		compareTrees(t, dir, dst[name])
	}
}

func TestRestoreBulkSyncFSFallbackOnUnsupported(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	writeDir := func(name string, mode int64) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: mode, ModTime: now}); err != nil {
			t.Fatal(err)
		}
	}
	writeReg := func(name string, mode int64, body string) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(body)), ModTime: now}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	writeDir("home/", 0o700)
	writeReg("home/normal.txt", 0o644, "hello")
	writeReg("home/ro.txt", 0o444, "readonly-file")
	writeReg("home/zero.txt", 0o000, "no-perm")
	writeDir("workspace/", 0o700)
	writeDir("workspace/rodir/", 0o500)
	writeReg("workspace/rodir/nested.txt", 0o600, "nested")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	dst := restoreRoots(t)
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(dst["home"], "zero.txt"), 0o600)
		_ = os.Chmod(filepath.Join(dst["workspace"], "rodir"), 0o700)
	})

	var calls atomic.Int32
	policy := restoreSyncStrategy{
		bulkSync: true,
		syncFS: func(int) error {
			calls.Add(1)
			return errSyncFSUnsupported
		},
	}

	if err := restoreArchiveWithStrategy(bytes.NewReader(archive.Bytes()), dst, nil, policy); err != nil {
		t.Fatalf("fallback from unsupported syncfs failed: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 syncFS attempt before fallback, got %d", calls.Load())
	}
	checkRestoreFile(t, filepath.Join(dst["home"], "normal.txt"), "hello")
	checkRestoreFile(t, filepath.Join(dst["home"], "ro.txt"), "readonly-file")
	checkRestoreFile(t, filepath.Join(dst["workspace"], "rodir", "nested.txt"), "nested")

	info, err := os.Stat(filepath.Join(dst["home"], "zero.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o000 {
		t.Fatalf("zero.txt mode = %o, want 0000", info.Mode().Perm())
	}
	if err := os.Chmod(filepath.Join(dst["home"], "zero.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkRestoreFile(t, filepath.Join(dst["home"], "zero.txt"), "no-perm")
}

func TestRestoreBulkSyncFSErrorPreservesBothVolumes(t *testing.T) {
	src := restoreRoots(t)
	for _, dir := range src {
		restoreFile(t, filepath.Join(dir, "state"), "new-snapshot")
	}
	var archive bytes.Buffer
	if err := PackTar(&archive, src); err != nil {
		t.Fatal(err)
	}

	dst := restoreRoots(t)
	for _, dir := range dst {
		restoreFile(t, filepath.Join(dir, "state"), "original-live")
	}

	policy := restoreSyncStrategy{
		bulkSync: true,
		syncFS: func(int) error {
			return syscall.EIO
		},
	}
	err := restoreArchiveWithStrategy(bytes.NewReader(archive.Bytes()), dst, nil, policy)
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("err = %v, want EIO", err)
	}
	for _, dir := range dst {
		checkRestoreFile(t, filepath.Join(dir, "state"), "original-live")
		entries, rerr := os.ReadDir(dir)
		if rerr != nil || len(entries) != 1 {
			t.Fatalf("staging leaked after syncfs EIO: entries=%v err=%v", entries, rerr)
		}
	}
}

func TestUnpackTarOutsideStagedRestore(t *testing.T) {
	src := restoreRoots(t)
	restoreFile(t, filepath.Join(src["home"], "a.txt"), "alpha")
	restoreFile(t, filepath.Join(src["workspace"], "sub", "b.txt"), "beta")
	var archive bytes.Buffer
	if err := PackTar(&archive, src); err != nil {
		t.Fatal(err)
	}

	dst := restoreRoots(t)
	if err := unpackTar(bytes.NewReader(archive.Bytes()), dst); err != nil {
		t.Fatal(err)
	}
	checkRestoreFile(t, filepath.Join(dst["home"], "a.txt"), "alpha")
	checkRestoreFile(t, filepath.Join(dst["workspace"], "sub", "b.txt"), "beta")
}

func TestRestore10000TinyFilesBulkSync(t *testing.T) {
	src := restoreRoots(t)
	for i := range 100 {
		dir := filepath.Join(src["workspace"], fmt.Sprintf("d%02d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := range 100 {
			p := filepath.Join(dir, fmt.Sprintf("f%02d.txt", j))
			if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	var archive bytes.Buffer
	if err := PackTar(&archive, src); err != nil {
		t.Fatal(err)
	}

	dst := restoreRoots(t)
	policy := restoreSyncStrategy{
		bulkSync: true,
		syncFS:   func(int) error { return nil },
	}
	if err := restoreArchiveWithStrategy(bytes.NewReader(archive.Bytes()), dst, nil, policy); err != nil {
		t.Fatal(err)
	}

	var count int
	err := filepath.WalkDir(dst["workspace"], func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type().IsRegular() {
			count++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 10000 {
		t.Fatalf("restored %d files, want 10000", count)
	}
}

func TestRestoreHugeSingleFile(t *testing.T) {
	src := restoreRoots(t)
	big := pseudoRandom(16<<20+137, 77)
	if err := os.WriteFile(filepath.Join(src["workspace"], "big.bin"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := PackTar(&archive, src); err != nil {
		t.Fatal(err)
	}

	dst := restoreRoots(t)
	if err := UnpackTar(bytes.NewReader(archive.Bytes()), dst); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dst["workspace"], "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, big) {
		t.Fatal("huge single file content mismatch")
	}
}
