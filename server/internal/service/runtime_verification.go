package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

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

type RuntimeSelfChecker interface {
	SelfCheck(context.Context, sqlc.AgentInstance) ([]runtimeagent.Check, error)
}

type RuntimeVerificationReport struct {
	Checks     []runtimeagent.Check                `json:"checks"`
	Coverage   *domain.RuntimeVerificationCoverage `json:"coverage,omitempty"`
	GateB      *GateBEvidence                      `json:"gate_b,omitempty"`
	StartedAt  *time.Time                          `json:"started_at,omitempty"`
	DurationMS int64                               `json:"duration_ms,omitempty"`
	Settings   *VerificationSettings               `json:"settings,omitempty"`
}

const runtimeVerificationSweepConcurrency = 8

type RuntimeVerificationService struct {
	store              Store
	audit              *audit.Recorder
	instances          *InstanceService
	checker            RuntimeSelfChecker
	gateB              RuntimeGateBRunner
	onRuntimePublished func(ctx context.Context, rv sqlc.RuntimeVersion)

	inFlightMu sync.Mutex
	inFlight   map[string]struct{}
}

func (s *RuntimeVerificationService) acquireInFlight(id string) bool {
	s.inFlightMu.Lock()
	defer s.inFlightMu.Unlock()
	if s.inFlight == nil {
		s.inFlight = make(map[string]struct{})
	}
	if _, exists := s.inFlight[id]; exists {
		return false
	}
	s.inFlight[id] = struct{}{}
	return true
}

func (s *RuntimeVerificationService) releaseInFlight(id string) {
	s.inFlightMu.Lock()
	delete(s.inFlight, id)
	s.inFlightMu.Unlock()
}

func NewRuntimeVerificationService(s Store, rec *audit.Recorder, instances *InstanceService, checker RuntimeSelfChecker) *RuntimeVerificationService {
	return &RuntimeVerificationService{store: s, audit: rec, instances: instances, checker: checker}
}

func (s *RuntimeVerificationService) SetGateBRunner(r RuntimeGateBRunner) {
	s.gateB = r
}

func (s *RuntimeVerificationService) HasGateBRunner() bool {
	return s != nil && s.gateB != nil
}

func (s *RuntimeVerificationService) SetRuntimePublishedHook(fn func(ctx context.Context, rv sqlc.RuntimeVersion)) {
	s.onRuntimePublished = fn
}

func (s *RuntimeVerificationService) StartIfConfigured(ctx context.Context, runtimeID string, revision int64, actorID string, system bool) (string, error) {
	var createdID string
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		rv, err := q.LockRuntimeVersionByID(ctx, runtimeID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (rv.Status == domain.RuntimeBlocked || rv.MetadataRevision != revision)) {
			return nil
		}
		if err != nil {
			return err
		}
		if latest, err := q.GetLatestRuntimeVerification(ctx, rv.ID); err == nil && (latest.Status == "pending" || latest.Status == "running") {
			return nil
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		settings, err := q.GetPlatformSettings(ctx)
		if err != nil {
			return err
		}
		cfg, err := parseVerificationSettings(settings.Verification)
		if err != nil || cfg == nil {
			return err
		}
		report, err := json.Marshal(RuntimeVerificationReport{Checks: []runtimeagent.Check{}, Settings: cfg})
		if err != nil {
			return err
		}
		nested, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		out, err := q.WithTx(nested).CreateRuntimeVerification(ctx, sqlc.CreateRuntimeVerificationParams{
			ID: ids.New(ids.RuntimeVerification), RuntimeVersionID: rv.ID, TenantID: cfg.TenantID, Report: report, CreatedBy: actorID,
			MetadataRevision: rv.MetadataRevision,
		})
		if err != nil {
			if rbErr := nested.Rollback(ctx); rbErr != nil {
				return errors.Join(err, rbErr)
			}
			if isUniqueViolation(err) {
				return nil
			}
			return err
		}
		if err := nested.Commit(ctx); err != nil {
			return err
		}
		createdID = out.ID
		entry := audit.Entry{
			Action: "verifyRuntime", ResourceType: "runtime_verification", ResourceID: out.ID,
			Params: map[string]any{"runtime_version_id": rv.ID, "auto_triggered": true},
		}
		if system {
			entry.ActorType = audit.ActorSystem
			entry.ActorID = actorID
		}
		return s.audit.Record(ctx, q, entry)
	})
	return createdID, err
}

