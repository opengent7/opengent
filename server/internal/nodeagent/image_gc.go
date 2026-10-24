package nodeagent

import (
	"context"
	"log/slog"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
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

// ImageGCPolicy 是控制面下发的节点镜像回收阈值（平台设置 image_build.node_image_gc，第 78 项）。零值字段表示使用默认值。
type ImageGCPolicy struct {
	// Docker 节点：最近使用后至少保留的时间、未使用超过该时间即删除、未使用镜像的合计上限。
	MinIdle, MaxIdle time.Duration
	MaxCacheBytes    int64
	// SSH 节点：展平 rootfs 不再被引用后保留的时间。
	RootfsTTL time.Duration
}

// ImageGCPolicyFromProto 转换节点设置中的回收阈值；负值按 0（默认值）处理。
func ImageGCPolicyFromProto(m *tunnelv1.NodeImageGC) ImageGCPolicy {
	sec := func(v int64) time.Duration { return time.Duration(max(v, 0)) * time.Second }
	return ImageGCPolicy{
		MinIdle: sec(m.GetMinIdleSeconds()), MaxIdle: sec(m.GetMaxIdleSeconds()),
		MaxCacheBytes: max(m.GetMaxCacheBytes(), 0), RootfsTTL: sec(m.GetRootfsUnreferencedSeconds()),
	}
}

// SetImageGC 设置应用回收阈值的函数（Docker：租户镜像 LRU；SSH：rootfs 保留时间）。
func (a *Agent) SetImageGC(apply func(ImageGCPolicy)) { a.imageGC = apply }

// applyNodeSettings 应用控制面下发的节点设置。设置只保存在内存中：重连后控制面按摘要重新下发。
func (a *Agent) applyNodeSettings(m *tunnelv1.NodeSettings) {
	if a.imageGC == nil || m.GetImageGc() == nil {
		return
	}
	p := ImageGCPolicyFromProto(m.GetImageGc())
	a.imageGC(p)
	a.logger.Info("applied node image GC settings", "version", m.GetVersion(), "min_idle", p.MinIdle, "max_idle", p.MaxIdle,
		"max_cache_bytes", p.MaxCacheBytes, "rootfs_ttl", p.RootfsTTL)
}
