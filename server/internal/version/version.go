// Package version 提供构建时注入的版本信息，所有组件共用。
package version

var (
	// Version 由构建时的 -ldflags -X 注入发布版本；未注入时为 dev。
	Version = "dev"
	// Commit 由构建时的 -ldflags -X 注入源码提交号；未注入时为 none。
	Commit = "none"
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

// ChartVersion 返回与本组件同版本的 Helm Chart 版本（SemVer）：发布版 v0.2.0 → 0.2.0；main 上的构建（提交号）→
// 0.0.0-g{提交号}（预发布版本，g 前缀避免纯数字提交号以 0 开头不符合 SemVer，helm 不会把它当作最新版）；开发构建返回空，表示不指定版本。CI 按同一规则打包 Chart。
func ChartVersion(v string) string {
	switch {
	case v == "" || v == "dev":
		return ""
	case len(v) > 1 && v[0] == 'v' && v[1] >= '0' && v[1] <= '9':
		return v[1:]
	}
	return "0.0.0-g" + v
}
