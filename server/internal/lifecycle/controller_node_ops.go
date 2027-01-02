package lifecycle

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func nodeOpID(op sqlc.Operation, attempt int32) string { return fmt.Sprintf("%s.%d", op.ID, attempt) }

var (
	errSendOperationAborted = errors.New("operation aborted before dispatch")
	errImageBuildIneligible = errors.New("the selected custom image build is no longer eligible")
)

func (c *Controller) send(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string,
	dispatch func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error,
) (next, error) {
	return c.sendWithHolderGuard(ctx, op, inst, sendPhase, awaitPhase, false, dispatch)
}

func (c *Controller) sendWithHolderGuard(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string,
	requireTrackedHolder bool,
	dispatch func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error,
) (next, error) {
	return c.sendCommand(ctx, op, inst, sendPhase, awaitPhase, requireTrackedHolder, nil, dispatch)
}

func (c *Controller) sendCommand(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string,
	requireTrackedHolder bool, ensure *provider.EnsureRequest,
	dispatch func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error,
) (next, error) {
	trackAutoStop := (op.Type == OpRestart || op.Type == OpHibernate) && op.ActorType == "system" &&
		(sendPhase == phaseStop || sendPhase == phaseStopWithPendingRevoke)
	var (
		updated       sqlc.Operation
		fenceSeq      uint64
		trackedHolder bool
		pinnedHolder  *sqlc.CapabilityDrainHolder
	)
	if err := c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
		trackedHolder = false
		pinnedHolder = nil
		locked, lerr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: op.TenantID, ID: inst.ID})
		if lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
			return lerr
		}
		if ensure != nil && (inst.CustomImageBuildID.Valid || locked.CustomImageBuildID.Valid || domain.IsEphemeral(locked.DataClass)) {
			if lerr != nil || locked.CustomImageID != inst.CustomImageID || locked.CustomImageBuildID != inst.CustomImageBuildID ||
				locked.RuntimeVersionID != inst.RuntimeVersionID || locked.Image != ensure.Image {
				return errSendOperationAborted
			}
			if err := bindEnsureImage(ctx, q, locked, ensure); err != nil {
				return err
			}
		}
		if ensure != nil && ensure.DataProtection {
			if lerr != nil {
				return errSendOperationAborted
			}
			if err := authorizeNodeData(ctx, q, op, inst, locked, ensure); err != nil {
				return err
			}
		}
		if trackAutoStop {
			if holder, herr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
				TenantID:    op.TenantID,
				RestartOpID: op.ID,
			}); herr == nil {
				if op.Type == OpRestart && !isIdleDrainHolder(holder.Holder) && holder.UnackedStopAttempt == 0 &&
					locked.DesiredState == "running" && locked.Pinned {
					pinnedHolder = &holder
					return errSendOperationAborted
				}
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
		if ensure != nil && ensure.DataProtection && fenceSeq == 0 {
			return provider.ErrDataAuthorization
		}
		if trackedHolder {
			if err := q.SetCapabilityDrainHolderUnackedStopAttempt(ctx, sqlc.SetCapabilityDrainHolderUnackedStopAttemptParams{
				UnackedStopAttempt: updated.Attempts,
				TenantID:           op.TenantID,
				RestartOpID:        op.ID,
			}); err != nil {
				return err
			}
		}
		if sendPhase == phaseDelete && inst.DataClass == domain.DataClassEphemeral {
			if _, lerr := q.BindEphemeralLeaseDeleteAttempt(ctx, sqlc.BindEphemeralLeaseDeleteAttemptParams{
				TenantID:       op.TenantID,
				InstanceID:     inst.ID,
				TargetID:       inst.TargetID.String,
				ProviderHandle: "",
				DataGeneration: inst.DataGeneration,
				AttemptID:      nodeOpID(updated, updated.Attempts),
			}); lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
				return lerr
			}
		}
		if kind, ok := opPhaseCloudActionKind(op, inst, sendPhase, ensure); ok {
			attempt := updated.Attempts
			if updated.ID == "" {
				attempt = op.Attempts + 1
			}
			var (
				billingState    audit.CloudResourceBillingState
				reservedCompute *bool
				reservedDisk    *int64
			)
			if kind == audit.CloudActionProvision || kind == audit.CloudActionStart {
				billingState = audit.BillingStateRunningBilled
				reservedCompute = audit.BoolPtr(true)
				reservedDisk = optionalDiskBytesPtr(inst.DiskBytes)
			}
			if aerr := c.recordOpCloudLifecycleAction(
				ctx, q, op, inst, kind, audit.OutcomeDispatched,
				billingState, reservedCompute, reservedDisk,
				nodeOpID(op, attempt), uint64FenceToInt64(fenceSeq), "", "",
			); aerr != nil {
				return aerr
			}
		}
		return nil
	}); err != nil {
		if errors.Is(err, errSendOperationAborted) {
			if pinnedHolder != nil {
				_, n, deferErr := c.deferAutoCapabilityRestart(ctx, op, inst, *pinnedHolder, false, sendPhase,
					"deferred automatic capability restart because the instance was pinned before stop")
				return n, deferErr
			}
			return finished, nil
		}
		if errors.Is(err, errImageBuildIneligible) {
			return c.fail(ctx, op, inst, ReasonImagePrepareFailed, err.Error())
		}
		if errors.Is(err, provider.ErrDataAuthorization) {
			return c.fail(ctx, op, inst, ReasonNodeFailed, "persistent data ownership changed, verify or restore the instance data before starting")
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
	c.evictAgentClient(inst.ID)
	defer c.evictAgentClient(inst.ID)
	if err := dispatch(sctx, c.providerFor(ctx, inst), nodeOpID(updated, updated.Attempts), fenceSeq); err != nil {
		c.o.Logger.WarnContext(ctx, "send instance command", "operation_id", op.ID, "instance_id", inst.ID,
			"node_id", inst.NodeID.String, "error", err)
		if ensure != nil && ensure.DataProtection && ensure.AllowCreateData && errors.Is(err, tunnel.ErrExplicitRejection) {
			if releaseErr := c.releaseUndeliveredInstanceData(ctx, updated, inst, *ensure); releaseErr != nil {
				if errors.Is(releaseErr, errSendOperationAborted) {
					return waitFor(c.o.PollInterval), nil
				}
				return next{}, fmt.Errorf("release undelivered data authorization for %s: %w", inst.ID, releaseErr)
			}
		}
		if ensure != nil && (errors.Is(err, tunnel.ErrDataProtectionRequired) || errors.Is(err, provider.ErrDataProtectionUnsupported)) {
			return c.retryOrFail(ctx, updated, inst, sendPhase, ReasonNodeUnavailable, "upgrade the node, operator and relay to support protected instance startup")
		}
		if ensure != nil && ensure.DataProtection && !errors.Is(err, tunnel.ErrExplicitRejection) {
			return waitFor(c.o.PollInterval), nil
		}
		if trackedHolder {
			if errors.Is(err, provider.ErrStopNotDispatched) || errors.Is(err, provider.ErrStaleStop) {
				if cerr := c.clearUnackedAutoStopAttempt(ctx, op.TenantID, op.ID, updated.Attempts); cerr != nil {
					return next{}, cerr
				}
				if op.Type == OpRestart && errors.Is(err, tunnel.ErrDurableStopAckRequired) {
					if holderRow, hasHolder, herr := c.loadDrainHolderForOp(ctx, op); herr == nil && hasHolder && holderRow.UnackedStopAttempt == 0 {
						outcome, n, derr := c.deferAutoCapabilityRestart(ctx, updated, inst, holderRow, false, sendPhase,
							"deferred automatic capability restart because the live node session does not advertise durable_stop_ack")
						if derr != nil || outcome == autoRestartVerifyDeferred {
							return n, derr
						}
					}
				}
				return c.retryOrFail(ctx, updated, inst, sendPhase, ReasonNodeUnavailable, "the node is not connected")
			}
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

func (c *Controller) releaseUndeliveredInstanceData(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, ensure provider.EnsureRequest) error {
	return c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
		n, err := q.ReleaseUndeliveredInstanceData(ctx, sqlc.ReleaseUndeliveredInstanceDataParams{
			TenantID:       op.TenantID,
			InstanceID:     inst.ID,
			OperationID:    op.ID,
			Attempts:       op.Attempts,
			DataGeneration: ensure.DataGeneration,
			DataOwnerOpID:  ensure.DataOwnerOpID,
		})
		if err != nil {
			return err
		}
		if n != 1 {
			return errSendOperationAborted
		}
		_, err = q.RecordOperationNodeResultWithProof(ctx, sqlc.RecordOperationNodeResultWithProofParams{
			ID: op.ID, Attempts: op.Attempts, NodeID: inst.NodeID, NodeResult: "error",
			NodeError:         "NODE_UNAVAILABLE: protected startup rejected before delivery",
			NodeDataOwnerOpID: ensure.DataOwnerOpID, NodeDataGeneration: ensure.DataGeneration,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errSendOperationAborted
		}
		if err != nil {
			return err
		}
		if kind, ok := opPhaseCloudActionKind(op, inst, op.Phase, &ensure); ok {
			return c.recordOpCloudLifecycleAction(
				ctx, q, op, inst, kind, audit.OutcomeFailed,
				"", nil, nil,
				nodeOpID(op, op.Attempts), uint64FenceToInt64(ensure.FenceSeq), "", ReasonNodeUnavailable,
			)
		}
		return nil
	})
}

func (c *Controller) clearUnackedAutoStopAttempt(ctx context.Context, tenantID, opID string, attempt int32) error {
	return c.scope(ctx, tenantID, func(q *sqlc.Queries) error {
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

type ensureHistoryCheckError struct{ err error }

func (e ensureHistoryCheckError) Error() string { return e.err.Error() }
func (e ensureHistoryCheckError) Unwrap() error { return e.err }

func (c *Controller) readEnsurePrechecks(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase string) (inPlaceRepair, allowCreateData bool, err error) {
	inPlaceRepair = IsSystemInPlaceIdentityRepair(op)
	allowCreateData = !inPlaceRepair && op.Type == OpCreate && sendPhase != phaseSnapshotEnsure
	needEnsureHistory := !inPlaceRepair && !allowCreateData && (op.Type == OpRetry || op.Type == OpStart) && sendPhase != phaseSnapshotEnsure && !inst.SandboxImage.Valid && inst.ActualState == ""

	var (
		platform domain.PlatformT3Policy
		ensured  bool
	)
	steps := make([]func(*sqlc.Queries) error, 0, 3)
	steps = append(steps,
		func(q *sqlc.Queries) error {
			platformRaw, qerr := q.GetPlatformT3Policy(ctx)
			if qerr != nil {
				return fmt.Errorf("read platform T3 policy: %w", qerr)
			}
			platform, qerr = parsePlatformRunnablePolicy(platformRaw)
			return qerr
		},
		func(q *sqlc.Queries) error {
			tenantRaw, qerr := q.GetTenantT3Policy(ctx, inst.TenantID)
			if qerr != nil {
				return fmt.Errorf("read tenant T3 policy: %w", qerr)
			}
			return checkTenantRunnablePolicy(platform, tenantRaw)
		},
	)
	if needEnsureHistory {
		steps = append(steps, func(q *sqlc.Queries) error {
			var qerr error
			ensured, qerr = q.InstanceHasEnsureHistory(ctx, sqlc.InstanceHasEnsureHistoryParams{
				TenantID: inst.TenantID, InstanceID: inst.ID, ExcludeOperationID: op.ID,
			})
			if qerr != nil {
				return ensureHistoryCheckError{err: qerr}
			}
			return nil
		})
	}
	if berr := withScopeReadBatch(ctx, c.o.Store, store.Scope{
		TenantID:       inst.TenantID,
		ReadOnly:       true,
		RepeatableRead: true,
	}, steps...); berr != nil {
		var histErr ensureHistoryCheckError
		if errors.As(berr, &histErr) {
			return false, false, fmt.Errorf("check ensure history of %s: %w", inst.ID, histErr.err)
		}
		if errors.Is(berr, errManagedPolicyNotRunnable) {
			return false, false, berr
		}
		return false, false, fmt.Errorf("check startup policy of %s: %w", inst.ID, berr)
	}
	if needEnsureHistory {
		allowCreateData = !ensured
	}
	return inPlaceRepair, allowCreateData, nil
}

func (c *Controller) sendEnsureTo(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase, awaitPhase string) (next, error) {
	inPlaceRepair, allowCreateData, err := c.readEnsurePrechecks(ctx, op, inst, sendPhase)
	if err != nil {
		if errors.Is(err, errManagedPolicyNotRunnable) {
			return c.fail(ctx, op, inst, ReasonRuntimeNotReady, errManagedPolicyNotRunnable.Error())
		}
		return next{}, err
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
	if !inPlaceRepair && sendPhase == phaseEnsure && (inst.PendingRuntimeVersionID.Valid || len(inst.PendingImage) > 0) {
		var res PendingResult
		if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			if err != nil {
				return err
			}
			if cur, res, err = applyPending(ctx, q, cur, op.ID); err != nil {
				return err
			}
			inst = cur
			return nil
		}); err != nil {
			return next{}, fmt.Errorf("apply pending runtime of %s: %w", inst.ID, err)
		}
		if res.RolloutBusy {
			return waitFor(c.o.PollInterval), nil
		}
		if res.Waiting {
			c.o.Logger.InfoContext(ctx, "custom image not ready for the pending change; keeping the current image", "instance_id", inst.ID,
				"runtime_version_id", inst.RuntimeVersionID, "pending_runtime_version_id", inst.PendingRuntimeVersionID.String)
		} else {
			c.o.Logger.InfoContext(ctx, "instance runtime upgraded", "instance_id", inst.ID, "runtime_version_id", inst.RuntimeVersionID,
				"custom_image_id", inst.CustomImageID.String, "custom_image_build_id", inst.CustomImageBuildID.String)
		}
	}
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
	req := provider.EnsureRequest{
		Instance: instanceRef(inst), Image: inst.Image, RegistryAuth: registryAuth,
		AgentPackages: agentPackages, AgentPackageOptions: packageOpts,
		Resources:      provider.Resources{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes},
		SandboxRuntime: inst.SandboxRuntime, Env: env, AllowCreateData: allowCreateData,
		DataGeneration: inst.DataGeneration, DataOwnerOpID: inst.DataOwnerOpID,
		DataProtection:        p.Capabilities().Nodes && inst.DataClass != domain.DataClassEphemeral,
		InPlaceIdentityRepair: inPlaceRepair,
	}
	return c.sendCommand(ctx, op, inst, sendPhase, awaitPhase, false, &req, func(ctx context.Context, _ Provider, attemptID string, fenceSeq uint64) error {
		req.AttemptID, req.FenceSeq = attemptID, fenceSeq
		return p.Ensure(ctx, req)
	})
}

func authorizeNodeData(ctx context.Context, q *sqlc.Queries, op sqlc.Operation, inst, locked sqlc.AgentInstance, req *provider.EnsureRequest) error {
	current, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return errSendOperationAborted
	}
	if err != nil {
		return err
	}
	if current.InstanceID != locked.ID || current.Type != op.Type || current.Phase != op.Phase || current.Attempts != op.Attempts ||
		(current.Phase != phaseEnsure && current.Phase != phaseSnapshotEnsure) ||
		(current.Status != OpStatusPending && current.Status != OpStatusRunning) ||
		current.CancelRequestedAt.Valid || current.WithdrawReason != "" || locked.NodeID != inst.NodeID || locked.TargetID != inst.TargetID ||
		locked.DataGeneration != inst.DataGeneration || locked.State != inst.State || locked.DesiredState != inst.DesiredState ||
		locked.DataClass != inst.DataClass || locked.State == string(domain.StatePurged) {
		return errSendOperationAborted
	}
	if !ids.Valid(ids.Operation, current.ID) || locked.DataGeneration < 0 || (locked.DataVerified && !locked.DataDispatched) ||
		locked.DataDispatched != (locked.DataOwnerOpID != "") ||
		(locked.DataDispatched && !ids.Valid(ids.Operation, locked.DataOwnerOpID)) {
		return provider.ErrDataAuthorization
	}
	rejected := current.EnsureDispatched && !current.NodeDataVerified && current.NodeDataOwnerOpID == current.ID &&
		current.NodeDataGeneration == locked.DataGeneration
	if rejected && (current.Type == OpStart || current.Type == OpRetry) && !locked.SandboxImage.Valid {
		req.AllowCreateData = true
	}
	if locked.DataDispatched {
		req.DataOwnerOpID = locked.DataOwnerOpID
		req.AllowCreateData = rejected && !locked.DataVerified && locked.DataOwnerOpID == current.ID &&
			req.AllowCreateData && !req.InPlaceIdentityRepair && current.Phase == phaseEnsure
		return nil
	}
	if !current.EnsureDispatched && (current.Type == OpRetry || current.Type == OpStart) &&
		locked.LastEnsureOpID.Valid && !req.InPlaceIdentityRepair && current.Phase == phaseEnsure && !locked.SandboxImage.Valid {
		previous, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: locked.TenantID, ID: locked.LastEnsureOpID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && previous.InstanceID == locked.ID && previous.Status == OpStatusFailed &&
			(previous.Type == OpCreate || previous.Type == OpRetry || previous.Type == OpStart) &&
			previous.NodeDataOwnerOpID == previous.ID && previous.NodeDataGeneration == locked.DataGeneration &&
			previous.EnsureDispatched && !previous.NodeDataVerified && previous.NodeResult == "error" && nodeErrorCode(previous.NodeError) == ReasonNodeUnavailable {
			req.AllowCreateData = true
		}
	}
	newRebuild := current.Type == OpRebuild && locked.State == string(domain.StateRebuilding) && locked.DataGeneration > 0
	req.DataOwnerOpID = current.ID
	req.AllowCreateData = req.AllowCreateData && !req.InPlaceIdentityRepair && current.Phase == phaseEnsure &&
		(!current.EnsureDispatched || rejected || newRebuild)
	_, err = q.MarkInstanceDataDispatched(ctx, sqlc.MarkInstanceDataDispatchedParams{
		TenantID: locked.TenantID, ID: locked.ID, DataGeneration: locked.DataGeneration, DataOwnerOpID: current.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errSendOperationAborted
	}
	return err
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

func bindEnsureImage(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, req *provider.EnsureRequest) error {
	if !inst.CustomImageBuildID.Valid {
		_, err := q.LockEphemeralEnsureRuntime(ctx, sqlc.LockEphemeralEnsureRuntimeParams{
			TenantID: inst.TenantID, InstanceID: inst.ID, RuntimeVersionID: inst.RuntimeVersionID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errImageBuildIneligible
		}
		return err
	}
	if _, err := q.LockVerificationRuntime(ctx, inst.RuntimeVersionID); err != nil {
		return err
	}
	build, err := q.GetEnsureImageBuild(ctx, sqlc.GetEnsureImageBuildParams{
		TenantID: inst.TenantID, ID: inst.CustomImageBuildID.String, CustomImageID: inst.CustomImageID.String,
		RuntimeVersionID: inst.RuntimeVersionID, ImageRef: inst.Image, InstanceID: inst.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errImageBuildIneligible
	}
	if err != nil {
		return err
	}
	req.Arch = domain.PlatformArch(build.Platform)
	return nil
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
		c.evictAgentClient(inst.ID)
		return c.stopped(ctx, op, inst)
	}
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
	var seconds pgtype.Int4
	if op.StopGraceSeconds.Valid {
		seconds = op.StopGraceSeconds
	} else {
		grace := c.o.StopGrace
		if op.Type == OpHibernate && c.hibernateGrace != nil {
			var err error
			grace, err = c.hibernateGrace(ctx, inst)
			if err != nil {
				return next{}, fmt.Errorf("load hibernate grace: %w", err)
			}
		}
		if err := c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
			var err error
			seconds, err = q.PinOperationStopGrace(ctx, sqlc.PinOperationStopGraceParams{
				TenantID: op.TenantID, ID: op.ID, GraceSeconds: int32(grace / time.Second), //nolint:gosec // 配置与策略均有上限
			})
			return err
		}); err != nil {
			return next{}, fmt.Errorf("pin stop grace: %w", err)
		}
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
					return c.stoppedWithOutcome(ctx, op, inst, audit.CloudActionStop, audit.OutcomeRetryIdempotentNoop, "")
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
		if (retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure) && (inst.DataDispatched || inst.DataOwnerOpID != "") &&
			(!inst.DataDispatched || !inst.DataVerified || !op.NodeDataVerified || op.NodeDataGeneration != inst.DataGeneration ||
				op.NodeDataOwnerOpID == "" || op.NodeDataOwnerOpID != inst.DataOwnerOpID) {
			return c.retryOrFail(ctx, op, inst, retryPhase, ReasonNodeFailed, "missing or mismatched persistent data receipt, verify storage ownership before startup")
		}
		verifyDelete := retryPhase == phaseDelete || retryPhase == phaseRebuildDelete || retryPhase == phaseReclaimDelete
		if verifyDelete && inst.NodeID.Valid && inst.DataClass != domain.DataClassEphemeral && c.o.K8sModeBVerifier != nil {
			vctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			modeB, absent, err := c.o.K8sModeBVerifier(vctx, inst)
			cancel()
			if err != nil || modeB && !absent {
				return c.retryOrFail(ctx, op, inst, retryPhase, ReasonNodeFailed, "could not verify Kubernetes resource removal")
			}
		}
		c.evictAgentClient(inst.ID)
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
				if cerr := c.clearUnackedAutoStopAttempt(ctx, op.TenantID, op.ID, op.Attempts); cerr != nil {
					return next{}, cerr
				}
			} else if !isDefinitiveRejection && (inst.ActualState == "stopped" || inst.ActualState == "missing") &&
				stopAttemptDetailMatchesOp(inst.ActualDetail, op) {
				c.o.Logger.WarnContext(ctx, "ambiguous stop error reconciled via node stopped_attempt tag",
					"instance_id", inst.ID, "operation_id", op.ID, "op_type", op.Type, "node_error", op.NodeError, "actual_detail", inst.ActualDetail)
				c.evictAgentClient(inst.ID)
				return c.stoppedWithOutcome(ctx, op, inst, audit.CloudActionReconcileUnknown, audit.OutcomeReconciledAbsent, reconcileNodeStopErrorCode(op.NodeError))
			} else if (op.Type == OpRestart || op.Type == OpHibernate) && op.ActorType == "system" && !isDefinitiveRejection {
				if stopped, known, inspErr := c.providerConfirmStopped(ctx, inst); inspErr == nil && known && stopped {
					c.o.Logger.WarnContext(ctx, "ambiguous stop error reconciled via provider inspection: instance confirmed stopped",
						"instance_id", inst.ID, "operation_id", op.ID, "node_error", op.NodeError)
					c.evictAgentClient(inst.ID)
					return c.stoppedWithOutcome(ctx, op, inst, audit.CloudActionReconcileUnknown, audit.OutcomeReconciledAbsent, reconcileNodeStopErrorCode(op.NodeError))
				}
			}
		}
		return c.retryOrFail(ctx, op, inst, retryPhase, ReasonNodeFailed, op.NodeError)
	}
	if retryPhase == phaseEnsure || retryPhase == phaseSnapshotEnsure {
		expectedAttempt := nodeOpID(op, op.Attempts)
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
			c.evictAgentClient(inst.ID)
			return c.stoppedWithOutcome(ctx, op, inst, audit.CloudActionStop, audit.OutcomeSucceeded, "")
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
			holderRow, hasHolder, err := c.loadDrainHolderForOp(ctx, op)
			if err != nil {
				return next{}, fmt.Errorf("load capability drain holder on stop timeout %s: %w", op.ID, err)
			}
			if hasHolder && holderRow.UnackedStopAttempt > 0 {
				stopped, known, inspErr := c.providerConfirmStopped(ctx, inst)
				if inspErr == nil && known && stopped {
					c.o.Logger.WarnContext(ctx, "unacknowledged stop reconciled via provider inspection: instance confirmed stopped",
						"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts)
					return c.stoppedWithOutcome(ctx, op, inst, audit.CloudActionReconcileUnknown, audit.OutcomeReconciledAbsent, ReasonNodeTimeout)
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
						act, idleOK, _, _ = c.idleHibernateActivityClear(ctx, op, inst, timeNow())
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
						if terr := c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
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
							return c.recordOpCloudLifecycleAction(
								ctx, q, op, inst, audit.CloudActionStop, audit.OutcomeDispatched,
								"", nil, nil,
								nodeOpID(op, newAttempt), uint64FenceToInt64(fenceSeq), "", "",
							)
						}); terr != nil {
							return next{}, fmt.Errorf("advance await stop attempt for %s: %w", op.ID, terr)
						}
						if !advanced {
							return proceed, nil
						}
						attemptID := nodeOpID(op, newAttempt)
						stopBudget := stopDispatchBudget(c.stopTimeout(op))
						sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
						c.evictAgentClient(inst.ID)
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
						c.evictAgentClient(inst.ID)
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
		return int32(n) == op.Attempts
	}
	return int32(n) <= op.Attempts
}

func expectedNodeRunOpID(op sqlc.Operation, inst sqlc.AgentInstance) string {
	if !inst.NodeID.Valid {
		return ""
	}
	if op.EnsureDispatched {
		return op.ID
	}
	if inst.LastEnsureOpID.Valid && inst.LastEnsureOpID.String != "" {
		return inst.LastEnsureOpID.String
	}
	return ""
}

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
			holderRow, hasHolder, err := c.loadDrainHolderForOp(ctx, op)
			if err != nil {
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
					outcome, n, derr = c.deferAutoCapabilityRestart(ctx, op, inst, holderRow, false, sendPhase,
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
	err := c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
		if _, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
			TenantID: op.TenantID, ID: op.ID, Phase: retryPhase, PhaseAttempts: op.PhaseAttempts,
		}); err != nil {
			return err
		}
		if kind, ok := opPhaseCloudActionKind(op, inst, retryPhase, nil); ok && op.Attempts > 0 {
			outcome := audit.OutcomeFailed
			if code == ReasonNodeTimeout {
				outcome = audit.OutcomeUnknownPendingReconcile
			}
			return c.recordOpCloudLifecycleAction(
				ctx, q, op, inst, kind, outcome,
				"", nil, nil,
				nodeOpID(op, op.Attempts), 0, "", code,
			)
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return finished, nil
	}
	if err != nil {
		return next{}, fmt.Errorf("set phase %s of %s: %w", retryPhase, op.ID, err)
	}
	c.observePhaseCompleted(ctx, op, inst, retryPhase)
	backoff := min(time.Duration(1<<min(op.PhaseAttempts, 6))*time.Second, time.Minute)
	return waitFor(backoff), nil
}

func (c *Controller) hasUnackedAutoStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, error) {
	if (op.Type != OpRestart && op.Type != OpHibernate) || op.ActorType != "system" || inst.DesiredState != "running" || c.o.Store == nil {
		return false, nil
	}
	row, hasHolder, err := c.loadDrainHolderForOp(ctx, op)
	if err != nil {
		return false, fmt.Errorf("check unacked auto stop for %s: %w", op.ID, err)
	}
	return hasHolder && row.UnackedStopAttempt > 0, nil
}

func (c *Controller) ensured(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	c.evictAgentClient(inst.ID)
	if err := c.claimSandboxImage(ctx, inst); err != nil {
		return next{}, err
	}
	kind, hasAudit := opPhaseCloudActionKind(op, inst, phaseEnsure, nil)
	attemptID := ""
	if op.Attempts > 0 {
		attemptID = nodeOpID(op, op.Attempts)
	}
	nextPhase := phaseConfigure
	switch {
	case op.Type == OpRebuild && inst.State == string(domain.StateRebuilding):
		nextPhase = phaseRestore
	case op.Type == OpRestore && inst.State == string(domain.StateProvisioning):
		nextPhase = phaseRestore
	}
	err := c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
		if nextPhase == phaseConfigure && inst.State == string(domain.StateProvisioning) {
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateStarting),
			}); err != nil {
				return err
			}
		}
		if _, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: nextPhase}); err != nil {
			return err
		}
		if hasAudit {
			return c.recordOpCloudLifecycleAction(
				ctx, q, op, inst, kind, audit.OutcomeSucceeded,
				audit.BillingStateRunningBilled, audit.BoolPtr(true), optionalDiskBytesPtr(inst.DiskBytes),
				attemptID, 0, "", "",
			)
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return finished, nil
	}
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
	if err := c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
		return q.ClaimInstanceSandboxImage(ctx, sqlc.ClaimInstanceSandboxImageParams{TenantID: inst.TenantID, ID: inst.ID})
	}); err != nil {
		return fmt.Errorf("record sandbox image of %s: %w", inst.ID, err)
	}
	return nil
}

