package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const runtimeRolloutBatch = 200

// RuntimeRolloutService manages platform Runtime releases and their periodic reconciliation.
type RuntimeRolloutService struct {
	store    Store
	queue    *lifecycle.Queue
	notifier *notify.Notifier
	audit    *audit.Recorder
	logger   *slog.Logger
	// buildEnabled 与 enqueueBuild 由 SetImageBuilds 注入（构建服务开启时）：使用自定义镜像的实例在目标版本上没有构建时
	// 排队构建（CI5）。
	buildEnabled bool
	enqueueBuild func(context.Context) error
	// activity 读取实例内活跃度（SetActivity 注入）：when_idle 的平台重启前检查，未注入或读取失败按仍在使用处理（第 329 项）。
	activity ActivityReader
}

// SetActivity 注入实例内活跃度的来源（生命周期控制器）。
func (s *RuntimeRolloutService) SetActivity(a ActivityReader) { s.activity = a }

// inUse 在事务外（网络调用不持有行锁）判断候选实例是否不能被空闲重启：按记录不是空闲候选（lifecycle.IdleCandidate），或实例内仍有
// 进行中的回合、待处理的权限确认、终端前台进程、打开的 IDE；读取失败、未知或没有活跃度来源都按仍在使用处理（与 idle_restart、空闲
// 休眠相同，D-030，第 329 项）。
func (s *RuntimeRolloutService) inUse(ctx context.Context, inst sqlc.AgentInstance, now time.Time) bool {
	if !lifecycle.IdleCandidate(inst, now) {
		return true
	}
	if s.activity == nil {
		return true
	}
	a, err := s.activity.Activity(ctx, inst)
	return lifecycle.ActivityInUse(a, err)
}

// SetImageBuilds 开启系统触发的自定义镜像构建（Runtime 发布后的自动重建、发布计划与拉黑升级时按需构建）。
func (s *RuntimeRolloutService) SetImageBuilds(enabled bool, enqueue func(context.Context) error) {
	s.buildEnabled, s.enqueueBuild = enabled, enqueue
}

// NewRuntimeRolloutService creates the rollout service; no provider-specific upgrade path is needed.
func NewRuntimeRolloutService(s Store, q *lifecycle.Queue, n *notify.Notifier, rec *audit.Recorder, logger *slog.Logger) *RuntimeRolloutService {
	return &RuntimeRolloutService{store: s, queue: q, notifier: n, audit: rec, logger: logger}
}

// RuntimeRolloutView includes progress and the currently eligible population.
type RuntimeRolloutView struct {
	Rollout           sqlc.RuntimeRollout
	Progress          sqlc.GetRuntimeRolloutProgressRow
	RemainingEligible int64
}

// RuntimeRolloutPage is an ID-cursor page of releases.
type RuntimeRolloutPage struct {
	Items         []RuntimeRolloutView
	NextPageToken string
}

// CreateRuntimeRolloutInput controls a release; nil percentages use their defaults.
type CreateRuntimeRolloutInput struct {
	Force                                  bool
	Reason                                 string
	RuntimeVersionID, Strategy             string
	CanaryPercent, FailureThresholdPercent *int
}

func (s *RuntimeRolloutService) platform(ctx context.Context, fn func(*sqlc.Queries, string) error) error {
	p := NewPlatformService(s.store, s.audit, DeploymentInfo{})
	return p.platform(ctx, authz.PlatformManageCatalog, fn)
}

