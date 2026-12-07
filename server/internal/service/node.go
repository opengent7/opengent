package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// NodeService 处理节点注册与隧道事件（M1a 任务 B2）：
//   - 作为 tunnel.TokenRedeemer：校验并消费注册令牌，登记节点；
//   - 作为 tunnel.NodeHandler：节点连上隧道时更新能力，心跳时更新用量与最后心跳时间。
//
// 隧道连接只携带节点 ID，尚无租户作用域，因此在平台作用域内读写节点，写入范围只限于该节点自身的记录。
type NodeService struct {
	store  Store
	audit  *audit.Recorder
	clock  clock.Clock
	queue  *lifecycle.Queue
	tr     *i18n.Translator
	logger *slog.Logger
}

// NewNodeService 创建 NodeService。
func NewNodeService(s Store, rec *audit.Recorder, c clock.Clock, queue *lifecycle.Queue, tr *i18n.Translator, logger *slog.Logger) *NodeService {
	return &NodeService{store: s, audit: rec, clock: c, queue: queue, tr: tr, logger: logger}
}

var (
	_ tunnel.TokenRedeemer = (*NodeService)(nil)
	_ tunnel.NodeHandler   = (*NodeService)(nil)
)

// Redeem 校验并消费一次性注册令牌，登记新节点（需求文档 §8.4.1）。令牌不存在、过期或已使用时返回 ErrInvalidToken。
func (s *NodeService) Redeem(ctx context.Context, token string, node *tunnelv1.NodeInfo) (string, string, error) {
	if !strings.HasPrefix(token, NodeTokenPrefix) || len(token) > 256 {
		return "", "", tunnel.ErrInvalidToken
	}
	nodeID := ids.New(ids.Node)
	var targetID string
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rt, err := q.GetRegistrationTokenByHash(ctx, auth.HashToken(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return tunnel.ErrInvalidToken
		}
		if err != nil {
			return err
		}
		if rt.UsedAt.Valid || !rt.ExpiresAt.Time.After(s.clock.Now()) {
			return tunnel.ErrInvalidToken
		}
		if err := q.CreateTargetNode(ctx, sqlc.CreateTargetNodeParams{
			ID: nodeID, TenantID: rt.TenantID, TargetID: rt.TargetID,
			Hostname: truncate(node.GetHostname(), 255), AgentVersion: truncate(node.GetAgentVersion(), 64), Arch: effectiveNodeArch(node),
		}); err != nil {
			return err
		}
		if err := q.MarkRegistrationTokenUsed(ctx, sqlc.MarkRegistrationTokenUsedParams{ID: rt.ID, UsedAt: ts(s.clock.Now()), NodeID: text(nodeID)}); err != nil {
			return err
		}
		targetID = rt.TargetID
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: rt.TenantID, ActorType: audit.ActorSystem, ActorID: "node-enrollment",
			Action: "registerNode", ResourceType: "node", ResourceID: nodeID,
			Params: map[string]any{"target_id": rt.TargetID, "token_id": rt.ID, "hostname": node.GetHostname()},
		})
	})
	if err != nil {
		if errors.Is(err, tunnel.ErrInvalidToken) {
			return "", "", err
		}
		return "", "", fmt.Errorf("redeem registration token: %w", err)
	}
	return nodeID, targetID, nil
}