func (s *RuntimeVerificationService) Create(ctx context.Context, ref string) (RuntimeVerificationView, error) {
	var out sqlc.RuntimeVerification
	platform := NewPlatformService(s.store, s.audit, DeploymentInfo{})
	err := platform.platform(ctx, authz.PlatformManageCatalog, func(q *sqlc.Queries, userID string) error {
		rv, err := q.GetRuntimeVersion(ctx, ref)
		if err != nil {
			return notFoundOr(err, "runtime version")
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
		out, err = q.CreateRuntimeVerification(ctx, sqlc.CreateRuntimeVerificationParams{
			ID: ids.New(ids.RuntimeVerification), RuntimeVersionID: rv.ID, TenantID: cfg.TenantID, Report: report, CreatedBy: userID,
			MetadataRevision: rv.MetadataRevision,
		})
		if err != nil {
			return conflictOr(err, "runtime verification is already in progress")
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "verifyRuntime", ResourceType: "runtime_verification", ResourceID: out.ID, Params: map[string]any{"runtime_version_id": rv.ID}})
	})
	if err != nil {
		return RuntimeVerificationView{}, err
	}
	return newRuntimeVerificationView(out)
}

type RuntimeVerificationPage = Page[RuntimeVerificationView]

func (s *RuntimeVerificationService) List(ctx context.Context, ref string, size int, token string) (RuntimeVerificationPage, error) {
	var rows []sqlc.RuntimeVerification
	var n int
	platform := NewPlatformService(s.store, s.audit, DeploymentInfo{})
	err := platform.platform(ctx, authz.PlatformManageCatalog, func(q *sqlc.Queries, _ string) error {
		rv, err := q.GetRuntimeVersion(ctx, ref)
		if err != nil {
			return notFoundOr(err, "runtime version")
		}
		at, id, sz, err := pageArgs(token, size)
		if err != nil {
			return err
		}
		n = sz
		rows, err = q.ListRuntimeVerifications(ctx, sqlc.ListRuntimeVerificationsParams{RuntimeVersionID: rv.ID, BeforeAt: at, BeforeID: id, MaxRows: pageLimit(n)})
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "listRuntimeVerifications", ResourceType: "runtime_version", ResourceID: rv.ID})
	})
	if err != nil {
		return RuntimeVerificationPage{}, err
	}
	return buildPageErr(rows, n,
		func(r sqlc.RuntimeVerification) (time.Time, string) { return r.CreatedAt.Time, r.ID },
		newRuntimeVerificationView,
	)
}

func (s *RuntimeVerificationService) SweepVerifications(ctx context.Context, now time.Time) error {
	after := ""
	var failures []error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		params := sqlc.ListUnfinishedRuntimeVerificationsParams{AfterID: after, MaxRows: 100}
		var rows []sqlc.RuntimeVerification
		err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			listed, err := q.ListUnfinishedRuntimeVerifications(ctx, params)
			if err != nil {
				return err
			}
			rows = listed
			return nil
		})
		if err != nil {
			return err
		}
		pageErrs := make([]error, len(rows))
		var g errgroup.Group
		g.SetLimit(runtimeVerificationSweepConcurrency)
		for i, row := range rows {
			if err := ctx.Err(); err != nil {
				break
			}
			idx := i
			verifID := row.ID
			g.Go(func() error {
				if err := ctx.Err(); err != nil {
					return nil
				}
				if err := s.advance(ctx, verifID, now); err != nil {
					pageErrs[idx] = fmt.Errorf("verification %s: %w", verifID, err)
				}
				return nil
			})
		}
		_ = g.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, perr := range pageErrs {
			if perr != nil {
				failures = append(failures, perr)
			}
		}
		if len(rows) < 100 {
			return errors.Join(failures...)
		}
		after = rows[len(rows)-1].ID
	}
}

