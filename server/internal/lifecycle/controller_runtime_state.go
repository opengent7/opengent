package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const drainCallTimeout = runtimeagent.DrainTimeout + 15*time.Second

type autoRestartVerifyOutcome uint8

const (
	autoRestartVerifyNone autoRestartVerifyOutcome = iota
	autoRestartVerifyReady
	autoRestartVerifyReadyIdle
	autoRestartVerifyDeferred
	autoRestartVerifyRetry
)

func (c *Controller) drainBeforeStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if op.ActorType == "system" {
		switch op.Type {
		case OpRestart:
			outcome, n, err := c.verifyAutoCapabilityRestartBeforeStop(ctx, op, inst, phaseDrainBeforeStop)
			if err != nil || outcome == autoRestartVerifyDeferred || outcome == autoRestartVerifyRetry {
				return n, err
			}
			if outcome == autoRestartVerifyReady || outcome == autoRestartVerifyReadyIdle {
				return c.setPhaseFor(ctx, op, inst, phaseStop, 0)
			}
		case OpHibernate:
			outcome, n, err := c.verifyIdleHibernateBeforeStop(ctx, op, inst, phaseDrainBeforeStop)
			if err != nil || outcome == autoRestartVerifyDeferred || outcome == autoRestartVerifyRetry {
				return n, err
			}
			if outcome == autoRestartVerifyReady || outcome == autoRestartVerifyReadyIdle {
				return c.setPhaseFor(ctx, op, inst, phaseStop, 0)
			}
		}
	}
	c.drainRuntime(ctx, op, inst)
	if op.Type == OpHibernate {
		c.recordNextScheduledRunBeforeHibernate(ctx, op, inst)
	}
	return c.setPhaseFor(ctx, op, inst, phaseStop, 0)
}

func (c *Controller) verifyAutoCapabilityRestartBeforeStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, retryPhase string) (autoRestartVerifyOutcome, next, error) {
	holderRow, hasHolder, err := c.loadDrainHolderForOp(ctx, op)
	if err != nil {
		return autoRestartVerifyDeferred, next{}, fmt.Errorf("load capability drain holder for %s: %w", op.ID, err)
	}
	if !hasHolder {
		return autoRestartVerifyNone, next{}, nil
	}
	if isIdleDrainHolder(holderRow.Holder) {
		return c.verifyIdleRestartBeforeStop(ctx, op, inst, holderRow, retryPhase)
	}
	var (
		act    runtimeagent.Activity
		actErr error
	)
	return c.verifyTrackedStop(ctx, op, inst, holderRow, retryPhase, trackedStopVerifySpec{
		label:                 "auto capability restart",
		readyOutcome:          autoRestartVerifyReady,
		requireFenceFirstStop: true,
		unfencedDeferMsg:      "deferred automatic capability restart because the target no longer supports generation-fenced stop",
		unreachableMsg:        "could not confirm whether the instance stopped before retrying automatic capability restart",
		checkIdle: func(ctx context.Context, _ sqlc.Operation, inst sqlc.AgentInstance, _ sqlc.CapabilityDrainHolder, _ bool) bool {
			act, actErr = c.Activity(ctx, inst)
			return !ActivityInUse(act, actErr)
		},
		logDefer: func(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, derr error, res runtimeagent.DrainResult) {
			if derr != nil || !res.RuntimeRunning || !res.Settled {
				c.o.Logger.WarnContext(ctx, "defer capability auto-restart before stop: runtime drain check failed",
					"instance_id", inst.ID, "operation_id", op.ID, "error", derr,
					"runtime_running", res.RuntimeRunning, "settled", res.Settled,
					"running_effects", res.RunningEffects, "effects_due", res.EffectsDue)
				return
			}
			c.o.Logger.InfoContext(ctx, "defer capability auto-restart before stop: runtime became active before stop",
				"instance_id", inst.ID, "operation_id", op.ID,
				"activity_error", actErr, "active_runs", act.ActiveRuns, "pending_approval", act.PendingApprovalSince != nil)
		},
		deferFn: func(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, holderRow sqlc.CapabilityDrainHolder, staleRunOp bool, errMsg string) (autoRestartVerifyOutcome, next, error) {
			if errMsg == "" {
				errMsg = "deferred automatic capability restart because the runtime became active or could not be confirmed drained before stop"
			}
			return c.deferAutoCapabilityRestart(ctx, op, inst, holderRow, staleRunOp, op.Phase, errMsg)
		},
	})
}

func (c *Controller) deferAutoCapabilityRestart(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, holderRow sqlc.CapabilityDrainHolder, staleRunOp bool, expectedPhase string, errMsg string) (autoRestartVerifyOutcome, next, error) {
	return c.deferTrackedOp(ctx, op, inst, holderRow, trackedOpDeferSpec{
		expectedPhase:  expectedPhase,
		staleRunOp:     staleRunOp,
		errorCode:      ReasonCapabilityRestartDeferred,
		errorMessage:   errMsg,
		wrapLabel:      "defer auto capability restart",
		onlyRestarting: true,
		afterFinish: func(ctx context.Context, q *sqlc.Queries, cur sqlc.AgentInstance) error {
			if err := q.ClearInstanceCapabilityPlatformRestarted(ctx, sqlc.ClearInstanceCapabilityPlatformRestartedParams{
				TenantID: cur.TenantID, ID: cur.ID,
			}); err != nil {
				return err
			}
			if _, err := q.MarkInstanceCapabilityRestartRequired(ctx, sqlc.MarkInstanceCapabilityRestartRequiredParams{
				TenantID: cur.TenantID, ID: cur.ID,
			}); err != nil {
				return err
			}
			if err := EmitInstanceWarning(ctx, q, cur, map[string]any{
				"code":    WarningCapabilityRestartRequired,
				"message": CapabilityRestartRequiredMessage,
			}); err != nil {
				return err
			}
			return c.notifyInstanceOwner(ctx, q, cur, "capability_restart_required", "instance.capability_restart_required",
				map[string]any{"Instance": cur.Name}, map[string]any{"instance_id": cur.ID})
		},
	})
}

func (c *Controller) drainRuntime(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) {
	if runtimeKnownInactive(inst.ActualState) {
		c.o.Logger.InfoContext(ctx, "skip drain: the runtime is not running", "instance_id", inst.ID, "operation_id", op.ID,
			"actual_state", inst.ActualState)
		return
	}
	dctx, cancel := context.WithTimeout(ctx, drainCallTimeout)
	res, err := c.agent(inst).Drain(dctx)
	cancel()
	switch {
	case err != nil:
		c.o.Logger.WarnContext(ctx, "drain runtime before stop", "instance_id", inst.ID, "operation_id", op.ID, "error", err)
	case !res.Settled:
		c.o.Logger.WarnContext(ctx, "runtime did not settle before stop", "instance_id", inst.ID, "operation_id", op.ID,
			"running_effects", res.RunningEffects, "effects_due", res.EffectsDue)
	default:
		c.o.Logger.InfoContext(ctx, "runtime drained", "instance_id", inst.ID, "operation_id", op.ID,
			"runtime_running", res.RuntimeRunning)
	}
}

var errSessionRevokePending = errors.New("instance session revocation still pending")

type revokeFenceOutcome uint8

const (
	revokeFenceContinue revokeFenceOutcome = iota
	revokeFencePhaseChanged
	revokeFenceTerminal
)

func (c *Controller) fenceRunningInstanceForRevoke(ctx context.Context, op sqlc.Operation, inst *sqlc.AgentInstance) (revokeFenceOutcome, error) {
	if inst.SessionRevokeVersion <= 0 || inst.State != string(domain.StateRunning) {
		return revokeFenceContinue, nil
	}
	outcome := revokeFenceContinue
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if err != nil {
			return err
		}
		curOp, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
		if err != nil {
			return err
		}
		if curOp.Status == OpStatusSucceeded || curOp.Status == OpStatusFailed {
			outcome = revokeFenceTerminal
			return nil
		}
		if curOp.Phase != op.Phase {
			outcome = revokeFencePhaseChanged
			return nil
		}
		if cur.SessionRevokeVersion <= 0 || cur.State != string(domain.StateRunning) {
			*inst = cur
			return nil
		}
		updated, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: cur.TenantID, ID: cur.ID, State: string(domain.StateRestarting),
		})
		if err != nil {
			return err
		}
		*inst = updated
		return nil
	})
	return outcome, err
}

