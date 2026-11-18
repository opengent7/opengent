package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// VerificationSettings selects the tenant project and member used for platform verification.
type VerificationSettings struct {
	TenantID      string `json:"tenant_id"`
	ProjectID     string `json:"project_id"`
	OwnerID       string `json:"owner_id"`
	InstanceClass string `json:"instance_class,omitempty"`
}

func parseVerificationSettings(raw []byte) (*VerificationSettings, error) {
	var v VerificationSettings
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	if v.TenantID == "" {
		return nil, nil
	}
	return &v, nil
}

func validateVerificationSettings(ctx context.Context, q *sqlc.Queries, v VerificationSettings) error {
	if v.TenantID == "" || v.ProjectID == "" || v.OwnerID == "" {
		return invalidArgument("verification", errors.New("tenant_id, project_id and owner_id are required"))
	}
	tenant, err := q.GetTenant(ctx, v.TenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return invalidArgument("verification", errors.New("unknown tenant"))
	}
	if err != nil {
		return err
	}
	if tenant.Status != domain.TenantActive {
		return invalidArgument("verification", errors.New("tenant must be active"))
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: v.TenantID, ID: v.ProjectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return invalidArgument("verification", errors.New("unknown project in tenant"))
	}
	if err != nil {
		return err
	}
	if err := projectActive(project); err != nil {
		return err
	}
	if err := checkInstanceOwner(ctx, q, project, v.OwnerID); err != nil {
		return err
	}
	_, err = resolveInstanceClass(ctx, q, v.TenantID, v.ProjectID, v.InstanceClass)
	return err
}

// RuntimeSelfChecker invokes checks through the lifecycle controller.
type RuntimeSelfChecker interface {
	// SelfCheck returns the instance checks used to decide whether its runtime can be released.
	SelfCheck(context.Context, sqlc.AgentInstance) ([]runtimeagent.Check, error)
}

// RuntimeVerificationReport records checks and timings. Settings are snapshotted for crash-safe creation
// and are omitted by the public response mapper.
type RuntimeVerificationReport struct {
	Checks     []runtimeagent.Check  `json:"checks"`
	StartedAt  *time.Time            `json:"started_at,omitempty"`
	DurationMS int64                 `json:"duration_ms,omitempty"`
	Settings   *VerificationSettings `json:"settings,omitempty"`
}

// RuntimeVerificationService runs platform verification instances and enforces report persistence.
type RuntimeVerificationService struct {
	store     Store
	audit     *audit.Recorder
	instances *InstanceService
	checker   RuntimeSelfChecker
}

// NewRuntimeVerificationService creates the platform verification reconciler.
func NewRuntimeVerificationService(s Store, rec *audit.Recorder, instances *InstanceService, checker RuntimeSelfChecker) *RuntimeVerificationService {
	return &RuntimeVerificationService{store: s, audit: rec, instances: instances, checker: checker}
}

// Create starts a verification, serialized against runtime status/default changes.
func (s *RuntimeVerificationService) Create(ctx context.Context, ref string) (RuntimeVerificationView, error) {
	var out sqlc.RuntimeVerification
	platform := NewPlatformService(s.store, s.audit, DeploymentInfo{})
	err := platform.platform(ctx, authz.PlatformManageCatalog, func(q *sqlc.Queries, userID string) error {
		rv, err := q.GetRuntimeVersion(ctx, ref)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("runtime version")
		}
		if err != nil {
			return err
		}
		if rv.Status == domain.RuntimeBlocked {
			return errs.New(errs.CodeInvalidState, "blocked runtime versions cannot be verified")
		}
		settings, err := q.GetPlatformSettings(ctx)
		if err != nil {
			return err
		}
		cfg, err := parseVerificationSettings(settings.Verification)
		if err != nil {
			return err
		}
		if cfg == nil {
			return errs.New(errs.CodeInvalidState, "runtime verification project is not configured")
		}
		report, err := json.Marshal(RuntimeVerificationReport{Checks: []runtimeagent.Check{}, Settings: cfg})
		if err != nil {
			return err
		}
		out, err = q.CreateRuntimeVerification(ctx, sqlc.CreateRuntimeVerificationParams{ID: ids.New(ids.RuntimeVerification), RuntimeVersionID: rv.ID, TenantID: cfg.TenantID, Report: report, CreatedBy: userID})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "runtime verification is already in progress")
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "verifyRuntime", ResourceType: "runtime_verification", ResourceID: out.ID, Params: map[string]any{"runtime_version_id": rv.ID}})
	})
	if err != nil {
		return RuntimeVerificationView{}, err
	}
	return newRuntimeVerificationView(out)
}

// RuntimeVerificationPage lists reports latest first.
type RuntimeVerificationPage struct {
	Items         []RuntimeVerificationView
	NextPageToken string
}

