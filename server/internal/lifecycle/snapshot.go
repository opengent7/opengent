package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/snapshot"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	phaseDrainBeforeSnapshot  = "drain_before_snapshot"
	phaseSnapshotEnsure       = "snapshot_ensure"
	phaseAwaitSnapshotEnsure  = "await_snapshot_ensure"
	phaseSnapshotUpload       = "snapshot_upload"
	phaseAwaitSnapshot        = "await_snapshot"
	phaseSnapshotResume       = "snapshot_resume"
	phaseRebuildDelete        = "rebuild_delete"
	phaseAwaitRebuildDelete   = "await_rebuild_delete"
	phaseRestore              = "restore"
	phaseAwaitRestore         = "await_restore"
	phaseReclaimDelete        = "reclaim_delete"
	phaseAwaitReclaimDelete   = "await_reclaim_delete"
	snapshotJobPollInterval   = 2 * time.Second
	snapshotAgentCallTimeout  = 30 * time.Second
	snapshotStatusCallTimeout = 15 * time.Second
)

const (
	ReasonSnapshotFailed = "SNAPSHOT_FAILED"
	ReasonRestoreFailed  = "RESTORE_FAILED"
)

const snapshotTimeout = runtimeagent.SnapshotJobTimeout + 10*time.Minute

const presignTTL = runtimeagent.SnapshotJobTimeout + 30*time.Minute

type SnapshotStorage interface {
	UploadURLs(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration) ([]string, error)
	DownloadURLs(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration) ([]string, error)
	PresignKeys(ctx context.Context, tenantID string, keys []string, put bool, ttl time.Duration) ([]string, error)
	DeleteKeys(ctx context.Context, tenantID string, keys []string) error
	ListKeys(ctx context.Context, tenantID, prefix string) ([]string, error)
	WrapKey(tenantID, id string, key []byte) ([]byte, error)
	UnwrapKey(tenantID, id string, wrapped []byte) ([]byte, error)
}

func SegmentPlan(diskBytes int64) (segmentSize, count int) {
	budget := max(diskBytes+diskBytes/4, 1<<30)
	size := int64(snapshot.DefaultSegmentSize)
	for budget/size > 4000 {
		size *= 2
	}
	return int(size), int(budget/size) + 2 //nolint:gosec // 已限制在约 4000 以内
}

func snapshotResumeState(op sqlc.Operation, inst sqlc.AgentInstance) domain.InstanceState {
	if inst.DesiredState == "stopped" {
		return domain.StateStopped
	}
	switch op.ResumeState {
	case string(domain.StateHibernated):
		return domain.StateHibernated
	case string(domain.StateRunning):
		if inst.DesiredState == "hibernated" {
			return domain.StateHibernated
		}
	}
	return domain.StateStopped
}

func snapshotCapturePhase(phase string) bool {
	switch phase {
	case phaseDrainBeforeSnapshot, phaseSnapshotEnsure, phaseAwaitSnapshotEnsure, phaseSnapshotUpload, phaseAwaitSnapshot:
		return true
	}
	return false
}

func (c *Controller) beginSnapshotCapture(ctx context.Context, op sqlc.Operation) (next, error) {
	if op.ResumeState == string(domain.StateRunning) {
		return c.setPhase(ctx, op, phaseDrainBeforeSnapshot, 0)
	}
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		if c.egress != nil && c.queue != nil {
			if err := c.queue.EnqueueEgressSync(ctx, tx); err != nil {
				return err
			}
		}
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
			TenantID: op.TenantID, ID: op.ID, Phase: phaseSnapshotEnsure, PhaseAttempts: 0,
		})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("set phase %s of %s: %w", phaseSnapshotEnsure, op.ID, err)
	}
	return proceed, nil
}

func (c *Controller) drainBeforeSnapshot(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if op.Type == OpSnapshot && op.ActorType == "system" {
		outcome, n, err := c.verifyIdleSnapshotBeforeCapture(ctx, op, inst, phaseDrainBeforeSnapshot)
		if err != nil || outcome == autoRestartVerifyDeferred || outcome == autoRestartVerifyRetry {
			return n, err
		}
		if outcome == autoRestartVerifyReady || outcome == autoRestartVerifyReadyIdle {
			return c.setPhase(ctx, op, phaseSnapshotUpload, 0)
		}
	}
	c.drainRuntime(ctx, op, inst)
	return c.setPhase(ctx, op, phaseSnapshotUpload, 0)
}

func (c *Controller) snapshotEnsured(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if err := c.claimSandboxImage(ctx, inst); err != nil {
		return next{}, err
	}
	attemptID := ""
	if op.Attempts > 0 {
		attemptID = nodeOpID(op, op.Attempts)
	}
	err := c.scope(ctx, op.TenantID, func(q *sqlc.Queries) error {
		if _, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
			TenantID: op.TenantID, ID: op.ID, Phase: phaseSnapshotUpload, PhaseAttempts: 0,
		}); err != nil {
			return err
		}
		return c.recordOpCloudLifecycleAction(
			ctx, q, op, inst, audit.CloudActionStart, audit.OutcomeSucceeded,
			audit.BillingStateRunningBilled, audit.BoolPtr(true), optionalDiskBytesPtr(inst.DiskBytes),
			attemptID, 0, "", "",
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return finished, nil
	}
	if err != nil {
		return next{}, fmt.Errorf("set phase %s of %s: %w", phaseSnapshotUpload, op.ID, err)
	}
	c.observePhaseCompleted(ctx, op, inst, phaseSnapshotUpload)
	return proceed, nil
}

func (c *Controller) loadSnapshot(ctx context.Context, tenantID, id string) (sqlc.Snapshot, error) {
	var snap sqlc.Snapshot
	err := c.tx(ctx, tenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		snap, err = q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: tenantID, ID: id})
		return err
	})
	return snap, err
}

