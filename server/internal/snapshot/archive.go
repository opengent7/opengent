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
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

type Roots map[string]string

var (
	ErrUnsafeEntry       = errors.New("snapshot: archive entry escapes its root or has an unsupported type")
	errSyncFSUnsupported = errors.New("snapshot: syncfs unsupported")
)

const (
	maxDecoderWindow          = 64 << 20
	archiveCopyBuf            = 64 << 10
	unpackRootCacheLimit      = 64
	restoreMaxScopedRootDepth = 64
	restoreSyncWorkers        = 24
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
	bulkSync   bool
	syncFS     func(fd int) error
	deviceID   func(rootName string, f *os.File) (uint64, bool)
	syncFileFn func(f *os.File) error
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

type syncFSHandle struct {
	dev uint64
	fd  *os.File
}

func restoreArchive(r io.Reader, roots Roots, verifySource func() error) error {
	return restoreArchiveWithStrategy(r, roots, verifySource, defaultRestoreSyncStrategy())
}

func restoreArchiveWithStrategy(r io.Reader, roots Roots, verifySource func() error, policy restoreSyncStrategy) error {
	staged := Roots{}
	destinations := map[string]*restoreDestination{}
	var syncHandles []syncFSHandle
	defer func() {
		for _, h := range syncHandles {
			_ = h.fd.Close()
		}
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
	for name := range roots {
		names = append(names, name)
	}
	sort.Strings(names)
	devID := policy.deviceID
	if devID == nil {
		devID = func(_ string, f *os.File) (uint64, bool) {
			return fileDeviceID(f)
		}
	}
	syncFile := policy.syncFileFn
	if syncFile == nil {
		syncFile = syncAndCloseRestore
	}
	seenDevs := make(map[uint64]bool, len(names))
	for _, name := range names {
		dir := roots[name]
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
		if policy.bulkSync && policy.syncFS != nil {
			f, err := openDestinationDirForSync(d)
			if err != nil {
				return err
			}
			dev, hasDev := devID(name, f)
			if hasDev && seenDevs[dev] {
				if cerr := f.Close(); cerr != nil {
					return cerr
				}
			} else {
				if hasDev {
					seenDevs[dev] = true
				}
				syncHandles = append(syncHandles, syncFSHandle{dev: dev, fd: f})
			}
		}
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
	bulkSynced := false
	if policy.bulkSync {
		var err error
		bulkSynced, err = syncStagedDestinations(destinations, names, syncHandles, policy.syncFS, syncFile)
		if err != nil {
			return err
		}
	}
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
	if bulkSynced {
		if err := syncPreOpenedFilesystems(syncHandles, policy.syncFS); err != nil {
			return err
		}
	}
	return nil
}

func openDestinationDirForSync(d *restoreDestination) (*os.File, error) {
	f, err := d.root.Open(".")
	if errors.Is(err, fs.ErrPermission) {
		if cerr := d.root.Chmod(".", d.mode|0o700); cerr != nil {
			return nil, cerr
		}
		d.writable = true
		f, err = d.root.Open(".")
	}
	return f, err
}

func syncStagedDestinations(destinations map[string]*restoreDestination, names []string, handles []syncFSHandle, syncFS func(fd int) error, syncFile func(f *os.File) error) (bool, error) {
	if syncFS == nil || len(handles) == 0 {
		return false, syncAllStagedTrees(destinations, names, syncFile)
	}
	err := syncPreOpenedFilesystems(handles, syncFS)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, errSyncFSUnsupported) {
		return false, syncAllStagedTrees(destinations, names, syncFile)
	}
	return false, err
}

func syncPreOpenedFilesystems(handles []syncFSHandle, syncFS func(fd int) error) error {
	for _, h := range handles {
		err := syncFS(int(h.fd.Fd()))
		runtime.KeepAlive(h.fd)
		if err != nil {
			return err
		}
	}
	return nil
}

func syncAllStagedTrees(destinations map[string]*restoreDestination, names []string, syncFile func(f *os.File) error) error {
	for _, name := range names {
		d := destinations[name]
		if err := syncStagedTreeWith(d.root, d.stage, syncFile); err != nil {
			return err
		}
	}
	return nil
}

type stagedDirSyncNode struct {
	parentRel string
	base      string
	rel       string
	depth     int
	mode      fs.FileMode
	mtime     time.Time
	chmodded  bool
}

func openRegularForSync(root *os.Root, name string) (*os.File, error) {
	f, err := root.Open(name)
	if err == nil {
		return f, nil
	}
	if !errors.Is(err, fs.ErrPermission) {
		return nil, err
	}
	info, lerr := root.Lstat(name)
	if lerr != nil {
		return nil, lerr
	}
	mode := info.Mode()
	if !mode.IsRegular() {
		return nil, err
	}
	if cerr := root.Chmod(name, mode|0o400); cerr != nil {
		return nil, cerr
	}
	f, err = root.Open(name)
	if err != nil {
		_ = root.Chmod(name, mode)
		_ = root.Chtimes(name, info.ModTime(), info.ModTime())
		return nil, err
	}
	if err := errors.Join(
		f.Chmod(mode),
		setFileMtime(root, name, f, info.ModTime()),
	); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func restoreChmoddedStagedDirs(root *os.Root, dirsByDepth [][]stagedDirSyncNode, fromDepth int) {
	for depth := fromDepth; depth >= 0; depth-- {
		for _, node := range dirsByDepth[depth] {
			if !node.chmodded {
				continue
			}
			_ = root.Chmod(node.rel, node.mode)
			_ = root.Chtimes(node.rel, node.mtime, node.mtime)
		}
	}
}

func syncStagedTreeWith(root *os.Root, name string, syncFile func(f *os.File) error) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	mode := info.Mode()
	switch {
	case mode&fs.ModeSymlink != 0:
		return nil
	case mode.IsRegular():
		f, err := openRegularForSync(root, name)
		if err != nil {
			return err
		}
		return syncFile(f)
	case !mode.IsDir():
		return nil
	}

	fileSyncCh := make(chan *os.File, restoreSyncWorkers)
	var (
		fileWG  sync.WaitGroup
		errMu   sync.Mutex
		syncErr error
	)
	recordErr := func(e error) {
		if e == nil {
			return
		}
		errMu.Lock()
		if syncErr == nil {
			syncErr = e
		}
		errMu.Unlock()
	}
	getErr := func() error {
		errMu.Lock()
		e := syncErr
		errMu.Unlock()
		return e
	}
	for range restoreSyncWorkers {
		fileWG.Add(1)
		go func() {
			defer fileWG.Done()
			for f := range fileSyncCh {
				if err := syncFile(f); err != nil {
					recordErr(err)
				}
			}
		}()
	}

	var dirsByDepth [][]stagedDirSyncNode
	addDirNode := func(node stagedDirSyncNode) {
		for len(dirsByDepth) <= node.depth {
			dirsByDepth = append(dirsByDepth, nil)
		}
		dirsByDepth[node.depth] = append(dirsByDepth[node.depth], node)
	}

	var walkDir func(parentRoot *os.Root, curName, relPath, parentRel string, depth int) error
	walkDir = func(parentRoot *os.Root, curName, relPath, parentRel string, depth int) error {
		if err := getErr(); err != nil {
			return err
		}
		st, err := parentRoot.Lstat(curName)
		if err != nil {
			return err
		}
		m := st.Mode()
		switch {
		case m&fs.ModeSymlink != 0:
			return nil
		case m.IsRegular():
			f, err := openRegularForSync(parentRoot, curName)
			if err != nil {
				return err
			}
			fileSyncCh <- f
			return nil
		case !m.IsDir():
			return nil
		}

		chmodded := false
		if m.Perm()&0o500 != 0o500 {
			if err := parentRoot.Chmod(curName, m|0o700); err != nil {
				return err
			}
			chmodded = true
		}
		nodeBase := curName
		if depth > 0 {
			nodeBase = path.Base(relPath)
		}
		addDirNode(stagedDirSyncNode{
			parentRel: parentRel,
			base:      nodeBase,
			rel:       relPath,
			depth:     depth,
			mode:      m,
			mtime:     st.ModTime(),
			chmodded:  chmodded,
		})

		if depth < restoreMaxScopedRootDepth {
			child, err := parentRoot.OpenRoot(curName)
			if err != nil {
				return err
			}
			entries, err := restoreEntries(child, ".")
			if err != nil {
				_ = child.Close()
				return err
			}
			for _, entry := range entries {
				if err := getErr(); err != nil {
					_ = child.Close()
					return err
				}
				ename := entry.Name()
				typ := entry.Type()
				switch {
				case typ&fs.ModeSymlink != 0:
					continue
				case typ.IsRegular():
					f, err := openRegularForSync(child, ename)
					if err != nil {
						_ = child.Close()
						return err
					}
					fileSyncCh <- f
				default:
					if err := walkDir(child, ename, path.Join(relPath, ename), relPath, depth+1); err != nil {
						_ = child.Close()
						return err
					}
				}
			}
			return child.Close()
		}

		entries, err := restoreEntries(parentRoot, curName)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := getErr(); err != nil {
				return err
			}
			ename := entry.Name()
			if entry.Type()&fs.ModeSymlink != 0 {
				continue
			}
			childName := path.Join(curName, ename)
			if entry.Type().IsRegular() {
				f, err := openRegularForSync(parentRoot, childName)
				if err != nil {
					return err
				}
				fileSyncCh <- f
				continue
			}
			if err := walkDir(parentRoot, childName, path.Join(relPath, ename), relPath, depth+1); err != nil {
				return err
			}
		}
		return nil
	}

	walkErr := walkDir(root, name, name, "", 0)
	close(fileSyncCh)
	fileWG.Wait()
	if walkErr != nil {
		restoreChmoddedStagedDirs(root, dirsByDepth, len(dirsByDepth)-1)
		return walkErr
	}
	if err := getErr(); err != nil {
		restoreChmoddedStagedDirs(root, dirsByDepth, len(dirsByDepth)-1)
		return err
	}

	for depth := len(dirsByDepth) - 1; depth >= 0; depth-- {
		nodes := dirsByDepth[depth]
		if len(nodes) == 0 {
			continue
		}
		if err := syncStagedDirLevel(root, nodes, syncFile); err != nil {
			restoreChmoddedStagedDirs(root, dirsByDepth, depth-1)
			return err
		}
	}
	return nil
}

func syncStagedDirLevel(root *os.Root, nodes []stagedDirSyncNode, syncFile func(f *os.File) error) error {
	type dirJob struct {
		parent *os.Root
		node   stagedDirSyncNode
	}
	parentGroups := map[string][]stagedDirSyncNode{}
	var parentOrder []string
	for _, n := range nodes {
		if _, ok := parentGroups[n.parentRel]; !ok {
			parentOrder = append(parentOrder, n.parentRel)
		}
		parentGroups[n.parentRel] = append(parentGroups[n.parentRel], n)
	}

	for start := 0; start < len(parentOrder); start += unpackRootCacheLimit {
		end := min(start+unpackRootCacheLimit, len(parentOrder))
		var openedParents []*os.Root
		var jobs []dirJob
		var openErr error
		for _, pRel := range parentOrder[start:end] {
			pRoot := root
			if pRel != "" {
				var err error
				pRoot, err = root.OpenRoot(pRel)
				if err != nil {
					openErr = err
					break
				}
				openedParents = append(openedParents, pRoot)
			}
			for _, n := range parentGroups[pRel] {
				jobs = append(jobs, dirJob{parent: pRoot, node: n})
			}
		}
		if openErr != nil {
			for _, r := range openedParents {
				_ = r.Close()
			}
			return openErr
		}

		var levelErr error
		if len(jobs) == 1 {
			levelErr = syncOneStagedDir(jobs[0].parent, jobs[0].node, syncFile)
		} else {
			workers := min(restoreSyncWorkers, len(jobs))
			jobCh := make(chan dirJob, workers)
			var (
				wg    sync.WaitGroup
				errMu sync.Mutex
			)
			for range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for j := range jobCh {
						if err := syncOneStagedDir(j.parent, j.node, syncFile); err != nil {
							errMu.Lock()
							if levelErr == nil {
								levelErr = err
							}
							errMu.Unlock()
						}
					}
				}()
			}
			for _, j := range jobs {
				jobCh <- j
			}
			close(jobCh)
			wg.Wait()
		}
		for _, r := range openedParents {
			_ = r.Close()
		}
		if levelErr != nil {
			return levelErr
		}
	}
	return nil
}

