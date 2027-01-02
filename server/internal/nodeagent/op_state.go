package nodeagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/oklog/ulid/v2"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var (
	errOpTrackerCapacityExceeded = errors.New("node op state tracker reached maxTrackedInstances with no deleted instance eligible for eviction")
	errUncertainPersist          = errors.New("node op state persist uncertain after rename")
	errTxFlagUncertain           = errors.New("node op tx commit flag revert could not be confirmed")
)

const (
	maxTrackedInstances         = 4096
	maxDeletedTombstones        = 65536
	maxStopsPerInstance         = 64
	maxOpsPerInstance           = 64
	opStateFileName             = "node-op-state.json"
	opStateV2FileName           = "node-op-state.v2.json"
	opStateWALFileName          = "node-op-state.wal"
	opStateCheckpointVersion    = 2
	walFrameHeaderSize          = 20
	maxWALFramePayloadBytes     = 16 << 20
	walBatchMaxDeltaBytes       = 4 << 20
	defaultWALCompactMaxBytes   = 4 << 20
	defaultWALCompactMaxRecords = 2048
)

const (
	walFlagCommitted  uint32 = 0
	walFlagTxPrepared uint32 = 1
	walFlagTxCommit   uint32 = 2
)

type storedResult struct {
	OperationID           string `json:"operation_id"`
	Ok                    bool   `json:"ok"`
	ErrorCode             string `json:"error_code,omitempty"`
	Message               string `json:"message,omitempty"`
	FenceSeq              uint64 `json:"fence_seq,omitempty"`
	StorageAbsentVerified bool   `json:"storage_absent_verified,omitempty"`
	DataGeneration        int32  `json:"data_generation,omitempty"`
	DataVerified          bool   `json:"data_verified,omitempty"`
	DataOwnerOpID         string `json:"data_owner_op_id,omitempty"`
	MigrationID           string `json:"migration_id,omitempty"`
	MigrationLeaseRole    int32  `json:"migration_lease_role,omitempty"`
	MigrationFenceSeq     uint64 `json:"migration_fence_seq,omitempty"`
}

func toStoredResult(r *tunnelv1.OperationResult, fenceSeq uint64) storedResult {
	if r == nil {
		return storedResult{}
	}
	return storedResult{
		OperationID:           r.GetOperationId(),
		Ok:                    r.GetOk(),
		ErrorCode:             r.GetErrorCode(),
		Message:               r.GetMessage(),
		FenceSeq:              fenceSeq,
		StorageAbsentVerified: r.GetStorageAbsentVerified(),
		DataGeneration:        r.GetDataGeneration(),
		DataVerified:          r.GetDataVerified(),
		DataOwnerOpID:         r.GetDataOwnerOpId(),
		MigrationID:           r.GetMigrationId(),
		MigrationLeaseRole:    int32(r.GetMigrationLeaseRole()),
		MigrationFenceSeq:     r.GetMigrationFenceSeq(),
	}
}

func (r storedResult) toProto() *tunnelv1.OperationResult {
	return &tunnelv1.OperationResult{
		OperationId:           r.OperationID,
		Ok:                    r.Ok,
		ErrorCode:             r.ErrorCode,
		Message:               r.Message,
		StorageAbsentVerified: r.StorageAbsentVerified,
		DataGeneration:        r.DataGeneration,
		DataVerified:          r.DataVerified,
		DataOwnerOpId:         r.DataOwnerOpID,
		MigrationId:           r.MigrationID,
		MigrationLeaseRole:    tunnelv1.MigrationLeaseRole(r.MigrationLeaseRole),
		MigrationFenceSeq:     r.MigrationFenceSeq,
	}
}

type storedMigrationMeta struct {
	MigrationID        string `json:"migration_id,omitempty"`
	MigrationLeaseRole int32  `json:"migration_lease_role,omitempty"`
	MigrationFenceSeq  uint64 `json:"migration_fence_seq,omitempty"`
}

type instanceOpRecord struct {
	CompletedStops        map[string]storedResult        `json:"completed_stops,omitempty"`
	StopOrder             []string                       `json:"stop_order,omitempty"`
	MaxAttemptByOp        map[string]int64               `json:"max_attempt_by_op,omitempty"`
	OpOrder               []string                       `json:"op_order,omitempty"`
	RetiredEnsureOps      map[string]bool                `json:"retired_ensure_ops,omitempty"`
	RetiredOrder          []string                       `json:"retired_order,omitempty"`
	MaxFenceSeq           uint64                         `json:"max_fence_seq,omitempty"`
	LastEnsureOpBase      string                         `json:"last_ensure_op_base,omitempty"`
	LastContainerToken    string                         `json:"last_container_token,omitempty"`
	LastContainerTokenOp  string                         `json:"last_container_token_op,omitempty"`
	LastOpBase            string                         `json:"last_op_base,omitempty"`
	PendingStopOpID       string                         `json:"pending_stop_op_id,omitempty"`
	PriorPendingStopOpIDs []string                       `json:"prior_pending_stop_op_ids,omitempty"`
	PendingStopTokens     map[string]string              `json:"pending_stop_tokens,omitempty"`
	PendingStopFences     map[string]uint64              `json:"pending_stop_fences,omitempty"`
	PendingStopMeta       map[string]storedMigrationMeta `json:"pending_stop_meta,omitempty"`
	LastStoppedOpID       string                         `json:"last_stopped_op_id,omitempty"`
	LastStoppedToken      string                         `json:"last_stopped_token,omitempty"`
	Deleted               bool                           `json:"deleted,omitempty"`
	PendingResult         *storedResult                  `json:"pending_result,omitempty"`
	LastResult            *storedResult                  `json:"last_result,omitempty"`
	DataGeneration        int32                          `json:"data_generation,omitempty"`
	DataOwnerOpID         string                         `json:"data_owner_op_id,omitempty"`
	DataTenantID          string                         `json:"data_tenant_id,omitempty"`
	DataDispatched        bool                           `json:"data_dispatched,omitempty"`
	DataVerified          bool                           `json:"data_verified,omitempty"`
}

