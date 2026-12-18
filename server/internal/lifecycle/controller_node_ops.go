package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// 编入尝试序号，NodeService 仅接受当前发送的结果。
func nodeOpID(op sqlc.Operation, attempt int32) string { return fmt.Sprintf("%s.%d", op.ID, attempt) }

var errSendOperationAborted = errors.New("operation aborted before dispatch")

func (c *Controller) send(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string,
	dispatch func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error,
) (next, error) {
	return c.sendWithHolderGuard(ctx, op, inst, sendPhase, awaitPhase, false, dispatch)
}

func (c *Controller) sendWithHolderGuard(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string,
	requireTrackedHolder bool,
	dispatch func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error,
) (next, error) {
	trackAutoStop := (op.Type == OpRestart || op.Type == OpHibernate) && op.ActorType == "system" &&
		(sendPhase == phaseStop || sendPhase == phaseStopWithPendingRevoke)
	var (
		updated       sqlc.Operation
		fenceSeq      uint64
		trackedHolder bool
	)
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		trackedHolder = false
		// BeginOperationCommand 触发器会更新 agent_instances，须先锁实例行防 AB/BA 死锁。
		if _, lerr := q.LockInstance(ctx, sqlc.LockInstanceParams{
			TenantID: op.TenantID, ID: inst.ID,
		}); lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
			return lerr
		}
		if trackAutoStop {
			if _, herr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
				TenantID:    op.TenantID,
				RestartOpID: op.ID,
			}); herr == nil {
				trackedHolder = true
			} else if errors.Is(herr, pgx.ErrNoRows) {
				if requireTrackedHolder {
					return errSendOperationAborted
				}
			} else {
				return herr
			}
		}
		var err error
		updated, err = q.BeginOperationCommand(ctx, sqlc.BeginOperationCommandParams{
			TenantID: op.TenantID, ID: op.ID, Phase: awaitPhase,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errSendOperationAborted
		}
		if err != nil {
			return err
		}
		if seq, serr := q.GetInstanceNodeFenceSeq(ctx, sqlc.GetInstanceNodeFenceSeqParams{
			TenantID: op.TenantID, ID: inst.ID,
		}); serr != nil && !errors.Is(serr, pgx.ErrNoRows) {
			return serr
		} else if serr == nil && seq > 0 {
			fenceSeq = uint64(seq)
		}
		if trackedHolder {
			return q.SetCapabilityDrainHolderUnackedStopAttempt(ctx, sqlc.SetCapabilityDrainHolderUnackedStopAttemptParams{
				UnackedStopAttempt: updated.Attempts,
				TenantID:           op.TenantID,
				RestartOpID:        op.ID,
			})
		}
		if sendPhase == phaseDelete && inst.DataClass == domain.DataClassEphemeral {
			if _, lerr := q.MarkEphemeralLeaseDeleting(ctx, sqlc.MarkEphemeralLeaseDeletingParams{
				TenantID:   op.TenantID,
				InstanceID: inst.ID,
			}); lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
				return lerr
			}
		}
		return nil
	}); err != nil {
		if errors.Is(err, errSendOperationAborted) {
			return finished, nil
		}
		return next{}, fmt.Errorf("begin command %s of %s: %w", awaitPhase, op.ID, err)
	}
	if updated.ID == "" {
		updated = op
		updated.Attempts = op.Attempts + 1
		updated.PhaseAttempts = op.PhaseAttempts + 1
	}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := dispatch(sctx, c.providerFor(ctx, inst), nodeOpID(updated, updated.Attempts), fenceSeq); err != nil {
		c.o.Logger.WarnContext(ctx, "send instance command", "operation_id", op.ID, "instance_id", inst.ID,
			"node_id", inst.NodeID.String, "error", err)
		if trackedHolder {
			if errors.Is(err, provider.ErrStopNotDispatched) || errors.Is(err, provider.ErrStaleStop) {
				// 投递前明确拒收（无副作用），仅精确清除当前 attempt 的未决标记。
				if cerr := c.clearUnackedAutoStopAttempt(ctx, op.TenantID, op.ID, updated.Attempts); cerr != nil {
					return next{}, cerr
				}
				if op.Type == OpRestart && errors.Is(err, tunnel.ErrDurableStopAckRequired) {
					var (
						holderRow sqlc.CapabilityDrainHolder
						hasHolder bool
					)
					if herr := c.o.Store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
						row, qerr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
							TenantID: op.TenantID, RestartOpID: op.ID,
						})
						if errors.Is(qerr, pgx.ErrNoRows) {
							return nil
						}
						if qerr != nil {
							return qerr
						}
						holderRow = row
						hasHolder = true
						return nil
					}); herr == nil && hasHolder && holderRow.UnackedStopAttempt == 0 {
						outcome, n, derr := c.deferAutoCapabilityRestart(ctx, updated, inst, holderRow, false,
							"deferred automatic capability restart because the live node session does not advertise durable_stop_ack")
						if derr != nil || outcome == autoRestartVerifyDeferred {
							return n, derr
						}
					}
				}
				return c.retryOrFail(ctx, updated, inst, sendPhase, ReasonNodeUnavailable, "the node is not connected")
			}
			// 不确定同步错误保留 await_stop 与 unacked_stop_attempt，防丢弃迟到回报或提前开门闸。
			return waitFor(c.o.PollInterval), nil
		}
		return c.retryOrFail(ctx, updated, inst, sendPhase, ReasonNodeUnavailable, "the node is not connected")
	}
	c.observePhaseCompleted(ctx, op, inst, awaitPhase)
	if awaitPhase == phaseAwaitEnsure || awaitPhase == phaseAwaitSnapshotEnsure {
		return waitFor(c.startupPollInterval(sqlc.Operation{})), nil
	}
	return waitFor(c.o.PollInterval), nil
}

