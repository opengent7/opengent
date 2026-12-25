package snapshot

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

type Roots map[string]string

var (
	ErrUnsafeEntry       = errors.New("snapshot: archive entry escapes its root or has an unsupported type")
	errSyncFSUnsupported = errors.New("snapshot: syncfs unsupported")
)

const (
	maxDecoderWindow = 64 << 20
	archiveCopyBuf   = 64 << 10
)

func Pack(w io.Writer, roots Roots) error {
	zw, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(min(4, max(1, runtime.GOMAXPROCS(0)))))
	if err != nil {
		return err
	}
	if err := PackTar(zw, roots); err != nil {
		_ = zw.Close()
		return err
	}
	return zw.Close()
}

func PackTar(w io.Writer, roots Roots) error {
	return packTar(w, roots, nil)
}

func packTar(w io.Writer, roots Roots, onEntry func(path string)) error {
	tw := tar.NewWriter(w)
	names := make([]string, 0, len(roots))
	for name := range roots {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := packRoot(tw, name, roots[name], onEntry); err != nil {
			return fmt.Errorf("pack %s: %w", name, err)
		}
	}
	return tw.Close()
}

const WriterTempPrefix = ".og-tmp-"

func vanished(p string, d fs.DirEntry, err error) bool {
	return d != nil && d.Type().IsRegular() && errors.Is(err, fs.ErrNotExist) && strings.HasPrefix(filepath.Base(p), WriterTempPrefix)
}

func packRoot(tw *tar.Writer, name, dir string, onEntry func(path string)) error {
	copyBuf := make([]byte, archiveCopyBuf)
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if onEntry != nil {
			onEntry(p)
		}
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		entry := path.Join(name, filepath.ToSlash(rel))
		info, err := d.Info()
		if vanished(p, d, err) {
			return nil
		}
		if err != nil {
			return err
		}
		var link string
		switch mode := info.Mode(); {
		case mode.IsDir(), mode.IsRegular():
		case mode&fs.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		default:
			return nil
		}
		var f *os.File
		if info.Mode().IsRegular() {
			if f, err = os.Open(p); vanished(p, d, err) { //nolint:gosec // 路径来自遍历快照目录
				return nil
			} else if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = entry
		if info.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		hdr.Format = tar.FormatPAX
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if f == nil || hdr.Size == 0 {
			return nil
		}
		written, err := io.CopyBuffer(tw, io.LimitReader(f, hdr.Size), copyBuf)
		if err != nil {
			return fmt.Errorf("%s: %w", entry, err)
		}
		if written != hdr.Size {
			return fmt.Errorf("%s: %w", entry, io.EOF)
		}
		return nil
	})
}

