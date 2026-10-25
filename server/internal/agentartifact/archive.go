package agentartifact

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

// entryKind 是制品中允许的条目类型。
type entryKind int

const (
	kindDir entryKind = iota
	kindFile
	kindSymlink
)

// walkState 记录遍历中的计数与已见条目，用于校验。
type walkState struct {
	entries  int
	unpacked int64
	// files 是普通文件与是否可执行；links 是符号链接与其原始目标（Linkname）。
	files    map[string]bool
	links    map[string]string
	manifest []byte
}

// walk 逐个校验 tar.gz 中的条目并交给 fn（fn 为 nil 时只校验）。普通文件的内容只能在 fn 中读取一次。
func walk(r io.Reader, fn func(kind entryKind, name string, h *tar.Header, body io.Reader) error) (*walkState, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("read gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	st := &walkState{files: map[string]bool{}, links: map[string]string{}}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return st, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read tar: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		st.entries++
		if st.entries > MaxEntries {
			return nil, errors.New("too many entries in the package")
		}
		name := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")
		if name == "" || name == "." {
			continue
		}
		if !RelativeInside(name) {
			return nil, fmt.Errorf("entry %q escapes the package directory", h.Name)
		}
		_, dupFile := st.files[name]
		_, dupLink := st.links[name]
		switch h.Typeflag {
		case tar.TypeDir:
			if dupFile || dupLink {
				return nil, fmt.Errorf("duplicate entry %q", name)
			}
			if fn != nil {
				if err := fn(kindDir, name, h, nil); err != nil {
					return nil, err
				}
			}
		case tar.TypeReg:
			if dupFile || dupLink {
				return nil, fmt.Errorf("duplicate entry %q", name)
			}
			if h.Size < 0 || h.Size > MaxFileBytes {
				return nil, fmt.Errorf("entry %q is too large", name)
			}
			st.unpacked += h.Size
			if st.unpacked > MaxUnpackedBytes {
				return nil, errors.New("package is too large when unpacked")
			}
			st.files[name] = h.Mode&0o111 != 0
			body := io.Reader(tr)
			if name == ManifestName {
				if h.Size > maxManifestBytes {
					return nil, errors.New("manifest is too large")
				}
				b, err := io.ReadAll(io.LimitReader(tr, maxManifestBytes))
				if err != nil {
					return nil, fmt.Errorf("read manifest: %w", err)
				}
				st.manifest = b
				body = strings.NewReader(string(b))
			}
			if fn != nil {
				if err := fn(kindFile, name, h, io.LimitReader(body, h.Size)); err != nil {
					return nil, err
				}
			}
		case tar.TypeSymlink:
			if dupFile || dupLink {
				return nil, fmt.Errorf("duplicate entry %q", name)
			}
			target := path.Join(path.Dir(name), h.Linkname) //nolint:gosec // 下一行校验链接目标不越出制品目录
			if path.IsAbs(h.Linkname) || !RelativeInside(target) {
				return nil, fmt.Errorf("link %q escapes the package directory", name)
			}
			st.links[name] = h.Linkname
			if fn != nil {
				if err := fn(kindSymlink, name, h, nil); err != nil {
					return nil, err
				}
			}
		default:
			return nil, fmt.Errorf("entry %q has an unsupported type (only directories, files and relative links are allowed)", name)
		}
	}
}

// finish 在遍历结束后校验清单、入口与入口链接。
func (st *walkState) finish() (Manifest, error) {
	if st.manifest == nil {
		return Manifest{}, fmt.Errorf("package has no %s", ManifestName)
	}
	m, err := ParseManifest(st.manifest)
	if err != nil {
		return m, err
	}
	exec, ok := st.files[m.Entry]
	if !ok {
		return m, fmt.Errorf("entry %s is not a file in the package", m.Entry)
	}
	if !exec {
		return m, fmt.Errorf("entry %s is not executable", m.Entry)
	}
	if err := checkTree(st.files, st.links); err != nil {
		return m, err
	}
	if target, ok := st.links[EntryLink]; ok && path.Clean(target) != m.Entry {
		return m, fmt.Errorf("%s does not point to the entry", EntryLink)
	}
	if _, ok := st.files[EntryLink]; ok {
		return m, fmt.Errorf("%s must be a link", EntryLink)
	}
	return m, nil
}