func (c *Controller) revokePendingSessionsBeforeReady(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	outcome, err := c.fenceRunningInstanceForRevoke(ctx, op, &inst)
	if err != nil {
		return next{}, fmt.Errorf("fence running instance %s before session revocation: %w", inst.ID, err)
	}
	switch outcome {
	case revokeFenceTerminal:
		return finished, nil
	case revokeFencePhaseChanged:
		return proceed, nil
	}
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	revoked, err := c.agent(inst).RevokeSessions(rctx)
	cancel()
	if err == nil {
		cleared := false
		if err := c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
			n, err := q.ClearInstanceSessionRevokePending(ctx, sqlc.ClearInstanceSessionRevokePendingParams{
				TenantID: inst.TenantID, ID: inst.ID, SessionRevokeVersion: inst.SessionRevokeVersion,
			})
			if err != nil {
				return err
			}
			cleared = n > 0
			return nil
		}); err != nil {
			return next{}, fmt.Errorf("complete session revocation for %s: %w", inst.ID, err)
		}
		if cleared && c.o.Logger != nil {
			c.o.Logger.InfoContext(ctx, "runtime sessions revoked before ready", "instance_id", inst.ID, "count", revoked)
		}
		return proceed, nil
	}
	if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
		return c.fail(ctx, op, inst, ReasonSessionRevokeFailed, "the runtime sessions could not be revoked before startup")
	}
	if c.o.Logger != nil {
		c.o.Logger.DebugContext(ctx, "runtime agent session revocation before ready failed; retrying", "instance_id", inst.ID, "error", err)
	}
	return waitFor(c.startupPollInterval(op)), nil
}

func (c *Controller) revokePendingSessions(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, nextPhase string) (next, error) {
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	revoked, err := c.agent(inst).RevokeSessions(rctx)
	cancel()
	if err == nil {
		cleared := false
		if err := c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
			n, err := q.ClearInstanceSessionRevokePending(ctx, sqlc.ClearInstanceSessionRevokePendingParams{
				TenantID: inst.TenantID, ID: inst.ID, SessionRevokeVersion: inst.SessionRevokeVersion,
			})
			if err != nil {
				return err
			}
			if n == 0 {
				return nil
			}
			cleared = true
			_, err = q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
				TenantID: op.TenantID, ID: op.ID, Phase: nextPhase,
			})
			return err
		}); err != nil {
			return next{}, fmt.Errorf("complete session revocation for %s: %w", inst.ID, err)
		}
		if !cleared {
			return proceed, nil
		}
		c.observePhaseCompleted(ctx, op, inst, nextPhase)
		c.o.Logger.InfoContext(ctx, "runtime sessions revoked", "instance_id", inst.ID, "count", revoked)
		return proceed, nil
	}

	if errors.Is(err, tunnel.ErrNodeOffline) || runtimeKnownInactive(inst.ActualState) {
		c.o.Logger.InfoContext(ctx, "skip pre-stop session revocation retry: runtime tunnel offline; pending marker retained for next startup",
			"instance_id", inst.ID, "actual_state", inst.ActualState, "error", err)
		return c.setPhaseFor(ctx, op, inst, phaseStopWithPendingRevoke, 0)
	}
	attempt := op.PhaseAttempts + 1
	c.o.Logger.WarnContext(ctx, "revoke runtime sessions before stop", "instance_id", inst.ID, "attempt", attempt, "error", err)
	if int(attempt) >= c.o.MaxAttempts {
		c.o.Logger.ErrorContext(ctx, "runtime sessions remain pending revocation after stop", "instance_id", inst.ID)
		return c.setPhaseFor(ctx, op, inst, phaseStopWithPendingRevoke, 0)
	}
	if _, setErr := c.setPhaseFor(ctx, op, inst, phaseRevokeBeforeStop, attempt); setErr != nil {
		return next{}, setErr
	}
	return waitFor(min(time.Duration(1<<min(attempt, 6))*time.Second, time.Minute)), nil
}

func effectiveRuntimeVersionID(inst sqlc.AgentInstance) string {
	if inst.SandboxRuntimeVersionID.Valid && inst.SandboxRuntimeVersionID.String != "" {
		return inst.SandboxRuntimeVersionID.String
	}
	return inst.RuntimeVersionID
}

