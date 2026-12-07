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

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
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
// restore → await_restore → configure → await_ready。重建前快照失败且当前数据无法保全时见 rebuild_protection.go（D-079）：
// 从已有快照恢复时以 rebuild_keep_delete 只删除计算资源、换用新卷，或以 DATA_NOT_PROTECTED 拒绝。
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

// 快照与恢复失败的原因码。
const (
	// ReasonSnapshotFailed 表示快照未能完成，不能把它用于恢复。
	ReasonSnapshotFailed = "SNAPSHOT_FAILED"
	// ReasonRestoreFailed 表示数据恢复未能完成，实例不能继续启动。
	ReasonRestoreFailed = "RESTORE_FAILED"
)

// snapshotTimeout 是等待实例完成一次快照或恢复的上限：Runtime Agent 的任务上限加上往返余量。
const snapshotTimeout = runtimeagent.SnapshotJobTimeout + 10*time.Minute

// presignTTL 覆盖整个任务：后面的段可能在任务开始很久之后才上传或下载。
const presignTTL = runtimeagent.SnapshotJobTimeout + 30*time.Minute

// SnapshotStorage 为快照签发对象存储的预签名地址并封装数据密钥（由 service 层以对象存储与租户主密钥实现）。
// 地址带签名、密钥是明文，都不能写日志。
type SnapshotStorage interface {
	// UploadURLs / DownloadURLs 返回 objectKey 下第 0..count-1 段的预签名 PUT / GET 地址（格式 v1）。
	UploadURLs(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration) ([]string, error)
	DownloadURLs(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration) ([]string, error)
	// PresignKeys 返回各对象键的预签名地址（put 为 true 时为 PUT，否则为 GET；格式 v2 的 pack 与索引）。
	PresignKeys(ctx context.Context, tenantID string, keys []string, put bool, ttl time.Duration) ([]string, error)
	// DeleteKeys 删除对象（不存在时不报错）；ListKeys 列出 prefix 目录下的对象键。
	DeleteKeys(ctx context.Context, tenantID string, keys []string) error
	ListKeys(ctx context.Context, tenantID, prefix string) ([]string, error)
	// WrapKey / UnwrapKey 封装数据密钥；id 是绑定的对象（v1 为快照 ID，v2 为 "instance:<实例 ID>"）。
	WrapKey(tenantID, id string, key []byte) ([]byte, error)
	UnwrapKey(tenantID, id string, wrapped []byte) ([]byte, error)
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

func (c *Controller) snapshotEnsured(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if err := c.claimSandboxImage(ctx, inst); err != nil {
		return next{}, err
	}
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
	// 格式：Runtime Agent 支持时用 v2（D-058）；已按 v2 开始的快照重试时保持 v2。
	format := int(snap.FormatVersion)
	if format != snapshot.FormatV2 {
		if format, err = c.snapshotFormat(ctx, inst); err != nil {
			c.o.Logger.DebugContext(ctx, "runtime agent not reachable yet", "instance_id", inst.ID, "error", err)
			return c.retryAgentCall(ctx, op, inst, "the runtime agent did not answer in time")
		}
	}
	if format == snapshot.FormatV2 {
		started := true
		if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			row, err := q.StartSnapshotUpload(ctx, sqlc.StartSnapshotUploadParams{TenantID: snap.TenantID, ID: snap.ID})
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
		return c.startSnapshotUploadV2(ctx, op, inst, snap)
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
	return c.setPhase(ctx, op, phaseAwaitSnapshot, op.PhaseAttempts)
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
		// 升级前已开始的重试可能仍在给部分恢复卷打快照；原来源冲突是业务终态，不应交给 River 无限重试。
		return c.snapshotFailed(ctx, op, inst, err.Error())
	}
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
	if op.SnapshotID.Valid {
		if snap, err := c.loadSnapshot(ctx, op.TenantID, op.SnapshotID.String); err == nil && snap.Status != "available" {
			c.cleanupSnapshotObjects(ctx, inst, snap)
		}
	}
	// 回收的快照失败时与手动快照相同：回到快照前的状态，不删除任何数据。
	if op.Type != OpSnapshot && op.Type != OpReclaim {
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
	case !c.placed(ctx, inst):
		return c.stopped(ctx, op, inst)
	case op.ResumeState == string(domain.StateRunning) && inst.DesiredState == "running":
		return c.setPhase(ctx, op, phaseConfigure, 0)
	}
	return c.setPhase(ctx, op, phaseStop, 0)
}

// snapshotOutcome 返回快照操作的最终结果：快照可用为成功，否则为失败并带上快照记录的原因。
func snapshotOutcome(ctx context.Context, q *sqlc.Queries, op sqlc.Operation) (status, code, msg string, err error) {
	switch op.Type {
	case OpSnapshot:
	case OpReclaim:
		// 回收只有在快照失败、回到原状态时才经过这里。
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
		// 不应发生（失败路径已标记）；保守地标记失败，不让记录一直停在进行中。
		if err := q.FailSnapshot(ctx, sqlc.FailSnapshotParams{TenantID: op.TenantID, ID: snap.ID, Error: "the snapshot did not complete"}); err != nil {
			return "", "", "", err
		}
		snap.Error = "the snapshot did not complete"
	}
	return OpStatusFailed, ReasonSnapshotFailed, snap.Error, nil
}

func (c *Controller) sendRebuildDelete(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	// 先持久保护来源，再发出任何销毁命令。操作失败或控制器重启不会释放保护。
	if err := c.protectRecovery(ctx, op, inst); err != nil {
		if errors.Is(err, domain.ErrInvalidState) {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, err.Error())
		}
		return next{}, fmt.Errorf("protect rebuild source: %w", err)
	}
	// 节点失联或已移除时无法删除旧的计算资源与卷，直接重建到其他节点（需求文档 §5.3.7）。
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

// beginReclaim 选择回收的第一个阶段：要快照的先打包（实例先启动容器），否则直接删除计算资源与卷。实例不在任何节点上
// 时无法快照，回到原状态；不快照时直接完成回收。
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

// reclaimDeleted 在计算资源与卷删除后完成回收：有回收快照时归档（保留期内可以恢复），否则清除。
func (c *Controller) reclaimDeleted(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if !op.SnapshotID.Valid {
		return c.purged(ctx, op, inst)
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.ArchiveInstance(ctx, sqlc.ArchiveInstanceParams{TenantID: inst.TenantID, ID: inst.ID, SnapshotID: op.SnapshotID}); err != nil {
			return err
		}
		_, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{TenantID: op.TenantID, ID: op.ID, Status: OpStatusSucceeded})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("archive instance %s: %w", inst.ID, err)
	}
	c.o.Logger.InfoContext(ctx, "instance archived", "instance_id", inst.ID, "operation_id", op.ID, "snapshot_id", op.SnapshotID.String)
	return finished, nil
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
	if err := c.protectRecovery(ctx, op, inst); err != nil {
		if errors.Is(err, domain.ErrInvalidState) {
			return c.fail(ctx, op, inst, ReasonRestoreFailed, err.Error())
		}
		return next{}, fmt.Errorf("protect restore source: %w", err)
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
	c.o.Logger.InfoContext(ctx, "snapshot restored", "instance_id", inst.ID, "operation_id", op.ID, "snapshot_id", st.SnapshotID)
	return c.restored(ctx, op, inst)
}

// restored 在数据恢复后进入启动：实例转 Starting（它同时标记恢复已完成，之后回到 ensure 不会再次恢复），然后下发配置。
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
			return fmt.Errorf("the restored snapshot does not match the protected recovery source: %w", domain.ErrInvalidState)
		}
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateStarting),
		}); err != nil {
			return err
		}
		nextPhase := phaseConfigure
		if inst.SessionRevokeVersion > 0 {
			nextPhase = phaseRevokeBeforeConfigure
		}
		_, err = q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: nextPhase})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("instance %s restored: %w", inst.ID, err)
	}
	return proceed, nil
}

