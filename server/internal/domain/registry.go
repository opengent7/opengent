package domain

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
)

// 平台镜像仓库的访问规则（PRD §9.6，D-081，plan-custom-images.md 第五节）。仓库使用 Docker Registry v2 token 鉴权，
// 控制面是唯一的签发方；这里只决定"谁能对哪个仓库做什么"，签名在 internal/registry，凭据在 service。
//
// 仓库命名：
//   - 租户镜像 <namespace>/t-<租户 ULID>/<镜像 key>：只有该租户的主体能拉取；推送只签发给构建的 publish 步骤（单个仓库）。
//   - 平台镜像 <namespace>/platform/…：Runtime 基础镜像等，任何已认证主体只读。
//
// 未认证请求一律拒绝；请求了不属于自己的仓库时，令牌中不含该仓库的任何权限（仓库返回 denied）。

// 仓库权限的动作与资源类型。
const (
	// RegistryActionPull 标记镜像仓库的拉取权限。
	RegistryActionPull = "pull"
	// RegistryActionPush 标记镜像仓库的推送权限。
	RegistryActionPush = "push"
	// RegistryActionDelete 标记镜像仓库的删除权限。
	RegistryActionDelete = "delete"

	// RegistryResourceRepository 标记 Registry Token scope 中的仓库资源类型。
	RegistryResourceRepository = "repository"
)

// RegistryPlatformDir 是平台镜像（Runtime 基础镜像等）在命名空间下的目录。
const RegistryPlatformDir = "platform"

// RegistryAccess 是令牌中的一项权限（Docker token 协议的 access 声明）。
type RegistryAccess struct {
	Type    string   `json:"type"`
	Name    string   `json:"name"`
	Actions []string `json:"actions"`
}

// ErrInvalidRegistryScope 表示 scope 参数格式不正确。
var ErrInvalidRegistryScope = errors.New("invalid registry scope")

// registryNamespacePattern 是仓库命名空间（一个或多个小写路径段）；与 Distribution 的仓库名规则一致的子集。
var (
	registryNamespacePattern = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)
	registryRepoPattern      = registryNamespacePattern
	registryActionPattern    = regexp.MustCompile(`^[a-z*]+$`)
)

// ValidRegistryNamespace 报告命名空间是否合法。
func ValidRegistryNamespace(ns string) bool {
	return len(ns) <= 128 && registryNamespacePattern.MatchString(ns)
}

// RegistryTenantDir 返回租户在命名空间下的目录名 t-<ULID>（ULID 小写，与 K8s 命名空间一致）。
func RegistryTenantDir(tenantID string) (string, error) {
	u, ok := strings.CutPrefix(tenantID, "tnt_")
	if !ok || len(u) != 26 || strings.ToLower(u) != u {
		return "", fmt.Errorf("invalid tenant id %q", tenantID)
	}
	return "t-" + u, nil
}

// RegistryTenantPrefix 返回租户全部仓库的前缀（带结尾斜杠）。
func RegistryTenantPrefix(namespace, tenantID string) (string, error) {
	dir, err := RegistryTenantDir(tenantID)
	if err != nil {
		return "", err
	}
	return namespace + "/" + dir + "/", nil
}

// RegistryTenantRepository 返回租户镜像 key 对应的仓库名。
func RegistryTenantRepository(namespace, tenantID, key string) (string, error) {
	if !ValidCustomImageKey(key) {
		return "", fmt.Errorf("invalid custom image key %q", key)
	}
	prefix, err := RegistryTenantPrefix(namespace, tenantID)
	if err != nil {
		return "", err
	}
	return prefix + key, nil
}