func (r *instanceOpRecord) clone() *instanceOpRecord {
	if r == nil {
		return nil
	}
	cp := *r
	if r.CompletedStops != nil {
		cp.CompletedStops = make(map[string]storedResult, len(r.CompletedStops))
		for k, v := range r.CompletedStops {
			cp.CompletedStops[k] = v
		}
	}
	if r.StopOrder != nil {
		cp.StopOrder = append([]string(nil), r.StopOrder...)
	}
	if r.MaxAttemptByOp != nil {
		cp.MaxAttemptByOp = make(map[string]int64, len(r.MaxAttemptByOp))
		for k, v := range r.MaxAttemptByOp {
			cp.MaxAttemptByOp[k] = v
		}
	}
	if r.OpOrder != nil {
		cp.OpOrder = append([]string(nil), r.OpOrder...)
	}
	if r.RetiredEnsureOps != nil {
		cp.RetiredEnsureOps = make(map[string]bool, len(r.RetiredEnsureOps))
		for k, v := range r.RetiredEnsureOps {
			cp.RetiredEnsureOps[k] = v
		}
	}
	if r.RetiredOrder != nil {
		cp.RetiredOrder = append([]string(nil), r.RetiredOrder...)
	}
	if r.PriorPendingStopOpIDs != nil {
		cp.PriorPendingStopOpIDs = append([]string(nil), r.PriorPendingStopOpIDs...)
	}
	if r.PendingStopTokens != nil {
		cp.PendingStopTokens = make(map[string]string, len(r.PendingStopTokens))
		for k, v := range r.PendingStopTokens {
			cp.PendingStopTokens[k] = v
		}
	}
	if r.PendingStopFences != nil {
		cp.PendingStopFences = make(map[string]uint64, len(r.PendingStopFences))
		for k, v := range r.PendingStopFences {
			cp.PendingStopFences[k] = v
		}
	}
	if r.PendingStopMeta != nil {
		cp.PendingStopMeta = make(map[string]storedMigrationMeta, len(r.PendingStopMeta))
		for k, v := range r.PendingStopMeta {
			cp.PendingStopMeta[k] = v
		}
	}
	if r.PendingResult != nil {
		pr := *r.PendingResult
		cp.PendingResult = &pr
	}
	if r.LastResult != nil {
		lr := *r.LastResult
		cp.LastResult = &lr
	}
	return &cp
}

type deletedTombstone struct {
	DataGeneration int32  `json:"data_generation,omitempty"`
	DataOwnerOpID  string `json:"data_owner_op_id,omitempty"`
	DataTenantID   string `json:"data_tenant_id,omitempty"`
	MaxFenceSeq    uint64 `json:"max_fence_seq,omitempty"`
	LastOpBase     string `json:"last_op_base,omitempty"`
	LastAttempt    int64  `json:"last_attempt,omitempty"`
}

type persistedOpState struct {
	Instances         map[string]*instanceOpRecord `json:"instances,omitempty"`
	Order             []string                     `json:"order,omitempty"`
	DeletedTombstones map[string]deletedTombstone  `json:"deleted_tombstones,omitempty"`
	TombstoneOrder    []string                     `json:"tombstone_order,omitempty"`
	WALEpoch          uint64                       `json:"wal_epoch,omitempty"`
	WALSeq            uint64                       `json:"wal_seq,omitempty"`
}

type persistedOpStateEnvelope struct {
	FormatVersion int             `json:"format_version"`
	SHA256        string          `json:"sha256"`
	State         json.RawMessage `json:"state"`
}

type walTxCommitMarker struct {
	Epoch uint64 `json:"epoch"`
	Seq   uint64 `json:"seq"`
}