var (
	errBuildNotVerifying          = errors.New("the custom image build is no longer waiting for verification")
	errVerificationOwnerNotMember = errors.New("verification owner is not an active member of the tenant")
)

func verificationCreationFailureMessage(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errBuildNotVerifying):
		return errBuildNotVerifying.Error()
	case errors.Is(err, errVerificationOwnerNotMember):
		return errVerificationOwnerNotMember.Error()
	}
	var ae *errs.Error
	if !errors.As(err, &ae) {
		return "verification instance creation failed"
	}
	switch ae.Code {
	case errs.CodeQuotaExceeded:
		scope, _ := ae.Details["scope"].(string)
		quota, _ := ae.Details["quota"].(string)
		switch scope {
		case "member", "project", "tenant":
			switch quota {
			case "instances", "running_instances", "cpu_millis", "memory_bytes", "disk_bytes":
				return fmt.Sprintf("verification instance blocked by %s quota (%s)", scope, quota)
			}
			return fmt.Sprintf("verification instance blocked by %s quota", scope)
		}
		return "verification instance blocked by instance quota"
	case errs.CodePermissionDenied:
		return "verification owner does not have permission to create instances in the verification project"
	case errs.CodeInvalidArgument:
		field, _ := ae.Details["field"].(string)
		switch field {
		case "owner_id":
			return "verification owner must be an active member who can create instances in the verification project"
		case "instance_class":
			return "verification instance class is not allowed in the verification project"
		case "target_id":
			return "verification target is not compatible with the verification instance class"
		case "verification":
			switch ae.Message {
			case "unknown tenant", "tenant must be active", "unknown project in tenant", "tenant_id, project_id and owner_id are required":
				return "verification configuration invalid: " + ae.Message
			}
			return "verification configuration is invalid"
		}
		return "verification configuration is invalid"
	case errs.CodeInvalidState:
		switch ae.Message {
		case "the project is archived":
			return "verification project is archived"
		case "runtime version is blocked":
			return "verification runtime version is blocked"
		case "no default runtime version is configured":
			return "no default runtime version is configured"
		}
		return "verification target or project is not in a valid state"
	case errs.CodeNotFound:
		switch ae.Message {
		case "project not found":
			return "verification project not found"
		case "instance class not found":
			return "verification instance class not found"
		case "runtime version not found":
			return "verification runtime version not found"
		case "target not found":
			return "verification target not found"
		}
		return "verification dependency not found"
	case errs.CodeConflict:
		return "verification instance conflict"
	default:
		return "verification instance creation failed"
	}
}

type verificationProbeSnapshot struct {
	v      sqlc.RuntimeVerification
	inst   sqlc.AgentInstance
	rv     sqlc.RuntimeVersion
	hasRV  bool
	report RuntimeVerificationReport
}

