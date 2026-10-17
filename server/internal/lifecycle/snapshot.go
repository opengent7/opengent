package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/snapshot"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 快照与重建的阶段（需求文档 §5.3.7；M2 S4）。
//
// :snapshot —— 运行中：drain_before_snapshot → snapshot_upload → await_snapshot → snapshot_resume → configure → await_ready；
// 其他状态：snapshot_ensure（只启动容器，不启动 T3）→ … → snapshot_resume → stop → await_stop。快照失败同样经
// snapshot_resume 回到原状态，操作结果取自快照记录。
//
// :rebuild —— [重建前快照：同上直到 await_snapshot] → rebuild_delete（删除计算资源与卷）→ schedule → ensure →
// restore → await_restore → configure → await_ready。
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
	snapshotJobPollInterval   = 2 * time.Second
	snapshotAgentCallTimeout  = 30 * time.Second
	snapshotStatusCallTimeout = 15 * time.Second
)

// 快照与恢复失败的原因码。
const (
	ReasonSnapshotFailed = "SNAPSHOT_FAILED"
	ReasonRestoreFailed  = "RESTORE_FAILED"
)

// snapshotTimeout 是等待实例完成一次快照或恢复的上限：Runtime Agent 的任务上限加上往返余量。
const snapshotTimeout = runtimeagent.SnapshotJobTimeout + 10*time.Minute

// presignTTL 覆盖整个任务：后面的段可能在任务开始很久之后才上传或下载。
const presignTTL = runtimeagent.SnapshotJobTimeout + 30*time.Minute

// SnapshotStorage 为快照签发对象存储的预签名地址并封装数据密钥（由 service 层以对象存储与租户主密钥实现）。
// 地址带签名、密钥是明文，都不能写日志。
type SnapshotStorage interface {
	// UploadURLs / DownloadURLs 返回 objectKey 下第 0..count-1 段的预签名 PUT / GET 地址。
	UploadURLs(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration) ([]string, error)
	DownloadURLs(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration) ([]string, error)
	WrapKey(tenantID, snapshotID string, key []byte) ([]byte, error)
	UnwrapKey(tenantID, snapshotID string, wrapped []byte) ([]byte, error)
}

// SegmentPlan 按实例磁盘规格决定段大小与预签发的上传地址数量：压缩后的归档不会明显超过已用空间，按磁盘规格的 1.25 倍
// （至少 1 GiB）留足余量；地址数量限制在约 4000 个以内（请求体大小），磁盘更大时增大段。
func SegmentPlan(diskBytes int64) (segmentSize, count int) {
	budget := max(diskBytes+diskBytes/4, 1<<30)
	size := int64(snapshot.DefaultSegmentSize)
	for budget/size > 4000 {
		size *= 2
	}
	return int(size), int(budget/size) + 2 //nolint:gosec // 已限制在约 4000 以内
}

// snapshotResumeState 返回快照完成后实例应处的状态（释放计算资源的情形）。快照前运行中的实例只有在期间收到停止 /
// 休眠要求时才会走到这里。
func snapshotResumeState(op sqlc.Operation, inst sqlc.AgentInstance) domain.InstanceState {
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

// snapshotCapturePhase 报告阶段是否属于打包上传（尚未开始恢复原状态）。
func snapshotCapturePhase(phase string) bool {
	switch phase {
	case phaseDrainBeforeSnapshot, phaseSnapshotEnsure, phaseAwaitSnapshotEnsure, phaseSnapshotUpload, phaseAwaitSnapshot:
		return true
	}
	return false
}

// beginSnapshotCapture 选择打包前的第一个阶段：运行中的实例先排空，其他实例先启动容器。
func (c *Controller) beginSnapshotCapture(ctx context.Context, op sqlc.Operation) (next, error) {
	if op.ResumeState == string(domain.StateRunning) {
		return c.setPhase(ctx, op, phaseDrainBeforeSnapshot, 0)
	}
	return c.setPhase(ctx, op, phaseSnapshotEnsure, 0)
}

func (c *Controller) drainBeforeSnapshot(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	c.drainRuntime(ctx, op, inst)
	return c.setPhase(ctx, op, phaseSnapshotUpload, 0)
}

func (c *Controller) snapshotEnsured(ctx context.Context, op sqlc.Operation, _ sqlc.AgentInstance) (next, error) {
	return c.setPhase(ctx, op, phaseSnapshotUpload, 0)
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

// startSnapshotUpload 生成（或沿用）数据密钥，签发上传地址并让 Runtime Agent 开始打包上传。容器刚启动时 Runtime Agent
// 可能尚未监听，在就绪时限内重试。重复执行是安全的：同一快照的请求沿用已有任务。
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
	started := true
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		row, err := q.StartSnapshotUpload(ctx, sqlc.StartSnapshotUploadParams{TenantID: snap.TenantID, ID: snap.ID, WrappedKey: wrapped})
		if errors.Is(err, pgx.ErrNoRows) {
			started = false
			return nil
		}
		snap = row
		return err
	}); err != nil {
		return next{}, fmt.Errorf("start snapshot upload %s: %w", snap.ID, err)
	}
	if !started {
		return c.snapshotFailed(ctx, op, inst, "the snapshot is no longer pending")
	}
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
	actx, cancel := context.WithTimeout(ctx, snapshotAgentCallTimeout)
	err = c.agent(inst).StartSnapshot(actx, runtimeagent.SnapshotRequest{
		SnapshotID: snap.ID, Key: key, SegmentSize: segSize, URLs: urls,
	})
	cancel()
	if err != nil {
		if permanentAgentError(err) {
			return c.snapshotFailed(ctx, op, inst, "the runtime agent rejected the snapshot: "+err.Error())
		}
		c.o.Logger.DebugContext(ctx, "runtime agent did not accept the snapshot yet", "instance_id", inst.ID, "error", err)
		return c.retryAgentCall(ctx, op, inst, "the runtime agent did not accept the snapshot in time")
	}
	return c.setPhase(ctx, op, phaseAwaitSnapshot, op.Attempts)
}