func (c *Controller) syncInstanceEgressNow(ctx context.Context, inst sqlc.AgentInstance) {
	if c.egress == nil {
		return
	}
	if inst.NodeID.Valid && inst.NodeID.String != "" {
		if ns, ok := c.egress.(NodeEgressSyncer); ok {
			ectx, ecancel := context.WithTimeout(ctx, 3*time.Second)
			if serr := ns.SyncNodeEgressNow(ectx, inst.NodeID.String, timeNow()); serr != nil && c.o.Logger != nil {
				c.o.Logger.WarnContext(ctx, "pre-snapshot node egress sync failed; continuing best-effort",
					"instance_id", inst.ID, "node_id", inst.NodeID.String, "error", serr)
			}
			ecancel()
		}
		return
	}
	tunneled := inst.TunnelCertSerial != ""
	if !tunneled {
		if p := c.providerFor(ctx, inst); p != nil {
			tunneled = p.Capabilities().Access == provider.AccessInstanceTunnel
		}
	}
	if tunneled {
		if ts, ok := c.egress.(TunnelInstanceEgressSyncer); ok {
			ectx, ecancel := context.WithTimeout(ctx, 10*time.Second)
			if serr := ts.SyncTunnelInstanceEgressNow(ectx, inst.TenantID, inst.ProjectID, inst.ID, timeNow()); serr != nil && c.o.Logger != nil {
				c.o.Logger.WarnContext(ctx, "pre-snapshot tunnel egress sync failed; continuing best-effort",
					"instance_id", inst.ID, "error", serr)
			}
			ecancel()
		}
	}
}

func (c *Controller) startSnapshotUpload(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if c.o.Snapshots == nil {
		return c.snapshotFailed(ctx, op, inst, "object storage is not configured")
	}
	if !op.SnapshotID.Valid {
		return c.snapshotFailed(ctx, op, inst, "the operation has no snapshot")
	}
	snap, err := c.loadSnapshot(ctx, op.TenantID, op.SnapshotID.String)
	if errors.Is(err, pgx.ErrNoRows) {
		return c.snapshotFailed(ctx, op, inst, "the snapshot was deleted")
	}
	if err != nil {
		return next{}, fmt.Errorf("load snapshot %s: %w", op.SnapshotID.String, err)
	}
	idleSnapshotTracked := false
	if op.Type == OpSnapshot && op.ActorType == "system" && op.ResumeState == string(domain.StateRunning) {
		switch snap.Status {
		case "pending":
			outcome, n, verr := c.verifyIdleSnapshotBeforeCapture(ctx, op, inst, phaseSnapshotUpload)
			if verr != nil || outcome == autoRestartVerifyDeferred || outcome == autoRestartVerifyRetry {
				return n, verr
			}
			idleSnapshotTracked = outcome == autoRestartVerifyReadyIdle
		case "uploading":
			sctx, scancel := context.WithTimeout(ctx, snapshotStatusCallTimeout)
			st, serr := c.agent(inst).SnapshotStatus(sctx)
			scancel()
			if serr == nil && st.SnapshotID == snap.ID &&
				(st.State == runtimeagent.JobRunning || st.State == runtimeagent.JobSucceeded) {
				return c.setPhase(ctx, op, phaseAwaitSnapshot, op.PhaseAttempts)
			}
			outcome, n, verr := c.verifyIdleSnapshotBeforeCapture(ctx, op, inst, phaseSnapshotUpload)
			if verr != nil || outcome == autoRestartVerifyDeferred || outcome == autoRestartVerifyRetry {
				return n, verr
			}
			idleSnapshotTracked = outcome == autoRestartVerifyReadyIdle
		}
	}
	format := int(snap.FormatVersion)
	if format != snapshot.FormatV2 {
		if format, err = c.snapshotFormat(ctx, inst); err != nil {
			c.o.Logger.DebugContext(ctx, "runtime agent not reachable yet", "instance_id", inst.ID, "error", err)
			return c.retryAgentCall(ctx, op, inst, "the runtime agent did not answer in time")
		}
	}
	if format == snapshot.FormatV2 {
		updated, started, aborted, err := c.beginSnapshotUploadTx(ctx, op, inst, snap, nil, idleSnapshotTracked)
		if err != nil {
			return next{}, fmt.Errorf("start snapshot upload %s: %w", snap.ID, err)
		}
		if aborted {
			return finished, nil
		}
		if !started {
			return c.snapshotFailed(ctx, op, inst, "the snapshot is no longer pending")
		}
		return c.startSnapshotUploadV2(ctx, op, inst, updated, idleSnapshotTracked)
	}
	wrapped := snap.WrappedKey
	if wrapped == nil {
		key, err := snapshot.NewKey()
		if err != nil {
			return next{}, err
		}
		if wrapped, err = c.o.Snapshots.WrapKey(snap.TenantID, snap.ID, key); err != nil {
			return c.snapshotFailed(ctx, op, inst, "the snapshot key could not be sealed")
		}
	}
	updated, started, aborted, err := c.beginSnapshotUploadTx(ctx, op, inst, snap, wrapped, idleSnapshotTracked)
	if err != nil {
		return next{}, fmt.Errorf("start snapshot upload %s: %w", snap.ID, err)
	}
	if aborted {
		return finished, nil
	}
	if !started {
		return c.snapshotFailed(ctx, op, inst, "the snapshot is no longer pending")
	}
	snap = updated
	key, err := c.o.Snapshots.UnwrapKey(snap.TenantID, snap.ID, snap.WrappedKey)
	if err != nil {
		return c.snapshotFailed(ctx, op, inst, "the snapshot key could not be opened")
	}
	segSize, count := SegmentPlan(inst.DiskBytes)
	urls, err := c.o.Snapshots.UploadURLs(ctx, snap.TenantID, snap.ObjectKey, count, presignTTL)
	if err != nil {
		c.o.Logger.WarnContext(ctx, "presign snapshot upload", "instance_id", inst.ID, "snapshot_id", snap.ID, "error", err)
		return c.retryAgentCall(ctx, op, inst, "object storage could not sign the upload")
	}
	return c.dispatchSnapshotUpload(ctx, op, inst, snap.ID, runtimeagent.SnapshotRequest{
		SnapshotID: snap.ID, Key: key, SegmentSize: segSize, URLs: urls,
	}, idleSnapshotTracked)
}

func (c *Controller) beginSnapshotUploadTx(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance,
	snap sqlc.Snapshot, wrapped []byte, idleSnapshotTracked bool,
) (updated sqlc.Snapshot, started, aborted bool, err error) {
	updated = snap
	started = true
	err = c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		started = true
		aborted = false
		if idleSnapshotTracked {
			if _, lerr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: op.TenantID, ID: inst.ID}); lerr != nil {
				if errors.Is(lerr, pgx.ErrNoRows) {
					aborted = true
					return nil
				}
				return lerr
			}
			curOp, lerr := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
			if errors.Is(lerr, pgx.ErrNoRows) || (lerr == nil && (curOp.Status == OpStatusSucceeded || curOp.Status == OpStatusFailed)) {
				aborted = true
				return nil
			}
			if lerr != nil {
				return lerr
			}
			if _, herr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
				TenantID: op.TenantID, RestartOpID: op.ID,
			}); errors.Is(herr, pgx.ErrNoRows) {
				aborted = true
				return nil
			} else if herr != nil {
				return herr
			}
		}
		row, serr := q.StartSnapshotUpload(ctx, sqlc.StartSnapshotUploadParams{TenantID: snap.TenantID, ID: snap.ID, WrappedKey: wrapped})
		if errors.Is(serr, pgx.ErrNoRows) {
			started = false
			return nil
		}
		updated = row
		return serr
	})
	return updated, started, aborted, err
}