// List returns verification history to super administrators.
func (s *RuntimeVerificationService) List(ctx context.Context, ref string, size int, token string) (RuntimeVerificationPage, error) {
	out := RuntimeVerificationPage{Items: []RuntimeVerificationView{}}
	var rows []sqlc.RuntimeVerification
	platform := NewPlatformService(s.store, s.audit, DeploymentInfo{})
	err := platform.platform(ctx, authz.PlatformManageCatalog, func(q *sqlc.Queries, _ string) error {
		rv, err := q.GetRuntimeVersion(ctx, ref)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("runtime version")
		}
		if err != nil {
			return err
		}
		at, id, n, err := pageArgs(token, size)
		if err != nil {
			return err
		}
		rows, err = q.ListRuntimeVerifications(ctx, sqlc.ListRuntimeVerificationsParams{RuntimeVersionID: rv.ID, BeforeAt: at, BeforeID: id, MaxRows: int32(n + 1)}) //nolint:gosec // page size capped at 200
		if err != nil {
			return err
		}
		if len(rows) > n {
			out.NextPageToken = nextToken(rows[n-1].CreatedAt, rows[n-1].ID)
			rows = rows[:n]
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "listRuntimeVerifications", ResourceType: "runtime_version", ResourceID: rv.ID})
	})
	if err != nil {
		return RuntimeVerificationPage{}, err
	}
	for _, r := range rows {
		v, err := newRuntimeVerificationView(r)
		if err != nil {
			return RuntimeVerificationPage{}, err
		}
		out.Items = append(out.Items, v)
	}
	return out, nil
}

// SweepVerifications advances each record once; completed rows remain candidates until cleanup finishes.
func (s *RuntimeVerificationService) SweepVerifications(ctx context.Context, now time.Time) error {
	after := ""
	var failures []error
	for {
		var rows []sqlc.RuntimeVerification
		err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListUnfinishedRuntimeVerifications(ctx, sqlc.ListUnfinishedRuntimeVerificationsParams{AfterID: after, MaxRows: 100})
			return err
		})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.advance(ctx, row.ID, now); err != nil {
				failures = append(failures, fmt.Errorf("verification %s: %w", row.ID, err))
			}
		}
		if len(rows) < 100 {
			return errors.Join(failures...)
		}
		after = rows[len(rows)-1].ID
	}
}

func (s *RuntimeVerificationService) advance(ctx context.Context, id string, now time.Time) error {
	return s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		v, err := q.LockRuntimeVerification(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var report RuntimeVerificationReport
		if err := json.Unmarshal(v.Report, &report); err != nil {
			return fmt.Errorf("decode runtime verification %s report: %w", v.ID, err)
		}
		if v.Status == "pending" {
			if report.Settings == nil {
				return s.finish(ctx, q, v, report, now, "verification configuration missing")
			}
			cfg := *report.Settings
			var op *InstanceOp
			// A savepoint rolls back partial instance/operation writes on a validation or queue failure,
			// while allowing the failed verification to be stored in this same transaction.
			nested, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			nq := q.WithTx(nested)
			err = validateVerificationSettings(ctx, nq, cfg)
			if err == nil {
				m, memberErr := nq.GetMember(ctx, sqlc.GetMemberParams{TenantID: cfg.TenantID, UserID: cfg.OwnerID})
				err = memberErr
				if err == nil && v.CustomImageBuildID.Valid {
					// 镜像验证（自定义镜像 CI4）：实例使用构建产物（verifying 状态的构建）。
					in := CreateInstanceInput{Name: "verify-" + v.ID, ProjectID: cfg.ProjectID, InstanceClass: cfg.InstanceClass}
					var b sqlc.CustomImageBuild
					b, err = nq.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: v.TenantID, ID: v.CustomImageBuildID.String})
					if err == nil && (b.Status != domain.BuildVerifying || b.ImageRef == "") {
						err = errors.New("the build is no longer waiting for verification")
					}
					if err == nil {
						in.customImage = &instanceCustomImage{ImageRef: b.ImageRef, CustomImageID: b.CustomImageID, BuildID: b.ID}
						err = s.instances.createInTx(ctx, nq, nested, store.Scope{TenantID: cfg.TenantID}, authz.Principal{UserID: cfg.OwnerID, TenantRole: m.Role}, in, cfg.OwnerID, v.RuntimeVersionID, lifecycle.Actor{System: true}, in.Name, "", &op)
					}
				} else if err == nil {
					in := CreateInstanceInput{Name: "verify-" + v.ID, ProjectID: cfg.ProjectID, InstanceClass: cfg.InstanceClass}
					err = s.instances.createInTx(ctx, nq, nested, store.Scope{TenantID: cfg.TenantID}, authz.Principal{UserID: cfg.OwnerID, TenantRole: m.Role}, in, cfg.OwnerID, v.RuntimeVersionID, lifecycle.Actor{System: true}, in.Name, "", &op)
				}
			}
			if err != nil {
				if rollbackErr := nested.Rollback(ctx); rollbackErr != nil {
					return errors.Join(err, rollbackErr)
				}
				// Errors can originate from providers or data access; persist only a fixed message.
				return s.finish(ctx, q, v, report, now, "verification instance creation failed")
			}
			if err := nested.Commit(ctx); err != nil {
				return err
			}
			report.StartedAt = &now
			raw, err := json.Marshal(report)
			if err != nil {
				return err
			}
			_, err = q.UpdateRuntimeVerification(ctx, sqlc.UpdateRuntimeVerificationParams{ID: v.ID, Status: "running", InstanceID: text(op.Instance.ID), Report: raw})
			return err
		}
		if v.Status == "running" {
			inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: v.TenantID, ID: v.InstanceID.String})
			if errors.Is(err, pgx.ErrNoRows) {
				return s.finish(ctx, q, v, report, now, "verification instance no longer exists")
			}
			if err != nil {
				return err
			}
			failure := ""
			switch {
			case inst.State == string(domain.StateFailed):
				failure = "verification instance failed"
			case inst.RuntimeVersionID != v.RuntimeVersionID || (inst.PendingRuntimeVersionID.Valid && inst.PendingRuntimeVersionID.String != v.RuntimeVersionID):
				failure = "verification instance runtime version changed"
			case inst.State == string(domain.StateRunning):
				started := time.Now()
				report.Checks, err = s.checker.SelfCheck(ctx, inst)
				now = now.Add(time.Since(started))
				if err != nil {
					failure = "instance selfcheck request failed"
				} else if !verificationPassed(report.Checks) {
					failure = "instance selfcheck failed"
				}
			case !now.Before(v.CreatedAt.Time.Add(15 * time.Minute)):
				failure = "verification timed out after 15 minutes"
			default:
				return nil
			}
			if err := s.finish(ctx, q, v, report, now, failure); err != nil {
				return err
			}
		}
		return s.cleanup(ctx, q, tx, v)
	})
}