// NodeConnected 在节点连上隧道时调用：节点必须仍然存在（被移除的节点即使证书有效也被拒绝），
// 并记录 Hello 中上报的能力（需求文档 §8.7"能力上报"）。
func (s *NodeService) NodeConnected(ctx context.Context, nodeID, _ string, hello *tunnelv1.Hello) (time.Time, error) {
	c, err := nodeCapabilitiesOf(nodeID, hello.GetNode())
	if err != nil {
		return time.Time{}, err
	}
	// 截断到 PostgreSQL 的微秒精度：断开时按这个值做相等比较。
	connectedAt := s.clock.Now().Truncate(time.Microsecond)
	// 单条 UPDATE 同时完成"节点仍存在"的检查与写入：与删除并发时不会把已删除的节点标记为在线。
	err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		n, err := q.UpdateNodeOnConnect(ctx, sqlc.UpdateNodeOnConnectParams{
			ID: c.ID, Hostname: c.Hostname, AgentVersion: c.AgentVersion, Os: c.Os, Arch: c.Arch, Kernel: c.Kernel,
			FormFactor: c.FormFactor, Kvm: c.Kvm, SandboxRuntimes: c.SandboxRuntimes, CgroupVersion: c.CgroupVersion,
			Capacity: c.Capacity, ConnectedAt: ts(connectedAt), Cluster: c.Cluster, External: c.External,
			DurableStopAck: c.DurableStopAck,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("node %s: %w", nodeID, tunnel.ErrNodeRemoved)
		}
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	return connectedAt, nil
}

// nodeInfo 记录节点在连接期间重新上报的能力（例如注册了 runsc、增删了 RuntimeClass）：校验与截断同连接时，
// 只更新能力列，不改连接时间与防火墙状态；并通过 session_connected_at 校验连接代次，防止旧连接迟到的 NodeInfo
// 覆写已重连新会话的 durable_stop_ack（D-126）。
func (s *NodeService) nodeInfo(ctx context.Context, nodeID string, info *tunnelv1.NodeInfo) error {
	c, err := nodeCapabilitiesOf(nodeID, info)
	if err != nil {
		return err
	}
	if connectedAt, ok := tunnel.SessionConnectedAt(ctx); ok {
		c.SessionConnectedAt = ts(connectedAt)
	}
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		n, err := q.UpdateNodeInfo(ctx, c)
		if err != nil {
			return err
		}
		if n == 0 {
			if c.SessionConnectedAt.Valid {
				if _, gerr := q.GetNodeByID(ctx, nodeID); errors.Is(gerr, pgx.ErrNoRows) {
					return fmt.Errorf("node %s: %w", nodeID, tunnel.ErrNodeRemoved)
				} else if gerr != nil {
					return gerr
				}
				// 节点仍存在但 connected_at 已切换到更新的连接：静默忽略来自已取代旧连接的迟到 NodeInfo。
				return nil
			}
			return fmt.Errorf("node %s: %w", nodeID, tunnel.ErrNodeRemoved)
		}
		return nil
	})
}

// nodeCapabilitiesOf 把节点上报的 NodeInfo 转为能力列（Hello 与连接期间的更新共用）。
func nodeCapabilitiesOf(nodeID string, n *tunnelv1.NodeInfo) (sqlc.UpdateNodeInfoParams, error) {
	capacity, err := json.Marshal(resources(n.GetCapacity()))
	if err != nil {
		return sqlc.UpdateNodeInfoParams{}, err
	}
	runtimes, err := normalizeRuntimes(n.GetSandboxRuntimes())
	if err != nil {
		return sqlc.UpdateNodeInfoParams{}, err
	}
	cluster, err := json.Marshal(clusterInfo(n.GetCluster()))
	if err != nil {
		return sqlc.UpdateNodeInfoParams{}, err
	}
	external, err := json.Marshal(resources(n.GetExternal()))
	if err != nil {
		return sqlc.UpdateNodeInfoParams{}, err
	}
	return sqlc.UpdateNodeInfoParams{
		ID: nodeID, Hostname: truncate(n.GetHostname(), 255), AgentVersion: truncate(n.GetAgentVersion(), 64),
		Os: truncate(n.GetOs(), 64), Arch: effectiveNodeArch(n), Kernel: truncate(n.GetKernel(), 128),
		FormFactor: truncate(n.GetFormFactor(), 32), Kvm: n.GetKvm(), SandboxRuntimes: runtimes,
		CgroupVersion: truncate(n.GetCgroupVersion(), 16), Capacity: capacity, Cluster: cluster, External: external,
		DurableStopAck: n.GetDurableStopAck(),
	}, nil
}