func (c *Controller) dispatchSnapshotUpload(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance,
	snapID string, req runtimeagent.SnapshotRequest, idleSnapshotTracked bool,
) (next, error) {
	c.syncInstanceEgressNow(ctx, inst)
	if idleSnapshotTracked {
		aborted, cerr := c.commitIdleSnapshotDispatch(ctx, op, inst, snapID)
		if cerr != nil {
			return next{}, cerr
		}
		if aborted {
			return finished, nil
		}
	}
	actx, cancel := context.WithTimeout(ctx, snapshotAgentCallTimeout)
	err := c.agent(inst).StartSnapshot(actx, req)
	cancel()
	if err != nil {
		if permanentAgentError(err) {
			return c.snapshotFailed(ctx, op, inst, "the runtime agent rejected the snapshot: "+err.Error())
		}
		c.o.Logger.DebugContext(ctx, "runtime agent did not accept the snapshot yet", "instance_id", inst.ID, "error", err)
		return c.retryAgentCall(ctx, op, inst, "the runtime agent did not accept the snapshot in time")
	}
	if idleSnapshotTracked {
		return proceed, nil
	}
	return c.setPhase(ctx, op, phaseAwaitSnapshot, op.PhaseAttempts)
}

func (c *Controller) commitIdleSnapshotDispatch(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, snapID string) (bool, error) {
	aborted := false
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		aborted = false
		if _, lerr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: op.TenantID, ID: inst.ID}); lerr != nil {
			if errors.Is(lerr, pgx.ErrNoRows) {
				aborted = true
				return nil
			}
			return lerr
		}
		curOp, lerr := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
		if errors.Is(lerr, pgx.ErrNoRows) || (lerr == nil && (curOp.Status == OpStatusSucceeded || curOp.Status == OpStatusFailed || curOp.Phase != phaseSnapshotUpload)) {
			aborted = true
			return nil
		}
		if lerr != nil {
			return lerr
		}
		if _, herr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
			TenantID: op.TenantID, RestartOpID: op.ID,
		}); errors.Is(herr, pgx.ErrNoRows) {
			aborted = true
			return nil
		} else if herr != nil {
			return herr
		}
		if _, serr := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: op.TenantID, ID: snapID}); errors.Is(serr, pgx.ErrNoRows) {
			aborted = true
			return nil
		} else if serr != nil {
			return serr
		}
		if _, perr := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
			TenantID: op.TenantID, ID: op.ID, Phase: phaseAwaitSnapshot, PhaseAttempts: op.PhaseAttempts,
		}); errors.Is(perr, pgx.ErrNoRows) {
			aborted = true
			return nil
		} else if perr != nil {
			return perr
		}
		return nil
	})
	return aborted, err
}

func (c *Controller) retryAgentCall(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, msg string) (next, error) {
	if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
		if op.Phase == phaseRestore {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, msg)
		}
		return c.snapshotFailed(ctx, op, inst, msg)
	}
	return waitFor(2 * c.o.PollInterval), nil
}

func permanentAgentError(err error) bool {
	var se *runtimeagent.StatusError
	return errors.As(err, &se) && (se.Code == http.StatusBadRequest || se.Code == http.StatusNotImplemented)
}

func (c *Controller) jobLost(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, startPhase, msg string) (next, error) {
	if int(op.PhaseAttempts)+1 >= c.o.MaxAttempts {
		if startPhase == phaseRestore {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, msg)
		}
		return c.snapshotFailed(ctx, op, inst, msg)
	}
	return c.setPhase(ctx, op, startPhase, op.PhaseAttempts+1)
}

func (c *Controller) awaitSnapshot(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	sctx, cancel := context.WithTimeout(ctx, snapshotStatusCallTimeout)
	st, err := c.agent(inst).SnapshotStatus(sctx)
	cancel()
	switch {
	case errors.Is(err, runtimeagent.ErrNoJob) || (err == nil && st.SnapshotID != op.SnapshotID.String):
		return c.jobLost(ctx, op, inst, phaseSnapshotUpload, "the runtime agent lost the snapshot job")
	case err != nil || st.State == runtimeagent.JobRunning:
		if timeNow().Sub(op.PhaseStartedAt.Time) > snapshotTimeout {
			return c.snapshotFailed(ctx, op, inst, "the snapshot did not finish in time")
		}
		if err != nil {
			c.o.Logger.DebugContext(ctx, "snapshot status", "instance_id", inst.ID, "error", err)
		}
		return waitFor(max(snapshotJobPollInterval, c.o.PollInterval)), nil
	case st.State == runtimeagent.JobFailed:
		return c.snapshotFailed(ctx, op, inst, st.Error)
	case st.State != runtimeagent.JobSucceeded:
		return c.snapshotFailed(ctx, op, inst, "the runtime agent returned an invalid snapshot status")
	}
	nextPhase := phaseSnapshotResume
	switch op.Type {
	case OpRebuild:
		nextPhase = phaseRebuildDelete
	case OpReclaim:
		nextPhase = phaseReclaimDelete
	}
	snap, err := c.loadSnapshot(ctx, op.TenantID, op.SnapshotID.String)
	if errors.Is(err, pgx.ErrNoRows) {
		return c.snapshotFailed(ctx, op, inst, "the snapshot was deleted")
	}
	if err != nil {
		return next{}, fmt.Errorf("load snapshot %s: %w", op.SnapshotID.String, err)
	}
	err = c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		if snap.FormatVersion == snapshot.FormatV2 {
			if err := completeSnapshotV2(ctx, q, inst, snap, st); err != nil {
				return err
			}
		} else if _, err := q.CompleteSnapshot(ctx, sqlc.CompleteSnapshotParams{
			TenantID: op.TenantID, ID: op.SnapshotID.String, SizeBytes: st.Bytes,
			Segments: int32(min(st.Segments, 1<<30)), //nolint:gosec // 已限制范围
		}); err != nil {
			return err
		}
		if op.Type == OpRebuild {
			if err := PinRecovery(ctx, q, inst, restoreSnapshotID(op), op.SnapshotID); err != nil {
				return err
			}
		}
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: nextPhase})
		return err
	})
	if errors.Is(err, errSnapshotResult) || errors.Is(err, domain.ErrInvalidState) {
		return c.snapshotFailed(ctx, op, inst, err.Error())
	}
	if err != nil {
		return next{}, fmt.Errorf("complete snapshot %s: %w", op.SnapshotID.String, err)
	}
	c.o.Logger.InfoContext(ctx, "snapshot available", "instance_id", inst.ID, "operation_id", op.ID,
		"snapshot_id", op.SnapshotID.String, "bytes", st.Bytes, "segments", st.Segments)
	return proceed, nil
}