func (s *RuntimeVerificationService) advance(ctx context.Context, id string, now time.Time) error {
	if !s.acquireInFlight(id) {
		return nil
	}
	defer s.releaseInFlight(id)

	var (
		promoted *sqlc.RuntimeVersion
		probe    *verificationProbeSnapshot
	)
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		promoted = nil
		probe = nil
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
				_, err := s.finish(ctx, q, v, report, now, "verification configuration missing")
				return err
			}
			cfg := *report.Settings
			var op *InstanceOp
			nested, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			nq := q.WithTx(nested)
			err = validateVerificationSettings(ctx, nq, cfg)
			if err == nil {
				m, memberErr := nq.GetMember(ctx, sqlc.GetMemberParams{TenantID: cfg.TenantID, UserID: cfg.OwnerID})
				if errors.Is(memberErr, pgx.ErrNoRows) {
					err = errVerificationOwnerNotMember
				} else {
					err = memberErr
				}
				lease := &ephemeralLeaseSpec{
					ownerKind:   domain.EphemeralOwnerRuntimeVerification,
					ownerRefID:  v.ID,
					maxLifetime: 30 * time.Minute,
				}
				if err == nil {
					in := CreateInstanceInput{Name: "verify-" + v.ID, ProjectID: cfg.ProjectID, InstanceClass: cfg.InstanceClass, skipQuota: true, ephemeralLease: lease}
					if v.CustomImageBuildID.Valid {
						var b sqlc.CustomImageBuild
						b, err = nq.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: v.TenantID, ID: v.CustomImageBuildID.String})
						if err == nil && (b.Status != domain.BuildVerifying || b.ImageRef == "") {
							err = errBuildNotVerifying
						}
						if err == nil {
							in.customImage = &instanceCustomImage{ImageRef: b.ImageRef, CustomImageID: b.CustomImageID, BuildID: b.ID}
						}
					}
					if err == nil {
						err = s.instances.createInTx(ctx, nq, nested, store.Scope{TenantID: cfg.TenantID}, authz.Principal{UserID: cfg.OwnerID, TenantRole: m.Role}, in, cfg.OwnerID, v.RuntimeVersionID, lifecycle.Actor{System: true}, in.Name, "", &op)
					}
				}
			}
			if err != nil {
				if rollbackErr := nested.Rollback(ctx); rollbackErr != nil {
					return errors.Join(err, rollbackErr)
				}
				slog.WarnContext(ctx, "verification instance creation failed",
					"verification_id", v.ID,
					"tenant_id", v.TenantID,
					"runtime_version_id", v.RuntimeVersionID,
					"custom_image_build_id", v.CustomImageBuildID.String,
					"error", err,
				)
				_, ferr := s.finish(ctx, q, v, report, now, verificationCreationFailureMessage(err))
				return ferr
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
				_, ferr := s.finish(ctx, q, v, report, now, "verification instance no longer exists")
				return ferr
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
				rv, rerr := q.GetRuntimeVersionByID(ctx, v.RuntimeVersionID)
				if rerr != nil && !errors.Is(rerr, pgx.ErrNoRows) {
					return rerr
				}
				switch {
				case rerr == nil && rv.Status == domain.RuntimeBlocked:
					failure = "verification runtime version is blocked"
				case rerr == nil && rv.MetadataRevision != v.MetadataRevision:
					failure = "runtime metadata changed during verification"
				default:
					probe = &verificationProbeSnapshot{
						v:      v,
						inst:   inst,
						rv:     rv,
						hasRV:  rerr == nil,
						report: report,
					}
					return nil
				}
			case !now.Before(v.CreatedAt.Time.Add(15 * time.Minute)):
				failure = "verification timed out after 15 minutes"
			default:
				return nil
			}
			p, err := s.finish(ctx, q, v, report, now, failure)
			if err != nil {
				return err
			}
			promoted = p
		}
		return s.cleanup(ctx, q, tx, v)
	})
	if err != nil {
		return err
	}
	if probe != nil {
		report := probe.report
		failure := ""
		started := time.Now()
		var checkErr error
		report.Checks, checkErr = s.checker.SelfCheck(ctx, probe.inst)
		now = now.Add(time.Since(started))
		cov := &domain.RuntimeVerificationCoverage{
			SelfCheck: domain.GateCoverageFailed,
			GateB:     domain.GateCoverageNotRun,
		}
		if checkErr != nil {
			failure = "instance selfcheck request failed"
		} else if !verificationPassed(report.Checks) {
			failure = "instance selfcheck failed"
		} else {
			cov.SelfCheck = domain.GateCoveragePassed
			if s.gateB != nil && !probe.v.CustomImageBuildID.Valid {
				if !probe.hasRV || probe.rv.Status == domain.RuntimeBlocked || probe.rv.MetadataRevision != probe.v.MetadataRevision {
					cov.GateB = domain.GateCoverageBlocked
				} else {
					ev, gstatus, _ := s.gateB.RunGateB(ctx, probe.v, probe.rv, probe.inst)
					cov.GateB = gstatus
					report.GateB = &ev
				}
			}
		}
		report.Coverage = cov
		if err := ctx.Err(); err != nil {
			return err
		}
		err = s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			promoted = nil
			curV, err := q.LockRuntimeVerification(ctx, probe.v.ID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if curV.Status != "running" || !curV.InstanceID.Valid || curV.InstanceID.String != probe.inst.ID {
				return nil
			}
			curInst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: curV.TenantID, ID: curV.InstanceID.String})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			snapRunID := lifecycle.RuntimeRunOpID(probe.inst)
			if curInst.State != string(domain.StateRunning) ||
				curInst.RuntimeVersionID != curV.RuntimeVersionID ||
				(curInst.PendingRuntimeVersionID.Valid && curInst.PendingRuntimeVersionID.String != curV.RuntimeVersionID) ||
				curInst.StateChangedAt.Valid != probe.inst.StateChangedAt.Valid ||
				(curInst.StateChangedAt.Valid && !curInst.StateChangedAt.Time.Equal(probe.inst.StateChangedAt.Time)) ||
				lifecycle.RuntimeRunOpID(curInst) != snapRunID ||
				!lifecycle.SameRuntimeRun(probe.inst, curInst, snapRunID) {
				return nil
			}
			curRV, rerr := q.GetRuntimeVersionByID(ctx, curV.RuntimeVersionID)
			if errors.Is(rerr, pgx.ErrNoRows) {
				if probe.hasRV {
					return nil
				}
			} else if rerr != nil {
				return rerr
			} else if curRV.MetadataRevision != curV.MetadataRevision {
				return nil
			}
			p, err := s.finish(ctx, q, curV, report, now, failure)
			if err != nil {
				return err
			}
			promoted = p
			return s.cleanup(ctx, q, tx, curV)
		})
		if err != nil {
			return err
		}
	}
	if promoted != nil && s.onRuntimePublished != nil {
		s.onRuntimePublished(ctx, *promoted)
	}
	return nil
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

