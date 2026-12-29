package operator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	DefaultMigrationLeaseConfigMap = "opengent-operator-migration-leases"
	migrationLeaseWALFileName      = "migration-leases.json"
)

type MigrationLeaseRecord struct {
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

type MigrationLeaseWALSnapshot struct {
	Version               int                                         `json:"version"`
	ActiveMigrationLeases map[string]map[string]*MigrationLeaseRecord `json:"active_migration_leases"`
	RevokedFences         map[string]map[string]uint64                `json:"revoked_fences,omitempty"`
}

type MigrationLeaseWALStore interface {
	Load(ctx context.Context) (MigrationLeaseWALSnapshot, error)
	Save(ctx context.Context, snap MigrationLeaseWALSnapshot) error
}

type FileMigrationLeaseWALStore struct {
	dir string
}

func NewFileMigrationLeaseWALStore(dir string) *FileMigrationLeaseWALStore {
	return &FileMigrationLeaseWALStore{dir: dir}
}

func (f *FileMigrationLeaseWALStore) Load(_ context.Context) (MigrationLeaseWALSnapshot, error) {
	if f == nil || f.dir == "" {
		return MigrationLeaseWALSnapshot{}, nil
	}
	raw, err := os.ReadFile(filepath.Join(f.dir, migrationLeaseWALFileName)) //nolint:gosec // state dir configured by operator
	if errors.Is(err, os.ErrNotExist) {
		return MigrationLeaseWALSnapshot{}, nil
	}
	if err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	var snap MigrationLeaseWALSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	return snap, nil
}

func (f *FileMigrationLeaseWALStore) Save(_ context.Context, snap MigrationLeaseWALSnapshot) error {
	if f == nil || f.dir == "" {
		return nil
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(f.dir, migrationLeaseWALFileName)
	tmp := target + ".tmp"
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // state dir path
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, target)
}

type ConfigMapMigrationLeaseWALStore struct {
	client    client.Client
	reader    client.Reader
	namespace string
	name      string

	mu        sync.Mutex
	leaderCtx context.Context //nolint:containedctx // leader-lease lifecycle context bound to active leadership term
}

func NewConfigMapMigrationLeaseWALStore(c client.Client, reader client.Reader, namespace, name string) *ConfigMapMigrationLeaseWALStore {
	if reader == nil {
		reader = c
	}
	if name == "" {
		name = DefaultMigrationLeaseConfigMap
	}
	return &ConfigMapMigrationLeaseWALStore{client: c, reader: reader, namespace: namespace, name: name}
}

func (s *ConfigMapMigrationLeaseWALStore) WithLeaderContext(ctx context.Context) *ConfigMapMigrationLeaseWALStore {
	s.mu.Lock()
	s.leaderCtx = ctx
	s.mu.Unlock()
	return s
}

func (s *ConfigMapMigrationLeaseWALStore) Load(ctx context.Context) (MigrationLeaseWALSnapshot, error) {
	if s == nil || s.reader == nil {
		return MigrationLeaseWALSnapshot{}, nil
	}
	var cm corev1.ConfigMap
	err := s.reader.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, &cm)
	if apierrors.IsNotFound(err) {
		return MigrationLeaseWALSnapshot{}, nil
	}
	if err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	raw := cm.Data[migrationLeaseWALFileName]
	if raw == "" {
		return MigrationLeaseWALSnapshot{}, nil
	}
	var snap MigrationLeaseWALSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	return snap, nil
}

func (s *ConfigMapMigrationLeaseWALStore) Save(ctx context.Context, snap MigrationLeaseWALSnapshot) error {
	if s == nil || s.client == nil {
		return nil
	}
	s.mu.Lock()
	lctx := s.leaderCtx
	s.mu.Unlock()
	if lctx != nil && lctx.Err() != nil {
		return lctx.Err()
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	var cm corev1.ConfigMap
	err = s.reader.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, &cm)
	if apierrors.IsNotFound(err) {
		cm = corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: s.namespace, Name: s.name},
			Data:       map[string]string{migrationLeaseWALFileName: string(raw)},
		}
		return s.client.Create(ctx, &cm)
	}
	if err != nil {
		return err
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data[migrationLeaseWALFileName] = string(raw)
	return s.client.Update(ctx, &cm)
}

