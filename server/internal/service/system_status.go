package service

import (
	"context"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
)

// SystemComponentStatus 表示系统状态检查项的结果。
const (
	ComponentStatusOK       = "ok"
	ComponentStatusDegraded = "degraded"
	ComponentStatusDisabled = "disabled"
	ComponentStatusUnknown  = "unknown"
)

// DBPinger 检查控制面数据库可达性。
type DBPinger interface {
	Ping(ctx context.Context) error
}

// QueueChecker 检查后台生命周期任务队列的状态。
type QueueChecker interface {
	QueueStatus(ctx context.Context, now time.Time) string
}

// TargetStatusLister 读取当前租户的执行目标与节点状态（*TargetService 满足）。
type TargetStatusLister interface {
	List(ctx context.Context, projectID string) ([]*TargetView, error)
}

// SystemStatusConfig 是租户概览可见的部署层组件开关与启动自检结果。
type SystemStatusConfig struct {
	ModelGatewayEnabled  bool
	ModelGatewayDegraded bool
}

// SystemStatusItemView 是一项系统状态。
type SystemStatusItemView struct {
	Key        string
	Status     string
	ReadyCount *int
	TotalCount *int
}

// SystemStatusView 是 GET /system-status 返回给 HTTP 层的状态汇总。
type SystemStatusView struct {
	Status    string
	Items     []SystemStatusItemView
	CheckedAt time.Time
}

// SystemStatusService 汇总当前租户概览的系统状态（PRD §10.2.1）。
// 严格按租户隔离：始终只返回平台服务汇总项（platform）与当前租户相关的机器、模型网关、出站防护状态，不在租户区暴露底层基础设施明细。
type SystemStatusService struct {
	db      DBPinger
	queue   QueueChecker
	targets TargetStatusLister
	cfg     SystemStatusConfig
}

// NewSystemStatusService 创建 SystemStatusService。
func NewSystemStatusService(db DBPinger, queue QueueChecker, targets TargetStatusLister, cfg SystemStatusConfig) *SystemStatusService {
	return &SystemStatusService{db: db, queue: queue, targets: targets, cfg: cfg}
}

// Get 返回当前租户的系统状态（仅租户管理员与进入租户视图的超级管理员）。
func (s *SystemStatusService) Get(ctx context.Context, now time.Time) (*SystemStatusView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TargetListAll); err != nil {
		return nil, err
	}

	dbStatus := probeDBStatus(ctx, s.db)
	queueStatus := ComponentStatusUnknown
	if s.queue != nil {
		queueStatus = s.queue.QueueStatus(ctx, now)
	}
	platformStatus := ComponentStatusOK
	if dbStatus == ComponentStatusDegraded || queueStatus == ComponentStatusDegraded {
		platformStatus = ComponentStatusDegraded
	}
	items := []SystemStatusItemView{
		{Key: "platform", Status: platformStatus},
	}

	var targetViews []*TargetView
	if s.targets != nil {
		targetViews, err = s.targets.List(ctx, "")
		if err != nil {
			return nil, fmt.Errorf("list targets for system status in %s: %w", sc.TenantID, err)
		}
	}
	totalTargets := len(targetViews)
	readyTargets := 0
	for _, t := range targetViews {
		if t.Status == "ready" {
			readyTargets++
		}
	}
	targetsStatus := ComponentStatusDisabled
	if totalTargets > 0 {
		if readyTargets == totalTargets {
			targetsStatus = ComponentStatusOK
		} else {
			targetsStatus = ComponentStatusDegraded
		}
	}
	items = append(items, SystemStatusItemView{
		Key: "targets", Status: targetsStatus, ReadyCount: &readyTargets, TotalCount: &totalTargets,
	})

	mgStatus := ComponentStatusDisabled
	if s.cfg.ModelGatewayEnabled {
		if s.cfg.ModelGatewayDegraded {
			mgStatus = ComponentStatusDegraded
		} else {
			mgStatus = ComponentStatusOK
		}
	}
	items = append(items, SystemStatusItemView{Key: "model_gateway", Status: mgStatus})

	items = append(items, SystemStatusItemView{Key: "egress", Status: egressFirewallStatus(targetViews)})

	overall := ComponentStatusOK
	for _, it := range items {
		if it.Status == ComponentStatusDegraded {
			overall = ComponentStatusDegraded
			break
		}
	}
	return &SystemStatusView{
		Status:    overall,
		Items:     items,
		CheckedAt: now.UTC(),
	}, nil
}

func egressFirewallStatus(targets []*TargetView) string {
	nodeCount := 0
	unhealthy := 0
	unknown := 0
	for _, t := range targets {
		if t.Pool {
			continue
		}
		for _, n := range t.Nodes {
			nodeCount++
			switch n.FirewallStatus {
			case "unhealthy":
				unhealthy++
			case "unknown", "":
				unknown++
			}
		}
	}
	if nodeCount == 0 {
		return ComponentStatusDisabled
	}
	if unhealthy > 0 {
		return ComponentStatusDegraded
	}
	if unknown == nodeCount {
		return ComponentStatusUnknown
	}
	return ComponentStatusOK
}
