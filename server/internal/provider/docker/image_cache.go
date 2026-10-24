package docker

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// 节点上自定义镜像的 LRU 回收（自定义镜像 CI5，plan-custom-images.md 5.3"节点侧"）：租户镜像（平台仓库中
// <namespace>/t-<租户>/<key> 下的构建产物）每个构建一个 digest，Runtime 升级与修订发布后旧构建不再使用，会一直占用磁盘。
// Node Agent 定期删除没有任何容器（含已停止的容器）使用、并且最近没有被实例拉取或启动的租户镜像：总量超过上限时按最近使用
// 时间从旧到新删除，长期未用的直接删除。平台的 Runtime 镜像与其他镜像不受影响。

// tenantImageRepo 匹配平台仓库中租户镜像的仓库路径（…/t-<租户 ULID 小写>/<镜像 key>）。
var tenantImageRepo = regexp.MustCompile(`/t-[0-9a-z]{26}/[a-z0-9][a-z0-9-]*([@:]|$)`)

// IsTenantImageRef 报告镜像引用是否指向平台仓库中的租户镜像（自定义镜像的构建产物）。
func IsTenantImageRef(ref string) bool { return tenantImageRepo.MatchString(ref) }

// ImageCachePolicy 是租户镜像的回收策略。
type ImageCachePolicy struct {
	// MaxBytes 是未被使用的租户镜像合计上限，超过时按最近使用时间从旧到新删除（默认 20 GiB）。
	MaxBytes int64
	// MinIdle 是最近使用后至少保留的时间，避免删除刚拉取、即将创建容器的镜像（默认 1 小时）。
	MinIdle time.Duration
	// MaxIdle 是未使用超过该时间的镜像无论总量都删除（默认 7 天）。
	MaxIdle time.Duration
}

// DefaultImageCachePolicy 返回默认策略。
func DefaultImageCachePolicy() ImageCachePolicy {
	return ImageCachePolicy{MaxBytes: 20 << 30, MinIdle: time.Hour, MaxIdle: 7 * 24 * time.Hour}
}

// CachedImage 是一个节点上的租户镜像。
type CachedImage struct {
	ID       string
	Size     int64
	LastUsed time.Time
	InUse    bool
}

// SelectImagesToPrune 按 LRU 选择要删除的镜像：只考虑没有容器使用、最近使用早于 MinIdle 的镜像；未用超过 MaxIdle 的
// 删除，其余在未使用镜像的合计超过 MaxBytes 时从最旧的开始删除。
func SelectImagesToPrune(images []CachedImage, now time.Time, policy ImageCachePolicy) []string {
	var total int64
	var cands []CachedImage
	for _, img := range images {
		if img.InUse {
			continue
		}
		total += img.Size
		if now.Sub(img.LastUsed) >= policy.MinIdle {
			cands = append(cands, img)
		}
	}
	slices.SortFunc(cands, func(a, b CachedImage) int {
		if c := a.LastUsed.Compare(b.LastUsed); c != 0 {
			return c
		}
		if a.ID < b.ID {
			return -1
		}
		return 1
	})
	var out []string
	for _, c := range cands {
		if (policy.MaxIdle > 0 && now.Sub(c.LastUsed) >= policy.MaxIdle) || (policy.MaxBytes >= 0 && total > policy.MaxBytes) {
			out = append(out, c.ID)
			total -= c.Size
		}
	}
	return out
}

// imageUse 记录租户镜像引用最近一次被实例使用（Ensure 拉取或确认存在）的时间；Node Agent 重启后从启动时间算起（保守）。
type imageUse struct {
	mu      sync.Mutex
	started time.Time
	last    map[string]time.Time
}

func (u *imageUse) touch(ref string, at time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.last == nil {
		u.last = map[string]time.Time{}
	}
	u.last[ref] = at
}

// lastUsed 返回镜像任一引用（RepoDigests / RepoTags）最近的使用时间，没有记录时为 Node Agent 启动时间。
func (u *imageUse) lastUsed(refs []string) time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := u.started
	for _, r := range refs {
		if t, ok := u.last[r]; ok && t.After(out) {
			out = t
		}
	}
	return out
}

func (u *imageUse) forget(refs []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, r := range refs {
		delete(u.last, r)
	}
}

// SetImageCachePolicy 设置租户镜像的回收策略（零值字段取默认值）。可与回收并发调用（控制面下发的节点设置，第 78 项）。
func (p *Provider) SetImageCachePolicy(policy ImageCachePolicy) {
	def := DefaultImageCachePolicy()
	if policy.MaxBytes == 0 {
		policy.MaxBytes = def.MaxBytes
	}
	if policy.MinIdle == 0 {
		policy.MinIdle = def.MinIdle
	}
	if policy.MaxIdle == 0 {
		policy.MaxIdle = def.MaxIdle
	}
	p.imagePolicy.Store(&policy)
}

// PruneImages 删除不再使用的租户镜像（LRU，见 ImageCachePolicy），返回删除的镜像 ID。被容器使用的镜像 Docker 会拒绝删除
// （不强制），此时跳过。
func (p *Provider) PruneImages(ctx context.Context, now time.Time) ([]string, error) {
	imgs, err := p.cli.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	ctrs, err := p.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	used := map[string]bool{}
	for _, c := range ctrs.Items {
		used[c.ImageID] = true
	}
	var cached []CachedImage
	refsOf := map[string][]string{}
	for _, img := range imgs.Items {
		refs := append(slices.Clone(img.RepoDigests), img.RepoTags...)
		if !slices.ContainsFunc(refs, IsTenantImageRef) || (p.imageFilter != nil && !p.imageFilter(refs)) {
			continue
		}
		refsOf[img.ID] = refs
		cached = append(cached, CachedImage{ID: img.ID, Size: img.Size, LastUsed: p.imageUse.lastUsed(refs), InUse: used[img.ID]})
	}
	policy := DefaultImageCachePolicy()
	if cur := p.imagePolicy.Load(); cur != nil {
		policy = *cur
	}
	var removed []string
	for _, id := range SelectImagesToPrune(cached, now, policy) {
		if _, err := p.cli.ImageRemove(ctx, id, client.ImageRemoveOptions{PruneChildren: true}); err != nil {
			if errdefs.IsNotFound(err) || errdefs.IsConflict(err) {
				continue
			}
			return removed, fmt.Errorf("remove image %s: %w", id, err)
		}
		p.imageUse.forget(refsOf[id])
		removed = append(removed, id)
	}
	return removed, nil
}