const (
	agentClientPoolMaxEntries = 2048
	agentClientPoolIdleTTL    = 30 * time.Second
)

type cachedPlatformCert struct {
	leaf []byte
	fp   [32]byte
}

type agentClientKey struct {
	tenantID           string
	instanceID         string
	projectID          string
	targetID           string
	hasTarget          bool
	nodeID             string
	hasNode            bool
	dataClass          string
	lastEnsureOpID     string
	hasLastEnsureOp    bool
	runtimeRunOpID     string
	hasRuntimeRunOp    bool
	tunnelCertSerial   string
	tunnelCertV1Serial string
	dataGeneration     int32
	bootEpoch          string
	sandboxImage       string
	hasSandboxImage    bool
	sandboxRuntime     string
	certFP             [32]byte
	hasGetClientCert   bool
	hasProviderFor     bool
	hasPlatformCA      bool
}

type agentClientEntry struct {
	key      agentClientKey
	client   *runtimeagent.Client
	lastUsed time.Time
	elem     *list.Element
}

type agentClientPool struct {
	mu         sync.Mutex
	byKey      map[agentClientKey]*agentClientEntry
	byInst     map[string]*agentClientEntry
	lru        list.List
	maxEntries int
	idleTTL    time.Duration
	certCache  atomic.Pointer[cachedPlatformCert]
}