func (c *Controller) clearUnackedAutoStopAttempt(ctx context.Context, tenantID, opID string, attempt int32) error {
	return c.tx(ctx, tenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.ClearCapabilityDrainHolderUnackedStopAttempt(ctx, sqlc.ClearCapabilityDrainHolderUnackedStopAttemptParams{
			TenantID:    tenantID,
			RestartOpID: opID,
			Attempt:     attempt,
		})
	})
}

func (c *Controller) sendEnsure(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	return c.sendEnsureTo(ctx, op, inst, phaseEnsure, phaseAwaitEnsure)
}

func (c *Controller) sendEnsureTo(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string) (next, error) {
	allowCreateData := op.Type == OpCreate && sendPhase != phaseSnapshotEnsure
	if !allowCreateData && (op.Type == OpRetry || op.Type == OpStart) && sendPhase != phaseSnapshotEnsure && !inst.SandboxImage.Valid && inst.ActualState == "" {
		// 仅从未下发且无快照/沙箱的新实例（含 OpCreate 未派发 Ensure 即停机后首次 :start）允许 AllowCreateData，防丢数据后建空沙箱冒充原实例。
		var ensured bool
		if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			ensured, err = q.InstanceHasEnsureHistory(ctx, sqlc.InstanceHasEnsureHistoryParams{
				TenantID: inst.TenantID, InstanceID: inst.ID, ExcludeOperationID: op.ID,
			})
			return err
		}); err != nil {
			return next{}, fmt.Errorf("check ensure history of %s: %w", inst.ID, err)
		}
		allowCreateData = !ensured
	}
	if sendPhase != phaseSnapshotEnsure && ((op.Type == OpRebuild && inst.State == string(domain.StateRebuilding)) ||
		(op.Type == OpRestore && inst.State == string(domain.StateProvisioning))) {
		if err := c.protectRestoreSource(ctx, op, inst); err != nil {
			if errors.Is(err, domain.ErrInvalidState) {
				return c.fail(ctx, op, inst, ReasonRestoreFailed, err.Error())
			}
			return next{}, fmt.Errorf("protect source before creating recovery volumes: %w", err)
		}
		allowCreateData = true
	}
	// 仅正常启动应用待生效版本，快照临时启动不换版本。
	if sendPhase == phaseEnsure && (inst.PendingRuntimeVersionID.Valid || len(inst.PendingImage) > 0) {
		var res PendingResult
		if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			if err != nil {
				return err
			}
			if cur, res, err = ApplyPending(ctx, q, cur); err != nil {
				return err
			}
			inst = cur
			return nil
		}); err != nil {
			return next{}, fmt.Errorf("apply pending runtime of %s: %w", inst.ID, err)
		}
		if res.Waiting {
			c.o.Logger.InfoContext(ctx, "custom image not ready for the pending change; keeping the current image", "instance_id", inst.ID,
				"runtime_version_id", inst.RuntimeVersionID, "pending_runtime_version_id", inst.PendingRuntimeVersionID.String)
		} else {
			c.o.Logger.InfoContext(ctx, "instance runtime upgraded", "instance_id", inst.ID, "runtime_version_id", inst.RuntimeVersionID,
				"custom_image_id", inst.CustomImageID.String, "custom_image_build_id", inst.CustomImageBuildID.String)
		}
	}
	arch, err := c.imageArch(ctx, inst)
	if err != nil {
		return next{}, err
	}
	// 须在 BeginOperationCommand 前准备凭据，失败时不递增 attempts 以保留首次建卷资格。
	p := c.providerFor(ctx, inst)
	prepCtx, prepCancel := context.WithTimeout(ctx, 10*time.Second)
	env, registryAuth, agentPackages, packageOpts, prepErr := c.prepareEnsure(prepCtx, p, inst)
	prepCancel()
	if prepErr != nil {
		c.o.Logger.WarnContext(ctx, "prepare instance startup", "operation_id", op.ID, "instance_id", inst.ID,
			"node_id", inst.NodeID.String, "error", prepErr)
		op.PhaseAttempts++
		return c.retryOrFail(ctx, op, inst, sendPhase, ReasonNodeUnavailable, "the node is not connected")
	}
	if inst.NodeID.Valid {
		if ns, ok := c.egress.(NodeEgressSyncer); ok {
			ectx, ecancel := context.WithTimeout(ctx, 3*time.Second)
			if serr := ns.SyncNodeEgressNow(ectx, inst.NodeID.String, timeNow()); serr != nil {
				c.o.Logger.DebugContext(ctx, "pre-ensure node egress sync skipped; background sync remains queued",
					"instance_id", inst.ID, "node_id", inst.NodeID.String, "error", serr)
			}
			ecancel()
		}
	}
	return c.send(ctx, op, inst, sendPhase, awaitPhase, func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error {
		return p.Ensure(ctx, provider.EnsureRequest{
			AttemptID: attemptID, Instance: instanceRef(inst), Image: inst.Image, RegistryAuth: registryAuth, Arch: arch,
			AgentPackages: agentPackages, AgentPackageOptions: packageOpts,
			Resources:       provider.Resources{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes},
			SandboxRuntime:  inst.SandboxRuntime,
			Env:             env,
			AllowCreateData: allowCreateData,
			DataGeneration:  inst.DataGeneration,
			FenceSeq:        fenceSeq,
		})
	})
}

