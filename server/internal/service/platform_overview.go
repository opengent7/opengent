package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const platformTopTenantsLimit = 6

type PlatformComponentConfig struct {
	DB                   DBPinger
	Queue                QueueChecker
	TunnelConfigured     bool
	ModelGatewayEnabled  bool
	ModelGatewayDegraded bool
	ObjectStoreEnabled   bool
	RegistryEnabled      bool
	ImageBuildEnabled    bool
}

type PlatformOverviewCountsView struct {
	TenantsTotal          int
	TenantsActive         int
	TenantsSuspended      int
	TenantsDeleting       int
	SignupRequestsPending int
	ProjectsTotal         int
	ProjectsActive        int
	UsersTotal            int
	UsersActive           int
}

type PlatformOverviewInstancesView struct {
	Total              int
	ByState            map[string]int
	RunningCPUMillis   int64
	RunningMemoryBytes int64
}

type PlatformOverviewTargetsView struct {
	TenantTargetsTotal int
	TenantTargetsReady int
	TenantNodesTotal   int
	TenantNodesReady   int
	PoolTargetsTotal   int
	PoolTargetsReady   int
	PoolNodesTotal     int
	PoolNodesReady     int
}

type PlatformOverviewImageBuildsView struct {
	Active    int
	Failed24h int
}

type PlatformTenantUsageView struct {
	ID                 string
	Slug               string
	Name               string
	Status             string
	ProjectsCount      int
	InstancesTotal     int
	RunningInstances   int
	RunningCPUMillis   int64
	RunningMemoryBytes int64
	CreatedAt          time.Time
}

type PlatformOverviewView struct {
	Counts       PlatformOverviewCountsView
	Instances    PlatformOverviewInstancesView
	Targets      PlatformOverviewTargetsView
	ImageBuilds  PlatformOverviewImageBuildsView
	Daily        []DailyUsage
	TopTenants   []PlatformTenantUsageView
	SystemStatus SystemStatusView
}