func (c *Controller) configure(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	outcome, err := c.fenceRunningInstanceForRevoke(ctx, op, &inst)
	if err != nil {
		return next{}, fmt.Errorf("fence running instance %s before configure: %w", inst.ID, err)
	}
	switch outcome {
	case revokeFenceTerminal:
		return finished, nil
	case revokeFencePhaseChanged:
		return proceed, nil
	}
	opts, st, ready, err := c.configOptionsWithStatus(ctx, inst)
	if err != nil || !ready {
		c.clearConfig(op.ID)
		if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
			msg := "the runtime agent did not answer in time"
			if err == nil {
				msg = "model credential substitution did not become ready in time"
			}
			return c.fail(ctx, op, inst, ReasonRuntimeNotReady, msg)
		}
		c.o.Logger.DebugContext(ctx, "runtime agent not ready for configuration", "instance_id", inst.ID, "error", err)
		return waitFor(c.startupPollInterval(op)), nil
	}
	enableProjection, err := projectionProtocol(inst, st)
	if errors.Is(err, errManagedProjectionUpgrade) {
		return c.fail(ctx, op, inst, ReasonRuntimeNotReady, err.Error())
	}
	if err != nil {
		return c.retryPolicyConfiguration(ctx, op, inst)
	}
	inPlaceRepair := IsSystemInPlaceIdentityRepair(op)
	legacyRepair := inPlaceRepair && !enableProjection
	if inPlaceRepair && inst.SessionRevokeVersion == 0 && (legacyRepair || canAdoptPolicy(inst, st)) {
		curRunID := runtimeRunOpID(inst)
		if curRunID != "" &&
			st.DrainRunID == curRunID &&
			!strings.HasPrefix(st.DrainRunID, oginit.BootRunPrefix) &&
			st.ConfigApplied &&
			st.Ready &&
			inst.T3MigrationConfigSeq > 0 &&
			inst.T3MigrationBootEpoch != "" &&
			st.ObservedConfigSeq == inst.T3MigrationConfigSeq &&
			st.OgInitBootEpoch == inst.T3MigrationBootEpoch {
			n, serr := c.setPhaseFor(ctx, op, inst, phaseAwaitReady, 0)
			if serr == nil {
				c.clearConfig(op.ID)
				c.clearCommittedOpAudits(op.ID)
			}
			return n, serr
		}
	}
	if !inst.NodeID.Valid && inst.TunnelCertSerial != "" {
		if ts, ok := c.egress.(TunnelInstanceEgressSyncer); ok {
			ectx, ecancel := context.WithTimeout(ctx, 10*time.Second)
			serr := ts.SyncTunnelInstanceEgressNow(ectx, inst.TenantID, inst.ProjectID, inst.ID, timeNow())
			ecancel()
			if serr != nil {
				if timeNow().Sub(op.PhaseStartedAt.Time) <= c.o.ReadyTimeout {
					c.o.Logger.WarnContext(ctx, "pre-configure tunnel egress sync failed; retrying configure before PUT /v1/config",
						"instance_id", inst.ID, "error", serr)
					return waitFor(c.startupPollInterval(op)), nil
				}
				return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "could not synchronize instance egress policy in time")
			}
		}
	}
	var allocatedSeq int64
	canAdopt := canAdoptPolicy(inst, st)
	readPolicyState := enableProjection || st.OgInitBootEpoch != "" || inst.T3MigrationConfigSeq > 0 || inPlaceRepair
	if readPolicyState {
		if err := c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
			if enableProjection {
				if err := checkRunnablePolicy(ctx, q, inst.TenantID); err != nil {
					return err
				}
			}
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			if legacyRepair && errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if !samePolicyFence(cur, inst) || cur.T3MigrationConfigSeq != inst.T3MigrationConfigSeq {
				return errManagedPolicyReceiptUnavailable
			}
			if enableProjection {
				if err := lockConfigurationOperation(ctx, q, cur, op, phaseConfigure); err != nil {
					return err
				}
			}
			canAdopt = canAdoptPolicy(cur, st)
			updated, err := q.AllocateInstanceT3MigrationConfigSeq(ctx, sqlc.AllocateInstanceT3MigrationConfigSeqParams{
				TenantID: cur.TenantID, ID: cur.ID, UnverifiedRuntimeID: effectiveRuntimeVersionID(cur), EnableProjection: enableProjection,
			})
			if err != nil {
				return err
			}
			allocatedSeq = updated.T3MigrationConfigSeq
			inst = updated
			return nil
		}); err != nil {
			if errors.Is(err, errManagedPolicyNotRunnable) {
				return c.fail(ctx, op, inst, ReasonRuntimeNotReady, errManagedPolicyNotRunnable.Error())
			}
			if errors.Is(err, errManagedPolicyReceiptUnavailable) {
				return c.retryPolicyConfiguration(ctx, op, inst)
			}
			return next{}, fmt.Errorf("allocate config seq for %s: %w", inst.ID, err)
		}
	}
	if inst.PolicyGeneration > 0 {
		c.clearConfig(op.ID)
	}
	cfg, err := c.configFor(ctx, op.ID, inst, opts)
	if err != nil {
		if errors.Is(err, runtimeagent.ErrStaleCapabilities) {
			return c.retryPolicyConfiguration(ctx, op, inst)
		}
		return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "could not build the instance configuration")
	}
	cfg.ConfigSeq = allocatedSeq
	cfg.PolicyGeneration = inst.PolicyGeneration
	cfg.InPlaceIdentityRepair = inPlaceRepair
	sameRunAdopt := opts.DrainRunID != "" && opts.DrainRunID == op.ID
	cfg.AllowWarm = legacyRepair || (canAdopt &&
		(inPlaceRepair || sameRunAdopt || (op.Type == OpWake && c.wakeKindFor(ctx, inst) == string(domain.SandboxWakeWarm))))
	if inst.PolicyGeneration > 0 && cfg.Capabilities != nil && cfg.Capabilities.Revision != inst.CapabilitySyncRevision {
		cfg.AllowWarm = false
	}
	if inst.SessionRevokeVersion > 0 {
		cfg.AllowWarm = false
		cfg.InPlaceIdentityRepair = false
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeConfigureTimeout)
	defer cancel()
	putStart := timeNow()
	res, err := c.agent(inst).PutConfigWithResult(cctx, cfg)
	uncommittedRemoved, uncommittedScrubbed := c.filterUncommittedOpAudits(op.ID, res.Removed, res.ScrubbedSubscriptions)
	var removedAuditErr, scrubAuditErr error
	if len(uncommittedRemoved) > 0 {
		removedAuditErr = c.auditRemovedCapabilities(ctx, inst, uncommittedRemoved)
		if removedAuditErr == nil {
			c.markCommittedOpAudits(op.ID, uncommittedRemoved, nil)
		}
	}
	if len(uncommittedScrubbed) > 0 || c.hasPendingScrubAudit(inst) {
		scrubAuditErr = c.auditScrubbedSubscriptions(ctx, inst, uncommittedScrubbed)
		if scrubAuditErr == nil && len(uncommittedScrubbed) > 0 {
			c.markCommittedOpAudits(op.ID, nil, uncommittedScrubbed)
		}
	}
	if auditErr := errors.Join(removedAuditErr, scrubAuditErr); auditErr != nil {
		return next{}, errors.Join(err, auditErr)
	}
	if err != nil {
		if errors.Is(err, runtimeagent.ErrStaleConfiguration) {
			c.clearConfig(op.ID)
			return waitFor(c.o.PollInterval), nil
		}
		if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
			return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "the runtime agent did not accept the configuration in time")
		}
		c.o.Logger.DebugContext(ctx, "runtime agent not reachable yet", "instance_id", inst.ID, "error", err)
		return waitFor(c.startupPollInterval(op)), nil
	}
	effectiveRunOpID := res.EffectiveRunOpID
	invalidRunOpID := strings.HasPrefix(effectiveRunOpID, oginit.BootRunPrefix) || (inPlaceRepair && effectiveRunOpID == "")
	if invalidRunOpID {
		if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
			return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "the runtime agent returned an invalid effective run operation id")
		}
		c.o.Logger.WarnContext(ctx, "invalid effective run_op_id from putConfig; retrying",
			"instance_id", inst.ID, "operation_id", op.ID, "effective_run_op_id", effectiveRunOpID, "in_place_repair", inPlaceRepair)
		return waitFor(c.startupPollInterval(op)), nil
	}
	if effectiveRunOpID == "" {
		effectiveRunOpID = op.ID
	}
	expectedCapabilityRevision := int64(0)
	if cfg.Capabilities != nil {
		expectedCapabilityRevision = cfg.Capabilities.Revision
	}
	if !validConfigurationResult(inst, st, cfg, res, expectedCapabilityRevision) {
		return c.retryPolicyConfiguration(ctx, op, inst)
	}
	c.o.Metrics.ObserveConfigureStep("put_config", timeNow().Sub(putStart))
	if res.Timings != nil {
		t := res.Timings
		logAttrs := make([]any, 0, 18)
		logAttrs = append(logAttrs, "operation_id", op.ID, "instance_id", inst.ID)
		for _, step := range []struct {
			name   string
			logKey string
			ms     *int64
		}{
			{"acp_install", "acp_install_ms", t.ACPInstallMS},
			{"cli_override", "cli_override_ms", t.CLIOverrideMS},
			{"scrub", "scrub_ms", t.ScrubMS},
			{"files_secrets", "files_secrets_ms", t.FilesSecretsMS},
			{"cap_sync", "cap_sync_ms", t.CapSyncMS},
			{"start_runtime", "start_runtime_ms", t.StartRuntimeMS},
			{"total", "total_ms", t.TotalMS},
		} {
			if step.ms != nil && *step.ms >= 0 {
				c.o.Metrics.ObserveConfigureStep(step.name, time.Duration(*step.ms)*time.Millisecond)
				logAttrs = append(logAttrs, step.logKey, *step.ms)
			}
		}
		if c.o.Logger != nil {
			c.o.Logger.InfoContext(ctx, "runtime configure timings", logAttrs...)
		}
	}
	c.reportACPAgents(ctx, inst, res.ACPAgents)
	c.reportAgentPackages(ctx, inst, cfg.AgentPackageSkips, res.AgentPackages)
	deliveredDirect := directSecretMCPEnvKeys(cfg.Capabilities)
	skippedGateway := []string{}
	capsRev := expectedCapabilityRevision
	if cfg.Capabilities != nil {
		skippedGateway = sortedUniqueStrings(cfg.Capabilities.SkippedGatewayMCPs)
	}
	opGone := false
	if err := c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
		opGone = false
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			if _, serr := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
				TenantID: op.TenantID, ID: op.ID, Phase: phaseAwaitReady,
			}); errors.Is(serr, pgx.ErrNoRows) {
				opGone = true
				return nil
			} else if serr != nil {
				return serr
			}
			return nil
		}
		if err != nil {
			return err
		}
		previousRevision := cur.CapabilitySyncRevision
		if !samePolicyFence(cur, inst) || cur.T3MigrationConfigSeq != allocatedSeq ||
			(cur.PolicyGeneration > 0 && !sameCapabilityRunRound(cur, inst)) {
			return errManagedPolicyReceiptUnavailable
		}
		if !matchesDesiredRevision(cur, capsRev) {
			return errManagedPolicyReceiptUnavailable
		}
		if cur.PolicyGeneration > 0 {
			if err := lockConfigurationOperation(ctx, q, cur, op, phaseConfigure); err != nil {
				return err
			}
		}
		if allocatedSeq > 0 && res.ObservedConfigSeq == allocatedSeq && res.OgInitBootEpoch != "" {
			rows, err := q.BindInstanceT3MigrationConfigHandshake(ctx, sqlc.BindInstanceT3MigrationConfigHandshakeParams{
				TenantID:          cur.TenantID,
				ID:                cur.ID,
				BootEpoch:         res.OgInitBootEpoch,
				CurrentBootID:     res.CurrentProcessBootID,
				ObservedRunOpID:   effectiveRunOpID,
				ExpectedConfigSeq: allocatedSeq,
			})
			if err != nil {
				return err
			}
			if rows != 1 {
				return errManagedPolicyReceiptUnavailable
			}
			cur.T3MigrationBootEpoch = res.OgInitBootEpoch
			cur.T3MigrationObservedRunOpID = effectiveRunOpID
		}
		var coldLegacyGrants []string
		if cur.PolicyGeneration == 0 && !res.Warm && cfg.Capabilities != nil {
			coldLegacyGrants = cfg.Capabilities.MCPGrants()
			if !cfg.ManagedPolicy {
				coldLegacyGrants = append(coldLegacyGrants, "native_sync")
			}
		}
		if err := q.SetInstanceDeliveredDirectMCPEnvKeys(ctx, sqlc.SetInstanceDeliveredDirectMCPEnvKeysParams{
			TenantID:                     cur.TenantID,
			ID:                           cur.ID,
			RunOpID:                      pgtype.Text{String: effectiveRunOpID, Valid: effectiveRunOpID != ""},
			DeliveredDirectMcpEnvKeys:    deliveredDirect,
			ColdLegacyMcpGrants:          coldLegacyGrants,
			McpGatewayUnsupportedServers: skippedGateway,
			Revision:                     capsRev,
		}); err != nil {
			return err
		}
		if res.PolicyReceipt != nil {
			if capsRev < cur.CapabilitySyncRevision {
				return errManagedPolicyReceiptUnavailable
			}
			cur.RuntimeRunOpID = text(effectiveRunOpID)
			cur.CapabilitySyncRevision = capsRev
			if err := c.confirmPolicyReceiptTx(ctx, q, &cur, res.PolicyReceipt, !res.Warm); err != nil {
				return err
			}
		}
		if _, err := confirmAppliedPolicyStateTx(ctx, q, cur, effectiveRunOpID, res.AppliedPolicyRunOpID, res.ManagedPolicyDigest); err != nil {
			return err
		}
		if capsRev > previousRevision && len(skippedGateway) > 0 && !slices.Equal(skippedGateway, cur.McpGatewayUnsupportedServers) {
			if err := c.emitMCPGatewayUnsupportedTx(ctx, q, cur, skippedGateway); err != nil {
				return err
			}
		}
		if _, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
			TenantID: op.TenantID, ID: op.ID, Phase: phaseAwaitReady,
		}); errors.Is(err, pgx.ErrNoRows) {
			if cur.PolicyGeneration > 0 {
				return errManagedPolicyReceiptUnavailable
			}
			opGone = true
			return nil
		} else if err != nil {
			return err
		}
		return nil
	}); err != nil {
		if errors.Is(err, errManagedPolicyReceiptUnavailable) {
			return c.retryPolicyConfiguration(ctx, op, inst)
		}
		return next{}, fmt.Errorf("commit runtime configure state for %s: %w", inst.ID, err)
	}
	c.clearConfig(op.ID)
	c.clearCommittedOpAudits(op.ID)
	if opGone {
		return finished, nil
	}
	c.observePhaseCompleted(ctx, op, inst, phaseAwaitReady)
	return proceed, nil
}