func (c *Controller) snapshotFailed(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, msg string) (next, error) {
	if msg == "" {
		msg = "the snapshot failed"
	}
	c.o.Logger.WarnContext(ctx, "snapshot failed", "instance_id", inst.ID, "operation_id", op.ID,
		"snapshot_id", op.SnapshotID.String, "message", msg)
	if op.Type != OpSnapshot && op.Type != OpReclaim {
		return c.fail(ctx, op, inst, ReasonSnapshotFailed, msg)
	}
	alreadyFinished := false
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		alreadyFinished = false
		if _, lerr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: op.TenantID, ID: inst.ID}); lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
			return lerr
		}
		curOp, lerr := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
		if errors.Is(lerr, pgx.ErrNoRows) || (lerr == nil && (curOp.Status == OpStatusSucceeded || curOp.Status == OpStatusFailed)) {
			alreadyFinished = true
			return nil
		}
		if lerr != nil {
			return lerr
		}
		if op.SnapshotID.Valid {
			if _, err := q.FailSnapshotCAS(ctx, sqlc.FailSnapshotCASParams{TenantID: op.TenantID, ID: op.SnapshotID.String, Error: msg}); err != nil {
				return err
			}
		}
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseSnapshotResume})
		if errors.Is(err, pgx.ErrNoRows) {
			alreadyFinished = true
			return nil
		}
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("record failed snapshot of %s: %w", inst.ID, err)
	}
	if alreadyFinished {
		return finished, nil
	}
	return proceed, nil
}

func (c *Controller) resumeAfterSnapshot(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	switch {
	case !c.placed(ctx, inst):
		return c.stopped(ctx, op, inst)
	case op.ResumeState == string(domain.StateRunning) && inst.DesiredState == "running":
		return c.setPhase(ctx, op, phaseConfigure, 0)
	}
	return c.setPhase(ctx, op, phaseStop, 0)
}

func snapshotOutcome(ctx context.Context, q *sqlc.Queries, op sqlc.Operation) (status, code, msg string, err error) {
	switch op.Type {
	case OpSnapshot:
	case OpReclaim:
		msg := "the reclaim did not complete"
		if op.SnapshotID.Valid {
			if snap, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: op.TenantID, ID: op.SnapshotID.String}); err == nil && snap.Error != "" {
				msg = snap.Error
			}
		}
		return OpStatusFailed, ReasonSnapshotFailed, msg, nil
	default:
		return OpStatusSucceeded, "", "", nil
	}
	if !op.SnapshotID.Valid {
		return OpStatusFailed, ReasonSnapshotFailed, "the snapshot was deleted", nil
	}
	snap, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: op.TenantID, ID: op.SnapshotID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return OpStatusFailed, ReasonSnapshotFailed, "the snapshot was deleted", nil
	}
	if err != nil {
		return "", "", "", err
	}
	if snap.Status == "available" {
		return OpStatusSucceeded, "", "", nil
	}
	if snap.Status == "pending" || snap.Status == "uploading" {
		if _, err := q.FailSnapshotCAS(ctx, sqlc.FailSnapshotCASParams{TenantID: op.TenantID, ID: snap.ID, Error: "the snapshot did not complete"}); err != nil {
			return "", "", "", err
		}
		snap.Error = "the snapshot did not complete"
	}
	return OpStatusFailed, ReasonSnapshotFailed, snap.Error, nil
}

func (c *Controller) sendRebuildDelete(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if err := c.protectRecovery(ctx, op, inst); err != nil {
		if errors.Is(err, domain.ErrInvalidState) {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, err.Error())
		}
		return next{}, fmt.Errorf("protect rebuild source: %w", err)
	}
	if !c.placed(ctx, inst) || op.ResumeState == string(domain.StateUnavailable) {
		c.o.Logger.WarnContext(ctx, "rebuilding without deleting the old instance resources", "instance_id", inst.ID,
			"operation_id", op.ID, "node_id", inst.NodeID.String)
		return c.rebuildDeleted(ctx, op, inst)
	}
	keep, err := c.rebuildMustKeepData(ctx, op, inst)
	if err != nil {
		return next{}, err
	}
	sendPhase, awaitPhase := phaseRebuildDelete, phaseAwaitRebuildDelete
	if keep {
		sendPhase, awaitPhase = phaseRebuildKeepDelete, phaseAwaitRebuildKeepDelete
	}
	return c.send(ctx, op, inst, sendPhase, awaitPhase, func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error {
		return p.Delete(ctx, provider.DeleteRequest{AttemptID: attemptID, Instance: instanceRef(inst), Rebuild: true, KeepData: keep, FenceSeq: fenceSeq})
	})
}

var errStaleRecoveryTransition = errors.New("recovery operation has already moved on")