func (c *Controller) prepareEnsure(ctx context.Context, p Provider, inst sqlc.AgentInstance) (
	map[string]string, *provider.RegistryAuth, []provider.AgentPackage, provider.AgentPackageOptions, error,
) {
	env := map[string]string{"OPENGENT_PLATFORM_CA": c.o.PlatformCAPEM, "OPENGENT_INSTANCE_ID": inst.ID}
	tunneled := p.Capabilities().Access == provider.AccessInstanceTunnel
	switch {
	case c.o.TunnelBootstrap != nil:
		boot, err := c.o.TunnelBootstrap(ctx, inst, tunneled)
		if errors.Is(err, ErrIdentityUnconfigured) && !tunneled {
			break
		}
		if err != nil {
			return nil, nil, nil, provider.AgentPackageOptions{}, err
		}
		maps.Copy(env, boot)
	case tunneled:
		return nil, nil, nil, provider.AgentPackageOptions{}, errors.New("instance tunnels are not configured on this control plane")
	}
	var registryAuth *provider.RegistryAuth
	if c.registryAuth != nil {
		a, err := c.registryAuth(ctx, inst)
		if err != nil {
			return nil, nil, nil, provider.AgentPackageOptions{}, fmt.Errorf("registry credentials for %s: %w", inst.ID, err)
		}
		registryAuth = a
	}
	var (
		agentPackages []provider.AgentPackage
		packageOpts   provider.AgentPackageOptions
	)
	if c.agentPackages != nil {
		agentPackages, packageOpts = c.agentPackages(ctx, inst)
	}
	return env, registryAuth, agentPackages, packageOpts, nil
}

func (c *Controller) imageArch(ctx context.Context, inst sqlc.AgentInstance) (string, error) {
	if !inst.CustomImageBuildID.Valid {
		return "", nil
	}
	var platform string
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		p, err := q.GetImageBuildPlatform(ctx, sqlc.GetImageBuildPlatformParams{TenantID: inst.TenantID, ID: inst.CustomImageBuildID.String})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		platform = p
		return err
	})
	if err != nil {
		return "", fmt.Errorf("load image build platform of %s: %w", inst.ID, err)
	}
	return domain.PlatformArch(platform), nil
}

func runtimeKnownInactive(actualState string) bool {
	switch actualState {
	case "stopped", "missing", "paused":
		return true
	default:
		return false
	}
}

func (c *Controller) sendStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if !c.placed(ctx, inst) {
		return c.stopped(ctx, op, inst)
	}
	// 撤回未配置的调度超时 Pod 或已知未运行实例时保留吊销标记待下次启动清理，直接停机释放资源。
	if inst.SessionRevokeVersion > 0 && effectiveWithdrawReason(op, inst) == "" {
		if runtimeKnownInactive(inst.ActualState) {
			return c.sendStopCommand(ctx, op, inst, phaseStopWithPendingRevoke, phaseAwaitStopPendingRevoke)
		}
		return c.setPhaseFor(ctx, op, inst, phaseRevokeBeforeStop, 0)
	}
	return c.sendStopCommand(ctx, op, inst, phaseStop, phaseAwaitStop)
}