// retryAgentCall 在就绪时限内稍后重试当前阶段，超时后按快照或恢复失败处理。
func (c *Controller) retryAgentCall(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, msg string) (next, error) {
	if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
		if op.Phase == phaseRestore {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, msg)
		}
		return c.snapshotFailed(ctx, op, inst, msg)
	}
	return waitFor(2 * c.o.PollInterval), nil
}

// permanentAgentError 区分请求本身无效（400）或实例不支持（501），重试无益。
func permanentAgentError(err error) bool {
	var se *runtimeagent.StatusError
	return errors.As(err, &se) && (se.Code == http.StatusBadRequest || se.Code == http.StatusNotImplemented)
}

// jobLost 处理 Runtime Agent 没有本次任务的情形（容器重启后内存中的任务丢失，或正在运行其他快照的任务）：重新发起，
// 次数用完后失败。
func (c *Controller) jobLost(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, startPhase, msg string) (next, error) {
	if int(op.Attempts)+1 >= c.o.MaxAttempts {
		if startPhase == phaseRestore {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, msg)
		}
		return c.snapshotFailed(ctx, op, inst, msg)
	}
	return c.setPhase(ctx, op, startPhase, op.Attempts+1)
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
	}
	nextPhase := phaseSnapshotResume
	if op.Type == OpRebuild {
		nextPhase = phaseRebuildDelete
	}
	err = c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CompleteSnapshot(ctx, sqlc.CompleteSnapshotParams{
			TenantID: op.TenantID, ID: op.SnapshotID.String, SizeBytes: st.Bytes,
			Segments: int32(min(st.Segments, 1<<30)), //nolint:gosec // 已限制范围
		}); err != nil {
			return err
		}
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: nextPhase})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("complete snapshot %s: %w", op.SnapshotID.String, err)
	}
	c.o.Logger.InfoContext(ctx, "snapshot available", "instance_id", inst.ID, "operation_id", op.ID,
		"snapshot_id", op.SnapshotID.String, "bytes", st.Bytes, "segments", st.Segments)
	return proceed, nil
}

// snapshotFailed 记录快照失败。手动快照回到快照前的状态（操作结果为失败）；重建在销毁任何数据之前失败，实例转 Failed。
func (c *Controller) snapshotFailed(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, msg string) (next, error) {
	if msg == "" {
		msg = "the snapshot failed"
	}
	c.o.Logger.WarnContext(ctx, "snapshot failed", "instance_id", inst.ID, "operation_id", op.ID,
		"snapshot_id", op.SnapshotID.String, "message", msg)
	if op.Type != OpSnapshot {
		return c.fail(ctx, op, inst, ReasonSnapshotFailed, msg)
	}
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if op.SnapshotID.Valid {
			if err := q.FailSnapshot(ctx, sqlc.FailSnapshotParams{TenantID: op.TenantID, ID: op.SnapshotID.String, Error: msg}); err != nil {
				return err
			}
		}
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseSnapshotResume})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("record failed snapshot of %s: %w", inst.ID, err)
	}
	return proceed, nil
}

// resumeAfterSnapshot 让实例回到快照前的状态：运行中的重新下发配置启动 T3，其他的释放计算资源。
func (c *Controller) resumeAfterSnapshot(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	switch {
	case !inst.NodeID.Valid:
		return c.stopped(ctx, op, inst)
	case op.ResumeState == string(domain.StateRunning) && inst.DesiredState == "running":
		return c.setPhase(ctx, op, phaseConfigure, 0)
	}
	return c.setPhase(ctx, op, phaseStop, 0)
}