// Create atomically creates the only open rollout and switches the platform default.
func (s *RuntimeRolloutService) Create(ctx context.Context, in CreateRuntimeRolloutInput) (RuntimeRolloutView, error) {
	var out RuntimeRolloutView
	err := s.platform(ctx, func(q *sqlc.Queries, userID string) error {
		switch in.Strategy {
		case "on_next_start", "when_idle", "scheduled", "canary":
		default:
			return invalidArgument("strategy", errors.New("unknown rollout strategy"))
		}
		canaryPercent, threshold := 100, 20
		if in.CanaryPercent != nil {
			canaryPercent = *in.CanaryPercent
		}
		if in.FailureThresholdPercent != nil {
			threshold = *in.FailureThresholdPercent
		}
		if canaryPercent < 1 || canaryPercent > 100 || threshold < 1 || threshold > 100 {
			return invalidArgument("percent", errors.New("percentages must be between 1 and 100"))
		}
		if in.Strategy != "canary" {
			canaryPercent = 100
		}

		rv, err := q.GetRuntimeVersion(ctx, in.RuntimeVersionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("runtime version")
		}
		if err != nil {
			return err
		}
		if rv.Status != domain.RuntimePublished {
			return invalidArgument("runtime_version_id", errors.New("runtime version must be published"))
		}
		r, err := q.CreateRuntimeRollout(ctx, sqlc.CreateRuntimeRolloutParams{
			ID: ids.New(ids.RuntimeRollout), RuntimeVersionID: rv.ID, Strategy: in.Strategy,
			CanaryPercent: int32(canaryPercent), FailureThresholdPercent: int32(threshold), CreatedBy: userID, //nolint:gosec // validated 1..100
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "another runtime rollout is active or paused")
		}
		if err != nil {
			return err
		}
		if _, err := setDefaultRuntime(ctx, q, rv, RuntimeVerificationOverride{Force: in.Force, Reason: in.Reason}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "setDefaultRuntime", ResourceType: "runtime_version", ResourceID: rv.ID, Params: map[string]any{"force": in.Force, "reason": in.Reason}}); err != nil {
			return err
		}
		if err := s.record(ctx, q, r, "createRuntimeRollout", false); err != nil {
			return err
		}
		out, err = s.view(ctx, q, r)
		return err
	})
	return out, err
}

// Get returns a platform release and audits its cross-tenant progress read.
func (s *RuntimeRolloutService) Get(ctx context.Context, id string) (RuntimeRolloutView, error) {
	var out RuntimeRolloutView
	err := s.platform(ctx, func(q *sqlc.Queries, _ string) error {
		r, err := q.GetRuntimeRollout(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("runtime rollout")
		}
		if err != nil {
			return err
		}
		if out, err = s.view(ctx, q, r); err != nil {
			return err
		}
		return s.record(ctx, q, r, "getRuntimeRollout", false)
	})
	return out, err
}

// List returns releases with cursor pagination and cross-tenant progress.
func (s *RuntimeRolloutService) List(ctx context.Context, pageSize int, token string) (RuntimeRolloutPage, error) {
	out := RuntimeRolloutPage{Items: []RuntimeRolloutView{}}
	err := s.platform(ctx, func(q *sqlc.Queries, _ string) error {
		cursor, err := pagination.Decode(token)
		if err != nil {
			return invalidArgument("page_token", err)
		}
		after := ""
		if cursor != nil {
			after = cursor.ID
		}
		n := pagination.PageSize(pageSize)
		rows, err := q.ListRuntimeRollouts(ctx, sqlc.ListRuntimeRolloutsParams{AfterID: after, MaxRows: int32(n + 1)}) //nolint:gosec // capped at 200
		if err != nil {
			return err
		}
		if len(rows) > n {
			out.NextPageToken = pagination.Encode(pagination.Cursor{ID: rows[n-1].ID})
			rows = rows[:n]
		}
		for _, r := range rows {
			v, err := s.view(ctx, q, r)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, v)
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "listRuntimeRollouts", ResourceType: "runtime_rollout"})
	})
	return out, err
}