func syncOneStagedDir(parent *os.Root, node stagedDirSyncNode, syncFile func(f *os.File) error) error {
	f, err := parent.Open(node.base)
	if err != nil {
		if node.chmodded {
			_ = parent.Chmod(node.base, node.mode)
			_ = parent.Chtimes(node.base, node.mtime, node.mtime)
		}
		return err
	}
	if node.chmodded {
		if err := errors.Join(
			f.Chmod(node.mode),
			setFileMtime(parent, node.base, f, node.mtime),
		); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	return syncFile(f)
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
	if err := f.Chmod(mode); err != nil && (name != "." || !errors.Is(err, fs.ErrPermission)) {
		return errors.Join(err, f.Close())
	}
	if err := setFileMtime(root, name, f, mtime); err != nil && (name != "." || !errors.Is(err, fs.ErrPermission)) {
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
	return removeRestoreEntryDepth(root, name, 0)
}

func removeRestoreEntryDepth(root *os.Root, name string, depth int) error {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		if info.Mode().Perm()&0o700 != 0o700 {
			if err := root.Chmod(name, info.Mode()|0o700); err != nil {
				return err
			}
		}
		if depth < restoreMaxScopedRootDepth {
			child, err := root.OpenRoot(name)
			if err != nil {
				return err
			}
			entries, err := restoreEntries(child, ".")
			if err != nil {
				_ = child.Close()
				return err
			}
			for _, entry := range entries {
				ename := entry.Name()
				if typ := entry.Type(); typ != 0 && !typ.IsDir() {
					if rerr := child.Remove(ename); rerr == nil || errors.Is(rerr, fs.ErrNotExist) {
						continue
					}
				}
				if rerr := removeRestoreEntryDepth(child, ename, depth+1); rerr != nil {
					_ = child.Close()
					return rerr
				}
			}
			if err := child.Close(); err != nil {
				return err
			}
		} else {
			entries, err := restoreEntries(root, name)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if err := removeRestoreEntryDepth(root, path.Join(name, entry.Name()), depth+1); err != nil {
					return err
				}
			}
		}
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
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

type rootCacheKey struct {
	top string
	dir string
}

type rootCacheEntry struct {
	key  rootCacheKey
	root *os.Root
	prev *rootCacheEntry
	next *rootCacheEntry
}

type unpackRootCache struct {
	limit   int
	entries map[rootCacheKey]*rootCacheEntry
	head    *rootCacheEntry
	tail    *rootCacheEntry
}

func newUnpackRootCache(limit int) *unpackRootCache {
	return &unpackRootCache{
		limit:   limit,
		entries: make(map[rootCacheKey]*rootCacheEntry, limit),
	}
}

func (c *unpackRootCache) moveToFront(e *rootCacheEntry) {
	if c.head == e {
		return
	}
	if e.prev != nil {
		e.prev.next = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	}
	if c.tail == e {
		c.tail = e.prev
	}
	e.prev = nil
	e.next = c.head
	if c.head != nil {
		c.head.prev = e
	}
	c.head = e
	if c.tail == nil {
		c.tail = e
	}
}

func (c *unpackRootCache) get(top, dir string) *os.Root {
	e, ok := c.entries[rootCacheKey{top: top, dir: dir}]
	if !ok {
		return nil
	}
	c.moveToFront(e)
	return e.root
}

func (c *unpackRootCache) put(top, dir string, r *os.Root) {
	key := rootCacheKey{top: top, dir: dir}
	if e, ok := c.entries[key]; ok {
		if e.root != r {
			_ = e.root.Close()
			e.root = r
		}
		c.moveToFront(e)
		return
	}
	if len(c.entries) >= c.limit && c.tail != nil {
		evict := c.tail
		c.tail = evict.prev
		if c.tail != nil {
			c.tail.next = nil
		} else {
			c.head = nil
		}
		delete(c.entries, evict.key)
		_ = evict.root.Close()
	}
	e := &rootCacheEntry{key: key, root: r, next: c.head}
	if c.head != nil {
		c.head.prev = e
	}
	c.head = e
	if c.tail == nil {
		c.tail = e
	}
	c.entries[key] = e
}

func (c *unpackRootCache) openParent(top string, topRoot *os.Root, dir string) (*os.Root, error) {
	if dir == "." || dir == "" {
		return topRoot, nil
	}
	if r := c.get(top, dir); r != nil {
		return r, nil
	}
	parentDir := path.Dir(dir)
	var (
		child *os.Root
		err   error
	)
	if parentDir != "." && parentDir != "" {
		if pr := c.get(top, parentDir); pr != nil {
			child, err = pr.OpenRoot(path.Base(dir))
		} else {
			child, err = topRoot.OpenRoot(dir)
		}
	} else {
		child, err = topRoot.OpenRoot(dir)
	}
	if err != nil {
		return nil, err
	}
	c.put(top, dir, child)
	return child, nil
}

func (c *unpackRootCache) closeAll() {
	for e := c.head; e != nil; e = e.next {
		_ = e.root.Close()
	}
	clear(c.entries)
	c.head = nil
	c.tail = nil
}

type unpackDirTime struct {
	top   string
	root  *os.Root
	rel   string
	mode  fs.FileMode
	mtime time.Time
}

func finishUnpackDirsParallel(dirs []unpackDirTime) error {
	if len(dirs) == 0 {
		return nil
	}
	maxDepth := 0
	for _, d := range dirs {
		if d.rel != "." {
			depth := 1 + strings.Count(d.rel, "/")
			if depth > maxDepth {
				maxDepth = depth
			}
		}
	}
	byDepth := make([][]unpackDirTime, maxDepth+1)
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		depth := 0
		if d.rel != "." {
			depth = 1 + strings.Count(d.rel, "/")
		}
		byDepth[depth] = append(byDepth[depth], d)
	}

	type dirKey struct {
		top string
		rel string
	}
	type parentKey struct {
		top  string
		root *os.Root
		dir  string
	}
	type dirJob struct {
		parent *os.Root
		base   string
		mode   fs.FileMode
		mtime  time.Time
	}

	for depth := maxDepth; depth >= 0; depth-- {
		level := byDepth[depth]
		if len(level) == 0 {
			continue
		}
		seenAtDepth := make(map[dirKey]struct{}, len(level))
		hasDup := false
		for _, d := range level {
			k := dirKey{top: d.top, rel: d.rel}
			if _, ok := seenAtDepth[k]; ok {
				hasDup = true
				break
			}
			seenAtDepth[k] = struct{}{}
		}
		if hasDup || len(level) == 1 {
			for _, d := range level {
				if err := finishRestoreDirectory(d.root, d.rel, d.mode, d.mtime); err != nil {
					return err
				}
			}
			continue
		}

		parentGroups := map[parentKey][]unpackDirTime{}
		var parentOrder []parentKey
		for _, d := range level {
			pDir := "."
			if d.rel != "." {
				pDir = path.Dir(d.rel)
			}
			pk := parentKey{top: d.top, root: d.root, dir: pDir}
			if _, ok := parentGroups[pk]; !ok {
				parentOrder = append(parentOrder, pk)
			}
			parentGroups[pk] = append(parentGroups[pk], d)
		}

		for start := 0; start < len(parentOrder); start += unpackRootCacheLimit {
			end := min(start+unpackRootCacheLimit, len(parentOrder))
			var openedParents []*os.Root
			var jobs []dirJob
			var openErr error
			for _, pk := range parentOrder[start:end] {
				pRoot := pk.root
				if pk.dir != "." && pk.dir != "" {
					var err error
					pRoot, err = pk.root.OpenRoot(pk.dir)
					if err != nil {
						openErr = err
						break
					}
					openedParents = append(openedParents, pRoot)
				}
				for _, d := range parentGroups[pk] {
					base := "."
					if d.rel != "." {
						base = path.Base(d.rel)
					}
					jobs = append(jobs, dirJob{
						parent: pRoot,
						base:   base,
						mode:   d.mode,
						mtime:  d.mtime,
					})
				}
			}
			if openErr != nil {
				for _, r := range openedParents {
					_ = r.Close()
				}
				return openErr
			}

			workers := min(restoreSyncWorkers, len(jobs))
			jobCh := make(chan dirJob, workers)
			var (
				wg       sync.WaitGroup
				errMu    sync.Mutex
				levelErr error
			)
			for range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for j := range jobCh {
						if err := finishRestoreDirectory(j.parent, j.base, j.mode, j.mtime); err != nil {
							errMu.Lock()
							if levelErr == nil {
								levelErr = err
							}
							errMu.Unlock()
						}
					}
				}()
			}
			for _, j := range jobs {
				jobCh <- j
			}
			close(jobCh)
			wg.Wait()
			for _, r := range openedParents {
				_ = r.Close()
			}
			if levelErr != nil {
				return levelErr
			}
		}
	}
	return nil
}

