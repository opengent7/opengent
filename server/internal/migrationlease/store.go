package migrationlease

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const WALFileName = "migration-leases.json"

var ErrStaleFence = errors.New("STALE_MIGRATION_FENCE_SEQ")

type BorrowedSnapshotWAL interface {
	BorrowedSnapshotWAL()
}

type NoOpPersistVerifier interface {
	VerifyNoOpPersisted(ctx context.Context) (bool, error)
}

type Record struct {
	LeaseID                string                      `json:"lease_id"`
	MigrationID            string                      `json:"migration_id"`
	InstanceID             string                      `json:"instance_id"`
	Role                   tunnelv1.MigrationLeaseRole `json:"role"`
	FenceSeq               uint64                      `json:"fence_seq"`
	ExpectedDataGeneration int32                       `json:"expected_data_generation,omitempty"`
	ExpectedDataOwnerOpID  string                      `json:"expected_data_owner_op_id,omitempty"`
	ExpectedCRUID          string                      `json:"expected_cr_uid,omitempty"`
	ExpectedPVCUID         string                      `json:"expected_pvc_uid,omitempty"`
	ExpectedPodUID         string                      `json:"expected_pod_uid,omitempty"`
	UpdatedAt              time.Time                   `json:"updated_at"`
}

type WALSnapshot struct {
	Version               int                           `json:"version"`
	ActiveMigrationLeases map[string]map[string]*Record `json:"active_migration_leases"`
	RevokedFences         map[string]map[string]uint64  `json:"revoked_fences,omitempty"`
}

type WALStore interface {
	Load(ctx context.Context) (WALSnapshot, error)
	Save(ctx context.Context, snap WALSnapshot) error
}

type AuthError struct {
	Code string
	Msg  string
}

func (e *AuthError) Error() string { return e.Msg }

type StorageSealProber interface {
	InspectInstanceResourcesReadOnly(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error)
}

type StoreOption func(*Store)

func WithTrackK8sUIDs() StoreOption {
	return func(s *Store) { s.trackK8sUIDs = true }
}

type instanceOpLock struct {
	mu   sync.Mutex
	refs int
}

type Store struct {
	mu            sync.RWMutex
	opMu          sync.Mutex
	opLocks       map[string]*instanceOpLock
	subject       string
	trackK8sUIDs  bool
	wal           WALStore
	walLoadErr    error
	leases        map[string]map[string]*Record
	revokedFences map[string]map[string]uint64
}