// Change serializes pause/resume/cancel/promote with the sweeper on the rollout row.
func (s *RuntimeRolloutService) Change(ctx context.Context, id, action string, percent int) (RuntimeRolloutView, error) {
	var out RuntimeRolloutView
	err := s.platform(ctx, func(q *sqlc.Queries, _ string) error {
		r, err := q.LockRuntimeRollout(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("runtime rollout")
		}
		if err != nil {
			return err
		}
		invalid := func() error { return errs.New(errs.CodeInvalidState, "invalid rollout state or action") }
		switch action {
		case "pause":
			if r.Status != "active" {
				return invalid()
			}
			r.Status, r.PauseReason = "paused", "manual"
		case "resume":
			if r.Status != "paused" {
				return invalid()
			}
			r.Status, r.PauseReason = "active", ""
		case "cancel":
			if r.Status != "active" && r.Status != "paused" {
				return invalid()
			}
			r.Status, r.PauseReason = "cancelled", ""
		case "promote":
			if r.Strategy != "canary" || (r.Status != "active" && r.Status != "paused") {
				return invalid()
			}
			if percent <= int(r.CanaryPercent) || percent > 100 {
				return invalidArgument("canary_percent", errors.New("percentage must increase and be at most 100"))
			}
			r.CanaryPercent = int32(percent) //nolint:gosec // validated 1..100
		default:
			return invalid()
		}
		r, err = q.ChangeRuntimeRollout(ctx, sqlc.ChangeRuntimeRolloutParams{ID: r.ID, Status: r.Status, PauseReason: r.PauseReason, CanaryPercent: r.CanaryPercent})
		if err != nil {
			return err
		}
		if err := s.record(ctx, q, r, action+"RuntimeRollout", false); err != nil {
			return err
		}
		out, err = s.view(ctx, q, r)
		return err
	})
	return out, err
}

func rolloutIncludes(r sqlc.RuntimeRollout, inst sqlc.AgentInstance) bool {
	return r.Strategy != "canary" || domain.RuntimeRolloutBucket(inst.ID) < uint32(r.CanaryPercent) //nolint:gosec // DB CHECK 1..100
}

func (s *RuntimeRolloutService) candidates(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, after string) ([]sqlc.AgentInstance, error) {
	return q.ListRuntimeRolloutCandidates(ctx, sqlc.ListRuntimeRolloutCandidatesParams{RuntimeVersionID: r.RuntimeVersionID, AfterID: after, MaxRows: runtimeRolloutBatch})
}

func (s *RuntimeRolloutService) view(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout) (RuntimeRolloutView, error) {
	v := RuntimeRolloutView{Rollout: r}
	var err error
	if v.Progress, err = q.GetRuntimeRolloutProgress(ctx, sqlc.GetRuntimeRolloutProgressParams{RolloutID: r.ID}); err != nil {
		return v, err
	}
	after := ""
	for {
		rows, err := s.candidates(ctx, q, r, after)
		if err != nil {
			return v, err
		}
		for _, inst := range rows {
			if rolloutIncludes(r, inst) {
				v.RemainingEligible++
			}
		}
		if len(rows) < runtimeRolloutBatch {
			return v, nil
		}
		after = rows[len(rows)-1].ID
	}
}

func (s *RuntimeRolloutService) record(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, action string, system bool) error {
	entry := audit.Entry{
		Action: action, ResourceType: "runtime_rollout", ResourceID: r.ID,
		Params: map[string]any{"runtime_version_id": r.RuntimeVersionID, "strategy": r.Strategy, "canary_percent": r.CanaryPercent, "status": r.Status, "pause_reason": r.PauseReason},
	}
	if system {
		entry.ActorType, entry.ActorID = audit.ActorSystem, "system"
	}
	return s.audit.Record(ctx, q, entry)
}

