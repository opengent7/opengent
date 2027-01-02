//nolint:gosec // Restore tests deliberately exercise archived paths and permissions.
package snapshot

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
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
	if err := unpackTarWithSync(bytes.NewReader(archive.Bytes()), dst, true); err != nil {
		t.Fatal(err)
	}
	checkRestoreFile(t, filepath.Join(dst["home"], "a.txt"), "alpha")
	checkRestoreFile(t, filepath.Join(dst["workspace"], "sub", "b.txt"), "beta")
}

func TestRestoreTinyFilesBulkSync(t *testing.T) {
	t.Parallel()
	src := restoreRoots(t)
	for i := range 20 {
		dir := filepath.Join(src["workspace"], fmt.Sprintf("d%02d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := range 20 {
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
	if count != 400 {
		t.Fatalf("restored %d files, want 400", count)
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

type readTrackReader struct {
	r      io.Reader
	onRead func()
	once   sync.Once
}

func (r *readTrackReader) Read(p []byte) (int, error) {
	r.once.Do(func() {
		if r.onRead != nil {
			r.onRead()
		}
	})
	return r.r.Read(p)
}

func buildPermissionMatrixArchive(t *testing.T, mtime time.Time) []byte {
	t.Helper()
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	writeDir := func(name string, mode int64) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: mode, ModTime: mtime}); err != nil {
			t.Fatal(err)
		}
	}
	writeReg := func(name string, mode int64, body string) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(body)), ModTime: mtime}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	writeDir("home/", 0o700)
	writeReg("home/zero.txt", 0o000, "zero-content")
	writeReg("home/ro.txt", 0o444, "ro-content")
	if err := tw.WriteHeader(&tar.Header{Name: "home/link", Typeflag: tar.TypeSymlink, Linkname: "ro.txt", Mode: 0o777, ModTime: mtime}); err != nil {
		t.Fatal(err)
	}
	writeDir("workspace/", 0o700)
	writeDir("workspace/d000/", 0o000)
	writeDir("workspace/d000/d100/", 0o100)
	writeReg("workspace/d000/d100/f000.txt", 0o000, "nested-zero")
	writeDir("workspace/d500/", 0o500)
	writeReg("workspace/d500/inner.txt", 0o600, "inner-content")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

func cleanupPermissionMatrix(dst Roots) {
	_ = os.Chmod(filepath.Join(dst["home"], "zero.txt"), 0o600)
	_ = os.Chmod(filepath.Join(dst["workspace"], "d000"), 0o700)
	_ = os.Chmod(filepath.Join(dst["workspace"], "d000", "d100"), 0o700)
	_ = os.Chmod(filepath.Join(dst["workspace"], "d000", "d100", "f000.txt"), 0o600)
	_ = os.Chmod(filepath.Join(dst["workspace"], "d500"), 0o700)
}

func TestRestoreBulkSyncFSPreOpensFDsBeforeWrites(t *testing.T) {
	src := restoreRoots(t)
	restoreFile(t, filepath.Join(src["home"], "a.txt"), "alpha")
	restoreFile(t, filepath.Join(src["workspace"], "b.txt"), "beta")
	var archive bytes.Buffer
	if err := PackTar(&archive, src); err != nil {
		t.Fatal(err)
	}

	dst := restoreRoots(t)
	var (
		mu             sync.Mutex
		tarReadStarted bool
		openedBefore   []int
		openedAfter    []int
		syncedFDs      []int
	)
	devMap := map[string]uint64{"home": 101, "workspace": 202}
	policy := restoreSyncStrategy{
		bulkSync: true,
		deviceID: func(rootName string, f *os.File) (uint64, bool) {
			mu.Lock()
			defer mu.Unlock()
			fd := int(f.Fd())
			if tarReadStarted {
				openedAfter = append(openedAfter, fd)
			} else {
				openedBefore = append(openedBefore, fd)
			}
			return devMap[rootName], true
		},
		syncFS: func(fd int) error {
			mu.Lock()
			defer mu.Unlock()
			syncedFDs = append(syncedFDs, fd)
			return nil
		},
	}

	tr := &readTrackReader{
		r: bytes.NewReader(archive.Bytes()),
		onRead: func() {
			mu.Lock()
			tarReadStarted = true
			mu.Unlock()
		},
	}
	if err := restoreArchiveWithStrategy(tr, dst, nil, policy); err != nil {
		t.Fatal(err)
	}
	if len(openedBefore) != 2 || len(openedAfter) != 0 {
		t.Fatalf("sync FDs must be opened before staging writes: before=%v after=%v", openedBefore, openedAfter)
	}
	if len(syncedFDs) != 4 {
		t.Fatalf("expected 2 pre-publish + 2 post-publish syncFS calls, got %v", syncedFDs)
	}
	if syncedFDs[0] != openedBefore[0] || syncedFDs[1] != openedBefore[1] ||
		syncedFDs[2] != openedBefore[0] || syncedFDs[3] != openedBefore[1] {
		t.Fatalf("syncFS did not reuse pre-opened FDs: opened=%v synced=%v", openedBefore, syncedFDs)
	}
}

func TestRestoreFallbackRestoresModeAndMtimeBeforeFsync(t *testing.T) {
	mtime := time.Date(2025, 6, 15, 10, 30, 0, 0, time.UTC)
	archive := buildPermissionMatrixArchive(t, mtime)
	dst := restoreRoots(t)
	t.Cleanup(func() { cleanupPermissionMatrix(dst) })

	wantModes := map[string]fs.FileMode{
		"zero.txt": 0o000,
		"ro.txt":   0o444,
		"d000":     0o000,
		"d100":     0o100,
		"f000.txt": 0o000,
		"d500":     0o500,
	}
	var (
		syncMu     sync.Mutex
		seenAtSync = map[string]fs.FileMode{}
		syncErr    error
	)

	policy := restoreSyncStrategy{
		bulkSync: true,
		syncFS:   func(int) error { return errSyncFSUnsupported },
		syncFileFn: func(f *os.File) error {
			info, err := f.Stat()
			if err == nil {
				base := filepath.Base(f.Name())
				if want, ok := wantModes[base]; ok {
					syncMu.Lock()
					seenAtSync[base] = info.Mode().Perm()
					if info.Mode().Perm() != want {
						syncErr = errors.Join(syncErr, fmt.Errorf("%s synced with mode %o, want %o", base, info.Mode().Perm(), want))
					}
					if !info.ModTime().Equal(mtime) {
						syncErr = errors.Join(syncErr, fmt.Errorf("%s synced with mtime %v, want %v", base, info.ModTime(), mtime))
					}
					syncMu.Unlock()
				}
			}
			return syncAndCloseRestore(f)
		},
	}

	if err := restoreArchiveWithStrategy(bytes.NewReader(archive), dst, nil, policy); err != nil {
		t.Fatalf("fallback restore failed on nested 0000/0100/0500 tree: %v", err)
	}
	if syncErr != nil {
		t.Fatalf("mode/mtime was not restored before fsync:\n%v", syncErr)
	}
	for name, want := range wantModes {
		got, ok := seenAtSync[name]
		if !ok || got != want {
			t.Fatalf("entry %s not observed with mode %o at fsync (seen=%v, got=%o)", name, want, ok, got)
		}
	}

	linkTarget, err := os.Readlink(filepath.Join(dst["home"], "link"))
	if err != nil || linkTarget != "ro.txt" {
		t.Fatalf("symlink = %q, %v; want ro.txt", linkTarget, err)
	}
	if err := os.Chmod(filepath.Join(dst["workspace"], "d000"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dst["workspace"], "d000", "d100"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dst["workspace"], "d000", "d100", "f000.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkRestoreFile(t, filepath.Join(dst["workspace"], "d000", "d100", "f000.txt"), "nested-zero")
	checkRestoreFile(t, filepath.Join(dst["workspace"], "d500", "inner.txt"), "inner-content")
}

func TestRestoreCrossFilesystemMatrix(t *testing.T) {
	mtime := time.Date(2025, 7, 1, 8, 0, 0, 0, time.UTC)
	archive := buildPermissionMatrixArchive(t, mtime)
	devByRoot := map[string]uint64{"home": 1001, "workspace": 2002}

	t.Run("distinct_devices_both_succeed", func(t *testing.T) {
		dst := restoreRoots(t)
		t.Cleanup(func() { cleanupPermissionMatrix(dst) })
		fdToDev := map[int]uint64{}
		var seq []uint64
		policy := restoreSyncStrategy{
			bulkSync: true,
			deviceID: func(rootName string, f *os.File) (uint64, bool) {
				dev := devByRoot[rootName]
				fdToDev[int(f.Fd())] = dev
				return dev, true
			},
			syncFS: func(fd int) error {
				seq = append(seq, fdToDev[fd])
				return nil
			},
		}
		if err := restoreArchiveWithStrategy(bytes.NewReader(archive), dst, nil, policy); err != nil {
			t.Fatal(err)
		}
		want := []uint64{1001, 2002, 1001, 2002}
		if len(seq) != len(want) {
			t.Fatalf("syncFS sequence = %v, want %v", seq, want)
		}
		for i := range want {
			if seq[i] != want[i] {
				t.Fatalf("syncFS sequence[%d] = %d, want %d (full=%v)", i, seq[i], want[i], seq)
			}
		}
	})

	t.Run("dev1_ok_dev2_eio_preserves_both_live_volumes", func(t *testing.T) {
		dst := restoreRoots(t)
		for _, dir := range dst {
			restoreFile(t, filepath.Join(dir, "live.txt"), "untouched")
		}
		fdToDev := map[int]uint64{}
		policy := restoreSyncStrategy{
			bulkSync: true,
			deviceID: func(rootName string, f *os.File) (uint64, bool) {
				dev := devByRoot[rootName]
				fdToDev[int(f.Fd())] = dev
				return dev, true
			},
			syncFS: func(fd int) error {
				if fdToDev[fd] == 2002 {
					return syscall.EIO
				}
				return nil
			},
		}
		err := restoreArchiveWithStrategy(bytes.NewReader(archive), dst, nil, policy)
		if !errors.Is(err, syscall.EIO) {
			t.Fatalf("err = %v, want EIO", err)
		}
		for _, dir := range dst {
			checkRestoreFile(t, filepath.Join(dir, "live.txt"), "untouched")
			entries, rerr := os.ReadDir(dir)
			if rerr != nil || len(entries) != 1 {
				t.Fatalf("staging leaked after dev2 EIO: entries=%v err=%v", entries, rerr)
			}
		}
	})

	t.Run("dev1_ok_dev2_enosys_runs_full_fallback", func(t *testing.T) {
		dst := restoreRoots(t)
		t.Cleanup(func() { cleanupPermissionMatrix(dst) })
		fdToDev := map[int]uint64{}
		var fallbackCount atomic.Int32
		policy := restoreSyncStrategy{
			bulkSync: true,
			deviceID: func(rootName string, f *os.File) (uint64, bool) {
				dev := devByRoot[rootName]
				fdToDev[int(f.Fd())] = dev
				return dev, true
			},
			syncFS: func(fd int) error {
				if fdToDev[fd] == 2002 {
					return errSyncFSUnsupported
				}
				return nil
			},
			syncFileFn: func(f *os.File) error {
				fallbackCount.Add(1)
				return syncAndCloseRestore(f)
			},
		}
		if err := restoreArchiveWithStrategy(bytes.NewReader(archive), dst, nil, policy); err != nil {
			t.Fatalf("partial unsupported syncfs fallback failed: %v", err)
		}
		if fallbackCount.Load() < 8 {
			t.Fatalf("expected full tree fallback syncs across both roots, got %d", fallbackCount.Load())
		}
		checkRestoreFile(t, filepath.Join(dst["home"], "ro.txt"), "ro-content")
		checkRestoreFile(t, filepath.Join(dst["workspace"], "d500", "inner.txt"), "inner-content")
	})

	t.Run("pre_publish_ok_post_publish_eio_propagates", func(t *testing.T) {
		dst := restoreRoots(t)
		t.Cleanup(func() { cleanupPermissionMatrix(dst) })
		var calls atomic.Int32
		policy := restoreSyncStrategy{
			bulkSync: true,
			deviceID: func(rootName string, _ *os.File) (uint64, bool) {
				return devByRoot[rootName], true
			},
			syncFS: func(int) error {
				if calls.Add(1) == 4 {
					return syscall.EIO
				}
				return nil
			},
		}
		err := restoreArchiveWithStrategy(bytes.NewReader(archive), dst, nil, policy)
		if !errors.Is(err, syscall.EIO) {
			t.Fatalf("err = %v, want post-publish EIO", err)
		}
	})
}

func TestRestoreDeepTreeLRUEvictionAndReset(t *testing.T) {
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	mtime := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	writeDir := func(name string, mode int64) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: mode, ModTime: mtime}); err != nil {
			t.Fatal(err)
		}
	}
	writeFile := func(name string, mode int64, body string, tm time.Time) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(body)), ModTime: tm}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	writeDir("home/", 0o700)
	writeDir("workspace/", 0o700)
	for i := range 90 {
		dir := fmt.Sprintf("workspace/d%03d/", i)
		writeDir(dir, 0o700)
		writeFile(fmt.Sprintf("%sf.txt", dir), 0o600, fmt.Sprintf("v-%d", i), mtime)
	}
	writeFile("home/dup.txt", 0o644, "first", mtime)
	writeFile("home/dup.txt", 0o600, "second", mtime)
	writeFile("home/zero-time.txt", 0o600, "zt", time.Time{})
	writeFile("home/sticky.txt", 0o1600, "st", mtime)

	deep := "workspace"
	for i := range 70 {
		deep += fmt.Sprintf("/n%02d", i)
		writeDir(deep+"/", 0o700)
	}
	writeFile(deep+"/leaf.txt", 0o600, "deep-leaf", mtime)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	dst := restoreRoots(t)
	policy := restoreSyncStrategy{
		bulkSync: true,
		syncFS:   func(int) error { return errSyncFSUnsupported },
	}
	for range 2 {
		if err := restoreArchiveWithStrategy(bytes.NewReader(archive.Bytes()), dst, nil, policy); err != nil {
			t.Fatalf("restoreArchiveWithStrategy failed: %v", err)
		}
	}
	checkRestoreFile(t, filepath.Join(dst["home"], "dup.txt"), "second")
	info, err := os.Stat(filepath.Join(dst["home"], "dup.txt"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("dup.txt mode = %o, err=%v; want 0600", info.Mode().Perm(), err)
	}
	stInfo, err := os.Stat(filepath.Join(dst["home"], "sticky.txt"))
	if err != nil || stInfo.Mode()&fs.ModeSticky == 0 {
		t.Fatalf("sticky.txt mode = %v, err=%v; want ModeSticky", stInfo.Mode(), err)
	}
	leafPath := dst["workspace"]
	for i := range 70 {
		leafPath = filepath.Join(leafPath, fmt.Sprintf("n%02d", i))
	}
	checkRestoreFile(t, filepath.Join(leafPath, "leaf.txt"), "deep-leaf")
}

