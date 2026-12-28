package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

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

type NodeService struct {
	store  Store
	audit  *audit.Recorder
	clock  clock.Clock
	queue  *lifecycle.Queue
	tr     *i18n.Translator
	logger *slog.Logger
}

func NewNodeService(s Store, rec *audit.Recorder, c clock.Clock, queue *lifecycle.Queue, tr *i18n.Translator, logger *slog.Logger) *NodeService {
	return &NodeService{store: s, audit: rec, clock: c, queue: queue, tr: tr, logger: logger}
}

var (
	_ tunnel.TokenRedeemer = (*NodeService)(nil)
	_ tunnel.NodeHandler   = (*NodeService)(nil)
)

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

func (s *NodeService) NodeConnected(ctx context.Context, nodeID, _ string, hello *tunnelv1.Hello) (time.Time, error) {
	c, err := nodeCapabilitiesOf(nodeID, hello.GetNode())
	if err != nil {
		return time.Time{}, err
	}
	// external: PostgreSQL timestamptz stores microsecond precision, so truncate before equality comparisons on disconnect.
	connectedAt := s.clock.Now().Truncate(time.Microsecond)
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
		return updateNodeMigrationIdentity(ctx, q, nodeID, hello.GetNode())
	})
	if err != nil {
		return time.Time{}, err
	}
	return connectedAt, nil
}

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
				return nil
			}
			return fmt.Errorf("node %s: %w", nodeID, tunnel.ErrNodeRemoved)
		}
		return updateNodeMigrationIdentity(ctx, q, nodeID, info)
	})
}

func updateNodeMigrationIdentity(ctx context.Context, q *sqlc.Queries, nodeID string, info *tunnelv1.NodeInfo) error {
	if info == nil {
		return nil
	}
	if info.GetMigrationProtocolVersion() == 0 && info.GetLinuxMachineId() == "" && info.GetStorageDomainId() == "" {
		return nil
	}
	mid := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(info.GetLinuxMachineId()), "-", ""))
	if mid != "" && !validLinuxMachineIDRE.MatchString(mid) {
		mid = ""
	}
	return q.UpdateTargetNodeMigrationIdentity(ctx, sqlc.UpdateTargetNodeMigrationIdentityParams{
		ID:                       nodeID,
		MigrationProtocolVersion: int32(min(info.GetMigrationProtocolVersion(), math.MaxInt32)), //nolint:gosec // bounded by math.MaxInt32
		LinuxMachineID:           mid,
		StorageDomainID:          truncate(strings.TrimSpace(info.GetStorageDomainId()), 128),
	})
}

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