func (c *Controller) configOptionsWithStatus(ctx context.Context, inst sqlc.AgentInstance) (ConfigOptions, runtimeagent.StatusResponse, bool, error) {
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	st, err := c.agent(inst).Status(sctx)
	if err != nil {
		return ConfigOptions{}, runtimeagent.StatusResponse{}, false, err
	}
	isolation := c.capabilitiesFor(ctx, inst).UserIsolation
	opts := ConfigOptions{
		ImageManifest:        st.Manifest,
		BootEpoch:            st.OgInitBootEpoch,
		UserIsolation:        isolation,
		RuntimeIdentityReady: st.RuntimeIdentityReady,
		SecretInjectionReady: st.SecretInjectionReady,
		T3EphemeralReady:     st.T3EphemeralReady,
		ConfigApplied:        st.ConfigApplied,
		ManagedPolicy:        st.ManagedPolicy,
		Undrain:              st.Undrain,
		DrainRunID:           st.DrainRunID,
	}
	switch st.CredentialProxy {
	case runtimeagent.CredentialProxyReady:
		opts.Substitute = true
		opts.ModelGateway = st.ModelGateway
		opts.MCPGateway = st.MCPGateway
		opts.ProviderHotReload = st.ProviderHotReload
		return opts, st, true, nil
	case runtimeagent.CredentialProxyPending:
		return ConfigOptions{}, st, false, nil
	}
	return opts, st, true, nil
}

const (
	t3ExitCodeIncompatibleDatabase = 76
	startupMaxBootRestarts         = 3
)

func detectStartupCrash(opID, drainRunID string, runRestarts int, lastExitCode *int) (bool, string) {
	if opID == "" || drainRunID == "" || drainRunID != opID {
		return false, ""
	}
	if lastExitCode != nil {
		switch *lastExitCode {
		case t3ExitCodeIncompatibleDatabase:
			return true, "the runtime exited with an unrecoverable database error"
		case 126, 127:
			return true, "the runtime executable failed to start"
		}
	}
	if runRestarts >= startupMaxBootRestarts {
		return true, "the runtime crashed repeatedly during startup"
	}
	return false, ""
}

func (c *Controller) awaitReady(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	outcome, err := c.fenceRunningInstanceForRevoke(ctx, op, &inst)
	if err != nil {
		return next{}, fmt.Errorf("fence running instance %s before await ready: %w", inst.ID, err)
	}
	switch outcome {
	case revokeFenceTerminal:
		return finished, nil
	case revokeFencePhaseChanged:
		return proceed, nil
	}
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	st, err := c.agent(inst).Status(sctx)
	if err == nil {
		inPlaceRepair := IsSystemInPlaceIdentityRepair(op)
		expectedRunID := op.ID
		staleRun := st.DrainRunID != "" && st.DrainRunID != op.ID
		if inPlaceRepair {
			expectedRunID = runtimeRunOpID(inst)
			staleRun = expectedRunID == "" || st.DrainRunID != expectedRunID
		}
		if staleRun {
			if c.o.Logger != nil {
				c.o.Logger.DebugContext(ctx, "ignoring stale-generation runtime readiness",
					"operation_id", op.ID, "instance_id", inst.ID, "drain_run_id", st.DrainRunID, "expected_run_id", expectedRunID)
			}
		} else if st.Ready && inst.PolicyGeneration > 0 && (!confirmedPolicyStatus(inst, st) ||
			(c.readyPolicy != nil && (st.ManagedPolicyDigest == "" || st.ManagedPolicyDigest != inst.AppliedManagedPolicyDigest))) {
			if !policyReceiptMatchesInstance(inst, inst.PolicyGeneration) {
				return c.setPhaseFor(ctx, op, inst, phaseConfigure, 0)
			}
			if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
				return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "the runtime did not confirm its loaded policy after startup")
			}
			return waitFor(c.startupPollInterval(op)), nil
		} else if st.Ready {
			if inst.SessionRevokeVersion > 0 {
				return c.revokePendingSessionsBeforeReady(ctx, op, inst)
			}
			if merr := c.recordT3MigrationObservation(ctx, inst, expectedRunID, st); merr != nil {
				return next{}, fmt.Errorf("record T3 migration observation for %s: %w", inst.ID, merr)
			}
			return c.running(ctx, op, inst, st)
		} else {
			if st.OgInitBootEpoch != "" && st.ObservedConfigSeq > 0 {
				if merr := c.recordT3MigrationObservation(ctx, inst, expectedRunID, st); merr != nil && c.o.Logger != nil {
					c.o.Logger.DebugContext(ctx, "record pending T3 migration observation failed",
						"operation_id", op.ID, "instance_id", inst.ID, "error", merr)
				}
			}
			if fatal, msg := detectStartupCrash(expectedRunID, st.DrainRunID, st.RunRestarts, st.LastExitCode); fatal {
				if c.o.Logger != nil {
					c.o.Logger.WarnContext(ctx, "failing startup operation early after runtime crash",
						"operation_id", op.ID, "instance_id", inst.ID,
						"run_restarts", st.RunRestarts, "last_exit_code", st.LastExitCode)
				}
				return c.fail(ctx, op, inst, ReasonRuntimeNotReady, msg)
			}
		}
	}
	if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
		return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "the runtime did not become ready in time")
	}
	return waitFor(c.startupPollInterval(op)), nil
}