func TestUnpackRejectsFileThenDirConflict(t *testing.T) {
	mtime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	buildConflictTar := func(t *testing.T, cachedParent bool) []byte {
		t.Helper()
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		writeDir := func(name string) {
			if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o700, ModTime: mtime}); err != nil {
				t.Fatal(err)
			}
		}
		writeReg := func(name, body string) {
			if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body)), ModTime: mtime}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(body)); err != nil {
				t.Fatal(err)
			}
		}
		writeDir("home/")
		writeDir("workspace/")
		if cachedParent {
			writeDir("workspace/sub/")
			writeReg("workspace/sub/keep.txt", "keep")
			writeReg("workspace/sub/a", "regular-file")
			writeDir("workspace/sub/a/")
		} else {
			writeReg("workspace/a", "regular-file")
			writeDir("workspace/a/")
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	for _, layout := range []struct {
		name         string
		cachedParent bool
	}{
		{name: "top_level_file_then_dir", cachedParent: false},
		{name: "cached_parent_file_then_dir", cachedParent: true},
	} {
		archive := buildConflictTar(t, layout.cachedParent)
		for _, mode := range []struct {
			name     string
			bulkSync bool
		}{
			{name: "bulk_sync_false_entries", bulkSync: true},
			{name: "fallback_sync_true_entries", bulkSync: false},
		} {
			t.Run(layout.name+"/"+mode.name, func(t *testing.T) {
				dst := restoreRoots(t)
				policy := restoreSyncStrategy{
					bulkSync: mode.bulkSync,
					syncFS:   func(int) error { return nil },
				}
				if err := restoreArchiveWithStrategy(bytes.NewReader(archive), dst, nil, policy); err == nil {
					t.Fatal("expected file-then-dir conflict to fail unpack")
				}
			})
		}
	}
}