type createModeProber struct {
	statFn func(*os.File) (fs.FileInfo, error)
	modes  map[rootCacheKey]fs.FileMode
}

func newCreateModeProber(statFn func(*os.File) (fs.FileInfo, error)) *createModeProber {
	if statFn == nil {
		statFn = func(f *os.File) (fs.FileInfo, error) { return f.Stat() }
	}
	return &createModeProber{
		statFn: statFn,
		modes:  map[rootCacheKey]fs.FileMode{},
	}
}

func (p *createModeProber) matchesCreated(top, parentDir string, f *os.File, target fs.FileMode) bool {
	if target&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
		return false
	}
	key := rootCacheKey{top: top, dir: parentDir}
	if known, ok := p.modes[key]; ok {
		return known == target
	}
	info, err := p.statFn(f)
	if err != nil {
		return false
	}
	actual := info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	p.modes[key] = actual
	return actual == target
}

func unpackTarWithSync(r io.Reader, roots Roots, syncEntries bool) error {
	opened := map[string]*os.Root{}
	madeDirs := map[string]map[string]struct{}{}
	rootCache := newUnpackRootCache(unpackRootCacheLimit)
	defer func() {
		for _, root := range opened {
			_ = root.Close()
		}
	}()
	defer rootCache.closeAll()

	var (
		fileSyncCh chan *os.File
		fileSyncWG sync.WaitGroup
		syncErrMu  sync.Mutex
		fileErr    error
	)
	getFileSyncErr := func() error {
		syncErrMu.Lock()
		e := fileErr
		syncErrMu.Unlock()
		return e
	}
	stopFileSync := func() {}
	if syncEntries {
		fileSyncCh = make(chan *os.File, restoreSyncWorkers)
		for range restoreSyncWorkers {
			fileSyncWG.Add(1)
			go func() {
				defer fileSyncWG.Done()
				for f := range fileSyncCh {
					if err := syncAndCloseRestore(f); err != nil {
						syncErrMu.Lock()
						if fileErr == nil {
							fileErr = err
						}
						syncErrMu.Unlock()
					}
				}
			}()
		}
		var stopOnce sync.Once
		stopFileSync = func() {
			stopOnce.Do(func() {
				close(fileSyncCh)
				fileSyncWG.Wait()
			})
		}
		defer stopFileSync()
	}

	var dirs []unpackDirTime
	copyBuf := make([]byte, archiveCopyBuf)
	modeProber := newCreateModeProber(nil)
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
		parentDir := path.Dir(dir)
		if parentDir == "." || parentDir == "" {
			if err := root.Mkdir(dir, 0o700); err == nil {
				seen[dir] = struct{}{}
				return nil
			}
		} else if _, ok := seen[parentDir]; ok {
			if pr := rootCache.get(top, parentDir); pr != nil {
				if err := pr.Mkdir(path.Base(dir), 0o700); err == nil {
					seen[dir] = struct{}{}
					return nil
				}
			}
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
			dirs = append(dirs, unpackDirTime{top: top, root: root, rel: rest, mode: mode, mtime: hdr.ModTime})
		case tar.TypeReg:
			parentDir := path.Dir(rest)
			if err := ensureDir(top, root, parentDir); err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			parentRoot, err := rootCache.openParent(top, root, parentDir)
			if err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			base := path.Base(rest)
			f, err := parentRoot.OpenFile(base, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			created := err == nil
			if errors.Is(err, fs.ErrExist) {
				f, err = parentRoot.OpenFile(base, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
			}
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
			if !created || !modeProber.matchesCreated(top, parentDir, f, mode) {
				if err := f.Chmod(mode); err != nil {
					return errors.Join(err, f.Close())
				}
			}
			if err := setFileMtime(parentRoot, base, f, hdr.ModTime); err != nil {
				return errors.Join(err, f.Close())
			}
			if syncEntries {
				if err := getFileSyncErr(); err != nil {
					_ = f.Close()
					return err
				}
				fileSyncCh <- f
			} else if err := f.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			parentDir := path.Dir(rest)
			if err := ensureDir(top, root, parentDir); err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			parentRoot, err := rootCache.openParent(top, root, parentDir)
			if err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			if err := parentRoot.Symlink(hdr.Linkname, path.Base(rest)); err != nil {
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
	if syncEntries {
		stopFileSync()
		if err := getFileSyncErr(); err != nil {
			return err
		}
		rootCache.closeAll()
		// external: Kubelet-mounted volume root directories may not allow chmod/chtimes.
		return finishUnpackDirsParallel(dirs)
	}
	// external: Kubelet-mounted volume root directories may not allow chmod/chtimes.
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if d.rel == "." {
			if err := applyRestoreDirectoryMeta(d.root, ".", d.mode, d.mtime); err != nil {
				return err
			}
			continue
		}
		parentRoot, err := rootCache.openParent(d.top, d.root, path.Dir(d.rel))
		if err != nil {
			return err
		}
		if err := applyRestoreDirectoryMeta(parentRoot, path.Base(d.rel), d.mode, d.mtime); err != nil {
			return err
		}
	}
	return nil
}