func (c *Controller) recordT3MigrationObservation(ctx context.Context, inst sqlc.AgentInstance, activeRunOpID string, st runtimeagent.StatusResponse) error {
	if c.o.Store == nil || st.OgInitBootEpoch == "" || st.ObservedConfigSeq <= 0 {
		return nil
	}
	// external: PostgreSQL FOR UPDATE monotonicity invariant: BindInstanceT3MigrationConfigHandshake
	// only binds on a freshly incremented t3_migration_config_seq; within a bound (seq, boot_epoch)
	// handshake, t3_migration_max_seen_boot_id is non-decreasing via
	// AdvanceInstanceT3MigrationMaxSeenBootID and GREATEST in CommitInstanceT3RecordedMigrations.
	// Skipping when sameHandshake && CurrentProcessBootID <= MaxSeenBootID && !mayCommit is
	// therefore a provable no-op without acquiring FOR UPDATE.
	sameHandshake := inst.T3MigrationConfigSeq > 0 &&
		inst.T3MigrationBootEpoch != "" &&
		st.ObservedConfigSeq == inst.T3MigrationConfigSeq &&
		st.OgInitBootEpoch == inst.T3MigrationBootEpoch
	mayCommit := activeRunOpID != "" &&
		st.ObservedRunOpID == activeRunOpID &&
		(st.VerifiedMigrationState == domain.T3MigrationStatePostReady ||
			st.VerifiedMigrationState == domain.T3MigrationStateAtRest) &&
		st.ObservedProcessBootID == st.CurrentProcessBootID &&
		st.ObservedProcessBootID >= inst.T3MigrationMaxSeenBootID
	if sameHandshake && st.CurrentProcessBootID <= inst.T3MigrationMaxSeenBootID && !mayCommit {
		return nil
	}
	expectedRuntimeID := effectiveRuntimeVersionID(inst)
	expectedDataGen := inst.DataGeneration
	return c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.T3MigrationConfigSeq <= 0 || cur.T3MigrationBootEpoch == "" {
			return nil
		}
		if st.ObservedConfigSeq != cur.T3MigrationConfigSeq || st.OgInitBootEpoch != cur.T3MigrationBootEpoch {
			return nil
		}
		if st.CurrentProcessBootID < cur.T3MigrationMaxSeenBootID {
			return nil
		}
		if st.CurrentProcessBootID > cur.T3MigrationMaxSeenBootID {
			unverifiedID := ""
			if st.VerifiedMigrationState == domain.T3MigrationStatePending {
				unverifiedID = effectiveRuntimeVersionID(cur)
			}
			if _, err := q.AdvanceInstanceT3MigrationMaxSeenBootID(ctx, sqlc.AdvanceInstanceT3MigrationMaxSeenBootIDParams{
				TenantID:            cur.TenantID,
				ID:                  cur.ID,
				MaxSeenBootID:       st.CurrentProcessBootID,
				UnverifiedRuntimeID: unverifiedID,
				ExpectedConfigSeq:   cur.T3MigrationConfigSeq,
				ExpectedBootEpoch:   cur.T3MigrationBootEpoch,
			}); err != nil {
				return err
			}
			cur.T3MigrationMaxSeenBootID = st.CurrentProcessBootID
		}
		if activeRunOpID == "" || st.ObservedRunOpID != activeRunOpID {
			return nil
		}
		if cur.DataGeneration != expectedDataGen {
			return nil
		}
		if effectiveRuntimeVersionID(cur) != expectedRuntimeID {
			return nil
		}
		if st.VerifiedMigrationState != domain.T3MigrationStatePostReady && st.VerifiedMigrationState != domain.T3MigrationStateAtRest {
			return nil
		}
		if st.ObservedProcessBootID != st.CurrentProcessBootID || st.ObservedProcessBootID < cur.T3MigrationMaxSeenBootID {
			return nil
		}
		entries := make([]domain.T3RecordedMigration, 0, len(st.RecordedMigrations))
		for _, m := range st.RecordedMigrations {
			entries = append(entries, domain.T3RecordedMigration{ID: m.ID, Name: m.Name})
		}
		encoded, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		_, err = q.CommitInstanceT3RecordedMigrations(ctx, sqlc.CommitInstanceT3RecordedMigrationsParams{
			TenantID:               cur.TenantID,
			ID:                     cur.ID,
			RecordedMigrations:     encoded,
			ObservedBootID:         st.ObservedProcessBootID,
			ObservedRunOpID:        activeRunOpID,
			ExpectedDataGeneration: expectedDataGen,
			ExpectedConfigSeq:      cur.T3MigrationConfigSeq,
			ExpectedBootEpoch:      cur.T3MigrationBootEpoch,
		})
		return err
	})
}

func (c *Controller) running(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, st runtimeagent.StatusResponse) (next, error) {
	wakeKind := ""
	if op.Type == OpWake && inst.TargetID.Valid {
		wakeKind = c.wakeKindFor(ctx, inst)
	}
	status := OpStatusSucceeded
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if err != nil {
			return err
		}
		if cur.SessionRevokeVersion > 0 {
			return errSessionRevokePending
		}
		if cur.PolicyGeneration != inst.PolicyGeneration {
			return errManagedPolicyReceiptUnavailable
		}
		if cur.PolicyGeneration > 0 {
			if !sameCapabilityRunRound(cur, inst) || cur.T3MigrationConfigSeq != inst.T3MigrationConfigSeq ||
				cur.T3MigrationBootEpoch != inst.T3MigrationBootEpoch || !policyReceiptMatchesInstance(cur, inst.PolicyGeneration) {
				return errManagedPolicyReceiptUnavailable
			}
			if err := lockConfigurationOperation(ctx, q, cur, op, phaseAwaitReady); err != nil {
				return err
			}
			if c.readyPolicy != nil {
				if !confirmedPolicyStatus(cur, st) || st.ManagedPolicyDigest == "" || st.ManagedPolicyDigest != cur.AppliedManagedPolicyDigest {
					return errManagedPolicyReceiptUnavailable
				}
				cur, err = c.readyPolicy(ctx, q, cur, st)
				if err != nil {
					return err
				}
			}
		}
		inPlaceRepair := IsSystemInPlaceIdentityRepair(op)
		coldRunStarted := !inPlaceRepair || runtimeRunOpID(cur) == op.ID
		if coldRunStarted {
			cur, err = c.startEnvironmentRun(ctx, q, tx, inst.TenantID, inst.ID, op.ID)
			if err != nil {
				return err
			}
		} else if cur.State != string(domain.StateRunning) {
			cur, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: cur.TenantID, ID: cur.ID, State: string(domain.StateRunning),
			})
			if err != nil {
				return err
			}
		}
		var code, msg string
		status, code, msg, err = snapshotOutcome(ctx, q, op)
		if err != nil {
			return err
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: status, ErrorCode: code, ErrorMessage: msg,
		}); err != nil {
			return err
		}
		if err := clearRebuildWarningOnSuccess(ctx, q, op, inst, status); err != nil {
			return err
		}
		if wakeKind != "" && status == OpStatusSucceeded {
			if err := q.RecordWakeSample(ctx, sqlc.RecordWakeSampleParams{
				TenantID: op.TenantID, ID: op.ID, TargetID: inst.TargetID.String, WakeKind: wakeKind,
			}); err != nil {
				return err
			}
		}
		policyConfirmed := policyReceiptMatchesInstance(cur, cur.PolicyGeneration)
		if !policyConfirmed && c.queue != nil {
			if err := c.queue.EnqueueCapabilitySync(ctx, tx, cur.TenantID, cur.ID); err != nil {
				return fmt.Errorf("retry policy receipt sync: %w", err)
			}
		}
		if coldRunStarted && policyConfirmed {
			if err := q.ClearInstanceModelRestartRequired(ctx, sqlc.ClearInstanceModelRestartRequiredParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
				return err
			}
			if err := q.ClearInstanceCapabilityRestartRequired(ctx, sqlc.ClearInstanceCapabilityRestartRequiredParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
				return err
			}
			if cur.DesiredManagedPolicyDigest == "" || cur.DesiredManagedPolicyDigest == cur.AppliedManagedPolicyDigest {
				if err := q.ClearInstancePolicyRestartRequired(ctx, sqlc.ClearInstancePolicyRestartRequiredParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
					return err
				}
			}
		}
		if isSystemDrainTrackedOp(op) {
			if err := q.DeleteCapabilityDrainHoldersByRestartOp(ctx, sqlc.DeleteCapabilityDrainHoldersByRestartOpParams{
				TenantID: op.TenantID, RestartOpID: op.ID,
			}); err != nil {
				return err
			}
		}
		switch cur.DesiredState {
		case "stopped":
			_, _, err = Begin(ctx, q, tx, c.queue, cur, OpStop, domain.StateStopping, Actor{System: true}, "")
		case "hibernated":
			_, _, err = Begin(ctx, q, tx, c.queue, cur, OpHibernate, domain.StateHibernating, Actor{System: true}, "")
		}
		return err
	})
	if errors.Is(err, errManagedPolicyReceiptUnavailable) || errors.Is(err, errSessionRevokePending) {
		return proceed, nil
	}
	if err != nil {
		return next{}, fmt.Errorf("instance %s running: %w", inst.ID, err)
	}
	if wakeKind != "" && !op.WakeKind.Valid {
		op.WakeKind = pgtype.Text{String: wakeKind, Valid: true}
	}
	c.observePhaseCompleted(ctx, op, inst, status)
	c.observeStartupCompleted(ctx, op, inst, status)
	if c.o.Logger != nil {
		c.o.Logger.InfoContext(ctx, "instance running", "instance_id", inst.ID, "operation_id", op.ID)
	}
	return finished, nil
}