// Sweep reconciles blocked runtimes independently, then advances the open rollout.
func (s *RuntimeRolloutService) Sweep(ctx context.Context, now time.Time) error {
	if err := s.sweepBlocked(ctx, now); err != nil {
		return err
	}
	if err := s.notifyFailedAutoBuilds(ctx, now); err != nil {
		return err
	}
	// 修订发布的 when_idle（第 78 项）与发布计划共用空闲判断与重启路径。
	if err := s.sweepWhenIdleImages(ctx, now); err != nil {
		return err
	}
	var r sqlc.RuntimeRollout
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		r, err = q.GetOpenRuntimeRollout(ctx)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Observe finished attempts before starting more instances, including while manually paused.
	if err := s.refresh(ctx, r.ID, now); err != nil {
		return err
	}
	after := ""
	for {
		var rows []sqlc.AgentInstance
		err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			rows, err = s.candidates(ctx, q, r, after)
			return err
		})
		if err != nil {
			return err
		}
		for _, inst := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.advance(ctx, r.ID, r.Strategy != "on_next_start", inst, now); err != nil {
				return fmt.Errorf("advance runtime rollout instance %s: %w", inst.ID, err)
			}
		}
		if len(rows) < runtimeRolloutBatch {
			break
		}
		after = rows[len(rows)-1].ID
	}
	return s.refresh(ctx, r.ID, now)
}

func (s *RuntimeRolloutService) refresh(ctx context.Context, id string, now time.Time) error {
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		r, err := q.LockRuntimeRollout(ctx, id)
		if err != nil {
			return err
		}
		tenants, err := q.ListRuntimeRolloutTenants(ctx, sqlc.ListRuntimeRolloutTenantsParams{RolloutID: r.ID})
		if err != nil {
			return err
		}
		for _, tenantID := range tenants {
			if err := q.RefreshRuntimeRolloutProgress(ctx, sqlc.RefreshRuntimeRolloutProgressParams{TenantID: tenantID, RolloutID: r.ID, Target: r.RuntimeVersionID}); err != nil {
				return err
			}
			if err := q.RefreshPendingRuntimeRolloutProgress(ctx, sqlc.RefreshPendingRuntimeRolloutProgressParams{TenantID: tenantID, RolloutID: r.ID, RuntimeVersionID: r.RuntimeVersionID}); err != nil {
				return err
			}
		}
		if r.Status != "active" {
			return nil
		}
		v, err := s.view(ctx, q, r)
		if err != nil {
			return err
		}
		target, err := q.GetRuntimeVersion(ctx, r.RuntimeVersionID)
		if err != nil {
			return err
		}
		action := ""
		switch {
		case target.Status == domain.RuntimeBlocked:
			r.Status, r.PauseReason, action = "paused", "target_runtime_blocked", "autoPauseRuntimeRollout"
		case r.Strategy == "canary" && domain.RuntimeRolloutAutoPause(v.Progress.Applied, v.Progress.Failed, r.FailureThresholdPercent):
			r.Status, r.PauseReason, action = "paused", "failure_threshold_exceeded", "autoPauseRuntimeRollout"
		case (r.Strategy != "canary" || r.CanaryPercent == 100) && v.RemainingEligible == 0 && v.Progress.Pending == 0 && v.Progress.Upgrading == 0:
			r.Status, action = "completed", "completeRuntimeRollout"
		}
		if action == "" {
			return nil
		}
		if _, err := q.ChangeRuntimeRollout(ctx, sqlc.ChangeRuntimeRolloutParams{ID: r.ID, Status: r.Status, PauseReason: r.PauseReason, CanaryPercent: r.CanaryPercent}); err != nil {
			return err
		}
		if err := s.record(ctx, q, r, action, true); err != nil {
			return err
		}
		if r.Status == "paused" {
			return s.notifyRolloutPaused(ctx, q, r, now)
		}
		return nil
	})
}