type walDeltaOp struct {
	InstanceID         string            `json:"id"`
	Record             *instanceOpRecord `json:"rec,omitempty"`
	TouchOrder         bool              `json:"touch,omitempty"`
	ClearPendingResult bool              `json:"clear_pending,omitempty"`
	SetRuntimeToken    string            `json:"rt_tok,omitempty"`
	SetRuntimeTokenOp  string            `json:"rt_op,omitempty"`
	RemoveInstTomb     bool              `json:"rm_tomb,omitempty"`
	EvictedID          string            `json:"evict_id,omitempty"`
	EvictedTomb        *deletedTombstone `json:"evict_tomb,omitempty"`
	PoppedTombID       string            `json:"pop_tomb_id,omitempty"`
}

type walDeltaFrame struct {
	Epoch           uint64       `json:"epoch"`
	Seq             uint64       `json:"seq"`
	Ops             []walDeltaOp `json:"ops,omitempty"`
	ClearPendingIDs []string     `json:"clear_pending_ids,omitempty"`
}

type walTxBackup struct {
	Committed bool            `json:"committed"`
	HadPrev   bool            `json:"had_prev"`
	Prev      json.RawMessage `json:"prev,omitempty"`
}

type opOrderNode struct {
	id       string
	prev     *opOrderNode
	next     *opOrderNode
	sliceIdx int
}

type opOrderTouchUndo struct {
	moved      bool
	node       *opOrderNode
	prevBefore *opOrderNode
}

type opOrderList struct {
	head        *opOrderNode
	tail        *opOrderNode
	nodes       map[string]*opOrderNode
	trackedLen  int
	trackedBase *string
	dirty       bool
}

func (l *opOrderList) syncTrackedHeader(s []string) {
	l.trackedLen = len(s)
	if len(s) == 0 {
		l.trackedBase = nil
		return
	}
	l.trackedBase = &s[0]
}

func (l *opOrderList) ensureSynced(slice *[]string) {
	s := *slice
	n := len(s)
	if n == l.trackedLen && (n == 0 || &s[0] == l.trackedBase) {
		return
	}
	l.reconcileExternal(slice)
}

func (l *opOrderList) prefixMatches(s []string) bool {
	if len(l.nodes) != l.trackedLen {
		return false
	}
	for i := range l.trackedLen {
		n, ok := l.nodes[s[i]]
		if !ok || n.sliceIdx != i {
			return false
		}
	}
	seenNew := make(map[string]struct{}, len(s)-l.trackedLen)
	for i := l.trackedLen; i < len(s); i++ {
		id := s[i]
		if id == "" {
			return false
		}
		if _, exists := l.nodes[id]; exists {
			return false
		}
		if _, dup := seenNew[id]; dup {
			return false
		}
		seenNew[id] = struct{}{}
	}
	return true
}

func (l *opOrderList) reconcileExternal(slice *[]string) {
	s := *slice
	if l.dirty && len(s) > l.trackedLen && l.prefixMatches(s) {
		if l.nodes == nil {
			l.nodes = make(map[string]*opOrderNode, len(s))
		}
		for i := l.trackedLen; i < len(s); i++ {
			id := s[i]
			node := &opOrderNode{id: id, sliceIdx: i}
			l.linkAfter(node, l.tail)
			l.nodes[id] = node
		}
		l.syncTrackedHeader(s)
		return
	}
	l.rebuildFromSlice(slice)
}

func (l *opOrderList) rebuildFromSlice(slice *[]string) {
	l.head = nil
	l.tail = nil
	s := *slice
	if len(s) == 0 {
		l.nodes = nil
		l.syncTrackedHeader(nil)
		l.dirty = false
		return
	}
	l.nodes = make(map[string]*opOrderNode, len(s))
	skipped := false
	for i, id := range s {
		if id == "" {
			skipped = true
			continue
		}
		if _, dup := l.nodes[id]; dup {
			skipped = true
			continue
		}
		node := &opOrderNode{id: id, sliceIdx: i}
		l.linkAfter(node, l.tail)
		l.nodes[id] = node
	}
	l.syncTrackedHeader(s)
	l.dirty = skipped
}

func (l *opOrderList) unlink(node *opOrderNode) {
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		l.head = node.next
	}
	if node.next != nil {
		node.next.prev = node.prev
	} else {
		l.tail = node.prev
	}
	node.prev = nil
	node.next = nil
}

func (l *opOrderList) linkAfter(node, prev *opOrderNode) {
	node.prev = prev
	if prev != nil {
		node.next = prev.next
		prev.next = node
	} else {
		node.next = l.head
		l.head = node
	}
	if node.next != nil {
		node.next.prev = node
	} else {
		l.tail = node
	}
}

func (l *opOrderList) touchWithUndo(slice *[]string, id string) opOrderTouchUndo {
	l.ensureSynced(slice)
	node := l.nodes[id]
	if node == nil || node == l.tail {
		return opOrderTouchUndo{}
	}
	undo := opOrderTouchUndo{moved: true, node: node, prevBefore: node.prev}
	l.unlink(node)
	l.linkAfter(node, l.tail)
	l.dirty = true
	return undo
}

func (l *opOrderList) rollbackTouch(slice *[]string, undo opOrderTouchUndo) {
	if !undo.moved || undo.node == nil {
		return
	}
	l.unlink(undo.node)
	l.linkAfter(undo.node, undo.prevBefore)
	l.dirty = true
	l.materialize(slice)
}