// ParseRegistryScopes 解析 token 请求中的 scope 参数：每个值是一项或多项以空格分隔的 `type:name:actions`
// （OAuth2 风格的请求把多项放在一个参数里）。仓库名中不含冒号以外的分隔符，因此按第一个与最后一个冒号切分。
func ParseRegistryScopes(values []string) ([]RegistryAccess, error) {
	var out []RegistryAccess
	for _, v := range values {
		for _, item := range strings.Fields(v) {
			first, last := strings.Index(item, ":"), strings.LastIndex(item, ":")
			if first <= 0 || last <= first+1 || last == len(item)-1 {
				return nil, fmt.Errorf("%w: %q", ErrInvalidRegistryScope, item)
			}
			a := RegistryAccess{Type: item[:first], Name: item[first+1 : last]}
			for _, act := range strings.Split(item[last+1:], ",") {
				if !registryActionPattern.MatchString(act) {
					return nil, fmt.Errorf("%w: %q", ErrInvalidRegistryScope, item)
				}
				if !slices.Contains(a.Actions, act) {
					a.Actions = append(a.Actions, act)
				}
			}
			out = append(out, a)
		}
	}
	return out, nil
}

// GrantRegistryPull 计算租户主体（机器人凭据）能得到的权限：只授予 pull，且只限本租户仓库与平台仓库；push、delete、
// 目录列举（registry:catalog）与其他租户的仓库一律不授予。请求项被拒绝时直接省略（Docker token 协议的约定），
// 结果中不含空动作的项。
func GrantRegistryPull(namespace, tenantID string, requested []RegistryAccess) []RegistryAccess {
	tenantPrefix, err := RegistryTenantPrefix(namespace, tenantID)
	if err != nil || !ValidRegistryNamespace(namespace) {
		return nil
	}
	platformPrefix := namespace + "/" + RegistryPlatformDir + "/"
	var out []RegistryAccess
	for _, r := range requested {
		if r.Type != RegistryResourceRepository || !validRegistryRepo(r.Name) || !slices.Contains(r.Actions, RegistryActionPull) {
			continue
		}
		if !strings.HasPrefix(r.Name, tenantPrefix) && !strings.HasPrefix(r.Name, platformPrefix) {
			continue
		}
		g := RegistryAccess{Type: RegistryResourceRepository, Name: r.Name, Actions: []string{RegistryActionPull}}
		if !slices.ContainsFunc(out, func(x RegistryAccess) bool { return x.Name == g.Name }) {
			out = append(out, g)
		}
	}
	return out
}

// RegistryPushAccess 返回构建 publish 步骤的权限：只对该租户该镜像的单个仓库 push + pull。只由控制面为一次构建签发
// （CI3 / CI4），token 接口从不授予 push。
func RegistryPushAccess(namespace, tenantID, key string) (RegistryAccess, error) {
	repo, err := RegistryTenantRepository(namespace, tenantID, key)
	if err != nil {
		return RegistryAccess{}, err
	}
	return RegistryAccess{Type: RegistryResourceRepository, Name: repo, Actions: []string{RegistryActionPull, RegistryActionPush}}, nil
}

// RegistryDeleteAccess 返回回收任务删除租户仓库中 manifest 的权限（只由控制面内部签发）。
func RegistryDeleteAccess(namespace, tenantID, repo string) (RegistryAccess, error) {
	prefix, err := RegistryTenantPrefix(namespace, tenantID)
	if err != nil {
		return RegistryAccess{}, err
	}
	if !strings.HasPrefix(repo, prefix) || !validRegistryRepo(repo) {
		return RegistryAccess{}, fmt.Errorf("repository %q is not in tenant %s", repo, tenantID)
	}
	return RegistryAccess{Type: RegistryResourceRepository, Name: repo, Actions: []string{RegistryActionDelete}}, nil
}

// RegistryImage 是平台仓库中一个按 digest 固定的镜像。
type RegistryImage struct {
	Repository string
	Digest     string
}

// ErrNotPlatformRegistryImage 表示镜像不在平台仓库（例如公开仓库中的平台 Runtime 镜像），不需要平台凭据。
var ErrNotPlatformRegistryImage = errors.New("image is not in the platform registry")