func (c *Controller) sendStopCommand(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string) (next, error) {
	requireDurableStopAck := false
	requireTrackedHolder := false
	if op.ActorType == "system" {
		switch op.Type {
		case OpRestart:
			outcome, n, err := c.verifyAutoCapabilityRestartBeforeStop(ctx, op, inst, sendPhase)
			if err != nil || outcome == autoRestartVerifyDeferred || outcome == autoRestartVerifyRetry {
				return n, err
			}
			requireDurableStopAck = outcome == autoRestartVerifyReady
			requireTrackedHolder = outcome == autoRestartVerifyReady || outcome == autoRestartVerifyReadyIdle
		case OpHibernate:
			outcome, n, err := c.verifyIdleHibernateBeforeStop(ctx, op, inst, sendPhase)
			if err != nil || outcome == autoRestartVerifyDeferred || outcome == autoRestartVerifyRetry {
				return n, err
			}
			requireTrackedHolder = outcome == autoRestartVerifyReady || outcome == autoRestartVerifyReadyIdle
		}
	}
	grace := c.o.StopGrace
	if op.StopGraceSeconds.Valid {
		grace = time.Duration(op.StopGraceSeconds.Int32) * time.Second
	} else if op.Type == OpHibernate && c.hibernateGrace != nil {
		var err error
		grace, err = c.hibernateGrace(ctx, inst)
		if err != nil {
			return next{}, fmt.Errorf("load hibernate grace: %w", err)
		}
	}
	var seconds pgtype.Int4
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		seconds, err = q.PinOperationStopGrace(ctx, sqlc.PinOperationStopGraceParams{
			TenantID: op.TenantID, ID: op.ID, GraceSeconds: int32(grace / time.Second), //nolint:gosec // 配置与策略均有上限
		})
		return err
	}); err != nil {
		return next{}, fmt.Errorf("pin stop grace: %w", err)
	}
	var expectedRunID string
	if op.Type == OpRestart {
		runID, runSupported, runOK, runErr := c.providerCurrentRunID(ctx, inst)
		if runErr != nil {
			c.o.Logger.WarnContext(ctx, "read current sandbox run id before stop failed; refusing unfenced stop",
				"instance_id", inst.ID, "operation_id", op.ID, "run_supported", runSupported, "error", runErr)
			return c.handleUnavailableRunIDBeforeStop(ctx, op, inst, sendPhase, runErr.Error())
		}
		if runSupported {
			if !runOK {
				if stopped, known, inspErr := c.providerConfirmStopped(ctx, inst); inspErr == nil && known && stopped {
					c.o.Logger.InfoContext(ctx, "sandbox already stopped when reading current run id before stop",
						"instance_id", inst.ID, "operation_id", op.ID)
					return c.stopped(ctx, op, inst)
				}
				c.o.Logger.WarnContext(ctx, "current sandbox run id unavailable before stop; refusing unfenced stop",
					"instance_id", inst.ID, "operation_id", op.ID)
				return c.handleUnavailableRunIDBeforeStop(ctx, op, inst, sendPhase, "sandbox run identity is temporarily unavailable")
			}
			expectedRunID = runID
		} else {
			expectedRunID = expectedNodeRunOpID(op, inst)
		}
	} else {
		// 普通停机跳过云沙箱 CurrentRunID，节点目标直接以 last_ensure_op_id 做围栏。
		expectedRunID = expectedNodeRunOpID(op, inst)
	}
	if requireDurableStopAck && inst.NodeID.Valid && expectedRunID == "" {
		c.o.Logger.WarnContext(ctx, "node last_ensure_op_id unavailable before protected stop; refusing unfenced stop",
			"instance_id", inst.ID, "operation_id", op.ID, "node_id", inst.NodeID.String)
		return c.handleUnavailableRunIDBeforeStop(ctx, op, inst, sendPhase,
			"node container run generation is unknown; deferring automatic capability restart")
	}
	stopBudget := stopDispatchBudget(c.stopTimeout(op))
	return c.sendWithHolderGuard(ctx, op, inst, sendPhase, awaitPhase, requireTrackedHolder, func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error {
		return p.Stop(ctx, provider.StopRequest{
			AttemptID:             attemptID,
			Instance:              instanceRef(inst),
			Grace:                 time.Duration(seconds.Int32) * time.Second,
			AllowAbsent:           op.Type != OpRestart,
			ExpectedRunID:         expectedRunID,
			Timeout:               stopBudget,
			RequireDurableStopAck: requireDurableStopAck,
			FenceSeq:              fenceSeq,
		})
	})
}

func (c *Controller) stopTimeout(op sqlc.Operation) time.Duration {
	grace := c.o.StopGrace
	if op.StopGraceSeconds.Valid {
		grace = time.Duration(op.StopGraceSeconds.Int32) * time.Second
	}
	return max(c.o.StopTimeout, grace+time.Minute)
}

func (c *Controller) SetHibernateGraceSource(source func(context.Context, sqlc.AgentInstance) (time.Duration, error)) {
	c.hibernateGrace = source
}

func (c *Controller) sendDelete(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	return c.send(ctx, op, inst, phaseDelete, phaseAwaitDelete, func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error {
		return p.Delete(ctx, provider.DeleteRequest{AttemptID: attemptID, Instance: instanceRef(inst), FenceSeq: fenceSeq})
	})
}