func (s *PlatformService) Overview(ctx context.Context, days int, tz string, now time.Time) (*PlatformOverviewView, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return nil, errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformOverview); err != nil {
		return nil, err
	}
	if days == 0 {
		days = 7
	}
	if days < 1 || days > MaxUsageDays {
		return nil, invalidArgument("days", fmt.Errorf("must be between 1 and %d", MaxUsageDays))
	}
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, invalidArgument("tz", errors.New("unknown time zone"))
	}

	local := now.In(loc)
	first := time.Date(local.Year(), local.Month(), local.Day()-days+1, 0, 0, 0, 0, loc)
	daily := make([]DailyUsage, days)
	dayIndex := make(map[string]int, days)
	for i := range daily {
		d := first.AddDate(0, 0, i)
		daily[i].Date = time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
		dayIndex[daily[i].Date.Format(time.DateOnly)] = i
	}

	out := &PlatformOverviewView{
		Instances: PlatformOverviewInstancesView{ByState: map[string]int{}},
		Daily:     daily,
	}
	runningStates := domain.RunningStates()
	runningSet := make(map[string]struct{}, len(runningStates))
	for _, st := range runningStates {
		runningSet[st] = struct{}{}
	}
	failedSince := ts(now.UTC().Add(-24 * time.Hour))
	usageSince := ts(first.UTC())
	tzName := loc.String()

	var (
		counts     sqlc.PlatformOverviewCountsRow
		states     []sqlc.PlatformCountInstancesByStateRow
		targetRows []sqlc.ListPlatformTargetHealthRowsRow
		nodeRows   []sqlc.ListPlatformNodeHealthRowsRow
		builds     sqlc.PlatformImageBuildSummaryRow
		usageRows  []sqlc.PlatformDailyUsageRow
		wakeRows   []sqlc.PlatformDailyWakeDurationRow
		topRows    []sqlc.PlatformTopTenantsRow
	)

	err = s.store.WithScopeTx(ctx, store.Scope{Platform: true, UserID: id.UserID, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		return store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				r, err := bq.PlatformOverviewCounts(ctx)
				if err != nil {
					return err
				}
				counts = r
				return nil
			},
			func(bq *sqlc.Queries) error {
				r, err := bq.PlatformCountInstancesByState(ctx)
				if err != nil {
					return err
				}
				states = r
				return nil
			},
			func(bq *sqlc.Queries) error {
				r, err := bq.ListPlatformTargetHealthRows(ctx)
				if err != nil {
					return err
				}
				targetRows = r
				return nil
			},
			func(bq *sqlc.Queries) error {
				r, err := bq.ListPlatformNodeHealthRows(ctx)
				if err != nil {
					return err
				}
				nodeRows = r
				return nil
			},
			func(bq *sqlc.Queries) error {
				r, err := bq.PlatformImageBuildSummary(ctx, failedSince)
				if err != nil {
					return err
				}
				builds = r
				return nil
			},
			func(bq *sqlc.Queries) error {
				r, err := bq.PlatformDailyUsage(ctx, sqlc.PlatformDailyUsageParams{
					Tz: tzName, Since: usageSince,
				})
				if err != nil {
					return err
				}
				usageRows = r
				return nil
			},
			func(bq *sqlc.Queries) error {
				r, err := bq.PlatformDailyWakeDuration(ctx, sqlc.PlatformDailyWakeDurationParams{
					Tz: tzName, Since: usageSince,
				})
				if err != nil {
					return err
				}
				wakeRows = r
				return nil
			},
			func(bq *sqlc.Queries) error {
				r, err := bq.PlatformTopTenants(ctx, sqlc.PlatformTopTenantsParams{
					RunningStates: runningStates, LimitCount: platformTopTenantsLimit,
				})
				if err != nil {
					return err
				}
				topRows = r
				return nil
			},
		)
	})
	if err != nil {
		return nil, fmt.Errorf("get platform overview: %w", err)
	}

	out.Counts = PlatformOverviewCountsView{
		TenantsTotal:          int(counts.TenantsTotal),
		TenantsActive:         int(counts.TenantsActive),
		TenantsSuspended:      int(counts.TenantsSuspended),
		TenantsDeleting:       int(counts.TenantsDeleting),
		SignupRequestsPending: int(counts.SignupRequestsPending),
		ProjectsTotal:         int(counts.ProjectsTotal),
		ProjectsActive:        int(counts.ProjectsActive),
		UsersTotal:            int(counts.UsersTotal),
		UsersActive:           int(counts.UsersActive),
	}
	for _, r := range states {
		c := int(r.Count)
		out.Instances.ByState[r.State] = c
		out.Instances.Total += c
		if _, ok := runningSet[r.State]; ok {
			out.Instances.RunningCPUMillis += r.CpuMillis
			out.Instances.RunningMemoryBytes += r.MemoryBytes
		}
	}
	out.Targets = summarizePlatformTargets(targetRows, nodeRows, now)
	out.ImageBuilds = PlatformOverviewImageBuildsView{
		Active:    int(builds.Active),
		Failed24h: int(builds.Failed24h),
	}
	for _, r := range usageRows {
		i, ok := dayIndex[r.Day.Time.Format(time.DateOnly)]
		if !ok {
			continue
		}
		switch r.Metric {
		case "instance_running_seconds":
			out.Daily[i].InstanceRunningSeconds = r.Total
		case "vcpu_seconds":
			out.Daily[i].VCPUSeconds = r.Total
		case "memory_gib_seconds":
			out.Daily[i].MemoryGiBSeconds = r.Total
		case "storage_gib_hours":
			out.Daily[i].StorageGiBHours = r.Total
		case "wake_count":
			out.Daily[i].WakeCount = r.Total
		}
	}
	for _, w := range wakeRows {
		if i, ok := dayIndex[w.Day.Time.Format(time.DateOnly)]; ok {
			out.Daily[i].WakeDurationMS = w.DurationMs
			out.Daily[i].WakeDurationCount = w.SampleCount
			out.Daily[i].WakeFailedCount = w.FailedCount
		}
	}
	out.TopTenants = make([]PlatformTenantUsageView, 0, len(topRows))
	for _, r := range topRows {
		out.TopTenants = append(out.TopTenants, PlatformTenantUsageView{
			ID:                 r.ID,
			Slug:               r.Slug,
			Name:               r.Name,
			Status:             r.Status,
			ProjectsCount:      int(r.ProjectsCount),
			InstancesTotal:     int(r.InstancesTotal),
			RunningInstances:   int(r.RunningInstances),
			RunningCPUMillis:   r.RunningCpuMillis,
			RunningMemoryBytes: r.RunningMemoryBytes,
			CreatedAt:          r.CreatedAt.Time.UTC(),
		})
	}

	out.SystemStatus = s.platformSystemStatus(ctx, now, out.Targets.PoolTargetsReady, out.Targets.PoolTargetsTotal)
	return out, nil
}