func (l *opOrderList) appendID(slice *[]string, id string) {
	l.ensureSynced(slice)
	if existing := l.nodes[id]; existing != nil {
		l.touchWithUndo(slice, id)
		return
	}
	if l.nodes == nil {
		l.nodes = map[string]*opOrderNode{}
	}
	s := *slice
	node := &opOrderNode{id: id, sliceIdx: len(s)}
	l.linkAfter(node, l.tail)
	l.nodes[id] = node
	s = append(s, id)
	*slice = s
	l.syncTrackedHeader(s)
}

func (l *opOrderList) removeNode(slice *[]string, node *opOrderNode) {
	l.unlink(node)
	delete(l.nodes, node.id)
	s := *slice
	idx := node.sliceIdx
	last := len(s) - 1
	if idx >= 0 && idx <= last {
		if idx != last {
			movedID := s[last]
			s[idx] = movedID
			if movedNode := l.nodes[movedID]; movedNode != nil {
				movedNode.sliceIdx = idx
			}
			l.dirty = true
		}
		s[last] = ""
		s = s[:last]
		if len(s) == 0 {
			*slice = nil
			l.syncTrackedHeader(nil)
		} else {
			*slice = s
			l.syncTrackedHeader(s)
		}
	}
}

func (l *opOrderList) insertAfter(slice *[]string, id string, prev *opOrderNode) {
	if l.nodes == nil {
		l.nodes = map[string]*opOrderNode{}
	}
	s := *slice
	node := &opOrderNode{id: id, sliceIdx: len(s)}
	l.linkAfter(node, prev)
	l.nodes[id] = node
	s = append(s, id)
	*slice = s
	l.syncTrackedHeader(s)
	l.dirty = true
}

func (l *opOrderList) materialize(slice *[]string) {
	l.ensureSynced(slice)
	if !l.dirty {
		return
	}
	n := len(l.nodes)
	if n == 0 {
		*slice = nil
		l.syncTrackedHeader(nil)
		l.dirty = false
		return
	}
	prevLen := len(*slice)
	var s []string
	if cap(*slice) >= n {
		s = (*slice)[:n]
	} else {
		s = make([]string, n)
	}
	i := 0
	for cur := l.head; cur != nil; cur = cur.next {
		s[i] = cur.id
		cur.sliceIdx = i
		i++
	}
	if prevLen > i && cap(*slice) >= prevLen {
		clear((*slice)[i:prevLen])
	}
	s = s[:i]
	*slice = s
	l.syncTrackedHeader(s)
	l.dirty = false
}

type opTracker struct {
	mu         sync.Mutex
	statePath  string
	corrupted  bool
	corruptErr error
	instances  map[string]*instanceOpRecord
	// external: order and tombstoneOrder are owned by orderList/tombList; unmodified WAL tests initialize/append or read them directly, while in-place element overwrites are unsupported.
	order                []string
	orderList            opOrderList
	deletedTombstones    map[string]deletedTombstone
	tombstoneOrder       []string
	tombList             opOrderList
	inFlightStops        map[string]string
	fs                   walFS
	syncDirFn            func(string) error
	commitTxFn           func(string) error
	maxInstances         int
	maxTombstones        int
	walEpoch             uint64
	walSeq               uint64
	walBytes             int64
	walRecords           int
	walBaseSynced        bool
	walBasePath          string
	v2Active             bool
	v2SentinelWritten    bool
	closeDirSyncPending  bool
	walFileSyncedDir     bool
	walNeedsReset        bool
	walHasPendingTrunc   bool
	walPendingTruncTo    int64
	walNextCompactAt     int
	walCompactMaxBytes   int64
	walCompactMaxRecords int
	nextMutGen           uint64
	instanceMutGen       map[string]uint64
}

func (t *opTracker) bumpInstanceMutGenLocked(instanceID string) {
	if instanceID == "" {
		return
	}
	if t.instanceMutGen == nil {
		t.instanceMutGen = map[string]uint64{}
	}
	t.nextMutGen++
	t.instanceMutGen[instanceID] = t.nextMutGen
}

func (t *opTracker) buildRecordDeltaOpLocked(instanceID string, rec *instanceOpRecord, mut recordMutation) walDeltaOp {
	op := walDeltaOp{
		InstanceID:     instanceID,
		Record:         rec,
		TouchOrder:     mut.created || mut.touch.moved,
		RemoveInstTomb: mut.hadInstTomb,
		EvictedID:      mut.evictedID,
		PoppedTombID:   mut.poppedTombID,
	}
	if mut.insertedEvictTomb {
		tomb := t.deletedTombstones[mut.evictedID]
		op.EvictedTomb = &tomb
	}
	return op
}

func (t *opTracker) instanceCap() int {
	if t.maxInstances > 0 {
		return t.maxInstances
	}
	return maxTrackedInstances
}

func (t *opTracker) tombstoneCap() int {
	if t.maxTombstones > 0 {
		return t.maxTombstones
	}
	return maxDeletedTombstones
}