func clearRebuildWarningOnSuccess(ctx context.Context, q *sqlc.Queries, op sqlc.Operation, inst sqlc.AgentInstance, status string) error {
	if op.Type != OpRebuild || status != OpStatusSucceeded {
		return nil
	}
	return q.ClearInstanceRebuildWarning(ctx, sqlc.ClearInstanceRebuildWarningParams{TenantID: inst.TenantID, ID: inst.ID})
}

func (c *Controller) stopped(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	return c.stoppedWithOutcome(ctx, op, inst, audit.CloudActionStop, audit.OutcomeSucceeded, "")
}

func (c *Controller) stoppedWithOutcome(
	ctx context.Context,
	op sqlc.Operation,
	inst sqlc.AgentInstance,
	actionKind audit.CloudResourceActionKind,
	outcome audit.CloudResourceActionOutcome,
	errCode string,
) (next, error) {
	attemptID := ""
	if op.Attempts > 0 {
		attemptID = nodeOpID(op, op.Attempts)
	}
	switch effectiveWithdrawReason(op, inst) {
	case WithdrawCancel:
		return c.cancelled(ctx, op, inst)
	case WithdrawUnschedulable:
		msg := op.WithdrawMessage
		if msg == "" {
			msg = provider.CodeUnschedulable
		}
		return c.failWith(ctx, op, inst, ReasonNoCapacity, msg, nil)
	case WithdrawUnschedulableSnapshot:
		msg := op.WithdrawMessage
		if msg == "" {
			msg = provider.CodeUnschedulable
		}
		op.Phase = phaseAwaitSnapshotEnsure
		return c.fail(ctx, op, inst, ReasonNoCapacity, msg)
	}
	if op.Type == OpRestart && inst.DesiredState == "running" {
		err := c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
			if op.ActorType == "system" {
				if err := q.DeleteCapabilityDrainHoldersByRestartOp(ctx, sqlc.DeleteCapabilityDrainHoldersByRestartOpParams{
					TenantID: op.TenantID, RestartOpID: op.ID,
				}); err != nil {
					return err
				}
			}
			if _, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
				TenantID: op.TenantID, ID: op.ID, Phase: phaseEnsure, PhaseAttempts: 0,
			}); err != nil {
				return err
			}
			billingState, reservedCompute := resolveStoppedBillingState(ctx, q, inst.TenantID, inst.TargetID.String, inst.NodeID.Valid)
			return c.recordOpCloudLifecycleAction(
				ctx, q, op, inst, actionKind, outcome,
				billingState, audit.BoolPtr(reservedCompute), optionalDiskBytesPtr(inst.DiskBytes),
				attemptID, 0, "", errCode,
			)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return finished, nil
		}
		if err != nil {
			return next{}, fmt.Errorf("set phase %s of %s: %w", phaseEnsure, op.ID, err)
		}
		c.observePhaseCompleted(ctx, op, inst, phaseEnsure)
		return proceed, nil
	}
	status := OpStatusSucceeded
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if err != nil {
			return err
		}
		var to domain.InstanceState
		switch op.Type {
		case OpStop:
			to = domain.StateStopped
		case OpHibernate:
			to = domain.StateHibernated
		case OpSnapshot, OpReclaim:
			to = snapshotResumeState(op, cur)
		case OpCreate, OpRetry, OpStart, OpWake, OpRestart, OpRebuild, OpRestore:
			switch cur.DesiredState {
			case "stopped":
				to = domain.StateStopped
			case "hibernated":
				to = domain.StateHibernated
			}
		}
		if to != "" {
			if cur, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: cur.TenantID, ID: cur.ID, State: string(to),
			}); err != nil {
				return err
			}
			if isVirtualKeyInvalidatingInstanceState(to) {
				if err := q.NotifyModelGatewayCache(ctx, cur.TenantID); err != nil {
					return fmt.Errorf("notify model gateway cache: %w", err)
				}
			}
		}
		if op.Type == OpHibernate && cur.DesiredState == "running" {
			if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
				TenantID: cur.TenantID, ID: cur.ID, DesiredState: string(domain.StateHibernated),
			}); err != nil {
				return err
			}
			cur.DesiredState = string(domain.StateHibernated)
		}
		var code, msg string
		status, code, msg, err = snapshotOutcome(ctx, q, op)
		if err != nil {
			return err
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: status, ErrorCode: code, ErrorMessage: msg,
		}); err != nil {
			return err
		}
		if err := clearRebuildWarningOnSuccess(ctx, q, op, cur, status); err != nil {
			return err
		}
		if isSystemDrainTrackedOp(op) {
			if err := q.DeleteCapabilityDrainHoldersByRestartOp(ctx, sqlc.DeleteCapabilityDrainHoldersByRestartOpParams{
				TenantID: op.TenantID, RestartOpID: op.ID,
			}); err != nil {
				return err
			}
		}
		effectiveOutcome := outcome
		if op.Attempts == 0 && actionKind == audit.CloudActionStop && outcome == audit.OutcomeSucceeded {
			effectiveOutcome = audit.OutcomeRetryIdempotentNoop
		}
		billingState, reservedCompute := resolveStoppedBillingState(ctx, q, cur.TenantID, cur.TargetID.String, cur.NodeID.Valid)
		if aerr := c.recordOpCloudLifecycleAction(
			ctx, q, op, cur, actionKind, effectiveOutcome,
			billingState, audit.BoolPtr(reservedCompute), optionalDiskBytesPtr(cur.DiskBytes),
			attemptID, 0, "", errCode,
		); aerr != nil {
			return aerr
		}
		if op.Type == OpHibernate && cur.DesiredState == "stopped" {
			_, _, err := BeginStop(ctx, q, tx, c.queue, cur, Actor{System: true}, "")
			return err
		}
		return nil
	})
	if err != nil {
		return next{}, fmt.Errorf("instance %s stopped: %w", inst.ID, err)
	}
	c.observePhaseCompleted(ctx, op, inst, status)
	if c.o.Logger != nil {
		c.o.Logger.InfoContext(ctx, "instance compute released", "instance_id", inst.ID, "operation_id", op.ID, "type", op.Type)
	}
	return finished, nil
}

