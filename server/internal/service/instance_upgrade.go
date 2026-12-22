package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func effectiveInstanceRuntimeVersionID(inst sqlc.AgentInstance) string {
	if inst.SandboxRuntimeVersionID.Valid && inst.SandboxRuntimeVersionID.String != "" {
		return inst.SandboxRuntimeVersionID.String
	}
	return inst.RuntimeVersionID
}

func (v InstanceView) PolicyRestartRequiredAt() *time.Time {
	return utcTimePtr(v.row.PolicyRestartRequiredAt)
}

func (v InstanceView) DesiredManagedPolicyDigest() string {
	return v.row.DesiredManagedPolicyDigest
}

func (v InstanceView) AppliedManagedPolicyDigest() string {
	return v.row.AppliedManagedPolicyDigest
}

func (v InstanceView) WithManagedPolicyState(desired, applied string, restartAt *time.Time) InstanceView {
	v.row.DesiredManagedPolicyDigest = desired
	v.row.AppliedManagedPolicyDigest = applied
	if restartAt != nil {
		v.row.PolicyRestartRequiredAt = ts(*restartAt)
	} else {
		v.row.PolicyRestartRequiredAt = pgtype.Timestamptz{}
	}
	return v
}

func parseT3RecordedMigrations(raw []byte) ([]domain.T3RecordedMigration, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	var out []domain.T3RecordedMigration
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, fmt.Errorf("parse t3_recorded_migrations: %w", err)
	}
	return out, nil
}

func parseRuntimeT3V2Migrations(raw []byte) ([]int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	var out []int
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, fmt.Errorf("parse t3_v2_migrations: %w", err)
	}
	return out, nil
}

type runtimeMigrationCompatResult struct {
	Compatible bool
	Unknown    []int
	Reason     string
}

func evaluateRuntimeMigrationCompatibility(
	recorded []domain.T3RecordedMigration,
	targetKnownIDs []int,
	unverifiedRuntimeID string,
	unverifiedKnownIDs []int,
	unverifiedNewerThanTarget bool,
	targetRuntimeID string,
) runtimeMigrationCompatResult {
	if len(recorded) > 0 {
		ok, unknown := domain.CheckT3MigrationHistoryCompatible(recorded, targetKnownIDs)
		if !ok {
			return runtimeMigrationCompatResult{
				Compatible: false,
				Unknown:    unknown,
				Reason:     "incompatible_t3_migrations",
			}
		}
	}
	if unverifiedRuntimeID != "" && unverifiedRuntimeID != targetRuntimeID {
		if len(unverifiedKnownIDs) > 0 {
			asRec := make([]domain.T3RecordedMigration, len(unverifiedKnownIDs))
			for i, id := range unverifiedKnownIDs {
				asRec[i] = domain.T3RecordedMigration{ID: id}
			}
			ok, unknown := domain.CheckT3MigrationHistoryCompatible(asRec, targetKnownIDs)
			if !ok {
				return runtimeMigrationCompatResult{
					Compatible: false,
					Unknown:    unknown,
					Reason:     "unverified_t3_migrations",
				}
			}
		} else if unverifiedNewerThanTarget {
			return runtimeMigrationCompatResult{
				Compatible: false,
				Reason:     "t3_migrations_unverified",
			}
		}
	}
	return runtimeMigrationCompatResult{Compatible: true}
}

func checkInstanceRuntimeMigrationCompatibility(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, targetRV sqlc.RuntimeVersion) (runtimeMigrationCompatResult, error) {
	if effectiveInstanceRuntimeVersionID(inst) == targetRV.ID {
		return runtimeMigrationCompatResult{Compatible: true}, nil
	}
	recorded, err := parseT3RecordedMigrations(inst.T3RecordedMigrations)
	if err != nil {
		return runtimeMigrationCompatResult{}, err
	}
	targetKnown, err := parseRuntimeT3V2Migrations(targetRV.T3V2Migrations)
	if err != nil {
		return runtimeMigrationCompatResult{}, err
	}
	var (
		unverifiedKnown []int
		unverifiedNewer bool
	)
	if inst.T3MigrationUnverifiedRuntimeID != "" && inst.T3MigrationUnverifiedRuntimeID != targetRV.ID {
		if unverifiedRV, uerr := q.GetRuntimeVersionByID(ctx, inst.T3MigrationUnverifiedRuntimeID); uerr == nil {
			unverifiedKnown, err = parseRuntimeT3V2Migrations(unverifiedRV.T3V2Migrations)
			if err != nil {
				return runtimeMigrationCompatResult{}, err
			}
			unverifiedNewer = targetRV.CreatedAt.Valid && unverifiedRV.CreatedAt.Valid && targetRV.CreatedAt.Time.Before(unverifiedRV.CreatedAt.Time)
		} else if !errors.Is(uerr, pgx.ErrNoRows) {
			return runtimeMigrationCompatResult{}, fmt.Errorf("load unverified runtime %s: %w", inst.T3MigrationUnverifiedRuntimeID, uerr)
		}
	}
	return evaluateRuntimeMigrationCompatibility(recorded, targetKnown, inst.T3MigrationUnverifiedRuntimeID, unverifiedKnown, unverifiedNewer, targetRV.ID), nil
}

type UpgradeResult struct {
	Instance     InstanceView
	Operation    *OperationView
	WaitingImage bool
}

func (s *InstanceService) SetImageBuilds(enabled bool, enqueue func(context.Context) error) {
	s.buildEnabled, s.enqueueBuild = enabled, enqueue
}

