package nodeagent

import (
	"context"
	"log/slog"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const DefaultImageGCInterval = time.Hour

type ImagePruner interface {
	PruneImages(ctx context.Context, now time.Time) ([]string, error)
}

type ImageReclaimer struct {
	Source   ImagePruner
	Interval time.Duration
	Logger   *slog.Logger
}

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

type ImageGCPolicy struct {
	MinIdle, MaxIdle time.Duration
	MaxCacheBytes    int64
	RootfsTTL        time.Duration
}

func ImageGCPolicyFromProto(m *tunnelv1.NodeImageGC) ImageGCPolicy {
	sec := func(v int64) time.Duration { return time.Duration(max(v, 0)) * time.Second }
	return ImageGCPolicy{
		MinIdle: sec(m.GetMinIdleSeconds()), MaxIdle: sec(m.GetMaxIdleSeconds()),
		MaxCacheBytes: max(m.GetMaxCacheBytes(), 0), RootfsTTL: sec(m.GetRootfsUnreferencedSeconds()),
	}
}

func (a *Agent) SetImageGC(apply func(ImageGCPolicy)) { a.imageGC = apply }

func (a *Agent) applyNodeSettings(m *tunnelv1.NodeSettings) {
	if a.imageGC == nil || m.GetImageGc() == nil {
		return
	}
	p := ImageGCPolicyFromProto(m.GetImageGc())
	a.imageGC(p)
	a.logger.Info("applied node image GC settings", "version", m.GetVersion(), "min_idle", p.MinIdle, "max_idle", p.MaxIdle,
		"max_cache_bytes", p.MaxCacheBytes, "rootfs_ttl", p.RootfsTTL)
}