// instanceKeyPurposeID 是实例快照密钥（格式 v2）的封装绑定对象。
func instanceKeyPurposeID(instanceID string) string { return "instance:" + instanceID }

// snapshotFormat 询问 Runtime Agent 支持的快照格式：支持 v2 时使用 v2（D-058），否则（旧版 Runtime）使用 v1。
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

// instanceSnapshotKey 返回实例的快照密钥（格式 v2）：第一次使用时生成并封装保存，之后的快照沿用。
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

// packsPrefix 是实例 pack 的对象键前缀（tenants/<租户>/instances/<实例>/packs）。
func packsPrefix(tenantID, instanceID string) (string, error) {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return "", err
	}
	return scope.Key("instances", instanceID, "packs")
}

// PackPlan 按实例磁盘规格决定 pack 名额（全部块都是新的情况下也够用）。
func PackPlan(diskBytes int64) int {
	budget := max(diskBytes+diskBytes/4, 1<<30)
	return int(budget/snapshot.DefaultPackSize) + 2 //nolint:gosec // 磁盘规格有上限
}

// startSnapshotUploadV2 签发 pack 与索引的上传地址、前一份 v2 快照索引的下载地址，让 Runtime Agent 开始切块上传。
func (c *Controller) startSnapshotUploadV2(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, snap sqlc.Snapshot) (next, error) {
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
	actx, cancel := context.WithTimeout(ctx, snapshotAgentCallTimeout)
	err = c.agent(inst).StartSnapshot(actx, req)
	cancel()
	if err != nil {
		if permanentAgentError(err) {
			return c.snapshotFailed(ctx, op, inst, "the runtime agent rejected the snapshot: "+err.Error())
		}
		c.o.Logger.DebugContext(ctx, "runtime agent did not accept the snapshot yet", "instance_id", inst.ID, "error", err)
		return c.retryAgentCall(ctx, op, inst, "the runtime agent did not accept the snapshot in time")
	}
	return c.setPhase(ctx, op, phaseAwaitSnapshot, op.PhaseAttempts)
}

