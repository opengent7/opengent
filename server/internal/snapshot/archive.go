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
	tw := tar.NewWriter(w)
	names := make([]string, 0, len(roots))
	for name := range roots {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := packRoot(tw, name, roots[name]); err != nil {
			return fmt.Errorf("pack %s: %w", name, err)
		}
	}
	return tw.Close()
}

func packRoot(tw *tar.Writer, name, dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		entry := path.Join(name, filepath.ToSlash(rel))
		info, err := d.Info() // Lstat：不跟随符号链接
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
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p) //nolint:gosec // 路径来自遍历快照目录
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		// 只写入头中声明的长度：文件在打包期间被截断或追加时不破坏归档（实例在打包前已停止服务，这只是防御）。
		if _, err := io.CopyN(tw, f, hdr.Size); err != nil {
			return fmt.Errorf("%s: %w", entry, err)
		}
		return nil
	})
}

// Unpack 从 r 解压并恢复各目录（目录应为空的新卷）。归档项必须位于已知的顶层目录之下、不含 ".." 与绝对路径；写入
// 经 os.Root 进行，不会经由归档中先前创建的符号链接写到目录之外。去掉 setuid / setgid 位。
func Unpack(r io.Reader, roots Roots) error {
	zr, err := zstd.NewReader(r, zstd.WithDecoderMaxWindow(maxDecoderWindow), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer zr.Close()
	return UnpackTar(zr, roots)
}

// UnpackTar 与 Unpack 相同但输入是未压缩的 tar 流（格式 v2）。
func UnpackTar(r io.Reader, roots Roots) error {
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
	tr := tar.NewReader(r)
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
			if err := f.Close(); err != nil {
				return err
			}
			if err := root.Chmod(rest, mode); err != nil {
				return err
			}
			if err := root.Chtimes(rest, hdr.ModTime, hdr.ModTime); err != nil {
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
	// 目录的权限与时间最后设置：先设置会妨碍写入其中的文件（只读目录）或被写入改掉修改时间。
	// 卷的根目录属于平台的卷布局（K8s 的 subPath 目录由 kubelet 以 root 创建，agent 只有组写权限），不能修改时保持原样。
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := d.root.Chmod(d.rel, d.mode); err != nil && (d.rel != "." || !errors.Is(err, fs.ErrPermission)) {
			return err
		}
		if err := d.root.Chtimes(d.rel, d.mtime, d.mtime); err != nil && (d.rel != "." || !errors.Is(err, fs.ErrPermission)) {
			return err
		}
	}
	return nil
}