func newOpTracker() *opTracker {
	return &opTracker{
		instances:         map[string]*instanceOpRecord{},
		deletedTombstones: map[string]deletedTombstone{},
		inFlightStops:     map[string]string{},
	}
}

func parseOpAttempt(opID string) (opBase string, attempt int64, ok bool) {
	base, attemptStr, hasSep := strings.Cut(opID, ".")
	if !hasSep || base == "" || attemptStr == "" {
		return "", 0, false
	}
	n, err := strconv.ParseInt(attemptStr, 10, 64)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return base, n, true
}

func opBaseOf(opID string) string {
	if base, _, ok := parseOpAttempt(opID); ok {
		return base
	}
	return opID
}

func parseOpULID(opBase string) (ulid.ULID, bool) {
	if !ids.Valid(ids.Operation, opBase) {
		return ulid.ULID{}, false
	}
	u, err := ulid.ParseStrict(strings.ToUpper(strings.TrimPrefix(opBase, string(ids.Operation)+"_")))
	if err != nil {
		return ulid.ULID{}, false
	}
	return u, true
}

type recordMutation struct {
	created           bool
	touch             opOrderTouchUndo
	evictedID         string
	evictedRec        *instanceOpRecord
	evictedPrev       *opOrderNode
	hadEvictedTomb    bool
	prevEvictedTomb   deletedTombstone
	hadInstTomb       bool
	prevInstTomb      deletedTombstone
	instTombRemoved   bool
	instTombPrevID    string
	insertedEvictTomb bool
	poppedTombID      string
	poppedTomb        deletedTombstone
}

func removeFromSlice(order []string, target string) []string {
	for i, id := range order {
		if id == target {
			return append(order[:i], order[i+1:]...)
		}
	}
	return order
}

func (t *opTracker) touchOrderLocked(instanceID string) {
	t.orderList.touchWithUndo(&t.order, instanceID)
}

func (t *opTracker) touchOrderWithUndoLocked(instanceID string) opOrderTouchUndo {
	return t.orderList.touchWithUndo(&t.order, instanceID)
}

func isPreDispatchRejectionOnly(rec *instanceOpRecord) bool {
	if rec == nil || rec.Deleted || rec.PendingStopOpID != "" ||
		rec.LastEnsureOpBase != "" || rec.LastStoppedOpID != "" ||
		rec.LastContainerToken != "" || rec.MaxFenceSeq != 0 ||
		rec.LastOpBase != "" || len(rec.MaxAttemptByOp) > 0 ||
		len(rec.RetiredEnsureOps) > 0 || len(rec.CompletedStops) == 0 {
		return false
	}
	for _, sr := range rec.CompletedStops {
		if sr.Ok || !isDefinitiveStopRejection(sr.ErrorCode) {
			return false
		}
	}
	return true
}

func (t *opTracker) rollbackRecordMutationLocked(instanceID string, prevRec *instanceOpRecord, mut recordMutation) {
	if !mut.created {
		t.instances[instanceID] = prevRec
		t.orderList.rollbackTouch(&t.order, mut.touch)
		return
	}
	if n := t.orderList.nodes[instanceID]; n != nil {
		t.orderList.removeNode(&t.order, n)
	}
	delete(t.instances, instanceID)
	if mut.evictedID != "" {
		if mut.evictedRec != nil {
			t.instances[mut.evictedID] = mut.evictedRec
		}
		if mut.insertedEvictTomb {
			if mut.hadEvictedTomb {
				t.deletedTombstones[mut.evictedID] = mut.prevEvictedTomb
			} else {
				delete(t.deletedTombstones, mut.evictedID)
				if tn := t.tombList.nodes[mut.evictedID]; tn != nil {
					t.tombList.removeNode(&t.tombstoneOrder, tn)
				}
			}
		}
		if mut.poppedTombID != "" {
			t.deletedTombstones[mut.poppedTombID] = mut.poppedTomb
			t.tombList.insertAfter(&t.tombstoneOrder, mut.poppedTombID, nil)
		}
		t.orderList.insertAfter(&t.order, mut.evictedID, mut.evictedPrev)
	}
	if mut.hadInstTomb {
		t.deletedTombstones[instanceID] = mut.prevInstTomb
		if mut.instTombRemoved {
			var prev *opOrderNode
			if mut.instTombPrevID != "" {
				prev = t.tombList.nodes[mut.instTombPrevID]
			}
			t.tombList.insertAfter(&t.tombstoneOrder, instanceID, prev)
		}
	}
	t.orderList.materialize(&t.order)
	t.tombList.materialize(&t.tombstoneOrder)
}