// NodeMessage 处理心跳、实例实际状态、指令结果与全量对账（B5）。
// 心跳更新不到节点（已被移除）时返回 ErrNodeRemoved，Hub 随即断开该节点的在线会话。
// 节点只能影响放置在它自己身上的实例与操作（查询按节点 ID 限定）。
func (s *NodeService) NodeMessage(ctx context.Context, nodeID string, msg *tunnelv1.AgentMessage) error {
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.AgentMessage_Heartbeat:
		return s.heartbeat(ctx, nodeID, m.Heartbeat)
	case *tunnelv1.AgentMessage_NodeInfo:
		return s.nodeInfo(ctx, nodeID, m.NodeInfo)
	case *tunnelv1.AgentMessage_Result:
		return s.result(ctx, nodeID, m.Result)
	case *tunnelv1.AgentMessage_Status:
		return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			node, err := q.GetNodeByID(ctx, nodeID)
			if errors.Is(err, pgx.ErrNoRows) {
				return tunnel.ErrNodeRemoved
			}
			if err != nil {
				return err
			}
			tenants, err := nodeInstanceTenants(ctx, q, node)
			if err != nil {
				return err
			}
			for _, tenantID := range tenants {
				if err := recordActual(ctx, q, tenantID, nodeID, m.Status, s.clock.Now()); err != nil {
					return err
				}
			}
			return nil
		})
	case *tunnelv1.AgentMessage_Reconcile:
		return s.reconcile(ctx, nodeID, m.Reconcile)
	case *tunnelv1.AgentMessage_EgressBlocks:
		return s.egressBlocks(ctx, nodeID, m.EgressBlocks)
	case *tunnelv1.AgentMessage_VolumeUsage:
		return s.volumeUsage(ctx, nodeID, m.VolumeUsage)
	case *tunnelv1.AgentMessage_ImageBuildStatus:
		if err := recordImageBuildStatus(ctx, s.store, s.audit, s.clock.Now(), nodeID, m.ImageBuildStatus); err != nil {
			return fmt.Errorf("record image build status of %s: %w", m.ImageBuildStatus.GetBuildId(), err)
		}
		return nil
	case *tunnelv1.AgentMessage_ImageBuildLog:
		if err := appendImageBuildLog(ctx, s.store, nodeID, m.ImageBuildLog); err != nil {
			return fmt.Errorf("store image build log of %s: %w", m.ImageBuildLog.GetBuildId(), err)
		}
		return nil
	}
	return nil
}

// maxUsagePerReport 是一次卷用量上报最多保存的实例数。
const maxUsagePerReport = 2000

// volumeUsage 保存节点上报的卷用量采样（用量计量 G7）：只接受该节点上的实例；采样时间用控制面时钟（不信任节点时钟）。
func (s *NodeService) volumeUsage(ctx context.Context, nodeID string, m *tunnelv1.VolumeUsage) error {
	at := ts(s.clock.Now())
	items := m.GetInstances()
	if len(items) > maxUsagePerReport {
		items = items[:maxUsagePerReport]
	}
	for _, u := range items {
		if !ids.Valid(ids.Tenant, u.GetTenantId()) || !ids.Valid(ids.Instance, u.GetInstanceId()) || u.GetBytes() < 0 {
			continue
		}
		err := s.store.WithScope(ctx, store.Scope{TenantID: u.GetTenantId()}, func(q *sqlc.Queries) error {
			_, err := q.InsertStorageSample(ctx, sqlc.InsertStorageSampleParams{
				TenantID: u.GetTenantId(), InstanceID: u.GetInstanceId(), NodeID: text(nodeID), At: at, Bytes: float64(u.GetBytes()),
			})
			return err
		})
		if err != nil {
			return fmt.Errorf("store volume usage: %w", err)
		}
	}
	return nil
}

// maxBlocksPerReport 是一次上报最多保存的拦截记录数（节点每 10 秒上报一次）。
const maxBlocksPerReport = 500

// egressBlocks 保存节点上报的出站拦截记录（N5）：只接受该节点上的实例的记录，节点不能写入其他租户或节点的记录。
func (s *NodeService) egressBlocks(ctx context.Context, nodeID string, m *tunnelv1.EgressBlocks) error {
	return storeEgressBlocks(ctx, s.store, m, func(q *sqlc.Queries, tenantID, instanceID string) (blockInstance, error) {
		if ids.Valid(ids.CustomImageBuild, instanceID) {
			r, err := q.GetNodeImageBuildForBlock(ctx, sqlc.GetNodeImageBuildForBlockParams{TenantID: tenantID, ID: instanceID, BuilderNodeID: text(nodeID)})
			return blockInstance{ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID, OwnerID: r.OwnerID}, err
		}
		r, err := q.GetNodeInstanceForBlock(ctx, sqlc.GetNodeInstanceForBlockParams{TenantID: tenantID, ID: instanceID, NodeID: text(nodeID)})
		return blockInstance(r), err
	})
}