func transitionRecoveryData(ctx context.Context, q *sqlc.Queries, op sqlc.Operation, inst sqlc.AgentInstance, advance bool) (sqlc.AgentInstance, error) {
	cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
	if err != nil {
		return sqlc.AgentInstance{}, err
	}
	active, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
	if err != nil {
		return sqlc.AgentInstance{}, err
	}
	if active.InstanceID != cur.ID || active.Type != op.Type || active.Phase != op.Phase || active.Attempts != op.Attempts ||
		(active.Status != OpStatusRunning && active.Status != OpStatusPending) || active.CancelRequestedAt.Valid || active.WithdrawReason != "" ||
		active.SnapshotID != op.SnapshotID || active.RestoreSnapshotID != op.RestoreSnapshotID || active.RebuildTargetID != op.RebuildTargetID ||
		cur.State != inst.State || cur.NodeID != inst.NodeID || cur.TargetID != inst.TargetID || cur.DataClass != inst.DataClass ||
		cur.DataGeneration != inst.DataGeneration || cur.DataOwnerOpID != inst.DataOwnerOpID || cur.DataDispatched != inst.DataDispatched {
		return sqlc.AgentInstance{}, errStaleRecoveryTransition
	}
	if (active.Phase == phaseAwaitRebuildDelete || active.Phase == phaseAwaitRebuildKeepDelete || active.Phase == phaseAwaitReclaimDelete) && active.NodeResult != "ok" {
		return sqlc.AgentInstance{}, errStaleRecoveryTransition
	}
	if !advance {
		return cur, nil
	}
	return q.AdvanceInstanceDataGeneration(ctx, sqlc.AdvanceInstanceDataGenerationParams{TenantID: cur.TenantID, ID: cur.ID})
}

func (c *Controller) needsFreshNodeData(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) bool {
	if domain.IsEphemeral(inst.DataClass) {
		return false
	}
	if op.Type == OpRestore && (op.ResumeState != string(domain.StateArchived) || (inst.DataGeneration > 0 && !inst.DataDispatched)) {
		return false
	}
	return inst.NodeID.Valid || inst.DataDispatched || c.providerFor(ctx, inst).Capabilities().Nodes
}

func (c *Controller) rebuildDeleted(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	advance := c.needsFreshNodeData(ctx, op, inst)
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := transitionRecoveryData(ctx, q, op, inst, advance); err != nil {
			return err
		}
		if err := q.ClearInstancePlacement(ctx, sqlc.ClearInstancePlacementParams{
			TenantID: inst.TenantID, ID: inst.ID, TargetID: op.RebuildTargetID,
		}); err != nil {
			return err
		}
		if _, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseSchedule}); err != nil {
			return err
		}
		if op.Phase == phaseAwaitRebuildDelete {
			attemptID := ""
			if op.Attempts > 0 {
				attemptID = nodeOpID(op, op.Attempts)
			}
			return c.recordOpCloudLifecycleAction(
				ctx, q, op, inst, audit.CloudActionPurgeVolumes, audit.OutcomeSucceeded,
				audit.BillingStateDeletedVerified, audit.BoolPtr(false), audit.Int64Ptr(0),
				attemptID, 0, "", "",
			)
		}
		return nil
	})
	if errors.Is(err, errStaleRecoveryTransition) {
		return finished, nil
	}
	if err != nil {
		return next{}, fmt.Errorf("clear placement of %s: %w", inst.ID, err)
	}
	return proceed, nil
}

func (c *Controller) beginReclaim(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	placed := c.placed(ctx, inst)
	switch {
	case op.SnapshotID.Valid && !placed:
		return c.snapshotFailed(ctx, op, inst, "the node holding this instance has been removed")
	case op.SnapshotID.Valid:
		return c.beginSnapshotCapture(ctx, op)
	case !placed:
		return c.reclaimDeleted(ctx, op, inst)
	}
	return c.setPhase(ctx, op, phaseReclaimDelete, 0)
}

func (c *Controller) sendReclaimDelete(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if !c.placed(ctx, inst) {
		return c.reclaimDeleted(ctx, op, inst)
	}
	return c.send(ctx, op, inst, phaseReclaimDelete, phaseAwaitReclaimDelete, func(ctx context.Context, p Provider, attemptID string, fenceSeq uint64) error {
		return p.Delete(ctx, provider.DeleteRequest{AttemptID: attemptID, Instance: instanceRef(inst), FenceSeq: fenceSeq})
	})
}

func (c *Controller) reclaimDeleted(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if !op.SnapshotID.Valid {
		return c.purged(ctx, op, inst)
	}
	advance := c.needsFreshNodeData(ctx, op, inst)
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := transitionRecoveryData(ctx, q, op, inst, advance); err != nil {
			return err
		}
		if _, err := q.ArchiveInstance(ctx, sqlc.ArchiveInstanceParams{TenantID: inst.TenantID, ID: inst.ID, SnapshotID: op.SnapshotID}); err != nil {
			return err
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{TenantID: op.TenantID, ID: op.ID, Status: OpStatusSucceeded}); err != nil {
			return err
		}
		outcome := audit.OutcomeSucceeded
		attemptID := ""
		if op.Attempts > 0 {
			attemptID = nodeOpID(op, op.Attempts)
		} else {
			outcome = audit.OutcomeRetryIdempotentNoop
		}
		return c.recordOpCloudLifecycleAction(
			ctx, q, op, inst, audit.CloudActionPurgeVolumes, outcome,
			audit.BillingStateDeletedVerified, audit.BoolPtr(false), audit.Int64Ptr(0),
			attemptID, 0, "", "",
		)
	})
	if errors.Is(err, errStaleRecoveryTransition) {
		return finished, nil
	}
	if err != nil {
		return next{}, fmt.Errorf("archive instance %s: %w", inst.ID, err)
	}
	c.o.Logger.InfoContext(ctx, "instance archived", "instance_id", inst.ID, "operation_id", op.ID, "snapshot_id", op.SnapshotID.String)
	return finished, nil
}

func restoreSnapshotID(op sqlc.Operation) string {
	if op.RestoreSnapshotID.Valid {
		return op.RestoreSnapshotID.String
	}
	return op.SnapshotID.String
}