func verificationRuntimeFailure(ctx context.Context, q *sqlc.Queries, v sqlc.RuntimeVerification) (string, error) {
	rv, err := q.LockVerificationRuntime(ctx, v.RuntimeVersionID)
	if err != nil {
		return "", err
	}
	if rv.Status == domain.RuntimeBlocked {
		return "verification runtime version is blocked", nil
	}
	if rv.MetadataRevision != v.MetadataRevision {
		return "runtime metadata changed during verification", nil
	}
	return "", nil
}

func (s *RuntimeVerificationService) finish(ctx context.Context, q *sqlc.Queries, v sqlc.RuntimeVerification, report RuntimeVerificationReport, now time.Time, failure string) (*sqlc.RuntimeVersion, error) {
	if v.CustomImageBuildID.Valid {
		var err error
		failure, err = finishImageVerification(ctx, q, s.audit, v, failure)
		if err != nil {
			return nil, err
		}
	} else if failure == "" {
		if _, err := q.LockPlatformDefaultRuntimeRevision(ctx); err != nil {
			return nil, err
		}
		var err error
		failure, err = verificationRuntimeFailure(ctx, q, v)
		if err != nil {
			return nil, err
		}
	}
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
		return nil, err
	}
	_, err = q.UpdateRuntimeVerification(ctx, sqlc.UpdateRuntimeVerificationParams{ID: v.ID, Status: status, InstanceID: v.InstanceID, Report: raw, Error: failure, FinishedAt: ts(now)})
	if err != nil {
		return nil, err
	}
	if v.CustomImageBuildID.Valid {
		return nil, s.audit.Record(ctx, q, audit.Entry{
			TenantID: v.TenantID, ActorType: audit.ActorSystem, ActorID: imageVerificationActor, Action: "imageVerificationFinished",
			ResourceType: "custom_image_build", ResourceID: v.CustomImageBuildID.String,
			Params: map[string]any{"verification_id": v.ID, "status": status, "instance_id": v.InstanceID.String},
		})
	}
	if err := s.audit.Record(ctx, q, audit.Entry{
		ActorType: audit.ActorSystem, ActorID: "runtime-verification", Action: "runtimeVerificationFinished",
		ResourceType: "runtime_verification", ResourceID: v.ID,
		Params: map[string]any{"runtime_version_id": v.RuntimeVersionID, "status": status, "instance_id": v.InstanceID.String},
	}); err != nil {
		return nil, err
	}
	if status != "passed" {
		return nil, nil
	}
	return s.maybeAutoPromoteRuntime(ctx, q, v, report)
}