func (s *NodeService) NodeMessage(ctx context.Context, nodeID string, msg *tunnelv1.AgentMessage) error {
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.AgentMessage_Heartbeat:
		return s.heartbeat(ctx, nodeID, m.Heartbeat)
	case *tunnelv1.AgentMessage_NodeInfo:
		return s.nodeInfo(ctx, nodeID, m.NodeInfo)
	case *tunnelv1.AgentMessage_Result:
		return s.result(ctx, nodeID, m.Result)
	case *tunnelv1.AgentMessage_Status:
		return s.recordStatus(ctx, nodeID, m.Status)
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

const maxUsagePerReport = 2000

func (s *NodeService) volumeUsage(ctx context.Context, nodeID string, m *tunnelv1.VolumeUsage) error {
	at := ts(s.clock.Now())
	items := m.GetInstances()
	if len(items) > maxUsagePerReport {
		items = items[:maxUsagePerReport]
	}
	tenantIDs := make([]string, 0, len(items))
	instanceIDs := make([]string, 0, len(items))
	bytesList := make([]float64, 0, len(items))
	for _, u := range items {
		if !ids.Valid(ids.Tenant, u.GetTenantId()) || !ids.Valid(ids.Instance, u.GetInstanceId()) || u.GetBytes() < 0 {
			continue
		}
		tenantIDs = append(tenantIDs, u.GetTenantId())
		instanceIDs = append(instanceIDs, u.GetInstanceId())
		bytesList = append(bytesList, float64(u.GetBytes()))
	}
	if len(tenantIDs) == 0 {
		return nil
	}
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.InsertStorageSamplesBatch(ctx, sqlc.InsertStorageSamplesBatchParams{
			At: at, NodeID: nodeID, TenantIds: tenantIDs, InstanceIds: instanceIDs, Bytes: bytesList,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("store volume usage: %w", err)
	}
	return nil
}

const maxBlocksPerReport = 500

type egressBlockBatch struct {
	ids          []string
	tenantIDs    []string
	targetIDs    []string
	hosts        []string
	addrs        []string
	ports        []int32
	reasons      []string
	counts       []int32
	firstSeenAts []pgtype.Timestamptz
	lastSeenAts  []pgtype.Timestamptz
}

func (b *egressBlockBatch) appendBlock(blk *tunnelv1.EgressBlock) {
	first, last := time.Unix(blk.GetFirstAtUnix(), 0).UTC(), time.Unix(blk.GetLastAtUnix(), 0).UTC()
	if last.Before(first) {
		last = first
	}
	port := min(blk.GetPort(), 65535)
	b.ids = append(b.ids, ids.New(ids.EgressBlock))
	b.tenantIDs = append(b.tenantIDs, blk.GetTenantId())
	b.targetIDs = append(b.targetIDs, blk.GetInstanceId())
	b.hosts = append(b.hosts, sanitizePGText(blk.GetHost(), 253))
	b.addrs = append(b.addrs, sanitizePGText(blk.GetAddr(), 64))
	b.ports = append(b.ports, int32(port)) //nolint:gosec // port <= 65535
	b.reasons = append(b.reasons, sanitizePGText(blk.GetReason(), 32))
	b.counts = append(b.counts, int32(min(blk.GetCount(), 1<<30))) //nolint:gosec // 已截断
	b.firstSeenAts = append(b.firstSeenAts, ts(first))
	b.lastSeenAts = append(b.lastSeenAts, ts(last))
}

func prepareEgressBlockBatches(m *tunnelv1.EgressBlocks, includeBuilds bool) (instBatch, buildBatch egressBlockBatch) {
	blocks := m.GetBlocks()
	if len(blocks) > maxBlocksPerReport {
		blocks = blocks[:maxBlocksPerReport]
	}
	for _, blk := range blocks {
		if !ids.Valid(ids.Tenant, blk.GetTenantId()) {
			continue
		}
		switch {
		case ids.Valid(ids.Instance, blk.GetInstanceId()):
			instBatch.appendBlock(blk)
		case includeBuilds && ids.Valid(ids.CustomImageBuild, blk.GetInstanceId()):
			buildBatch.appendBlock(blk)
		}
	}
	return instBatch, buildBatch
}

func (s *NodeService) egressBlocks(ctx context.Context, nodeID string, m *tunnelv1.EgressBlocks) error {
	instBatch, buildBatch := prepareEgressBlockBatches(m, true)
	if len(instBatch.ids) == 0 && len(buildBatch.ids) == 0 {
		return nil
	}
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		if len(instBatch.ids) > 0 {
			if _, err := q.InsertNodeInstanceEgressBlocksBatch(ctx, sqlc.InsertNodeInstanceEgressBlocksBatchParams{
				NodeID: nodeID, Ids: instBatch.ids, TenantIds: instBatch.tenantIDs, InstanceIds: instBatch.targetIDs,
				Hosts: instBatch.hosts, Addrs: instBatch.addrs, Ports: instBatch.ports, Reasons: instBatch.reasons,
				Counts: instBatch.counts, FirstSeenAts: instBatch.firstSeenAts, LastSeenAts: instBatch.lastSeenAts,
			}); err != nil {
				return err
			}
		}
		if len(buildBatch.ids) > 0 {
			if _, err := q.InsertNodeImageBuildEgressBlocksBatch(ctx, sqlc.InsertNodeImageBuildEgressBlocksBatchParams{
				BuilderNodeID: nodeID, Ids: buildBatch.ids, TenantIds: buildBatch.tenantIDs, BuildIds: buildBatch.targetIDs,
				Hosts: buildBatch.hosts, Addrs: buildBatch.addrs, Ports: buildBatch.ports, Reasons: buildBatch.reasons,
				Counts: buildBatch.counts, FirstSeenAts: buildBatch.firstSeenAts, LastSeenAts: buildBatch.lastSeenAts,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("store egress block: %w", err)
	}
	return nil
}

func (s *NodeService) heartbeat(ctx context.Context, nodeID string, hb *tunnelv1.Heartbeat) error {
	used, err := json.Marshal(resources(hb.GetUsed()))
	if err != nil {
		return err
	}
	var removed bool
	err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		removed = false
		node, err := q.UpdateNodeHeartbeat(ctx, sqlc.UpdateNodeHeartbeatParams{
			ID: nodeID, Used: used, RunningInstances: hb.GetRunningInstances(), LastHeartbeatAt: ts(s.clock.Now()),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			removed = true
			return nil
		}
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
	if removed {
		return tunnel.ErrNodeRemoved
	}
	if err := touchImageBuilds(ctx, s.store, s.clock.Now(), nodeID, hb.GetActiveBuilds()); err != nil {
		return fmt.Errorf("record active image builds of %s: %w", nodeID, err)
	}
	return nil
}

var errStaleNodeReceipt = errors.New("stale node receipt")

func (s *NodeService) result(ctx context.Context, nodeID string, r *tunnelv1.OperationResult) error {
	if r.GetMigrationLeaseRole() != tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED {
		return s.migrationResult(ctx, nodeID, r)
	}
	opID, attemptText, ok := strings.Cut(r.GetOperationId(), ".")
	attempt, err := strconv.ParseInt(attemptText, 10, 32)
	if !ok || err != nil || attempt <= 0 || strconv.FormatInt(attempt, 10) != attemptText || !ids.Valid(ids.Operation, opID) {
		return nil
	}
	result, detail := "ok", ""
	if !r.GetOk() {
		result, detail = "error", truncate(strings.TrimSpace(r.GetErrorCode()+": "+r.GetMessage()), 500)
	}
	if r.GetDataGeneration() < 0 || (r.GetDataOwnerOpId() != "" && !ids.Valid(ids.Operation, r.GetDataOwnerOpId())) ||
		(r.GetOk() && !r.GetDataVerified() && (r.GetDataOwnerOpId() != "" || r.GetDataGeneration() != 0)) ||
		(r.GetDataVerified() && (!r.GetOk() || r.GetStorageAbsentVerified() || r.GetDataOwnerOpId() == "")) {
		return nil
	}
	var generation int32
	var owner string
	if r.GetDataVerified() || (!r.GetOk() && r.GetErrorCode() == lifecycle.ReasonHostFirewallUnhealthy && r.GetDataOwnerOpId() == opID) {
		generation, owner = r.GetDataGeneration(), r.GetDataOwnerOpId()
	}
	err = s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		row, err := q.RecordOperationNodeResultWithProof(ctx, sqlc.RecordOperationNodeResultWithProofParams{
			ID:                    opID,
			Attempts:              int32(attempt), //nolint:gosec // ParseInt 限定 32 位
			NodeID:                text(nodeID),
			NodeResult:            result,
			NodeError:             detail,
			StorageAbsentVerified: r.GetOk() && r.GetStorageAbsentVerified(),
			NodeDataGeneration:    generation,
			NodeDataOwnerOpID:     owner,
			NodeDataVerified:      r.GetOk() && r.GetDataVerified(),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errStaleNodeReceipt
		}
		if err != nil {
			return err
		}
		ensure := row.Phase == "await_ensure" || row.Phase == "await_snapshot_ensure"
		protected := ensure && row.DataClass != domain.DataClassEphemeral && row.DataOwnerOpID != ""
		if row.NodeDataVerified != (r.GetOk() && protected) {
			return errStaleNodeReceipt
		}
		if row.NodeDataOwnerOpID != "" || row.NodeDataGeneration != 0 {
			if !protected || row.NodeDataGeneration != row.DataGeneration || row.NodeDataOwnerOpID != row.DataOwnerOpID {
				return errStaleNodeReceipt
			}
		}
		if row.NodeDataVerified {
			op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: row.TenantID, ID: row.ID})
			if err != nil {
				return err
			}
			if op.CancelRequestedAt.Valid || op.WithdrawReason != "" {
				return errStaleNodeReceipt
			}
			n, err := q.MarkInstanceDataVerified(ctx, sqlc.MarkInstanceDataVerifiedParams{
				TenantID: row.TenantID, ID: row.InstanceID, DataGeneration: row.DataGeneration, DataOwnerOpID: row.DataOwnerOpID,
			})
			if err != nil {
				return err
			}
			if n != 1 {
				return errStaleNodeReceipt
			}
		}
		if !r.GetOk() || row.Phase != "await_delete" || !row.NodeStorageAbsentVerified || row.DataClass != domain.DataClassEphemeral || row.Type != lifecycle.OpPurge {
			return nil
		}
		if !row.TargetID.Valid || row.TargetID.String == "" {
			return nil
		}
		target, terr := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: row.TenantID, ID: row.TargetID.String})
		if errors.Is(terr, pgx.ErrNoRows) {
			target, terr = q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: ids.PoolTenant, ID: row.TargetID.String})
		}
		if terr != nil {
			if errors.Is(terr, pgx.ErrNoRows) {
				return nil
			}
			return terr
		}
		if target.Type == "kubernetes" && target.AccessMode == AccessModeAPI {
			return nil
		}
		_, err = q.RecordEphemeralLeaseVerifiedAttempt(ctx, sqlc.RecordEphemeralLeaseVerifiedAttemptParams{
			TenantID:       row.TenantID,
			InstanceID:     row.InstanceID,
			AttemptID:      r.GetOperationId(),
			DataGeneration: row.DataGeneration,
		})
		return err
	})
	if errors.Is(err, errStaleNodeReceipt) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record result of %s from %s: %w", opID, nodeID, err)
	}
	if s.queue != nil {
		go s.queue.WakeOperation(context.WithoutCancel(ctx), opID)
	}
	return nil
}

