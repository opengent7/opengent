package service

import (
	"context"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
)

const (
	ComponentStatusOK       = "ok"
	ComponentStatusDegraded = "degraded"
	ComponentStatusDisabled = "disabled"
	ComponentStatusUnknown  = "unknown"
)

type DBPinger interface {
	Ping(ctx context.Context) error
}

type QueueChecker interface {
	QueueStatus(ctx context.Context, now time.Time) string
}

type TargetStatusLister interface {
	List(ctx context.Context, projectID string) ([]*TargetView, error)
}

type statusTargetLister interface {
	ListStatusTargets(ctx context.Context) ([]*TargetView, error)
}

type SystemStatusConfig struct {
	ModelGatewayEnabled  bool
	ModelGatewayDegraded bool
}

type SystemStatusItemView struct {
	Key        string
	Status     string
	ReadyCount *int
	TotalCount *int
}

type SystemStatusView struct {
	Status    string
	Items     []SystemStatusItemView
	CheckedAt time.Time
}

type SystemStatusService struct {
	db      DBPinger
	queue   QueueChecker
	targets TargetStatusLister
	cfg     SystemStatusConfig
}

func NewSystemStatusService(db DBPinger, queue QueueChecker, targets TargetStatusLister, cfg SystemStatusConfig) *SystemStatusService {
	return &SystemStatusService{db: db, queue: queue, targets: targets, cfg: cfg}
}

func (s *SystemStatusService) Get(ctx context.Context, now time.Time) (*SystemStatusView, error) {
	sc, _, err := tenantAuth(ctx, authz.TargetListAll)
	if err != nil {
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
		if fast, ok := s.targets.(statusTargetLister); ok {
			targetViews, err = fast.ListStatusTargets(ctx)
		} else {
			targetViews, err = s.targets.List(ctx, "")
		}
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