func (t *opTracker) ensureRecordLocked(instanceID string) (*instanceOpRecord, recordMutation, error) {
	if t.instances == nil {
		t.instances = map[string]*instanceOpRecord{}
	}
	if t.deletedTombstones == nil {
		t.deletedTombstones = map[string]deletedTombstone{}
	}
	t.orderList.ensureSynced(&t.order)
	t.tombList.ensureSynced(&t.tombstoneOrder)
	if cur, ok := t.instances[instanceID]; ok && cur != nil {
		return cur, recordMutation{touch: t.orderList.touchWithUndo(&t.order, instanceID)}, nil
	}
	var (
		mut          recordMutation
		evictTomb    deletedTombstone
		hasEvictTomb bool
	)
	if len(t.orderList.nodes) >= t.instanceCap() {
		var (
			evictNode *opOrderNode
			evictRec  *instanceOpRecord
			tier1Node *opOrderNode
			tier1Rec  *instanceOpRecord
			tier2Node *opOrderNode
			tier2Rec  *instanceOpRecord
		)
		for cur := t.orderList.head; cur != nil; cur = cur.next {
			r := t.instances[cur.id]
			if r == nil {
				evictNode = cur
				evictRec = nil
				break
			}
			if r.Deleted && r.PendingStopOpID == "" && r.PendingResult == nil {
				tomb, ok := buildDeletedTombstone(r)
				evictNode = cur
				evictRec = r
				evictTomb = tomb
				hasEvictTomb = ok
				break
			}
			if tier1Node == nil && isPreDispatchRejectionOnly(r) {
				if r.PendingResult == nil {
					tier1Node = cur
					tier1Rec = r
				} else if tier2Node == nil {
					tier2Node = cur
					tier2Rec = r
				}
			}
		}
		if evictNode == nil {
			if tier1Node != nil {
				evictNode = tier1Node
				evictRec = tier1Rec
			} else if tier2Node != nil {
				evictNode = tier2Node
				evictRec = tier2Rec
			}
		}
		if evictNode == nil {
			return nil, recordMutation{}, errOpTrackerCapacityExceeded
		}
		mut.evictedID = evictNode.id
		mut.evictedRec = evictRec
		mut.evictedPrev = evictNode.prev
		t.orderList.removeNode(&t.order, evictNode)
		delete(t.instances, mut.evictedID)
		delete(t.instanceMutGen, mut.evictedID)
	}
	rec := &instanceOpRecord{}
	if tomb, ok := t.deletedTombstones[instanceID]; ok {
		if len(t.tombList.nodes) != len(t.deletedTombstones) {
			t.tombstoneOrder = sortTombstoneKeysOldestFirst(t.deletedTombstones)
			t.tombList.rebuildFromSlice(&t.tombstoneOrder)
		}
		mut.prevInstTomb = tomb
		mut.hadInstTomb = true
		rec.MaxFenceSeq = tomb.MaxFenceSeq
		if tomb.DataOwnerOpID != "" {
			rec.Deleted, rec.DataDispatched = true, true
			rec.DataGeneration, rec.DataOwnerOpID, rec.DataTenantID = tomb.DataGeneration, tomb.DataOwnerOpID, tomb.DataTenantID
		}
		rec.LastOpBase = tomb.LastOpBase
		if tomb.LastOpBase != "" && tomb.LastAttempt > 0 {
			rec.MaxAttemptByOp = map[string]int64{tomb.LastOpBase: tomb.LastAttempt}
			rec.OpOrder = []string{tomb.LastOpBase}
		}
		delete(t.deletedTombstones, instanceID)
		if tn := t.tombList.nodes[instanceID]; tn != nil {
			mut.instTombRemoved = true
			if tn.prev != nil {
				mut.instTombPrevID = tn.prev.id
			}
			t.tombList.removeNode(&t.tombstoneOrder, tn)
		}
	}
	if hasEvictTomb {
		if prev, exists := t.deletedTombstones[mut.evictedID]; exists {
			mut.prevEvictedTomb = prev
			mut.hadEvictedTomb = true
		} else {
			if len(t.deletedTombstones) >= t.tombstoneCap() {
				if len(t.tombList.nodes) != len(t.deletedTombstones) {
					t.tombstoneOrder = sortTombstoneKeysOldestFirst(t.deletedTombstones)
					t.tombList.rebuildFromSlice(&t.tombstoneOrder)
				}
				if oldestNode := t.tombList.head; oldestNode != nil {
					oldestID := oldestNode.id
					t.tombList.removeNode(&t.tombstoneOrder, oldestNode)
					mut.poppedTombID = oldestID
					mut.poppedTomb = t.deletedTombstones[oldestID]
					delete(t.deletedTombstones, oldestID)
				}
			}
			t.tombList.appendID(&t.tombstoneOrder, mut.evictedID)
		}
		t.deletedTombstones[mut.evictedID] = evictTomb
		mut.insertedEvictTomb = true
	}
	t.instances[instanceID] = rec
	t.orderList.appendID(&t.order, instanceID)
	mut.created = true
	return rec, mut, nil
}

func advanceLastOpBaseLocked(rec *instanceOpRecord, opID string, authoritativeNewer bool) {
	base := opBaseOf(opID)
	if base == "" {
		return
	}
	if authoritativeNewer || rec.LastOpBase == "" || rec.LastOpBase == base {
		rec.LastOpBase = base
		return
	}
	if newU, ok1 := parseOpULID(base); ok1 {
		if curU, ok2 := parseOpULID(rec.LastOpBase); ok2 {
			if newU.Time() >= curU.Time() {
				rec.LastOpBase = base
			}
			return
		}
	}
	rec.LastOpBase = base
}

