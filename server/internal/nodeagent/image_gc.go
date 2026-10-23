package nodeagent

import (
	"context"
	"log/slog"
	"time"
)

// DefaultImageGCInterval 是节点侧镜像回收的间隔。
const DefaultImageGCInterval = time.Hour

// ImagePruner 回收节点上不再使用的实例镜像（*docker.Provider：租户镜像 LRU；*systemd.Provider：展平 rootfs 引用计数）。
type ImagePruner interface {
	PruneImages(ctx context.Context, now time.Time) ([]string, error)
}

// ImageReclaimer 定期回收节点上的实例镜像（自定义镜像 CI5，plan-custom-images.md 5.3"节点侧"）。
type ImageReclaimer struct {
	Source   ImagePruner
	Interval time.Duration
	Logger   *slog.Logger
}

// Run 启动 10 分钟后回收一次，之后按间隔回收，直到 ctx 结束。
func (r *ImageReclaimer) Run(ctx context.Context) {
	interval := r.Interval
	if interval <= 0 {
		interval = DefaultImageGCInterval
	}
	timer := time.NewTimer(min(10*time.Minute, interval))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		r.Once(ctx)
		timer.Reset(interval)
	}
}

// Once 回收一次；失败只记日志，下一轮重试。
func (r *ImageReclaimer) Once(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	removed, err := r.Source.PruneImages(ctx, time.Now().UTC())
	if len(removed) > 0 {
		r.Logger.InfoContext(ctx, "reclaimed unused instance images", "images", removed)
	}
	if err != nil && ctx.Err() == nil {
		r.Logger.WarnContext(ctx, "reclaim unused instance images", "error", err)
	}
}
