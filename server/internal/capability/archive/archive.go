package archive

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var copyBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 32*1024)
		return &b
	},
}

const (
	MaxPackageBytes      = 10 << 20
	MaxUncompressedBytes = 50 << 20
	MaxFiles             = 5000
)

var ErrInvalidPackage = errors.New("invalid package")

func Invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidPackage, fmt.Sprintf(format, args...))
}

type File struct {
	Data []byte
	Exec bool
}

type Files map[string]File

func CleanPath(p string) (string, error) {
	if p == "" || strings.ContainsRune(p, '\\') || strings.ContainsRune(p, 0) || path.IsAbs(p) {
		return "", Invalid("path %q is not allowed", p)
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", Invalid("path %q escapes the package", p)
	}
	return c, nil
}

func FromZip(b []byte) (Files, error) {
	if len(b) > MaxPackageBytes {
		return nil, Invalid("package is larger than %d bytes", MaxPackageBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, Invalid("not a zip file")
	}
	out := Files{}
	var total int64
	for _, f := range zr.File {
		if m := f.Mode(); !m.IsRegular() && !m.IsDir() {
			return nil, Invalid("%q is not a regular file (symbolic links and devices are not allowed)", f.Name)
		}
		if strings.HasSuffix(f.Name, "/") || f.Mode().IsDir() {
			continue
		}
		name, err := CleanPath(f.Name)
		if err != nil {
			return nil, err
		}
		if len(out) >= MaxFiles {
			return nil, Invalid("more than %d files", MaxFiles)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, Invalid("cannot read %q", f.Name)
		}
		data, err := io.ReadAll(io.LimitReader(rc, MaxUncompressedBytes-total+1))
		_ = rc.Close()
		if err != nil {
			return nil, Invalid("cannot read %q", f.Name)
		}
		total += int64(len(data))
		if total > MaxUncompressedBytes {
			return nil, Invalid("package is larger than %d bytes uncompressed", MaxUncompressedBytes)
		}
		if _, dup := out[name]; dup {
			return nil, Invalid("duplicate file %q", name)
		}
		out[name] = File{Data: data, Exec: f.Mode()&0o111 != 0}
	}
	if len(out) == 0 {
		return nil, Invalid("package is empty")
	}
	return out, nil
}

func (fs Files) Sub(dir string) (Files, error) {
	if dir == "" || dir == "." || dir == "./" {
		return fs, nil
	}
	d, err := CleanPath(strings.TrimPrefix(dir, "./"))
	if err != nil {
		return nil, err
	}
	out := Files{}
	for p, f := range fs {
		if rest, ok := strings.CutPrefix(p, d+"/"); ok {
			out[rest] = f
		}
	}
	if len(out) == 0 {
		return nil, Invalid("directory %q is empty or missing", dir)
	}
	return out, nil
}

func (fs Files) StripWrapper(marker string) Files {
	if _, ok := fs[marker]; ok {
		return fs
	}
	top := ""
	for p := range fs {
		first, _, ok := strings.Cut(p, "/")
		if !ok || (top != "" && first != top) {
			return fs
		}
		top = first
	}
	if sub, err := fs.Sub(top); err == nil {
		if _, ok := sub[marker]; ok {
			return sub
		}
	}
	return fs
}

func (fs Files) Has(p string) bool {
	_, ok := fs[p]
	return ok
}

func (fs Files) Zip() ([]byte, string, error) {
	names := make([]string, 0, len(fs))
	for p := range fs {
		names = append(names, p)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	epoch := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, p := range names {
		f := fs[p]
		h := &zip.FileHeader{Name: p, Method: zip.Deflate, Modified: epoch}
		mode := uint32(0o644)
		if f.Exec {
			mode = 0o755
		}
		h.SetMode(0)
		h.ExternalAttrs = (0o100000 | mode) << 16
		h.CreatorVersion = 3 << 8
		w, err := zw.CreateHeader(h)
		if err != nil {
			return nil, "", err
		}
		if _, err := w.Write(f.Data); err != nil {
			return nil, "", err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, "", err
	}
	if buf.Len() > MaxPackageBytes {
		return nil, "", Invalid("package is larger than %d bytes", MaxPackageBytes)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:]), nil
}

func (fs Files) Extract(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // 托管目录需要 Agent 读取
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open package destination: %w", err)
	}
	defer func() { _ = root.Close() }()
	createdDirs := map[string]struct{}{".": {}}
	for p, f := range fs {
		if _, err := CleanPath(p); err != nil {
			return err
		}
		dst := filepath.FromSlash(p)
		parent := filepath.Dir(dst)
		if _, ok := createdDirs[parent]; !ok {
			if err := root.MkdirAll(parent, 0o755); err != nil { //nolint:gosec // 同上
				return err
			}
			createdDirs[parent] = struct{}{}
		}
		mode := os.FileMode(0o444)
		if f.Exec {
			mode = 0o555
		}
		if err := root.WriteFile(dst, f.Data, mode); err != nil {
			return err
		}
	}
	return nil
}

type zipExtractEntry struct {
	file *zip.File
	name string
}

func ExtractZip(b []byte, dir string) error {
	if len(b) > MaxPackageBytes {
		return Invalid("package is larger than %d bytes", MaxPackageBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return Invalid("not a zip file")
	}
	entries := make([]zipExtractEntry, 0, len(zr.File))
	seen := make(map[string]struct{}, len(zr.File))
	for _, f := range zr.File {
		if m := f.Mode(); !m.IsRegular() && !m.IsDir() {
			return Invalid("%q is not a regular file (symbolic links and devices are not allowed)", f.Name)
		}
		if strings.HasSuffix(f.Name, "/") || f.Mode().IsDir() {
			continue
		}
		name, err := CleanPath(f.Name)
		if err != nil {
			return err
		}
		if len(entries) >= MaxFiles {
			return Invalid("more than %d files", MaxFiles)
		}
		if _, dup := seen[name]; dup {
			return Invalid("duplicate file %q", name)
		}
		seen[name] = struct{}{}
		entries = append(entries, zipExtractEntry{file: f, name: name})
	}
	if len(entries) == 0 {
		return Invalid("package is empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // 托管目录需要 Agent 读取
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open package destination: %w", err)
	}
	defer func() { _ = root.Close() }()
	createdDirs := map[string]struct{}{".": {}}
	bufPtr := copyBufPool.Get().(*[]byte)
	defer copyBufPool.Put(bufPtr)
	buf := *bufPtr
	var total int64
	for _, entry := range entries {
		dst := filepath.FromSlash(entry.name)
		parent := filepath.Dir(dst)
		if _, ok := createdDirs[parent]; !ok {
			if err := root.MkdirAll(parent, 0o755); err != nil { //nolint:gosec // 同上
				return err
			}
			createdDirs[parent] = struct{}{}
		}
		mode := os.FileMode(0o444)
		if entry.file.Mode()&0o111 != 0 {
			mode = 0o555
		}
		if err := extractZipEntry(root, dst, entry.file, mode, buf, &total); err != nil {
			return err
		}
	}
	return nil
}

func extractZipEntry(root *os.Root, dst string, f *zip.File, mode os.FileMode, buf []byte, total *int64) error {
	rc, err := f.Open()
	if err != nil {
		return Invalid("cannot read %q", f.Name)
	}
	out, err := root.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		_ = rc.Close()
		return err
	}
	for {
		n, rerr := rc.Read(buf)
		if n > 0 {
			*total += int64(n)
			if *total > MaxUncompressedBytes {
				_ = rc.Close()
				_ = out.Close()
				return Invalid("package is larger than %d bytes uncompressed", MaxUncompressedBytes)
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				_ = rc.Close()
				_ = out.Close()
				return werr
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = rc.Close()
			_ = out.Close()
			return Invalid("cannot read %q", f.Name)
		}
	}
	rcErr := rc.Close()
	outErr := out.Close()
	if rcErr != nil {
		return Invalid("cannot read %q", f.Name)
	}
	return outErr
}

func RemoveAll(dir string) error {
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type()&os.ModeSymlink == 0 {
			mode := os.FileMode(0o644)
			if d.IsDir() {
				mode = 0o755
			}
			_ = os.Chmod(p, mode) //nolint:gosec // 删除前恢复权限
		}
		return nil
	})
	return os.RemoveAll(dir)
}