type MigrationLeaseStore struct {
	mu            sync.RWMutex
	opMu          sync.Mutex
	opLocks       map[string]*sync.Mutex
	wal           MigrationLeaseWALStore
	leases        map[string]map[string]*MigrationLeaseRecord
	revokedFences map[string]map[string]uint64
}

func NewMigrationLeaseStore() *MigrationLeaseStore {
	return &MigrationLeaseStore{
		opLocks:       map[string]*sync.Mutex{},
		leases:        map[string]map[string]*MigrationLeaseRecord{},
		revokedFences: map[string]map[string]uint64{},
	}
}

func (s *MigrationLeaseStore) lockInstanceOp(instID string) func() {
	s.opMu.Lock()
	if s.opLocks == nil {
		s.opLocks = map[string]*sync.Mutex{}
	}
	m := s.opLocks[instID]
	if m == nil {
		m = &sync.Mutex{}
		s.opLocks[instID] = m
	}
	s.opMu.Unlock()
	m.Lock()
	return m.Unlock
}

type migrationAuthError struct {
	code string
	msg  string
}

func (e *migrationAuthError) Error() string { return e.msg }

func (s *MigrationLeaseStore) AuthorizeDelete(req *tunnelv1.DeleteInstance) (string, error) {
	if req == nil || (req.GetMigrationLeaseId() == "" && req.GetMigrationId() == "") {
		return "", nil
	}
	if req.GetInstanceId() == "" || req.GetMigrationId() == "" || req.GetMigrationLeaseId() == "" || req.GetMigrationFenceSeq() == 0 {
		return "INVALID_MIGRATION_LEASE_FENCE", errors.New("instance_id, migration_id, migration_lease_id, and positive migration_fence_seq are required for migration delete")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	instID := req.GetInstanceId()
	leaseID := req.GetMigrationLeaseId()
	fenceSeq := req.GetMigrationFenceSeq()
	if byRev := s.revokedFences[instID]; byRev != nil && fenceSeq <= byRev[leaseID] {
		return "STALE_MIGRATION_FENCE_SEQ", errors.New("migration lease fence was revoked")
	}
	var rec *MigrationLeaseRecord
	if byLease := s.leases[instID]; byLease != nil {
		rec = byLease[leaseID]
	}
	if rec == nil {
		return "MIGRATION_LEASE_NOT_ACTIVE", errors.New("migration lease is not active on operator")
	}
	if rec.MigrationID != req.GetMigrationId() || rec.Role != req.GetMigrationLeaseRole() || rec.FenceSeq != fenceSeq {
		return "STALE_MIGRATION_FENCE_SEQ", errors.New("migration lease metadata or fence does not match active lease")
	}
	if rec.Role != tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP {
		return "INVALID_MIGRATION_LEASE_ROLE", errors.New("migration delete requires RETIRED_SOURCE_CLEANUP lease role")
	}
	return "", nil
}

func (s *MigrationLeaseStore) AuthorizeSeal(req *tunnelv1.VerifySourceVolumeSeal) (MigrationLeaseRecord, string, error) {
	if req == nil || req.GetInstanceId() == "" || req.GetMigrationId() == "" || req.GetMigrationLeaseId() == "" || req.GetMigrationFenceSeq() == 0 {
		return MigrationLeaseRecord{}, "INVALID_MIGRATION_LEASE_FENCE", errors.New("instance_id, migration_id, migration_lease_id, and positive migration_fence_seq are required")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	instID := req.GetInstanceId()
	leaseID := req.GetMigrationLeaseId()
	fenceSeq := req.GetMigrationFenceSeq()
	if byRev := s.revokedFences[instID]; byRev != nil && fenceSeq <= byRev[leaseID] {
		return MigrationLeaseRecord{}, "STALE_MIGRATION_FENCE_SEQ", errors.New("migration lease fence was revoked")
	}
	var rec *MigrationLeaseRecord
	if byLease := s.leases[instID]; byLease != nil {
		rec = byLease[leaseID]
	}
	if rec == nil {
		return MigrationLeaseRecord{}, "MIGRATION_LEASE_NOT_ACTIVE", errors.New("migration lease is not active on operator")
	}
	if rec.MigrationID != req.GetMigrationId() || rec.Role != req.GetMigrationLeaseRole() || rec.FenceSeq != fenceSeq {
		return MigrationLeaseRecord{}, "STALE_MIGRATION_FENCE_SEQ", errors.New("migration lease metadata or fence does not match active lease")
	}
	if rec.ExpectedDataGeneration != 0 && req.GetExpectedDataGeneration() != rec.ExpectedDataGeneration {
		return MigrationLeaseRecord{}, "SOURCE_IDENTITY_MISMATCH", errors.New("expected data_generation missing or does not match active lease")
	}
	if rec.ExpectedDataOwnerOpID != "" && req.GetExpectedDataOwnerOpId() != rec.ExpectedDataOwnerOpID {
		return MigrationLeaseRecord{}, "SOURCE_IDENTITY_MISMATCH", errors.New("expected data_owner_op_id missing or does not match active lease")
	}
	return *rec, "", nil
}

func (s *MigrationLeaseStore) LoadFromDir(dir string) error {
	if dir == "" {
		return nil
	}
	return s.LoadFromStore(context.Background(), NewFileMigrationLeaseWALStore(dir))
}

func (s *MigrationLeaseStore) LoadFromStore(ctx context.Context, wal MigrationLeaseWALStore) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wal = wal
	if wal == nil {
		return nil
	}
	snap, err := wal.Load(ctx)
	if err != nil {
		return err
	}
	if snap.ActiveMigrationLeases == nil {
		snap.ActiveMigrationLeases = map[string]map[string]*MigrationLeaseRecord{}
	}
	if snap.RevokedFences == nil {
		snap.RevokedFences = map[string]map[string]uint64{}
	}
	s.leases = snap.ActiveMigrationLeases
	s.revokedFences = snap.RevokedFences
	return nil
}

func cloneOperatorLeaseMap(in map[string]map[string]*MigrationLeaseRecord) map[string]map[string]*MigrationLeaseRecord {
	out := make(map[string]map[string]*MigrationLeaseRecord, len(in))
	for k, v := range in {
		inner := make(map[string]*MigrationLeaseRecord, len(v))
		for lk, lv := range v {
			cp := *lv
			inner[lk] = &cp
		}
		out[k] = inner
	}
	return out
}

func cloneOperatorRevokedMap(in map[string]map[string]uint64) map[string]map[string]uint64 {
	out := make(map[string]map[string]uint64, len(in))
	for k, v := range in {
		inner := make(map[string]uint64, len(v))
		for lk, lv := range v {
			inner[lk] = lv
		}
		out[k] = inner
	}
	return out
}

func (s *MigrationLeaseStore) Sync(req *tunnelv1.SyncMigrationLease) error {
	return s.SyncContext(context.Background(), req)
}

func (s *MigrationLeaseStore) SyncContext(ctx context.Context, req *tunnelv1.SyncMigrationLease) error {
	if req == nil || req.GetInstanceId() == "" || req.GetMigrationLeaseId() == "" || req.GetMigrationFenceSeq() == 0 {
		return errors.New("instance_id, migration_lease_id, and positive migration_fence_seq are required")
	}
	unlockOp := s.lockInstanceOp(req.GetInstanceId())
	defer unlockOp()
	s.mu.Lock()
	defer s.mu.Unlock()
	instID, leaseID, fenceSeq := req.GetInstanceId(), req.GetMigrationLeaseId(), req.GetMigrationFenceSeq()
	var existingFence uint64
	if byLease := s.leases[instID]; byLease != nil && byLease[leaseID] != nil {
		existingFence = byLease[leaseID].FenceSeq
	}
	var revokedFence uint64
	if byRev := s.revokedFences[instID]; byRev != nil {
		revokedFence = byRev[leaseID]
	}

	nextLeases := cloneOperatorLeaseMap(s.leases)
	nextRevoked := cloneOperatorRevokedMap(s.revokedFences)
	if req.GetRevoke() {
		if fenceSeq < existingFence || fenceSeq < revokedFence {
			return errors.New("STALE_MIGRATION_FENCE_SEQ")
		}
		if byLease := nextLeases[instID]; byLease != nil {
			delete(byLease, leaseID)
			if len(byLease) == 0 {
				delete(nextLeases, instID)
			}
		}
		if nextRevoked[instID] == nil {
			nextRevoked[instID] = map[string]uint64{}
		}
		nextRevoked[instID][leaseID] = fenceSeq
	} else {
		if fenceSeq < existingFence || fenceSeq <= revokedFence {
			return errors.New("STALE_MIGRATION_FENCE_SEQ")
		}
		if nextLeases[instID] == nil {
			nextLeases[instID] = map[string]*MigrationLeaseRecord{}
		}
		nextLeases[instID][leaseID] = &MigrationLeaseRecord{
			LeaseID:                leaseID,
			MigrationID:            req.GetMigrationId(),
			InstanceID:             instID,
			Role:                   req.GetMigrationLeaseRole(),
			FenceSeq:               fenceSeq,
			ExpectedDataGeneration: req.GetExpectedDataGeneration(),
			ExpectedDataOwnerOpID:  req.GetExpectedDataOwnerOpId(),
			ExpectedCRUID:          req.GetExpectedCrUid(),
			ExpectedPVCUID:         req.GetExpectedPvcUid(),
			ExpectedPodUID:         req.GetExpectedPodUid(),
			UpdatedAt:              time.Now().UTC(),
		}
	}
	if s.wal != nil {
		if err := s.wal.Save(ctx, MigrationLeaseWALSnapshot{
			Version:               1,
			ActiveMigrationLeases: nextLeases,
			RevokedFences:         nextRevoked,
		}); err != nil {
			return err
		}
	}
	s.leases = nextLeases
	s.revokedFences = nextRevoked
	return nil
}

func (s *MigrationLeaseStore) Get(instanceID, leaseID string) (MigrationLeaseRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if byLease := s.leases[instanceID]; byLease != nil {
		if rec := byLease[leaseID]; rec != nil {
			return *rec, true
		}
	}
	return MigrationLeaseRecord{}, false
}

type StorageSealProber interface {
	InspectInstanceResourcesReadOnly(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error)
}

type SourceVolumeSealReport struct {
	VolumeTreeDigest string
	ReadOnlySealed   bool
	AllVolumesUnmod  bool
	SealedCRUID      string
	SealedPVCUID     string
	SealedPodUID     string
	IdentityMismatch bool
	PostCutoverMod   bool
	ErrorCode        string
	ErrorMessage     string
}

type SourceVolumeSealer interface {
	AcquireSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error)
	VerifyDigest(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error)
	ReleaseSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error)
}