// blockInstance 是拦截记录所属的实例。
type blockInstance struct {
	ID, TenantID, ProjectID, OwnerID string
}

// storeEgressBlocks 保存一批出站拦截记录：lookup 校验记录所属实例（节点上的实例或隧道会话的实例），找不到的记录跳过。
// 字段长度截断；单条无效的记录跳过。
func storeEgressBlocks(ctx context.Context, st Store, m *tunnelv1.EgressBlocks, lookup func(q *sqlc.Queries, tenantID, instanceID string) (blockInstance, error)) error {
	blocks := m.GetBlocks()
	if len(blocks) > maxBlocksPerReport {
		blocks = blocks[:maxBlocksPerReport]
	}
	for _, b := range blocks {
		if !ids.Valid(ids.Tenant, b.GetTenantId()) || (!ids.Valid(ids.Instance, b.GetInstanceId()) && !ids.Valid(ids.CustomImageBuild, b.GetInstanceId())) {
			continue
		}
		err := st.WithScope(ctx, store.Scope{TenantID: b.GetTenantId()}, func(q *sqlc.Queries) error {
			inst, err := lookup(q, b.GetTenantId(), b.GetInstanceId())
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			first, last := time.Unix(b.GetFirstAtUnix(), 0).UTC(), time.Unix(b.GetLastAtUnix(), 0).UTC()
			if last.Before(first) {
				last = first
			}
			port := min(b.GetPort(), 65535)
			return q.InsertEgressBlock(ctx, sqlc.InsertEgressBlockParams{
				ID: ids.New(ids.EgressBlock), TenantID: inst.TenantID, ProjectID: inst.ProjectID, InstanceID: inst.ID,
				OwnerID: inst.OwnerID, Host: truncate(b.GetHost(), 253), Addr: truncate(b.GetAddr(), 64),
				Port: int32(port), Reason: truncate(b.GetReason(), 32), //nolint:gosec // port <= 65535
				Count: int32(min(b.GetCount(), 1<<30)), FirstSeenAt: ts(first), LastSeenAt: ts(last), //nolint:gosec // 已截断
			})
		})
		if err != nil {
			return fmt.Errorf("store egress block: %w", err)
		}
	}
	return nil
}

func (s *NodeService) heartbeat(ctx context.Context, nodeID string, hb *tunnelv1.Heartbeat) error {
	used, err := json.Marshal(resources(hb.GetUsed()))
	if err != nil {
		return err
	}
	var rows int64
	err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err = q.UpdateNodeHeartbeat(ctx, sqlc.UpdateNodeHeartbeatParams{
			ID: nodeID, Used: used, RunningInstances: hb.GetRunningInstances(), LastHeartbeatAt: ts(s.clock.Now()),
		})
		if err != nil || rows == 0 {
			return err
		}
		node, err := q.GetNodeByID(ctx, nodeID)
		if err != nil {
			return err
		}
		if hb.GetHostFirewall() == nil {
			_, err = q.MarkNodeFirewallUnknown(ctx, sqlc.MarkNodeFirewallUnknownParams{TenantID: node.TenantID, ID: node.ID})
			return err
		}
		return s.recordNodeFirewall(ctx, q, node, hb.GetHostFirewall())
	})
	if err != nil {
		return fmt.Errorf("record heartbeat of %s: %w", nodeID, err)
	}
	if rows == 0 {
		return tunnel.ErrNodeRemoved
	}
	if err := touchImageBuilds(ctx, s.store, s.clock.Now(), nodeID, hb.GetActiveBuilds()); err != nil {
		return fmt.Errorf("record active image builds of %s: %w", nodeID, err)
	}
	return nil
}