func summarizePlatformTargets(targets []sqlc.ListPlatformTargetHealthRowsRow, nodes []sqlc.ListPlatformNodeHealthRowsRow, now time.Time) PlatformOverviewTargetsView {
	var out PlatformOverviewTargetsView
	nodesByTarget := make(map[string][]domain.NodeView, len(targets))
	for _, n := range nodes {
		st := domain.NodeStatus(timePtr(n.LastHeartbeatAt), now)
		if n.TenantID == ids.PoolTenant {
			out.PoolNodesTotal++
			if st == domain.NodeReady {
				out.PoolNodesReady++
			}
		} else {
			out.TenantNodesTotal++
			if st == domain.NodeReady {
				out.TenantNodesReady++
			}
		}
		nodesByTarget[n.TargetID] = append(nodesByTarget[n.TargetID], domain.NodeView{
			Status:   st,
			Cordoned: n.Cordoned,
		})
	}
	for _, t := range targets {
		var status string
		if t.Type == "sandbox" {
			if !t.HasSandboxCfg {
				status = domain.TargetNotReady
			} else {
				status = domain.SandboxTargetStatus(t.SandboxKeyLast4 != "", t.SandboxHealthy)
			}
		} else {
			status = domain.TargetStatus(nodesByTarget[t.ID])
			if t.AccessMode == AccessModeAPI {
				status = domain.APITargetStatus(status, t.K8sHealthy)
			}
		}
		if t.TenantID == ids.PoolTenant {
			out.PoolTargetsTotal++
			if status == domain.TargetReady {
				out.PoolTargetsReady++
			}
		} else {
			out.TenantTargetsTotal++
			if status == domain.TargetReady {
				out.TenantTargetsReady++
			}
		}
	}
	return out
}

func (s *PlatformService) platformSystemStatus(ctx context.Context, now time.Time, poolReady, poolTotal int) SystemStatusView {
	dbStatus := probeDBStatus(ctx, s.components.DB)
	queueStatus := ComponentStatusUnknown
	if s.components.Queue != nil {
		queueStatus = s.components.Queue.QueueStatus(ctx, now)
	}
	tunnelStatus := boolComponentStatus(s.components.TunnelConfigured)
	mgStatus := ComponentStatusDisabled
	if s.components.ModelGatewayEnabled {
		if s.components.ModelGatewayDegraded {
			mgStatus = ComponentStatusDegraded
		} else {
			mgStatus = ComponentStatusOK
		}
	}
	poolStatus := ComponentStatusDisabled
	if poolTotal > 0 {
		if poolReady == poolTotal {
			poolStatus = ComponentStatusOK
		} else {
			poolStatus = ComponentStatusDegraded
		}
	}
	items := []SystemStatusItemView{
		{Key: "database", Status: dbStatus},
		{Key: "queue", Status: queueStatus},
		{Key: "tunnel", Status: tunnelStatus},
		{Key: "model_gateway", Status: mgStatus},
		{Key: "object_store", Status: boolComponentStatus(s.components.ObjectStoreEnabled)},
		{Key: "registry", Status: boolComponentStatus(s.components.RegistryEnabled)},
		{Key: "image_build", Status: boolComponentStatus(s.components.ImageBuildEnabled)},
		{Key: "pool_targets", Status: poolStatus, ReadyCount: &poolReady, TotalCount: &poolTotal},
	}
	overall := ComponentStatusOK
	for _, it := range items {
		if it.Status == ComponentStatusDegraded {
			overall = ComponentStatusDegraded
			break
		}
	}
	return SystemStatusView{
		Status:    overall,
		Items:     items,
		CheckedAt: now.UTC(),
	}
}

func probeDBStatus(ctx context.Context, db DBPinger) string {
	if db == nil {
		return ComponentStatusUnknown
	}
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := db.Ping(pingCtx); err != nil {
		return ComponentStatusDegraded
	}
	return ComponentStatusOK
}

func boolComponentStatus(enabled bool) string {
	if enabled {
		return ComponentStatusOK
	}
	return ComponentStatusDisabled
}