func (c *Controller) awaitNode(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, timeout time.Duration,
	retryPhase string, onOK func(context.Context, sqlc.Operation, sqlc.AgentInstance) (next, error),
) (next, error) {
	switch op.NodeResult {
	case "ok":
		return onOK(ctx, op, inst)
	case "error":
		if retryPhase == phaseEnsure && nodeErrorCode(op.NodeError) == ReasonHostFirewallUnhealthy {
			phaseAttempts := op.PhaseAttempts
			if phaseAttempts > 0 {
				phaseAttempts--
			}
			if _, err := c.setPhaseFor(ctx, op, inst, phaseEnsure, phaseAttempts); err != nil {
				return next{}, err
			}
			c.logStartupPaused(ctx, op, inst, "node rejected instance startup because host firewall is unhealthy")
			return waitFor(max(2*c.o.PollInterval, time.Second)), nil
		}
		if (retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure) && nodeErrorCode(op.NodeError) == provider.CodeRegistrySecretForbidden {
			return c.fail(ctx, op, inst, ReasonRegistrySecretForbidden, op.NodeError)
		}
		if nodeErrorCode(op.NodeError) == provider.CodeImagePrepareFailed {
			return c.retryOrFail(ctx, op, inst, retryPhase, ReasonImagePrepareFailed, op.NodeError)
		}
		// 无撤回确认证明时转入持久停止撤回，绝不重发 Ensure。
		if retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure {
			if clean, ok := provider.UnschedulableWithdrawn(op.NodeError); ok {
				return c.fail(ctx, op, inst, ReasonNoCapacity, clean)
			}
			if code := nodeErrorCode(op.NodeError); code == provider.CodeUnschedulable || code == provider.CodeUnschedulableWithdrawFailed {
				return c.withdrawUnschedulable(ctx, op, retryPhase, op.NodeError)
			}
		}
		if retryPhase == phaseStop || retryPhase == phaseStopWithPendingRevoke {
			code := nodeErrorCode(op.NodeError)
			isDefinitiveRejection := code == provider.CodeStopNotDispatched || code == provider.CodeStaleStop || code == "ATTEMPT_SUPERSEDED"
			if (op.Type == OpRestart || op.Type == OpHibernate) && op.ActorType == "system" && isDefinitiveRejection {
				// 仅清除当前 attempt 标记，绝不抹去更早尝试的未决状态。
				if cerr := c.clearUnackedAutoStopAttempt(ctx, op.TenantID, op.ID, op.Attempts); cerr != nil {
					return next{}, cerr
				}
			} else if !isDefinitiveRejection && (inst.ActualState == "stopped" || inst.ActualState == "missing") &&
				stopAttemptDetailMatchesOp(inst.ActualDetail, op) {
				c.o.Logger.WarnContext(ctx, "ambiguous stop error reconciled via node stopped_attempt tag",
					"instance_id", inst.ID, "operation_id", op.ID, "op_type", op.Type, "node_error", op.NodeError, "actual_detail", inst.ActualDetail)
				return c.stopped(ctx, op, inst)
			} else if (op.Type == OpRestart || op.Type == OpHibernate) && op.ActorType == "system" && !isDefinitiveRejection {
				if stopped, known, inspErr := c.providerConfirmStopped(ctx, inst); inspErr == nil && known && stopped {
					c.o.Logger.WarnContext(ctx, "ambiguous stop error reconciled via provider inspection: instance confirmed stopped",
						"instance_id", inst.ID, "operation_id", op.ID, "node_error", op.NodeError)
					return c.stopped(ctx, op, inst)
				}
			}
		}
		return c.retryOrFail(ctx, op, inst, retryPhase, ReasonNodeFailed, op.NodeError)
	}
	if retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure {
		expectedAttempt := nodeOpID(op, op.Attempts)
		// OperationResult 丢失时按节点对账标签收尾或转持久撤回；
		// 旧版无标签状态保留 WaitingUnschedulable，绝不清空等待依据。
		if attemptID, ok := provider.UnschedulableAttemptWithdrawn(inst.ActualDetail); ok && attemptID == expectedAttempt {
			why := op.WaitingMessage
			if why == "" {
				why = "the instance pod was not scheduled in time"
			}
			return c.fail(ctx, op, inst, ReasonNoCapacity, why)
		}
		if attemptID, why, ok := provider.UnschedulableAttemptWithdrawing(inst.ActualDetail); ok && attemptID == expectedAttempt {
			if why == "" {
				why = op.WaitingMessage
			}
			if why == "" {
				why = "the instance pod was not scheduled in time"
			}
			return c.withdrawUnschedulable(ctx, op, retryPhase, why)
		}
		if attemptID, why, ok := provider.UnschedulableAttemptFailed(inst.ActualDetail); ok && attemptID == expectedAttempt {
			if why == "" {
				why = "the instance pod was not scheduled in time"
			}
			return c.withdrawUnschedulable(ctx, op, retryPhase, why)
		}
		reason, msg := "", ""
		if why, ok := provider.WaitingForScheduling(inst.ActualDetail); ok {
			reason, msg = WaitingUnschedulable, why
		} else if why, ok := provider.LegacyUnschedulableFailed(inst.ActualDetail); ok && op.WaitingReason == WaitingUnschedulable {
			reason, msg = WaitingUnschedulable, why
		} else if op.WaitingReason == WaitingUnschedulable && strings.HasPrefix(inst.ActualDetail, "Stopped") {
			reason, msg = WaitingUnschedulable, op.WaitingMessage
		}
		if reason != "" || op.WaitingReason == WaitingUnschedulable {
			if err := c.setWaiting(ctx, op, reason, msg); err != nil {
				return next{}, err
			}
			op.WaitingReason, op.WaitingMessage = reason, msg
		}
	}
	if (retryPhase == phaseStop || retryPhase == phaseStopWithPendingRevoke) && (inst.ActualState == "stopped" || inst.ActualState == "missing") {
		if attemptID, ok := provider.StopAttemptConfirmed(inst.ActualDetail); ok && stopAttemptMatchesOp(attemptID, op) {
			c.o.Logger.InfoContext(ctx, "stop attempt confirmed via node reconcile tag",
				"instance_id", inst.ID, "operation_id", op.ID, "attempt_id", attemptID)
			return c.stopped(ctx, op, inst)
		}
	}
	if timeNow().Sub(op.PhaseStartedAt.Time) > timeout {
		if retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure {
			if why, ok := provider.WaitingForScheduling(inst.ActualDetail); ok || op.WaitingReason == WaitingUnschedulable {
				detail := why
				if detail == "" {
					detail = op.WaitingMessage
				}
				if detail == "" {
					detail = "the instance pod was not scheduled in time"
				}
				return c.withdrawUnschedulable(ctx, op, retryPhase, detail)
			}
		}
		if (op.Type == OpRestart || op.Type == OpHibernate) && op.ActorType == "system" &&
			(retryPhase == phaseStop || retryPhase == phaseStopWithPendingRevoke) && inst.DesiredState == "running" {
			var (
				holderRow sqlc.CapabilityDrainHolder
				hasHolder bool
			)
			if err := c.o.Store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
				row, qerr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
					TenantID:    op.TenantID,
					RestartOpID: op.ID,
				})
				if errors.Is(qerr, pgx.ErrNoRows) {
					return nil
				}
				if qerr != nil {
					return qerr
				}
				holderRow = row
				hasHolder = true
				return nil
			}); err != nil {
				return next{}, fmt.Errorf("load capability drain holder on stop timeout %s: %w", op.ID, err)
			}
			if hasHolder && holderRow.UnackedStopAttempt > 0 {
				// 未决异步 Stop 超时：只读确认已停即收敛；非代次隔离执行端绝不叠加第二笔 Stop/Ensure；
				// 代次隔离且空闲时分配新 AttemptID 补发（保留原 unacked_stop_attempt），其余留 await_stop 不开门闸。
				stopped, known, inspErr := c.providerConfirmStopped(ctx, inst)
				if inspErr == nil && known && stopped {
					c.o.Logger.WarnContext(ctx, "unacknowledged stop reconciled via provider inspection: instance confirmed stopped",
						"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts)
					return c.stopped(ctx, op, inst)
				}
				if !c.providerStopGenerationFenced(ctx, inst) {
					c.o.Logger.WarnContext(ctx, "keeping unacknowledged stop pending on non-generation-fenced provider: refusing stacked second stop",
						"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts,
						"provider_stopped", stopped, "provider_known", known, "inspect_error", inspErr)
					return waitFor(c.o.PollInterval), nil
				}
				dctx, dcancel := context.WithTimeout(ctx, drainCallTimeout)
				dres, derr := c.agent(inst).DrainFor(dctx, holderRow.Holder, holderRow.RunOpID)
				dcancel()
				if derr == nil && dres.RuntimeRunning && dres.Settled {
					idleOK := false
					if op.Type == OpHibernate {
						var act runtimeagent.Activity
						act, idleOK, _, _ = c.idleHibernateActivityClear(ctx, inst, timeNow())
						if idleOK {
							c.persistNextScheduledRunBestEffort(ctx, op, inst, act.NextScheduledRunAt)
						}
					} else if isIdleDrainHolder(holderRow.Holder) {
						_, idleOK = c.idleRestartActivityClear(ctx, inst, holderRow.Holder, timeNow())
					} else {
						act, actErr := c.Activity(ctx, inst)
						idleOK = !ActivityInUse(act, actErr)
					}
					if idleOK {
						grace := c.o.StopGrace
						if op.StopGraceSeconds.Valid {
							grace = time.Duration(op.StopGraceSeconds.Int32) * time.Second
						}
						var expectedRunID string
						runID, runSupported, runOK, runErr := c.providerCurrentRunID(ctx, inst)
						if runErr != nil || (runSupported && !runOK) {
							c.o.Logger.WarnContext(ctx, "skipping timeout stop redispatch: current sandbox run id unavailable",
								"instance_id", inst.ID, "operation_id", op.ID, "run_supported", runSupported, "run_ok", runOK, "error", runErr)
							return waitFor(c.o.PollInterval), nil
						}
						if runSupported {
							expectedRunID = runID
						} else {
							expectedRunID = expectedNodeRunOpID(op, inst)
							if inst.NodeID.Valid && expectedRunID == "" {
								c.o.Logger.WarnContext(ctx, "skipping timeout stop redispatch: node last_ensure_op_id unavailable",
									"instance_id", inst.ID, "operation_id", op.ID, "node_id", inst.NodeID.String)
								return waitFor(c.o.PollInterval), nil
							}
						}
						var (
							newAttempt int32
							fenceSeq   uint64
							advanced   bool
						)
						if terr := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
							// 按 agent_instances → operations 锁序加锁，避免与 CancelOperation/Act 死锁。
							if _, lerr := q.LockInstance(ctx, sqlc.LockInstanceParams{
								TenantID: op.TenantID, ID: inst.ID,
							}); lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
								return lerr
							}
							n, err := q.AdvanceOperationAwaitAttempt(ctx, sqlc.AdvanceOperationAwaitAttemptParams{
								TenantID: op.TenantID, ID: op.ID, Phase: op.Phase, Attempts: op.Attempts,
							})
							if errors.Is(err, pgx.ErrNoRows) {
								return nil
							}
							if err != nil {
								return err
							}
							if seq, serr := q.GetInstanceNodeFenceSeq(ctx, sqlc.GetInstanceNodeFenceSeqParams{
								TenantID: op.TenantID, ID: inst.ID,
							}); serr != nil && !errors.Is(serr, pgx.ErrNoRows) {
								return serr
							} else if serr == nil && seq > 0 {
								fenceSeq = uint64(seq)
							}
							newAttempt = n
							advanced = true
							return nil
						}); terr != nil {
							return next{}, fmt.Errorf("advance await stop attempt for %s: %w", op.ID, terr)
						}
						if !advanced {
							// 探测期间状态已变化，不补发重复 Stop。
							return proceed, nil
						}
						attemptID := nodeOpID(op, newAttempt)
						stopBudget := stopDispatchBudget(c.stopTimeout(op))
						sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
						rerr := c.providerFor(ctx, inst).Stop(sctx, provider.StopRequest{
							AttemptID:             attemptID,
							Instance:              instanceRef(inst),
							Grace:                 grace,
							AllowAbsent:           op.Type != OpRestart,
							ExpectedRunID:         expectedRunID,
							Timeout:               stopBudget,
							RequireDurableStopAck: op.Type == OpRestart && !isIdleDrainHolder(holderRow.Holder),
							FenceSeq:              fenceSeq,
						})
						scancel()
						if rerr != nil {
							c.o.Logger.WarnContext(ctx, "redispatch unacknowledged stop attempt failed; keeping await phase",
								"instance_id", inst.ID, "operation_id", op.ID, "attempt_id", attemptID, "error", rerr)
						} else {
							c.o.Logger.InfoContext(ctx, "redispatched unacknowledged stop attempt on verified idle runtime",
								"instance_id", inst.ID, "operation_id", op.ID, "attempt_id", attemptID)
						}
						return waitFor(c.o.PollInterval), nil
					}
				}
				c.o.Logger.WarnContext(ctx, "keeping unacknowledged auto-restart stop pending in await phase until reconciled",
					"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts,
					"provider_stopped", stopped, "provider_known", known, "inspect_error", inspErr, "drain_error", derr)
				return waitFor(c.o.PollInterval), nil
			}
		}
		return c.retryOrFail(ctx, op, inst, retryPhase, ReasonNodeTimeout, "the node did not report a result in time")
	}
	if retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure {
		return waitFor(c.startupPollInterval(op)), nil
	}
	return waitFor(c.o.PollInterval), nil
}