// result 记录指令结果。operation_id 的格式为 "<操作 ID>.<发送次数>"（lifecycle 控制器），过期的结果被忽略。
func (s *NodeService) result(ctx context.Context, nodeID string, r *tunnelv1.OperationResult) error {
	opID, attemptText, ok := strings.Cut(r.GetOperationId(), ".")
	attempt, err := strconv.ParseInt(attemptText, 10, 32)
	if !ok || err != nil || !ids.Valid(ids.Operation, opID) {
		return nil
	}
	result, detail := "ok", ""
	if !r.GetOk() {
		result, detail = "error", truncate(strings.TrimSpace(r.GetErrorCode()+": "+r.GetMessage()), 500)
	}
	err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.RecordOperationNodeResult(ctx, sqlc.RecordOperationNodeResultParams{
			ID: opID, Attempts: int32(attempt), NodeID: text(nodeID), NodeResult: result, NodeError: detail, //nolint:gosec // ParseInt 限定 32 位
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("record result of %s from %s: %w", opID, nodeID, err)
	}
	return nil
}

const (
	nodeRecoveryBaseDelay    = 15 * time.Second
	nodeRecoveryMaxDelay     = 15 * time.Minute
	nodeRecoveryStableWindow = 5 * time.Minute
)

func recordActual(ctx context.Context, q *sqlc.Queries, tenantID, nodeID string, st *tunnelv1.InstanceStatus, observedAt time.Time) error {
	if !ids.Valid(ids.Instance, st.GetInstanceId()) {
		return nil
	}
	_, err := q.RecordInstanceActualState(ctx, sqlc.RecordInstanceActualStateParams{
		TenantID: tenantID, ID: st.GetInstanceId(), NodeID: text(nodeID),
		ActualState: truncate(st.GetState(), 32), ActualDetail: truncate(st.GetDetail(), 255),
		ObservedAt: ts(observedAt), StableBefore: ts(observedAt.Add(-nodeRecoveryStableWindow)),
		RecoveryBaseSeconds: nodeRecoveryBaseDelay.Seconds(), RecoveryMaxSeconds: nodeRecoveryMaxDelay.Seconds(),
	})
	return err
}

// reconcile 处理全量对账：更新报告中实例的实际状态，节点上没有的实例标记为 missing。
func (s *NodeService) reconcile(ctx context.Context, nodeID string, r *tunnelv1.ReconcileReport) error {
	reported := make([]string, 0, len(r.GetInstances()))
	for _, st := range r.GetInstances() {
		if ids.Valid(ids.Instance, st.GetInstanceId()) {
			reported = append(reported, st.GetInstanceId())
		}
	}
	var tenants []string
	observedAt := s.clock.Now()
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		node, err := q.GetNodeByID(ctx, nodeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return tunnel.ErrNodeRemoved
		}
		if err != nil {
			return err
		}
		if tenants, err = nodeInstanceTenants(ctx, q, node); err != nil {
			return err
		}
		for _, tenantID := range tenants {
			for _, st := range r.GetInstances() {
				if err := recordActual(ctx, q, tenantID, nodeID, st, observedAt); err != nil {
					return err
				}
			}
			if err := q.MarkUnreportedInstancesMissing(ctx, sqlc.MarkUnreportedInstancesMissingParams{
				TenantID: tenantID, NodeID: text(nodeID), ReportedIds: reported, ObservedAt: ts(observedAt),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile %s: %w", nodeID, err)
	}
	for _, tenantID := range tenants {
		if err := s.recoverStoppedInstances(ctx, tenantID, nodeID); err != nil {
			return fmt.Errorf("recover instances on %s: %w", nodeID, err)
		}
	}
	return nil
}

// nodeInstanceTenants 返回节点上的实例所属的租户：自有节点就是节点的租户；平台资源池的节点承载多个租户的实例（M6 R）。
func nodeInstanceTenants(ctx context.Context, q *sqlc.Queries, node sqlc.TargetNode) ([]string, error) {
	if node.TenantID != ids.PoolTenant {
		return []string{node.TenantID}, nil
	}
	tenants, err := q.ListNodeInstanceTenants(ctx, text(node.ID))
	if err != nil {
		return nil, fmt.Errorf("list tenants on pool node %s: %w", node.ID, err)
	}
	return tenants, nil
}

func (s *NodeService) recoverStoppedInstances(ctx context.Context, tenantID, nodeID string) error {
	now := s.clock.Now()
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		instances, err := q.ListNodeRecoveryInstances(ctx, sqlc.ListNodeRecoveryInstancesParams{
			TenantID: tenantID,
			NodeID:   text(nodeID),
			AsOf:     ts(now),
		})
		if err != nil {
			return err
		}
		for _, inst := range instances {
			op, _, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestart, domain.StateRestarting,
				lifecycle.Actor{System: true}, "")
			if errors.Is(err, domain.ErrOperationInProgress) {
				continue
			}
			if err != nil {
				return err
			}
			attempts := inst.NodeRecoveryAttempts + 1
			next := now.Add(nodeRecoveryDelay(attempts))
			if err := q.AdvanceNodeRecoveryBackoff(ctx, sqlc.AdvanceNodeRecoveryBackoffParams{
				TenantID: tenantID, ID: inst.ID, NodeID: text(nodeID), Attempts: attempts,
				NotBefore: ts(next), UpdatedAt: ts(now),
			}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "node-recovery",
				Action: "restartInstance", ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{
					"reason": "node_reconcile", "node_id": nodeID, "operation_id": op.ID,
					"recovery_attempt": attempts, "retry_not_before": next,
				},
			}); err != nil {
				return err
			}
			s.logger.InfoContext(ctx, "recovering instance after node restart",
				"tenant_id", tenantID, "node_id", nodeID, "instance_id", inst.ID, "operation_id", op.ID)
		}
		return nil
	})
}

