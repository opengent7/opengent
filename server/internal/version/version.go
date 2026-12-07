package version

var (
	Version = "dev"
	Commit  = "none"
)

const ImageNamespace = "registry.cn-hangzhou.aliyuncs.com/opengent"

func Image(component string) string {
	tag := Version
	if tag == "" || tag == "dev" {
		tag = "latest"
	}
	return ImageNamespace + "/" + component + ":" + tag
}

// main 构建生成 0.0.0-g<commit>（g 前缀防纯数字提交号前导零违反 SemVer）；须与 CI 打包规则一致。
func ChartVersion(v string) string {
	switch {
	case v == "" || v == "dev":
		return ""
	case len(v) > 1 && v[0] == 'v' && v[1] >= '0' && v[1] <= '9':
		return v[1:]
	}
	return "0.0.0-g" + v
}