func NewStore(subject string, opts ...StoreOption) *Store {
	s := &Store{
		subject:       subject,
		opLocks:       map[string]*instanceOpLock{},
		leases:        map[string]map[string]*Record{},
		revokedFences: map[string]map[string]uint64{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func (s *Store) LockInstanceOp(instID string) func() {
	s.opMu.Lock()
	if s.opLocks == nil {
		s.opLocks = map[string]*instanceOpLock{}
	}
	l := s.opLocks[instID]
	if l == nil {
		l = &instanceOpLock{}
		s.opLocks[instID] = l
	}
	l.refs++
	s.opMu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.opMu.Lock()
		l.refs--
		if l.refs == 0 && s.opLocks[instID] == l {
			delete(s.opLocks, instID)
		}
		s.opMu.Unlock()
	}
}

func (s *Store) authorizeActiveLocked(instID, migrationID, leaseID string, role tunnelv1.MigrationLeaseRole, fenceSeq uint64) (*Record, string, error) {
	if byRev := s.revokedFences[instID]; byRev != nil && fenceSeq <= byRev[leaseID] {
		return nil, "STALE_MIGRATION_FENCE_SEQ", errors.New("migration lease fence was revoked")
	}
	var rec *Record
	if byLease := s.leases[instID]; byLease != nil {
		rec = byLease[leaseID]
	}
	if rec == nil {
		return nil, "MIGRATION_LEASE_NOT_ACTIVE", errors.New("migration lease is not active on " + s.subject)
	}
	if rec.MigrationID != migrationID || rec.Role != role || rec.FenceSeq != fenceSeq {
		return nil, "STALE_MIGRATION_FENCE_SEQ", errors.New("migration lease metadata or fence does not match active lease")
	}
	return rec, "", nil
}

func (s *Store) AuthorizeDelete(req *tunnelv1.DeleteInstance) (string, error) {
	if req == nil || (req.GetMigrationLeaseId() == "" && req.GetMigrationId() == "") {
		return "", nil
	}
	if req.GetInstanceId() == "" || req.GetMigrationId() == "" || req.GetMigrationLeaseId() == "" || req.GetMigrationFenceSeq() == 0 {
		return "INVALID_MIGRATION_LEASE_FENCE", errors.New("instance_id, migration_id, migration_lease_id, and positive migration_fence_seq are required for migration delete")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, code, err := s.authorizeActiveLocked(req.GetInstanceId(), req.GetMigrationId(), req.GetMigrationLeaseId(), req.GetMigrationLeaseRole(), req.GetMigrationFenceSeq())
	if err != nil {
		return code, err
	}
	if rec.Role != tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP {
		return "INVALID_MIGRATION_LEASE_ROLE", errors.New("migration delete requires RETIRED_SOURCE_CLEANUP lease role")
	}
	return "", nil
}

func (s *Store) AuthorizeSeal(req *tunnelv1.VerifySourceVolumeSeal) (Record, string, error) {
	if req == nil || req.GetInstanceId() == "" || req.GetMigrationId() == "" || req.GetMigrationLeaseId() == "" || req.GetMigrationFenceSeq() == 0 {
		return Record{}, "INVALID_MIGRATION_LEASE_FENCE", errors.New("instance_id, migration_id, migration_lease_id, and positive migration_fence_seq are required")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, code, err := s.authorizeActiveLocked(req.GetInstanceId(), req.GetMigrationId(), req.GetMigrationLeaseId(), req.GetMigrationLeaseRole(), req.GetMigrationFenceSeq())
	if err != nil {
		return Record{}, code, err
	}
	if rec.ExpectedDataGeneration != 0 && req.GetExpectedDataGeneration() != rec.ExpectedDataGeneration {
		return Record{}, "SOURCE_IDENTITY_MISMATCH", errors.New("expected data_generation missing or does not match active lease")
	}
	if rec.ExpectedDataOwnerOpID != "" && req.GetExpectedDataOwnerOpId() != rec.ExpectedDataOwnerOpID {
		return Record{}, "SOURCE_IDENTITY_MISMATCH", errors.New("expected data_owner_op_id missing or does not match active lease")
	}
	return *rec, "", nil
}

func ValidateWALSnapshot(snap WALSnapshot) error {
	for instID, byLease := range snap.ActiveMigrationLeases {
		for leaseID, rec := range byLease {
			if rec == nil {
				return fmt.Errorf("invalid migration lease WAL snapshot: nil record for instance %q lease %q", instID, leaseID)
			}
		}
	}
	return nil
}

func (s *Store) LoadFromStore(ctx context.Context, wal WALStore) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wal == nil {
		s.wal = nil
		s.walLoadErr = nil
		return nil
	}
	snap, err := wal.Load(ctx)
	if err == nil {
		err = ValidateWALSnapshot(snap)
	}
	if err != nil {
		if s.wal == nil {
			s.wal = wal
			s.walLoadErr = fmt.Errorf("migration lease wal unavailable: %w", err)
		}
		return err
	}
	_, borrowed := wal.(BorrowedSnapshotWAL)
	if snap.ActiveMigrationLeases == nil {
		snap.ActiveMigrationLeases = map[string]map[string]*Record{}
	} else if !borrowed {
		snap.ActiveMigrationLeases = cloneLeaseMap(snap.ActiveMigrationLeases)
	}
	if snap.RevokedFences == nil {
		snap.RevokedFences = map[string]map[string]uint64{}
	} else if !borrowed {
		snap.RevokedFences = cloneRevokedMap(snap.RevokedFences)
	}
	s.wal = wal
	s.walLoadErr = nil
	s.leases = snap.ActiveMigrationLeases
	s.revokedFences = snap.RevokedFences
	return nil
}

func cloneLeaseMap(in map[string]map[string]*Record) map[string]map[string]*Record {
	out := make(map[string]map[string]*Record, len(in))
	for k, v := range in {
		if v == nil {
			out[k] = nil
			continue
		}
		inner := make(map[string]*Record, len(v))
		for lk, lv := range v {
			if lv == nil {
				inner[lk] = nil
				continue
			}
			cp := *lv
			inner[lk] = &cp
		}
		out[k] = inner
	}
	return out
}

func cloneRevokedMap(in map[string]map[string]uint64) map[string]map[string]uint64 {
	out := make(map[string]map[string]uint64, len(in))
	for k, v := range in {
		if v == nil {
			out[k] = nil
			continue
		}
		inner := make(map[string]uint64, len(v))
		for lk, lv := range v {
			inner[lk] = lv
		}
		out[k] = inner
	}
	return out
}

func (s *Store) snapshotForWALLocked() WALSnapshot {
	if _, borrowed := s.wal.(BorrowedSnapshotWAL); borrowed {
		return WALSnapshot{
			Version:               1,
			ActiveMigrationLeases: s.leases,
			RevokedFences:         s.revokedFences,
		}
	}
	return WALSnapshot{
		Version:               1,
		ActiveMigrationLeases: cloneLeaseMap(s.leases),
		RevokedFences:         cloneRevokedMap(s.revokedFences),
	}
}

func (s *Store) persistLocked(ctx context.Context) error {
	if s.wal == nil {
		return nil
	}
	return s.wal.Save(ctx, s.snapshotForWALLocked())
}

func (s *Store) matchesSync(rec *Record, req *tunnelv1.SyncMigrationLease) bool {
	if rec == nil ||
		rec.LeaseID != req.GetMigrationLeaseId() ||
		rec.InstanceID != req.GetInstanceId() ||
		rec.FenceSeq != req.GetMigrationFenceSeq() ||
		rec.MigrationID != req.GetMigrationId() ||
		rec.Role != req.GetMigrationLeaseRole() ||
		rec.ExpectedDataGeneration != req.GetExpectedDataGeneration() ||
		rec.ExpectedDataOwnerOpID != req.GetExpectedDataOwnerOpId() {
		return false
	}
	if s.trackK8sUIDs {
		return rec.ExpectedCRUID == req.GetExpectedCrUid() &&
			rec.ExpectedPVCUID == req.GetExpectedPvcUid() &&
			rec.ExpectedPodUID == req.GetExpectedPodUid()
	}
	return true
}

func (s *Store) verifyOrPersistNoOpLocked(ctx context.Context) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if s.wal == nil {
		return nil
	}
	if verifier, ok := s.wal.(NoOpPersistVerifier); ok {
		persisted, err := verifier.VerifyNoOpPersisted(ctx)
		if err != nil {
			return err
		}
		if persisted {
			return nil
		}
	}
	return s.persistLocked(ctx)
}

func (s *Store) restoreLeaseEntryLocked(instID, leaseID string, hadLeasesMap, hadLeaseBucket bool, prevLeaseBucket map[string]*Record, hadExisting bool, existing *Record) {
	if !hadLeasesMap {
		s.leases = nil
		return
	}
	if !hadLeaseBucket {
		delete(s.leases, instID)
		return
	}
	if prevLeaseBucket != nil {
		if hadExisting {
			prevLeaseBucket[leaseID] = existing
		} else {
			delete(prevLeaseBucket, leaseID)
		}
	}
	s.leases[instID] = prevLeaseBucket
}

func (s *Store) restoreRevokedEntryLocked(instID, leaseID string, hadRevokedMap, hadRevokedBucket bool, prevRevokedBucket map[string]uint64, hasRevoked bool, revokedFence uint64) {
	if !hadRevokedMap {
		s.revokedFences = nil
		return
	}
	if !hadRevokedBucket {
		delete(s.revokedFences, instID)
		return
	}
	if prevRevokedBucket != nil {
		if hasRevoked {
			prevRevokedBucket[leaseID] = revokedFence
		} else {
			delete(prevRevokedBucket, leaseID)
		}
	}
	s.revokedFences[instID] = prevRevokedBucket
}

func (s *Store) Sync(req *tunnelv1.SyncMigrationLease) error {
	return s.SyncContext(context.Background(), req)
}

func (s *Store) SyncContext(ctx context.Context, req *tunnelv1.SyncMigrationLease) error {
	if req == nil || req.GetInstanceId() == "" || req.GetMigrationLeaseId() == "" || req.GetMigrationFenceSeq() == 0 {
		return errors.New("instance_id, migration_lease_id, and positive migration_fence_seq are required")
	}
	unlockOp := s.LockInstanceOp(req.GetInstanceId())
	defer unlockOp()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.walLoadErr != nil {
		return s.walLoadErr
	}
	instID, leaseID, fenceSeq := req.GetInstanceId(), req.GetMigrationLeaseId(), req.GetMigrationFenceSeq()

	hadLeasesMap := s.leases != nil
	prevLeaseBucket, hadLeaseBucket := s.leases[instID]
	var (
		existing      *Record
		hadExisting   bool
		existingFence uint64
	)
	if prevLeaseBucket != nil {
		existing, hadExisting = prevLeaseBucket[leaseID]
		if existing != nil {
			existingFence = existing.FenceSeq
		}
	}

	hadRevokedMap := s.revokedFences != nil
	prevRevokedBucket, hadRevokedBucket := s.revokedFences[instID]
	var (
		revokedFence uint64
		hasRevoked   bool
	)
	if prevRevokedBucket != nil {
		revokedFence, hasRevoked = prevRevokedBucket[leaseID]
	}

	if req.GetRevoke() {
		if fenceSeq < existingFence || fenceSeq < revokedFence {
			return ErrStaleFence
		}
		if existing == nil && hasRevoked && revokedFence == fenceSeq {
			return s.verifyOrPersistNoOpLocked(ctx)
		}
		if prevLeaseBucket != nil {
			delete(prevLeaseBucket, leaseID)
			if len(prevLeaseBucket) == 0 {
				delete(s.leases, instID)
			}
		}
		if s.revokedFences == nil {
			s.revokedFences = map[string]map[string]uint64{}
		}
		revBucket := s.revokedFences[instID]
		if revBucket == nil {
			revBucket = map[string]uint64{}
			s.revokedFences[instID] = revBucket
		}
		revBucket[leaseID] = fenceSeq
		if err := s.persistLocked(ctx); err != nil {
			s.restoreLeaseEntryLocked(instID, leaseID, hadLeasesMap, hadLeaseBucket, prevLeaseBucket, hadExisting, existing)
			s.restoreRevokedEntryLocked(instID, leaseID, hadRevokedMap, hadRevokedBucket, prevRevokedBucket, hasRevoked, revokedFence)
			return err
		}
		return nil
	}

	if fenceSeq < existingFence || fenceSeq <= revokedFence {
		return ErrStaleFence
	}
	if s.matchesSync(existing, req) {
		return s.verifyOrPersistNoOpLocked(ctx)
	}
	if s.leases == nil {
		s.leases = map[string]map[string]*Record{}
	}
	leaseBucket := s.leases[instID]
	if leaseBucket == nil {
		leaseBucket = map[string]*Record{}
		s.leases[instID] = leaseBucket
	}
	rec := &Record{
		LeaseID:                leaseID,
		MigrationID:            req.GetMigrationId(),
		InstanceID:             instID,
		Role:                   req.GetMigrationLeaseRole(),
		FenceSeq:               fenceSeq,
		ExpectedDataGeneration: req.GetExpectedDataGeneration(),
		ExpectedDataOwnerOpID:  req.GetExpectedDataOwnerOpId(),
		UpdatedAt:              time.Now().UTC(),
	}
	if s.trackK8sUIDs {
		rec.ExpectedCRUID = req.GetExpectedCrUid()
		rec.ExpectedPVCUID = req.GetExpectedPvcUid()
		rec.ExpectedPodUID = req.GetExpectedPodUid()
	}
	leaseBucket[leaseID] = rec
	if err := s.persistLocked(ctx); err != nil {
		s.restoreLeaseEntryLocked(instID, leaseID, hadLeasesMap, hadLeaseBucket, prevLeaseBucket, hadExisting, existing)
		return err
	}
	return nil
}

func (s *Store) Get(instanceID, leaseID string) (Record, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if byLease := s.leases[instanceID]; byLease != nil {
		if rec := byLease[leaseID]; rec != nil {
			return *rec, true
		}
	}
	return Record{}, false
}

func HandleSync(ctx context.Context, store *Store, msg *tunnelv1.SyncMigrationLease) *tunnelv1.AgentMessage {
	err := store.SyncContext(ctx, msg)
	res := &tunnelv1.SyncMigrationLeaseResult{
		RequestId: msg.GetRequestId(),
		Ok:        err == nil,
	}
	if err != nil {
		res.ErrorCode = "MIGRATION_LEASE_SYNC_FAILED"
		res.Message = err.Error()
	}
	return &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_SyncMigrationLeaseResult{SyncMigrationLeaseResult: res},
	}
}

func HandleProbe(ctx context.Context, prober StorageSealProber, defaultMode string, req *tunnelv1.ProbeInstanceStorageSealRequest) *tunnelv1.AgentMessage {
	var resp *tunnelv1.ProbeInstanceStorageSealResponse
	switch {
	case req == nil || strings.TrimSpace(req.GetInstanceId()) == "":
		resp = &tunnelv1.ProbeInstanceStorageSealResponse{
			RequestId: req.GetRequestId(),
			Ok:        false,
			ErrorCode: "PROBE_FAILED: instance_id is required",
		}
	case prober == nil:
		resp = &tunnelv1.ProbeInstanceStorageSealResponse{
			RequestId: req.GetRequestId(),
			Ok:        false,
			ErrorCode: "STORAGE_SEAL_PROBER_UNSUPPORTED",
		}
	default:
		var err error
		resp, err = prober.InspectInstanceResourcesReadOnly(ctx, req)
		if err != nil || resp == nil {
			msg := ""
			if err != nil {
				msg = err.Error()
			}
			resp = &tunnelv1.ProbeInstanceStorageSealResponse{
				RequestId: req.GetRequestId(),
				Ok:        false,
				ErrorCode: "PROBE_FAILED: " + msg,
			}
		} else {
			resp.RequestId = req.GetRequestId()
			if resp.Ok && resp.StorageSealMode == "" && defaultMode != "" {
				resp.StorageSealMode = defaultMode
			}
			if !resp.Ok && resp.ErrorCode == "" {
				resp.ErrorCode = "PROBE_FAILED: unknown error"
			}
		}
	}
	return &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_ProbeInstanceStorageSealResult{ProbeInstanceStorageSealResult: resp},
	}
}

