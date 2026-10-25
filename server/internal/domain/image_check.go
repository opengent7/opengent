package domain

import (
	"path"
	"slices"
	"strings"
)

// 自定义镜像产物的结构检查与规范化规则（plan-custom-images.md 2.3，CI4）。构建机在推送前逐层读取新增层，按这里的规则判定；
// 检查保证"平台组件完整、按平台预期运行"，不是对恶意作者的硬边界（作者本来就能让实例以 root 运行自己的代码）。

// ImageProtectedRoots 是基础镜像中已存在的文件不得被修改、删除或遮盖的位置（新增文件允许，例如 npm install -g 的新包）。
var ImageProtectedRoots = []string{
	"/opt/opengent", "/opt/t3", "/opt/code-server", "/usr/local/bin", "/usr/local/lib/node_modules",
	"/usr/bin/tini", "/usr/bin/envd", "/etc/qwen-code",
}

// ImageForbiddenPaths 是产物中不得存在的文件。
var ImageForbiddenPaths = []string{"/etc/ld.so.preload"}

// ImageProtectedUsers 是用户与组条目不得改变的账号（root、agent 10001、og-runtime 10002），ImageReservedIDs 是其他账号
// 不得占用的 UID / GID。
var (
	// ImageProtectedUsers 列出构建产物不得修改的系统用户。
	ImageProtectedUsers = []string{"root", "agent", "og-runtime"}
	// ImageReservedIDs 列出不得被新增用户或组占用的身份编号。
	ImageReservedIDs = []string{"0", "10001", "10002"}
)

// 文件类型（与 tar 类型对应的简化取值）。
const (
	// ImageFileDir 标记镜像归档中的目录项。
	ImageFileDir = 'd'
	// ImageFileRegular 标记镜像归档中的普通文件。
	ImageFileRegular = 'f'
	// ImageFileSymlink 标记镜像归档中的符号链接。
	ImageFileSymlink = 'l'
	// ImageFileLink 标记镜像归档中的硬链接。
	ImageFileLink = 'h'
	// ImageFileOther 标记需要单独校验的其他归档项类型。
	ImageFileOther = 'o'
)

// ImageFileInfo 是镜像中一个路径的元数据。
type ImageFileInfo struct {
	Type     byte
	Mode     int64 // 权限位与 setuid / setgid / sticky 位
	UID, GID int
	Linkname string
}

// ImageBaseIndex 是基础镜像（展平后）中与检查有关的路径：受保护位置及其上级目录、禁止存在的文件；以及用户与组文件的内容。
type ImageBaseIndex struct {
	Files  map[string]ImageFileInfo `json:"files"`
	Passwd string                   `json:"passwd"`
	Group  string                   `json:"group"`
}

// ImageIndexRelevant 报告基础镜像中的路径是否需要记入索引。
func ImageIndexRelevant(p string) bool {
	return under(p, ImageProtectedRoots) || imageProtectedAncestor(p) || slices.Contains(ImageForbiddenPaths, p)
}

// imageProtectedAncestor 报告 p 是否是某个受保护位置的上级目录（例如 /opt、/usr/local）。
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

// ImageLayerEntry 是新增层中的一项（路径为绝对路径；whiteout 已还原为被删除的路径）。
type ImageLayerEntry struct {
	Path string
	// Whiteout 表示删除 Path；Opaque 表示清空目录 Path 中来自下层的内容。
	Whiteout, Opaque bool
	Info             ImageFileInfo
}

// ImageViolation 是一处结构检查不通过（Code 为构建错误码）。
type ImageViolation struct {
	Code    string `json:"code"`
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
}

// CleanImagePath 把 tar 中的条目名规范为绝对路径；不安全的名称（.. 开头）返回空串。
func CleanImagePath(name string) string {
	p := path.Clean("/" + strings.TrimPrefix(name, "./"))
	if strings.Contains(p, "/../") || strings.HasSuffix(p, "/..") {
		return ""
	}
	return p
}

// CheckImageLayerEntry 按 plan 2.3 第 3 点检查新增层中的一项：
//   - 禁止存在的文件（/etc/ld.so.preload）不得写入；
//   - 受保护位置中基础镜像已有的路径不得被修改、删除或经 opaque whiteout 遮盖；目录只允许元数据以外不变（类型、权限、属主
//     相同；BuildKit 会因为目录内新增文件而带上目录条目）；
//   - 受保护位置的上级目录（/opt、/usr/local 等）不得被删除、遮盖或替换为非目录，权限与属主不得改变。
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

// ImageConfigView 是镜像配置中需要与基础镜像保持一致的字段（plan 2.3 第 2 点）。
type ImageConfigView struct {
	Entrypoint, Cmd, Env []string
	User, WorkingDir     string
	StopSignal           string
	Volumes, Ports       []string
	Healthcheck          string
}

// CheckImageConfig 检查产物配置与基础镜像一致：Entrypoint、User（空 / root）、WorkingDir、StopSignal、Volumes、
// ExposedPorts、Healthcheck、Env 与基础镜像相同；Cmd 与基础镜像相同或为空（重新设置 ENTRYPOINT 会清空继承的 CMD）。
// 规范中的环境变量写入 profile.d，不改变镜像配置的 Env。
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

// CheckImageAccounts 检查 /etc/passwd 或 /etc/group 的新内容（plan 2.3 第 4 点）：基础镜像中 root、agent、og-runtime 的
// 条目保持不变；其他条目不得占用 0、10001、10002（apt 包新增系统用户允许）。file 是 "passwd" 或 "group"。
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

// imageSpecialBits 是规范化时去掉的权限位（setuid / setgid；与 SSH 目标的展平一致，实例本来就是 no_new_privs）。
const imageSpecialBits = 0o6000

// ImageCapabilityXattr 是规范化时去掉的文件能力扩展属性。
const ImageCapabilityXattr = "security.capability"

// NormalizeImageMode 去掉 setuid / setgid 位，返回新权限与是否改变。
func NormalizeImageMode(mode int64) (int64, bool) {
	return mode &^ imageSpecialBits, mode&imageSpecialBits != 0
}