func predatesReferenceOp(incomingBase string, refs ...string) (string, bool) {
	if incomingBase == "" {
		return "", false
	}
	incomingU, ok := parseOpULID(incomingBase)
	if !ok {
		return "", false
	}
	for _, ref := range refs {
		refBase := opBaseOf(ref)
		if refBase == "" || refBase == incomingBase {
			continue
		}
		if refU, ok2 := parseOpULID(refBase); ok2 && incomingU.Time() < refU.Time() {
			return refBase, true
		}
	}
	return "", false
}

func (t *opTracker) checkTombstoneLocked(instanceID, kind, opID string, fenceSeq uint64) (bool, string) {
	tomb, ok := t.deletedTombstones[instanceID]
	if !ok {
		return false, ""
	}
	if fenceSeq > 0 && tomb.MaxFenceSeq > 0 {
		if kind == "delete" {
			if fenceSeq < tomb.MaxFenceSeq {
				return true, fmt.Sprintf("%s %s fence_seq %d superseded by deleted tombstone %d", kind, opID, fenceSeq, tomb.MaxFenceSeq)
			}
			return false, ""
		}
		if fenceSeq <= tomb.MaxFenceSeq {
			return true, fmt.Sprintf("%s %s fence_seq %d superseded by deleted tombstone %d", kind, opID, fenceSeq, tomb.MaxFenceSeq)
		}
		return false, ""
	}
	opBase := opBaseOf(opID)
	if opBase != "" && opBase == tomb.LastOpBase {
		_, attempt, parsed := parseOpAttempt(opID)
		if parsed && tomb.LastAttempt > 0 {
			if kind == "delete" {
				if attempt < tomb.LastAttempt {
					return true, fmt.Sprintf("%s %s superseded by deleted tombstone attempt %s.%d", kind, opID, tomb.LastOpBase, tomb.LastAttempt)
				}
				return false, ""
			}
			if attempt <= tomb.LastAttempt {
				return true, fmt.Sprintf("%s %s superseded by deleted tombstone attempt %s.%d", kind, opID, tomb.LastOpBase, tomb.LastAttempt)
			}
			return false, ""
		}
		if kind != "delete" {
			return true, fmt.Sprintf("%s %s superseded by deleted tombstone %s", kind, opID, tomb.LastOpBase)
		}
		return false, ""
	}
	if inU, ok1 := parseOpULID(opBase); ok1 {
		if tombU, ok2 := parseOpULID(tomb.LastOpBase); ok2 {
			if kind == "delete" {
				if inU.Time() < tombU.Time() {
					return true, fmt.Sprintf("%s %s predates deleted tombstone %s", kind, opID, tomb.LastOpBase)
				}
				return false, ""
			}
			if inU.Time() <= tombU.Time() {
				return true, fmt.Sprintf("%s %s predates or equals deleted tombstone %s", kind, opID, tomb.LastOpBase)
			}
		}
	}
	return false, ""
}

func recordMaxAttemptLocked(rec *instanceOpRecord, opID string) {
	base, attempt, ok := parseOpAttempt(opID)
	if !ok {
		return
	}
	if rec.MaxAttemptByOp == nil {
		rec.MaxAttemptByOp = map[string]int64{}
	}
	if _, exists := rec.MaxAttemptByOp[base]; !exists {
		for len(rec.OpOrder) >= maxOpsPerInstance {
			evict := rec.OpOrder[0]
			rec.OpOrder = rec.OpOrder[1:]
			delete(rec.MaxAttemptByOp, evict)
		}
		rec.OpOrder = append(rec.OpOrder, base)
	}
	if attempt > rec.MaxAttemptByOp[base] {
		rec.MaxAttemptByOp[base] = attempt
	}
}

func retireEnsureOpLocked(rec *instanceOpRecord, opBase string) {
	if opBase == "" {
		return
	}
	if rec.RetiredEnsureOps == nil {
		rec.RetiredEnsureOps = map[string]bool{}
	}
	if !rec.RetiredEnsureOps[opBase] {
		for len(rec.RetiredOrder) >= maxOpsPerInstance {
			evict := rec.RetiredOrder[0]
			rec.RetiredOrder = rec.RetiredOrder[1:]
			delete(rec.RetiredEnsureOps, evict)
		}
		rec.RetiredOrder = append(rec.RetiredOrder, opBase)
		rec.RetiredEnsureOps[opBase] = true
	}
}

func recordCompletedStopLocked(rec *instanceOpRecord, opID string, sr storedResult) {
	if opID == "" {
		return
	}
	putCompletedStopLocked(rec, opID, sr)
	tok := rec.PendingStopTokens[opID]
	if tok == "" && rec.LastContainerToken != "" && rec.LastContainerTokenOp != "" && rec.LastContainerTokenOp == rec.LastEnsureOpBase {
		tok = rec.LastContainerToken
	}
	if tok == "" && rec.LastStoppedOpID != "" && opBaseOf(rec.LastStoppedOpID) == opBaseOf(opID) {
		tok = rec.LastStoppedToken
	}
	rec.LastStoppedOpID = opID
	rec.LastStoppedToken = tok
	rec.PendingStopOpID = ""
	rec.PriorPendingStopOpIDs = nil
	rec.PendingStopTokens = nil
	rec.PendingStopFences = nil
	rec.PendingStopMeta = nil
}

