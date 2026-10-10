// Package version 提供构建时注入的版本信息，所有组件共用。
package version

// 由构建参数注入：-ldflags "-X github.com/opengent7/opengent/server/internal/version.Version=..."
var (
	Version = "dev"
	Commit  = "none"
)