func (a *Agent) SetMigrationHandlers(prober StorageSealProber, sealer SourceVolumeSealer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sealProber = prober
	a.volumeSealer = sealer
}

func (a *Agent) ensureMigrationLeases() *MigrationLeaseStore {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.migrationLeases == nil {
		a.migrationLeases = NewMigrationLeaseStore()
	}
	return a.migrationLeases
}

func (a *Agent) sendMigrationMsg(ctx context.Context, msg *tunnelv1.AgentMessage) {
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = s.Send(sctx, msg)
}

func (a *Agent) SetMigrationLeaseStore(ctx context.Context, wal MigrationLeaseWALStore) error {
	store := a.ensureMigrationLeases()
	return store.LoadFromStore(ctx, wal)
}

func (a *Agent) handleSyncMigrationLease(ctx context.Context, msg *tunnelv1.SyncMigrationLease) {
	if msg == nil {
		return
	}
	err := a.ensureMigrationLeases().SyncContext(ctx, msg)
	res := &tunnelv1.SyncMigrationLeaseResult{
		RequestId: msg.GetRequestId(),
		Ok:        err == nil,
	}
	if err != nil {
		res.ErrorCode = "MIGRATION_LEASE_SYNC_FAILED"
		res.Message = err.Error()
	}
	a.sendMigrationMsg(ctx, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_SyncMigrationLeaseResult{SyncMigrationLeaseResult: res},
	})
}