var emptyAgentCertReqInfo tls.CertificateRequestInfo

func (p *agentClientPool) certFingerprint(getCert func(*tls.CertificateRequestInfo) (*tls.Certificate, error), staticCert tls.Certificate) ([32]byte, bool) {
	var leaf []byte
	if getCert != nil {
		cert, err := getCert(&emptyAgentCertReqInfo)
		if err != nil || cert == nil || len(cert.Certificate) == 0 || len(cert.Certificate[0]) == 0 {
			return [32]byte{}, false
		}
		leaf = cert.Certificate[0]
	} else if len(staticCert.Certificate) > 0 && len(staticCert.Certificate[0]) > 0 {
		leaf = staticCert.Certificate[0]
	} else {
		return [32]byte{}, true
	}
	if cached := p.certCache.Load(); cached != nil && bytes.Equal(leaf, cached.leaf) {
		return cached.fp, true
	}
	sum := sha256.Sum256(leaf)
	p.certCache.Store(&cachedPlatformCert{
		leaf: bytes.Clone(leaf),
		fp:   sum,
	})
	return sum, true
}

func (p *agentClientPool) removeLocked(entry *agentClientEntry) {
	if entry == nil {
		return
	}
	if p.byKey[entry.key] == entry {
		delete(p.byKey, entry.key)
	}
	if p.byInst[entry.key.instanceID] == entry {
		delete(p.byInst, entry.key.instanceID)
	}
	if entry.elem != nil {
		p.lru.Remove(entry.elem)
		entry.elem = nil
	}
}