func TestRestoreMtimePrecisionMatrix(t *testing.T) {
	cases := []struct {
		name  string
		mtime time.Time
	}{
		{name: "pre_epoch_whole_second", mtime: time.Unix(-10, 0).UTC()},
		{name: "pre_epoch_us_aligned", mtime: time.Unix(-1, 999999000).UTC()},
		{name: "epoch_zero", mtime: time.Unix(0, 0).UTC()},
		{name: "positive_us_aligned", mtime: time.Unix(1_700_000_000, 123456000).UTC()},
		{name: "positive_sub_us", mtime: time.Unix(1_700_000_000, 123456789).UTC()},
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dirTime := time.Unix(1_700_000_000, 0).UTC()
	for _, d := range []string{"home/", "workspace/"} {
		if err := tw.WriteHeader(&tar.Header{Name: d, Typeflag: tar.TypeDir, Mode: 0o700, ModTime: dirTime}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range cases {
		body := []byte(tc.name)
		if err := tw.WriteHeader(&tar.Header{
			Name:     "workspace/" + tc.name + ".txt",
			Typeflag: tar.TypeReg,
			Mode:     0o600,
			Size:     int64(len(body)),
			ModTime:  tc.mtime,
			Format:   tar.FormatPAX,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []struct {
		name     string
		bulkSync bool
	}{
		{name: "bulk_sync", bulkSync: true},
		{name: "sync_entries", bulkSync: false},
	} {
		t.Run(mode.name, func(t *testing.T) {
			dst := restoreRoots(t)
			policy := restoreSyncStrategy{
				bulkSync: mode.bulkSync,
				syncFS:   func(int) error { return nil },
			}
			if err := restoreArchiveWithStrategy(bytes.NewReader(buf.Bytes()), dst, nil, policy); err != nil {
				t.Fatalf("restoreArchiveWithStrategy: %v", err)
			}
			for _, tc := range cases {
				info, err := os.Stat(filepath.Join(dst["workspace"], tc.name+".txt"))
				if err != nil {
					t.Fatal(err)
				}
				if !info.ModTime().Equal(tc.mtime) {
					t.Fatalf("%s: got mtime %v (unix=%d, ns=%d), want %v (unix=%d, ns=%d)",
						tc.name,
						info.ModTime().UTC(), info.ModTime().Unix(), info.ModTime().Nanosecond(),
						tc.mtime, tc.mtime.Unix(), tc.mtime.Nanosecond())
				}
			}
		})
	}
}

type fakeModeFileInfo struct {
	mode fs.FileMode
}

func (f fakeModeFileInfo) Name() string       { return "fake" }
func (f fakeModeFileInfo) Size() int64        { return 0 }
func (f fakeModeFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeModeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeModeFileInfo) IsDir() bool        { return false }
func (f fakeModeFileInfo) Sys() any           { return nil }

func TestCreateModeProberScopeAndStatFailure(t *testing.T) {
	t.Run("distinct_modes_across_roots_and_parent_dirs", func(t *testing.T) {
		var currentMode fs.FileMode
		statCalls := 0
		prober := newCreateModeProber(func(*os.File) (fs.FileInfo, error) {
			statCalls++
			return fakeModeFileInfo{mode: currentMode}, nil
		})

		currentMode = 0o600
		if !prober.matchesCreated("home", ".", nil, 0o600) {
			t.Fatal("home/. created 0600 should match 0600")
		}
		if !prober.matchesCreated("home", ".", nil, 0o600) {
			t.Fatal("cached home/. should match 0600 without re-stat")
		}
		if statCalls != 1 {
			t.Fatalf("statCalls = %d, want 1", statCalls)
		}

		currentMode = 0o640
		if prober.matchesCreated("workspace", ".", nil, 0o600) {
			t.Fatal("workspace/. created 0640 must NOT match 0600 from home/.")
		}
		if !prober.matchesCreated("workspace", ".", nil, 0o640) {
			t.Fatal("workspace/. created 0640 should match 0640")
		}

		currentMode = 0o600
		if !prober.matchesCreated("workspace", "subA", nil, 0o600) {
			t.Fatal("workspace/subA created 0600 should match 0600")
		}
		currentMode = 0o644
		if prober.matchesCreated("workspace", "subB", nil, 0o600) {
			t.Fatal("workspace/subB created 0644 must NOT match 0600 from workspace/subA")
		}
		if statCalls != 4 {
			t.Fatalf("statCalls = %d, want 4 (one per distinct (top, parentDir))", statCalls)
		}
	})

	t.Run("failed_stat_never_marks_probed_and_never_skips_chmod", func(t *testing.T) {
		failStat := true
		statCalls := 0
		prober := newCreateModeProber(func(*os.File) (fs.FileInfo, error) {
			statCalls++
			if failStat {
				return nil, errors.New("stat failed")
			}
			return fakeModeFileInfo{mode: 0o600}, nil
		})

		if prober.matchesCreated("home", ".", nil, 0o000) {
			t.Fatal("failed Stat must never match 0000")
		}
		if prober.matchesCreated("home", ".", nil, 0o600) {
			t.Fatal("failed Stat must never match 0600")
		}
		if statCalls != 2 {
			t.Fatalf("statCalls = %d, want 2 (failed probe must not cache)", statCalls)
		}

		failStat = false
		if !prober.matchesCreated("home", ".", nil, 0o600) {
			t.Fatal("subsequent successful Stat should cache and match 0600")
		}
		if prober.matchesCreated("home", ".", nil, 0o000) {
			t.Fatal("cached 0600 must not match 0000")
		}
		if statCalls != 3 {
			t.Fatalf("statCalls = %d, want 3", statCalls)
		}
	})

	t.Run("special_bits_always_require_chmod", func(t *testing.T) {
		prober := newCreateModeProber(func(*os.File) (fs.FileInfo, error) {
			return fakeModeFileInfo{mode: 0o600 | fs.ModeSetgid}, nil
		})
		for _, target := range []fs.FileMode{0o600 | fs.ModeSticky, 0o600 | fs.ModeSetuid, 0o600 | fs.ModeSetgid} {
			if prober.matchesCreated("home", "dir", nil, target) {
				t.Fatalf("special bit target %v must never skip Chmod", target)
			}
		}
		if prober.matchesCreated("home", "dir", nil, 0o600) {
			t.Fatal("actual mode with setgid bit must not match plain 0600")
		}
	})
}
