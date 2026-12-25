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

type entryKind int

const (
	kindDir entryKind = iota
	kindFile
	kindSymlink
)

type walkState struct {
	entries  int
	unpacked int64
	files    map[string]bool
	links    map[string]string
	manifest []byte
}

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

func Inspect(r io.Reader) (Manifest, error) {
	st, err := walk(r, nil)
	if err != nil {
		return Manifest{}, err
	}
	return st.finish()
}

func Extract(r io.Reader, dir string) (Manifest, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = root.Close() }()
	copyBuf := make([]byte, 32*1024)
	createdDirs := map[string]struct{}{}
	ensureDir := func(d string) error {
		if d == "." || d == "" {
			return nil
		}
		if _, ok := createdDirs[d]; ok {
			return nil
		}
		if err := root.MkdirAll(d, 0o755); err != nil {
			return err
		}
		createdDirs[d] = struct{}{}
		return nil
	}
	st, err := walk(r, func(kind entryKind, name string, h *tar.Header, body io.Reader) error {
		switch kind {
		case kindDir:
			return ensureDir(name)
		case kindSymlink:
			if err := ensureDir(path.Dir(name)); err != nil {
				return err
			}
			return root.Symlink(h.Linkname, name)
		default:
			if err := ensureDir(path.Dir(name)); err != nil {
				return err
			}
			perm := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				perm = 0o755
			}
			f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
			if err != nil {
				return err
			}
			n, err := io.CopyBuffer(f, body, copyBuf)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err == nil && n != h.Size {
				err = fmt.Errorf("entry %q is truncated", name)
			}
			if err == nil {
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

const maxLinkHops = 40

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