func (p *agentClientPool) getOrCreate(key agentClientKey, create func() *runtimeagent.Client) *runtimeagent.Client {
	now := timeNow()
	var toClose []*runtimeagent.Client

	p.mu.Lock()
	maxEntries := p.maxEntries
	if maxEntries <= 0 {
		maxEntries = agentClientPoolMaxEntries
	}
	idleTTL := p.idleTTL
	if idleTTL <= 0 {
		idleTTL = agentClientPoolIdleTTL
	}
	if p.byKey == nil {
		p.byKey = make(map[agentClientKey]*agentClientEntry)
		p.byInst = make(map[string]*agentClientEntry)
	}
	if entry, ok := p.byKey[key]; ok {
		if now.Sub(entry.lastUsed) < idleTTL {
			entry.lastUsed = now
			p.lru.MoveToFront(entry.elem)
			client := entry.client
			for len(toClose) < 4 {
				back := p.lru.Back()
				if back == nil || back == entry.elem {
					break
				}
				old := back.Value.(*agentClientEntry)
				if now.Sub(old.lastUsed) < idleTTL {
					break
				}
				p.removeLocked(old)
				toClose = append(toClose, old.client)
			}
			p.mu.Unlock()
			for _, stale := range toClose {
				stale.Close()
			}
			return client
		}
		p.removeLocked(entry)
		toClose = append(toClose, entry.client)
	}
	for back := p.lru.Back(); back != nil; back = p.lru.Back() {
		old := back.Value.(*agentClientEntry)
		if now.Sub(old.lastUsed) < idleTTL {
			break
		}
		p.removeLocked(old)
		toClose = append(toClose, old.client)
	}
	if prev, ok := p.byInst[key.instanceID]; ok {
		p.removeLocked(prev)
		toClose = append(toClose, prev.client)
	}
	for p.lru.Len() >= maxEntries {
		back := p.lru.Back()
		if back == nil {
			break
		}
		old := back.Value.(*agentClientEntry)
		p.removeLocked(old)
		toClose = append(toClose, old.client)
	}
	client := create()
	entry := &agentClientEntry{
		key:      key,
		client:   client,
		lastUsed: now,
	}
	entry.elem = p.lru.PushFront(entry)
	p.byKey[key] = entry
	p.byInst[key.instanceID] = entry
	p.mu.Unlock()

	for _, stale := range toClose {
		stale.Close()
	}
	return client
}