// Inspect 校验制品（格式、路径安全、清单与入口）并返回清单，不写任何文件。
func Inspect(r io.Reader) (Manifest, error) {
	st, err := walk(r, nil)
	if err != nil {
		return Manifest{}, err
	}
	return st.finish()
}

// Extract 把制品解压到空目录 dir（经 os.Root，不会写到 dir 之外），校验清单后补上缺失的入口链接，返回清单。
// 失败时 dir 中可能留有部分内容，由调用方删除。文件权限为 0644 / 0755、目录 0755（实例内的非 root 用户只读）。
func Extract(r io.Reader, dir string) (Manifest, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = root.Close() }()
	st, err := walk(r, func(kind entryKind, name string, h *tar.Header, body io.Reader) error {
		switch kind {
		case kindDir:
			return root.MkdirAll(name, 0o755)
		case kindSymlink:
			if dir := path.Dir(name); dir != "." {
				if err := root.MkdirAll(dir, 0o755); err != nil {
					return err
				}
			}
			return root.Symlink(h.Linkname, name)
		default:
			if dir := path.Dir(name); dir != "." {
				if err := root.MkdirAll(dir, 0o755); err != nil {
					return err
				}
			}
			perm := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				perm = 0o755
			}
			f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
			if err != nil {
				return err
			}
			n, err := io.Copy(f, body)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err == nil && n != h.Size {
				err = fmt.Errorf("entry %q is truncated", name)
			}
			if err == nil {
				// umask 可能去掉了权限位。
				err = root.Chmod(name, perm)
			}
			return err
		}
	})
	if err != nil {
		return Manifest{}, err
	}
	m, err := st.finish()
	if err != nil {
		return m, err
	}
	if _, ok := st.links[EntryLink]; !ok {
		if err := root.Symlink(m.Entry, EntryLink); err != nil {
			return m, err
		}
	}
	return m, nil
}

// maxLinkHops 是解析一个路径时最多经过的符号链接数（与 Linux 的 40 一致），超过视为循环。
const maxLinkHops = 40

// checkTree 检查链接与条目路径：
//   - 按内核的方式（逐段解析，经过的目录本身也可能是链接）解析每个符号链接，越出制品目录或成环时报错。只按字面检查每个
//     链接不够：x/y/s -> ../../x 与 x/y/t -> s/../.. 字面上都在制品内，但 t 经过 s 后越出制品目录。
//   - 文件与链接的上级目录不能是链接：否则条目实际写到别处（与清单、入口按名字做的检查不一致）。
//
// files 与 links 的键是相对制品根目录的路径；links 的值是链接的原始目标。
func checkTree(files map[string]bool, links map[string]string) error {
	if len(links) == 0 {
		return nil
	}
	for name := range links {
		if err := resolveInside(links, name); err != nil {
			return fmt.Errorf("link %q: %w", name, err)
		}
		if err := parentNotLink(links, name); err != nil {
			return err
		}
	}
	for name := range files {
		if err := parentNotLink(links, name); err != nil {
			return err
		}
	}
	return nil
}

func parentNotLink(links map[string]string, name string) error {
	for i := strings.IndexByte(name, '/'); i >= 0; {
		if _, ok := links[name[:i]]; ok {
			return fmt.Errorf("entry %q is inside the link %q", name, name[:i])
		}
		j := strings.IndexByte(name[i+1:], '/')
		if j < 0 {
			break
		}
		i += 1 + j
	}
	return nil
}

// resolveInside 解析 p（相对制品根目录），经过的符号链接按 links 展开；越出根目录或经过的链接过多时报错。
func resolveInside(links map[string]string, p string) error {
	rest := strings.Split(p, "/")
	var cur []string
	hops := 0
	for len(rest) > 0 {
		c := rest[0]
		rest = rest[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			if len(cur) == 0 {
				return errors.New("escapes the package directory")
			}
			cur = cur[:len(cur)-1]
			continue
		}
		cur = append(cur, c)
		target, ok := links[strings.Join(cur, "/")]
		if !ok {
			continue
		}
		if hops++; hops > maxLinkHops {
			return errors.New("too many levels of links")
		}
		if path.IsAbs(target) {
			return errors.New("escapes the package directory")
		}
		cur = cur[:len(cur)-1]
		rest = append(strings.Split(target, "/"), rest...)
	}
	return nil
}