func nodeRecoveryDelay(attempts int32) time.Duration {
	delay := nodeRecoveryBaseDelay
	for range max(attempts, 0) {
		if delay >= nodeRecoveryMaxDelay/2 {
			return nodeRecoveryMaxDelay
		}
		delay *= 2
	}
	return min(delay, nodeRecoveryMaxDelay)
}

// NodeDisconnected 记录断开；节点状态按心跳时间计算，宽限期内仍为 Ready（需求文档 §7.5）。节点已以新会话重连
// （connected_at 不再是本会话写入的值）时不改动。
func (s *NodeService) NodeDisconnected(ctx context.Context, nodeID string, connectedAt time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.MarkNodeDisconnected(ctx, sqlc.MarkNodeDisconnectedParams{ID: nodeID, ConnectedAt: ts(connectedAt)})
	}); err != nil {
		s.logger.Warn("record node disconnect", "node_id", nodeID, "error", err)
	}
}

type resourceJSON struct {
	CPUMillis   int64 `json:"cpu_millis"`
	MemoryBytes int64 `json:"memory_bytes"`
	DiskBytes   int64 `json:"disk_bytes"`
}

func resources(r *tunnelv1.Resources) resourceJSON {
	return resourceJSON{CPUMillis: r.GetCpuMillis(), MemoryBytes: r.GetMemoryBytes(), DiskBytes: r.GetDiskBytes()}
}

func truncate(s string, n int) string {
	if len(s) > n {
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		return s[:n]
	}
	return s
}

const maxSandboxRuntimes = 64

func normalizeRuntimes(in []string) ([]string, error) {
	if len(in) > maxSandboxRuntimes {
		return nil, fmt.Errorf("node reports too many sandbox runtimes: %d (maximum %d)", len(in), maxSandboxRuntimes)
	}
	out := make([]string, len(in))
	for i, runtime := range in {
		out[i] = truncate(runtime, 64)
	}
	return out, nil
}

// ClusterInfo 是 K8s / K3s 目标的 Operator 上报的集群信息（M2 K5），保存在 target_nodes.cluster，Docker 节点为空。
// JSON 字段与 openapi.yaml 的 ClusterInfo 一致。
type ClusterInfo struct {
	Version        string                `json:"version,omitempty"`
	NodesTruncated *bool                 `json:"nodes_truncated,omitempty"`
	NodeCount      *int                  `json:"node_count,omitempty"`
	ReadyNodeCount *int                  `json:"ready_node_count,omitempty"`
	ReadyArches    *[]string             `json:"ready_arches,omitempty"`
	Nodes          []ClusterNode         `json:"nodes,omitempty"`
	StorageClasses []ClusterStorageClass `json:"storage_classes,omitempty"`
	RuntimeClasses []ClusterRuntimeClass `json:"runtime_classes,omitempty"`
}

// ClusterNode 是集群中的一个节点。
type ClusterNode struct {
	Name             string            `json:"name"`
	Ready            bool              `json:"ready"`
	Arch             string            `json:"arch"`
	OSImage          string            `json:"os_image"`
	Kernel           string            `json:"kernel"`
	ContainerRuntime string            `json:"container_runtime"`
	Allocatable      resourceJSON      `json:"allocatable"`
	Labels           map[string]string `json:"labels,omitempty"`
	// Requested 是绑定到该节点的 Pod 的资源请求之和（旧版 Operator 不上报，为 0）。
	Requested resourceJSON `json:"requested"`
}

