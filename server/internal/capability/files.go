// Package capability 处理 Skill 与 Agent 插件的包（需求文档 §9.8；M1b S1，D-033）：校验上传的 zip、从 Git 拉取、
// 生成确定性的 zip 与 SHA-256，并为 Agent 插件解析审查摘要。只读取包内容，不执行其中的任何代码。
package capability

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"
)

// 包的上限（D-033）：压缩后 10 MB，解压后 50 MB、5000 个文件。
const (
	MaxPackageBytes      = 10 << 20
	MaxUncompressedBytes = 50 << 20
	MaxFiles             = 5000
)

// ErrInvalidPackage 包装包内容的校验错误（对外为 INVALID_ARGUMENT）。
var ErrInvalidPackage = errors.New("invalid package")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidPackage, fmt.Sprintf(format, args...))
}

// File 是包中的一个文件。
type File struct {
	Data []byte
	Exec bool
}

// Files 是包内容：相对路径（以 / 分隔，不以 / 开头）→ 文件。
type Files map[string]File

// cleanPath 校验并规范化包内路径：不能是绝对路径、不能含 ".." 与反斜杠、不能为空。
func cleanPath(p string) (string, error) {
	if p == "" || strings.ContainsRune(p, '\\') || strings.ContainsRune(p, 0) || path.IsAbs(p) {
		return "", invalid("path %q is not allowed", p)
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", invalid("path %q escapes the package", p)
	}
	return c, nil
}

// FromZip 读取并校验 zip：拒绝符号链接、路径穿越、超过上限的内容（按实际解压字节计，防止压缩炸弹）。
func FromZip(b []byte) (Files, error) {
	if len(b) > MaxPackageBytes {
		return nil, invalid("package is larger than %d bytes", MaxPackageBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, invalid("not a zip file")
	}
	out := Files{}
	var total int64
	for _, f := range zr.File {
		if m := f.Mode(); !m.IsRegular() && !m.IsDir() {
			return nil, invalid("%q is not a regular file (symbolic links and devices are not allowed)", f.Name)
		}
		if strings.HasSuffix(f.Name, "/") || f.Mode().IsDir() {
			continue
		}
		name, err := cleanPath(f.Name)
		if err != nil {
			return nil, err
		}
		if len(out) >= MaxFiles {
			return nil, invalid("more than %d files", MaxFiles)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, invalid("cannot read %q", f.Name)
		}
		data, err := io.ReadAll(io.LimitReader(rc, MaxUncompressedBytes-total+1))
		_ = rc.Close()
		if err != nil {
			return nil, invalid("cannot read %q", f.Name)
		}
		total += int64(len(data))
		if total > MaxUncompressedBytes {
			return nil, invalid("package is larger than %d bytes uncompressed", MaxUncompressedBytes)
		}
		if _, dup := out[name]; dup {
			return nil, invalid("duplicate file %q", name)
		}
		out[name] = File{Data: data, Exec: f.Mode()&0o111 != 0}
	}
	if len(out) == 0 {
		return nil, invalid("package is empty")
	}
	return out, nil
}

// Sub 返回子目录 dir 下的文件（路径去掉前缀）；dir 为空时原样返回。
func (fs Files) Sub(dir string) (Files, error) {
	if dir == "" || dir == "." || dir == "./" {
		return fs, nil
	}
	d, err := cleanPath(strings.TrimPrefix(dir, "./"))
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
		return nil, invalid("directory %q is empty or missing", dir)
	}
	return out, nil
}

// StripWrapper 去掉唯一的顶层目录（例如把文件夹压缩成 zip 时多出的一层），前提是根目录下没有 marker 而该目录下有。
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

// Has 判定是否有该文件。
func (fs Files) Has(p string) bool {
	_, ok := fs[p]
	return ok
}

// Zip 生成确定性的 zip（按路径排序、固定时间与权限），返回内容与 SHA-256（十六进制）。
// 同样的内容总是得到同样的 SHA-256，与上传方式无关。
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
		h.CreatorVersion = 3 << 8 // Unix，使权限位生效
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
		return nil, "", invalid("package is larger than %d bytes", MaxPackageBytes)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:]), nil
}
