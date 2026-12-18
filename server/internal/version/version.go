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

func ChartVersion(v string) string {
	switch {
	case v == "" || v == "dev":
		return ""
	case len(v) > 1 && v[0] == 'v' && v[1] >= '0' && v[1] <= '9':
		return v[1:]
	}
	return "0.0.0-g" + v
}