const (
	nodeRecoveryBaseDelay    = 15 * time.Second
	nodeRecoveryMaxDelay     = 15 * time.Minute
	nodeRecoveryStableWindow = 5 * time.Minute
)

func (s *NodeService) recordStatus(ctx context.Context, nodeID string, st *tunnelv1.InstanceStatus) error {
	observedAt := s.clock.Now()
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		node, err := q.GetNodeByID(ctx, nodeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return tunnel.ErrNodeRemoved
		}
		if err != nil {
			return err
		}
		if !ids.Valid(ids.Instance, st.GetInstanceId()) {
			return nil
		}
		if node.TenantID == ids.PoolTenant {
			_, err := q.RecordPoolNodeInstanceActualState(ctx, sqlc.RecordPoolNodeInstanceActualStateParams{
				ID: st.GetInstanceId(), NodeID: nodeID,
				ActualState: truncate(st.GetState(), 32), ActualDetail: truncate(st.GetDetail(), 255),
				ObservedAt: ts(observedAt), StableBefore: ts(observedAt.Add(-nodeRecoveryStableWindow)),
				RecoveryBaseSeconds: nodeRecoveryBaseDelay.Seconds(), RecoveryMaxSeconds: nodeRecoveryMaxDelay.Seconds(),
			})
			return err
		}
		return recordActual(ctx, q, node.TenantID, nodeID, st, observedAt)
	})
}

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