func Unpack(r io.Reader, roots Roots) error {
	input := &restoreSource{Reader: r}
	zr, err := zstd.NewReader(input, zstd.WithDecoderMaxWindow(maxDecoderWindow), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer zr.Close()
	return restoreArchive(zr, roots, func() error {
		// external: Compression decoders may stop at frame end without draining trailing auth tags from the underlying reader.
		_, err := io.Copy(io.Discard, input)
		return err
	})
}

func UnpackTar(r io.Reader, roots Roots) error {
	return restoreArchive(r, roots, nil)
}

type restoreSyncStrategy struct {
	bulkSync bool
	syncFS   func(fd int) error
}

func defaultRestoreSyncStrategy() restoreSyncStrategy {
	return restoreSyncStrategy{
		bulkSync: syncFSNative,
		syncFS:   syncFSFD,
	}
}

type restoreDestination struct {
	root     *os.Root
	stage    string
	mode     fs.FileMode
	writable bool
}

func restoreArchive(r io.Reader, roots Roots, verifySource func() error) error {
	return restoreArchiveWithStrategy(r, roots, verifySource, defaultRestoreSyncStrategy())
}

func restoreArchiveWithStrategy(r io.Reader, roots Roots, verifySource func() error, policy restoreSyncStrategy) error {
	staged := Roots{}
	destinations := map[string]*restoreDestination{}
	defer func() {
		for _, d := range destinations {
			if d.stage != "" {
				_ = removeRestoreEntry(d.root, d.stage)
			}
			if d.writable {
				_ = d.root.Chmod(".", d.mode)
			}
			_ = d.root.Close()
		}
	}()
	names := make([]string, 0, len(roots))
	for name, dir := range roots {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		info, err := root.Stat(".")
		if err != nil {
			_ = root.Close()
			return err
		}
		d := &restoreDestination{root: root, mode: info.Mode()}
		destinations[name] = d
		stage, err := os.MkdirTemp(dir, ".opengent-restore-")
		if errors.Is(err, fs.ErrPermission) {
			if err = root.Chmod(".", info.Mode()|0o700); err != nil {
				return err
			}
			d.writable = true
			stage, err = os.MkdirTemp(dir, ".opengent-restore-")
		}
		if err != nil {
			return err
		}
		d.stage = filepath.Base(stage)
		staged[name] = stage
		names = append(names, name)
	}
	if err := unpackTarWithSync(r, staged, !policy.bulkSync); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		return fmt.Errorf("finish snapshot stream: %w", err)
	}
	if verifySource != nil {
		if err := verifySource(); err != nil {
			return fmt.Errorf("verify snapshot source: %w", err)
		}
	}
	sort.Strings(names)
	bulkSynced := false
	if policy.bulkSync {
		var err error
		bulkSynced, err = syncStagedDestinations(destinations, names, policy.syncFS)
		if err != nil {
			return err
		}
	}
	needFinalBulkSync := false
	for _, name := range names {
		d := destinations[name]
		if err := syncRestoreDirectory(d.root, "."); err != nil {
			return err
		}
		info, err := d.root.Stat(d.stage)
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o700 != 0o700 {
			if err := d.root.Chmod(d.stage, info.Mode()|0o700); err != nil {
				return err
			}
		}
		old, err := restoreEntries(d.root, ".")
		if err != nil {
			return err
		}
		for _, entry := range old {
			if entry.Name() != d.stage {
				if err := removeRestoreEntry(d.root, entry.Name()); err != nil {
					return fmt.Errorf("reset %s: %w", name, err)
				}
			}
		}
		entries, err := restoreEntries(d.root, d.stage)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			from := path.Join(d.stage, entry.Name())
			var mode fs.FileMode
			var mtime time.Time
			chmodded := false
			if entry.IsDir() {
				entryInfo, err := entry.Info()
				if err != nil {
					return err
				}
				mode = entryInfo.Mode()
				mtime = entryInfo.ModTime()
				if mode.Perm()&0o700 != 0o700 {
					// external: Some host filesystems require write permission on the directory itself to allow rename.
					if err := d.root.Chmod(from, mode|0o700); err != nil {
						return err
					}
					chmodded = true
				}
			}
			if err := d.root.Rename(from, entry.Name()); err != nil {
				return fmt.Errorf("publish %s: %w", name, err)
			}
			if entry.IsDir() {
				if bulkSynced {
					if err := applyRestoreDirectoryMeta(d.root, entry.Name(), mode, mtime); err != nil {
						return err
					}
					needFinalBulkSync = true
				} else if chmodded {
					if err := finishRestoreDirectory(d.root, entry.Name(), mode, mtime); err != nil {
						return err
					}
				} else if err := applyRestoreDirectoryMeta(d.root, entry.Name(), mode, mtime); err != nil {
					return err
				}
			}
		}
		if err := d.root.Remove(d.stage); err != nil {
			return err
		}
		d.stage = ""
		if err := finishRestoreDirectory(d.root, ".", info.Mode(), info.ModTime()); err != nil {
			return err
		}
		d.mode = info.Mode()
		d.writable = false
	}
	if bulkSynced && needFinalBulkSync {
		if err := syncDestinationFilesystems(destinations, names, policy.syncFS); err != nil {
			return err
		}
	}
	return nil
}

func syncStagedDestinations(destinations map[string]*restoreDestination, names []string, syncFS func(fd int) error) (bool, error) {
	if syncFS == nil {
		return false, syncAllStagedTrees(destinations, names)
	}
	err := syncDestinationFilesystems(destinations, names, syncFS)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, errSyncFSUnsupported) {
		return false, syncAllStagedTrees(destinations, names)
	}
	return false, err
}

func syncDestinationFilesystems(destinations map[string]*restoreDestination, names []string, syncFS func(fd int) error) error {
	syncedDevs := make(map[uint64]bool, len(names))
	for _, name := range names {
		d := destinations[name]
		f, err := d.root.Open(".")
		if errors.Is(err, fs.ErrPermission) {
			if cerr := d.root.Chmod(".", d.mode|0o700); cerr != nil {
				return cerr
			}
			d.writable = true
			f, err = d.root.Open(".")
		}
		if err != nil {
			return err
		}
		dev, hasDev := fileDeviceID(f)
		if hasDev && syncedDevs[dev] {
			if cerr := f.Close(); cerr != nil {
				return cerr
			}
			continue
		}
		syncErr := syncFS(int(f.Fd()))
		runtime.KeepAlive(f)
		closeErr := f.Close()
		if syncErr != nil {
			return syncErr
		}
		if closeErr != nil {
			return closeErr
		}
		if hasDev {
			syncedDevs[dev] = true
		}
	}
	return nil
}

