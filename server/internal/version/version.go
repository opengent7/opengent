// Package version 提供构建时注入的版本信息，所有组件共用。
package version

// 由构建参数注入：-ldflags "-X github.com/opengent7/opengent/server/internal/version.Version=..."
var (
	Version = "dev"
	Commit  = "none"
)

// ImageNamespace 是平台组件镜像的发布位置：每个组件一个仓库，{命名空间}/{组件}:{版本}（例如 …/opengent/egress:v0.2.0）。
const ImageNamespace = "registry.cn-hangzhou.aliyuncs.com/opengent"

// Image 返回与本组件同版本的另一个组件的镜像引用；开发构建（Version 为 dev）使用 latest。
func Image(component string) string {
	tag := Version
	if tag == "" || tag == "dev" {
		tag = "latest"
	}
	return ImageNamespace + "/" + component + ":" + tag
}