// ParsePlatformRegistryImage 解析 `<host>/<repo>@sha256:<hex>`：host 必须等于平台仓库地址（大小写不敏感），repo 必须
// 在命名空间下；不在平台仓库时返回 ErrNotPlatformRegistryImage。
func ParsePlatformRegistryImage(ref, host, namespace string) (RegistryImage, error) {
	if host == "" {
		return RegistryImage{}, ErrNotPlatformRegistryImage
	}
	h, rest, ok := strings.Cut(ref, "/")
	if !ok || !strings.EqualFold(h, host) {
		return RegistryImage{}, ErrNotPlatformRegistryImage
	}
	repo, digest, ok := strings.Cut(rest, "@")
	if !ok || !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
		return RegistryImage{}, fmt.Errorf("platform registry image %q must be pinned by sha256 digest", ref)
	}
	if strings.Contains(repo, ":") || !validRegistryRepo(repo) || !strings.HasPrefix(repo, namespace+"/") {
		return RegistryImage{}, fmt.Errorf("image %q is not in registry namespace %q", ref, namespace)
	}
	return RegistryImage{Repository: repo, Digest: digest}, nil
}

// RegistryPullAccessFor 返回租户实例拉取 img 所需的最小权限（单个仓库的 pull）：只允许本租户仓库与平台仓库；
// 其他租户的仓库返回错误（控制面记录被篡改或实现错误时也不会签发跨租户凭据）。
func RegistryPullAccessFor(namespace, tenantID string, img RegistryImage) (RegistryAccess, error) {
	g := GrantRegistryPull(namespace, tenantID, []RegistryAccess{{
		Type: RegistryResourceRepository, Name: img.Repository, Actions: []string{RegistryActionPull},
	}})
	if len(g) != 1 {
		return RegistryAccess{}, fmt.Errorf("repository %q is not readable by tenant %s", img.Repository, tenantID)
	}
	return g[0], nil
}

func validRegistryRepo(name string) bool {
	return len(name) <= 255 && registryRepoPattern.MatchString(name)
}

// TargetSupportsCustomImage 报告某类执行目标能否以平台签发的凭据拉取平台仓库中的租户镜像（Capabilities.CustomImage
// 的调度侧口径）：Docker、SSH 与 K8s / K3s 支持；沙箱平台在核对各平台的私有仓库拉取之前不支持（plan 第十节，CI7）。
func TargetSupportsCustomImage(targetType string) bool {
	switch targetType {
	case "docker", "ssh", "kubernetes":
		return true
	default:
		return false
	}
}

// ImageStorageExceeded 报告租户镜像存储在追加 addBytes 后是否超出配额 limitGiB（nil 表示不限）。口径是新增层的
// 压缩大小（基础层归平台，plan 5.3）；超出 int64 的配额按 MaxInt64 字节封顶。
func ImageStorageExceeded(usedBytes, addBytes int64, limitGiB *int64) bool {
	if limitGiB == nil {
		return false
	}
	// 用量相加也可能溢出；不能让回绕后的负值绕过配额。
	if addBytes > 0 && usedBytes > math.MaxInt64-addBytes {
		return true
	}
	if addBytes < 0 && usedBytes < math.MinInt64-addBytes {
		return false
	}
	return usedBytes+addBytes > imageStorageLimitBytes(*limitGiB)
}

// ImageStorageHeadroom 返回有限镜像配额的剩余字节数；超出 int64 的配额按 MaxInt64 字节封顶。
func ImageStorageHeadroom(usedBytes, limitGiB int64) int64 {
	limitBytes := imageStorageLimitBytes(limitGiB)
	if usedBytes >= limitBytes {
		return 0
	}
	if usedBytes < 0 && limitBytes > math.MaxInt64+usedBytes {
		return math.MaxInt64
	}
	return limitBytes - usedBytes
}

// 检查与构建机的剩余空间使用同一饱和转换，防止大配额左移后变为零或负值。
func imageStorageLimitBytes(limitGiB int64) int64 {
	if limitGiB > math.MaxInt64>>30 {
		return math.MaxInt64
	}
	if limitGiB < math.MinInt64>>30 {
		return math.MinInt64
	}
	return limitGiB << 30
}
