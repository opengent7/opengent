package nodeagent

import (
	"context"
	"log/slog"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 每小时至少采样 2 次供小时汇总取均值。
const DefaultUsageInterval = 30 * time.Minute

type VolumeUsageSource interface {
	VolumeUsage(ctx context.Context) ([]docker.VolumeUsage, error)
}

type UsageReporter struct {
	Source   VolumeUsageSource
	Send     func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Interval time.Duration
	Logger   *slog.Logger
	Now      func() time.Time
}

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