func (c *Controller) startRestore(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	id := restoreSnapshotID(op)
	if id == "" {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the operation has no snapshot to restore")
	}
	if c.o.Snapshots == nil {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "object storage is not configured")
	}
	snap, err := c.loadSnapshot(ctx, op.TenantID, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && snap.Status != "available") {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the snapshot "+id+" is not available")
	}
	if err != nil {
		return next{}, fmt.Errorf("load snapshot %s: %w", id, err)
	}
	crossInstance := snap.InstanceID != inst.ID
	if crossInstance {
		if err := c.verifyCrossInstanceRestoreGrant(ctx, op, inst, snap); err != nil {
			if errors.Is(err, domain.ErrInvalidState) {
				return c.fail(ctx, op, inst, ReasonRestoreFailed, err.Error())
			}
			return next{}, fmt.Errorf("verify cross-instance restore grant: %w", err)
		}
	} else {
		if err := c.protectRecovery(ctx, op, inst); err != nil {
			if errors.Is(err, domain.ErrInvalidState) {
				return c.fail(ctx, op, inst, ReasonRestoreFailed, err.Error())
			}
			return next{}, fmt.Errorf("protect restore source: %w", err)
		}
	}
	sctx, cancel := context.WithTimeout(ctx, snapshotStatusCallTimeout)
	status, err := c.agent(inst).Status(sctx)
	cancel()
	if err != nil {
		return c.retryAgentCall(ctx, op, inst, "the runtime agent did not report safe restore support in time")
	}
	if status.RestoreProtocol != runtimeagent.RestoreProtocolStagedV1 {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the runtime image does not support safe staged restore; upgrade it before retrying")
	}
	if crossInstance && !status.CrossInstanceSanitize {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the runtime image does not support safe cross-instance secret sanitization; upgrade it before retrying")
	}
	if snap.FormatVersion == snapshot.FormatV2 {
		return c.startRestoreV2(ctx, op, inst, snap)
	}
	key, err := c.o.Snapshots.UnwrapKey(snap.TenantID, snap.ID, snap.WrappedKey)
	if err != nil {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the snapshot key could not be opened")
	}
	urls, err := c.o.Snapshots.DownloadURLs(ctx, snap.TenantID, snap.ObjectKey, int(snap.Segments), presignTTL)
	if err != nil {
		c.o.Logger.WarnContext(ctx, "presign snapshot download", "instance_id", inst.ID, "snapshot_id", snap.ID, "error", err)
		return c.retryAgentCall(ctx, op, inst, "object storage could not sign the download")
	}
	return c.dispatchRestore(ctx, op, inst, runtimeagent.RestoreRequest{
		SnapshotID:    snap.ID,
		Key:           key,
		URLs:          urls,
		CrossInstance: crossInstance,
	})
}

func (c *Controller) dispatchRestore(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, req runtimeagent.RestoreRequest) (next, error) {
	c.syncInstanceEgressNow(ctx, inst)
	actx, cancel := context.WithTimeout(ctx, snapshotAgentCallTimeout)
	err := c.agent(inst).StartRestore(actx, req)
	cancel()
	if err != nil {
		if permanentAgentError(err) {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, "the runtime agent rejected the restore: "+err.Error())
		}
		c.o.Logger.DebugContext(ctx, "runtime agent did not accept the restore yet", "instance_id", inst.ID, "error", err)
		return c.retryAgentCall(ctx, op, inst, "the runtime agent did not accept the restore in time")
	}
	return c.setPhase(ctx, op, phaseAwaitRestore, op.PhaseAttempts)
}

func (c *Controller) awaitRestore(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	sctx, cancel := context.WithTimeout(ctx, snapshotStatusCallTimeout)
	st, err := c.agent(inst).RestoreStatus(sctx)
	cancel()
	switch {
	case errors.Is(err, runtimeagent.ErrNoJob) || (err == nil && st.SnapshotID != restoreSnapshotID(op)):
		return c.jobLost(ctx, op, inst, phaseRestore, "the runtime agent lost the restore job")
	case err != nil || st.State == runtimeagent.JobRunning:
		if timeNow().Sub(op.PhaseStartedAt.Time) > snapshotTimeout {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, "the restore did not finish in time")
		}
		return waitFor(max(snapshotJobPollInterval, c.o.PollInterval)), nil
	case st.State == runtimeagent.JobFailed:
		return c.fail(ctx, op, inst, ReasonRestoreFailed, st.Error)
	case st.State != runtimeagent.JobSucceeded:
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the runtime agent returned an invalid restore status")
	case st.RestoreProtocol != runtimeagent.RestoreProtocolStagedV1:
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the restore job did not confirm safe staged completion; upgrade the runtime image before retrying")
	}
	snap, err := c.loadSnapshot(ctx, op.TenantID, st.SnapshotID)
	if err != nil {
		return next{}, fmt.Errorf("load restored snapshot %s: %w", st.SnapshotID, err)
	}
	if snap.InstanceID != inst.ID && !st.CrossInstanceSanitized {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the restore job did not confirm cross-instance secret sanitization; upgrade the runtime image before retrying")
	}
	c.o.Logger.InfoContext(ctx, "snapshot restored", "instance_id", inst.ID, "operation_id", op.ID, "snapshot_id", st.SnapshotID)
	return c.restored(ctx, op, inst)
}

func (c *Controller) restored(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		n, err := q.CompleteInstanceRecovery(ctx, sqlc.CompleteInstanceRecoveryParams{
			TenantID: inst.TenantID, InstanceID: inst.ID, SnapshotID: text(restoreSnapshotID(op)),
		})
		if err != nil {
			return err
		}
		if n != 1 {
			if _, gerr := q.ConsumeSnapshotRestoreGrant(ctx, sqlc.ConsumeSnapshotRestoreGrantParams{
				TenantID: op.TenantID, OperationID: op.ID,
			}); gerr != nil {
				return fmt.Errorf("the restored snapshot does not match the protected recovery source: %w", domain.ErrInvalidState)
			}
		}
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateStarting),
		}); err != nil {
			return err
		}
		_, err = q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseConfigure})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("instance %s restored: %w", inst.ID, err)
	}
	return proceed, nil
}

func instanceKeyPurposeID(instanceID string) string { return "instance:" + instanceID }

func (c *Controller) snapshotFormat(ctx context.Context, inst sqlc.AgentInstance) (int, error) {
	sctx, cancel := context.WithTimeout(ctx, snapshotStatusCallTimeout)
	defer cancel()
	st, err := c.agent(inst).Status(sctx)
	if err != nil {
		return 0, err
	}
	if slices.Contains(st.SnapshotFormats, snapshot.FormatV2) {
		return snapshot.FormatV2, nil
	}
	return snapshot.FormatV1, nil
}

func (c *Controller) instanceSnapshotKey(ctx context.Context, inst sqlc.AgentInstance) ([]byte, error) {
	wrapped := inst.SnapshotKey
	if wrapped == nil {
		key, err := snapshot.NewKey()
		if err != nil {
			return nil, err
		}
		fresh, err := c.o.Snapshots.WrapKey(inst.TenantID, instanceKeyPurposeID(inst.ID), key)
		if err != nil {
			return nil, err
		}
		if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			wrapped, err = q.SetInstanceSnapshotKey(ctx, sqlc.SetInstanceSnapshotKeyParams{TenantID: inst.TenantID, ID: inst.ID, SnapshotKey: fresh})
			return err
		}); err != nil {
			return nil, fmt.Errorf("store snapshot key of %s: %w", inst.ID, err)
		}
	}
	return c.o.Snapshots.UnwrapKey(inst.TenantID, instanceKeyPurposeID(inst.ID), wrapped)
}

