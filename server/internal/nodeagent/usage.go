package nodeagent

import (
	"context"
	"log/slog"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// DefaultUsageInterval 是卷用量采样的间隔：每小时至少两个样本，小时汇总取平均值。
const DefaultUsageInterval = 30 * time.Minute

// VolumeUsageSource 统计各实例的卷用量（*docker.Provider 满足）。
type VolumeUsageSource interface {
	VolumeUsage(ctx context.Context) ([]docker.VolumeUsage, error)
}

// UsageReporter 定期统计各实例的卷用量并经隧道上报（用量计量 storage_gib_hours，需求文档 §6.9；M1b G7）。
type UsageReporter struct {
	Source   VolumeUsageSource
	Send     func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Interval time.Duration
	Logger   *slog.Logger
	// Now 默认 time.Now。
	Now func() time.Time
}

// Run 启动 1 分钟后（等隧道连上）采样一次，之后按间隔采样，直到 ctx 结束。隧道断开时本次样本丢弃，下一次补上。
func (r *UsageReporter) Run(ctx context.Context) {
	interval := r.Interval
	if interval <= 0 {
		interval = DefaultUsageInterval
	}
	timer := time.NewTimer(min(time.Minute, interval))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if err := r.Report(ctx); err != nil && ctx.Err() == nil {
			r.Logger.WarnContext(ctx, "report volume usage", "error", err)
		}
		timer.Reset(interval)
	}
}

// Report 采样一次并上报；没有实例卷时不发送。
func (r *UsageReporter) Report(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	usage, err := r.Source.VolumeUsage(ctx)
	if err != nil || len(usage) == 0 {
		return err
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	msg := &tunnelv1.VolumeUsage{AtUnix: now().Unix()}
	for _, u := range usage {
		msg.Instances = append(msg.Instances, &tunnelv1.InstanceVolumeUsage{
			InstanceId: u.InstanceID, TenantId: u.TenantID, Bytes: u.Bytes,
		})
	}
	return r.Send(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{VolumeUsage: msg}})
}
