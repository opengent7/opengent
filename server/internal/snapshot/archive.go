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
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Roots 是快照包含的目录：名称（归档中的顶层目录，例如 home、workspace）→ 实例内的绝对路径。
type Roots map[string]string

// ErrUnsafeEntry 表示归档项越出所在目录或类型不受支持（解包时拒绝）。
var ErrUnsafeEntry = errors.New("snapshot: archive entry escapes its root or has an unsupported type")

// maxDecoderWindow 限制 zstd 解码的窗口大小，避免恶意数据耗尽内存。
const maxDecoderWindow = 64 << 20

// Pack 把各目录打包为 tar 并以 zstd 压缩写入 w。只包含目录、普通文件与符号链接（符号链接不跟随）；套接字、设备与命名
// 管道跳过。保留权限位与修改时间，不保留属主（恢复时一律归实例的 agent 用户）。
func Pack(w io.Writer, roots Roots) error {
	zw, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return err
	}
	if err := PackTar(zw, roots); err != nil {
		return err
	}
	return zw.Close()
}

// PackTar 与 Pack 相同但不压缩（格式 v2：按内容切块后逐块压缩，整体压缩会让一处改动影响之后的全部字节，无法去重）。
// 条目按路径排序，同样的内容得到同样的流。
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

// WriterTempPrefix 是 og-init 写入家目录文件时临时文件名的前缀（先写临时文件再改名，oginit.writeAtomicFile）。
// 打包时只有这类条目允许在遍历后消失。
const WriterTempPrefix = ".og-tmp-"

// vanished 报告 p 是在遍历后被改名或删除的写入临时文件（目录项类型为普通文件且名称带 WriterTempPrefix）：只有它可以
// 跳过；同名前缀的目录或符号链接、其他条目消失（例如整个目录被移走）以及读取目录失败仍然失败。
func vanished(p string, d fs.DirEntry, err error) bool {
	return d != nil && d.Type().IsRegular() && errors.Is(err, fs.ErrNotExist) && strings.HasPrefix(filepath.Base(p), WriterTempPrefix)
}

// packRoot 打包一个根目录。遍历到之后、读取之前消失的写入临时文件跳过：停止 T3 后迟到的环境 ID 写入会创建再改名
// .og-tmp-* 临时文件，内容每次相同，跳过不影响快照。
func packRoot(tw *tar.Writer, name, dir string, onEntry func(path string)) error {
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
		info, err := d.Info() // Lstat：不跟随符号链接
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
			return nil // 套接字、设备、命名管道
		}
		// 普通文件先打开再写头：打开前消失时跳过，不留下没有内容的头。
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
		if f == nil {
			return nil
		}
		// 只写入头中声明的长度：文件在打包期间被截断或追加时不破坏归档（实例在打包前已停止服务，这只是防御）。
		if _, err := io.CopyN(tw, f, hdr.Size); err != nil {
			return fmt.Errorf("%s: %w", entry, err)
		}
		return nil
	})
}