func (s *RuntimeVerificationService) maybeAutoPromoteRuntime(ctx context.Context, q *sqlc.Queries, v sqlc.RuntimeVerification, report RuntimeVerificationReport) (*sqlc.RuntimeVersion, error) {
	raw, err := q.GetRuntimeRegistrationSettings(ctx)
	if err != nil {
		return nil, err
	}
	regSettings, err := domain.ParseRuntimeRegistrationSettings(raw)
	if err != nil || regSettings.AutoPromote != domain.RuntimeAutoPromoteOnVerified {
		return nil, err
	}
	if ok, _ := domain.EvaluateRuntimePromotionGates(report.Coverage, "passed", regSettings.EffectivePromotionRequires()); !ok {
		return nil, nil
	}
	if _, _, perr := lockAndCheckRuntimePromotion(ctx, q, promotionOpAutoPromote, "", v.RuntimeVersionID, nil); perr != nil {
		if errs.From(perr).Code == errs.CodeConflict {
			return nil, nil
		}
		return nil, perr
	}
	rv, err := q.LockRuntimeVersionByID(ctx, v.RuntimeVersionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if rv.ID != v.RuntimeVersionID || rv.MetadataRevision != v.MetadataRevision || rv.Status != domain.RuntimeTesting {
		return nil, nil
	}
	var prevDefaultID string
	if curDef, err := q.GetDefaultRuntimeVersion(ctx); err == nil {
		prevDefaultID = curDef.ID
		if curDef.ID != rv.ID && rv.CreatedAt.Time.Before(curDef.CreatedAt.Time) {
			return nil, nil
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	rv, err = q.UpdateRuntimeVersionStatus(ctx, sqlc.UpdateRuntimeVersionStatusParams{
		ID: rv.ID, Status: domain.RuntimePublished, BlockedReason: rv.BlockedReason,
	})
	if err != nil {
		return nil, err
	}
	if err := q.ClearDefaultRuntimeVersion(ctx); err != nil {
		return nil, err
	}
	rv, err = q.SetDefaultRuntimeVersion(ctx, rv.ID)
	if err != nil {
		return nil, err
	}
	if err := s.audit.Record(ctx, q, audit.Entry{
		ActorType: audit.ActorSystem, ActorID: "runtime-verification", Action: "autoPromoteRuntime",
		ResourceType: "runtime_version", ResourceID: rv.ID,
		Params: map[string]any{
			"verification_id":     v.ID,
			"version":             rv.Version,
			"previous_status":     domain.RuntimeTesting,
			"previous_default_id": prevDefaultID,
			"promoted_to_default": true,
		},
	}); err != nil {
		return nil, err
	}
	return &rv, nil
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