func nodeErrorCode(detail string) string {
	code, _, _ := strings.Cut(detail, ":")
	return strings.TrimSpace(code)
}

func stopAttemptDetailMatchesOp(detail string, op sqlc.Operation) bool {
	attemptID, ok := provider.StopAttemptConfirmed(detail)
	return ok && stopAttemptMatchesOp(attemptID, op)
}

func stopAttemptMatchesOp(attemptID string, op sqlc.Operation) bool {
	opID, attemptStr, ok := strings.Cut(attemptID, ".")
	if !ok || opID != op.ID {
		return false
	}
	n, err := strconv.ParseInt(attemptStr, 10, 32)
	if err != nil || n <= 0 {
		return false
	}
	if op.EnsureDispatched {
		// 本操作已派发过 Ensure（如 Stop .1 → Ensure .2 → Stop .3），禁止匹配 Ensure 之前的旧 Stop 标签。
		return int32(n) == op.Attempts
	}
	return int32(n) <= op.Attempts
}

func expectedNodeRunOpID(op sqlc.Operation, inst sqlc.AgentInstance) string {
	// 仅节点/K8s 目标按 op_* 校验容器代次；云沙箱使用平台原生 RunID，不可传 op_*。
	if !inst.NodeID.Valid {
		return ""
	}
	if op.EnsureDispatched {
		return op.ID
	}
	// 仅绑定实际派发过 Ensure 的 last_ensure_op_id，不读快照重配也会推进的 runtime_run_op_id。
	if inst.LastEnsureOpID.Valid && inst.LastEnsureOpID.String != "" {
		return inst.LastEnsureOpID.String
	}
	return ""
}