// Unpack validates and stages the complete archive before replacing persistent data.
// Staging uses the destination volumes; insufficient space leaves existing data intact.
func Unpack(r io.Reader, roots Roots) error {
	input := &restoreSource{Reader: r}
	zr, err := zstd.NewReader(input, zstd.WithDecoderMaxWindow(maxDecoderWindow), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer zr.Close()
	return restoreArchive(zr, roots, func() error {
		// A decoder can stop at its frame boundary before observing the framing or
		// authentication result of its source. Verify that source independently.
		_, err := io.Copy(io.Discard, input)
		return err
	})
}

// UnpackTar restores an uncompressed archive, replacing rather than merging existing data.
// Publication across volumes is not atomic: an interrupted publication must be retried
// from the same protected snapshot before the instance is made available.
func UnpackTar(r io.Reader, roots Roots) error {
	return restoreArchive(r, roots, nil)
}

func restoreArchive(r io.Reader, roots Roots, verifySource func() error) error {
	staged := Roots{}
	type destination struct {
		root     *os.Root
		stage    string
		mode     fs.FileMode
		writable bool
	}
	destinations := map[string]*destination{}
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
		d := &destination{root: root, mode: info.Mode()}
		destinations[name] = d
		stage, err := os.MkdirTemp(dir, ".opengent-restore-")
		if errors.Is(err, fs.ErrPermission) {
			// A previous snapshot may have made an agent-owned root read-only.
			// Restore its permissions on failure; root-owned writable mounts need no chmod.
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
	if err := unpackTar(r, staged); err != nil {
		return err
	}
	// Read past tar's end marker: the encrypted/compressed upstream may only report
	// truncation or failed authentication when its final frame has been consumed.
	if _, err := io.Copy(io.Discard, r); err != nil {
		return fmt.Errorf("finish snapshot stream: %w", err)
	}
	if verifySource != nil {
		if err := verifySource(); err != nil {
			return fmt.Errorf("verify snapshot source: %w", err)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		d := destinations[name]
		// Persist the staging directory's parent entry before removing original data.
		if err := syncRestoreDirectory(d.root, "."); err != nil {
			return err
		}
		info, err := d.root.Stat(d.stage)
		if err != nil {
			return err
		}
		// The staged root can itself be read-only according to the archive.
		if err := d.root.Chmod(d.stage, info.Mode()|0o700); err != nil {
			return err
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
			if entry.IsDir() {
				info, err := entry.Info()
				if err != nil {
					return err
				}
				mode = info.Mode()
				mtime = info.ModTime()
				// Some hosts require the directory itself to be writable for rename.
				if err := d.root.Chmod(from, mode|0o700); err != nil {
					return err
				}
			}
			if err := d.root.Rename(from, entry.Name()); err != nil {
				return fmt.Errorf("publish %s: %w", name, err)
			}
			if entry.IsDir() {
				if err := finishRestoreDirectory(d.root, entry.Name(), mode, mtime); err != nil {
					return err
				}
			}
		}
		// Rename changes both directories. Persist the source before removing it,
		// then persist the destination below before reporting a successful restore.
		if err := syncRestoreDirectory(d.root, d.stage); err != nil {
			return err
		}
		if err := d.root.Remove(d.stage); err != nil {
			return err
		}
		d.stage = ""
		if err := finishRestoreDirectory(d.root, ".", info.Mode(), info.ModTime()); err != nil {
			return err
		}
		d.writable = false
	}
	return nil
}

// syncAndCloseRestore preserves either failure: reporting success releases the recovery pin.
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
	// Open before chmod: the archived mode may deny subsequent reads. These paths
	// are directory entries, never archived symlinks; os.Root also prevents escape.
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

// removeRestoreEntry never follows symlinks and handles read-only archived directories.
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

// restoreSource remembers failures even when a decoder consumes them while finishing a frame.
type restoreSource struct {
	io.Reader
	failure error
}

// Read 保留源错误，避免解码器在完成最后一帧时吞掉失败结果。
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

// Read 区分底层源的 EOF 与 tar 结束标记，用于拒绝缺少结束标记的归档。
func (r *archiveReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n == 0 && errors.Is(err, io.EOF) {
		r.physicalEOF = true
	}
	return n, err
}

func unpackTar(r io.Reader, roots Roots) error {
	opened := map[string]*os.Root{}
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
				if err := root.MkdirAll(rest, 0o700); err != nil {
					return fmt.Errorf("%s: %w", hdr.Name, err)
				}
			}
			dirs = append(dirs, dirTime{root, rest, mode, hdr.ModTime})
		case tar.TypeReg:
			if err := root.MkdirAll(path.Dir(rest), 0o700); err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			f, err := root.OpenFile(rest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
			if err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			if _, err := io.CopyN(f, tr, hdr.Size); err != nil {
				_ = f.Close()
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			if err := root.Chmod(rest, mode); err != nil {
				return errors.Join(err, f.Close())
			}
			if err := root.Chtimes(rest, hdr.ModTime, hdr.ModTime); err != nil {
				return errors.Join(err, f.Close())
			}
			if err := syncAndCloseRestore(f); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := root.MkdirAll(path.Dir(rest), 0o700); err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			// 符号链接按原样恢复（目标可以指向任何位置，只是链接本身）；之后的写入经 os.Root，不会穿过它。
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
	// 目录的权限与时间最后设置：先设置会妨碍写入其中的文件（只读目录）或被写入改掉修改时间。
	// 卷的根目录属于平台的卷布局（K8s 的 subPath 目录由 kubelet 以 root 创建，agent 只有组写权限），不能修改时保持原样。
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := finishRestoreDirectory(d.root, d.rel, d.mode, d.mtime); err != nil {
			return err
		}
	}
	return nil
}