func syncAllStagedTrees(destinations map[string]*restoreDestination, names []string) error {
	for _, name := range names {
		d := destinations[name]
		if err := syncStagedTree(d.root, d.stage); err != nil {
			return err
		}
	}
	return nil
}

func syncStagedTree(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	mode := info.Mode()
	switch {
	case mode&fs.ModeSymlink != 0:
		return nil
	case mode.IsDir():
		chmodded := false
		if mode.Perm()&0o500 != 0o500 {
			if err := root.Chmod(name, mode|0o700); err != nil {
				return err
			}
			chmodded = true
		}
		entries, err := restoreEntries(root, name)
		if err != nil {
			if chmodded {
				_ = root.Chmod(name, mode)
				_ = root.Chtimes(name, info.ModTime(), info.ModTime())
			}
			return err
		}
		for _, entry := range entries {
			if err := syncStagedTree(root, path.Join(name, entry.Name())); err != nil {
				if chmodded {
					_ = root.Chmod(name, mode)
					_ = root.Chtimes(name, info.ModTime(), info.ModTime())
				}
				return err
			}
		}
		if chmodded {
			if err := root.Chmod(name, mode); err != nil {
				return err
			}
			if err := root.Chtimes(name, info.ModTime(), info.ModTime()); err != nil {
				return err
			}
		}
		return syncRestoreDirectory(root, name)
	case mode.IsRegular():
		f, err := root.Open(name)
		chmodded := false
		if errors.Is(err, fs.ErrPermission) {
			if cerr := root.Chmod(name, mode|0o400); cerr != nil {
				return cerr
			}
			chmodded = true
			f, err = root.Open(name)
		}
		if err != nil {
			if chmodded {
				_ = root.Chmod(name, mode)
				_ = root.Chtimes(name, info.ModTime(), info.ModTime())
			}
			return err
		}
		syncErr := syncAndCloseRestore(f)
		if chmodded {
			syncErr = errors.Join(syncErr, root.Chmod(name, mode), root.Chtimes(name, info.ModTime(), info.ModTime()))
		}
		return syncErr
	default:
		return nil
	}
}

func applyRestoreDirectoryMeta(root *os.Root, name string, mode fs.FileMode, mtime time.Time) error {
	if err := root.Chmod(name, mode); err != nil && (name != "." || !errors.Is(err, fs.ErrPermission)) {
		return err
	}
	if err := root.Chtimes(name, mtime, mtime); err != nil && (name != "." || !errors.Is(err, fs.ErrPermission)) {
		return err
	}
	return nil
}

func syncAndCloseRestore(f *os.File) error {
	return errors.Join(f.Sync(), f.Close())
}

func syncRestoreDirectory(root *os.Root, name string) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	return syncAndCloseRestore(f)
}

func finishRestoreDirectory(root *os.Root, name string, mode fs.FileMode, mtime time.Time) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	if err := root.Chmod(name, mode); err != nil && (name != "." || !errors.Is(err, fs.ErrPermission)) {
		return errors.Join(err, f.Close())
	}
	if err := root.Chtimes(name, mtime, mtime); err != nil && (name != "." || !errors.Is(err, fs.ErrPermission)) {
		return errors.Join(err, f.Close())
	}
	return syncAndCloseRestore(f)
}

func restoreEntries(root *os.Root, name string) ([]fs.DirEntry, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return f.ReadDir(-1)
}

func removeRestoreEntry(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := root.Chmod(name, info.Mode()|0o700); err != nil {
			return err
		}
		entries, err := restoreEntries(root, name)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := removeRestoreEntry(root, path.Join(name, entry.Name())); err != nil {
				return err
			}
		}
	}
	return root.Remove(name)
}

type archiveReader struct {
	io.Reader
	physicalEOF bool
}

type restoreSource struct {
	io.Reader
	failure error
}

func (r *restoreSource) Read(p []byte) (int, error) {
	if r.failure != nil {
		return 0, r.failure
	}
	n, err := r.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.failure = err
	}
	return n, err
}