func (c *Controller) purged(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	attemptID := nodeOpID(op, op.Attempts)
	if inst.DataClass == domain.DataClassEphemeral {
		placed := c.placed(ctx, inst)
		var (
			needBindAndVerify bool
			needRecordVerify  bool
			verifiedHandle    string
		)
		if !placed {
			needBindAndVerify = true
		} else {
			isModeB := false
			if inst.NodeID.Valid && c.o.K8sModeBVerifier != nil {
				vctx, vcancel := context.WithTimeout(ctx, 30*time.Second)
				modeB, absent, verr := c.o.K8sModeBVerifier(vctx, inst)
				vcancel()
				if verr != nil && !modeB {
					return c.retryOrFail(ctx, op, inst, phaseDelete, ReasonNodeFailed, "cannot resolve target for Kubernetes deletion verification")
				}
				isModeB = modeB
				if modeB {
					if verr != nil || !absent {
						msg := "kubernetes API control-plane verification did not confirm ephemeral resource absence"
						if verr != nil {
							msg = msg + ": " + verr.Error()
						}
						c.o.Logger.WarnContext(ctx, "mode B ephemeral absence verification failed; retrying delete",
							"instance_id", inst.ID, "operation_id", op.ID, "absent", absent, "error", verr)
						return c.retryOrFail(ctx, op, inst, phaseDelete, ReasonNodeFailed, msg)
					}
					needRecordVerify = true
				}
			}
			if !isModeB && inst.NodeID.Valid {
				if !op.NodeStorageAbsentVerified {
					c.o.Logger.WarnContext(ctx, "node delete succeeded without storage_absent_verified proof; retrying delete",
						"instance_id", inst.ID, "operation_id", op.ID)
					return c.retryOrFail(ctx, op, inst, phaseDelete, ReasonNodeFailed, "node did not confirm ephemeral storage absence")
				}
			} else if !isModeB && !inst.NodeID.Valid {
				if !c.purgeVerifiesEphemeralAbsence(ctx, inst) {
					return c.retryOrFail(ctx, op, inst, phaseDelete, ReasonNodeFailed, "provider does not support ephemeral absence verification")
				}
				if serr := c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
					lease, lerr := q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{
						TenantID: inst.TenantID, InstanceID: inst.ID,
					})
					if errors.Is(lerr, pgx.ErrNoRows) {
						return nil
					}
					if lerr != nil {
						return lerr
					}
					verifiedHandle = lease.ProviderHandle
					return nil
				}); serr != nil {
					return next{}, fmt.Errorf("load ephemeral lease handle for %s: %w", inst.ID, serr)
				}
				if verifier, ok := c.providerFor(ctx, inst).(provider.EphemeralAbsenceVerifier); ok {
					vctx, vcancel := context.WithTimeout(ctx, 30*time.Second)
					absent, verr := verifier.VerifyEphemeralAbsent(vctx, instanceRef(inst), verifiedHandle)
					vcancel()
					if verr != nil || !absent {
						msg := "sandbox provider did not confirm ephemeral absence"
						if verr != nil {
							msg = msg + ": " + verr.Error()
						}
						return c.retryOrFail(ctx, op, inst, phaseDelete, ReasonNodeFailed, msg)
					}
					needRecordVerify = true
				}
			}
		}

		err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			if err := q.DeleteCapabilityDrainHoldersByInstance(ctx, sqlc.DeleteCapabilityDrainHoldersByInstanceParams{
				TenantID: inst.TenantID, InstanceID: inst.ID,
			}); err != nil {
				return err
			}
			if needBindAndVerify {
				if _, lerr := q.BindEphemeralLeaseDeleteAttempt(ctx, sqlc.BindEphemeralLeaseDeleteAttemptParams{
					TenantID:       inst.TenantID,
					InstanceID:     inst.ID,
					TargetID:       inst.TargetID.String,
					ProviderHandle: verifiedHandle,
					DataGeneration: inst.DataGeneration,
					AttemptID:      attemptID,
				}); lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
					return lerr
				}
				needRecordVerify = true
			}
			if needRecordVerify {
				if _, rerr := q.RecordEphemeralLeaseVerifiedAttempt(ctx, sqlc.RecordEphemeralLeaseVerifiedAttemptParams{
					TenantID:       inst.TenantID,
					InstanceID:     inst.ID,
					AttemptID:      attemptID,
					DataGeneration: inst.DataGeneration,
				}); rerr != nil {
					return rerr
				}
			}
			purgedLease, committed, perr := CommitVerifiedEphemeralPurgeInTx(ctx, q, EphemeralPurgeCommitParams{
				TenantID:       inst.TenantID,
				InstanceID:     inst.ID,
				TargetID:       inst.TargetID.String,
				ProviderHandle: verifiedHandle,
				DataGeneration: inst.DataGeneration,
				AttemptID:      attemptID,
			})
			if perr != nil {
				return perr
			}
			if committed && c.ephemeralPurgeFinalizer != nil {
				if ferr := c.ephemeralPurgeFinalizer(ctx, q, purgedLease); ferr != nil {
					return ferr
				}
			}
			if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{TenantID: op.TenantID, ID: op.ID, Status: OpStatusSucceeded}); err != nil {
				return err
			}
			outcome := audit.OutcomeSucceeded
			auditAttemptID := attemptID
			if op.Attempts == 0 {
				outcome = audit.OutcomeRetryIdempotentNoop
				auditAttemptID = ""
			}
			return c.recordOpCloudLifecycleAction(
				ctx, q, op, inst, audit.CloudActionPurgeVolumes, outcome,
				audit.BillingStateDeletedVerified, audit.BoolPtr(false), audit.Int64Ptr(0),
				auditAttemptID, 0, verifiedHandle, "",
			)
		})
		if err != nil {
			return next{}, fmt.Errorf("instance %s purged: %w", inst.ID, err)
		}
		c.observePhaseCompleted(ctx, op, inst, OpStatusSucceeded)
		if c.o.Logger != nil {
			c.o.Logger.InfoContext(ctx, "instance purged", "instance_id", inst.ID, "operation_id", op.ID)
		}
		return finished, nil
	}

	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := q.DeleteCapabilityDrainHoldersByInstance(ctx, sqlc.DeleteCapabilityDrainHoldersByInstanceParams{
			TenantID: inst.TenantID, InstanceID: inst.ID,
		}); err != nil {
			return err
		}
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StatePurged),
		}); err != nil {
			return err
		}
		if err := q.NotifyModelGatewayCache(ctx, inst.TenantID); err != nil {
			return fmt.Errorf("notify model gateway cache: %w", err)
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{TenantID: op.TenantID, ID: op.ID, Status: OpStatusSucceeded}); err != nil {
			return err
		}
		outcome := audit.OutcomeSucceeded
		auditAttemptID := attemptID
		if op.Attempts == 0 {
			outcome = audit.OutcomeRetryIdempotentNoop
			auditAttemptID = ""
		}
		return c.recordOpCloudLifecycleAction(
			ctx, q, op, inst, audit.CloudActionPurgeVolumes, outcome,
			audit.BillingStateDeletedVerified, audit.BoolPtr(false), audit.Int64Ptr(0),
			auditAttemptID, 0, "", "",
		)
	})
	if err != nil {
		return next{}, fmt.Errorf("instance %s purged: %w", inst.ID, err)
	}
	c.observePhaseCompleted(ctx, op, inst, OpStatusSucceeded)
	if c.o.Logger != nil {
		c.o.Logger.InfoContext(ctx, "instance purged", "instance_id", inst.ID, "operation_id", op.ID)
	}
	return finished, nil
}