// snapshotOutcome 返回快照操作的最终结果：快照可用为成功，否则为失败并带上快照记录的原因。
func snapshotOutcome(ctx context.Context, q *sqlc.Queries, op sqlc.Operation) (status, code, msg string, err error) {
	if op.Type != OpSnapshot {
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
		// 不应发生（失败路径已标记）；保守地标记失败，不让记录一直停在进行中。
		if err := q.FailSnapshot(ctx, sqlc.FailSnapshotParams{TenantID: op.TenantID, ID: snap.ID, Error: "the snapshot did not complete"}); err != nil {
			return "", "", "", err
		}
		snap.Error = "the snapshot did not complete"
	}
	return OpStatusFailed, ReasonSnapshotFailed, snap.Error, nil
}

func (c *Controller) sendRebuildDelete(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	// 节点失联或已移除时无法删除旧的计算资源与卷，直接重建到其他节点（需求文档 §5.3.7）。
	if !inst.NodeID.Valid || op.ResumeState == string(domain.StateUnavailable) {
		c.o.Logger.WarnContext(ctx, "rebuilding without deleting the old instance resources", "instance_id", inst.ID,
			"operation_id", op.ID, "node_id", inst.NodeID.String)
		return c.rebuildDeleted(ctx, op, inst)
	}
	return c.send(ctx, op, inst, phaseRebuildDelete, phaseAwaitRebuildDelete, func(ctx context.Context, p Provider, attemptID string) error {
		return p.Delete(ctx, provider.DeleteRequest{AttemptID: attemptID, Instance: instanceRef(inst)})
	})
}

// rebuildDeleted 清除旧的放置，重新调度（可换到指定的执行目标）。
func (c *Controller) rebuildDeleted(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := q.ClearInstancePlacement(ctx, sqlc.ClearInstancePlacementParams{
			TenantID: inst.TenantID, ID: inst.ID, TargetID: op.RebuildTargetID,
		}); err != nil {
			return err
		}
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseSchedule})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("clear placement of %s: %w", inst.ID, err)
	}
	return proceed, nil
}

// restoreSnapshotID 是重建后恢复的快照：显式指定的，否则是重建前快照。
func restoreSnapshotID(op sqlc.Operation) string {
	if op.RestoreSnapshotID.Valid {
		return op.RestoreSnapshotID.String
	}
	return op.SnapshotID.String
}

func (c *Controller) startRestore(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	id := restoreSnapshotID(op)
	if id == "" {
		return c.restored(ctx, op, inst)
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
	key, err := c.o.Snapshots.UnwrapKey(snap.TenantID, snap.ID, snap.WrappedKey)
	if err != nil {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the snapshot key could not be opened")
	}
	urls, err := c.o.Snapshots.DownloadURLs(ctx, snap.TenantID, snap.ObjectKey, int(snap.Segments), presignTTL)
	if err != nil {
		c.o.Logger.WarnContext(ctx, "presign snapshot download", "instance_id", inst.ID, "snapshot_id", snap.ID, "error", err)
		return c.retryAgentCall(ctx, op, inst, "object storage could not sign the download")
	}
	actx, cancel := context.WithTimeout(ctx, snapshotAgentCallTimeout)
	err = c.agent(inst).StartRestore(actx, runtimeagent.RestoreRequest{SnapshotID: snap.ID, Key: key, URLs: urls})
	cancel()
	if err != nil {
		if permanentAgentError(err) {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, "the runtime agent rejected the restore: "+err.Error())
		}
		c.o.Logger.DebugContext(ctx, "runtime agent did not accept the restore yet", "instance_id", inst.ID, "error", err)
		return c.retryAgentCall(ctx, op, inst, "the runtime agent did not accept the restore in time")
	}
	return c.setPhase(ctx, op, phaseAwaitRestore, op.Attempts)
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
	}
	c.o.Logger.InfoContext(ctx, "snapshot restored", "instance_id", inst.ID, "operation_id", op.ID, "snapshot_id", st.SnapshotID)
	return c.restored(ctx, op, inst)
}

// restored 在数据恢复后进入启动：实例转 Starting（它同时标记恢复已完成，之后回到 ensure 不会再次恢复），然后下发配置。
func (c *Controller) restored(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateStarting),
		}); err != nil {
			return err
		}
		nextPhase := phaseConfigure
		if inst.SessionRevokeVersion > 0 {
			nextPhase = phaseRevokeBeforeConfigure
		}
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: nextPhase})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("instance %s restored: %w", inst.ID, err)
	}
	return proceed, nil
}