func packsPrefix(tenantID, instanceID string) (string, error) {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return "", err
	}
	return scope.Key("instances", instanceID, "packs")
}

func PackPlan(diskBytes int64) int {
	budget := max(diskBytes+diskBytes/4, 1<<30)
	return int(budget/snapshot.DefaultPackSize) + 2 //nolint:gosec // 磁盘规格有上限
}

func (c *Controller) startSnapshotUploadV2(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, snap sqlc.Snapshot, idleSnapshotTracked bool) (next, error) {
	key, err := c.instanceSnapshotKey(ctx, inst)
	if err != nil {
		return c.snapshotFailed(ctx, op, inst, "the instance snapshot key could not be prepared")
	}
	var prev *sqlc.Snapshot
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := q.SetSnapshotFormat(ctx, sqlc.SetSnapshotFormatParams{TenantID: snap.TenantID, ID: snap.ID, FormatVersion: snapshot.FormatV2}); err != nil {
			return err
		}
		p, err := q.LatestAvailableSnapshotV2(ctx, sqlc.LatestAvailableSnapshotV2Params{TenantID: inst.TenantID, InstanceID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		prev = &p
		return err
	}); err != nil {
		return next{}, fmt.Errorf("prepare snapshot %s: %w", snap.ID, err)
	}
	prefix, err := packsPrefix(inst.TenantID, inst.ID)
	if err != nil {
		return next{}, err
	}
	n := PackPlan(inst.DiskBytes)
	names, keys := make([]string, n), make([]string, n+1)
	for i := range n {
		names[i] = fmt.Sprintf("%s-%05d", snap.ID, i)
		keys[i] = prefix + "/" + names[i]
	}
	keys[n] = snap.ObjectKey + "/index"
	urls, err := c.o.Snapshots.PresignKeys(ctx, snap.TenantID, keys, true, presignTTL)
	if err != nil {
		c.o.Logger.WarnContext(ctx, "presign snapshot upload", "instance_id", inst.ID, "snapshot_id", snap.ID, "error", err)
		return c.retryAgentCall(ctx, op, inst, "object storage could not sign the upload")
	}
	req := runtimeagent.SnapshotRequest{
		SnapshotID: snap.ID, Key: key, Format: snapshot.FormatV2, PackSize: snapshot.DefaultPackSize, IndexURL: urls[n],
	}
	for i := range n {
		req.Packs = append(req.Packs, runtimeagent.PackSlot{Name: names[i], URL: urls[i]})
	}
	if prev != nil {
		get, err := c.o.Snapshots.PresignKeys(ctx, snap.TenantID, []string{prev.ObjectKey + "/index"}, false, presignTTL)
		if err != nil {
			return c.retryAgentCall(ctx, op, inst, "object storage could not sign the upload")
		}
		req.Previous = &runtimeagent.PreviousIndex{SnapshotID: prev.ID, URL: get[0]}
	}
	return c.dispatchSnapshotUpload(ctx, op, inst, snap.ID, req, idleSnapshotTracked)
}

const snapshotPackInsertBatchSize = 500

func completeSnapshotV2(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, snap sqlc.Snapshot, st runtimeagent.JobStatus) error {
	if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
		return err
	}
	current, err := q.LockSnapshot(ctx, sqlc.LockSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID, ID: snap.ID})
	if err != nil {
		return err
	}
	if current.Status != "pending" && current.Status != "uploading" {
		return fmt.Errorf("%w: the snapshot is no longer being created", errSnapshotResult)
	}
	prefix, err := packsPrefix(inst.TenantID, inst.ID)
	if err != nil {
		return err
	}
	existing, err := q.ListInstanceSnapshotPacks(ctx, sqlc.ListInstanceSnapshotPacksParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return err
	}
	sizes := make(map[string]int64, len(existing)+len(st.NewPacks))
	var deletingPacks map[string]struct{}
	for _, p := range existing {
		if p.Deleting {
			if deletingPacks == nil {
				deletingPacks = make(map[string]struct{})
			}
			deletingPacks[p.ID] = struct{}{}
			continue
		}
		sizes[p.ID] = p.SizeBytes
	}
	var added int64
	if len(st.NewPacks) > 0 {
		seenNew := make(map[string]struct{}, len(st.NewPacks))
		for _, p := range st.NewPacks {
			if !isValidSnapshotPackName(p.Name, snap.ID) || p.Size < 0 {
				return fmt.Errorf("%w: unexpected new pack %q", errSnapshotResult, p.Name)
			}
			if _, dup := sizes[p.Name]; dup {
				return fmt.Errorf("%w: pack %q already exists", errSnapshotResult, p.Name)
			}
			if _, dup := seenNew[p.Name]; dup {
				return fmt.Errorf("%w: pack %q already exists", errSnapshotResult, p.Name)
			}
			if _, del := deletingPacks[p.Name]; del {
				return fmt.Errorf("snapshot pack %q is being deleted", p.Name)
			}
			seenNew[p.Name] = struct{}{}
		}
		for start := 0; start < len(st.NewPacks); start += snapshotPackInsertBatchSize {
			end := min(start+snapshotPackInsertBatchSize, len(st.NewPacks))
			chunk := st.NewPacks[start:end]
			ids := make([]string, len(chunk))
			objectKeys := make([]string, len(chunk))
			sizeBytes := make([]int64, len(chunk))
			for i, p := range chunk {
				ids[i] = p.Name
				objectKeys[i] = prefix + "/" + p.Name
				sizeBytes[i] = p.Size
			}
			if err := q.CreateSnapshotPacksBatch(ctx, sqlc.CreateSnapshotPacksBatchParams{
				Ids:        ids,
				TenantID:   inst.TenantID,
				ProjectID:  snap.ProjectID,
				InstanceID: inst.ID,
				OwnerID:    snap.OwnerID,
				ObjectKeys: objectKeys,
				SizeBytes:  sizeBytes,
			}); err != nil {
				return err
			}
			for _, p := range chunk {
				sizes[p.Name] = p.Size
				added += p.Size
			}
		}
	}
	var referenced int64
	if len(st.Packs) > 0 {
		seenPacks := make(map[string]struct{}, len(st.Packs))
		uniquePacks := make([]string, 0, len(st.Packs))
		for _, name := range st.Packs {
			size, ok := sizes[name]
			if !ok {
				return fmt.Errorf("%w: the snapshot references an unknown pack %q", errSnapshotResult, name)
			}
			if _, dup := seenPacks[name]; dup {
				continue
			}
			seenPacks[name] = struct{}{}
			uniquePacks = append(uniquePacks, name)
			referenced += size
		}
		slices.Sort(uniquePacks)
		for start := 0; start < len(uniquePacks); start += snapshotPackInsertBatchSize {
			if err := ctx.Err(); err != nil {
				return err
			}
			end := min(start+snapshotPackInsertBatchSize, len(uniquePacks))
			chunk := uniquePacks[start:end]
			n, err := q.CreateSnapshotPackRefsBatch(ctx, sqlc.CreateSnapshotPackRefsBatchParams{
				SnapshotID: snap.ID,
				TenantID:   inst.TenantID,
				PackIds:    chunk,
			})
			if err != nil {
				return err
			}
			if n != int64(len(chunk)) {
				return fmt.Errorf("%w: snapshot pack is no longer available (referenced %d of %d)", errSnapshotResult, n, len(chunk))
			}
		}
	}
	_, err = q.CompleteSnapshotV2(ctx, sqlc.CompleteSnapshotV2Params{
		TenantID: inst.TenantID, ID: snap.ID, SizeBytes: added + st.IndexBytes, IndexBytes: st.IndexBytes,
		ReferencedBytes: referenced + st.IndexBytes, Segments: int32(min(len(st.NewPacks), 1<<30)), //nolint:gosec // 已限制范围
	})
	return err
}