func (s *InstanceService) upgradeWaitForImage(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, t upgradeTarget, rv sqlc.RuntimeVersion) (bool, error) {
	policy, _, err := tenantImageSwitches(ctx, q, t.img.TenantID)
	if err != nil {
		return false, err
	}
	if policy.UpgradeWhenImageNotReady != domain.UpgradeImageNotReadyWait || !s.buildEnabled {
		return false, imageNotReady(ctx, q, t.img, rv.ID, t.platform)
	}
	b, err := queueSystemBuild(ctx, q, rec, t.img, rv, t.platform, domain.BuildTriggerRuntimePublished)
	return b != nil, err
}

func (s *InstanceService) Upgrade(ctx context.Context, instanceID string, in UpgradeInput, idempotencyKey string) (*UpgradeResult, error) {
	if err := validIdempotencyKey(idempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var (
		out    *UpgradeResult
		queued bool
	)
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionUpgrade)
		if err != nil {
			return err
		}
		var rv sqlc.RuntimeVersion
		if in.RuntimeVersionID == "" {
			rv, err = q.GetDefaultRuntimeVersion(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNoDefaultRuntime
			}
		} else {
			rv, err = q.GetRuntimeVersion(ctx, in.RuntimeVersionID)
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("runtime version")
			}
		}
		if err != nil {
			return err
		}
		if rv.Status != domain.RuntimePublished {
			return invalidArgument("runtime_version_id", fmt.Errorf("runtime version %s is %s, not published", rv.Version, rv.Status))
		}
		if !in.SetImage && rv.ID == inst.RuntimeVersionID {
			return errs.New(errs.CodeInvalidState, "the instance already runs this runtime version").
				WithDetails(map[string]any{"runtime_version_id": rv.ID})
		}
		compat, err := checkInstanceRuntimeMigrationCompatibility(ctx, q, inst, rv)
		if err != nil {
			return err
		}
		if !compat.Compatible {
			unknown := compat.Unknown
			if unknown == nil {
				unknown = []int{}
			}
			return errs.New(errs.CodeRuntimeUpgradeRequired, "target runtime version is missing T3 SQLite migrations already applied to this instance").
				WithDetails(map[string]any{
					"runtime_version_id": rv.ID,
					"reason":             compat.Reason,
					"unknown_migrations": unknown,
				})
		}
		t, err := upgradeImage(ctx, q, p, inst, in, rv)
		if err != nil {
			return err
		}
		target, same := t.imageID, t.same
		if in.SetImage && target != "" && inst.TargetID.Valid {
			typ, err := q.GetRegistryTargetType(ctx, sqlc.GetRegistryTargetTypeParams{
				ID: inst.TargetID.String, TenantID: inst.TenantID, PoolTenantID: ids.PoolTenant,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				ok, err := s.targetRunsCustomImages(ctx, q, inst.TenantID, inst.TargetID.String, typ)
				if err != nil {
					return err
				}
				if !ok {
					return errCustomImageUnsupported("custom_image_id")
				}
			}
		}
		waiting := false
		if !t.ready {
			if queued, err = s.upgradeWaitForImage(ctx, q, s.audit, t, rv); err != nil {
				return err
			}
			waiting = true
		}
		if same {
			return errs.New(errs.CodeInvalidState, "the instance already runs this runtime version and image").
				WithDetails(map[string]any{"runtime_version_id": rv.ID, "custom_image_id": target})
		}
		pendingRuntime := pgtype.Text{}
		if rv.ID != inst.RuntimeVersionID {
			pendingRuntime = text(rv.ID)
		}
		if inst, err = q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{
			RuntimeVersionID: pendingRuntime, TenantID: inst.TenantID, ID: inst.ID,
		}); err != nil {
			return err
		}
		params := map[string]any{"from": inst.RuntimeVersionID, "to": rv.ID, "version": rv.Version}
		if effFrom := effectiveInstanceRuntimeVersionID(inst); effFrom != "" && effFrom != inst.RuntimeVersionID {
			params["effective_from"] = effFrom
		}
		if waiting {
			params["waiting_image"] = true
		}
		if in.SetImage {
			if inst, err = q.SetPendingImage(ctx, sqlc.SetPendingImageParams{
				TenantID: inst.TenantID, ID: inst.ID, PendingImage: domain.MarshalPendingImage(target),
			}); err != nil {
				return err
			}
			params["from_custom_image_id"], params["custom_image_id"] = inst.CustomImageID.String, target
		}
		out = &UpgradeResult{Instance: newInstanceView(inst), WaitingImage: waiting}
		if inst.State == string(domain.StateRunning) && !waiting {
			actor := lifecycle.Actor{UserID: p.UserID}
			op, cur, rebuilt, err := s.restartAsRebuild(ctx, q, tx, inst, actor, idempotencyKey)
			if err != nil {
				return err
			}
			if !rebuilt {
				if op, cur, err = lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestart, domain.StateRestarting,
					actor, idempotencyKey); err != nil {
					return err
				}
			}
			opView := newOperationView(op)
			out.Instance, out.Operation = newInstanceView(cur), &opView
			params["operation_id"] = op.ID
			if rebuilt {
				params["rebuild"] = true
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "upgradeInstance", ResourceType: "instance", ResourceID: inst.ID, Params: params,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("upgrade instance %s: %w", instanceID, instanceErr(err))
	}
	if queued && s.enqueueBuild != nil {
		_ = s.enqueueBuild(ctx)
	}
	return out, nil
}
