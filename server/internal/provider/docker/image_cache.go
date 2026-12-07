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

var tenantImageRepo = regexp.MustCompile(`/t-[0-9a-z]{26}/[a-z0-9][a-z0-9-]*([@:]|$)`)

func IsTenantImageRef(ref string) bool { return tenantImageRepo.MatchString(ref) }

type ImageCachePolicy struct {
	MaxBytes int64
	MinIdle  time.Duration
	MaxIdle  time.Duration
}

func DefaultImageCachePolicy() ImageCachePolicy {
	return ImageCachePolicy{MaxBytes: 20 << 30, MinIdle: time.Hour, MaxIdle: 7 * 24 * time.Hour}
}

type CachedImage struct {
	ID       string
	Size     int64
	LastUsed time.Time
	InUse    bool
}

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

// 重启后未记录的镜像按启动时间起算，保守避免误删。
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
