package domain

import (
	"path"
	"slices"
	"strings"
)

// 镜像结构检查用于保证平台组件完整可运行，而非防恶意作者的硬边界（作者代码本就可以 root 运行）。

// 基础镜像已有文件不可改删遮盖，但允许同目录下新增文件（如 npm -g）。
var ImageProtectedRoots = []string{
	"/opt/opengent", "/opt/t3", "/opt/code-server", "/usr/local/bin", "/usr/local/lib/node_modules",
	"/usr/bin/tini", "/usr/bin/envd", "/etc/qwen-code", "/etc/t3code",
}

var ImageForbiddenPaths = []string{"/etc/ld.so.preload"}

var (
	ImageProtectedUsers = []string{"root", "agent", "og-runtime"}
	ImageReservedIDs    = []string{"0", "10001", "10002"}
)

const (
	ImageFileDir     = 'd'
	ImageFileRegular = 'f'
	ImageFileSymlink = 'l'
	ImageFileLink    = 'h'
	ImageFileOther   = 'o'
)

type ImageFileInfo struct {
	Type     byte
	Mode     int64
	UID, GID int
	Linkname string
}

type ImageBaseIndex struct {
	Files  map[string]ImageFileInfo `json:"files"`
	Passwd string                   `json:"passwd"`
	Group  string                   `json:"group"`
}

func ImageIndexRelevant(p string) bool {
	return under(p, ImageProtectedRoots) || imageProtectedAncestor(p) || slices.Contains(ImageForbiddenPaths, p)
}

func imageProtectedAncestor(p string) bool {
	if p == "/" {
		return true
	}
	for _, r := range ImageProtectedRoots {
		if strings.HasPrefix(r, p+"/") {
			return true
		}
	}
	return false
}

// 路径须为绝对路径，whiteout 已还原为被删目标路径。
type ImageLayerEntry struct {
	Path             string
	Whiteout, Opaque bool
	Info             ImageFileInfo
}

type ImageViolation struct {
	Code    string `json:"code"`
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
}

func CleanImagePath(name string) string {
	p := path.Clean("/" + strings.TrimPrefix(name, "./"))
	if strings.Contains(p, "/../") || strings.HasSuffix(p, "/..") {
		return ""
	}
	return p
}

// BuildKit 新增子文件时会带入受保护父目录条目，类型/权限/属主不变即放行。
func CheckImageLayerEntry(e ImageLayerEntry, base ImageBaseIndex) *ImageViolation {
	p := e.Path
	bad := func(msg string) *ImageViolation {
		return &ImageViolation{Code: BuildErrProtectedPath, Path: p, Message: msg}
	}
	if slices.Contains(ImageForbiddenPaths, p) && !e.Whiteout && !e.Opaque {
		return bad("this file must not exist in the image")
	}
	b, inBase := base.Files[p]
	protected, ancestor := under(p, ImageProtectedRoots), imageProtectedAncestor(p)
	if !inBase || (!protected && !ancestor) {
		return nil
	}
	switch {
	case e.Whiteout:
		return bad("deletes a platform component")
	case e.Opaque:
		return bad("hides platform components")
	case b.Type == ImageFileDir && e.Info.Type == ImageFileDir:
		if b.Mode != e.Info.Mode || b.UID != e.Info.UID || b.GID != e.Info.GID {
			return bad("changes the permissions or owner of a platform directory")
		}
		return nil
	case ancestor && !protected:
		return bad("replaces a directory that contains platform components")
	default:
		return bad("modifies a platform component")
	}
}

type ImageConfigView struct {
	Entrypoint, Cmd, Env []string
	User, WorkingDir     string
	StopSignal           string
	Volumes, Ports       []string
	Healthcheck          string
}

// 重设 ENTRYPOINT 会清空继承的 CMD 故允许 built.Cmd 为空；规范变量走 profile.d 不改镜像 Env。
func CheckImageConfig(base, built ImageConfigView) []ImageViolation {
	var out []ImageViolation
	add := func(field string) {
		out = append(out, ImageViolation{Code: BuildErrConfigModified, Message: field + " differs from the base image"})
	}
	if !slices.Equal(base.Entrypoint, built.Entrypoint) {
		add("Entrypoint")
	}
	if len(built.Cmd) > 0 && !slices.Equal(base.Cmd, built.Cmd) {
		add("Cmd")
	}
	if !rootUser(built.User) || (!rootUser(base.User) && base.User != built.User) {
		add("User")
	}
	if base.WorkingDir != built.WorkingDir {
		add("WorkingDir")
	}
	if base.StopSignal != built.StopSignal {
		add("StopSignal")
	}
	if !sameSet(base.Env, built.Env) {
		add("Env")
	}
	if !sameSet(base.Volumes, built.Volumes) {
		add("Volumes")
	}
	if !sameSet(base.Ports, built.Ports) {
		add("ExposedPorts")
	}
	if base.Healthcheck != built.Healthcheck {
		add("Healthcheck")
	}
	return out
}

func rootUser(u string) bool {
	switch u {
	case "", "root", "0", "0:0", "root:root", "root:0", "0:root":
		return true
	}
	return false
}

func sameSet(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

func CheckImageAccounts(file, base, built string) []ImageViolation {
	var out []ImageViolation
	baseLines, builtLines := accountLines(base), accountLines(built)
	for _, name := range ImageProtectedUsers {
		want, ok := baseLines[name]
		if !ok {
			continue
		}
		if got := builtLines[name]; got != want {
			out = append(out, ImageViolation{Code: BuildErrUsersModified, Path: "/etc/" + file, Message: "the entry of " + name + " was changed"})
		}
	}
	names := make([]string, 0, len(builtLines))
	for n := range builtLines {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, name := range names {
		if slices.Contains(ImageProtectedUsers, name) {
			continue
		}
		fields := strings.Split(builtLines[name], ":")
		if len(fields) > 2 && slices.Contains(ImageReservedIDs, fields[2]) && baseLines[name] != builtLines[name] {
			out = append(out, ImageViolation{Code: BuildErrUsersModified, Path: "/etc/" + file, Message: name + " uses a reserved ID " + fields[2]})
		}
	}
	return out
}

func accountLines(content string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, _, ok := strings.Cut(line, ":")
		if ok {
			if _, dup := out[name]; !dup {
				out[name] = line
			}
		}
	}
	return out
}

// 规范化剥离 setuid/setgid（保留 sticky），与 SSH 展平一致且实例启用 no_new_privs。
const imageSpecialBits = 0o6000

const ImageCapabilityXattr = "security.capability"

func NormalizeImageMode(mode int64) (int64, bool) {
	return mode &^ imageSpecialBits, mode&imageSpecialBits != 0
}