// 已有未决 Stop 时继续等待不释放门闸；未派发过则耗尽重试后安全延期并释放门闸。
func (c *Controller) handleUnavailableRunIDBeforeStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, reason string) (next, error) {
	if op.Type == OpRestart && op.ActorType == "system" {
		unacked, err := c.hasUnackedAutoStop(ctx, op, inst)
		if err != nil {
			return next{}, err
		}
		if unacked {
			return waitFor(c.o.PollInterval), nil
		}
		op.PhaseAttempts++
		if int(op.PhaseAttempts) >= c.o.MaxAttempts {
			var (
				holderRow sqlc.CapabilityDrainHolder
				hasHolder bool
			)
			if err := c.o.Store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
				row, qerr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
					TenantID: op.TenantID, RestartOpID: op.ID,
				})
				if errors.Is(qerr, pgx.ErrNoRows) {
					return nil
				}
				if qerr != nil {
					return qerr
				}
				holderRow = row
				hasHolder = true
				return nil
			}); err != nil {
				return next{}, fmt.Errorf("load capability drain holder before deferring %s: %w", op.ID, err)
			}
			if hasHolder && holderRow.UnackedStopAttempt == 0 {
				var (
					outcome autoRestartVerifyOutcome
					n       next
					derr    error
				)
				if isIdleDrainHolder(holderRow.Holder) {
					outcome, n, derr = c.deferIdleRestart(ctx, op, inst, holderRow, false, sendPhase,
						"deferred idle restart because sandbox run identity could not be read before stop: "+reason)
				} else {
					outcome, n, derr = c.deferAutoCapabilityRestart(ctx, op, inst, holderRow, false,
						"deferred automatic capability restart because sandbox run identity could not be read before stop: "+reason)
				}
				if derr != nil || outcome == autoRestartVerifyDeferred {
					return n, derr
				}
				return c.setPhaseFor(ctx, op, inst, sendPhase, 0)
			}
		}
		return c.retryOrFail(ctx, op, inst, sendPhase, ReasonNodeUnavailable, reason)
	}
	op.PhaseAttempts++
	return c.retryOrFail(ctx, op, inst, sendPhase, ReasonNodeUnavailable, reason)
}