func (a *Agent) handleProbeInstanceStorageSeal(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) {
	if req == nil {
		return
	}
	a.mu.Lock()
	prober := a.sealProber
	a.mu.Unlock()
	var resp *tunnelv1.ProbeInstanceStorageSealResponse
	if prober == nil {
		resp = &tunnelv1.ProbeInstanceStorageSealResponse{
			RequestId:       req.GetRequestId(),
			Ok:              true,
			StorageSealMode: "k8s_readonly_probe",
		}
	} else {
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
		}
	}
	a.sendMigrationMsg(ctx, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_ProbeInstanceStorageSealResult{ProbeInstanceStorageSealResult: resp},
	})
}

func (a *Agent) handleVerifySourceVolumeSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) {
	if req == nil {
		return
	}
	leases := a.ensureMigrationLeases()
	unlockOp := leases.lockInstanceOp(req.GetInstanceId())
	defer unlockOp()
	a.mu.Lock()
	sealer := a.volumeSealer
	a.mu.Unlock()
	out := &tunnelv1.OperationResult{
		OperationId:        req.GetOperationId(),
		MigrationId:        req.GetMigrationId(),
		MigrationLeaseRole: req.GetMigrationLeaseRole(),
		MigrationFenceSeq:  req.GetMigrationFenceSeq(),
	}
	leaseRec, code, err := leases.AuthorizeSeal(req)
	if err != nil {
		out.Ok = false
		out.ErrorCode = code
		out.Message = err.Error()
		a.sendMigrationMsg(ctx, &tunnelv1.AgentMessage{
			Payload: &tunnelv1.AgentMessage_Result{Result: out},
		})
		return
	}
	if sealer == nil {
		out.Ok = false
		out.ErrorCode = "SOURCE_SEAL_UNSUPPORTED"
		out.Message = "source volume sealer not configured on operator"
	} else {
		switch req.GetAction() {
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE:
			rep, err := sealer.AcquireSeal(ctx, req)
			applyOperatorSealReport(out, rep, err)
			enforceOperatorSealIdentity(out, leaseRec, rep)
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST:
			rep, err := sealer.VerifyDigest(ctx, req)
			applyOperatorSealReport(out, rep, err)
			enforceOperatorSealIdentity(out, leaseRec, rep)
			if out.Ok && req.GetExpectedVolumeDigest() != "" && rep.VolumeTreeDigest != req.GetExpectedVolumeDigest() {
				out.Ok = false
				out.ErrorCode = "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"
				out.Message = "source PVC digest diverged from sealed baseline"
			}
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE:
			rep, err := sealer.ReleaseSeal(ctx, req)
			applyOperatorSealReport(out, rep, err)
			if !out.Ok && out.ErrorCode == "SOURCE_SEAL_ERROR" {
				out.ErrorCode = "SOURCE_SEAL_RELEASE_FAILED"
			}
			enforceOperatorSealIdentity(out, leaseRec, rep)
			if out.Ok && leaseRec.ExpectedCRUID != "" && out.SealedCrUid == "" {
				out.Ok = false
				out.ErrorCode = "SOURCE_IDENTITY_MISMATCH"
				out.Message = "sealed K8s CR UID missing on release receipt"
			}
		default:
			out.Ok = false
			out.ErrorCode = "INVALID_SOURCE_SEAL_ACTION"
			out.Message = "unsupported source seal action"
		}
	}
	a.sendMigrationMsg(ctx, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Result{Result: out},
	})
}