// advance 推进一个候选实例；mayRestart 为假（on_next_start）时不会重启，不读取实例内活跃度。
func (s *RuntimeRolloutService) advance(ctx context.Context, rolloutID string, mayRestart bool, candidate sqlc.AgentInstance, now time.Time) error {
	inUse := true
	if mayRestart {
		inUse = s.inUse(ctx, candidate, now)
	}
	return s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		r, err := q.LockRuntimeRollout(ctx, rolloutID)
		if err != nil || r.Status != "active" {
			return err
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: candidate.TenantID, ID: candidate.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !runtimeRolloutEligible(inst, r.RuntimeVersionID) || !rolloutIncludes(r, inst) {
			return nil
		}
		tracked, err := q.GetRuntimeRolloutInstance(ctx, sqlc.GetRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		untracked := errors.Is(err, pgx.ErrNoRows)
		if !untracked && tracked.Status != "pending" && tracked.Status != "waiting_image" {
			return nil
		}
		if inst.PendingRuntimeVersionID.Valid && (inst.PendingRuntimeVersionID.String != r.RuntimeVersionID || untracked) {
			return nil
		}
		if !inst.PendingRuntimeVersionID.Valid && inst.CustomImageID.Valid {
			// 自定义镜像在目标版本上还没有可用构建：记为 waiting_image 并按需排队构建，不设置待生效版本；构建成功后继续（CI5）。
			ready, err := s.imageReady(ctx, q, inst, r.RuntimeVersionID, false, time.Time{}, now)
			if err != nil {
				return err
			}
			if !ready {
				if untracked {
					if err := q.TrackWaitingRuntimeRolloutInstance(ctx, sqlc.TrackWaitingRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID}); err != nil {
						return err
					}
					return s.audit.Record(ctx, q, audit.Entry{
						TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "waitRuntimeRolloutImage", ResourceType: "instance", ResourceID: inst.ID,
						Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID, "custom_image_id": inst.CustomImageID.String},
					})
				}
				return nil
			}
			if !untracked && tracked.Status == "waiting_image" {
				if _, err := q.ResumeWaitingRuntimeRolloutInstance(ctx, sqlc.ResumeWaitingRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID}); err != nil {
					return err
				}
			}
		}
		if !inst.PendingRuntimeVersionID.Valid {
			if _, err := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: text(r.RuntimeVersionID)}); err != nil {
				return err
			}
			if err := q.TrackRuntimeRolloutInstance(ctx, sqlc.TrackRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "scheduleRuntimeRolloutInstance", ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID},
			}); err != nil {
				return err
			}
		}
		restart := r.Strategy == "when_idle" || r.Strategy == "canary"
		if r.Strategy == "scheduled" {
			tenant, err := q.GetTenant(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			window, err := domain.ParseMaintenanceWindow(tenant.MaintenanceWindow)
			if err != nil {
				return err
			}
			restart = window.Contains(now, tenant.DefaultTimezone)
		}
		if !restart {
			return nil
		}
		op, err := s.restartIdle(ctx, q, tx, inst, inUse, now)
		if err != nil || op == nil {
			return err
		}
		return q.MarkRuntimeRolloutUpgrading(ctx, sqlc.MarkRuntimeRolloutUpgradingParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID, OperationID: text(op.ID)})
	})
}

func runtimeRolloutEligible(inst sqlc.AgentInstance, target string) bool {
	return inst.RuntimeVersionID != target && (inst.State == "running" || inst.State == "hibernated" || inst.State == "stopped")
}

// restartIdle 在 q 的事务中重启空闲的实例；inUse 是事务外读取的实例内活跃度（RuntimeRolloutService.inUse），为真时不重启。
func (s *RuntimeRolloutService) restartIdle(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, inUse bool, now time.Time) (*sqlc.Operation, error) {
	if inUse {
		return nil, nil
	}
	op, err := lifecycle.RestartIfIdle(ctx, q, tx, s.queue, inst, now)
	if err != nil || op == nil {
		return nil, err
	}
	if err := s.audit.Record(ctx, q, audit.Entry{TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "rolloutRestartInstance", ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"operation_id": op.ID}}); err != nil {
		return nil, err
	}
	return op, nil
}
