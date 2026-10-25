// Package capability 处理 Skill 与 Agent 插件的包（需求文档 §9.8；M1b S1，D-033）：从 Git 拉取，并为 Agent 插件
// 解析审查摘要。包的校验与打包在 archive 子包（实例内的 og-init 也使用）。只读取包内容，不执行其中的任何代码。
package capability

import "github.com/opengent7/opengent/server/internal/capability/archive"

// Files 是包内容（见 archive.Files）。
type Files = archive.Files

// File 是包中的一个文件（见 archive.File）。
type File = archive.File

// 包的上限。
const (
	// MaxPackageBytes 是上传及生成 zip 的压缩大小上限。
	MaxPackageBytes = archive.MaxPackageBytes
	// MaxUncompressedBytes 是包内文件的解压后总大小上限。
	MaxUncompressedBytes = archive.MaxUncompressedBytes
	// MaxFiles 是单个包允许包含的文件数量上限。
	MaxFiles = archive.MaxFiles
)

// ErrInvalidPackage 包装包内容的校验错误（对外为 INVALID_ARGUMENT）。
var ErrInvalidPackage = archive.ErrInvalidPackage

// FromZip 读取并校验 zip（见 archive.FromZip）。
func FromZip(b []byte) (Files, error) { return archive.FromZip(b) }

func invalid(format string, args ...any) error { return archive.Invalid(format, args...) }

func cleanPath(p string) (string, error) { return archive.CleanPath(p) }