// ClusterStorageClass 是集群中的 StorageClass。
type ClusterStorageClass struct {
	Name           string `json:"name"`
	Provisioner    string `json:"provisioner"`
	IsDefault      bool   `json:"is_default"`
	AllowExpansion bool   `json:"allow_expansion"`
}

// ClusterRuntimeClass 是集群中的 RuntimeClass。
type ClusterRuntimeClass struct {
	Name    string `json:"name"`
	Handler string `json:"handler"`
}

// 集群信息的上限：防止异常或恶意的上报撑大节点行。
const (
	maxClusterNodes   = 500
	maxClusterClasses = 100
	maxNodeLabels     = 64
)

func effectiveNodeArch(n *tunnelv1.NodeInfo) string {
	c := n.GetCluster()
	if c == nil || len(c.GetNodes()) == 0 {
		return truncate(n.GetArch(), 32)
	}
	var readyArches, allArches []string
	for _, cn := range c.GetNodes() {
		for _, a := range domain.SplitArches(truncate(cn.GetArch(), 32)) {
			if !slices.Contains(allArches, a) {
				allArches = append(allArches, a)
			}
			if cn.GetReady() && !slices.Contains(readyArches, a) {
				readyArches = append(readyArches, a)
			}
		}
	}
	chosen := readyArches
	if len(chosen) == 0 {
		chosen = allArches
	}
	if len(chosen) == 0 {
		return truncate(n.GetArch(), 32)
	}
	slices.Sort(chosen)
	return truncate(strings.Join(chosen, ","), 32)
}

func clusterInfo(c *tunnelv1.ClusterInfo) ClusterInfo {
	if c == nil {
		return ClusterInfo{}
	}
	allNodes := c.GetNodes()
	nodeCount := len(allNodes)
	out := ClusterInfo{
		Version: truncate(c.GetVersion(), 64),
	}
	if nodeCount > 0 {
		readyNodeCount := 0
		readyArches := []string{}
		for _, cn := range allNodes {
			if !cn.GetReady() {
				continue
			}
			readyNodeCount++
			for _, a := range domain.SplitArches(truncate(cn.GetArch(), 32)) {
				if !slices.Contains(readyArches, a) {
					readyArches = append(readyArches, a)
				}
			}
		}
		slices.Sort(readyArches)
		truncated := nodeCount > maxClusterNodes
		out.NodesTruncated = &truncated
		out.NodeCount = &nodeCount
		out.ReadyNodeCount = &readyNodeCount
		out.ReadyArches = &readyArches
	}
	for _, n := range allNodes[:min(nodeCount, maxClusterNodes)] {
		labels := map[string]string{}
		for k, v := range n.GetLabels() {
			if len(labels) >= maxNodeLabels {
				break
			}
			labels[truncate(k, 253)] = truncate(v, 63)
		}
		out.Nodes = append(out.Nodes, ClusterNode{
			Name: truncate(n.GetName(), 253), Ready: n.GetReady(), Arch: truncate(n.GetArch(), 32), OSImage: truncate(n.GetOsImage(), 128),
			Kernel: truncate(n.GetKernel(), 128), ContainerRuntime: truncate(n.GetContainerRuntime(), 128),
			Allocatable: resources(n.GetAllocatable()), Labels: labels, Requested: resources(n.GetRequested()),
		})
	}
	for _, sc := range c.GetStorageClasses()[:min(len(c.GetStorageClasses()), maxClusterClasses)] {
		out.StorageClasses = append(out.StorageClasses, ClusterStorageClass{
			Name: truncate(sc.GetName(), 253), Provisioner: truncate(sc.GetProvisioner(), 253), IsDefault: sc.GetIsDefault(), AllowExpansion: sc.GetAllowExpansion(),
		})
	}
	for _, rc := range c.GetRuntimeClasses()[:min(len(c.GetRuntimeClasses()), maxClusterClasses)] {
		out.RuntimeClasses = append(out.RuntimeClasses, ClusterRuntimeClass{Name: truncate(rc.GetName(), 253), Handler: truncate(rc.GetHandler(), 63)})
	}
	return out
}
