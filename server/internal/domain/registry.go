package domain

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
)

// 仓库隔离：<namespace>/t-<ULID>/<key> 仅本租户可读（push 仅由控制面签发给 publish），<namespace>/platform/… 全租户只读。
// Docker token 协议约定：越权仓库在令牌中直接省略（由仓库返回 denied）。

const (
	RegistryActionPull   = "pull"
	RegistryActionPush   = "push"
	RegistryActionDelete = "delete"

	RegistryResourceRepository = "repository"
)

const RegistryPlatformDir = "platform"

type RegistryAccess struct {
	Type    string   `json:"type"`
	Name    string   `json:"name"`
	Actions []string `json:"actions"`
}

var ErrInvalidRegistryScope = errors.New("invalid registry scope")

var (
	registryNamespacePattern = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)
	registryRepoPattern      = registryNamespacePattern
	registryActionPattern    = regexp.MustCompile(`^[a-z*]+$`)
)

func ValidRegistryNamespace(ns string) bool {
	return len(ns) <= 128 && registryNamespacePattern.MatchString(ns)
}

func RegistryTenantDir(tenantID string) (string, error) {
	u, ok := strings.CutPrefix(tenantID, "tnt_")
	if !ok || len(u) != 26 || strings.ToLower(u) != u {
		return "", fmt.Errorf("invalid tenant id %q", tenantID)
	}
	return "t-" + u, nil
}

func RegistryTenantPrefix(namespace, tenantID string) (string, error) {
	dir, err := RegistryTenantDir(tenantID)
	if err != nil {
		return "", err
	}
	return namespace + "/" + dir + "/", nil
}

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

// 兼容 OAuth2 空格分隔多 scope，按首尾冒号切分以容忍仓库名含冒号。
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

// 仅由控制面为 publish 步骤内部签发，token 接口永不授予 push。
func RegistryPushAccess(namespace, tenantID, key string) (RegistryAccess, error) {
	repo, err := RegistryTenantRepository(namespace, tenantID, key)
	if err != nil {
		return RegistryAccess{}, err
	}
	return RegistryAccess{Type: RegistryResourceRepository, Name: repo, Actions: []string{RegistryActionPull, RegistryActionPush}}, nil
}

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

type RegistryImage struct {
	Repository string
	Digest     string
}

var ErrNotPlatformRegistryImage = errors.New("image is not in the platform registry")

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

// 纵深防御：仅放行本租户与平台仓库，跨租户仓库一律报错拒签凭据。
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

func TargetSupportsCustomImage(targetType string) bool {
	switch targetType {
	case "docker", "ssh", "kubernetes":
		return true
	default:
		return false
	}
}

func ImageStorageExceeded(usedBytes, addBytes int64, limitGiB *int64) bool {
	if limitGiB == nil {
		return false
	}
	// 防止 usedBytes+addBytes 溢出回绕为负数从而绕过配额。
	if addBytes > 0 && usedBytes > math.MaxInt64-addBytes {
		return true
	}
	if addBytes < 0 && usedBytes < math.MinInt64-addBytes {
		return false
	}
	return usedBytes+addBytes > imageStorageLimitBytes(*limitGiB)
}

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

// 饱和转换，防大配额左移溢出为零或负值。
func imageStorageLimitBytes(limitGiB int64) int64 {
	if limitGiB > math.MaxInt64>>30 {
		return math.MaxInt64
	}
	if limitGiB < math.MinInt64>>30 {
		return math.MinInt64
	}
	return limitGiB << 30
}