func (r *archiveReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n == 0 && errors.Is(err, io.EOF) {
		r.physicalEOF = true
	}
	return n, err
}

func unpackTar(r io.Reader, roots Roots) error {
	return unpackTarWithSync(r, roots, true)
}

func unpackTarWithSync(r io.Reader, roots Roots, syncEntries bool) error {
	opened := map[string]*os.Root{}
	madeDirs := map[string]map[string]struct{}{}
	defer func() {
		for _, root := range opened {
			_ = root.Close()
		}
	}()
	type dirTime struct {
		root  *os.Root
		rel   string
		mode  fs.FileMode
		mtime time.Time
	}
	var dirs []dirTime
	copyBuf := make([]byte, archiveCopyBuf)
	ensureDir := func(top string, root *os.Root, dir string) error {
		if dir == "." || dir == "" {
			return nil
		}
		seen := madeDirs[top]
		if seen == nil {
			seen = map[string]struct{}{}
			madeDirs[top] = seen
		}
		if _, ok := seen[dir]; ok {
			return nil
		}
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		for cur := dir; cur != "." && cur != ""; cur = path.Dir(cur) {
			seen[cur] = struct{}{}
		}
		return nil
	}
	input := &archiveReader{Reader: r}
	tr := tar.NewReader(input)
	seen := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		top, rest, _ := strings.Cut(strings.TrimSuffix(hdr.Name, "/"), "/")
		dir, ok := roots[top]
		if !ok {
			return fmt.Errorf("%w: %q", ErrUnsafeEntry, hdr.Name)
		}
		if rest == "" {
			if hdr.Typeflag != tar.TypeDir {
				return fmt.Errorf("%w: root %q is not a directory", ErrUnsafeEntry, top)
			}
			seen[top] = true
			rest = "."
		}
		if !filepath.IsLocal(rest) {
			return fmt.Errorf("%w: %q", ErrUnsafeEntry, hdr.Name)
		}
		root := opened[top]
		if root == nil {
			if root, err = os.OpenRoot(dir); err != nil {
				return err
			}
			opened[top] = root
		}
		mode := fs.FileMode(uint32(hdr.Mode & 0o777)) //nolint:gosec // 已截取权限位，不会溢出
		if hdr.Mode&0o1000 != 0 {
			mode |= fs.ModeSticky
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if rest != "." {
				if err := ensureDir(top, root, rest); err != nil {
					return fmt.Errorf("%s: %w", hdr.Name, err)
				}
			}
			dirs = append(dirs, dirTime{root, rest, mode, hdr.ModTime})
		case tar.TypeReg:
			if err := ensureDir(top, root, path.Dir(rest)); err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			f, err := root.OpenFile(rest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
			if err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			if hdr.Size > 0 {
				written, err := io.CopyBuffer(f, io.LimitReader(tr, hdr.Size), copyBuf)
				if err != nil {
					_ = f.Close()
					return fmt.Errorf("%s: %w", hdr.Name, err)
				}
				if written != hdr.Size {
					_ = f.Close()
					return fmt.Errorf("%s: %w", hdr.Name, io.ErrUnexpectedEOF)
				}
			}
			if err := f.Chmod(mode); err != nil {
				return errors.Join(err, f.Close())
			}
			if err := root.Chtimes(rest, hdr.ModTime, hdr.ModTime); err != nil {
				return errors.Join(err, f.Close())
			}
			if syncEntries {
				if err := syncAndCloseRestore(f); err != nil {
					return err
				}
			} else if err := f.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := ensureDir(top, root, path.Dir(rest)); err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			if err := root.Symlink(hdr.Linkname, rest); err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
		default:
			return fmt.Errorf("%w: %q (type %c)", ErrUnsafeEntry, hdr.Name, hdr.Typeflag)
		}
	}
	if input.physicalEOF {
		return fmt.Errorf("snapshot tar end marker: %w", io.ErrUnexpectedEOF)
	}
	for name := range roots {
		if !seen[name] {
			return fmt.Errorf("snapshot archive is missing root %q", name)
		}
	}
	// external: Kubelet-mounted volume root directories may not allow chmod/chtimes.
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if syncEntries {
			if err := finishRestoreDirectory(d.root, d.rel, d.mode, d.mtime); err != nil {
				return err
			}
		} else if err := applyRestoreDirectoryMeta(d.root, d.rel, d.mode, d.mtime); err != nil {
			return err
		}
	}
	return nil
}