// completeSnapshotV2 登记新 pack 与引用并完成快照：快照引用的 pack 必须是本快照新写入的或实例已有的。
func completeSnapshotV2(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, snap sqlc.Snapshot, st runtimeagent.JobStatus) error {
	// 与删除/GC 使用相同锁顺序，完成引用登记与 available 状态必须在同一事务中。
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
	sizes := make(map[string]int64, len(existing))
	for _, p := range existing {
		if !p.Deleting {
			sizes[p.ID] = p.SizeBytes
		}
	}
	var added int64
	for _, p := range st.NewPacks {
		if !strings.HasPrefix(p.Name, snap.ID+"-") || p.Size < 0 {
			return fmt.Errorf("%w: unexpected new pack %q", errSnapshotResult, p.Name)
		}
		if _, dup := sizes[p.Name]; dup {
			return fmt.Errorf("%w: pack %q already exists", errSnapshotResult, p.Name)
		}
		if err := q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{
			ID: p.Name, TenantID: inst.TenantID, ProjectID: snap.ProjectID, InstanceID: inst.ID, OwnerID: snap.OwnerID,
			ObjectKey: prefix + "/" + p.Name, SizeBytes: p.Size,
		}); err != nil {
			return err
		}
		sizes[p.Name] = p.Size
		added += p.Size
	}
	var referenced int64
	for _, name := range st.Packs {
		size, ok := sizes[name]
		if !ok {
			return fmt.Errorf("%w: the snapshot references an unknown pack %q", errSnapshotResult, name)
		}
		n, err := q.CreateSnapshotPackRef(ctx, sqlc.CreateSnapshotPackRefParams{TenantID: inst.TenantID, SnapshotID: snap.ID, PackID: name})
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("%w: pack %q is no longer available", errSnapshotResult, name)
		}
		referenced += size
	}
	_, err = q.CompleteSnapshotV2(ctx, sqlc.CompleteSnapshotV2Params{
		TenantID: inst.TenantID, ID: snap.ID, SizeBytes: added + st.IndexBytes, IndexBytes: st.IndexBytes,
		ReferencedBytes: referenced + st.IndexBytes, Segments: int32(min(len(st.NewPacks), 1<<30)), //nolint:gosec // 已限制范围
	})
	return err
}

// errSnapshotResult 表示 Runtime Agent 回报的快照结果不可信（引用了不存在的 pack 等）。
var errSnapshotResult = errors.New("invalid snapshot result")

// cleanupSnapshotObjects 尽力删除未完成的 v2 快照写入的对象（本快照新建的 pack 与索引；它们还没有登记，不会被其他快照
// 引用）。失败只记录日志：快照删除时会再次清理。
func (c *Controller) cleanupSnapshotObjects(ctx context.Context, inst sqlc.AgentInstance, snap sqlc.Snapshot) {
	if c.o.Snapshots == nil || snap.FormatVersion != snapshot.FormatV2 {
		return
	}
	if err := DeleteUnregisteredSnapshotObjects(ctx, c.o.Snapshots, inst.TenantID, inst.ID, snap, nil); err != nil {
		c.o.Logger.WarnContext(ctx, "clean up failed snapshot", "instance_id", inst.ID, "snapshot_id", snap.ID, "error", err)
	}
}

// DeleteUnregisteredSnapshotObjects 删除快照的索引与以快照 ID 命名、尚未登记的 pack（快照失败或删除时使用）。registered 是
// 已登记的 pack（可能被其他快照引用，不在这里删除，由引用回收处理）。
func DeleteUnregisteredSnapshotObjects(ctx context.Context, st SnapshotStorage, tenantID, instanceID string, snap sqlc.Snapshot, registered map[string]bool) error {
	prefix, err := packsPrefix(tenantID, instanceID)
	if err != nil {
		return err
	}
	all, err := st.ListKeys(ctx, tenantID, prefix)
	if err != nil {
		return err
	}
	keys := []string{snap.ObjectKey + "/index"}
	for _, k := range all {
		name := strings.TrimPrefix(k, prefix+"/")
		if strings.HasPrefix(name, snap.ID+"-") && !registered[name] {
			keys = append(keys, k)
		}
	}
	return st.DeleteKeys(ctx, tenantID, keys)
}

// startRestoreV2 签发索引与其引用的全部 pack 的下载地址，让 Runtime Agent 按索引恢复。
func (c *Controller) startRestoreV2(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, snap sqlc.Snapshot) (next, error) {
	if inst.SnapshotKey == nil {
		return c.fail(ctx, op, inst, ReasonRestoreFailed, "the instance has no snapshot key")
	}
	key, err := c.o.Snapshots.UnwrapKey(inst.TenantID, instanceKeyPurposeID(inst.ID), inst.SnapshotKey)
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
	req := runtimeagent.RestoreRequest{SnapshotID: snap.ID, Key: key, Format: snapshot.FormatV2, IndexURL: urls[0], PackURLs: map[string]string{}}
	for i, p := range packs {
		req.PackURLs[p.ID] = urls[i+1]
	}
	actx, cancel := context.WithTimeout(ctx, snapshotAgentCallTimeout)
	err = c.agent(inst).StartRestore(actx, req)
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