func verificationPassed(checks []runtimeagent.Check) bool {
	required := map[string]bool{"t3": false, "codex": false, "claude": false, "home_writable": false, "runtime_running": false}
	for _, c := range checks {
		seen, known := required[c.Name]
		if known {
			if seen || (c.Status == "skip" && c.Name != "codex" && c.Name != "claude") {
				return false
			}
			required[c.Name] = true
		}
		if c.Status != "pass" && c.Status != "skip" {
			return false
		}
		if len(c.Detail) > 200 {
			return false
		}
	}
	for _, seen := range required {
		if !seen {
			return false
		}
	}
	return true
}

func (s *RuntimeVerificationService) finish(ctx context.Context, q *sqlc.Queries, v sqlc.RuntimeVerification, report RuntimeVerificationReport, now time.Time, failure string) error {
	status := "passed"
	if failure != "" {
		status = "failed"
	}
	report.DurationMS = max(0, now.Sub(v.CreatedAt.Time).Milliseconds())
	if report.Checks == nil {
		report.Checks = []runtimeagent.Check{}
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = q.UpdateRuntimeVerification(ctx, sqlc.UpdateRuntimeVerificationParams{ID: v.ID, Status: status, InstanceID: v.InstanceID, Report: raw, Error: failure, FinishedAt: ts(now)})
	if err != nil {
		return err
	}
	if v.CustomImageBuildID.Valid {
		if err := finishImageVerification(ctx, q, s.audit, v, failure); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: v.TenantID, ActorType: audit.ActorSystem, ActorID: imageVerificationActor, Action: "imageVerificationFinished",
			ResourceType: "custom_image_build", ResourceID: v.CustomImageBuildID.String,
			Params: map[string]any{"verification_id": v.ID, "status": status, "instance_id": v.InstanceID.String},
		})
	}
	return s.audit.Record(ctx, q, audit.Entry{ActorType: audit.ActorSystem, ActorID: "runtime-verification", Action: "runtimeVerificationFinished", ResourceType: "runtime_verification", ResourceID: v.ID, Params: map[string]any{"runtime_version_id": v.RuntimeVersionID, "status": status, "instance_id": v.InstanceID.String}})
}

func (s *RuntimeVerificationService) cleanup(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, v sqlc.RuntimeVerification) error {
	if !v.InstanceID.Valid {
		return nil
	}
	inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: v.TenantID, ID: v.InstanceID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if inst.State == string(domain.StateDeleting) || inst.State == string(domain.StatePurged) || domain.CheckAction(domain.InstanceState(inst.State), domain.ActionForceDelete, true) != nil {
		return nil
	}
	_, _, err = s.instances.delete(ctx, q, tx, inst, true, lifecycle.Actor{System: true}, "")
	if errors.Is(err, domain.ErrOperationInProgress) {
		return nil
	}
	return err
}