func prepareReconcileStatuses(instances []*tunnelv1.InstanceStatus) (idsList, states, details []string) {
	if len(instances) == 0 {
		return []string{}, nil, nil
	}
	idxByID := make(map[string]int, len(instances))
	idsList = make([]string, 0, len(instances))
	states = make([]string, 0, len(instances))
	details = make([]string, 0, len(instances))
	for _, st := range instances {
		id := st.GetInstanceId()
		if !ids.Valid(ids.Instance, id) {
			continue
		}
		state := sanitizePGText(st.GetState(), 32)
		detail := sanitizePGText(st.GetDetail(), 255)
		if idx, exists := idxByID[id]; exists {
			states[idx] = state
			details[idx] = detail
			continue
		}
		idxByID[id] = len(idsList)
		idsList = append(idsList, id)
		states = append(states, state)
		details = append(details, detail)
	}
	return idsList, states, details
}

func (s *NodeService) reconcile(ctx context.Context, nodeID string, r *tunnelv1.ReconcileReport) error {
	reported, states, details := prepareReconcileStatuses(r.GetInstances())
	var recoveryTenants []string
	observedAt := s.clock.Now()
	stableBefore := observedAt.Add(-nodeRecoveryStableWindow)
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		node, err := q.GetNodeByID(ctx, nodeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return tunnel.ErrNodeRemoved
		}
		if err != nil {
			return err
		}
		if node.TenantID == ids.PoolTenant {
			if len(reported) > 0 {
				if _, err := q.RecordPoolNodeInstancesActualStateBatch(ctx, sqlc.RecordPoolNodeInstancesActualStateBatchParams{
					NodeID: nodeID, Ids: reported, ActualStates: states, ActualDetails: details,
					ObservedAt: ts(observedAt), StableBefore: ts(stableBefore),
					RecoveryBaseSeconds: nodeRecoveryBaseDelay.Seconds(), RecoveryMaxSeconds: nodeRecoveryMaxDelay.Seconds(),
				}); err != nil {
					return err
				}
			}
			if err := q.MarkPoolNodeUnreportedInstancesMissing(ctx, sqlc.MarkPoolNodeUnreportedInstancesMissingParams{
				NodeID: nodeID, ReportedIds: reported, ObservedAt: ts(observedAt),
			}); err != nil {
				return err
			}
			if node.FirewallHealthy {
				recoveryNow := s.clock.Now()
				if recoveryTenants, err = q.ListPoolNodeRecoveryTenants(ctx, sqlc.ListPoolNodeRecoveryTenantsParams{
					NodeID: nodeID, AsOf: ts(recoveryNow),
				}); err != nil {
					return err
				}
			}
			return nil
		}
		if len(reported) > 0 {
			if _, err := q.RecordTenantNodeInstancesActualStateBatch(ctx, sqlc.RecordTenantNodeInstancesActualStateBatchParams{
				TenantID: node.TenantID, NodeID: nodeID, Ids: reported, ActualStates: states, ActualDetails: details,
				ObservedAt: ts(observedAt), StableBefore: ts(stableBefore),
				RecoveryBaseSeconds: nodeRecoveryBaseDelay.Seconds(), RecoveryMaxSeconds: nodeRecoveryMaxDelay.Seconds(),
			}); err != nil {
				return err
			}
		}
		if err := q.MarkUnreportedInstancesMissing(ctx, sqlc.MarkUnreportedInstancesMissingParams{
			TenantID: node.TenantID, NodeID: text(nodeID), ReportedIds: reported, ObservedAt: ts(observedAt),
		}); err != nil {
			return err
		}
		if node.FirewallHealthy {
			recoveryNow := s.clock.Now()
			hasDue, err := q.HasTenantNodeRecoveryInstances(ctx, sqlc.HasTenantNodeRecoveryInstancesParams{
				TenantID: node.TenantID, NodeID: nodeID, AsOf: ts(recoveryNow),
			})
			if err != nil {
				return err
			}
			if hasDue {
				recoveryTenants = []string{node.TenantID}
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile %s: %w", nodeID, err)
	}
	for _, tenantID := range recoveryTenants {
		if err := s.recoverStoppedInstances(ctx, tenantID, nodeID); err != nil {
			return fmt.Errorf("recover instances on %s: %w", nodeID, err)
		}
	}
	return nil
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
			var (
				op     sqlc.Operation
				action string
				reason string
				params map[string]any
			)
			if inst.ActualState == "running" && inst.ActualDetail == "identity_missing" {
				op, _, err = lifecycle.BeginIdentityRepair(ctx, q, tx, s.queue, inst, lifecycle.Actor{System: true}, "")
				action, reason = "startInstance", "identity_missing"
				params = map[string]any{
					"reason": reason, "in_place_identity_repair": true, "node_id": nodeID, "operation_id": op.ID,
				}
			} else {
				op, _, err = lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestart, domain.StateRestarting,
					lifecycle.Actor{System: true}, "")
				action, reason = "restartInstance", "node_reconcile"
				params = map[string]any{
					"reason": reason, "node_id": nodeID, "operation_id": op.ID,
				}
			}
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
			params["recovery_attempt"] = attempts
			params["retry_not_before"] = next
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "node-recovery",
				Action: action, ResourceType: "instance", ResourceID: inst.ID,
				Params: params,
			}); err != nil {
				return err
			}
			s.logger.InfoContext(ctx, "recovering instance after node reconcile",
				"tenant_id", tenantID, "node_id", nodeID, "instance_id", inst.ID, "operation_id", op.ID, "reason", reason)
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

func sanitizePGText(s string, maxBytes int) string {
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return truncate(s, maxBytes)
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

type ClusterNode struct {
	Name             string            `json:"name"`
	Ready            bool              `json:"ready"`
	Arch             string            `json:"arch"`
	OSImage          string            `json:"os_image"`
	Kernel           string            `json:"kernel"`
	ContainerRuntime string            `json:"container_runtime"`
	Allocatable      resourceJSON      `json:"allocatable"`
	Labels           map[string]string `json:"labels,omitempty"`
	Requested        resourceJSON      `json:"requested"`
}

type ClusterStorageClass struct {
	Name           string `json:"name"`
	Provisioner    string `json:"provisioner"`
	IsDefault      bool   `json:"is_default"`
	AllowExpansion bool   `json:"allow_expansion"`
}

type ClusterRuntimeClass struct {
	Name    string `json:"name"`
	Handler string `json:"handler"`
}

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