// 严格短于 stopTimeout，确保迟到 /pause 在超时恢复或 Ensure 前被取消。
func stopDispatchBudget(stopTimeout time.Duration) time.Duration {
	if stopTimeout <= 0 {
		return 0
	}
	margin := min(10*time.Second, stopTimeout/4)
	if margin <= 0 {
		margin = stopTimeout / 2
	}
	return max(stopTimeout-margin, time.Millisecond)
}

// purge、撤回中停止及有未决 Stop 的自动能力重启永不放弃。
func (c *Controller) retryOrFail(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, retryPhase, code, msg string) (next, error) {
	mustConfirmStop := (retryPhase == phaseStop || retryPhase == phaseStopWithPendingRevoke) && effectiveWithdrawReason(op, inst) != ""
	if !mustConfirmStop && (retryPhase == phaseStop || retryPhase == phaseStopWithPendingRevoke) {
		unacked, err := c.hasUnackedAutoStop(ctx, op, inst)
		if err != nil {
			return next{}, err
		}
		mustConfirmStop = unacked
	}
	if int(op.PhaseAttempts) >= c.o.MaxAttempts && op.Type != OpPurge && !mustConfirmStop {
		return c.fail(ctx, op, inst, code, msg)
	}
	if _, err := c.setPhaseFor(ctx, op, inst, retryPhase, op.PhaseAttempts); err != nil {
		return next{}, err
	}
	backoff := min(time.Duration(1<<min(op.PhaseAttempts, 6))*time.Second, time.Minute)
	return waitFor(backoff), nil
}

func (c *Controller) hasUnackedAutoStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, error) {
	if (op.Type != OpRestart && op.Type != OpHibernate) || op.ActorType != "system" || inst.DesiredState != "running" || c.o.Store == nil {
		return false, nil
	}
	var unacked bool
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
		row, qerr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
			TenantID:    op.TenantID,
			RestartOpID: op.ID,
		})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return qerr
		}
		unacked = row.UnackedStopAttempt > 0
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("check unacked auto stop for %s: %w", op.ID, err)
	}
	return unacked, nil
}

func (c *Controller) ensured(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if err := c.claimSandboxImage(ctx, inst); err != nil {
		return next{}, err
	}
	if op.Type == OpRebuild && inst.State == string(domain.StateRebuilding) {
		return c.setPhaseFor(ctx, op, inst, phaseRestore, 0)
	}
	if op.Type == OpRestore && inst.State == string(domain.StateProvisioning) {
		return c.setPhaseFor(ctx, op, inst, phaseRestore, 0)
	}
	nextPhase := phaseConfigure
	if inst.SessionRevokeVersion > 0 {
		nextPhase = phaseRevokeBeforeConfigure
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if inst.State == string(domain.StateProvisioning) {
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateStarting),
			}); err != nil {
				return err
			}
		}
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: nextPhase})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("instance %s started: %w", inst.ID, err)
	}
	c.observePhaseCompleted(ctx, op, inst, nextPhase)
	return proceed, nil
}

func (c *Controller) claimSandboxImage(ctx context.Context, inst sqlc.AgentInstance) error {
	if !inst.TargetID.Valid || inst.NodeID.Valid {
		return nil
	}
	if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.ClaimInstanceSandboxImage(ctx, sqlc.ClaimInstanceSandboxImageParams{TenantID: inst.TenantID, ID: inst.ID})
	}); err != nil {
		return fmt.Errorf("record sandbox image of %s: %w", inst.ID, err)
	}
	return nil
}

func (c *Controller) agent(inst sqlc.AgentInstance) *runtimeagent.Client {
	return &runtimeagent.Client{Cert: c.o.PlatformCert, GetClientCertificate: c.o.GetPlatformClientCert, Dial: func(ctx context.Context) (net.Conn, error) {
		return c.providerFor(ctx, inst).Dial(ctx, instanceRef(inst), runtimeagent.ControlPort)
	}}
}
