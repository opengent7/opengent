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

type Roots map[string]string

var ErrUnsafeEntry = errors.New("snapshot: archive entry escapes its root or has an unsupported type")

// 限制 zstd 解码窗口，防恶意数据 OOM。
const maxDecoderWindow = 64 << 20

// 仅打包目录/普通文件/符号链接（不跟随），跳过 socket/设备/FIFO；不保留属主（恢复归 agent）。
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

// 未压缩确定性 tar（按路径排序），供 v2 按内容切块后逐块压缩去重。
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

// og-init 原子写临时文件前缀（oginit.writeAtomicFile），打包时仅此类文件允许遍历后消失。
const WriterTempPrefix = ".og-tmp-"

func vanished(p string, d fs.DirEntry, err error) bool {
	return d != nil && d.Type().IsRegular() && errors.Is(err, fs.ErrNotExist) && strings.HasPrefix(filepath.Base(p), WriterTempPrefix)
}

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
			return nil
		}
		// 先打开再写头，避免文件消失后留下空头。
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
		// 按头长度复制，防文件并发变更破坏 tar 边界。
		if _, err := io.CopyN(tw, f, hdr.Size); err != nil {
			return fmt.Errorf("%s: %w", entry, err)
		}
		return nil
	})
}

// 在目标卷暂存并完整校验后再替换持久数据；空间不足时保留原数据。
func Unpack(r io.Reader, roots Roots) error {
	input := &restoreSource{Reader: r}
	zr, err := zstd.NewReader(input, zstd.WithDecoderMaxWindow(maxDecoderWindow), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer zr.Close()
	return restoreArchive(zr, roots, func() error {
		// 解码器可能在帧尾即停而不触发上游认证校验，须独立消费完源流。
		_, err := io.Copy(io.Discard, input)
		return err
	})
}

// 跨卷发布非原子：中断后须从同一受保护快照重试，完成前不可开放实例。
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
			// 旧快照可能使 agent 根目录只读，失败时须恢复权限（root 可写挂载无需 chmod）。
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
	// 读完 tar 尾后剩余字节，确保上游加密/压缩流完成末尾认证与截断校验。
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
		// 删除原数据前先持久化暂存目录的父目录项。
		if err := syncRestoreDirectory(d.root, "."); err != nil {
			return err
		}
		info, err := d.root.Stat(d.stage)
		if err != nil {
			return err
		}
		// 归档内暂存根目录本身可能只读。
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
				// 部分宿主机要求目录自身可写才允许 rename。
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
		// rename 同时修改源/目标目录，须先持久化源目录再删除，最后持久化目标目录。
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

// 保留 sync 与 close 任一错误：误报成功会提前释放恢复保护。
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
	// 先 Open 再 chmod（归档权限可能禁读）；条目均为真实目录非链接且受 os.Root 约束。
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

// 记录上游错误，防解码器结束帧时吞掉底层失败。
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

// 区分底层 EOF 与 tar 结束标记，拒绝缺少结束标记的截断归档。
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
			// 原样恢复符号链接，后续写入经 os.Root 不会穿越它。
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
	// 逆序延后设置目录权限/时间（防只读或覆盖 mtime）；卷根目录由平台/kubelet 创建，不可改时保留。
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := finishRestoreDirectory(d.root, d.rel, d.mode, d.mtime); err != nil {
			return err
		}
	}
	return nil
}