var errSnapshotResult = errors.New("invalid snapshot result")

func (c *Controller) protectRestoreSource(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) error {
	if op.Type == OpRebuild {
		return c.protectRecovery(ctx, op, inst)
	}
	id := restoreSnapshotID(op)
	if id == "" {
		return fmt.Errorf("the operation has no snapshot to restore: %w", domain.ErrInvalidState)
	}
	snap, err := c.loadSnapshot(ctx, op.TenantID, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && snap.Status != "available") {
		return fmt.Errorf("the snapshot %s is not available: %w", id, domain.ErrInvalidState)
	}
	if err != nil {
		return fmt.Errorf("load snapshot %s: %w", id, err)
	}
	if snap.InstanceID != inst.ID {
		return c.verifyCrossInstanceRestoreGrant(ctx, op, inst, snap)
	}
	return c.protectRecovery(ctx, op, inst)
}

func (c *Controller) verifyCrossInstanceRestoreGrant(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, snap sqlc.Snapshot) error {
	return c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		grant, err := q.GetSnapshotRestoreGrantByOperation(ctx, sqlc.GetSnapshotRestoreGrantByOperationParams{
			TenantID: op.TenantID, OperationID: op.ID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("cross-instance restore requires a one-time restore grant: %w", domain.ErrInvalidState)
		}
		if err != nil {
			return err
		}
		if grant.ConsumedAt.Valid || grant.CancelledAt.Valid {
			return fmt.Errorf("the restore grant is no longer active: %w", domain.ErrInvalidState)
		}
		if !grant.ExpiresAt.Valid || !grant.ExpiresAt.Time.After(timeNow()) {
			return fmt.Errorf("the restore grant has expired: %w", domain.ErrInvalidState)
		}
		if grant.Scope != "restore" ||
			grant.OwnerID != inst.OwnerID ||
			grant.SourceSnapshotID != snap.ID ||
			grant.SourceInstanceID != snap.InstanceID ||
			grant.DestInstanceID != inst.ID {
			return fmt.Errorf("the restore grant does not match this operation: %w", domain.ErrInvalidState)
		}
		return nil
	})
}

func (c *Controller) startRestoreV2(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, snap sqlc.Snapshot) (next, error) {
	keyOwnerID := inst.ID
	wrappedKey := inst.SnapshotKey
	if snap.InstanceID != inst.ID {
		var sourceInst sqlc.AgentInstance
		if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			sourceInst, err = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{
				TenantID: snap.TenantID, ID: snap.InstanceID,
			})
			return err
		}); err != nil {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, "the source instance for cross-instance restore could not be loaded")
		}
		if sourceInst.OwnerID != inst.OwnerID {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, "cross-instance restore is only permitted within the same owner")
		}
		keyOwnerID = sourceInst.ID
		wrappedKey = sourceInst.SnapshotKey
	}
	if wrappedKey == nil {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the instance has no snapshot key")
	}
	key, err := c.o.Snapshots.UnwrapKey(inst.TenantID, instanceKeyPurposeID(keyOwnerID), wrappedKey)
	if err != nil {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the snapshot key could not be opened")
	}
	var packs []sqlc.SnapshotPack
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		packs, err = q.ListSnapshotPacks(ctx, sqlc.ListSnapshotPacksParams{TenantID: snap.TenantID, SnapshotID: snap.ID})
		return err
	}); err != nil {
		return next{}, fmt.Errorf("list packs of %s: %w", snap.ID, err)
	}
	keys := []string{snap.ObjectKey + "/index"}
	for _, p := range packs {
		if p.Deleting {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, "the snapshot references a pack being deleted")
		}
		keys = append(keys, p.ObjectKey)
	}
	urls, err := c.o.Snapshots.PresignKeys(ctx, snap.TenantID, keys, false, presignTTL)
	if err != nil {
		c.o.Logger.WarnContext(ctx, "presign snapshot download", "instance_id", inst.ID, "snapshot_id", snap.ID, "error", err)
		return c.retryAgentCall(ctx, op, inst, "object storage could not sign the download")
	}
	req := runtimeagent.RestoreRequest{
		SnapshotID:    snap.ID,
		Key:           key,
		Format:        snapshot.FormatV2,
		IndexURL:      urls[0],
		PackURLs:      map[string]string{},
		CrossInstance: snap.InstanceID != inst.ID,
	}
	for i, p := range packs {
		req.PackURLs[p.ID] = urls[i+1]
	}
	return c.dispatchRestore(ctx, op, inst, req)
}

func isValidSnapshotPackName(name, snapID string) bool {
	if snapID == "" || !strings.HasPrefix(name, snapID+"-") || len(name) <= len(snapID)+1 || len(name) > 128 {
		return false
	}
	if strings.Contains(name, "..") {
		return false
	}
	for i := range len(name) {
		c := name[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlnum {
			return false
		}
		if !isAlnum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}