func (c *Controller) fail(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, code, msg string) (next, error) {
	if (op.Type == OpSnapshot || op.Type == OpReclaim) && snapshotCapturePhase(op.Phase) {
		return c.snapshotFailed(ctx, op, inst, code+": "+msg)
	}
	if op.Type == OpRebuild && snapshotCapturePhase(op.Phase) {
		return c.rebuildCaptureFailed(ctx, op, inst, code, msg)
	}
	return c.failWith(ctx, op, inst, code, msg, nil)
}

func autoRestartPassedStop(phase string) bool {
	switch phase {
	case phaseEnsure, phaseAwaitEnsure, phaseRevokeBeforeConfigure, phaseConfigure, phaseAwaitReady:
		return true
	default:
		return false
	}
}

func (c *Controller) failWith(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, code, msg string,
	extra func(q *sqlc.Queries) error,
) (next, error) {
	c.clearConfig(op.ID)
	c.clearCommittedOpAudits(op.ID)
	c.forgetStartupPause(op.ID)
	var deferredHolders []sqlc.DeferCapabilityRestartDrainHoldersByRestartOpRow
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		deferredHolders = nil
		cur, instErr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if instErr != nil && !errors.Is(instErr, pgx.ErrNoRows) {
			return instErr
		}
		if op.SnapshotID.Valid {
			if _, err := q.FailSnapshotCAS(ctx, sqlc.FailSnapshotCASParams{TenantID: op.TenantID, ID: op.SnapshotID.String, Error: msg}); err != nil {
				return err
			}
		}
		if instErr == nil && domain.CanTransition(domain.InstanceState(cur.State), domain.StateFailed) {
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateFailed), StatusReason: code, StatusMessage: msg,
			}); err != nil {
				return err
			}
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: OpStatusFailed, ErrorCode: code, ErrorMessage: msg,
		}); err != nil {
			return err
		}
		if op.RestoreSnapshotID.Valid {
			if err := q.CancelSnapshotRestoreGrant(ctx, sqlc.CancelSnapshotRestoreGrantParams{
				TenantID: op.TenantID, OperationID: op.ID,
			}); err != nil {
				return err
			}
		}
		if isSystemDrainTrackedOp(op) {
			if errors.Is(instErr, pgx.ErrNoRows) || autoRestartPassedStop(op.Phase) {
				if err := q.DeleteCapabilityDrainHoldersByRestartOp(ctx, sqlc.DeleteCapabilityDrainHoldersByRestartOpParams{
					TenantID: op.TenantID, RestartOpID: op.ID,
				}); err != nil {
					return err
				}
			} else {
				rows, err := q.DeferCapabilityRestartDrainHoldersByRestartOp(ctx, sqlc.DeferCapabilityRestartDrainHoldersByRestartOpParams{
					TenantID: op.TenantID, RestartOpID: op.ID,
				})
				if err != nil {
					return err
				}
				deferredHolders = rows
				if c.queue != nil {
					for _, h := range rows {
						if err := c.queue.EnqueueCapabilityDrainReleaseTx(ctx, tx, CapabilityDrainReleaseArgs{
							TenantID:   op.TenantID,
							InstanceID: inst.ID,
							RunOpID:    h.RunOpID,
							Holder:     h.Holder,
						}); err != nil {
							return err
						}
					}
				}
			}
		}
		if kind, ok := opPhaseCloudActionKind(op, inst, op.Phase, nil); ok {
			auditAttemptID := ""
			if op.Attempts > 0 {
				auditAttemptID = nodeOpID(op, op.Attempts)
			}
			if effectiveWithdrawReason(op, inst) == WithdrawUnschedulable &&
				(op.Phase == phaseAwaitStop || op.Phase == phaseAwaitStopPendingRevoke) {
				billingState, reservedCompute := resolveStoppedBillingState(ctx, q, inst.TenantID, inst.TargetID.String, inst.NodeID.Valid)
				if aerr := c.recordOpCloudLifecycleAction(
					ctx, q, op, inst, audit.CloudActionStop, audit.OutcomeSucceeded,
					billingState, audit.BoolPtr(reservedCompute), optionalDiskBytesPtr(inst.DiskBytes),
					auditAttemptID, 0, "", "",
				); aerr != nil {
					return aerr
				}
			} else {
				outcome := audit.OutcomeFailed
				if code == ReasonNodeTimeout {
					outcome = audit.OutcomeUnknownPendingReconcile
				}
				if aerr := c.recordOpCloudLifecycleAction(
					ctx, q, op, inst, kind, outcome,
					"", nil, nil,
					auditAttemptID, 0, "", code,
				); aerr != nil {
					return aerr
				}
			}
		}
		if extra != nil {
			return extra(q)
		}
		return nil
	})
	if err != nil {
		return next{}, fmt.Errorf("fail operation %s: %w", op.ID, err)
	}
	for _, h := range deferredHolders {
		if rerr := c.reconcileCapabilityDrainRelease(context.WithoutCancel(ctx), CapabilityDrainReleaseArgs{
			TenantID:   op.TenantID,
			InstanceID: inst.ID,
			RunOpID:    h.RunOpID,
			Holder:     h.Holder,
		}); rerr != nil {
			c.o.Logger.WarnContext(ctx, "immediate release of capability drain holder after failed auto-restart",
				"instance_id", inst.ID, "operation_id", op.ID, "error", rerr)
		}
	}
	c.observePhaseCompleted(ctx, op, inst, OpStatusFailed)
	c.observeStartupCompleted(ctx, op, inst, OpStatusFailed)
	if c.o.Logger != nil {
		c.o.Logger.WarnContext(ctx, "instance operation failed", "instance_id", inst.ID, "operation_id", op.ID,
			"type", op.Type, "reason", code, "message", msg)
	}
	return finished, nil
}

func (c *Controller) finishOp(ctx context.Context, op sqlc.Operation, status, code, msg string) (next, error) {
	c.clearConfig(op.ID)
	c.clearCommittedOpAudits(op.ID)
	c.forgetStartupPause(op.ID)
	err := c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
		if isSystemDrainTrackedOp(op) {
			if err := q.DeleteCapabilityDrainHoldersByRestartOp(ctx, sqlc.DeleteCapabilityDrainHoldersByRestartOpParams{
				TenantID: op.TenantID, RestartOpID: op.ID,
			}); err != nil {
				return err
			}
		}
		_, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: status, ErrorCode: code, ErrorMessage: msg,
		})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("finish operation %s: %w", op.ID, err)
	}
	c.observePhaseCompleted(ctx, op, sqlc.AgentInstance{}, status)
	c.observeStartupCompleted(ctx, op, sqlc.AgentInstance{}, status)
	return finished, nil
}

func (c *Controller) Purge(ctx context.Context, tenantID, instanceID string) error {
	busy := false
	err := c.tx(ctx, tenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if inst.State != string(domain.StateDeletePending) && inst.State != string(domain.StateDeleting) {
			return nil
		}
		if inst.State == string(domain.StateDeletePending) && inst.DeleteAfter.Valid && inst.DeleteAfter.Time.After(timeNow()) {
			return nil
		}
		if inst.State == string(domain.StateDeleting) {
			if _, aerr := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: tenantID, InstanceID: instanceID}); aerr == nil {
				busy = true
				return nil
			} else if !errors.Is(aerr, pgx.ErrNoRows) {
				return aerr
			}
		}
		op, _, err := Begin(ctx, q, tx, c.queue, inst, OpPurge, domain.StateDeleting, Actor{System: true}, "")
		if errors.Is(err, domain.ErrOperationInProgress) {
			busy = true
			return nil
		}
		if err != nil {
			return err
		}
		return c.o.Audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "purgeInstance",
			ResourceType: "instance", ResourceID: instanceID, Params: map[string]any{"operation_id": op.ID},
		})
	})
	if err != nil {
		return fmt.Errorf("purge %s: %w", instanceID, err)
	}
	if busy {
		return river.JobSnooze(10 * time.Second)
	}
	return nil
}

func text(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}

func (c *Controller) Activity(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.agent(inst).Activity(ctx)
}

func (c *Controller) SendControl(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	return c.o.Nodes.Send(ctx, nodeID, msg)
}