func enforceOperatorSealIdentity(out *tunnelv1.OperationResult, leaseRec MigrationLeaseRecord, rep SourceVolumeSealReport) {
	if !out.Ok {
		return
	}
	if (leaseRec.ExpectedCRUID != "" && rep.SealedCRUID != leaseRec.ExpectedCRUID) ||
		(leaseRec.ExpectedPVCUID != "" && rep.SealedPVCUID != leaseRec.ExpectedPVCUID) ||
		(leaseRec.ExpectedPodUID != "" && rep.SealedPodUID != leaseRec.ExpectedPodUID) {
		out.Ok = false
		out.ErrorCode = "SOURCE_IDENTITY_MISMATCH"
		out.Message = "sealed K8s resource UID diverged from active migration lease"
	}
}

func applyOperatorSealReport(out *tunnelv1.OperationResult, rep SourceVolumeSealReport, err error) {
	out.VolumeTreeDigest = rep.VolumeTreeDigest
	out.SourceVolumeReadOnlySealed = rep.ReadOnlySealed
	out.SealAllVolumesUnmodified = rep.AllVolumesUnmod
	out.SealedCrUid = rep.SealedCRUID
	out.SealedPvcUid = rep.SealedPVCUID
	out.SealedPodUid = rep.SealedPodUID
	if rep.IdentityMismatch {
		out.Ok = false
		out.ErrorCode = "SOURCE_IDENTITY_MISMATCH"
		out.Message = rep.ErrorMessage
		return
	}
	if rep.PostCutoverMod {
		out.Ok = false
		out.ErrorCode = "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"
		out.Message = rep.ErrorMessage
		return
	}
	if err != nil {
		out.Ok = false
		out.ErrorCode = rep.ErrorCode
		if out.ErrorCode == "" {
			out.ErrorCode = "SOURCE_SEAL_ERROR"
		}
		out.Message = err.Error()
		return
	}
	out.Ok = true
}