func (p *agentClientPool) evictInstance(instanceID string) {
	if instanceID == "" {
		return
	}
	p.mu.Lock()
	entry := p.byInst[instanceID]
	if entry != nil {
		p.removeLocked(entry)
	}
	p.mu.Unlock()
	if entry != nil {
		entry.client.Close()
	}
}

func (p *agentClientPool) closeAll() {
	p.mu.Lock()
	if len(p.byKey) == 0 {
		p.mu.Unlock()
		return
	}
	toClose := make([]*runtimeagent.Client, 0, len(p.byKey))
	for _, entry := range p.byKey {
		entry.elem = nil
		toClose = append(toClose, entry.client)
	}
	clear(p.byKey)
	clear(p.byInst)
	p.lru.Init()
	p.mu.Unlock()

	for _, client := range toClose {
		client.Close()
	}
}

func (c *Controller) evictAgentClient(instanceID string) {
	if c == nil {
		return
	}
	c.agentClients.evictInstance(instanceID)
}

func (c *Controller) agent(inst sqlc.AgentInstance) *runtimeagent.Client {
	dialInst := sqlc.AgentInstance{
		ID:        inst.ID,
		TenantID:  inst.TenantID,
		ProjectID: inst.ProjectID,
		TargetID:  inst.TargetID,
		NodeID:    inst.NodeID,
		DataClass: inst.DataClass,
	}
	ref := instanceRef(dialInst)
	newClient := func(reuse bool) *runtimeagent.Client {
		return &runtimeagent.Client{
			Cert:                 c.o.PlatformCert,
			GetClientCertificate: c.o.GetPlatformClientCert,
			ReuseConnections:     reuse,
			Dial: func(ctx context.Context) (net.Conn, error) {
				return c.providerFor(ctx, dialInst).Dial(ctx, ref, runtimeagent.ControlPort)
			},
		}
	}
	if inst.ID == "" {
		return newClient(false)
	}
	certFP, certOK := c.agentClients.certFingerprint(c.o.GetPlatformClientCert, c.o.PlatformCert)
	if !certOK {
		c.evictAgentClient(inst.ID)
		return newClient(false)
	}
	key := agentClientKey{
		tenantID:           inst.TenantID,
		instanceID:         inst.ID,
		projectID:          inst.ProjectID,
		targetID:           inst.TargetID.String,
		hasTarget:          inst.TargetID.Valid,
		nodeID:             inst.NodeID.String,
		hasNode:            inst.NodeID.Valid,
		dataClass:          inst.DataClass,
		lastEnsureOpID:     inst.LastEnsureOpID.String,
		hasLastEnsureOp:    inst.LastEnsureOpID.Valid,
		runtimeRunOpID:     inst.RuntimeRunOpID.String,
		hasRuntimeRunOp:    inst.RuntimeRunOpID.Valid,
		tunnelCertSerial:   inst.TunnelCertSerial,
		tunnelCertV1Serial: inst.TunnelCertV1Serial,
		dataGeneration:     inst.DataGeneration,
		bootEpoch:          inst.T3MigrationBootEpoch,
		sandboxImage:       inst.SandboxImage.String,
		hasSandboxImage:    inst.SandboxImage.Valid,
		sandboxRuntime:     inst.SandboxRuntime,
		certFP:             certFP,
		hasGetClientCert:   c.o.GetPlatformClientCert != nil,
		hasProviderFor:     c.o.ProviderFor != nil,
		hasPlatformCA:      c.o.PlatformCAPEM != "",
	}
	return c.agentClients.getOrCreate(key, func() *runtimeagent.Client {
		return newClient(true)
	})
}