func HandleVerifySeal(
	store *Store,
	req *tunnelv1.VerifySourceVolumeSeal,
	sealerConfigured bool,
	exec func(leaseRec Record, out *tunnelv1.OperationResult),
) *tunnelv1.AgentMessage {
	unlockOp := store.LockInstanceOp(req.GetInstanceId())
	defer unlockOp()
	out := &tunnelv1.OperationResult{
		OperationId:        req.GetOperationId(),
		MigrationId:        req.GetMigrationId(),
		MigrationLeaseRole: req.GetMigrationLeaseRole(),
		MigrationFenceSeq:  req.GetMigrationFenceSeq(),
	}
	leaseRec, code, err := store.AuthorizeSeal(req)
	if err != nil {
		out.Ok = false
		out.ErrorCode = code
		out.Message = err.Error()
	} else if !sealerConfigured {
		out.Ok = false
		out.ErrorCode = "SOURCE_SEAL_UNSUPPORTED"
		out.Message = "source volume sealer not configured on " + store.subject
	} else {
		exec(leaseRec, out)
	}
	return &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Result{Result: out},
	}
}

func ApplySealStatus(out *tunnelv1.OperationResult, identityMismatch, postCutoverMod bool, errorCode, errorMessage string, err error) {
	if identityMismatch {
		out.Ok = false
		out.ErrorCode = "SOURCE_IDENTITY_MISMATCH"
		out.Message = errorMessage
		return
	}
	if postCutoverMod {
		out.Ok = false
		out.ErrorCode = "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"
		out.Message = errorMessage
		return
	}
	if err != nil {
		out.Ok = false
		out.ErrorCode = errorCode
		if out.ErrorCode == "" {
			out.ErrorCode = "SOURCE_SEAL_ERROR"
		}
		out.Message = err.Error()
		return
	}
	out.Ok = true
}