func putCompletedStopLocked(rec *instanceOpRecord, opID string, sr storedResult) {
	if opID == "" {
		return
	}
	if rec.CompletedStops == nil {
		rec.CompletedStops = map[string]storedResult{}
	}
	if _, exists := rec.CompletedStops[opID]; !exists {
		for len(rec.StopOrder) >= maxStopsPerInstance {
			evictIdx := 0
			for i, id := range rec.StopOrder {
				if id != rec.LastStoppedOpID {
					evictIdx = i
					break
				}
			}
			evict := rec.StopOrder[evictIdx]
			rec.StopOrder = append(rec.StopOrder[:evictIdx], rec.StopOrder[evictIdx+1:]...)
			delete(rec.CompletedStops, evict)
		}
		rec.StopOrder = append(rec.StopOrder, opID)
	}
	rec.CompletedStops[opID] = sr
}

func pushPendingStopLocked(rec *instanceOpRecord, opID, targetToken string, fenceSeq uint64, meta migrationResultMeta) {
	if opID == "" {
		return
	}
	if rec.PendingStopOpID != opID {
		if rec.PendingStopOpID != "" {
			rec.PriorPendingStopOpIDs = removeFromSlice(rec.PriorPendingStopOpIDs, rec.PendingStopOpID)
			rec.PriorPendingStopOpIDs = append(rec.PriorPendingStopOpIDs, rec.PendingStopOpID)
			if len(rec.PriorPendingStopOpIDs) > maxStopsPerInstance {
				evicted := rec.PriorPendingStopOpIDs[:len(rec.PriorPendingStopOpIDs)-maxStopsPerInstance]
				for _, old := range evicted {
					delete(rec.PendingStopTokens, old)
					delete(rec.PendingStopFences, old)
					delete(rec.PendingStopMeta, old)
				}
				rec.PriorPendingStopOpIDs = rec.PriorPendingStopOpIDs[len(rec.PriorPendingStopOpIDs)-maxStopsPerInstance:]
			}
		}
		rec.PriorPendingStopOpIDs = removeFromSlice(rec.PriorPendingStopOpIDs, opID)
		rec.PendingStopOpID = opID
	}
	if targetToken != "" {
		if rec.PendingStopTokens == nil {
			rec.PendingStopTokens = map[string]string{}
		}
		rec.PendingStopTokens[opID] = targetToken
	}
	if fenceSeq > 0 {
		if rec.PendingStopFences == nil {
			rec.PendingStopFences = map[string]uint64{}
		}
		rec.PendingStopFences[opID] = fenceSeq
	}
	if meta.id != "" || meta.role != tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED || meta.fenceSeq != 0 {
		if rec.PendingStopMeta == nil {
			rec.PendingStopMeta = map[string]storedMigrationMeta{}
		}
		rec.PendingStopMeta[opID] = storedMigrationMeta{
			MigrationID:        meta.id,
			MigrationLeaseRole: int32(meta.role),
			MigrationFenceSeq:  meta.fenceSeq,
		}
	}
}

func retirePendingStopLocked(rec *instanceOpRecord, opID string) {
	if opID == "" {
		return
	}
	delete(rec.PendingStopTokens, opID)
	if len(rec.PendingStopTokens) == 0 {
		rec.PendingStopTokens = nil
	}
	delete(rec.PendingStopFences, opID)
	if len(rec.PendingStopFences) == 0 {
		rec.PendingStopFences = nil
	}
	delete(rec.PendingStopMeta, opID)
	if len(rec.PendingStopMeta) == 0 {
		rec.PendingStopMeta = nil
	}
	rec.PriorPendingStopOpIDs = removeFromSlice(rec.PriorPendingStopOpIDs, opID)
	if rec.PendingStopOpID == opID {
		if n := len(rec.PriorPendingStopOpIDs); n > 0 {
			rec.PendingStopOpID = rec.PriorPendingStopOpIDs[n-1]
			rec.PriorPendingStopOpIDs = rec.PriorPendingStopOpIDs[:n-1]
			if len(rec.PriorPendingStopOpIDs) == 0 {
				rec.PriorPendingStopOpIDs = nil
			}
		} else {
			rec.PendingStopOpID = ""
		}
	}
}

func recordRejectedStopLocked(rec *instanceOpRecord, opID string, sr storedResult) {
	if opID == "" {
		return
	}
	putCompletedStopLocked(rec, opID, sr)
	retirePendingStopLocked(rec, opID)
}

func isDefinitiveStopRejection(code string) bool {
	return code == provider.CodeStaleStop || code == provider.CodeStopNotDispatched || code == "ATTEMPT_SUPERSEDED"
}
